package store

import (
	"slices"
	"testing"
	"time"
)

func TestExtraBackdropOrderedRoundTripAndDiagnostics(t *testing.T) {
	s, libID := newFeatureStore(t)
	m := Movie{LibraryID: libID, SourcePath: "/fixture/A.strm", Status: "success", Title: "retained", BackdropPath: "/fixture/fanart.webp"}
	mtime := time.Unix(1234, 0)
	id, err := s.IndexMovie(m, 10, mtime, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range [][]string{{"/fixture/extrafanart/fanart2.jpg", "/fixture/extrafanart/fanart10.jpg"}, nil} {
		m.ExtraBackdrops = want
		if gotID, err := s.IndexMovie(m, 10, mtime, nil); err != nil || gotID != id {
			t.Fatalf("upsert ID=%d err=%v", gotID, err)
		}
		got, err := s.Movie(id)
		if err != nil || !slices.Equal(got.ExtraBackdrops, want) || got.BackdropPath != m.BackdropPath {
			t.Fatalf("movie=%+v want=%v err=%v", got, want, err)
		}
		var raw string
		if err := s.db.QueryRow("SELECT extra_backdrops FROM movies WHERE id=?", id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if len(want) == 0 && raw != "[]" {
			t.Fatalf("empty extras encoded as %q", raw)
		}
	}
	if _, err := s.db.Exec("UPDATE movies SET extra_backdrops='not-json' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	got, err := s.Movie(id)
	if err != nil || len(got.ExtraBackdrops) != 0 || got.Title != m.Title {
		t.Fatalf("corrupt display fallback=%+v err=%v", got, err)
	}
	report, err := s.CorruptedJSON(10)
	if err != nil || report.Total != 1 || len(report.Items) != 1 || report.Items[0].MovieID != id || report.Items[0].Column != "extra_backdrops" {
		t.Fatalf("diagnostic=%+v err=%v", report, err)
	}
}
