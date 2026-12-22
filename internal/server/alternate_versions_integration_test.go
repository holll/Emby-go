package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"emby-go/internal/scanner"
	"emby-go/internal/store"
)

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
	if sources := getPlayback(http.MethodGet, playbackPath, "", http.StatusOK); len(sources) != 1 || sources[0].ID != baseID {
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
	if len(sources) != 3 || sources[0].ID != baseID || sources[0].Path != mainPath || sources[0].Runtime != 600*10000000 || len(sources[0].MediaStreams) != 2 {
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
	if c.ID == "" || u.ID == "" || c.ID == u.ID || c.ID == baseID || u.ID == baseID || c.Name != "C" || u.Name != "U" || c.Container != "mkv" || u.Container != "webm" || c.Runtime != 0 || u.Runtime != 0 || len(c.MediaStreams) != 1 || len(u.MediaStreams) != 1 {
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
}
