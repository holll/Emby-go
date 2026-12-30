package scanner

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"emby-go/internal/store"
)

func versionNames(movie store.Movie) []string {
	names := make([]string, 0, len(movie.AlternateVersions))
	for _, version := range movie.AlternateVersions {
		names = append(names, version.Name)
	}
	return names
}

func versionByPath(t *testing.T, movie store.Movie, path string) store.AlternateVersion {
	t.Helper()
	for _, version := range movie.AlternateVersions {
		if version.Path == path {
			return version
		}
	}
	t.Fatalf("movie %d has no version at %s: %+v", movie.ID, path, movie.AlternateVersions)
	return store.AlternateVersion{}
}

func scanIncremental(t *testing.T, s *store.Store, lib store.Library) Result {
	t.Helper()
	result, err := ScanWithOptions(context.Background(), s, lib, ScanOptions{Mode: ScanModeIncremental}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestBonusVersionName(t *testing.T) {
	for _, tc := range []struct{ folder, stem, want string }{
		{"START-175", "START-175V", "特典版"},
		{"START-001", "START-001V", "特典版"},
		{"STARS-175", "STARS-175V", "特典版"},
		{"ABC-175", "ABC-175V", "特典版"},
		{"abc-175", "abc-175V", "特典版"},
		{"2ABC-175", "2ABC-175V", "特典版"},
		{"START-175", "START-175-V", ""},
		{"START-175", "START-175v", ""},
		{"start-175", "START-175V", ""},
		{"START-175", "START-251V", ""},
		{"START-175", "START-175V-CD1", ""},
		{"START-175A", "START-175AV", ""},
		{"START-１７５", "START-１７５V", ""},
		{"START-175V", "START-175VV", ""},
		{"2026-175", "2026-175V", ""},
		{"Others", "START-175V", ""},
	} {
		name, mark, ok := alternateVersionName(tc.stem, tc.folder)
		if name != tc.want || mark != "" || ok != (tc.want != "") {
			t.Errorf("%s/%s = (%q, %q, %t), want name %q and no mark", tc.folder, tc.stem, name, mark, ok, tc.want)
		}
	}
}

func TestSameDirectoryAlternateVersionsGrouping(t *testing.T) {
	root := t.TempDir()
	s := newStore(t, root)
	lib, err := s.AddLibrary("L", root)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "ABC-123")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(dir, "ABC-123.strm")
	cPath := filepath.Join(dir, "ABC-123-C.strm")
	uPath := filepath.Join(dir, "ABC-123-U.strm")
	extendedPath := filepath.Join(dir, "ABC-123 - Extended.strm")
	scanWrite(t, mainPath, "https://media.test/main.mp4\n")
	scanWrite(t, filepath.Join(dir, "ABC-123.nfo"), "<movie><title>Main Title</title></movie>")
	scanWrite(t, cPath, "https://media.test/c.mkv\n")
	scanWrite(t, uPath, "https://media.test/u.webm\n")
	scanWrite(t, extendedPath, "https://media.test/extended.mp4\n")
	decoys := []string{
		filepath.Join(dir, "ABC-123-D.strm"),
		filepath.Join(dir, "ABC-123-C2.strm"),
		filepath.Join(dir, "ABC-123 Extra.strm"),
		filepath.Join(dir, "ABC-123-X.strm"),
		filepath.Join(dir, "Other.strm"),
	}
	for _, path := range decoys {
		scanWrite(t, path, "https://media.test/"+filepath.Base(path)+".mp4\n")
	}
	noAnchorDir := filepath.Join(root, "NoAnchor")
	if err := os.MkdirAll(noAnchorDir, 0o755); err != nil {
		t.Fatal(err)
	}
	noAnchor := []string{
		filepath.Join(noAnchorDir, "NoAnchor-C.strm"),
		filepath.Join(noAnchorDir, "NoAnchor-U.strm"),
		filepath.Join(noAnchorDir, "NoAnchor - Alt.strm"),
	}
	for _, path := range noAnchor {
		scanWrite(t, path, "https://media.test/"+filepath.Base(path)+".mp4\n")
	}

	full, err := ScanWithOptions(context.Background(), s, lib, ScanOptions{Mode: ScanModeFull}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if full.IndexChanged == false || full.GroupsTotal != 7 || full.Conflicts != nil {
		t.Fatalf("unexpected first scan: %+v", full)
	}
	mainID, err := s.MovieIDByPath(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	main, err := s.Movie(mainID)
	if err != nil {
		t.Fatal(err)
	}
	if main.Title != "Main Title" {
		t.Fatalf("main title = %q", main.Title)
	}
	wantNames := []string{"Extended", "中文字幕", "无码破解"}
	if got := versionNames(main); !reflect.DeepEqual(got, wantNames) {
		t.Fatalf("version names = %v, want %v", got, wantNames)
	}
	if got := versionByPath(t, main, cPath); got.Container != "mkv" {
		t.Fatalf("C container = %q", got.Container)
	}
	if got := versionByPath(t, main, uPath); got.Container != "webm" {
		t.Fatalf("U container = %q", got.Container)
	}
	if got := versionByPath(t, main, extendedPath); got.Container != "mp4" || got.Name != "Extended" {
		t.Fatalf("Extended version = %+v", got)
	}
	for _, path := range []string{cPath, uPath, extendedPath} {
		if id, err := s.MovieIDByPath(path); err == nil {
			t.Fatalf("version %s unexpectedly indexed as movie %d", path, id)
		} else if !store.NotFound(err) {
			t.Fatal(err)
		}
	}
	for _, path := range decoys {
		id, err := s.MovieIDByPath(path)
		if err != nil {
			t.Fatalf("ordinary movie %s not indexed: %v", path, err)
		}
		movie, err := s.Movie(id)
		if err != nil {
			t.Fatal(err)
		}
		if len(movie.AlternateVersions) != 0 {
			t.Fatalf("ordinary movie %s gained versions: %+v", path, movie.AlternateVersions)
		}
	}
	// Anchor-less C/U/label files form one version group of their own.
	noAnchorID, err := s.MovieIDByPath(noAnchor[0])
	if err != nil {
		t.Fatal(err)
	}
	noAnchorMovie, err := s.Movie(noAnchorID)
	if err != nil {
		t.Fatal(err)
	}
	if noAnchorMovie.SourcePath != noAnchor[0] || !reflect.DeepEqual(versionNames(noAnchorMovie), []string{"Alt", "无码破解"}) {
		t.Fatalf("anchorless group = %+v", noAnchorMovie)
	}
	if got := noAnchorMovie.VersionGroupKey; got != versionGroupKey(noAnchorDir) {
		t.Fatalf("anchorless group key = %q", got)
	}
	for _, path := range noAnchor[1:] {
		if id, err := s.MovieIDByPath(path); err == nil {
			t.Fatalf("anchorless version %s got its own row %d", path, id)
		} else if !store.NotFound(err) {
			t.Fatal(err)
		}
	}
	// Decoys stay ordinary movies and are never version members.
	var rows int
	if err := scanDB(t, root).QueryRow(`SELECT COUNT(*) FROM movies WHERE library_id = ?`, lib.ID).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1+len(decoys)+1 {
		t.Fatalf("movie rows = %d, want %d", rows, 1+len(decoys)+1)
	}
	states, err := s.LoadScanGroups(lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	state, ok := states[versionGroupKey(dir)]
	if !ok {
		t.Fatalf("no baseline for %s: %+v", mainPath, states)
	}
	expected := map[string]struct {
		role string
		id   int64
	}{
		mainPath:     {"primary", mainID},
		cPath:        {"version", 0},
		uPath:        {"version", 0},
		extendedPath: {"version", 0},
	}
	if len(state.Sources) != len(expected) {
		t.Fatalf("baseline sources = %+v", state.Sources)
	}
	for _, source := range state.Sources {
		want, ok := expected[source.Path]
		if !ok || source.Role != want.role || source.ExpectedMovieID != want.id {
			t.Fatalf("unexpected baseline source %+v", source)
		}
	}

	// Steady state must skip every group without committing.
	before := s.Version("g:version")
	unchanged := scanIncremental(t, s, lib)
	if unchanged.UnchangedGroups != full.GroupsTotal || unchanged.IndexChanged || s.Version("g:version") != before {
		t.Fatalf("steady state = %+v version %s/%s", unchanged, before, s.Version("g:version"))
	}

	// Same extension, different upstream: fingerprint changes, identity stays.
	scanWrite(t, cPath, "https://media.test/c-other.mkv\n")
	changed := scanIncremental(t, s, lib)
	if !changed.IndexChanged || changed.Updated != 1 {
		t.Fatalf("same-extension upstream change was not committed: %+v", changed)
	}
	if id, err := s.MovieIDByPath(mainPath); err != nil || id != mainID {
		t.Fatalf("main id changed: %d %v", id, err)
	}
	if got := scanIncremental(t, s, lib); got.UnchangedGroups != full.GroupsTotal || got.IndexChanged {
		t.Fatalf("fingerprint was not refreshed: %+v", got)
	}

	// Add an Emby-style label and change one alternate container.
	theatricalPath := filepath.Join(dir, "ABC-123 - Theatrical.strm")
	scanWrite(t, theatricalPath, "https://media.test/theatrical.mp4\n")
	scanWrite(t, cPath, "https://media.test/c.mp4\n")
	added := scanIncremental(t, s, lib)
	if !added.IndexChanged || added.Updated != 1 {
		t.Fatalf("version add/change = %+v", added)
	}
	main, err = s.Movie(mainID)
	if err != nil {
		t.Fatal(err)
	}
	wantNames = []string{"Extended", "Theatrical", "中文字幕", "无码破解"}
	if got := versionNames(main); !reflect.DeepEqual(got, wantNames) {
		t.Fatalf("version names = %v, want %v", got, wantNames)
	}
	if got := versionByPath(t, main, cPath); got.Container != "mp4" {
		t.Fatalf("C container after URL change = %q", got.Container)
	}

	// Delete one alternate: the main row keeps its identity and only the list shrinks.
	if err := os.Remove(uPath); err != nil {
		t.Fatal(err)
	}
	removed := scanIncremental(t, s, lib)
	if !removed.IndexChanged || removed.Updated != 1 {
		t.Fatalf("version delete = %+v", removed)
	}
	main, err = s.Movie(mainID)
	if err != nil {
		t.Fatal(err)
	}
	wantNames = []string{"Extended", "Theatrical", "中文字幕"}
	if got := versionNames(main); !reflect.DeepEqual(got, wantNames) {
		t.Fatalf("version names after delete = %v, want %v", got, wantNames)
	}
	if id, err := s.MovieIDByPath(uPath); !store.NotFound(err) {
		t.Fatalf("deleted alternate still has movie %d: %v", id, err)
	}

	// An alternate with a non-HTTP protocol is neither published nor indexed,
	// but it remains a tracked dependency so incremental scans stay stable.
	scanWrite(t, uPath, "ed2k://bad/version\n")
	beforeInvalidAlt := s.Version("g:version")
	invalidAlt := scanIncremental(t, s, lib)
	if invalidAlt.Incomplete || invalidAlt.Conflicts != nil || !invalidAlt.IndexChanged || invalidAlt.Updated != 1 || s.Version("g:version") == beforeInvalidAlt {
		t.Fatalf("invalid alternate scan = %+v version %s/%s", invalidAlt, beforeInvalidAlt, s.Version("g:version"))
	}
	main, err = s.Movie(mainID)
	if err != nil {
		t.Fatal(err)
	}
	if got := versionNames(main); !reflect.DeepEqual(got, wantNames) {
		t.Fatalf("invalid alternate published: %v", got)
	}
	if id, err := s.MovieIDByPath(uPath); !store.NotFound(err) {
		t.Fatalf("invalid alternate indexed as movie %d: %v", id, err)
	}
	states, err = s.LoadScanGroups(lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundDependency := false
	for _, source := range states[versionGroupKey(dir)].Sources {
		if source.Path == uPath {
			foundDependency = source.Role == "version" && source.ExpectedMovieID == 0
		}
	}
	if !foundDependency {
		t.Fatalf("invalid alternate missing from dependency baseline: %+v", states[versionGroupKey(dir)].Sources)
	}
	if got := scanIncremental(t, s, lib); got.UnchangedGroups != full.GroupsTotal || got.IndexChanged {
		t.Fatalf("invalid alternate baseline not stable: %+v", got)
	}

	// A non-HTTP main must not silently drop playable versions: keep the old
	// group and surface the scan as incomplete.
	beforeVersion := s.Version("g:version")
	beforeMain, err := s.Movie(mainID)
	if err != nil {
		t.Fatal(err)
	}
	scanWrite(t, mainPath, "ed2k://bad/main\n")
	blocked := scanIncremental(t, s, lib)
	if !blocked.Incomplete || blocked.Failed != 0 || blocked.IndexChanged || s.Version("g:version") != beforeVersion {
		t.Fatalf("invalid main result = %+v version %s/%s", blocked, beforeVersion, s.Version("g:version"))
	}
	afterMain, err := s.Movie(mainID)
	if err != nil {
		t.Fatal(err)
	}
	if afterMain.Title != beforeMain.Title || !reflect.DeepEqual(afterMain.AlternateVersions, beforeMain.AlternateVersions) {
		t.Fatalf("old group changed under invalid main: %+v", afterMain)
	}
	single, err := RescanOne(s, lib, mainPath)
	if err != nil || !single.Incomplete || s.Version("g:version") != beforeVersion {
		t.Fatalf("single rescan with invalid main = %+v %v", single, err)
	}
	if got, err := s.Movie(mainID); err != nil || !reflect.DeepEqual(got.AlternateVersions, beforeMain.AlternateVersions) {
		t.Fatalf("single rescan dropped versions: %+v %v", got, err)
	}

	// Restoring the main lets the group commit again with the same identity.
	scanWrite(t, mainPath, "https://media.test/main-v2.mp4\n")
	restored := scanIncremental(t, s, lib)
	if restored.Incomplete || !restored.IndexChanged {
		t.Fatalf("restored main = %+v", restored)
	}
	if id, err := s.MovieIDByPath(mainPath); err != nil || id != mainID {
		t.Fatalf("main identity changed after restore: %d %v", id, err)
	}
}

func TestAlternateVersionsLeaveCDGroupingUnchanged(t *testing.T) {
	root := t.TempDir()
	s := newStore(t, root)
	lib, err := s.AddLibrary("L", root)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "Film")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(dir, "Film.strm")
	cPath := filepath.Join(dir, "Film-C.strm")
	cd1Path := filepath.Join(dir, "Film-CD1.strm")
	cd2Path := filepath.Join(dir, "Film-CD2.strm")
	scanWrite(t, mainPath, "https://media.test/main.mp4\n")
	scanWrite(t, filepath.Join(dir, "Film.nfo"), "<movie><title>Main</title></movie>")
	scanWrite(t, cPath, "https://media.test/c.mkv\n")
	scanWrite(t, cd1Path, "https://media.test/cd1.mp4\n")
	scanWrite(t, filepath.Join(dir, "Film-CD1.nfo"), "<movie><title>CD Film</title></movie>")
	scanWrite(t, cd2Path, "https://media.test/cd2.mp4\n")

	full, err := ScanWithOptions(context.Background(), s, lib, ScanOptions{Mode: ScanModeFull}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if full.GroupsTotal != 2 {
		t.Fatalf("groups = %+v", full)
	}
	mainID, err := s.MovieIDByPath(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	main, err := s.Movie(mainID)
	if err != nil {
		t.Fatal(err)
	}
	if got := versionNames(main); !reflect.DeepEqual(got, []string{"中文字幕"}) || len(main.AdditionalParts) != 0 {
		t.Fatalf("main movie = %+v", main)
	}
	cdID, err := s.MovieIDByPath(cd1Path)
	if err != nil {
		t.Fatal(err)
	}
	cd, err := s.Movie(cdID)
	if err != nil {
		t.Fatal(err)
	}
	if cd.Title != "CD Film" || !reflect.DeepEqual(cd.AdditionalParts, []string{cd2Path}) || len(cd.AlternateVersions) != 0 {
		t.Fatalf("CD movie changed: %+v", cd)
	}
	if id, err := s.MovieIDByPath(cPath); !store.NotFound(err) {
		t.Fatalf("alternate got its own row %d: %v", id, err)
	}
	if id, err := s.MovieIDByPath(cd2Path); !store.NotFound(err) {
		t.Fatalf("CD2 got its own row %d: %v", id, err)
	}

	// Version updates never touch the stacked CD movie.
	scanWrite(t, cPath, "https://media.test/c2.mkv\n")
	scanWrite(t, filepath.Join(dir, "Film - Extended.strm"), "https://media.test/ext.mp4\n")
	result := scanIncremental(t, s, lib)
	if !result.IndexChanged || result.Updated != 1 {
		t.Fatalf("version update = %+v", result)
	}
	main, err = s.Movie(mainID)
	if err != nil {
		t.Fatal(err)
	}
	if got := versionNames(main); !reflect.DeepEqual(got, []string{"Extended", "中文字幕"}) {
		t.Fatalf("versions after update = %v", got)
	}
	gotCD, err := s.Movie(cdID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotCD, cd) {
		t.Fatalf("CD movie changed by version scan: %+v -> %+v", cd, gotCD)
	}
}

func TestAlternateVersionOldRowsProtectUserDataAndManual(t *testing.T) {
	root := t.TempDir()
	s := newStore(t, root)
	lib, err := s.AddLibrary("L", root)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "Movie")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Before the anchor exists these files are ordinary independent movies.
	files := map[string]string{
		"c":      filepath.Join(dir, "Movie-C.strm"),
		"u":      filepath.Join(dir, "Movie-U.strm"),
		"manual": filepath.Join(dir, "Movie - Manual.strm"),
		"extra":  filepath.Join(dir, "Movie - Extra.strm"),
	}
	titles := map[string]string{"c": "Old C", "u": "Old U", "manual": "Old Manual", "extra": "Old Extra"}
	for key, path := range files {
		scanWrite(t, path, "https://media.test/"+key+".mp4\n")
		nfoPath := filepath.Join(dir, filepath.Base(path[:len(path)-len(".strm")])+".nfo")
		scanWrite(t, nfoPath, "<movie><title>"+titles[key]+"</title></movie>")
	}
	// Simulate rows indexed by the pre-version-group scanner: each file was
	// an independent movie. The new scan must reconcile them without losing
	// userdata or manual metadata.
	ids := make(map[string]int64, len(files))
	for key, path := range files {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		nfoPath := filepath.Join(dir, filepath.Base(path[:len(path)-len(".strm")])+".nfo")
		id, err := s.IndexMovie(store.Movie{LibraryID: lib.ID, SourcePath: path, Status: "success", NFOPath: nfoPath, Title: titles[key]}, info.Size(), info.ModTime(), nil)
		if err != nil {
			t.Fatal(err)
		}
		ids[key] = id
	}
	if _, err := s.SetIndexedFavoriteDataForUser(1, ids["c"], true); err != nil {
		t.Fatal(err)
	}
	seedStoppedPlaybacks(t, s, 1, ids["u"], 100, 1, "2026-10-23T01:00:00Z")
	if err := s.MarkIndexedManual(files["manual"], filepath.Join(dir, "Movie - Manual.nfo")); err != nil {
		t.Fatal(err)
	}

	// The anchor appears, so all four siblings become version candidates.
	anchorPath := filepath.Join(dir, "Movie.strm")
	scanWrite(t, anchorPath, "https://media.test/main.mp4\n")
	scanWrite(t, filepath.Join(dir, "Movie.nfo"), "<movie><title>Main</title></movie>")
	merged := scanIncremental(t, s, lib)
	if !merged.IndexChanged {
		t.Fatalf("merge scan = %+v", merged)
	}
	conflicts := make(map[string]string, len(merged.Conflicts))
	for _, conflict := range merged.Conflicts {
		conflicts[conflict.Path] = conflict.Reason
	}
	wantConflicts := map[string]string{
		files["c"]:      "用户数据或播放历史",
		files["u"]:      "用户数据或播放历史",
		files["manual"]: "人工录入元数据",
	}
	if !reflect.DeepEqual(conflicts, wantConflicts) {
		t.Fatalf("conflicts = %+v, want %+v", conflicts, wantConflicts)
	}
	anchorID, err := s.MovieIDByPath(anchorPath)
	if err != nil {
		t.Fatal(err)
	}
	anchor, err := s.Movie(anchorID)
	if err != nil {
		t.Fatal(err)
	}
	if anchor.Title != "Main" {
		t.Fatalf("anchor title = %q", anchor.Title)
	}
	// The unused old row became a normal alternate; protected paths stay as
	// independent movies and are not published twice.
	if got := versionNames(anchor); !reflect.DeepEqual(got, []string{"Extra"}) {
		t.Fatalf("anchor versions = %+v", anchor.AlternateVersions)
	}
	if version := versionByPath(t, anchor, files["extra"]); version.Container != "mp4" {
		t.Fatalf("extra version = %+v", version)
	}
	for _, key := range []string{"c", "u", "manual"} {
		movie, err := s.Movie(ids[key])
		if err != nil {
			t.Fatalf("protected %s row deleted: %v", key, err)
		}
		if movie.SourcePath != files[key] || movie.Title != titles[key] {
			t.Fatalf("protected %s row changed: %+v", key, movie)
		}
	}
	if movie, err := s.Movie(ids["manual"]); err != nil || movie.Status != "manual" {
		t.Fatalf("manual row status changed: %+v %v", movie, err)
	}
	if data, err := s.DataUser(1, ids["c"]); err != nil || !data.IsFavorite {
		t.Fatalf("favorite lost: %+v %v", data, err)
	}
	if data, err := s.DataUser(1, ids["u"]); err != nil || data.PositionTicks != 100 {
		t.Fatalf("playback history lost: %+v %v", data, err)
	}
	if id, err := s.MovieIDByPath(files["extra"]); !store.NotFound(err) {
		t.Fatalf("unused duplicate row not retired: %d %v", id, err)
	}

	states, err := s.LoadScanGroups(lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	state, ok := states[versionGroupKey(dir)]
	if !ok {
		t.Fatalf("missing merged baseline: %+v", states)
	}
	wantExpected := map[string]struct {
		role string
		id   int64
	}{
		anchorPath:      {"primary", anchorID},
		files["c"]:      {"version", ids["c"]},
		files["u"]:      {"version", ids["u"]},
		files["manual"]: {"version", ids["manual"]},
		files["extra"]:  {"version", 0},
	}
	if len(state.Sources) != len(wantExpected) {
		t.Fatalf("baseline sources = %+v", state.Sources)
	}
	for _, source := range state.Sources {
		want, ok := wantExpected[source.Path]
		if !ok || source.Role != want.role || source.ExpectedMovieID != want.id {
			t.Fatalf("unexpected baseline source %+v", source)
		}
	}

	// Baseline evidence accepts the retained ids, so steady state is a no-op.
	before := s.Version("g:version")
	steady := scanIncremental(t, s, lib)
	if steady.UnchangedGroups != 1 || steady.IndexChanged || len(steady.Conflicts) != 0 || s.Version("g:version") != before {
		t.Fatalf("steady state with conflicts = %+v version %s/%s", steady, before, s.Version("g:version"))
	}

	// A protected live path that turns non-HTTP stays retained and tracked.
	scanWrite(t, files["u"], "ed2k://bad/version\n")
	protectedInvalid := scanIncremental(t, s, lib)
	if protectedInvalid.Incomplete {
		t.Fatalf("protected invalid alternate blocked scan: %+v", protectedInvalid)
	}
	var keptConflict bool
	for _, conflict := range protectedInvalid.Conflicts {
		if conflict.Path == files["u"] {
			keptConflict = true
		}
	}
	if !keptConflict {
		t.Fatalf("protected path conflict not reported again: %+v", protectedInvalid.Conflicts)
	}
	if movie, err := s.Movie(ids["u"]); err != nil || movie.Title != titles["u"] {
		t.Fatalf("protected invalid path lost: %+v %v", movie, err)
	}
}

func TestSingleRescanRebuildsVersionGroup(t *testing.T) {
	root := t.TempDir()
	s := newStore(t, root)
	lib, err := s.AddLibrary("L", root)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "Alpha")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(dir, "Alpha.strm")
	cPath := filepath.Join(dir, "Alpha-C.strm")
	otherPath := filepath.Join(dir, "Other.strm")
	scanWrite(t, mainPath, "https://media.test/main.mp4\n")
	scanWrite(t, filepath.Join(dir, "Alpha.nfo"), "<movie><title>Alpha</title></movie>")
	scanWrite(t, cPath, "https://media.test/c.mkv\n")
	scanWrite(t, otherPath, "https://media.test/other.mp4\n")
	if _, err := ScanWithOptions(context.Background(), s, lib, ScanOptions{Mode: ScanModeFull}, nil); err != nil {
		t.Fatal(err)
	}
	mainID, err := s.MovieIDByPath(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	otherID, err := s.MovieIDByPath(otherPath)
	if err != nil {
		t.Fatal(err)
	}

	// Editing the alternate and rescanning either member rebuilds the same group.
	scanWrite(t, cPath, "https://media.test/c.mp4\n")
	scanWrite(t, filepath.Join(dir, "Alpha - Director.strm"), "https://media.test/director.mkv\n")
	before := s.Version("g:version")
	result, err := RescanOne(s, lib, cPath)
	if err != nil {
		t.Fatal(err)
	}
	if !result.IndexChanged || result.Updated != 1 || s.Version("g:version") == before {
		t.Fatalf("single rescan = %+v version %s/%s", result, before, s.Version("g:version"))
	}
	if id, err := s.MovieIDByPath(mainPath); err != nil || id != mainID {
		t.Fatalf("main identity changed by single rescan: %d %v", id, err)
	}
	main, err := s.Movie(mainID)
	if err != nil {
		t.Fatal(err)
	}
	if got := versionNames(main); !reflect.DeepEqual(got, []string{"Director", "中文字幕"}) {
		t.Fatalf("versions = %v", got)
	}
	if got := versionByPath(t, main, cPath); got.Container != "mp4" {
		t.Fatalf("C container = %q", got.Container)
	}
	if id, err := s.MovieIDByPath(otherPath); err != nil || id != otherID {
		t.Fatalf("unrelated row removed by single rescan: %d %v", id, err)
	}
	// A subsequent incremental scan sees the rebuilt baseline as unchanged.
	steady := scanIncremental(t, s, lib)
	if steady.UnchangedGroups != 2 || steady.IndexChanged {
		t.Fatalf("incremental after single rescan = %+v", steady)
	}

	// ReindexOne (non-destructive) commits the same version group.
	scanWrite(t, cPath, "https://media.test/c.mkv\n")
	reindexed, err := ReindexOne(s, lib, mainPath)
	if err != nil {
		t.Fatal(err)
	}
	if !reindexed.IndexChanged {
		t.Fatalf("reindex = %+v", reindexed)
	}
	main, err = s.Movie(mainID)
	if err != nil {
		t.Fatal(err)
	}
	if got := versionByPath(t, main, cPath); got.Container != "mkv" {
		t.Fatalf("reindex container = %q", got.Container)
	}
}

func TestScrapeRefreshPreservesAlternateVersions(t *testing.T) {
	root := t.TempDir()
	s := newStore(t, root)
	lib, err := s.AddLibrary("L", root)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "Beta")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(dir, "Beta.strm")
	nfoPath := filepath.Join(dir, "Beta.nfo")
	scanWrite(t, mainPath, "https://media.test/main.mp4\n")
	scanWrite(t, nfoPath, "<movie><title>Old</title></movie>")
	scanWrite(t, filepath.Join(dir, "Beta-C.strm"), "https://media.test/c.mkv\n")
	scanWrite(t, filepath.Join(dir, "Beta - Extended.strm"), "https://media.test/ext.mp4\n")
	if _, err := ScanWithOptions(context.Background(), s, lib, ScanOptions{Mode: ScanModeFull}, nil); err != nil {
		t.Fatal(err)
	}
	mainID, err := s.MovieIDByPath(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.Movie(mainID)
	if err != nil {
		t.Fatal(err)
	}

	scanWrite(t, nfoPath, "<movie><title>Rescraped</title></movie>")
	write := ScrapeWrite{MovieID: mainID, LibraryID: lib.ID, SourcePath: mainPath, NFOPath: nfoPath}
	if count, err := RefreshScrapeWrites(t.Context(), s, []ScrapeWrite{write}); count != 1 || err != nil {
		t.Fatalf("scrape refresh = %d %v", count, err)
	}
	after, err := s.Movie(mainID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Title != "Rescraped" || !reflect.DeepEqual(after.AlternateVersions, before.AlternateVersions) {
		t.Fatalf("scrape refresh changed versions: %+v", after)
	}
	// The refresh invalidates the old full-scan baseline instead of leaving it stale.
	states, err := s.LoadScanGroups(lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := states[versionGroupKey(dir)]; ok {
		t.Fatalf("scrape refresh retained stale baseline: %+v", states)
	}

	// Artwork-only refresh also keeps the version column.
	if count, err := RefreshScrapeWrites(t.Context(), s, []ScrapeWrite{{MovieID: mainID, LibraryID: lib.ID, SourcePath: mainPath}}); count != 1 || err != nil {
		t.Fatalf("artwork refresh = %d %v", count, err)
	}
	after, err = s.Movie(mainID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after.AlternateVersions, before.AlternateVersions) {
		t.Fatalf("artwork refresh changed versions: %+v", after)
	}

	// The next incremental scan rebuilds the group baseline with versions intact.
	rebuilt := scanIncremental(t, s, lib)
	if rebuilt.Incomplete || !rebuilt.IndexChanged || rebuilt.Updated != 1 {
		t.Fatalf("rebuild after scrape refresh = %+v", rebuilt)
	}
	after, err = s.Movie(mainID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Title != "Rescraped" || !reflect.DeepEqual(after.AlternateVersions, before.AlternateVersions) {
		t.Fatalf("rebuild lost versions: %+v", after)
	}
	steady := scanIncremental(t, s, lib)
	if steady.UnchangedGroups != 1 || steady.IndexChanged {
		t.Fatalf("steady after rebuild = %+v", steady)
	}
}
