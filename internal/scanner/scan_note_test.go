package scanner

import (
	"path/filepath"
	"strings"
	"testing"

	"emby-go/internal/store"
)

func TestRescanOneScanNote(t *testing.T) {
	root := t.TempDir()
	s := newStore(t, root)
	lib, err := s.AddLibrary("L", root)
	if err != nil {
		t.Fatal(err)
	}
	source, nfo := filepath.Join(root, "movie.strm"), filepath.Join(root, "movie.nfo")
	scanWrite(t, source, "https://media.test/file.mp4")
	if result, err := RescanOne(s, lib, source); err != nil || result.Pending != 1 {
		t.Fatalf("initial scan: %+v %v", result, err)
	}
	id := mustID(t, s, source)
	check := func(status, title, note string) {
		t.Helper()
		m, err := s.Movie(id)
		if err != nil || m.Status != status || m.Title != title || m.LastScrapeError != note {
			t.Fatalf("status=%q title=%q note=%q err=%v", m.Status, m.Title, m.LastScrapeError, err)
		}
	}
	// 缺失不代表已修复；即使此前留有扫描备注，也必须保留。
	note := store.ScanNFONotePrefix + "bad XML"
	if err := s.SetScrapeResult(id, note); err != nil {
		t.Fatal(err)
	}
	if result, err := RescanOne(s, lib, source); err != nil || result.Pending != 1 {
		t.Fatalf("missing: %+v %v", result, err)
	}
	check("pending", "", note)

	scanWrite(t, nfo, "<movie><title>fixed</title><actor><name>actor</name></actor></movie>")
	db := scanDB(t, root)
	if _, err := db.Exec(`CREATE TRIGGER fail_note BEFORE UPDATE OF last_scrape_error ON movies
        WHEN NEW.last_scrape_error='' BEGIN SELECT RAISE(ABORT,'note-failure'); END`); err != nil {
		t.Fatal(err)
	}
	before := s.Version("g:version")
	result, err := RescanOne(s, lib, source)
	if err == nil || !strings.Contains(err.Error(), "note-failure") || result.Success != 0 || len(result.IndexedSources) != 0 {
		t.Fatalf("failed repair: %+v %v", result, err)
	}
	check("pending", "", note)
	if actors, err := s.Actors(id); err != nil || len(actors) != 0 || s.Version("g:version") != before {
		t.Fatalf("partial commit: actors=%v version=%s err=%v", actors, s.Version("g:version"), err)
	}
	if _, err := db.Exec(`DROP TRIGGER fail_note`); err != nil {
		t.Fatal(err)
	}
	if result, err := RescanOne(s, lib, source); err != nil || result.Success != 1 {
		t.Fatalf("repair: %+v %v", result, err)
	}
	check("success", "fixed", "")

	if err := s.MarkIndexedManual(source, nfo); err != nil {
		t.Fatal(err)
	}
	scanWrite(t, nfo, "<movie><title>broken")
	if result, err := RescanOne(s, lib, source); err != nil || result.UnreadableNFO != 1 {
		t.Fatalf("broken manual: %+v %v", result, err)
	}
	m, err := s.Movie(id)
	if err != nil || m.Status != "manual" || m.Title != "fixed" || !strings.HasPrefix(m.LastScrapeError, store.ScanNFONotePrefix) {
		t.Fatalf("manual row after broken NFO: %+v %v", m, err)
	}
	scanWrite(t, nfo, "<movie><title>manual</title></movie>")
	for _, message := range []string{"", "scrape failed", store.ScrapeConfirmPrefix + "candidate"} {
		if message != "" {
			if err := s.SetScrapeResult(id, message); err != nil {
				t.Fatal(err)
			}
		}
		if result, err := ReindexOne(s, lib, source); err != nil || result.Success != 1 {
			t.Fatalf("manual repair: %+v %v", result, err)
		}
		check("manual", "manual", message)
	}
}
