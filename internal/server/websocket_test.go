package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"emby-go/internal/store"
)

var errWSReadTimeout = errors.New("websocket read timed out")

func embyWSURL(serverURL, path, query string) string {
	u, err := url.Parse(serverURL)
	if err != nil {
		panic(err)
	}
	u.Scheme = "ws"
	u.Path = path
	u.RawQuery = query
	return u.String()
}

func mustDialEmbyWS(t *testing.T, serverURL, path, query string, header http.Header) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var opts *websocket.DialOptions
	if header != nil {
		opts = &websocket.DialOptions{HTTPHeader: header}
	}
	conn, resp, err := websocket.Dial(ctx, embyWSURL(serverURL, path, query), opts)
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("dial %s: %v (status=%d)", path, err, status)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

func expectEmbyWSRejected(t *testing.T, serverURL, path, query string, wantStatus int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, embyWSURL(serverURL, path, query), nil)
	if conn != nil {
		_ = conn.CloseNow()
	}
	if err == nil {
		t.Fatalf("dial %s succeeded, want HTTP %d", path, wantStatus)
	}
	if resp == nil {
		t.Fatalf("dial %s failed without HTTP response: %v", path, err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != wantStatus {
		t.Fatalf("dial %s status=%d want=%d body=%s", path, resp.StatusCode, wantStatus, body)
	}
	if wantStatus == http.StatusUnauthorized && !strings.Contains(string(body), `"AUTH_INVALID"`) {
		t.Fatalf("dial %s 401 body=%s", path, body)
	}
}

func readWSFrame(t *testing.T, conn *websocket.Conn, timeout time.Duration) (websocket.MessageType, []byte, error) {
	t.Helper()
	type result struct {
		typ  websocket.MessageType
		data []byte
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		typ, data, err := conn.Read(context.Background())
		ch <- result{typ: typ, data: data, err: err}
	}()
	select {
	case r := <-ch:
		return r.typ, r.data, r.err
	case <-time.After(timeout):
		return 0, nil, errWSReadTimeout
	}
}

// expectNoWSFrame consumes an idle window and then closes the connection. The
// pending client read is released by CloseNow, so callers must not reuse conn.
func expectNoWSFrame(t *testing.T, conn *websocket.Conn, timeout time.Duration) {
	t.Helper()
	typ, data, err := readWSFrame(t, conn, timeout)
	if err == nil {
		t.Fatalf("unexpected websocket frame type=%v data=%s", typ, data)
	}
	if !errors.Is(err, errWSReadTimeout) {
		t.Fatalf("websocket closed while checking for silence: %v", err)
	}
	_ = conn.CloseNow()
}

func expectWSClosed(t *testing.T, conn *websocket.Conn, timeout time.Duration) {
	t.Helper()
	typ, data, err := readWSFrame(t, conn, timeout)
	if err == nil {
		t.Fatalf("websocket delivered frame after credential invalidation type=%v data=%s", typ, data)
	}
	if errors.Is(err, errWSReadTimeout) {
		t.Fatal("websocket stayed open after credential invalidation")
	}
}

func readUserDataChanged(t *testing.T, conn *websocket.Conn) (string, map[string]any) {
	t.Helper()
	typ, data, err := readWSFrame(t, conn, 3*time.Second)
	if err != nil {
		t.Fatalf("read UserDataChanged: %v", err)
	}
	if typ != websocket.MessageText {
		t.Fatalf("UserDataChanged frame type=%v want text", typ)
	}
	var msg struct {
		MessageType string `json:"MessageType"`
		Data        struct {
			UserID       string           `json:"UserId"`
			UserDataList []map[string]any `json:"UserDataList"`
		} `json:"Data"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		t.Fatalf("decode UserDataChanged: %v body=%s", err, data)
	}
	if msg.MessageType != "UserDataChanged" {
		t.Fatalf("MessageType=%q want UserDataChanged body=%s", msg.MessageType, data)
	}
	if len(msg.Data.UserDataList) != 1 {
		t.Fatalf("UserDataList len=%d want 1 body=%s", len(msg.Data.UserDataList), data)
	}
	return msg.Data.UserID, msg.Data.UserDataList[0]
}

func waitWSClientCount(t *testing.T, a *App, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		a.ws.mu.Lock()
		got := 0
		for _, set := range a.ws.clients {
			got += len(set)
		}
		a.ws.mu.Unlock()
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("websocket clients=%d want=%d", got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func firstContractMovieID(t *testing.T, ts *httptest.Server, token string) string {
	t.Helper()
	resp, raw := embyRaw(t, ts, http.MethodGet, "/Items?Limit=1", token, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /Items status=%d body=%s", resp.StatusCode, raw)
	}
	var body struct {
		Items []struct {
			ID string `json:"Id"`
		} `json:"Items"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode /Items: %v body=%s", err, raw)
	}
	if len(body.Items) != 1 || body.Items[0].ID == "" {
		t.Fatalf("/Items returned no movie body=%s", raw)
	}
	return body.Items[0].ID
}

func createWSAPIKey(t *testing.T, a *App, token string) string {
	t.Helper()
	w := apiKeyRotationRequest(a, http.MethodPost, "/api/admin/apikeys", token, "", `{"name":"ws-test"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("create API key status=%d body=%s", w.Code, w.Body.String())
	}
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Key == "" {
		t.Fatal("created API key empty")
	}
	return created.Key
}

func addWSViewer(t *testing.T, a *App, name, token string, grantLibrary bool) store.User {
	t.Helper()
	user := seedFixtureUser(t, a, name, "fixture-pass-123", false)
	if grantLibrary {
		libraries, err := a.db.Libraries()
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]int64, 0, len(libraries))
		for _, library := range libraries {
			ids = append(ids, library.ID)
		}
		if err := updateFixtureUser(t, a, user.ID, store.AdminUserUpdate{LibraryIDs: &ids}); err != nil {
			t.Fatal(err)
		}
	}
	if err := saveFixtureSession(t, a, token, user.ID, time.Time{}); err != nil {
		t.Fatal(err)
	}
	return user
}

func TestEmbyWebSocketHandshakeAuthAndPaths(t *testing.T) {
	a, token := logsTestApp(t)
	ts := httptest.NewServer(a.Handler())
	t.Cleanup(ts.Close)

	query := "api_key=" + url.QueryEscape(token) + "&deviceId=ws-test-device"
	for _, path := range []string{"/embywebsocket", "/emby/embywebsocket"} {
		t.Run(path, func(t *testing.T) {
			conn := mustDialEmbyWS(t, ts.URL, path, query, nil)
			if err := conn.Close(websocket.StatusNormalClosure, "done"); err != nil {
				t.Fatalf("close: %v", err)
			}
		})
	}

	headerConn := mustDialEmbyWS(t, ts.URL, "/embywebsocket", "deviceId=ws-header",
		http.Header{"X-Emby-Token": []string{token}})
	if err := headerConn.Close(websocket.StatusNormalClosure, "done"); err != nil {
		t.Fatalf("header close: %v", err)
	}

	expectEmbyWSRejected(t, ts.URL, "/embywebsocket", "deviceId=ws-anon", http.StatusUnauthorized)
	expectEmbyWSRejected(t, ts.URL, "/emby/embywebsocket", "api_key=not-a-token&deviceId=ws-invalid", http.StatusUnauthorized)

	const expiredToken = "ws-expired-token"
	if err := saveFixtureSession(t, a, expiredToken, 1, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	expectEmbyWSRejected(t, ts.URL, "/embywebsocket", "api_key="+url.QueryEscape(expiredToken), http.StatusUnauthorized)

	const revokedToken = "ws-revoked-token"
	if err := saveFixtureSession(t, a, revokedToken, 1, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := a.db.DeleteAccessToken(revokedToken); err != nil {
		t.Fatal(err)
	}
	expectEmbyWSRejected(t, ts.URL, "/embywebsocket", "api_key="+url.QueryEscape(revokedToken), http.StatusUnauthorized)

	apiKey := createWSAPIKey(t, a, token)
	keyConn := mustDialEmbyWS(t, ts.URL, "/emby/embywebsocket",
		"api_key="+url.QueryEscape(apiKey)+"&deviceId=ws-key", nil)
	if err := keyConn.Close(websocket.StatusNormalClosure, "done"); err != nil {
		t.Fatalf("api key close: %v", err)
	}
	if w := apiKeyRotationRequest(a, http.MethodGet, "/api/admin/users", apiKey, "", ""); w.Code != http.StatusForbidden ||
		!strings.Contains(w.Body.String(), `"API_KEY_SCOPE"`) {
		t.Fatalf("API key escaped Emby scope: status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestEmbyWebSocketUserDataChangedIsolation(t *testing.T) {
	app, ts, adminToken := contractEnv(t)
	movieID := firstContractMovieID(t, ts, adminToken)
	viewer := addWSViewer(t, app, "ws-viewer", "ws-viewer-token", true)

	adminConn := mustDialEmbyWS(t, ts.URL, "/embywebsocket",
		"api_key="+url.QueryEscape(adminToken)+"&deviceId=admin-a", nil)
	viewerConn := mustDialEmbyWS(t, ts.URL, "/emby/embywebsocket",
		"api_key=ws-viewer-token&deviceId=viewer-a", nil)
	waitWSClientCount(t, app, 2)

	resp, raw := embyRaw(t, ts, http.MethodPost, "/Users/1/FavoriteItems/"+movieID, adminToken, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("favorite status=%d body=%s", resp.StatusCode, raw)
	}
	userID, data := readUserDataChanged(t, adminConn)
	if userID != "1" || data["ItemId"] != movieID {
		t.Fatalf("admin event user=%q data=%v", userID, data)
	}
	if favorite, _ := data["IsFavorite"].(bool); !favorite {
		t.Fatalf("admin event IsFavorite=%v", data["IsFavorite"])
	}
	expectNoWSFrame(t, viewerConn, 300*time.Millisecond)
	waitWSClientCount(t, app, 1)

	viewerConn = mustDialEmbyWS(t, ts.URL, "/embywebsocket",
		"api_key=ws-viewer-token&deviceId=viewer-b", nil)
	waitWSClientCount(t, app, 2)
	resp, raw = embyRaw(t, ts, http.MethodPost,
		"/Users/"+strconv.FormatInt(viewer.ID, 10)+"/FavoriteItems/"+movieID, "ws-viewer-token", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("viewer favorite status=%d body=%s", resp.StatusCode, raw)
	}
	userID, data = readUserDataChanged(t, viewerConn)
	if userID != strconv.FormatInt(viewer.ID, 10) || data["ItemId"] != movieID {
		t.Fatalf("viewer event user=%q data=%v", userID, data)
	}
	expectNoWSFrame(t, adminConn, 300*time.Millisecond)
}

func TestEmbyWebSocketNoEventOnFailedWriteAndInvisibleItem(t *testing.T) {
	app, ts, adminToken := contractEnv(t)
	movieID := firstContractMovieID(t, ts, adminToken)

	adminConn := mustDialEmbyWS(t, ts.URL, "/embywebsocket",
		"api_key="+url.QueryEscape(adminToken)+"&deviceId=admin-fail", nil)
	waitWSClientCount(t, app, 1)
	resp, raw := embyRaw(t, ts, http.MethodPost, "/Users/1/FavoriteItems/999999", adminToken, "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing item favorite status=%d body=%s", resp.StatusCode, raw)
	}
	expectNoWSFrame(t, adminConn, 300*time.Millisecond)

	viewer := addWSViewer(t, app, "ws-invisible", "ws-invisible-token", false)
	viewerConn := mustDialEmbyWS(t, ts.URL, "/embywebsocket",
		"api_key=ws-invisible-token&deviceId=viewer-invisible", nil)
	waitWSClientCount(t, app, 1)
	resp, raw = embyRaw(t, ts, http.MethodPost,
		"/Users/"+strconv.FormatInt(viewer.ID, 10)+"/FavoriteItems/"+movieID, "ws-invisible-token", "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("invisible item favorite status=%d body=%s", resp.StatusCode, raw)
	}
	expectNoWSFrame(t, viewerConn, 300*time.Millisecond)
}

func TestEmbyWebSocketNoEventOnNoOpWrites(t *testing.T) {
	app, ts, adminToken := contractEnv(t)
	movieID := firstContractMovieID(t, ts, adminToken)

	query := "api_key=" + url.QueryEscape(adminToken) + "&deviceId=admin-noop"
	favoriteConn := mustDialEmbyWS(t, ts.URL, "/embywebsocket", query, nil)
	waitWSClientCount(t, app, 1)
	if resp, raw := embyRaw(t, ts, http.MethodPost, "/Users/1/FavoriteItems/"+movieID, adminToken, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("first favorite status=%d body=%s", resp.StatusCode, raw)
	}
	readUserDataChanged(t, favoriteConn)
	if resp, raw := embyRaw(t, ts, http.MethodPost, "/Users/1/FavoriteItems/"+movieID, adminToken, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("second favorite status=%d body=%s", resp.StatusCode, raw)
	}
	expectNoWSFrame(t, favoriteConn, 300*time.Millisecond)
	waitWSClientCount(t, app, 0)

	playedConn := mustDialEmbyWS(t, ts.URL, "/embywebsocket", query, nil)
	waitWSClientCount(t, app, 1)
	if resp, raw := embyRaw(t, ts, http.MethodPost, "/Users/1/PlayedItems/"+movieID, adminToken, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("first played status=%d body=%s", resp.StatusCode, raw)
	}
	readUserDataChanged(t, playedConn)
	if resp, raw := embyRaw(t, ts, http.MethodPost, "/Users/1/PlayedItems/"+movieID, adminToken, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("second played status=%d body=%s", resp.StatusCode, raw)
	}
	expectNoWSFrame(t, playedConn, 300*time.Millisecond)
	waitWSClientCount(t, app, 0)

	emptyConn := mustDialEmbyWS(t, ts.URL, "/embywebsocket", query, nil)
	waitWSClientCount(t, app, 1)
	if resp, raw := embyRaw(t, ts, http.MethodPost, "/Users/1/Items/"+movieID+"/UserData", adminToken, `{}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("empty userdata status=%d body=%s", resp.StatusCode, raw)
	}
	expectNoWSFrame(t, emptyConn, 300*time.Millisecond)
	waitWSClientCount(t, app, 0)

	playbackConn := mustDialEmbyWS(t, ts.URL, "/embywebsocket", query, nil)
	waitWSClientCount(t, app, 1)
	const sessionKey = "ws-play-session"
	events := []struct {
		path string
		body string
	}{
		{"/Sessions/Playing", `{"ItemId":"` + movieID + `","PlaySessionId":"` + sessionKey + `","DeviceId":"ws-player","PositionTicks":100}`},
		{"/Sessions/Playing/Progress", `{"ItemId":"` + movieID + `","PlaySessionId":"` + sessionKey + `","DeviceId":"ws-player","PositionTicks":200}`},
		{"/Sessions/Playing/Stopped", `{"ItemId":"` + movieID + `","PlaySessionId":"` + sessionKey + `","DeviceId":"ws-player","PositionTicks":300}`},
	}
	for _, event := range events {
		if resp, raw := embyRaw(t, ts, http.MethodPost, event.path, adminToken, event.body); resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", event.path, resp.StatusCode, raw)
		}
		readUserDataChanged(t, playbackConn)
	}
	if resp, raw := embyRaw(t, ts, http.MethodPost, "/Sessions/Playing/Stopped", adminToken, events[2].body); resp.StatusCode != http.StatusOK {
		t.Fatalf("duplicate stopped status=%d body=%s", resp.StatusCode, raw)
	}
	expectNoWSFrame(t, playbackConn, 300*time.Millisecond)
}

