package server

import (
	"errors"
	"testing"

	"emby-go/internal/scheduler"
)

func TestScheduledCoverUsesSharedSlotAndWaits(t *testing.T) {
	app, _, _ := collectionCoverFixture(t, map[string]bool{"a": true, "b": true, "c": true, "d": true})
	lib := onlyLibrary(t, app)
	task := scheduler.Task{Type: "cover_library", Params: map[string]any{"library_id": lib.ID}}
	_, run, err := app.prepareCoverTask(nil, coverOptions{}, "auto")
	if err != nil {
		t.Fatal(err)
	}
	if err = app.runScheduledTask(t.Context(), task); !errors.Is(err, scheduler.ErrBusy) {
		t.Errorf("shared cover slot: got %v", err)
	}
	if err = run(); err != nil {
		t.Fatal(err)
	}
	if err = app.runScheduledTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := app.db.AppliedLibraryCover(lib.ID); err != nil || !ok {
		t.Fatalf("library cover absent at completion: %v %v", ok, err)
	}
	if err = app.runScheduledTask(t.Context(), scheduler.Task{Type: "cover_collection"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := app.db.AppliedCover("系列A"); err != nil || !ok {
		t.Fatalf("collection cover absent at completion: %v %v", ok, err)
	}
}

func TestScheduledCoverRejectsUnsafeOrMismatchedOptions(t *testing.T) {
	for _, tc := range []struct {
		kind   string
		params map[string]any
	}{
		{"cover_library", map[string]any{"library_id": -1}},
		{"cover_library", map[string]any{"overwrite": true}},
		{"cover_collection", map[string]any{"library_id": 1}},
	} {
		if _, err := normalizeParams(tc.kind, tc.params); err == nil {
			t.Errorf("accepted %s %+v", tc.kind, tc.params)
		}
	}
}

func TestScheduledScanSavesLibraryResults(t *testing.T) {
	app, _, _ := collectionCoverFixture(t, map[string]bool{"a": false})
	if err := app.runScheduledTask(t.Context(), scheduler.Task{ID: 1, Type: "scan"}); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := app.db.TaskRecordByID(app.nextTaskID)
	if err != nil || !ok || rec.Status != "success" {
		t.Fatalf("task summary: %+v %v %v", rec, ok, err)
	}
	// The same typed result used by the asynchronous manual scan is persisted.
	if rec.ResultJSON == "" {
		t.Fatal("missing scan result")
	}
}
