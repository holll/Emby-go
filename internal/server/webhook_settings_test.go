package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"emby-go/internal/cache"
	"emby-go/internal/webhook"
	"github.com/gin-gonic/gin"
)

func webhookTargetBody(url, event string) string {
	return fmt.Sprintf(`{"targets":[{"id":%q,"name":"fixture","enabled":true,"url":%q,"events":[%q],"format":"json","timeout_seconds":1,"allow_private":true}]}`, legacyWebhookTargetID, url, event)
}

func TestWebhookTargetsPersistenceAndImmediateDelivery(t *testing.T) {
	f := newAdminDeleteFixture(t)
	var mu sync.Mutex
	var received []string
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e webhook.Event
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
			t.Error(err)
		}
		mu.Lock()
		received = append(received, e.Event)
		mu.Unlock()
		w.Write([]byte("ok"))
	}))
	defer receiver.Close()
	secretURL := receiver.URL + "/webhook/secret-url-canary?key=query-canary"
	const token = "fixture-admin-delete"
	initial := decodeWebhookTargets(t, webhookTargetsRequest(f.a, "GET", token, "", ""))
	saved := decodeWebhookTargets(t, webhookTargetsRequest(f.a, "PUT", token, initial.ETag, webhookTargetBody(secretURL, "item.rate")))
	call := func(a *App) {
		t.Helper()
		r := httptest.NewRequest("POST", fmt.Sprintf("/Users/1/FavoriteItems/%d", f.victim), nil)
		r.Header.Set("X-Emby-Token", "fixture-admin-delete")
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		if w.Code != 200 || w.Header().Get("X-Webhook-Status") != "sent" {
			t.Fatal(w.Code, w.Body.String(), w.Header())
		}
	}
	call(f.a)
	// Empty URL preserves the secret rather than replacing it with a UI mask.
	decodeWebhookTargets(t, webhookTargetsRequest(f.a, "PUT", token, saved.ETag, webhookTargetBody("", "item.rate")))
	f.a.Close()
	reopened, err := newApp(f.a.cfg, cache.NewMemory(32))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reopened.startupWG.Wait()
	call(reopened)
	mu.Lock()
	defer mu.Unlock()
	if len(received) != 2 {
		t.Fatal(received)
	}
}

func TestWebhookTargetsInvalidConflictAndFailedSavePreserveActiveConfig(t *testing.T) {
	f := newAdminDeleteFixture(t)
	const token = "fixture-admin-delete"
	currentTag := func() string { return decodeWebhookTargets(t, webhookTargetsRequest(f.a, "GET", token, "", "")).ETag }
	tag := currentTag()
	valid := webhookTargetBody("https://receiver.example/secret-config-canary", "item.updated")
	for _, body := range []string{
		`{}`, `null`, valid + ` {}`,
		strings.Replace(valid, `"item.updated"`, `"unknown"`, 1),
		strings.Replace(valid, `"item.updated"`, `"item.deleted"`, 1),
		strings.Replace(valid, `"timeout_seconds":1`, `"timeout_seconds":31`, 1),
		strings.Replace(valid, `"format":"json"`, `"format":"bogus"`, 1),
		strings.Replace(valid, `"url":"https://receiver.example/secret-config-canary"`, `"url":"file:///secret-config-canary"`, 1),
		strings.Replace(valid, `"events":["item.updated"]`, `"events":[]`, 1),
		`{"targets":[{"name":"local","enabled":true,"url":"http://127.0.0.1/secret-config-canary","events":["item.updated"],"allow_private":false}]}`,
		strings.Replace(valid, `"enabled":true`, `"enabled":"true"`, 1),
		strings.Replace(valid, `"enabled":true`, `"unknown":true`, 1),
	} {
		w := webhookTargetsRequest(f.a, "PUT", token, tag, body)
		if w.Code != 400 || strings.Contains(w.Body.String(), "secret-config-canary") {
			t.Fatalf("body=%s status=%d response=%s", body, w.Code, w.Body.String())
		}
		if got := currentTag(); got != tag {
			t.Fatal("invalid config changed current")
		}
	}
	if _, err := f.db.Exec(`CREATE TRIGGER reject_webhook BEFORE INSERT ON settings WHEN NEW.key='webhook.config.v2' BEGIN SELECT RAISE(ABORT,'private-sql-canary'); END`); err != nil {
		t.Fatal(err)
	}
	old := f.a.webhookSender()
	w := webhookTargetsRequest(f.a, "PUT", token, tag, valid)
	if w.Code != 500 || strings.Contains(w.Body.String(), "private-sql-canary") || f.a.webhookSender() != old || currentTag() != tag {
		t.Fatal(w.Code, w.Body.String())
	}
	raw, err := f.a.db.Setting(settingWebhookV2)
	if err != nil || raw != "" {
		t.Fatal(raw, err)
	}
	if _, err = f.db.Exec(`DROP TRIGGER reject_webhook`); err != nil {
		t.Fatal(err)
	}
	// Two editors with the same original token cannot overwrite each other.
	start := make(chan struct{})
	statuses := make(chan int, 2)
	for _, event := range []string{"item.rate", "item.updated"} {
		go func(event string) {
			<-start
			statuses <- webhookTargetsRequest(f.a, "PUT", token, tag, webhookTargetBody("https://receiver.example/secret-config-canary", event)).Code
		}(event)
	}
	close(start)
	a, b := <-statuses, <-statuses
	if !((a == 200 && b == 412) || (a == 412 && b == 200)) {
		t.Fatal(a, b)
	}
	if _, err = f.db.Exec(`UPDATE settings SET value='corrupt-secret-canary' WHERE key=?`, settingWebhookV2); err != nil {
		t.Fatal(err)
	}
	f.a.Close()
	app, err := newApp(f.a.cfg, cache.NewMemory(16))
	if err == nil {
		app.Close()
		t.Fatal("corrupt persistent config accepted")
	}
	if strings.Contains(err.Error(), "corrupt-secret-canary") {
		t.Fatal(err)
	}
}

func TestWebhookTargetsSwapDoesNotWaitForInFlightDelivery(t *testing.T) {
	f := newAdminDeleteFixture(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	oldReceiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(entered); <-release; w.Write([]byte("ok")) }))
	defer func() { once.Do(func() { close(release) }); oldReceiver.Close() }()
	nextCount := make(chan struct{}, 1)
	newReceiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { nextCount <- struct{}{}; w.Write([]byte("ok")) }))
	defer newReceiver.Close()
	const token = "fixture-admin-delete"
	initial := decodeWebhookTargets(t, webhookTargetsRequest(f.a, "GET", token, "", ""))
	old := decodeWebhookTargets(t, webhookTargetsRequest(f.a, "PUT", token, initial.ETag, webhookTargetBody(oldReceiver.URL, "item.rate")))
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		f.a.notifyWebhook(c, webhook.Event{Event: "item.rate", Item: webhook.Item{Id: "1", Path: "/movie.strm"}})
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("old receiver not entered")
	}
	saved := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		saved <- webhookTargetsRequest(f.a, "PUT", token, old.ETag, webhookTargetBody(newReceiver.URL, "item.rate"))
	}()
	select {
	case w := <-saved:
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("save blocked on old HTTP delivery")
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	f.a.notifyWebhook(c, webhook.Event{Event: "item.rate", Item: webhook.Item{Id: "1", Path: "/movie.strm"}})
	select {
	case <-nextCount:
	default:
		t.Fatal("new sender not used")
	}
	once.Do(func() { close(release) })
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("old delivery did not finish")
	}
}
