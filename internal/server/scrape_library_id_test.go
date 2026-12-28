package server

import (
	"net/http"
	"testing"
)

func TestScrapeLibraryIDRejectsInvalidScope(t *testing.T) {
	app, ts, token := contractEnv(t)
	cases := []struct {
		name string
		path string
		body string
	}{
		{name: "scrape query text", path: "/api/admin/scrape/run?library_id=not-a-number", body: `{}`},
		{name: "scrape query negative", path: "/api/admin/scrape/run?library_id=-1", body: `{}`},
		{name: "scrape query overflow", path: "/api/admin/scrape/run?library_id=9223372036854775808", body: `{}`},
		{name: "scrape body negative", path: "/api/admin/scrape/run", body: `{"library_id":-1}`},
		{name: "avatars query text", path: "/api/admin/scrape/avatars?library_id=not-a-number", body: `{}`},
		{name: "avatars query negative", path: "/api/admin/scrape/avatars?library_id=-1", body: `{}`},
		{name: "avatars query overflow", path: "/api/admin/scrape/avatars?library_id=9223372036854775808", body: `{}`},
		{name: "avatars body negative", path: "/api/admin/scrape/avatars", body: `{"library_id":-1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, raw := embyRaw(t, ts, http.MethodPost, tc.path, token, tc.body)
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
			}
			app.scrapeTaskMu.RLock()
			running := app.scrapeStatus.Running
			app.scrapeTaskMu.RUnlock()
			if running {
				t.Fatal("invalid library_id started a scrape task")
			}
		})
	}
}
