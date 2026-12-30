package server

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"emby-go/internal/cache"
	"emby-go/internal/config"
	"emby-go/internal/logging"
	"github.com/gin-gonic/gin"
)

func TestAppRequestLog(t *testing.T) {
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	for _, debug := range []bool{false, true} {
		var app, requests bytes.Buffer
		logging.SetupTo(&app, debug)
		r := gin.New()
		r.Use(appRequestLog)
		r.Use(requestDiagnostics(debug, &requests, &app)...)
		r.GET("/Items/:id/Images/:type", func(c *gin.Context) { c.String(200, "canary-response") })
		r.POST("/api/admin/items/:id/scrape", func(c *gin.Context) {
			_ = c.Error(errors.New("canary-error"))
			c.Header("Location", "https://example.test/canary-location")
			c.Status(202)
		})
		r.DELETE("/api/admin/apikeys/:key", func(c *gin.Context) { c.AbortWithStatus(401) })
		r.GET("/api/admin/tasks", func(c *gin.Context) { panic("canary-panic") })
		for _, tc := range []struct {
			method, path, route, level string
			status                     int
		}{
			{"GET", "/Items/canary-id/Images/Primary", "/Items/:id/Images/:type", "INFO", 200},
			{"POST", "/api/admin/items/canary-id/scrape", "/api/admin/items/:id/scrape", "INFO", 202},
			{"DELETE", "/api/admin/apikeys/canary-key", "/api/admin/apikeys/:key", "WARN", 401},
			{"GET", "/canary-unknown", "[unmatched]", "WARN", 404},
			{"GET", "/api/admin/tasks", "/api/admin/tasks", "ERROR", 500},
		} {
			app.Reset()
			requests.Reset()
			req := httptest.NewRequest(tc.method, tc.path+"?api_key=canary-query", strings.NewReader("canary-body"))
			req.Header.Set("Authorization", "Bearer canary-header")
			req.Header.Set("Cookie", "session=canary-cookie")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			got := app.String()
			want := fmt.Sprintf("method=%s route=%s status=%d elapsed=", tc.method, tc.route, tc.status)
			if w.Code != tc.status || strings.Count(got, "HTTP 请求完成") != 1 || !strings.Contains(got, "level="+tc.level) || !strings.Contains(got, want) || strings.Contains(got, "canary-") {
				t.Fatalf("debug=%t request=%s status=%d app=%s", debug, tc.path, w.Code, got)
			}
			if tc.status == 200 && !debug && requests.Len() != 0 {
				t.Fatalf("ordinary request log no longer skips successful images: %s", &requests)
			}
		}
	}
}

func TestAppRequestLogOnDisk(t *testing.T) {
	dir := diskLogsFixtureDir(t)
	a, token := logsTestApp(t)
	a.startupWG.Wait()
	writer := logging.NewDailyWriter(dir, "app", io.Discard)
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous); writer.Close() })
	logging.SetupTo(writer, false)
	for _, tc := range []struct {
		path, token string
		status      int
	}{
		{"/api/admin/tasks", token, 200},
		{"/api/admin/probe/media/progress", token, 200},
		{"/emby/Items/1/PlaybackInfo", "", 401},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path+"?probe=canary-query", nil)
		req.Header.Set("X-Emby-Token", tc.token)
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Fatalf("%s: status=%d", tc.path, w.Code)
		}
	}
	page, err := logging.ReadRawLogs("app", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"route=/api/admin/tasks status=200", "route=/api/admin/probe/media/progress status=200", "route=/emby/Items/:id/PlaybackInfo status=401"} {
		if !strings.Contains(page.Text, want) {
			t.Fatalf("missing %q in app log: %s", want, page.Text)
		}
	}
	if strings.Contains(page.Text, token) || strings.Contains(page.Text, "canary-query") {
		t.Fatal("request credentials or query copied to app log")
	}
}

func TestDiagnosticRequestCopies(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	for _, status := range []int{200, 401, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var output bytes.Buffer
			r := gin.New()
			r.Use(requestLoggerTo(&output), requestRecoveryTo(&output))
			const body = `{"Password":"canary-body"}`
			const target = "/api/admin/apikeys/canary-path?token=canary-query&Signature=canary-signature&canary-key=x&Limit=canary-number&Static=canary-bool"
			r.DELETE("/api/admin/apikeys/:key", func(c *gin.Context) {
				if c.Param("key") != "canary-path" || c.Request.RequestURI != target || c.GetHeader("Authorization") != "Bearer canary-auth" || c.GetHeader("Cookie") != "sid=canary-cookie" || c.GetHeader("X-Private") != "canary-header" {
					t.Error("logger changed request")
				}
				b, err := io.ReadAll(c.Request.Body)
				if err != nil || string(b) != body {
					t.Errorf("body changed: %s err=%v", b, err)
				}
				_ = c.Error(errors.New("canary-error"))
				c.Status(status)
			})
			req := httptest.NewRequest(http.MethodDelete, target, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer canary-auth")
			req.Header.Set("Cookie", "sid=canary-cookie")
			req.Header.Set("X-Private", "canary-header")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			got := output.String()
			if w.Code != status || !strings.Contains(got, fmt.Sprintf("%q", target)) || !strings.Contains(got, "[GIN]") || !strings.Contains(got, "error=true") {
				t.Fatalf("status=%d log=%s", w.Code, got)
			}
			for _, secret := range []string{"canary-body", "canary-auth", "canary-cookie", "canary-header", "canary-error"} {
				if strings.Contains(got, secret) {
					t.Errorf("non-URL value leaked: %s", secret)
				}
			}
		})
	}
}

