package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCommitScrapeRefreshTransitionsStatuses(t *testing.T) {
	root := t.TempDir()
	s := versionStore(t, filepath.Join(t.TempDir(), "refresh.db"))
	lib, err := s.AddLibrary("Lib", root)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "films")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	paths := make(map[string]string)
	for _, name := range []string{"pending", "manual", "image"} {
		path := filepath.Join(dir, name+".strm")
		if err := os.WriteFile(path, []byte("https://media.test/movie.mp4\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		paths[name] = path
	}
	ids := make(map[string]int64)
	for _, name := range []string{"pending", "manual", "image"} {
		id, err := s.IndexMovie(Movie{LibraryID: lib.ID, SourcePath: paths[name], OutputDir: dir, Status: "pending"}, 1, time.Unix(1, 0), nil)
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = id
	}
	if err := s.MarkIndexedManual(paths["manual"], filepath.Join(dir, "manual.nfo")); err != nil {
		t.Fatal(err)
	}
	updates := []ScrapeIndexUpdate{
		{Movie: Movie{ID: ids["pending"], LibraryID: lib.ID, SourcePath: paths["pending"], OutputDir: dir, Status: "pending", Title: "New", NFOPath: filepath.Join(dir, "pending.nfo")}, Size: 2, Mtime: time.Unix(2, 0), MetadataWritten: true},
		{Movie: Movie{ID: ids["manual"], LibraryID: lib.ID, SourcePath: paths["manual"], OutputDir: dir, Status: "success", Title: "New", NFOPath: filepath.Join(dir, "manual.nfo")}, Size: 2, Mtime: time.Unix(2, 0), MetadataWritten: true},
		{Movie: Movie{ID: ids["image"], LibraryID: lib.ID, SourcePath: paths["image"], OutputDir: dir, Status: "pending", PosterPath: filepath.Join(dir, "poster.jpg")}, Size: 2, Mtime: time.Unix(2, 0)},
	}
	if err := s.CommitScrapeRefresh(t.Context(), lib, updates); err != nil {
		t.Fatal(err)
	}
	if movie, err := s.Movie(ids["pending"]); err != nil || movie.Status != "success" || movie.Title != "New" || movie.NFOPath == "" {
		t.Fatalf("pending row after metadata refresh: %+v %v", movie, err)
	}
	if movie, err := s.Movie(ids["manual"]); err != nil || movie.Status != "manual" || movie.Title != "New" {
		t.Fatalf("manual row after metadata refresh: %+v %v", movie, err)
	}
	if movie, err := s.Movie(ids["image"]); err != nil || movie.Status != "pending" || movie.PosterPath != filepath.Join(dir, "poster.jpg") {
		t.Fatalf("image-only refresh changed status: %+v %v", movie, err)
	}
}
