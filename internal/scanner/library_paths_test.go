package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestScanMergesLibraryRootsAndReconcilesRootChanges(t *testing.T) {
	base := t.TempDir()
	r1, r2 := filepath.Join(base, "r1"), filepath.Join(base, "r2")
	for _, dir := range []string{r1, r2} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s := newStore(t, base)
	a := filepath.Join(r1, "A.strm")
	stale := filepath.Join(r1, "Stale.strm")
	b := filepath.Join(r2, "B.strm")
	scanWrite(t, a, "https://media.test/a.mp4")
	scanWrite(t, stale, "https://media.test/stale.mp4")
	scanWrite(t, b, "https://media.test/b.mp4")
	lib, err := s.AddLibraryWithPaths("Multi", []string{r1, r2})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := ScanWithOptions(context.Background(), s, lib, ScanOptions{Mode: ScanModeFull}, nil); err != nil {
		t.Fatalf("initial scan: %+v %v", res, err)
	}
	for _, path := range []string{a, stale, b} {
		if _, err := s.MovieIDByPath(path); err != nil {
			t.Fatalf("initial scan missed %s: %v", path, err)
		}
	}
	// 一个库的两个根目录必须合并为同一个 inventory：删掉 r1 一个文件后增量扫描仍可清理，
	// 同时 r2 的影片保留。
	if err := os.Remove(stale); err != nil {
		t.Fatal(err)
	}
	res, err := ScanWithOptions(context.Background(), s, lib, ScanOptions{Mode: ScanModeIncremental}, nil)
	if err != nil || res.Deleted != 1 || !res.CleanupPerformed {
		t.Fatalf("root union incremental scan = %+v %v", res, err)
	}
	if _, err := s.MovieIDByPath(a); err != nil {
		t.Fatalf("r1 movie lost: %v", err)
	}
	if _, err := s.MovieIDByPath(b); err != nil {
		t.Fatalf("r2 movie lost: %v", err)
	}

	// 更新只改配置、不扫描：旧根 r2 的影片先保留，下一次完整扫描当前根后才清理。
	lib, err = s.UpdateLibrary(lib.ID, "Multi", []string{r1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.MovieIDByPath(b); err != nil {
		t.Fatalf("update must not delete old-root movie: %v", err)
	}
	res, err = ScanWithOptions(context.Background(), s, lib, ScanOptions{Mode: ScanModeIncremental}, nil)
	if err != nil || res.Deleted != 1 || !res.CleanupPerformed {
		t.Fatalf("scan after root removal = %+v %v", res, err)
	}
	if _, err := s.MovieIDByPath(b); err == nil {
		t.Fatal("old root movie still indexed after complete scan")
	}
	if _, err := s.MovieIDByPath(a); err != nil {
		t.Fatalf("remaining root movie lost: %v", err)
	}
}

func TestScanUnavailableRootPreventsCleanup(t *testing.T) {
	base := t.TempDir()
	r1, r2 := filepath.Join(base, "r1"), filepath.Join(base, "r2")
	for _, dir := range []string{r1, r2} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s := newStore(t, base)
	a := filepath.Join(r1, "A.strm")
	b := filepath.Join(r2, "B.strm")
	scanWrite(t, a, "https://media.test/a.mp4")
	scanWrite(t, b, "https://media.test/b.mp4")
	lib, err := s.AddLibraryWithPaths("Multi", []string{r1, r2})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := ScanWithOptions(context.Background(), s, lib, ScanOptions{Mode: ScanModeFull}, nil); err != nil {
		t.Fatalf("initial scan: %+v %v", res, err)
	}
	// 新根不可枚举时不得清理任何已有索引，包括已消失文件对应的旧行。
	if err := os.Remove(a); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(base, "r2-gone")
	if err := os.Rename(r2, gone); err != nil {
		t.Fatal(err)
	}
	res, err := ScanWithOptions(context.Background(), s, lib, ScanOptions{Mode: ScanModeFull}, nil)
	if err == nil || res.CleanupPerformed {
		t.Fatalf("unavailable root scan = %+v %v, want error and no cleanup", res, err)
	}
	for _, path := range []string{a, b} {
		if _, err := s.MovieIDByPath(path); err != nil {
			t.Fatalf("unavailable root caused cleanup of %s: %v", path, err)
		}
	}
	// 根恢复后完整扫描才允许清理。
	if err := os.Rename(gone, r2); err != nil {
		t.Fatal(err)
	}
	res, err = ScanWithOptions(context.Background(), s, lib, ScanOptions{Mode: ScanModeFull}, nil)
	if err != nil || res.Deleted != 1 || !res.CleanupPerformed {
		t.Fatalf("recovered root scan = %+v %v", res, err)
	}
	if _, err := s.MovieIDByPath(a); err == nil {
		t.Fatal("stale movie was not cleaned after roots recovered")
	}
	if _, err := s.MovieIDByPath(b); err != nil {
		t.Fatalf("available root movie lost: %v", err)
	}
}
