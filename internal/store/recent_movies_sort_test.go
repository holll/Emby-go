package store

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRecentMoviesSortMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "recent.db")
	s := versionStore(t, path)
	// Recreate a v25 database with dense timestamp ties and all visibility states.
	for _, stmt := range []string{
		`DROP INDEX idx_movies_visible_recent`,
		`DROP INDEX idx_movies_visible_library_recent`,
		`DELETE FROM schema_migrations WHERE version=26`,
		`INSERT INTO libraries(id,name,path) VALUES(1,'one','/one'), (2,'two','/two')`,
		`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<1200)
		 INSERT INTO movies(id,library_id,source_path,status,title,created_at,updated_at)
		 SELECT n,1+n%2,'/movie-'||n||'.strm',CASE n%5 WHEN 0 THEN 'failed' WHEN 1 THEN 'manual' ELSE 'success' END,
		        'Movie '||n,printf('2026-01-01T00:00:%02dZ', n/200),'2026-01-01T00:00:00Z' FROM seq`,
		`ANALYZE`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	query := func(s *Store, libraryID int64) []int64 {
		t.Helper()
		movies, total, err := s.search(0, libraryID, nil, "", "", "", "", "", "", "", "", "", false, false, "created_at", true, 24, 12, "")
		if err != nil || len(movies) != 24 || total != 960/(1+int(libraryID)) {
			t.Fatalf("library=%d rows=%d total=%d err=%v", libraryID, len(movies), total, err)
		}
		ids := make([]int64, 0, len(movies))
		for _, movie := range movies {
			ids = append(ids, movie.ID)
		}
		return ids
	}
	all, one := query(s, 0), query(s, 1)
	s.Close()
	s = versionStore(t, path)
	if version, err := s.SchemaVersion(); err != nil || version != recentMoviesSortMigrationVersion {
		t.Fatalf("schema version=%d err=%v", version, err)
	}
	for _, tc := range []struct {
		libraryID int64
		index     string
		filter    string
		want      []int64
	}{
		{0, "idx_movies_visible_recent", "", all},
		{1, "idx_movies_visible_library_recent", " AND library_id=1", one},
	} {
		t.Run(tc.index, func(t *testing.T) {
			if got := query(s, tc.libraryID); !slices.Equal(got, tc.want) {
				t.Fatalf("page changed: got %v want %v", got, tc.want)
			}
			rows, err := s.db.Query("EXPLAIN QUERY PLAN SELECT " + movieCols + " FROM movies WHERE status IN ('success','manual')" + tc.filter + " ORDER BY created_at DESC,id ASC LIMIT 24 OFFSET 12")
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var plan []string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					t.Fatal(err)
				}
				plan = append(plan, detail)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			detail := strings.Join(plan, " | ")
			if !strings.Contains(detail, tc.index) || strings.Contains(detail, "TEMP B-TREE") {
				t.Fatalf("expected %s with no temp sort: %s", tc.index, detail)
			}
		})
	}
}
