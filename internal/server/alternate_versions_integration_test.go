package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"emby-go/internal/scanner"
	"emby-go/internal/store"
)

func TestBonusVersionEmbyAPI(t *testing.T) {
	root := t.TempDir()
	const code = "ABC-175"
	dir := filepath.Join(root, code)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(dir, code+".strm")
	bonusPath := filepath.Join(dir, code+"V.strm")
	otherPath := filepath.Join(dir, code+"-V.strm")
	const mainURL = "https://fixture.invalid/main.mp4"
	const bonusURL = "https://fixture.invalid/bonus.mkv"
	writeFile(t, mainPath, mainURL+"\n")
	writeFile(t, filepath.Join(dir, code+".nfo"), `<movie><title>Bonus version fixture</title></movie>`)
	a, ts, token := newProbeTestApp(t, root)
	movieID, err := a.db.MovieIDByPath(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatInt(movieID, 10)
	lib := onlyLibrary(t, a)
	rescan := func() {
		t.Helper()
		result, err := scanner.ScanWithOptions(t.Context(), a.db, lib, scanner.ScanOptions{Mode: scanner.ScanModeIncremental}, nil)
		if err != nil || result.Incomplete {
			t.Fatalf("incremental scan: %+v, %v", result, err)
		}
	}
	getSources := func(path string) []struct{ Id, Name, Path string } {
		t.Helper()
		resp, raw := embyRaw(t, ts, http.MethodGet, path, token, "")
		var info struct {
			MediaSources []struct{ Id, Name, Path string }
		}
		if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &info) != nil {
			t.Fatalf("PlaybackInfo: %d %s", resp.StatusCode, raw)
		}
		return info.MediaSources
	}
	writeFile(t, bonusPath, bonusURL+"\n")
	writeFile(t, otherPath, "https://fixture.invalid/other.mp4\n")
	rescan()
	movie, err := a.db.Movie(movieID)
	if err != nil || movie.SourcePath != mainPath || len(movie.VersionTags) != 0 {
		t.Fatalf("bonus changed the existing default or added a film tag: %+v, %v", movie, err)
	}
	if otherID, err := a.db.MovieIDByPath(otherPath); err != nil || otherID == movieID {
		t.Fatalf("dashed V must remain independent: id=%d, %v", otherID, err)
	}
	if _, err := a.db.MovieIDByPath(bonusPath); !store.NotFound(err) {
		t.Fatalf("bonus must not be indexed separately: %v", err)
	}
	playback := "/emby/Items/" + id + "/PlaybackInfo"
	sources := getSources(playback)
	bonusID := alternateMediaSourceID(bonusPath)
	if len(sources) != 2 || sources[0].Path != mainPath || sources[0].Id != "mediasource_"+id || sources[1].Path != bonusPath || sources[1].Name != "特典版" || sources[1].Id != bonusID {
		t.Fatalf("unexpected playback sources: %+v", sources)
	}
	for _, prefix := range []string{"", "/emby"} {
		stream := prefix + "/Videos/" + id + "/stream"
		for _, tc := range []struct{ query, upstream string }{{"", mainURL}, {"?MediaSourceId=" + bonusID, bonusURL}} {
			r := translationCall(a, token, http.MethodGet, stream+tc.query, "")
			if r.Code != http.StatusFound || r.Header().Get("Location") != tc.upstream {
				t.Fatalf("%s%s = %d %q, want 302 %s", stream, tc.query, r.Code, r.Header().Get("Location"), tc.upstream)
			}
		}
	}
	if err := os.Remove(mainPath); err != nil {
		t.Fatal(err)
	}
	rescan()
	if got := getSources(playback); len(got) != 1 || got[0] != sources[1] {
		t.Fatalf("promotion changed the bonus source or item identity: %+v", got)
	}
}

