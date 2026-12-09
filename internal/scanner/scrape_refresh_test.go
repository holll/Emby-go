package scanner

import (
	"os"
	"path/filepath"
	"testing"
)

func TestScrapeRefreshCommitsExistingCDGroupOnce(t *testing.T) {
	root := t.TempDir()
	s := newStore(t, root)
	lib, err := s.AddLibrary("Test", root)
	if err != nil {
		t.Fatal(err)
	}
	var writes []ScrapeWrite
	for _, name := range []string{"Film-CD2", "Film-CD3"} {
		source, nfoPath := filepath.Join(root, name+".strm"), filepath.Join(root, name+".nfo")
		if err := os.WriteFile(source, []byte("https://media.test/movie.mp4\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(nfoPath, []byte("<movie><title>Old</title></movie>"), 0o644); err != nil {
			t.Fatal(err)
		}
		writes = append(writes, ScrapeWrite{LibraryID: lib.ID, SourcePath: source, NFOPath: nfoPath})
	}
	if _, err := ScanWithOptions(t.Context(), s, lib, ScanOptions{Mode: ScanModeFull}, nil); err != nil {
		t.Fatal(err)
	}
	for i, w := range writes {
		id, err := s.MovieIDByPath(w.SourcePath)
		if err != nil {
			t.Fatal(err)
		}
		writes[i].MovieID = id
		if err := os.WriteFile(w.NFOPath, []byte("<movie><title>New</title></movie>"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	before := s.Version("g:version")
	if err := os.WriteFile(writes[1].NFOPath, []byte("<movie><title>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if count, err := RefreshScrapeWrites(t.Context(), s, writes); count != 0 || err == nil || s.Version("g:version") != before {
		t.Fatalf("invalid NFO must block the affected group: %d %v", count, err)
	}
	if movie, err := s.Movie(writes[0].MovieID); err != nil || movie.Title != "Old" {
		t.Fatalf("uncommitted sibling: %+v %v", movie, err)
	}
	if err := os.WriteFile(writes[1].NFOPath, []byte("<movie><title>New</title></movie>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if count, err := RefreshScrapeWrites(t.Context(), s, writes); count != 1 || err != nil || s.Version("g:version") == before {
		t.Fatalf("expected one committed group: %d %v", count, err)
	}
	for _, w := range writes {
		movie, err := s.Movie(w.MovieID)
		if err != nil || movie.Title != "New" || len(movie.AdditionalParts) != 0 {
			t.Fatalf("modified indexed sibling: %+v %v", movie, err)
		}
	}
	states, err := s.LoadScanGroups(lib.ID)
	if err != nil || len(states) != 0 {
		t.Fatalf("partial refresh retained or claimed a full baseline: %v %v", states, err)
	}
}
