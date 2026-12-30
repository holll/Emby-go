package server

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"emby-go/internal/scanner"
	"emby-go/internal/scheduler"
	"emby-go/internal/scraper"
	"modernc.org/sqlite"
)

// Only local JSON fixtures are fetched: no image URLs or real media requests.
func scrapeIndexBackend(t *testing.T, a *App, cancelSecond bool) *httptest.Server {
	t.Helper()
	var searches atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		number := filepath.Base(r.URL.Path)
		if r.URL.Path == "/v1/movies/search" {
			if searches.Add(1) == 2 && cancelSecond {
				a.scrapeTaskMu.RLock()
				cancel := a.scrapeCancel
				a.scrapeTaskMu.RUnlock()
				cancel()
				http.Error(w, "cancel", 503)
				return
			}
			number = r.URL.Query().Get("q")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": number, "number": number, "provider": "test", "title": "Updated"}}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": number, "number": number, "provider": "test", "title": "Updated"}})
	}))
	t.Cleanup(s.Close)
	return s
}

func TestScrapeIndexRefreshFailureIsNotSuccess(t *testing.T) {
	for _, fault := range []string{"none", "global", "movie", "commit", "canceled_index"} {
		t.Run(fault, func(t *testing.T) {
			root := t.TempDir()
			a, media := detailTestApp(t, root, "<movie><title>Old</title><num>ABF-018</num></movie>")
			seedOwner(t, a)
			canceled := fault == "canceled_index"
			if canceled {
				writeFile(t, filepath.Join(media, "ABF-019.strm"), "https://media.test/b.mp4")
				writeFile(t, filepath.Join(media, "ABF-019.nfo"), "<movie><title>Old2</title><num>ABF-019</num></movie>")
			}
			lib, err := a.db.AddLibrary("L", media)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = a.scanLibraries(lib.ID, 0, scanner.ScanModeFull, false); err != nil {
				t.Fatal(err)
			}
			id, err := a.db.MovieIDByPath(filepath.Join(media, "ABF-018.strm"))
			if err != nil {
				t.Fatal(err)
			}
			old, err := a.db.Movie(id)
			if err != nil {
				t.Fatal(err)
			}
			g := a.db.Version("g:version")
			raw, err := sql.Open("sqlite", filepath.Join(root, "t.db")+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			ddl := ""
			switch fault {
			case "global", "canceled_index":
				ddl = "CREATE TRIGGER fail_scrape_index BEFORE INSERT ON kv WHEN NEW.key='g:version' BEGIN SELECT RAISE(ABORT,'SCRAPE_INDEX_SQL_CANARY'); END"
			case "movie":
				ddl = "CREATE TRIGGER fail_scrape_index BEFORE UPDATE OF title ON movies BEGIN SELECT RAISE(ABORT,'SCRAPE_INDEX_SQL_CANARY'); END"
			case "commit":
				ddl = "CREATE TABLE scrape_index_parent(id INTEGER PRIMARY KEY); CREATE TABLE scrape_index_child(id INTEGER REFERENCES scrape_index_parent(id) DEFERRABLE INITIALLY DEFERRED); CREATE TRIGGER fail_scrape_index AFTER UPDATE OF title ON movies BEGIN INSERT INTO scrape_index_child VALUES(999); END"
			}
			if ddl != "" {
				if _, err = raw.Exec(ddl); err != nil {
					t.Fatal(err)
				}
			}
			total, err := a.db.CountMoviesForScrape(lib.ID, false)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.beginScrape("scrape", total); err != nil {
				t.Fatalf("begin failed: %v", err)
			}
			backend := scrapeIndexBackend(t, a, canceled)
			err = a.executeScrape(scraper.Config{BaseURL: backend.URL, Token: "fixture-token", Concurrency: 1, Overwrite: true}, scraper.RunOptions{LibraryID: lib.ID, Overwrite: true})
			a.scrapeTaskMu.RLock()
			status := a.scrapeStatus
			a.scrapeTaskMu.RUnlock()
			a.taskMu.Lock()
			task := a.tasks[0]
			a.taskMu.Unlock()
			if e := saveFixtureSession(t, a, "scrape-index-fixture-token", 1, time.Time{}); e != nil {
				t.Fatal(e)
			}
			request := httptest.NewRequest(http.MethodGet, "/api/admin/scrape/progress", nil)
			request.Header.Set("X-Emby-Token", "scrape-index-fixture-token")
			response := httptest.NewRecorder()
			a.Handler().ServeHTTP(response, request)
			var wire scrapeStatus
			if e := json.Unmarshal(response.Body.Bytes(), &wire); e != nil || response.Code != http.StatusOK || wire.Running != status.Running || wire.IndexRefreshFailed != status.IndexRefreshFailed || wire.Error != status.Error || wire.Cancelled != status.Cancelled {
				t.Fatalf("progress contract: %d %s %v", response.Code, response.Body.String(), e)
			}
			if status.Running || status.FinishedAt == "" || status.Success != 1 || status.Cancelled != canceled {
				t.Fatalf("status %+v", status)
			}
			if fault == "none" {
				if err != nil || status.IndexRefreshFailed || status.Error != "" || task.Status != "success" {
					t.Fatalf("success err=%v status=%+v task=%+v", err, status, task)
				}
			} else {
				if !errors.Is(err, errScrapeIndexRefresh) || status.Error != errScrapeIndexRefresh.Error() || !status.IndexRefreshFailed || task.Status != "failed" || !strings.Contains(task.Error, errScrapeIndexRefresh.Error()) || strings.Contains(task.Error, "CANARY") {
					t.Fatalf("failure err=%v status=%+v task=%+v", err, status, task)
				}
				if canceled && !errors.Is(err, context.Canceled) {
					t.Fatalf("lost cancellation: %v", err)
				}
				current, e := a.db.Movie(id)
				if e != nil || current.Title != old.Title || a.db.Version("g:version") != g {
					t.Fatalf("failed indexing changed data/version: %+v %v", current, e)
				}
				if _, e = raw.Exec("DROP TRIGGER fail_scrape_index"); e != nil {
					t.Fatal(e)
				}
				if _, e = a.scanLibraries(lib.ID, 0, scanner.ScanModeFull, false); e != nil {
					t.Fatalf("recovery scan: %v", e)
				}
			}
			saved, e := os.ReadFile(filepath.Join(media, "ABF-018.nfo"))
			if e != nil || !strings.Contains(string(saved), "Updated") {
				t.Fatalf("saved NFO missing: %s %v", saved, e)
			}
			current, e := a.db.Movie(id)
			if e != nil || current.Title != "ABF-018 Updated" {
				t.Fatalf("indexed data: %+v %v", current, e)
			}
			if err := a.beginScrape("scrape", 0); err != nil {
				t.Fatalf("running gate leaked: %v", err)
			}
			a.endScrape(nil)
			if a.scrapeStatus.IndexRefreshFailed || a.scrapeStatus.Error != "" {
				t.Fatal("failure carried to next run")
			}
		})
	}
}

func TestBatchScrapeRefreshTargetsOnlySavedGroups(t *testing.T) {
	for _, entry := range []string{"manual", "scheduled"} {
		t.Run(entry, func(t *testing.T) {
			a, media := detailTestApp(t, t.TempDir(), "<movie><title>Old</title><num>ABF-018</num></movie>")
			seedOwner(t, a)
			for _, key := range []string{settingCollectionCoverAuto, settingLibraryCoverAuto} {
				if err := a.db.SetSetting(key, "false"); err != nil {
					t.Fatal(err)
				}
			}
			primary := filepath.Join(media, "ABF-018-CD1.strm")
			if err := os.Rename(filepath.Join(media, "ABF-018.strm"), primary); err != nil {
				t.Fatal(err)
			}
			second := filepath.Join(media, "ABF-018-CD2.strm")
			third := filepath.Join(media, "ABF-018-CD3.strm")
			writeFile(t, second, "https://media.test/cd2.mp4")
			// CD group keys are lower-case. Keep fixture paths in the same sort order
			// so the stack is first in the library and is selected by limit=1.
			dirty := filepath.Join(media, "abf-019.strm")
			missing := filepath.Join(media, "abf-020.strm")
			dirtyNFO := filepath.Join(media, "abf-019.nfo")
			outside := t.TempDir()
			outsideMovie := filepath.Join(outside, "ABF-021.strm")
			outsideNFO := filepath.Join(outside, "ABF-021.nfo")
			for _, path := range []string{dirty, missing, outsideMovie} {
				writeFile(t, path, "https://media.test/untouched.mp4")
				writeFile(t, strings.TrimSuffix(path, ".strm")+".nfo", "<movie><title>Untouched</title></movie>")
			}
			lib, err := a.db.AddLibrary("Target library", media)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.AddLibrary("Other library", outside); err != nil {
				t.Fatal(err)
			}
			if _, err := a.scanLibraries(0, 0, scanner.ScanModeFull, false); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(missing); err != nil {
				t.Fatal(err)
			}
			id, err := a.db.MovieIDByPath(primary)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.SetIndexedFavoriteDataForUser(1, id, true); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{dirtyNFO, outsideNFO} {
				writeFile(t, path, "<movie><title>Must not enter index</title></movie>")
			}
			newMovie := filepath.Join(media, "ABF-022.strm")
			writeFile(t, newMovie, "https://media.test/unindexed.mp4")
			writeFile(t, filepath.Join(media, "ABF-022.nfo"), "<movie><title>Unindexed</title></movie>")
			writeFile(t, third, "https://media.test/cd3.mp4")
			beforeScan := a.scanStatus
			backend := scrapeIndexBackend(t, a, false)
			for key, value := range map[string]string{settingMetatubeURL: backend.URL, settingMetatubeToken: "fixture-token", settingConcurrency: "1", settingDownloadImages: "false"} {
				if err := a.db.SetSetting(key, value); err != nil {
					t.Fatal(err)
				}
			}

			if entry == "scheduled" {
				task := scheduler.Task{Type: "scrape", Params: map[string]any{"library_id": lib.ID, "limit": 1, "only_missing": false, "overwrite": true}}
				if err := a.runScheduledScrape(task); err != nil {
					t.Fatal(err)
				}
			} else {
				const token = "targeted-scrape-session"
				if err := saveFixtureSession(t, a, token, 1, time.Time{}); err != nil {
					t.Fatal(err)
				}
				request := httptest.NewRequest(http.MethodPost, "/api/admin/scrape/run", strings.NewReader(fmt.Sprintf(`{"library_id":%d,"limit":1,"only_missing":false,"overwrite":true}`, lib.ID)))
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("X-Emby-Token", token)
				response := httptest.NewRecorder()
				a.Handler().ServeHTTP(response, request)
				if response.Code != http.StatusAccepted {
					t.Fatalf("batch run: %d %s", response.Code, response.Body.String())
				}
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				for {
					a.scrapeTaskMu.Lock()
					if !a.scrapeStatus.Running {
						a.scrapeTaskMu.Unlock()
						break
					}
					if a.scrapeChanged == nil {
						a.scrapeChanged = make(chan struct{})
					}
					changed := a.scrapeChanged
					a.scrapeTaskMu.Unlock()
					select {
					case <-changed:
					case <-ctx.Done():
						t.Fatal("batch run never finished")
					}
				}
			}

			a.scrapeTaskMu.RLock()
			status := a.scrapeStatus
			a.scrapeTaskMu.RUnlock()
			if status.Running || status.Success != 1 || status.Error != "" || status.IndexRefreshFailed {
				t.Fatalf("batch result: %+v", status)
			}
			after, err := a.db.Movie(id)
			if err != nil || after.Title != "ABF-018 Updated" || after.SourcePath != primary || !slices.Equal(after.AdditionalParts, []string{second}) {
				t.Fatalf("affected CD group: %+v %v", after, err)
			}
			data, err := a.db.DataUser(1, id)
			if err != nil || !data.IsFavorite {
				t.Fatalf("favorite not preserved on %d: %+v %v", id, data, err)
			}
			for _, path := range []string{dirty, missing, outsideMovie} {
				id, err := a.db.MovieIDByPath(path)
				if err != nil {
					t.Fatal(err)
				}
				movie, err := a.db.Movie(id)
				if err != nil || movie.Title != "Untouched" {
					t.Fatalf("unrelated movie %s changed: %+v %v", path, movie, err)
				}
			}
			for _, path := range []string{newMovie, third} {
				if _, err := a.db.MovieIDByPath(path); !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("unexpected index entry %s: %v", path, err)
				}
			}
			a.scanMu.RLock()
			afterScan := a.scanStatus
			a.scanMu.RUnlock()
			if !reflect.DeepEqual(beforeScan, afterScan) {
				t.Fatalf("ordinary scan progress changed: before=%+v after=%+v", beforeScan, afterScan)
			}
		})
	}
}