func TestAlternateVersionsEmbyAPI(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "ABC-123")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(dir, "ABC-123.strm")
	const mainURL = "https://fixture.invalid/main.mp4"
	writeFile(t, mainPath, mainURL+"\n")
	writeFile(t, filepath.Join(dir, "ABC-123.nfo"), `<movie><title>Version Fixture</title><runtime>10</runtime><fileinfo><streamdetails><video><codec>h264</codec></video><audio><codec>aac</codec></audio></streamdetails></fileinfo></movie>`)
	a, ts, token := newProbeTestApp(t, root)
	rememberFixturePassword(t, a, 1, "password-1234")
	movie, err := a.db.MovieIDByPath(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatInt(movie, 10)
	baseID := "mediasource_" + id
	library := onlyLibrary(t, a)
	rescan := func() {
		t.Helper()
		result, err := scanner.ScanWithOptions(t.Context(), a.db, library, scanner.ScanOptions{Mode: scanner.ScanModeIncremental}, nil)
		if err != nil || result.Incomplete {
			t.Fatalf("incremental scan: %+v, %v", result, err)
		}
		if got, err := a.db.MovieIDByPath(mainPath); got != movie || err != nil {
			t.Fatalf("main identity changed: got %d %v, want %d", got, err, movie)
		}
	}

	type source struct {
		tsukimiMediaSource
		ItemID    string `json:"ItemId"`
		Name      string `json:"Name"`
		Path      string `json:"Path"`
		Container string `json:"Container"`
		Runtime   int64  `json:"RunTimeTicks"`
	}
	type item struct {
		ID           string   `json:"Id"`
		MediaSources []source `json:"MediaSources"`
		UserData     struct {
			Favorite bool  `json:"IsFavorite"`
			Position int64 `json:"PlaybackPositionTicks"`
		} `json:"UserData"`
	}
	getList := func(forToken, fields string) []item {
		t.Helper()
		var list struct {
			Items []item `json:"Items"`
			Total int    `json:"TotalRecordCount"`
		}
		resp, raw := embyRaw(t, ts, http.MethodGet, "/emby/Users/1/Items?IncludeItemTypes=Movie"+fields, forToken, "")
		if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &list) != nil || list.Total != 1 || len(list.Items) != 1 || list.Items[0].ID != id {
			t.Fatalf("expected one movie %s: %d %s", id, resp.StatusCode, raw)
		}
		return list.Items
	}
	playbackPath := "/Items/" + id + "/PlaybackInfo"
	getPlayback := func(method, path, body string, want int) []source {
		t.Helper()
		resp, raw := embyRaw(t, ts, method, path, token, body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d (%s), want %d", method, path, resp.StatusCode, raw, want)
		}
		if want != http.StatusOK {
			return nil
		}
		var playback struct {
			MediaSources []source `json:"MediaSources"`
			SessionID    string   `json:"PlaySessionId"`
			ErrorCode    *string  `json:"ErrorCode"`
		}
		if err := json.Unmarshal(raw, &playback); err != nil || playback.SessionID == "" || playback.ErrorCode == nil || *playback.ErrorCode != "" {
			t.Fatalf("invalid PlaybackInfo: %s, %v", raw, err)
		}
		return playback.MediaSources
	}
	if sources := getPlayback(http.MethodGet, playbackPath, "", http.StatusOK); len(sources) != 1 || sources[0].ID != baseID || sources[0].Name != "原版" {
		t.Fatalf("unexpected single-version response: %+v", sources)
	}
	if r := translationCall(a, token, http.MethodPost, "/emby/Users/1/FavoriteItems/"+id, ""); r.Code != http.StatusOK {
		t.Fatalf("set favorite: %d %s", r.Code, r.Body)
	}

	const cURL, uURL = "https://fixture.invalid/c.mkv", "https://fixture.invalid/u.webm"
	cPath := filepath.Join(dir, "ABC-123-C.strm")
	uPath := filepath.Join(dir, "ABC-123 - U.strm")
	writeFile(t, cPath, cURL+"\n")
	writeFile(t, uPath, uURL+"\n")
	rescan()
	sources := getPlayback(http.MethodGet, "/emby"+playbackPath, "", http.StatusOK)
	if len(sources) != 3 || sources[0].ID != baseID || sources[0].Name != "原版" || sources[0].Path != mainPath || sources[0].Runtime != 600*10000000 || len(sources[0].MediaStreams) != 2 {
		t.Fatalf("expected unchanged primary followed by two versions: %+v", sources)
	}
	byPath := make(map[string]source)
	for _, src := range sources {
		if src.ItemID != id || src.ID == "" || src.Chapters == nil || len(src.MediaStreams) == 0 {
			t.Fatalf("invalid media source DTO: %+v", src)
		}
		byPath[src.Path] = src
	}
	c, u := byPath[cPath], byPath[uPath]
	if c.ID == "" || u.ID == "" || c.ID == u.ID || c.ID == baseID || u.ID == baseID || c.Name != "中文字幕" || u.Name != "无码破解" || c.Container != "mkv" || u.Container != "webm" || c.Runtime != 0 || u.Runtime != 0 || len(c.MediaStreams) != 1 || len(u.MediaStreams) != 1 {
		t.Fatalf("alternate versions must have distinct identity and their own media info: C=%+v U=%+v", c, u)
	}

	if plain := getList(token, "")[0]; plain.MediaSources != nil {
		t.Fatalf("default list exposed optional MediaSources: %+v", plain)
	}
	const fields = "&Fields=MediaSources"
	for _, sessionToken := range []string{token, "alternate-version-fixture-session"} {
		if sessionToken != token {
			if err := saveFixtureSession(t, a, sessionToken, 1, time.Time{}); err != nil {
				t.Fatal(err)
			}
		}
		listSources := getList(sessionToken, fields)[0].MediaSources
		if len(listSources) != 3 || listSources[0].ID != baseID {
			t.Fatalf("list MediaSources: %+v", listSources)
		}
		for _, src := range listSources {
			playURL, err := url.Parse(src.DirectStream)
			if err != nil || playURL.Query().Get("api_key") != sessionToken {
				t.Fatalf("list URL token was not attached per session: %q (%v)", src.DirectStream, err)
			}
		}
	}
	var detail item
	resp, raw := embyRaw(t, ts, http.MethodGet, "/emby/Users/1/Items/"+id, token, "")
	if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &detail) != nil || detail.ID != id || len(detail.MediaSources) != 3 || detail.MediaSources[0].ID != baseID || !detail.UserData.Favorite {
		t.Fatalf("detail: %d %s", resp.StatusCode, raw)
	}
	var latest []item
	resp, raw = embyRaw(t, ts, http.MethodGet, "/emby/Users/1/Items/Latest?Fields=MediaSources", token, "")
	if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &latest) != nil || len(latest) != 1 || latest[0].ID != id || len(latest[0].MediaSources) != 3 {
		t.Fatalf("latest: %d %s", resp.StatusCode, raw)
	}
	var parts struct{ Items []item }
	resp, raw = embyRaw(t, ts, http.MethodGet, "/emby/Videos/"+id+"/AdditionalParts", token, "")
	if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &parts) != nil || parts.Items == nil || len(parts.Items) != 0 {
		t.Fatalf("alternate source is not a sequential part: %d %s", resp.StatusCode, raw)
	}

	for _, prefix := range []string{"", "/emby"} {
		if chosen := getPlayback(http.MethodGet, prefix+playbackPath+"?MediaSourceId="+baseID, "", http.StatusOK); len(chosen) != 1 || chosen[0].ID != baseID || chosen[0].Name != "原版" {
			t.Fatalf("selected original source: %+v", chosen)
		}
	}

	for _, selection := range []struct {
		method, path, body, wantID string
	}{
		{http.MethodPost, playbackPath, mustJSON(t, map[string]string{"UserId": "1", "MediaSourceId": c.ID}), c.ID},
		{http.MethodGet, "/emby" + playbackPath + "?MediaSourceId=" + url.QueryEscape(u.ID), "", u.ID},
	} {
		if chosen := getPlayback(selection.method, selection.path, selection.body, http.StatusOK); len(chosen) != 1 || chosen[0].ID != selection.wantID {
			t.Fatalf("wrong chosen source (%+v): %+v", selection, chosen)
		}
	}
	getPlayback(http.MethodPost, playbackPath+"?MediaSourceId="+url.QueryEscape(u.ID), mustJSON(t, map[string]string{"MediaSourceId": c.ID}), http.StatusBadRequest)
	for _, prefix := range []string{"", "/emby"} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			for _, pair := range []struct{ stream, upstream string }{{sources[0].DirectStream, mainURL}, {c.DirectStream, cURL}, {u.DirectStream, uURL}} {
				r := translationCall(a, "", method, prefix+pair.stream, "")
				if r.Code != http.StatusFound || r.Header().Get("Location") != pair.upstream {
					t.Fatalf("%s %s: status=%d location=%q; want 302 %q", method, prefix+pair.stream, r.Code, r.Header().Get("Location"), pair.upstream)
				}
			}
		}
	}
	streamURL := "/Videos/" + id + "/stream?MediaSourceId="
	if r := translationCall(a, "", http.MethodGet, streamURL+url.QueryEscape(c.ID), ""); r.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous alternate stream: %d %s", r.Code, r.Body)
	}
	if r := translationCall(a, token, http.MethodGet, streamURL+"foreign-version", ""); r.Code != http.StatusNotFound || r.Header().Get("Location") != "" {
		t.Fatalf("invalid source silently fell back to main: %d %s", r.Code, r.Body)
	}
	viewer := seedFixtureUser(t, a, "alternate-versions-viewer", "password-1234", false)
	if err := updateFixtureUser(t, a, viewer.ID, store.AdminUserUpdate{LibraryIDs: new([]int64(nil))}); err != nil {
		t.Fatal(err)
	}
	const viewerToken = "alternate-versions-viewer-session"
	if err := saveFixtureSession(t, a, viewerToken, viewer.ID, time.Time{}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{streamURL, playbackPath + "?MediaSourceId="} {
		if r := translationCall(a, viewerToken, http.MethodGet, "/emby"+path+url.QueryEscape(c.ID), ""); r.Code != http.StatusNotFound || r.Header().Get("Location") != "" {
			t.Fatalf("source bypassed library authorization: %d %s", r.Code, r.Body)
		}
	}

	const position = 15 * 10000000
	progress := mustJSON(t, map[string]any{"ItemId": id, "MediaSourceId": c.ID, "PlaySessionId": "alternate-fixture-progress", "PositionTicks": position})
	if r := translationCall(a, token, http.MethodPost, "/emby/Sessions/Playing", progress); r.Code != http.StatusOK {
		t.Fatalf("report alternate playback: %d %s", r.Code, r.Body)
	}
	var resume struct{ Items []item }
	resp, raw = embyRaw(t, ts, http.MethodGet, "/Users/1/Items/Resume?Fields=MediaSources", token, "")
	if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &resume) != nil || len(resume.Items) != 1 || resume.Items[0].ID != id || len(resume.Items[0].MediaSources) != 3 || resume.Items[0].UserData.Position != position {
		t.Fatalf("resume: %d %s", resp.StatusCode, raw)
	}

	const changedURL = "https://fixture.invalid/u-new.webm"
	writeFile(t, uPath, changedURL+"\n")
	rescan()
	if r := translationCall(a, "", http.MethodGet, u.DirectStream, ""); r.Code != http.StatusFound || r.Header().Get("Location") != changedURL {
		t.Fatalf("source URL changed but stable stream ID did not resolve it: %d %s", r.Code, r.Body)
	}

	if err := os.Remove(cPath); err != nil {
		t.Fatal(err)
	}
	rescan()
	if got := getPlayback(http.MethodGet, playbackPath, "", http.StatusOK); len(got) != 2 || got[0].ID != baseID || got[1].ID != u.ID {
		t.Fatalf("remove changed surviving identity or left stale sources: %+v", got)
	}
	getPlayback(http.MethodGet, playbackPath+"?MediaSourceId="+url.QueryEscape(c.ID), "", http.StatusNotFound)
	if r := translationCall(a, "", http.MethodHead, c.DirectStream, ""); r.Code != http.StatusNotFound || r.Header().Get("Location") != "" {
		t.Fatalf("removed source still plays or fell back: %d %s", r.Code, r.Body)
	}
	if got := getList(token, fields)[0].MediaSources; len(got) != 2 || got[1].ID != u.ID {
		t.Fatalf("list still advertises removed source: %+v", got)
	}

	// A real source ID must not select a source belonging to a different item.
	other := filepath.Join(root, "Other.strm")
	writeFile(t, other, "https://fixture.invalid/other.mp4\n")
	writeFile(t, filepath.Join(root, "Other.nfo"), `<movie><title>Other</title></movie>`)
	rescan()
	otherID, err := a.db.MovieIDByPath(other)
	if err != nil {
		t.Fatal(err)
	}
	foreign := "/emby/videos/" + strconv.FormatInt(otherID, 10) + "/stream.mp4?MediaSourceId=" + url.QueryEscape(u.ID)
	if r := translationCall(a, token, http.MethodGet, foreign, ""); r.Code != http.StatusNotFound || r.Header().Get("Location") != "" {
		t.Fatalf("source crossed item boundary: %d %s", r.Code, r.Body)
	}
	// The historical mediasource_<movieID> identifies the unmarked file, not
	// whatever happens to be default after it is removed.
	if err := os.Remove(mainPath); err != nil {
		t.Fatal(err)
	}
	result, err := scanner.ScanWithOptions(t.Context(), a.db, library, scanner.ScanOptions{Mode: scanner.ScanModeIncremental}, nil)
	if err != nil || result.Incomplete {
		t.Fatalf("remove historical anchor: %+v %v", result, err)
	}
	if got := getPlayback(http.MethodGet, playbackPath, "", http.StatusOK); len(got) != 1 || got[0].ID != u.ID || got[0].Path != uPath || len(got[0].MediaStreams) != 1 {
		t.Fatalf("anchor deletion changed surviving version identity or inherited anchor streams: %+v", got)
	}
	getPlayback(http.MethodGet, playbackPath+"?MediaSourceId="+url.QueryEscape(baseID), "", http.StatusNotFound)
	if r := translationCall(a, "", http.MethodGet, sources[0].DirectStream, ""); r.Code != http.StatusNotFound || r.Header().Get("Location") != "" {
		t.Fatalf("legacy anchor source ID was reassigned: %d %s", r.Code, r.Body)
	}
	if r := translationCall(a, "", http.MethodGet, u.DirectStream, ""); r.Code != http.StatusFound || r.Header().Get("Location") != changedURL {
		t.Fatalf("surviving source after anchor removal: %d %s", r.Code, r.Body)
	}
}

