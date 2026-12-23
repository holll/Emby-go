package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"emby-go/internal/cache"
	"emby-go/internal/config"
	"emby-go/internal/store"
)

func TestLibraryAdminMultiPathUpdate(t *testing.T) {
	root := t.TempDir()
	d1, d2, d3 := filepath.Join(root, "lib1"), filepath.Join(root, "lib2"), filepath.Join(root, "lib3")
	for _, dir := range []string{d1, d2, d3} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(root, "not-a-dir.strm")
	if err := os.WriteFile(file, []byte("https://media.test/a.mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	a, err := newApp(config.Config{DBPath: filepath.Join(root, "test.db")}, cache.NewMemory(64))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ts := httptest.NewServer(a.Handler())
	defer ts.Close()
	if resp, body := adminJSON(t, http.MethodPost, ts.URL+"/api/auth/initialize", `{"Username":"admin","Pw":"password-1234"}`, ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("initialize: %d %s", resp.StatusCode, body)
	}
	resp, body := adminJSON(t, http.MethodPost, ts.URL+"/Users/AuthenticateByName", `{"Username":"admin","Pw":"password-1234"}`, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login: %d %s", resp.StatusCode, body)
	}
	var login struct{ AccessToken string }
	if err := json.Unmarshal([]byte(body), &login); err != nil {
		t.Fatal(err)
	}
	token := login.AccessToken

	create := func(payload string) (int, store.Library) {
		t.Helper()
		resp, body := adminJSON(t, http.MethodPost, ts.URL+"/api/admin/libraries", payload, token)
		var lib store.Library
		_ = json.Unmarshal([]byte(body), &lib)
		return resp.StatusCode, lib
	}
	update := func(id int64, payload string) (int, store.Library) {
		t.Helper()
		resp, body := adminJSON(t, http.MethodPut, ts.URL+"/api/admin/libraries/"+strconv.FormatInt(id, 10), payload, token)
		var lib store.Library
		_ = json.Unmarshal([]byte(body), &lib)
		return resp.StatusCode, lib
	}

	status, first := create(`{"Name":"First","Paths":["` + d1 + `","` + d2 + `"]}`)
	if status != http.StatusOK || first.Path != d1 || !reflect.DeepEqual(first.Paths, []string{d1, d2}) {
		t.Fatalf("create multi-root = %d %+v", status, first)
	}
	status, second := create(`{"Name":"Second","Paths":["` + d3 + `"]}`)
	if status != http.StatusOK || second.Path != d3 {
		t.Fatalf("create second = %d %+v", status, second)
	}

	resp, body = adminJSON(t, http.MethodGet, ts.URL+"/api/admin/libraries", "", token)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list libraries: %d %s", resp.StatusCode, body)
	}
	var list struct{ Items []store.Library }
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 2 || !reflect.DeepEqual(list.Items[0].Paths, []string{d1, d2}) {
		t.Fatalf("library list = %+v", list.Items)
	}

	// 改名、调序并通过路径列表增删文件夹。
	status, updated := update(first.ID, `{"Name":"Renamed","Paths":["`+d2+`","`+d1+`"]}`)
	if status != http.StatusOK || updated.Name != "Renamed" || updated.Path != d2 || !reflect.DeepEqual(updated.Paths, []string{d2, d1}) {
		t.Fatalf("update multi-path = %d %+v", status, updated)
	}
	// 旧的单 Path 请求体仍可用。
	status, updated = update(first.ID, `{"Name":"Legacy","Path":"`+d1+`"}`)
	if status != http.StatusOK || updated.Path != d1 || !reflect.DeepEqual(updated.Paths, []string{d1}) {
		t.Fatalf("update legacy path = %d %+v", status, updated)
	}

	for name, test := range map[string]struct {
		status int
		body   string
	}{
		"another library root": {http.StatusConflict, `{"Name":"Clash","Paths":["` + d3 + `"]}`},
		"not a directory":      {http.StatusBadRequest, `{"Name":"Bad","Paths":["` + file + `"]}`},
		"missing directory":    {http.StatusBadRequest, `{"Name":"Bad","Paths":["` + filepath.Join(root, "missing") + `"]}`},
		"no paths":             {http.StatusBadRequest, `{"Name":"Bad","Paths":[]}`},
		"empty name":           {http.StatusBadRequest, `{"Name":" ","Paths":["` + d1 + `"]}`},
	} {
		t.Run(name, func(t *testing.T) {
			if got, _ := update(first.ID, test.body); got != test.status {
				t.Fatalf("status = %d, want %d", got, test.status)
			}
		})
	}
	if status, _ := update(999999, `{"Name":"Missing","Paths":["`+d1+`"]}`); status != http.StatusNotFound {
		t.Fatalf("missing library status = %d, want 404", status)
	}
	// 失败的更新不得改动原配置。
	got, err := a.db.Library(first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Legacy" || !reflect.DeepEqual(got.Paths, []string{d1}) {
		t.Fatalf("failed updates changed library: %+v", got)
	}
}