func TestEmbyWebSocketCredentialRevalidation(t *testing.T) {
	app, ts, adminToken := contractEnv(t)
	movieID := firstContractMovieID(t, ts, adminToken)
	apiKey := createWSAPIKey(t, app, adminToken)

	const expiringToken = "ws-expiring-session"
	if err := saveFixtureSession(t, app, expiringToken, 1, time.Time{}); err != nil {
		t.Fatal(err)
	}
	sessionConn := mustDialEmbyWS(t, ts.URL, "/embywebsocket",
		"api_key="+url.QueryEscape(expiringToken)+"&deviceId=expiring", nil)
	apiConn := mustDialEmbyWS(t, ts.URL, "/emby/embywebsocket",
		"api_key="+url.QueryEscape(apiKey)+"&deviceId=api-key", nil)
	waitWSClientCount(t, app, 2)

	fixture, err := sql.Open("sqlite", app.cfg.DBPath+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.Exec("UPDATE access_tokens SET expires_at=? WHERE user_id=1", time.Now().Add(-time.Hour).Unix()); err != nil {
		fixture.Close()
		t.Fatal(err)
	}
	if err := fixture.Close(); err != nil {
		t.Fatal(err)
	}

	if resp, raw := embyRaw(t, ts, http.MethodPost, "/Users/1/FavoriteItems/"+movieID, apiKey, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("favorite with API key status=%d body=%s", resp.StatusCode, raw)
	}
	if userID, data := readUserDataChanged(t, apiConn); userID != "1" || data["ItemId"] != movieID {
		t.Fatalf("API-key event user=%q data=%v", userID, data)
	}
	expectWSClosed(t, sessionConn, 2*time.Second)
	waitWSClientCount(t, app, 1)

	const freshToken = "ws-fresh-session"
	if err := saveFixtureSession(t, app, freshToken, 1, time.Time{}); err != nil {
		t.Fatal(err)
	}
	freshConn := mustDialEmbyWS(t, ts.URL, "/embywebsocket",
		"api_key="+url.QueryEscape(freshToken)+"&deviceId=fresh", nil)
	waitWSClientCount(t, app, 2)
	if resp, raw := embyRaw(t, ts, http.MethodDelete, "/Users/1/FavoriteItems/"+movieID, freshToken, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("unfavorite status=%d body=%s", resp.StatusCode, raw)
	}
	readUserDataChanged(t, freshConn)
	readUserDataChanged(t, apiConn)

	if err := deleteFixtureAPIKey(t, app, apiKey); err != nil {
		t.Fatal(err)
	}
	if resp, raw := embyRaw(t, ts, http.MethodPost, "/Users/1/FavoriteItems/"+movieID, freshToken, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("favorite after revoke status=%d body=%s", resp.StatusCode, raw)
	}
	readUserDataChanged(t, freshConn)
	expectWSClosed(t, apiConn, 2*time.Second)
	waitWSClientCount(t, app, 1)
}

func TestEmbyWebSocketShutdownLifecycle(t *testing.T) {
	app, token := logsTestApp(t)
	ts := httptest.NewServer(app.Handler())
	t.Cleanup(ts.Close)

	query := "api_key=" + url.QueryEscape(token) + "&deviceId=shutdown"
	conn := mustDialEmbyWS(t, ts.URL, "/embywebsocket", query, nil)
	waitWSClientCount(t, app, 1)
	if err := conn.Close(websocket.StatusNormalClosure, "disconnect"); err != nil {
		t.Fatalf("close: %v", err)
	}
	waitWSClientCount(t, app, 0)

	conn = mustDialEmbyWS(t, ts.URL, "/embywebsocket", query, nil)
	waitWSClientCount(t, app, 1)
	app.BeginShutdown()
	typ, data, err := readWSFrame(t, conn, 2*time.Second)
	if err != nil {
		t.Fatalf("read ServerShuttingDown: %v", err)
	}
	if typ != websocket.MessageText {
		t.Fatalf("shutdown frame type=%v want text", typ)
	}
	var msg struct {
		MessageType string `json:"MessageType"`
		Data        any    `json:"Data"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		t.Fatalf("decode shutdown frame: %v body=%s", err, data)
	}
	if msg.MessageType != "ServerShuttingDown" || msg.Data != "" {
		t.Fatalf("shutdown frame=%s", data)
	}
	if typ, data, err := readWSFrame(t, conn, 2*time.Second); err == nil {
		t.Fatalf("connection stayed open after shutdown frame type=%v data=%s", typ, data)
	} else if errors.Is(err, errWSReadTimeout) {
		t.Fatal("connection stayed open after shutdown frame")
	}
	waitWSClientCount(t, app, 0)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := app.WaitBackground(ctx); err != nil {
		t.Fatalf("WaitBackground: %v", err)
	}
	expectEmbyWSRejected(t, ts.URL, "/embywebsocket", query, http.StatusServiceUnavailable)
}

func TestEmbyWebSocketRejectsOversizedInboundMessage(t *testing.T) {
	a, token := logsTestApp(t)
	ts := httptest.NewServer(a.Handler())
	t.Cleanup(ts.Close)
	conn := mustDialEmbyWS(t, ts.URL, "/embywebsocket",
		"api_key="+url.QueryEscape(token)+"&deviceId=oversize", nil)
	waitWSClientCount(t, a, 1)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, bytes.Repeat([]byte("x"), wsReadLimit+1)); err != nil {
		t.Logf("oversized write returned early: %v", err)
	}
	typ, data, err := readWSFrame(t, conn, 3*time.Second)
	if err == nil {
		t.Fatalf("oversized frame accepted type=%v data=%q", typ, data)
	}
	if errors.Is(err, errWSReadTimeout) {
		t.Fatal("oversized frame did not close the connection")
	}
	if status := websocket.CloseStatus(err); status != websocket.StatusMessageTooBig {
		t.Fatalf("close status=%v want %v err=%v", status, websocket.StatusMessageTooBig, err)
	}
	waitWSClientCount(t, a, 0)
}

func TestRequestURIRedactsEmbyWebSocketQuery(t *testing.T) {
	for _, target := range []string{
		"/embywebsocket?api_key=secret-token&deviceId=dev-1",
		"/emby/embywebsocket?api_key=secret-token&deviceId=dev-2",
	} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		got := requestURI(req)
		if strings.Contains(got, "secret-token") || strings.Contains(got, "api_key") || strings.Contains(got, "deviceId") {
			t.Fatalf("requestURI leaked websocket query: %q", got)
		}
		if want := req.URL.EscapedPath(); got != want {
			t.Fatalf("requestURI=%q want=%q", got, want)
		}
	}
	control := httptest.NewRequest(http.MethodGet, "/Items?api_key=kept-on-other-routes", nil)
	if got := requestURI(control); got != "/Items?api_key=kept-on-other-routes" {
		t.Fatalf("non-websocket requestURI changed: %q", got)
	}
}