// A version group is an item, not a particular playable file. Derived labels
// are scoped like ordinary tags and sorted before pagination, not after it.
func TestAnchorlessVersionTagsAndDefaultRemovalEmbyAPI(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "ABC-456")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const nfo = `<movie><title>Anchorless</title><tag>Alpha</tag><tag>Zeta</tag><custom>keep</custom></movie>`
	nfoPath := filepath.Join(dir, "ABC-456.nfo")
	writeFile(t, nfoPath, nfo)
	marks := map[string]string{
		filepath.Join(dir, "ABC-456-C.strm"):  "中文字幕",
		filepath.Join(dir, "ABC-456-UC.strm"): "中文无码",
		filepath.Join(dir, "ABC-456-U.strm"):  "无码破解",
	}
	upstreams := make(map[string]string)
	for path := range marks {
		upstreams[path] = "https://fixture.invalid/" + filepath.Base(path) + ".mp4"
		writeFile(t, path, upstreams[path]+"\n")
	}
	a, ts, token := newProbeTestApp(t, root)
	rememberFixturePassword(t, a, 1, "password-1234")
	library := onlyLibrary(t, a)
	type entity struct{ ID, Name string }
	type source struct {
		ID, Path, Name string
		DirectStream   string `json:"DirectStreamUrl"`
	}
	type movieItem struct {
		ID, Name     string
		Tags         []string
		TagItems     []entity
		MediaSources []source
		UserData     struct {
			Favorite bool  `json:"IsFavorite"`
			Position int64 `json:"PlaybackPositionTicks"`
		}
	}
	type itemList struct {
		Items []movieItem
		Total int `json:"TotalRecordCount"`
	}
	get := func(path, credential string, dst any) {
		t.Helper()
		resp, raw := embyRaw(t, ts, http.MethodGet, path, credential, "")
		if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, dst) != nil {
			t.Fatalf("GET %s: %d %s", path, resp.StatusCode, raw)
		}
	}
	listPath := "/emby/Users/1/Items?IncludeItemTypes=Movie&Fields=MediaSources,Tags"
	var id string
	getMovie := func() movieItem {
		t.Helper()
		var list itemList
		get(listPath, token, &list)
		if list.Total != 1 || len(list.Items) != 1 || list.Items[0].Name != "Anchorless" || (id != "" && list.Items[0].ID != id) {
			t.Fatalf("one stable item expected: %+v (id=%s)", list, id)
		}
		return list.Items[0]
	}
	initial := getMovie()
	id = initial.ID
	if id == "" || len(initial.MediaSources) != 3 {
		t.Fatalf("anchorless group must have three playable sources: %+v", initial)
	}
	checkItemTags := func(item movieItem, want ...string) {
		t.Helper()
		expected := slices.Clone(want)
		tags := slices.Clone(item.Tags)
		slices.Sort(expected)
		slices.Sort(tags)
		if !slices.Equal(tags, expected) || len(item.TagItems) != len(want) {
			t.Fatalf("movie tags: got %v / %+v want %v", item.Tags, item.TagItems, want)
		}
		var names []string
		for _, e := range item.TagItems {
			if e.ID != entityId("Tag", e.Name) {
				t.Fatalf("noncanonical tag entity: %+v", e)
			}
			names = append(names, e.Name)
		}
		slices.Sort(names)
		if !slices.Equal(names, expected) {
			t.Fatalf("tag entities: got %v want %v", names, expected)
		}
	}
	checkTags := func(path, credential string, total int, want ...string) {
		t.Helper()
		var result struct {
			Items []entity
			Total int `json:"TotalRecordCount"`
		}
		get(path, credential, &result)
		names := make([]string, 0, len(result.Items))
		for _, e := range result.Items {
			if e.ID != entityId("Tag", e.Name) {
				t.Fatalf("noncanonical tag entity: %+v", e)
			}
			names = append(names, e.Name)
		}
		if result.Total != total || !slices.Equal(names, want) {
			t.Fatalf("%s: got %v (total %d), want %v (total %d)", path, names, result.Total, want, total)
		}
	}
	checkFilter := func(tag string, want int) {
		t.Helper()
		for _, q := range []string{"&Tags=" + url.QueryEscape(tag), "&TagIds=" + url.QueryEscape(entityId("Tag", tag))} {
			var list itemList
			get(listPath+q, token, &list)
			if list.Total != want || len(list.Items) != want || (want == 1 && list.Items[0].ID != id) {
				t.Fatalf("filter %s: %+v, want %d", q, list, want)
			}
		}
	}
	checkItemTags(initial, "Alpha", "Zeta", "中文字幕", "中文无码", "无码破解")
	var detail movieItem
	get("/Users/1/Items/"+id, token, &detail)
	checkItemTags(detail, "Alpha", "Zeta", "中文字幕", "中文无码", "无码破解")
	for _, prefix := range []string{"", "/emby"} {
		checkTags(prefix+"/Tags", token, 5, "中文字幕", "中文无码", "无码破解", "Alpha", "Zeta")
		checkTags(prefix+"/Tags?SortOrder=Descending", token, 5, "中文字幕", "中文无码", "无码破解", "Zeta", "Alpha")
		checkTags(prefix+"/Tags?StartIndex=1&Limit=2", token, 5, "中文无码", "无码破解")
		checkTags(prefix+"/Tags?SearchTerm="+url.QueryEscape("中文"), token, 2, "中文字幕", "中文无码")
		checkTags(prefix+"/Items?IncludeItemTypes=Tag&Limit=1", token, 5, "中文字幕")
	}
	for _, mark := range marks {
		checkFilter(mark, 1)
	}
	viewer := seedFixtureUser(t, a, "derived-tag-viewer", "password-1234", false)
	if err := updateFixtureUser(t, a, viewer.ID, store.AdminUserUpdate{LibraryIDs: new([]int64(nil))}); err != nil {
		t.Fatal(err)
	}
	const viewerToken = "derived-tag-viewer-session"
	if err := saveFixtureSession(t, a, viewerToken, viewer.ID, time.Time{}); err != nil {
		t.Fatal(err)
	}
	checkTags("/emby/Tags", viewerToken, 0)
	if r := translationCall(a, token, http.MethodPost, "/Users/1/FavoriteItems/"+id, ""); r.Code != http.StatusOK {
		t.Fatalf("favorite: %d %s", r.Code, r.Body)
	}
	const position = 17 * 10000000
	progress := mustJSON(t, map[string]any{"ItemId": id, "MediaSourceId": initial.MediaSources[0].ID, "PlaySessionId": "anchorless-progress", "PositionTicks": position})
	if r := translationCall(a, token, http.MethodPost, "/emby/Sessions/Playing", progress); r.Code != http.StatusOK {
		t.Fatalf("start playback: %d %s", r.Code, r.Body)
	}
	rescan := func() {
		t.Helper()
		result, err := scanner.ScanWithOptions(t.Context(), a.db, library, scanner.ScanOptions{Mode: scanner.ScanModeIncremental}, nil)
		if err != nil || result.Incomplete {
			t.Fatalf("incremental scan: %+v, %v", result, err)
		}
	}
	// Remove the current default twice, leaving a single marked source. Every
	// previously issued surviving MediaSourceId (including the promoted default)
	// must still identify its original file, regardless of its current position.
	current := initial
	for len(current.MediaSources) > 1 {
		removed := current.MediaSources[0]
		if err := os.Remove(removed.Path); err != nil {
			t.Fatal(err)
		}
		removedTag := marks[removed.Path]
		if removedTag == "" {
			t.Fatalf("unexpected selected path %q", removed.Path)
		}
		delete(marks, removed.Path)
		rescan()
		next := getMovie()
		if len(next.MediaSources) != len(current.MediaSources)-1 || !next.UserData.Favorite || next.UserData.Position != position {
			t.Fatalf("default removal lost group or user data: %+v", next)
		}
		want := []string{"Alpha", "Zeta"}
		for _, mark := range marks {
			want = append(want, mark)
		}
		checkItemTags(next, want...)
		checkFilter(removedTag, 0)
		for _, src := range next.MediaSources {
			idx := slices.IndexFunc(initial.MediaSources, func(old source) bool { return old.Path == src.Path })
			if idx < 0 || src.ID != initial.MediaSources[idx].ID {
				t.Fatalf("source ID changed on promotion: %+v (initial %+v)", src, initial.MediaSources)
			}
			r := translationCall(a, "", http.MethodGet, initial.MediaSources[idx].DirectStream, "")
			if r.Code != http.StatusFound || r.Header().Get("Location") != upstreams[src.Path] {
				t.Fatalf("old source URL no longer selects survivor: %d %q", r.Code, r.Header().Get("Location"))
			}
		}
		if r := translationCall(a, "", http.MethodGet, removed.DirectStream, ""); r.Code != http.StatusNotFound || r.Header().Get("Location") != "" {
			t.Fatalf("removed default ID was reassigned: %d %s", r.Code, r.Body)
		}
		if r := translationCall(a, token, http.MethodGet, "/emby/Videos/"+id+"/stream", ""); r.Code != http.StatusFound || r.Header().Get("Location") != upstreams[next.MediaSources[0].Path] {
			t.Fatalf("unspecified source did not use new default: %d %s", r.Code, r.Body)
		}
		current = next
	}
	for _, remaining := range marks {
		checkTags("/emby/Tags", token, 3, remaining, "Alpha", "Zeta")
	}
	// An unmarked version added later must not displace a still-playable default.
	anchor := filepath.Join(dir, "ABC-456.strm")
	writeFile(t, anchor, "https://fixture.invalid/anchor.mp4\n")
	rescan()
	withAnchor := getMovie()
	if len(withAnchor.MediaSources) != 2 || withAnchor.MediaSources[0].ID != current.MediaSources[0].ID || withAnchor.MediaSources[0].Name != marks[current.MediaSources[0].Path] || withAnchor.MediaSources[1].Path != anchor || withAnchor.MediaSources[1].Name != "原版" {
		t.Fatalf("adding an unmarked source displaced the existing default: %+v", withAnchor)
	}
	for _, remaining := range marks {
		checkItemTags(withAnchor, "Alpha", "Zeta", remaining)
	}
	// A recognized group must not forget its identity when an unmarked file
	// is its only member, even if that file is later replaced in one scan.
	if err := os.Remove(current.MediaSources[0].Path); err != nil {
		t.Fatal(err)
	}
	rescan()
	onlyAnchor := getMovie()
	if len(onlyAnchor.MediaSources) != 1 || onlyAnchor.MediaSources[0].Path != anchor {
		t.Fatalf("expected unmarked source alone: %+v", onlyAnchor)
	}
	checkItemTags(onlyAnchor, "Alpha", "Zeta")
	if err := os.Remove(anchor); err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(dir, "ABC-456 - 4K.strm")
	writeFile(t, replacement, "https://fixture.invalid/4k.mp4\n")
	rescan()
	if item := getMovie(); len(item.MediaSources) != 1 || item.MediaSources[0].Path != replacement || !item.UserData.Favorite || item.UserData.Position != position {
		t.Fatalf("replacing all files lost group identity or user data: %+v", item)
	}
	if raw, err := os.ReadFile(nfoPath); err != nil || string(raw) != nfo {
		t.Fatalf("scan changed shared NFO: %q (%v)", raw, err)
	}
}