func TestBatchScrapeRefreshKeepsOtherGroupsAfterFailure(t *testing.T) {
	root := t.TempDir()
	a, media := detailTestApp(t, root, "<movie><title>Old</title><num>ABF-018</num></movie>")
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "ABF-019.strm"), "https://media.test/second.mp4")
	writeFile(t, filepath.Join(outside, "ABF-019.nfo"), "<movie><title>Old2</title><num>ABF-019</num></movie>")
	for _, dir := range []string{media, outside} {
		lib, err := a.db.AddLibrary(filepath.Base(dir), dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.scanLibraries(lib.ID, 0, scanner.ScanModeFull, false); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := sql.Open("sqlite", filepath.Join(root, "t.db")+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec("CREATE TRIGGER fail_one_index BEFORE UPDATE OF title ON movies WHEN OLD.number='ABF-018' BEGIN SELECT RAISE(ABORT,'LOCAL_FIXTURE_CANARY'); END"); err != nil {
		t.Fatal(err)
	}
	if err := a.beginScrape("scrape", 2); err != nil {
		t.Fatal(err)
	}
	backend := scrapeIndexBackend(t, a, false)
	err = a.executeScrape(scraper.Config{BaseURL: backend.URL, Token: "fixture-token", Concurrency: 1, Overwrite: true}, scraper.RunOptions{Overwrite: true})
	if !errors.Is(err, errScrapeIndexRefresh) || !a.scrapeStatus.IndexRefreshFailed || a.scrapeStatus.Success != 2 || strings.Contains(a.scrapeStatus.Error, "CANARY") {
		t.Fatalf("batch refresh result: %v %+v", err, a.scrapeStatus)
	}
	samples := a.scrapeFailureSamples()
	sampleRecorded := false
	for _, sample := range samples {
		if strings.Contains(sample, "CANARY") {
			t.Fatalf("failure sample leaked SQL error: %q", sample)
		}
		if strings.HasPrefix(sample, "索引刷新失败 ") && strings.Contains(sample, "Old") {
			sampleRecorded = true
		}
	}
	if !sampleRecorded {
		t.Fatalf("refresh failure sample missing: %q", samples)
	}
	for _, tc := range []struct{ dir, number, indexed string }{{media, "ABF-018", "Old"}, {outside, "ABF-019", "ABF-019 Updated"}} {
		path := filepath.Join(tc.dir, tc.number)
		saved, err := os.ReadFile(path + ".nfo")
		if err != nil || !strings.Contains(string(saved), "Updated") {
			t.Fatalf("saved NFO %s: %s %v", tc.number, saved, err)
		}
		id, err := a.db.MovieIDByPath(path + ".strm")
		if err != nil {
			t.Fatal(err)
		}
		movie, err := a.db.Movie(id)
		if err != nil || movie.Title != tc.indexed {
			t.Fatalf("indexed %s: %+v %v", tc.number, movie, err)
		}
	}
}

var scrapeIndexBarrierSerial atomic.Uint64

func TestBatchScrapeRefreshIncludesNFOCommittedBeforeCancellation(t *testing.T) {
	name := fmt.Sprintf("scrape_index_cancel_%d", scrapeIndexBarrierSerial.Add(1))
	var cancel atomic.Pointer[context.CancelFunc]
	if err := sqlite.RegisterScalarFunction(name, 0, func(_ *sqlite.FunctionContext, _ []driver.Value) (driver.Value, error) {
		(*cancel.Load())()
		return int64(1), nil
	}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	a, media := detailTestApp(t, root, "<movie><title>Old</title><num>ABF-018</num></movie>")
	// A new generated label enters SetAutoMarks only after writing the NFO.
	writeFile(t, filepath.Join(media, "ABF-018.zh.srt"), "fixture subtitle")
	lib, err := a.db.AddLibrary("L", media)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.scanLibraries(lib.ID, 0, scanner.ScanModeFull, false); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", filepath.Join(root, "t.db")+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec("CREATE TRIGGER cancel_after_nfo BEFORE UPDATE OF auto_marks ON movies WHEN NEW.auto_marks IS NOT OLD.auto_marks BEGIN SELECT " + name + "(); END"); err != nil {
		t.Fatal(err)
	}
	if err := a.beginScrape("scrape", 1); err != nil {
		t.Fatal(err)
	}
	cancelFn := a.scrapeCancel
	cancel.Store(&cancelFn)
	backend := scrapeIndexBackend(t, a, false)
	err = a.executeScrape(scraper.Config{BaseURL: backend.URL, Token: "fixture-token", Concurrency: 1, Overwrite: true}, scraper.RunOptions{LibraryID: lib.ID, Overwrite: true})
	if !errors.Is(err, context.Canceled) || !a.scrapeStatus.Cancelled || a.scrapeStatus.IndexRefreshFailed || a.scrapeStatus.Success != 0 || a.scrapeStatus.Failed != 1 {
		t.Fatalf("canceled batch: %v %+v", err, a.scrapeStatus)
	}
	id, err := a.db.MovieIDByPath(filepath.Join(media, "ABF-018.strm"))
	if err != nil {
		t.Fatal(err)
	}
	movie, err := a.db.Movie(id)
	if err != nil || movie.Title != "ABF-018 Updated" || !slices.Equal(movie.AutoMarks, []string{"中文字幕"}) {
		t.Fatalf("canceled item did not refresh saved NFO and retain ownership: %+v %v", movie, err)
	}
}

func TestScrapeStaysRunningUntilIndexRefreshReturns(t *testing.T) {
	name := fmt.Sprintf("scrape_index_barrier_%d", scrapeIndexBarrierSerial.Add(1))
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var released sync.Once
	unblock := func() { released.Do(func() { close(release) }) }
	defer unblock()
	if err := sqlite.RegisterScalarFunction(name, 0, func(_ *sqlite.FunctionContext, _ []driver.Value) (driver.Value, error) {
		once.Do(func() { close(entered) })
		select {
		case <-release:
			return int64(1), nil
		case <-time.After(10 * time.Second):
			return nil, errors.New("barrier timeout")
		}
	}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	a, media := detailTestApp(t, root, "<movie><title>Old</title><num>ABF-018</num></movie>")
	lib, err := a.db.AddLibrary("L", media)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.scanLibraries(lib.ID, 0, scanner.ScanModeFull, false); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", filepath.Join(root, "t.db")+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err = raw.Exec("CREATE TRIGGER scrape_index_wait BEFORE UPDATE OF title ON movies BEGIN SELECT " + name + "(); END"); err != nil {
		t.Fatal(err)
	}
	backend := scrapeIndexBackend(t, a, false)
	if err := a.beginScrape("scrape", 1); err != nil {
		t.Fatalf("begin failed: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		done <- a.executeScrape(scraper.Config{BaseURL: backend.URL, Token: "fixture-token", Concurrency: 1, Overwrite: true}, scraper.RunOptions{LibraryID: lib.ID, Overwrite: true})
	}()
	joined := false
	defer func() {
		unblock()
		if !joined {
			select {
			case <-done:
			case <-time.After(12 * time.Second):
				t.Error("worker not joined")
			}
		}
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("index barrier not reached")
	}
	a.scrapeTaskMu.RLock()
	status := a.scrapeStatus
	a.scrapeTaskMu.RUnlock()
	a.taskMu.Lock()
	task := a.tasks[0]
	a.taskMu.Unlock()
	if !status.Running || status.FinishedAt != "" || status.Success != 1 || task.Status != "running" || task.EndedAt != "" {
		t.Fatalf("premature finish: %+v %+v", status, task)
	}
	if err := a.beginScrape("scrape", 0); err == nil {
		t.Error("new scrape accepted during indexing")
	}
	if owner := a.nfoBusyOwner(); owner != "刮削" {
		t.Errorf("index refresh moved outside the scrape gate: owner=%q", owner)
	}
	for _, kind := range []string{"scan", "edit"} {
		if a.claimNFO(kind) {
			a.releaseNFO(kind)
			t.Errorf("%s acquired NFO gate during index refresh", kind)
		}
	}
	unblock()
	// Join before checking terminal state.
	select {
	case err = <-done:
		joined = true
	case <-time.After(10 * time.Second):
		t.Fatal("index did not finish")
	}
	if err != nil {
		t.Fatal(err)
	}
	a.scrapeTaskMu.RLock()
	status = a.scrapeStatus
	a.scrapeTaskMu.RUnlock()
	if status.Running || status.FinishedAt == "" {
		t.Fatalf("not finalized: %+v", status)
	}
	if !a.claimNFO("edit") {
		t.Fatal("NFO gate not released after refresh")
	}
	a.releaseNFO("edit")
}
