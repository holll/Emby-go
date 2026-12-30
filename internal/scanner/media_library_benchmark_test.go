package scanner

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"emby-go/internal/store"
)

// Same on-disk catalog for all three stages. Creation of files, schema and
// library configuration is outside the timer; list reads bypass HTTP caches.
func BenchmarkMediaLibrary(b *testing.B) {
	const movies = 200
	roots := []string{b.TempDir(), b.TempDir()}
	for i := range movies {
		name := fmt.Sprintf("Film-%04d", i)
		dir := filepath.Join(roots[i%2], name)
		if err := os.Mkdir(dir, 0755); err != nil {
			b.Fatal(err)
		}
		base := filepath.Join(dir, name)
		scanWrite(b, base+".strm", "https://media.invalid/main.mp4")
		if i%5 == 0 {
			scanWrite(b, base+"-C.strm", "https://media.invalid/sub.mp4")
		}
		if i%4 != 3 {
			scanWrite(b, base+".nfo", fmt.Sprintf("<movie><title>影片 %04d</title><genre>剧情</genre><actor><name>演员 %02d</name></actor></movie>", i, i%20))
		}
	}
	open := func(b *testing.B) (*store.Store, store.Library) {
		s, err := store.Open(filepath.Join(b.TempDir(), "catalog.db"))
		if err != nil {
			b.Fatal(err)
		}
		lib, err := s.AddLibrary("catalog", roots...)
		if err != nil {
			b.Fatal(err)
		}
		return s, lib
	}
	b.Run("First", func(b *testing.B) {
		for b.Loop() {
			b.StopTimer()
			s, lib := open(b)
			b.StartTimer()
			got, err := ScanWithOptions(b.Context(), s, lib, ScanOptions{Mode: ScanModeFull}, nil)
			b.StopTimer()
			s.Close()
			if err != nil || got.Added != movies || got.AddedPending != movies/4 || !got.CleanupPerformed {
				b.Fatalf("first: added=%d pending=%d cleanup=%v err=%v", got.Added, got.AddedPending, got.CleanupPerformed, err)
			}
			b.StartTimer()
		}
	})
	s, lib := open(b)
	defer s.Close()
	if _, err := ScanWithOptions(b.Context(), s, lib, ScanOptions{Mode: ScanModeFull}, nil); err != nil {
		b.Fatal(err)
	}
	b.Run("Unchanged", func(b *testing.B) {
		for b.Loop() {
			got, err := ScanWithOptions(b.Context(), s, lib, ScanOptions{Mode: ScanModeIncremental}, nil)
			if err != nil || got.UnchangedGroups != movies || got.IndexChanged || !got.CleanupPerformed {
				b.Fatalf("incremental: unchanged=%d changed=%v cleanup=%v err=%v", got.UnchangedGroups, got.IndexChanged, got.CleanupPerformed, err)
			}
		}
	})
	b.Run("List50", func(b *testing.B) {
		q := store.AdminQuery{LibraryID: lib.ID, Limit: 50, SortBy: "title"}
		for b.Loop() {
			page, total, err := s.SearchAdmin(q)
			if err != nil || total != movies*3/4 || len(page) != q.Limit {
				b.Fatalf("list: %d/%d %v", len(page), total, err)
			}
		}
	})
}
