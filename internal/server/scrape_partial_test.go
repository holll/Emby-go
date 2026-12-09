package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"emby-go/internal/scanner"
	"emby-go/internal/scraper"
)

func TestCanceledBatchRefreshesAlreadyWrittenNFO(t *testing.T) {
	app, media := detailTestApp(t, t.TempDir(), "<movie><title>Old</title><num>ABF-018</num></movie>")
	writeFile(t, filepath.Join(media, "ABF-019.strm"), "https://media.test/b.mp4")
	writeFile(t, filepath.Join(media, "ABF-019.nfo"), "<movie><title>Old2</title><num>ABF-019</num></movie>")
	lib, err := app.db.AddLibrary("L", media)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.scanLibraries(lib.ID, 0, scanner.ScanModeFull, false); err != nil {
		t.Fatal(err)
	}
	if err := app.beginScrape("scrape", 2); err != nil {
		t.Fatalf("无法启动刮削: %v", err)
	}
	var firstID atomic.Int64
	var searches atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/movies/search" {
			if searches.Add(1) == 2 {
				app.scrapeTaskMu.RLock()
				cancel := app.scrapeCancel
				app.scrapeTaskMu.RUnlock()
				cancel()
				http.Error(w, "cancel", http.StatusServiceUnavailable)
				return
			}
			number := r.URL.Query().Get("q")
			id, err := app.db.MovieIDByPath(filepath.Join(media, number+".strm"))
			if err != nil {
				t.Error(err)
			}
			firstID.Store(id)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": number, "number": number, "provider": "test", "title": "Updated"}}})
			return
		}
		number := filepath.Base(r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": number, "number": number, "provider": "test", "title": "Updated"}})
	}))
	defer backend.Close()
	cfg := scraper.Config{BaseURL: backend.URL, Token: "test", Concurrency: 1, Overwrite: true}
	err = app.executeScrape(cfg, scraper.RunOptions{LibraryID: lib.ID, Overwrite: true})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("任务应取消: %v", err)
	}
	movie, err := app.db.Movie(firstID.Load())
	if err != nil || movie.Title != movie.Number+" Updated" {
		t.Fatalf("已成功NFO必须进入索引: %+v, %v", movie, err)
	}
	if app.scrapeStatus.Success != 1 || !app.scrapeStatus.Cancelled {
		t.Fatalf("任务状态: %+v", app.scrapeStatus)
	}
}

func TestBatchScrapeRefreshesImagesWithoutNFOWrite(t *testing.T) {
	for _, tc := range []string{"nfo_error", "canceled"} {
		t.Run(tc, func(t *testing.T) {
			const original = "<movie><title>Old</title><num>ABF-018</num><actor><name>Prior Actor</name></actor></movie>"
			a, media := detailTestApp(t, t.TempDir(), original)
			lib, err := a.db.AddLibrary("L", media)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.scanLibraries(lib.ID, 0, scanner.ScanModeFull, false); err != nil {
				t.Fatal(err)
			}
			id, err := a.db.MovieIDByPath(filepath.Join(media, "ABF-018.strm"))
			if err != nil {
				t.Fatal(err)
			}
			nfoPath := filepath.Join(media, "ABF-018.nfo")
			const external = "<movie><title>External edit</title><num>ABF-018</num></movie>"
			writeFile(t, nfoPath, external)
			if tc == "nfo_error" {
				if err := os.Mkdir(nfoPath+".tmp", 0o755); err != nil {
					t.Fatal(err)
				}
			}
			var picture bytes.Buffer
			if err := jpeg.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 4, 6)), nil); err != nil {
				t.Fatal(err)
			}
			if err := a.beginScrape("scrape", 1); err != nil {
				t.Fatal(err)
			}
			var requested atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				const info = `{"provider":"test","id":"fixture","number":"ABF-018","title":"Updated"}`
				switch {
				case r.URL.Path == "/v1/movies/search":
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"data":[` + info + `]}`))
				case r.URL.Path == "/v1/movies/test/fixture":
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"data":` + info + `}`))
				case strings.HasPrefix(r.URL.Path, "/v1/images/"):
					if requested.Add(1) == 2 && tc == "canceled" {
						a.scrapeTaskMu.RLock()
						cancel := a.scrapeCancel
						a.scrapeTaskMu.RUnlock()
						cancel()
						http.Error(w, "canceled", http.StatusServiceUnavailable)
						return
					}
					w.Header().Set("Content-Type", "image/jpeg")
					_, _ = w.Write(picture.Bytes())
				default:
					t.Errorf("unexpected upstream request %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer upstream.Close()
			version := a.db.Version("g:version")
			err = a.executeScrape(scraper.Config{BaseURL: upstream.URL, Token: "fixture-token", Concurrency: 1, DownloadImages: true, Overwrite: true},
				scraper.RunOptions{LibraryID: lib.ID, Overwrite: true})
			canceled := tc == "canceled"
			status := a.scrapeStatus
			if (!canceled && err != nil) || (canceled && !errors.Is(err, context.Canceled)) || status.IndexRefreshFailed || status.Cancelled != canceled || status.Failed != 1 || status.Success != 0 {
				t.Fatalf("batch result: %+v %v", status, err)
			}
			movie, err := a.db.Movie(id)
			if err != nil || movie.Title != "Old" || movie.NFOPath != nfoPath || movie.PosterPath != filepath.Join(media, "poster.webp") || a.db.Version("g:version") == version {
				t.Fatalf("artwork-only projection: %+v %v", movie, err)
			}
			if _, err := os.Stat(movie.PosterPath); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(nfoPath)
			if err != nil || string(data) != external {
				t.Fatalf("original NFO %q: %v", data, err)
			}
		})
	}
}
