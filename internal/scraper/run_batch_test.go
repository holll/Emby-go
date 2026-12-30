package scraper

import (
	"context"
	"fmt"
	"testing"
	"time"

	"emby-go/internal/store"
)

// DB-10：Run 不再整库装载候选，250 部（>200 批大小）也要全部处理到。
func TestRunStreamsCandidatesAcrossBatches(t *testing.T) {
	backend := fakeBackend(t)
	sc := newTestScraper(t, backend.URL, DefaultConfig())
	lib, err := sc.store.AddLibrary("AV", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := range 250 {
		if _, err := sc.store.IndexMovie(store.Movie{
			LibraryID: lib.ID, SourcePath: fmt.Sprintf("/tmp/av/x%03d.strm", i),
			Status: "pending",
		}, 0, time.Now(), nil); err != nil {
			t.Fatal(err)
		}
	}
	progress, err := sc.Run(context.Background(), 250, RunOptions{LibraryID: lib.ID, OnlyMissing: true})
	if err != nil {
		t.Fatal(err)
	}
	if progress.Total != 250 || progress.Done != 250 {
		t.Fatalf("进度 = %+v，期望 total/done 均为 250", progress)
	}
	if progress.Done != progress.Success+progress.Skipped+progress.Failed {
		t.Fatalf("done 与分类合计不一致: %+v", progress)
	}
}

// 本轮计划数已由受理入口计算；即使库内还有更多候选，也只处理前 N 部。
func TestRunStreamsHonorsAcceptedTotal(t *testing.T) {
	backend := fakeBackend(t)
	sc := newTestScraper(t, backend.URL, DefaultConfig())
	lib, err := sc.store.AddLibrary("AV", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if _, err := sc.store.IndexMovie(store.Movie{
			LibraryID: lib.ID, SourcePath: fmt.Sprintf("/tmp/av/y%d.strm", i),
			Status: "pending",
		}, 0, time.Now(), nil); err != nil {
			t.Fatal(err)
		}
	}
	progress, err := sc.Run(context.Background(), 2, RunOptions{LibraryID: lib.ID, OnlyMissing: true})
	if err != nil {
		t.Fatal(err)
	}
	if progress.Total != 2 || progress.Done != 2 {
		t.Fatalf("进度 = %+v，期望 total/done 均为 2", progress)
	}
}