type diagnosticUnreadBody struct{ reads int }

func (b *diagnosticUnreadBody) Read([]byte) (int, error) {
	b.reads++
	return 0, errors.New("canary-body-read-error")
}
func (b *diagnosticUnreadBody) Close() error { return nil }

func TestDiagnosticPanicAndUnreadBody(t *testing.T) {
	var output bytes.Buffer
	r := gin.New()
	r.Use(requestLoggerTo(&output), requestRecoveryTo(&output))
	r.POST("/Users/AuthenticateByName", func(c *gin.Context) { panic("canary-panic") })
	body := &diagnosticUnreadBody{}
	req := httptest.NewRequest("POST", "/Users/AuthenticateByName?token=canary-query", body)
	req.Header.Set("Authorization", "Bearer canary-header")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if body.reads != 0 || w.Code != 500 || !strings.Contains(output.String(), "/Users/AuthenticateByName?token=canary-query") || strings.Contains(output.String(), "canary-panic") || strings.Contains(output.String(), "canary-header") || strings.Contains(output.String(), "canary-body-read-error") || !strings.Contains(output.String(), "[PANIC]") {
		t.Fatalf("reads=%d status=%d log=%s", body.reads, w.Code, output.String())
	}
}

func TestNoRouteLogsFullURIWithoutPersistence(t *testing.T) {
	a, _, _ := authorityApp(t)
	var output bytes.Buffer
	r := gin.New()
	r.Use(requestLoggerTo(&output))
	r.NoRoute(a.noRoute)
	for range 20 {
		body := &diagnosticUnreadBody{}
		req := httptest.NewRequest("POST", "/Users/canary-path/Unimplemented?token=canary-query&canary-key=x&Limit=10", body)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != 404 || body.reads != 0 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("404 status=%d reads=%d", w.Code, body.reads)
		}
	}
	logged := output.String()
	if !strings.Contains(logged, "/Users/canary-path/Unimplemented?token=canary-query&canary-key=x&Limit=10") {
		t.Fatalf("log misses original URI: %s", logged)
	}
	if strings.Contains(logged, "canary-body-read-error") {
		t.Fatalf("body was read: %s", logged)
	}
}

type lockedDiagnosticBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (w *lockedDiagnosticBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buffer.Write(p)
}
func (w *lockedDiagnosticBuffer) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buffer.String()
}

func TestDiagnosticAPIKeyBusinessEvents(t *testing.T) {
	var output lockedDiagnosticBuffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	a, _, path := authorityApp(t)
	seedOwner(t, a)
	// A short legacy fixture key must not be printed in full by prefix logging.
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("INSERT INTO api_keys(key,name,created_at,stable_id) VALUES('canary','fixture','2026-10-17T00:00:00Z','0123456789abcdef0123456789abcdef')"); err != nil {
		t.Fatal(err)
	}
	if err := saveFixtureSession(t, a, "fixture-log-auth", 1, time.Time{}); err != nil {
		t.Fatal(err)
	}
	h := a.Handler()
	req := httptest.NewRequest("POST", "/api/admin/apikeys", strings.NewReader(`{"name":"canary-pasted-secret"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Emby-Token", "fixture-log-auth")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var created struct {
		Key string `json:"key"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &created) != nil || created.Key == "" {
		t.Fatalf("create status=%d body=%s", w.Code, w.Body.String())
	}
	for _, key := range []string{created.Key, "canary"} {
		req := httptest.NewRequest("DELETE", "/api/admin/apikeys/"+key, nil)
		req.Header.Set("X-Emby-Token", "fixture-log-auth")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 204 {
			t.Fatalf("delete status=%d", w.Code)
		}
	}
	if _, valid, err := a.db.APIKeyUser(created.Key); err != nil || valid {
		t.Fatalf("delete did not revoke: %t %v", valid, err)
	}
	if got := output.String(); strings.Contains(got, "canary") || strings.Contains(got, created.Key[:min(8, len(created.Key))]) || !strings.Contains(got, "创建 API 密钥") || !strings.Contains(got, "删除 API 密钥") {
		t.Fatalf("business event leaked or missing: %s", got)
	}
}

func TestDebugUsesSafeFrameworkMode(t *testing.T) {
	a, err := newApp(config.Config{DBPath: t.TempDir() + "/debug.db", Debug: true}, cache.NewMemory(16))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if gin.Mode() != gin.ReleaseMode {
		t.Fatal("framework debug can print raw redirect URLs before middleware")
	}
	// Trailing-slash redirect remains enabled; only unsafe framework printing stops.
	req := httptest.NewRequest("POST", "/api/admin/apikeys/?token=canary-redirect", nil)
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusTemporaryRedirect {
		t.Fatalf("redirect behavior changed: %d body=%s", w.Code, w.Body.String())
	}
}
