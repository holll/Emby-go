package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestLibraryPathsPersistUpdateAndValidate(t *testing.T) {
	base := t.TempDir()
	mkdir := func(name string) string {
		dir := filepath.Join(base, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	a, b, c := mkdir("a"), mkdir("b"), mkdir("c")
	parent, child := mkdir("parent"), mkdir("parent/child")
	file := filepath.Join(base, "file.strm")
	if err := os.WriteFile(file, []byte("https://media.test/a.mp4"), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := Open(filepath.Join(base, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	lib, err := s.AddLibrary("  Movies  ", a, b)
	if err != nil {
		t.Fatal(err)
	}
	if lib.Name != "Movies" || lib.Path != a || !reflect.DeepEqual(lib.Paths, []string{a, b}) {
		t.Fatalf("created library = %+v", lib)
	}
	loaded, err := s.Library(lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Path != a || !reflect.DeepEqual(loaded.Paths, []string{a, b}) {
		t.Fatalf("loaded library = %+v", loaded)
	}
	libs, err := s.Libraries()
	if err != nil {
		t.Fatal(err)
	}
	if len(libs) != 1 || !reflect.DeepEqual(libs[0].Paths, []string{a, b}) {
		t.Fatalf("libraries = %+v", libs)
	}

	// 次根也不能被另一个库接管；显式改名保留全部根目录。
	if _, err := s.AddLibrary("Overlap", b); !errors.Is(err, ErrLibraryRootConflict) {
		t.Fatalf("secondary root conflict: %v", err)
	}
	renamed, err := s.UpdateLibrary(lib.ID, "Renamed", loaded.Paths)
	if err != nil {
		t.Fatal(err)
	}
	if renamed.ID != lib.ID || renamed.Name != "Renamed" || !reflect.DeepEqual(renamed.Paths, []string{a, b}) {
		t.Fatalf("rename = %+v", renamed)
	}

	// 更新名称与完整路径列表（顺序、增删同时生效）。
	updated, err := s.UpdateLibrary(lib.ID, "Movies", []string{c, a})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "Movies" || updated.Path != c || !reflect.DeepEqual(updated.Paths, []string{c, a}) {
		t.Fatalf("updated library = %+v", updated)
	}

	for name, paths := range map[string][]string{
		"empty list":  nil,
		"missing dir": {filepath.Join(base, "missing")},
		"file":        {file},
		"duplicate":   {a, a},
		"nested":      {parent, child},
		"empty path":  {""},
	} {
		t.Run("invalid "+name, func(t *testing.T) {
			if _, err := s.UpdateLibrary(lib.ID, "Movies", paths); !errors.Is(err, ErrLibraryPathInvalid) {
				t.Fatalf("err = %v, want ErrLibraryPathInvalid", err)
			}
		})
	}
	if _, err := s.UpdateLibrary(lib.ID, " ", []string{a}); !errors.Is(err, ErrLibraryPathInvalid) {
		t.Fatalf("empty name err = %v", err)
	}

	// 其他库占用同一根目录、父目录，或索引来源落在候选根目录中，均视为冲突。
	if _, err := s.AddLibrary("Other", parent); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateLibrary(lib.ID, "Movies", []string{a, child}); !errors.Is(err, ErrLibraryRootConflict) {
		t.Fatalf("nested other library err = %v, want ErrLibraryRootConflict", err)
	}
	if _, err := s.AddLibrary("Overlap", parent); !errors.Is(err, ErrLibraryRootConflict) {
		t.Fatalf("overlap err = %v, want ErrLibraryRootConflict", err)
	}
	otherLib, err := s.Libraries()
	if err != nil {
		t.Fatal(err)
	}
	var otherID int64
	for _, item := range otherLib {
		if item.Name == "Other" {
			otherID = item.ID
		}
	}
	if otherID == 0 {
		t.Fatalf("other library not found in %+v", otherLib)
	}
	staleDir := mkdir("stale")
	if _, err := s.IndexMovie(Movie{
		LibraryID:  otherID,
		Title:      "stale",
		SourcePath: filepath.Join(staleDir, "stale.strm"),
		Status:     "success",
	}, 0, time.Time{}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddLibrary("Archived", staleDir); !errors.Is(err, ErrLibraryRootConflict) {
		t.Fatalf("archived source conflict err = %v, want ErrLibraryRootConflict", err)
	}

	if _, err := s.UpdateLibrary(999999, "Missing", []string{a}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing library update err = %v, want sql.ErrNoRows", err)
	}
}
