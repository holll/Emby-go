package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"emby-go/internal/store"
)

// 匿名图片取全局最新海报，但同名实体的授权元信息不能借用这份缓存。
func TestEntityPosterScopeParity(t *testing.T) {
	a, ts, _ := asyncScanFixture(t)
	libs, err := a.db.Libraries()
	if err != nil {
		t.Fatal(err)
	}
	visible := libs[0]
	other, err := a.db.AddLibrary("other", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const name = "Shared_100%"
	for _, lib := range []store.Library{visible, other} {
		movie := store.Movie{
			LibraryID: lib.ID, SourcePath: filepath.Join(lib.Path, "movie.strm"), Status: "success",
			PosterPath: filepath.Join(lib.Path, "poster.jpg"), Genres: []string{name}, Tags: []string{name}, Studios: []string{name},
		}
		if err := os.WriteFile(movie.PosterPath, []byte(lib.Name), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := a.db.IndexMovie(movie, 1, time.Now(), []store.ActorRef{{Name: name}}); err != nil {
			t.Fatal(err)
		}
	}
	viewer := seedFixtureUser(t, a, "poster-viewer", "password-1234", false)
	if err := updateFixtureUser(t, a, viewer.ID, store.AdminUserUpdate{LibraryIDs: new([]int64{visible.ID})}); err != nil {
		t.Fatal(err)
	}
	const token = "poster-viewer-token"
	if err := saveFixtureSession(t, a, token, viewer.ID, a.sessionExpiry(time.Now())); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"Genre", "Tag", "Studio", "Person"} {
		path := "/Items/" + entityId(kind, name) + "/Images"
		status, raw := embyDo(t, ts, "GET", path+"/Primary", "", "")
		if status != 200 || string(raw) != other.Name {
			t.Fatalf("public %s: %d %q", kind, status, raw)
		}
		status, raw = embyDo(t, ts, "GET", "/emby"+path, token, "")
		var images []struct{ Path string }
		if status != 200 || json.Unmarshal(raw, &images) != nil || len(images) != 1 || images[0].Path != filepath.Join(visible.Path, "poster.jpg") {
			t.Fatalf("scoped %s: %d %s", kind, status, raw)
		}
	}
}
