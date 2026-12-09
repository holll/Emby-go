package server

import (
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"emby-go/internal/cache"
	"emby-go/internal/store"
)

type coverCountingCache struct {
	*cache.Memory
	sets int
}

func (c *coverCountingCache) Set(key string, value []byte, ttl time.Duration) {
	c.sets++
	c.Memory.Set(key, value, ttl)
}

func coverCacheFixture(tb testing.TB) (*App, *coverCountingCache, [2]store.Library, store.Movie) {
	tb.Helper()
	db, err := store.Open(filepath.Join(tb.TempDir(), "cover.db"))
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { db.Close() })
	if err := db.InitializeAdministrator("admin", "fixture-cover-cache"); err != nil {
		tb.Fatal(err)
	}
	count := &coverCountingCache{Memory: cache.NewMemory(4096)}
	a := &App{db: db, cache: count, imgMeta: cache.NewMemory(128)}
	var libs [2]store.Library
	for i, name := range []string{"with-art", "without-art"} {
		libs[i], err = db.AddLibrary(name, tb.TempDir())
		if err != nil {
			tb.Fatal(err)
		}
	}
	movie := store.Movie{
		LibraryID: libs[0].ID, SourcePath: filepath.Join(libs[0].Path, "movie.strm"),
		Status: "success", Title: "Movie", BackdropPath: filepath.Join(libs[0].Path, "fanart.webp"),
	}
	movie.ID, err = db.IndexMovie(movie, 0, time.Unix(1, 0), nil)
	if err != nil {
		tb.Fatal(err)
	}
	if a.libraryCoverPath(libs[0]) != movie.BackdropPath || a.libraryCoverPath(libs[1]) != "" {
		tb.Fatal("fixture did not resolve present and empty covers")
	}
	return a, count, libs, movie
}

func TestLibraryCoverCacheIgnoresUserDataChanges(t *testing.T) {
	a, count, libs, movie := coverCacheFixture(t)
	globalBefore := a.db.Version("g:version")
	libraryKey := "lib:" + strconv.FormatInt(movie.LibraryID, 10) + ":version"
	libraryBefore := a.db.Version(libraryKey)
	count.sets = 0
	if _, err := a.db.SetIndexedFavoriteDataForUser(1, movie.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.SetIndexedLikesDataForUser(1, movie.ID, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.SetIndexedHideFromResumeDataForUser(1, movie.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.SetIndexedPlayedDataForUser(1, movie.ID, true); err != nil {
		t.Fatal(err)
	}
	if a.db.Version("g:version") == globalBefore || a.db.Version(libraryKey) == libraryBefore {
		t.Fatal("userdata must still invalidate existing list and detail versions")
	}
	if a.libraryCoverPath(libs[0]) != movie.BackdropPath || a.libraryCoverPath(libs[1]) != "" || count.sets != 0 {
		t.Fatalf("userdata invalidated warmed covers: %d refills", count.sets)
	}

	// A real catalog write must still invalidate a cached miss.
	movie.LibraryID = libs[1].ID
	movie.SourcePath = filepath.Join(libs[1].Path, "new.strm")
	movie.BackdropPath = filepath.Join(libs[1].Path, "new-fanart.webp")
	if _, err := a.db.IndexMovie(movie, 0, time.Unix(1, 0), nil); err != nil {
		t.Fatal(err)
	}
	if got := a.libraryCoverPath(libs[1]); got != movie.BackdropPath || count.sets != 1 {
		t.Fatalf("cover after indexing = %q, refills=%d", got, count.sets)
	}
}

// Alternate genuine SQLite user writes with two visible library-cover reads.
// Each iteration reads a positive and a negative result using the real cache.
func BenchmarkLibraryCoverAfterFavorite(b *testing.B) {
	a, count, libs, movie := coverCacheFixture(b)
	count.sets = 0
	favorite := false
	b.ReportAllocs()
	for b.Loop() {
		favorite = !favorite
		if got, err := a.db.SetIndexedFavoriteDataForUser(1, movie.ID, favorite); err != nil || got.IsFavorite != favorite {
			b.Fatalf("favorite = %t, %v", got.IsFavorite, err)
		}
		if a.libraryCoverPath(libs[0]) != movie.BackdropPath || a.libraryCoverPath(libs[1]) != "" {
			b.Fatal("favorite changed a library cover")
		}
	}
	b.ReportMetric(float64(count.sets)/float64(b.N), "cover-refills/op")
}
