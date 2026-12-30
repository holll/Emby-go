package server

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"emby-go/internal/cache"
	"emby-go/internal/config"
	"emby-go/internal/store"
)

// 凭据有效但账户已删除时必须 401，不能借用 administrators 旧行或空库管理员身份。
func TestAuthFailsClosedWhenTokenUserIsGone(t *testing.T) {
	a, err := newApp(config.Config{DBPath: filepath.Join(t.TempDir(), "closed.db")}, cache.NewMemory(16))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	seedOwner(t, a)
	const token = "orphan-session"
	u, err := createFixtureUser(t, a, "deleted-viewer", "viewer-password-1", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveFixtureSession(t, a, token, u.ID, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := a.db.AdminDeleteUser(1, u.ID, fixtureAdminProof(t, a, 1)); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/admin/settings", nil)
	req.Header.Set("X-Emby-Token", token)
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("orphan token status=%d body=%s", w.Code, w.Body.String())
	}
}

// 旧 administrators 行即使还在，也不能接受已从 users 改掉的旧口令。
func TestAuthDoesNotFallBackToLegacyAdministratorPassword(t *testing.T) {
	a, err := newApp(config.Config{DBPath: filepath.Join(t.TempDir(), "legacy.db")}, cache.NewMemory(16))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := initializeFixtureAdministrator(t, a, "admin", "old-password-123"); err != nil {
		t.Fatal(err)
	}
	fixture, err := sql.Open("sqlite", a.cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	if _, err := fixture.Exec(`INSERT INTO administrators(id,username,password_hash,created_at)
		SELECT id,name,password_hash,created_at FROM users WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if err := updateFixtureUser(t, a, 1, store.AdminUserUpdate{Password: new("new-password-456")}); err != nil {
		t.Fatal(err)
	}
	var oldRows int
	if err := fixture.QueryRow(`SELECT COUNT(*) FROM administrators a JOIN users u ON u.id=a.id WHERE a.id=1 AND a.password_hash<>u.password_hash`).Scan(&oldRows); err != nil || oldRows != 1 {
		t.Fatalf("expected a retained legacy password: rows=%d err=%v", oldRows, err)
	}
	login := func(pw string) int {
		body := `{"Username":"admin","Pw":"` + pw + `"}`
		req := httptest.NewRequest(http.MethodPost, "/Users/AuthenticateByName", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, req)
		return w.Code
	}
	if code := login("old-password-123"); code != http.StatusUnauthorized {
		t.Fatalf("旧口令被接受: %d", code)
	}
	if code := login("new-password-456"); code != http.StatusOK {
		t.Fatalf("新口令登录失败: %d", code)
	}
}
