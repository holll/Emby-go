//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"emby-go/internal/scanner"
)

type nativeScanTask struct {
	ID     int64           `json:"task_id"`
	Status string          `json:"status"`
	Error  string          `json:"error"`
	Result *scanner.Result `json:"result"`
}

// Preserve the fixture's original scan deadline across submission and polling.
func nativeScan(t *testing.T, client *http.Client, base, token, query, want string) nativeScanTask {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), client.Timeout)
	defer cancel()
	call := func(method, path string, status int) nativeScanTask {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Emby-Token", token)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status {
			t.Fatalf("%s %s: status=%d want=%d err=%v body=%s", method, path, resp.StatusCode, status, err, raw)
		}
		var task nativeScanTask
		if err := json.Unmarshal(raw, &task); err != nil {
			t.Fatalf("%s: %v %s", path, err, raw)
		}
		return task
	}
	accepted := call(http.MethodPost, "/api/admin/tasks/scan"+query, http.StatusAccepted)
	if accepted.ID <= 0 || accepted.Status != "queued" {
		t.Fatalf("scan submission: %+v", accepted)
	}
	path := fmt.Sprintf("/api/admin/tasks/%d", accepted.ID)
	for {
		task := call(http.MethodGet, path, http.StatusOK)
		if task.ID != accepted.ID {
			t.Fatalf("%s: wrong task %d", path, task.ID)
		}
		if task.Status == "queued" || task.Status == "running" {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if task.Status != want || task.Result == nil {
			t.Fatalf("%s: want %s with result, got %+v", path, want, task)
		}
		return task
	}
}
