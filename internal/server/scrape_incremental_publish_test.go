package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"emby-go/internal/scanner"
	"emby-go/internal/scraper"
)

func TestScrapePublishesFirstItemBeforeBatchEnds(t *testing.T) {
	a, media := detailTestApp(t, t.TempDir(), "<movie><title>Old</title><num>ABF-018</num></movie>")
	writeFile(t, filepath.Join(media, "ABF-019.strm"), "https://media.test/second.mp4")
	writeFile(t, filepath.Join(media, "ABF-019.nfo"), "<movie><title>Old2</title><num>ABF-019</num></movie>")
	lib, err := a.db.AddLibrary("Incremental publish", media)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.scanLibraries(lib.ID, 0, scanner.ScanModeFull, false); err != nil {
		t.Fatal(err)
	}
	ts, token := detailServer(t, a)

	firstSearch := make(chan string, 1)
	secondSearch := make(chan string, 1)
	releaseSecond := make(chan struct{})
	var releaseOnce sync.Once
	var searches atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/movies/search" {
			number := r.URL.Query().Get("q")
			if searches.Add(1) == 1 {
				firstSearch <- number
			} else {
				secondSearch <- number
				<-releaseSecond
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{
				"id": number, "number": number, "provider": "test", "title": "Updated",
			}}})
			return
		}
		number := filepath.Base(r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
			"id": number, "number": number, "provider": "test", "title": "Updated",
		}})
	}))
	t.Cleanup(upstream.Close)

	if err := a.beginScrape("scrape", 2); err != nil {
		t.Fatal(err)
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- a.executeScrape(
			scraper.Config{BaseURL: upstream.URL, Token: "fixture-token", Concurrency: 1, Overwrite: true},
			scraper.RunOptions{LibraryID: lib.ID, Overwrite: true},
		)
	}()
	var drainOnce sync.Once
	var scrapeErr error
	drain := func() error {
		drainOnce.Do(func() {
			releaseOnce.Do(func() { close(releaseSecond) })
			scrapeErr = <-errCh
		})
		return scrapeErr
	}
	t.Cleanup(func() { _ = drain() })

	var firstNumber string
	select {
	case firstNumber = <-firstSearch:
	case <-time.After(10 * time.Second):
		t.Fatal("first scrape search did not start")
	}
	select {
	case <-secondSearch:
	case <-time.After(10 * time.Second):
		t.Fatal("second scrape search did not start")
	}

	firstID, err := a.db.MovieIDByPath(filepath.Join(media, firstNumber+".strm"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := a.db.Movie(firstID)
	if err != nil || first.Status != "success" || first.OriginalTitle != "Updated" {
		t.Fatalf("first movie not published while second is still running: %+v err=%v", first, err)
	}
	a.scrapeTaskMu.RLock()
	running := a.scrapeStatus.Running
	a.scrapeTaskMu.RUnlock()
	if !running {
		t.Fatal("batch finished before the second movie search was released")
	}

	path := "/Users/1/Items?IncludeItemTypes=Movie&Recursive=true&Limit=100&StartIndex=0&SortBy=DateCreated&SortOrder=Descending&Fields=DateCreated&ParentId=" + externalLibraryID(lib.ID)
	statusCode, responseBody := embyDo(t, ts, http.MethodGet, path, token, "")
	if statusCode != http.StatusOK {
		t.Fatalf("library query status=%d body=%s", statusCode, responseBody)
	}
	var listing struct {
		Items []struct {
			ID string `json:"Id"`
		} `json:"Items"`
	}
	if err := json.Unmarshal(responseBody, &listing); err != nil {
		t.Fatal(err)
	}
	visible := false
	for _, item := range listing.Items {
		if item.ID == strconv.FormatInt(firstID, 10) {
			visible = true
			break
		}
	}
	if !visible {
		t.Fatalf("first published movie %d missing from library before batch end: %s", firstID, responseBody)
	}

	if err := drain(); err != nil {
		t.Fatalf("scrape failed: %v", err)
	}
	for _, number := range []string{"ABF-018", "ABF-019"} {
		id, err := a.db.MovieIDByPath(filepath.Join(media, number+".strm"))
		if err != nil {
			t.Fatal(err)
		}
		movie, err := a.db.Movie(id)
		if err != nil || movie.Status != "success" || movie.OriginalTitle != "Updated" {
			t.Fatalf("batch movie %s: %+v err=%v", number, movie, err)
		}
	}
}
