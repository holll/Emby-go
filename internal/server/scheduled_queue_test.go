package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"emby-go/internal/scanner"
	"emby-go/internal/scheduler"
	"emby-go/internal/store"
)

func waitForNFOQueue(t *testing.T, a *App, ids ...int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		positions, owner := a.scheduledQueueSnapshot()
		match := len(positions) == len(ids)
		for i, id := range ids {
			match = match && positions[id] == i+1
		}
		if match {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("queue %v behind %q, want %v", positions, owner, ids)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestScheduledQueueProbeAfterScan(t *testing.T) {
	f := newTranslationFixture(t)
	a := f.a
	a.startupWG.Wait()
	a.cfg.FFProbePath, _ = probeLimitExecutable(t, "good")
	row, err := a.db.CreateScheduledTask(store.ScheduledTask{Name: "探测", Type: "probe", Cron: "@daily", Params: `{"only_missing":false}`})
	if err != nil {
		t.Fatal(err)
	}
	if !a.beginScanFor(1, 42, scanner.ScanModeFull, 0) {
		t.Fatal("begin scan")
	}
	a.updateScanProgress(scanner.Progress{Done: 12, Total: 45})
	result := make(chan error, 1)
	go func() { result <- a.sched.RunNow(row.ID) }()
	waitForNFOQueue(t, a, row.ID)
	if err := a.sched.RunNow(row.ID); !errors.Is(err, scheduler.ErrBusy) {
		t.Fatalf("duplicate run: %v", err)
	}
	w := translationCall(a, f.token, "GET", "/api/admin/scheduled", "")
	var list struct {
		Items []scheduledView `json:"items"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list.Items) != 1 {
		t.Fatal(w.Body.String())
	}
	v := list.Items[0]
	if !v.Waiting || v.WaitingFor != "扫库（12 / 45）" || v.QueuePosition != 1 || v.Running || v.StartedAt != "" || v.LastStatus != row.LastStatus || v.ConfigETag != scheduledConfigETag(row) {
		t.Fatalf("waiting view %+v", v)
	}
	path := fmt.Sprintf("/api/admin/scheduled/%d", row.ID)
	for _, op := range []struct{ method, suffix, body string }{
		{"POST", "/run", ""}, {"POST", "/toggle", ""}, {"DELETE", "", ""},
		{"PUT", "", `{"name":"changed","type":"probe","cron":"0 3 * * *"}`},
	} {
		if w := translationCall(a, f.token, op.method, path+op.suffix, op.body); w.Code != 409 {
			t.Fatalf("%+v: %d %s", op, w.Code, w.Body.String())
		}
	}
	a.endScan(nil)
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("probe did not resume")
	}
	stored, err := a.db.ScheduledTask(row.ID)
	if err != nil || stored.LastStatus != scheduler.StatusSuccess || a.probeStatus.Success != 1 || a.nfoBusyOwner() != "" {
		t.Fatalf("resumed: %+v %+v %v", stored, a.probeStatus, err)
	}
}

func TestScheduledQueueHandoffAndCancellation(t *testing.T) {
	a := newScheduledLogApp(t)
	if !a.claimNFO("probe") || !a.claimNFO("probe") {
		t.Fatal("shared probe gate")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cancelled := make(chan error, 1)
	go func() { cancelled <- a.runScheduledTask(ctx, scheduler.Task{ID: 10, Type: "scan"}) }()
	waitForNFOQueue(t, a, 10)
	first := make(chan *nfoWaiter, 1)
	go func() { w, _ := a.waitScheduledNFO(t.Context(), scheduler.Task{ID: 11, Type: "probe"}); first <- w }()
	waitForNFOQueue(t, a, 10, 11)
	last := make(chan error, 1)
	go func() { last <- a.runScheduledTask(t.Context(), scheduler.Task{ID: 12, Type: "probe"}) }()
	waitForNFOQueue(t, a, 10, 11, 12)
	cancel()
	if err := <-cancelled; !errors.Is(err, scheduler.ErrBusy) {
		t.Fatalf("cancelled: %v", err)
	}
	a.releaseNFO("probe")
	waitForNFOQueue(t, a, 11, 12)
	a.releaseNFO("probe")
	w := <-first
	if a.claimNFO("edit") || a.claimNFO("probe") {
		t.Fatal("manual claim stole reservation")
	}
	waitForNFOQueue(t, a, 12)
	a.leaveScheduledNFO(w)
	if err := <-last; err != nil || a.nfoBusyOwner() != "" {
		t.Fatalf("empty probe did not yield: %v", err)
	}
}

func TestScheduledQueueScanDiscoveryAndShutdown(t *testing.T) {
	f := newTranslationFixture(t)
	a := f.a
	if !a.beginScanFor(1, 42, scanner.ScanModeFull, 0) {
		t.Fatal("begin scan")
	}
	row, err := a.db.CreateScheduledTask(store.ScheduledTask{Name: "探测", Type: "probe", Cron: "@daily"})
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/admin/scheduled/%d/run", row.ID)
	if w := translationCall(a, f.token, "POST", path, ""); w.Code != 202 {
		t.Fatal(w.Body.String())
	}
	waitForNFOQueue(t, a, row.ID)
	if err := a.publishScrape("scan_discovery", 3, 42); err != nil {
		t.Fatal(err)
	}
	a.endScan(nil)
	if pos, owner := a.scheduledQueueSnapshot(); pos[row.ID] != 1 || owner != "刮削（0 / 3）" {
		t.Fatalf("handoff: %v %q", pos, owner)
	}
	a.BeginShutdown()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := a.WaitBackground(ctx); err != nil {
		t.Fatal(err)
	}
	if pos, _ := a.scheduledQueueSnapshot(); len(pos) != 0 || a.nfoBusyOwner() != "刮削" || a.probeStatus.StartedAt != "" {
		t.Fatalf("shutdown: %v, %q", pos, a.nfoBusyOwner())
	}
	a.endScrape(context.Canceled)
	if a.nfoBusyOwner() != "" {
		t.Fatal("discovery gate leaked")
	}
}
