package server

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
)

func TestLibraryAutoScrapeSettingsRoundTrip(t *testing.T) {
	app, firstDir := detailTestApp(t, t.TempDir(), "<movie/>")
	ts, token := detailServer(t, app)
	first, err := app.db.AddLibrary("first", firstDir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := app.db.AddLibrary("second", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/admin/libraries/" + strconv.FormatInt(first.ID, 10) + "/auto-scrape"
	request := func(method, endpoint, body, credential string, want int) []byte {
		t.Helper()
		resp, raw := embyRaw(t, ts, method, endpoint, credential, body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, endpoint, resp.StatusCode, want, raw)
		}
		return raw
	}
	assertSetting := func(method, body string, enabled bool) {
		t.Helper()
		raw := request(method, path, body, token, http.StatusOK)
		var got struct {
			LibraryID int64 `json:"library_id"`
			Enabled   *bool `json:"enabled"`
		}
		if err := json.Unmarshal(raw, &got); err != nil || got.LibraryID != first.ID || got.Enabled == nil || *got.Enabled != enabled {
			t.Fatalf("%s setting = %s, want library %d enabled=%t (decode: %v)", method, raw, first.ID, enabled, err)
		}
	}
	assertSetting(http.MethodGet, "", false)
	viewer := viewerToken(t, ts, token)
	request(http.MethodPut, path, `{"enabled":true}`, viewer, http.StatusForbidden)
	assertSetting(http.MethodGet, "", false)
	assertSetting(http.MethodPut, `{"enabled":true}`, true)
	for _, invalid := range []string{`{}`, `{"enabled":null}`, `{"enabled":"false"}`, `{"enabled":false,"other":true}`} {
		request(http.MethodPut, path, invalid, token, http.StatusBadRequest)
	}
	assertSetting(http.MethodGet, "", true)

	raw := request(http.MethodGet, "/api/admin/libraries", "", token, http.StatusOK)
	var list struct {
		Items []struct {
			ID            int64 `json:"Id"`
			AutoScrapeNew *bool `json:"auto_scrape_new"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	want := map[int64]bool{first.ID: true, second.ID: false}
	for _, lib := range list.Items {
		enabled, ok := want[lib.ID]
		if !ok || lib.AutoScrapeNew == nil || *lib.AutoScrapeNew != enabled {
			t.Fatalf("unexpected scoped setting: %s", raw)
		}
		delete(want, lib.ID)
	}
	if len(want) != 0 {
		t.Fatalf("missing libraries: %v", want)
	}
	assertSetting(http.MethodPut, `{"enabled":false}`, false)
	assertSetting(http.MethodGet, "", false)
}
