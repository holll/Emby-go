package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"emby-go/internal/scanner"
)

func TestScanDiscoveryScopesCommittedNewMoviesAndRunsSeparately(t *testing.T) {
	app, firstDir := detailTestApp(t, t.TempDir(), "<movie><title>Existing</title><num>ABF-018</num></movie>")
	secondDir := filepath.Join(t.TempDir(), "other")
	if err := os.MkdirAll(secondDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(secondDir, "ABF-018.strm"), "https://media.test/existing.mp4")
	first, err := app.db.AddLibrary("enabled", firstDir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := app.db.AddLibrary("disabled", secondDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{settingCollectionCoverAuto, settingLibraryCoverAuto} {
		if err := app.db.SetSetting(key, "false"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := app.scanLibraries(0, 0, scanner.ScanModeFull, false); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(firstDir, "ABF-019.strm"), "https://media.test/new-enabled.mp4")
	writeFile(t, filepath.Join(secondDir, "ABF-019.strm"), "https://media.test/new-disabled.mp4")
	if err := app.db.SetSetting(libraryAutoScrapeSettingKey(first.ID), "true"); err != nil {
		t.Fatal(err)
	}

	searchStarted := make(chan string, 2)
	allowSearch := make(chan struct{})
	var releaseSearchOnce sync.Once
	releaseSearch := func() { releaseSearchOnce.Do(func() { close(allowSearch) }) }
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/movies/search":
			searchStarted <- r.URL.Query().Get("q")
			<-allowSearch
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{
				"id": "fixture", "number": "ABF-019", "provider": "test", "title": "New title",
			}}})
		case "/v1/movies/test/fixture":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"id": "fixture", "number": "ABF-019", "provider": "test", "title": "New title",
			}})
		default:
			if strings.HasPrefix(r.URL.Path, "/v1/images/") {
				http.NotFound(w, r)
				return
			}
			t.Errorf("unexpected MetaTube request: %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	defer releaseSearch()
	for key, value := range map[string]string{settingMetatubeURL: upstream.URL, settingMetatubeToken: "fixture-token"} {
		if err := app.db.SetSetting(key, value); err != nil {
			t.Fatal(err)
		}
	}

	const scanTaskID = int64(91)
	if _, created, err := app.registerScanTask(scanTaskID, "scan", 0, scanner.ScanModeFull, false, "", "", time.Now()); err != nil || !created {
		t.Fatalf("register scan task: created=%t err=%v", created, err)
	}
	app.runAsyncScan(scanTaskID, 0, scanner.ScanModeFull, false)
	scanTask, err := app.scanTaskByID(scanTaskID)
	if err != nil || scanTask.Status != "succeeded" || scanTask.Result == nil {
		t.Fatalf("scan should reach terminal state before discovery: task=%+v err=%v", scanTask, err)
	}
	if scanTask.Result.AutoScrape == nil || scanTask.Result.AutoScrape.Status != "running" || scanTask.Result.AutoScrape.CandidateCount != 1 || scanTask.Result.AutoScrape.TaskID == 0 {
		t.Fatalf("auto-scrape handoff=%+v", scanTask.Result.AutoScrape)
	}
	if len(scanTask.Result.LibraryResults) != 2 || scanTask.Result.LibraryResults[0].LibraryID != first.ID || scanTask.Result.LibraryResults[1].LibraryID != second.ID {
		t.Fatalf("scan scope/results=%+v", scanTask.Result.LibraryResults)
	}
	if app.scanStatus.Running {
		t.Fatalf("scan should be terminal while discovery continues: %+v", app.scanStatus)
	}
	result := scanTask.Result
	select {
	case query := <-searchStarted:
		if query != "ABF-019" {
			t.Fatalf("unexpected query: %q", query)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("automatic discovery did not start")
	}
	app.scrapeTaskMu.RLock()
	status := app.scrapeStatus
	app.scrapeTaskMu.RUnlock()
	if !status.Running || status.ScanTaskID != 91 || status.Kind != "scan_discovery" {
		t.Fatalf("discovery progress linkage=%+v", status)
	}
	if app.claimNFO("probe") {
		app.releaseNFO("probe")
		t.Fatal("discovery must retain the NFO channel after scan completion")
	}
	select {
	case query := <-searchStarted:
		t.Fatalf("disabled library was scraped too: %q", query)
	default:
	}

	releaseSearch()
	deadline := time.After(5 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		app.scrapeTaskMu.RLock()
		running := app.scrapeStatus.Running
		app.scrapeTaskMu.RUnlock()
		if !running {
			break
		}
		select {
		case <-ticker.C:
		case <-deadline:
			t.Fatal("automatic discovery did not reach a terminal state")
		}
	}
	record, found, err := app.db.TaskRecordByID(result.AutoScrape.TaskID)
	if err != nil || !found || record.Status != "success" {
		t.Fatalf("discovery task record=%+v found=%t err=%v", record, found, err)
	}
	if result.AutoScrape.Status != "running" {
		t.Fatalf("parent scan handoff must remain immutable after child completion: %+v", result.AutoScrape)
	}
	ts, token := detailServer(t, app)
	resp, payload := embyCall(t, ts, http.MethodGet, "/api/admin/tasks/"+strconv.FormatInt(result.AutoScrape.TaskID, 10), token, "")
	if resp.StatusCode != http.StatusOK || payload["status"] != "success" || payload["task_id"] != float64(result.AutoScrape.TaskID) {
		t.Fatalf("child task lookup: status=%d payload=%v", resp.StatusCode, payload)
	}
	newSource := filepath.Join(firstDir, "ABF-019.strm")
	movieID, err := app.db.MovieIDByPath(newSource)
	if err != nil {
		t.Fatalf("auto-scraped source was not indexed: %v", err)
	}
	movie, err := app.db.Movie(movieID)
	if err != nil || movie.Status != "success" || movie.OriginalTitle != "New title" {
		t.Fatalf("auto-scraped movie status=%+v err=%v", movie, err)
	}
	path := "/Users/1/Items?IncludeItemTypes=Movie&Recursive=true&Limit=100&StartIndex=0&SortBy=DateCreated&SortOrder=Descending&Fields=DateCreated&ParentId=" + externalLibraryID(first.ID)
	statusCode, responseBody := embyDo(t, ts, http.MethodGet, path, token, "")
	if statusCode != http.StatusOK {
		t.Fatalf("Emby library query status=%d body=%s", statusCode, responseBody)
	}
	var listing struct {
		Items []struct {
			ID string `json:"Id"`
		} `json:"Items"`
	}
	if err := json.Unmarshal(responseBody, &listing); err != nil {
		t.Fatal(err)
	}
	found = false
	for _, item := range listing.Items {
		if item.ID == strconv.FormatInt(movieID, 10) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("auto-scraped movie %d missing from Emby library response: %s", movieID, responseBody)
	}
}
