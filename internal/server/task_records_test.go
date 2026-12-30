package server

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"testing"
	"time"

	"emby-go/internal/scanner"
	"emby-go/internal/store"
)

func TestAsyncScanWritesOneRecordPerStage(t *testing.T) {
	app, ts, token := asyncScanFixture(t)
	db, err := sql.Open("sqlite", app.cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE transitions(id INTEGER, status TEXT, has_result INTEGER);
		CREATE TRIGGER scan_insert AFTER INSERT ON task_records BEGIN
			INSERT INTO transitions VALUES (NEW.id, NEW.status, NEW.result_json <> ''); END;
		CREATE TRIGGER scan_update AFTER UPDATE ON task_records BEGIN
			INSERT INTO transitions VALUES (NEW.id, NEW.status, NEW.result_json <> ''); END;`); err != nil {
		t.Fatal(err)
	}
	done := requireScan(t, ts, token)
	var states string
	if err := db.QueryRow(`SELECT group_concat(status || ':' || has_result, ',' ORDER BY rowid)
		FROM transitions WHERE id=?`, done.TaskID).Scan(&states); err != nil {
		t.Fatal(err)
	}
	if states != "queued:0,running:0,succeeded:1" {
		t.Fatalf("unexpected scan writes: %s", states)
	}
}

// N-02：登记即落库（202 前可靠写入），执行、完成、重启中断都有可查摘要。
func TestScanTaskRecordLifecycle(t *testing.T) {
	app, _, _ := asyncScanFixture(t)
	registered, _, err := app.registerScanTask(7, scanner.ScanModeFull, false, "digest", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	id := registered.ID
	rec, ok, err := app.db.TaskRecordByID(id)
	if err != nil || !ok {
		t.Fatalf("record after register: ok=%v err=%v", ok, err)
	}
	if rec.Status != "queued" || rec.LibraryID != 7 || rec.Type != "scan" {
		t.Fatalf("unexpected record after register: %+v", rec)
	}
	app.setScanTaskRunning(id)
	rec, _, _ = app.db.TaskRecordByID(id)
	if rec.Status != "running" || rec.StartedAt == "" {
		t.Fatalf("record after start: %+v", rec)
	}
	result := &scanner.Result{Added: 2, Updated: 1}
	app.finishScanTask(id, "succeeded", result, nil)
	rec, _, _ = app.db.TaskRecordByID(id)
	if rec.Status != "succeeded" || rec.FinishedAt == "" || rec.ResultJSON == "" {
		t.Fatalf("record after finish: %+v", rec)
	}
	var stored scanner.Result
	if err := json.Unmarshal([]byte(rec.ResultJSON), &stored); err != nil || stored.Added != 2 {
		t.Fatalf("result json = %q err=%v", rec.ResultJSON, err)
	}
}

// 重启后：内存任务丢失，列表与详情回落到摘要，未完成任务显示 interrupted。
func TestTaskCenterFallsBackToRecordsAfterRestart(t *testing.T) {
	app, ts, token := asyncScanFixture(t)
	interruptedID := int64(9001)
	if err := app.db.UpsertTaskRecord(store.TaskRecord{
		ID: interruptedID, Type: "scan", Status: "running", LibraryID: 3,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.db.MarkInterruptedTaskRecords(time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}

	get := func(path string) (int, []byte) {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		req.Header.Set("X-Emby-Token", token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw
	}

	code, raw := get("/api/admin/tasks")
	if code != 200 {
		t.Fatalf("tasks status %d: %s", code, raw)
	}
	var list struct {
		Items   []task `json:"items"`
		Running bool   `json:"running"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range list.Items {
		if item.ID == interruptedID {
			found = true
			if item.Status != "interrupted" || item.Error == "" {
				t.Fatalf("interrupted row = %+v", item)
			}
		}
	}
	if !found || list.Running {
		t.Fatalf("list missing interrupted row or running=true: %+v", list)
	}

	code, raw = get("/api/admin/tasks/" + strconv.FormatInt(interruptedID, 10))
	if code != 200 {
		t.Fatalf("detail status %d: %s", code, raw)
	}
	var detail asyncScanTask
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Status != "interrupted" || detail.LibraryID != 3 || detail.Type != "scan" {
		t.Fatalf("detail = %+v", detail)
	}
}

// 任务中心页面要显示执行结果摘要：列表把内存任务的 result 回填，且不暴露原始 result_json。
func TestTaskListIncludesResultSummary(t *testing.T) {
	app, ts, token := asyncScanFixture(t)
	registered, _, err := app.registerScanTask(7, scanner.ScanModeFull, false, "digest", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	id := registered.ID
	app.finishScanTask(id, "succeeded", &scanner.Result{Added: 2, Updated: 1}, nil)

	resp, body := embyRaw(t, ts, http.MethodGet, "/api/admin/tasks", token, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tasks status %d: %s", resp.StatusCode, body)
	}
	var list struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatal(err)
	}
	for _, item := range list.Items {
		var gotID int64
		if err := json.Unmarshal(item["id"], &gotID); err != nil || gotID != id {
			continue
		}
		if string(item["status"]) != `"success"` {
			t.Fatalf("实时任务状态 = %s", item["status"])
		}
		var result scanner.Result
		if err := json.Unmarshal(item["result"], &result); err != nil {
			t.Fatalf("result = %s err=%v", item["result"], err)
		}
		if result.Added != 2 || result.Updated != 1 {
			t.Fatalf("result = %+v", result)
		}
		if _, ok := item["result_json"]; ok {
			t.Fatal("result_json should not be exposed")
		}
		return
	}
	t.Fatalf("task %d missing from list", id)
}

func TestTaskListMatchesProbeProgressByRun(t *testing.T) {
	app, ts, token := asyncScanFixture(t)
	old := app.startTask("probe")
	if err := app.beginProbe(1); err != nil {
		t.Fatal(err)
	}
	if err := app.runProbe(old, "", []probeTarget{{Path: t.TempDir() + "/missing.strm", Index: 1}}, true); err != nil {
		t.Fatal(err)
	}

	id := app.startTask("probe")
	if err := app.beginProbe(4); err != nil {
		t.Fatal(err)
	}
	app.probeTaskMu.Lock()
	app.probeStatus.taskID = id
	app.probeTaskMu.Unlock()
	app.completeProbe(id, probeTarget{Index: 1}, probeOutcome{Status: "success"})
	app.completeProbe(id, probeTarget{Index: 2}, probeOutcome{Status: "skipped"})
	app.completeProbe(id, probeTarget{Index: 3}, probeOutcome{Status: "cancelled"})

	resp, raw := embyRaw(t, ts, http.MethodGet, "/api/admin/tasks", token, "")
	var list struct {
		Items   []task `json:"items"`
		Running bool   `json:"running"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &list) != nil || !list.Running || len(list.Items) < 2 {
		t.Fatalf("tasks status %d: %s", resp.StatusCode, raw)
	}
	current, previous := list.Items[0], list.Items[1]
	if current.ID != id || current.Progress == nil || *current.Progress != (taskProgress{Done: 2, Total: 4}) || current.Result != nil {
		t.Fatalf("wrong progress for current run: %+v", current)
	}
	var summary map[string]any
	if previous.ID != old || previous.Progress != nil || json.Unmarshal(previous.Result, &summary) != nil {
		t.Fatalf("incorrect previous run: %+v", previous)
	}
	if summary["done"] != float64(1) || summary["total"] != float64(1) || summary["failed"] != float64(1) || len(summary) != 7 {
		t.Fatalf("unexpected persisted probe summary: %s", previous.Result)
	}
	detail, body := embyRaw(t, ts, http.MethodGet, "/api/admin/tasks/"+strconv.FormatInt(old, 10), token, "")
	var result struct {
		Result json.RawMessage `json:"result"`
	}
	if detail.StatusCode != http.StatusOK || json.Unmarshal(body, &result) != nil || string(result.Result) != string(previous.Result) {
		t.Fatalf("probe detail result differs from list: %s", body)
	}
	app.probeCancel()
	app.releaseNFO("probe")
}
