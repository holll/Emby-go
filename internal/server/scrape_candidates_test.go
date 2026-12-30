package server

import (
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"emby-go/internal/scheduler"
	"emby-go/internal/scraper"
	"emby-go/internal/store"
)

func TestScrapePreparationReleasesOnlyItsOwnGate(t *testing.T) {
	a := newScheduledLogApp(t)
	cfg := a.scrapeConfig()
	if !a.claimNFO("scrape_avatars") {
		t.Fatal("claim failed")
	}
	for _, kind := range []string{"scrape", "scrape_avatars"} {
		if _, _, err := a.prepareScrape(kind, 0, cfg, scrapeRunRequest{}); err != errScrapeBusy {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	if owner := a.nfoBusyOwner(); owner != "演员头像任务" {
		t.Fatal("lost active gate:", owner)
	}
	a.releaseNFO("scrape_avatars")
	a.db.Close()
	for _, kind := range []string{"scrape", "scrape_avatars"} {
		_, run, err := a.prepareScrape(kind, 0, cfg, scrapeRunRequest{})
		if err == nil || err == errScrapeBusy || run != nil || a.nfoBusyOwner() != "" || a.scrapeStatus.Running {
			t.Fatalf("%s: leaked gate or published task on query failure: %v", kind, err)
		}
	}
}

func TestScrapeBatchCandidateTotals(t *testing.T) {
	a, ts, token := asyncScanFixture(t)
	configureScrape(t, a)
	libs, err := a.db.Libraries()
	if err != nil {
		t.Fatal(err)
	}
	lib := libs[0]
	for _, kind := range []string{"run", "avatars"} {
		resp, body := embyCall(t, ts, "POST", "/api/admin/scrape/"+kind, token, `{}`)
		if resp.StatusCode != http.StatusOK || body["total"] != float64(0) || a.nfoBusyOwner() != "" {
			t.Fatalf("empty %s: %d %+v owner=%s", kind, resp.StatusCode, body, a.nfoBusyOwner())
		}
	}
	for i := range 3 {
		name := fmt.Sprintf("ABC-%03d", 100+i)
		_, err = a.db.IndexMovie(store.Movie{LibraryID: lib.ID, SourcePath: filepath.Join(lib.Path, name+".strm"), Title: name, Status: "success"}, 1, time.Unix(1, 0), []store.ActorRef{{Name: name}})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, kind := range []string{"run", "avatars"} {
		resp, body := embyCall(t, ts, "POST", "/api/admin/scrape/"+kind, token, `{"limit":1}`)
		if resp.StatusCode != http.StatusAccepted || body["total"] != float64(1) {
			t.Errorf("accepted %s: %d %+v", kind, resp.StatusCode, body)
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			a.scrapeTaskMu.RLock()
			p := a.scrapeStatus
			a.scrapeTaskMu.RUnlock()
			if !p.Running {
				if p.Total != 1 || p.Done != 1 || a.nfoBusyOwner() != "" {
					t.Fatalf("finished %s: %+v", kind, p)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("worker timeout")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	for _, kind := range []string{"scrape", "scrape_avatars"} {
		err := a.runScheduledTask(t.Context(), scheduler.Task{Type: kind, ID: 1, Params: scheduler.Params{"limit": 2}})
		if err != nil {
			t.Fatal(err)
		}
		if p := a.scrapeStatus; p.Total != 2 || p.Done != 2 || a.nfoBusyOwner() != "" {
			t.Fatalf("scheduled %s: %+v", kind, p)
		}
	}
}

// 直接测试执行器的用例已自行布置候选，不经过 HTTP 或调度入口。
func (a *App) beginScrape(kind string, total int) error {
	if !a.claimNFO(kind) {
		return errScrapeBusy
	}
	err := a.publishScrape(kind, total, 0)
	if err != nil {
		a.releaseNFO(kind)
	}
	return err
}

// 测试中直接启动执行器时沿用夹具设定的初始总数。
func (a *App) executeScrape(cfg scraper.Config, opts scraper.RunOptions) error {
	a.scrapeTaskMu.RLock()
	total := a.scrapeStatus.Total
	a.scrapeTaskMu.RUnlock()
	return a.executeScrapeTask(cfg, opts, total, a.startTask("scrape"))
}
