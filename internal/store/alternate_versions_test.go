package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestScanGroupAlternateVersionsProtectionAndColumn(t *testing.T) {
	s, lib := scanFixture(t)
	dir := "/tmp/av/Movie"
	mainPath := dir + "/Movie.strm"
	paths := map[string]string{
		"c":      dir + "/Movie-C.strm",
		"u":      dir + "/Movie-U.strm",
		"manual": dir + "/Movie - Manual.strm",
		"extra":  dir + "/Movie - Extra.strm",
	}
	titles := map[string]string{"c": "Old C", "u": "Old U", "manual": "Old Manual", "extra": "Old Extra"}
	ids := make(map[string]int64, len(paths))
	for key, path := range paths {
		id, err := s.IndexMovie(Movie{LibraryID: lib.ID, SourcePath: path, OutputDir: dir, Title: titles[key], Status: "success"}, 10, time.Unix(1, 0), nil)
		if err != nil {
			t.Fatal(err)
		}
		ids[key] = id
	}
	if _, err := s.SetIndexedFavoriteDataForUser(1, ids["c"], true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordPlaybackEvent(PlaybackEvent{
		SessionKey: "alternate-store-session", UserID: 1, MovieID: ids["u"],
		Kind: PlaybackStopped, PositionTicks: 50, Now: time.Unix(2, 0),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkIndexedManual(paths["manual"], dir+"/Movie - Manual.nfo"); err != nil {
		t.Fatal(err)
	}

	entry := ScanGroupMovie{
		Movie: Movie{
			LibraryID: lib.ID, SourcePath: mainPath, OutputDir: dir, Title: "Main", Status: "success",
			AlternateVersions: []AlternateVersion{
				{Name: "C", Path: paths["c"], Container: "mkv"},
				{Name: "U", Path: paths["u"], Container: "webm"},
				{Name: "Manual", Path: paths["manual"], Container: "mp4"},
				{Name: "Extra", Path: paths["extra"], Container: "mp4"},
			},
		},
		Size: 20, Mtime: time.Unix(3, 0),
	}
	sources := []ScanGroupSource{
		{Path: mainPath, Role: "primary"},
		{Path: paths["c"], Role: "version"},
		{Path: paths["u"], Role: "version"},
		{Path: paths["manual"], Role: "version"},
		{Path: paths["extra"], Role: "version"},
	}
	result, err := s.CommitScanGroupCheckedContext(context.Background(), lib, mainPath, "fp", 5, "success",
		[]ScanGroupMovie{entry}, sources)
	if err != nil {
		t.Fatal(err)
	}
	conflicts := make(map[string]string, len(result.Conflicts))
	for _, conflict := range result.Conflicts {
		conflicts[conflict.Path] = conflict.Reason
	}
	wantConflicts := map[string]string{
		paths["c"]:      "用户数据或播放历史",
		paths["u"]:      "用户数据或播放历史",
		paths["manual"]: "人工录入元数据",
	}
	if !reflect.DeepEqual(conflicts, wantConflicts) {
		t.Fatalf("conflicts = %+v, want %+v", conflicts, wantConflicts)
	}
	if result.Added != 1 || result.Deleted != 1 || result.Updated != 0 {
		t.Fatalf("commit counters = %+v", result)
	}
	anchorID, ok := result.MovieIDs[mainPath]
	if !ok || anchorID == 0 {
		t.Fatalf("missing anchor id: %+v", result.MovieIDs)
	}
	for _, key := range []string{"c", "u", "manual"} {
		if result.MovieIDs[paths[key]] != ids[key] {
			t.Fatalf("protected %s lost id: %d vs %d", key, result.MovieIDs[paths[key]], ids[key])
		}
	}
	if id, ok := result.MovieIDs[paths["extra"]]; ok || id != 0 {
		t.Fatalf("unused duplicate still carried in result: %d %v", id, ok)
	}

	anchor, err := s.Movie(anchorID)
	if err != nil {
		t.Fatal(err)
	}
	if len(anchor.AlternateVersions) != 1 || anchor.AlternateVersions[0] != (AlternateVersion{Name: "Extra", Path: paths["extra"], Container: "mp4"}) {
		t.Fatalf("anchor versions = %+v", anchor.AlternateVersions)
	}
	for _, key := range []string{"c", "u", "manual"} {
		movie, err := s.Movie(ids[key])
		if err != nil {
			t.Fatalf("protected %s row deleted: %v", key, err)
		}
		if movie.Title != titles[key] || movie.SourcePath != paths[key] {
			t.Fatalf("protected %s row changed: %+v", key, movie)
		}
	}
	if movie, err := s.Movie(ids["manual"]); err != nil || movie.Status != "manual" {
		t.Fatalf("manual status = %+v %v", movie, err)
	}
	if data, err := s.DataUser(1, ids["c"]); err != nil || !data.IsFavorite {
		t.Fatalf("favorite lost: %+v %v", data, err)
	}
	if data, err := s.DataUser(1, ids["u"]); err != nil || data.PositionTicks != 50 {
		t.Fatalf("playback history lost: %+v %v", data, err)
	}
	if extraID, err := s.MovieIDByPath(paths["extra"]); !NotFound(err) {
		t.Fatalf("unused duplicate row not retired: %d %v", extraID, err)
	}

	states, err := s.LoadScanGroups(lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	state, ok := states[mainPath]
	if !ok {
		t.Fatalf("missing baseline: %+v", states)
	}
	wantExpected := map[string]struct {
		role string
		id   int64
	}{
		mainPath:        {"primary", anchorID},
		paths["c"]:      {"version", ids["c"]},
		paths["u"]:      {"version", ids["u"]},
		paths["manual"]: {"version", ids["manual"]},
		paths["extra"]:  {"version", 0},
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

	// Ordinary movie upserts (scrape refresh, indexing) must not overwrite the
	// version column owned by group commits.
	if _, err := s.IndexMovie(Movie{LibraryID: lib.ID, SourcePath: mainPath, OutputDir: dir, Title: "Main 2", Status: "success"}, 20, time.Unix(4, 0), nil); err != nil {
		t.Fatal(err)
	}
	updated, err := s.Movie(anchorID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Title != "Main 2" || !reflect.DeepEqual(updated.AlternateVersions, anchor.AlternateVersions) {
		t.Fatalf("ordinary upsert changed versions: %+v", updated)
	}
	var stored string
	if err := s.db.QueryRow(`SELECT alternate_versions FROM movies WHERE id = ?`, anchorID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != `[{"name":"Extra","path":"/tmp/av/Movie/Movie - Extra.strm","container":"mp4"}]` {
		t.Fatalf("stored versions json = %s", stored)
	}
	// New rows default to an empty list rather than NULL.
	newID, err := s.IndexMovie(Movie{LibraryID: lib.ID, SourcePath: dir + "/New.strm", OutputDir: dir, Title: "New", Status: "success"}, 1, time.Unix(5, 0), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT alternate_versions FROM movies WHERE id = ?`, newID).Scan(&stored); err != nil || stored != "[]" {
		t.Fatalf("new row versions = %q %v", stored, err)
	}

	// Corrupt persisted JSON must surface as an explicit decode error.
	if _, err := s.db.Exec(`UPDATE movies SET alternate_versions='broken' WHERE id = ?`, anchorID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Movie(anchorID); err == nil || !strings.Contains(err.Error(), "decode alternate_versions") {
		t.Fatalf("corrupt versions error = %v", err)
	}
	if _, err := s.db.Exec(`UPDATE movies SET alternate_versions='[]' WHERE id = ?`, anchorID); err != nil {
		t.Fatal(err)
	}
	empty, err := s.Movie(anchorID)
	if err != nil || len(empty.AlternateVersions) != 0 {
		t.Fatalf("empty versions decode = %+v %v", empty.AlternateVersions, err)
	}
}
