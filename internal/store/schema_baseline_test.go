package store

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func execSchemaFixture(t *testing.T, db *sql.DB, statement string) {
	t.Helper()
	if _, err := db.Exec(statement); err != nil {
		t.Fatal(err)
	}
}

func TestBaselineRejectsUnknownOrModifiedLedger(t *testing.T) {
	for _, statement := range []string{
		"UPDATE schema_migrations SET checksum='tampered' WHERE version=1",
		"UPDATE schema_migrations SET checksum='tampered' WHERE version=2",
		"UPDATE schema_migrations SET checksum='tampered' WHERE version=3",
		"UPDATE schema_migrations SET checksum='tampered' WHERE version=4",
		"UPDATE schema_migrations SET checksum='tampered' WHERE version=5",
		"UPDATE schema_migrations SET checksum='tampered' WHERE version=6",
		"UPDATE schema_migrations SET checksum='tampered' WHERE version=7",
		"UPDATE schema_migrations SET checksum='tampered' WHERE version=8",
		"UPDATE schema_migrations SET checksum='tampered' WHERE version=9",
		"UPDATE schema_migrations SET checksum='tampered' WHERE version=11",
		"UPDATE schema_migrations SET checksum='tampered' WHERE version=12",
		"UPDATE schema_migrations SET checksum='tampered' WHERE version=13",
		"UPDATE schema_migrations SET checksum='tampered' WHERE version=14",
		"UPDATE schema_migrations SET checksum='tampered' WHERE version=15",
		"UPDATE schema_migrations SET checksum='tampered' WHERE version=25",
		"DELETE FROM schema_migrations WHERE version=5",
		"DELETE FROM schema_migrations WHERE version=29",
		"DROP TABLE schema_migrations",
		"INSERT INTO schema_migrations SELECT max(version)+1,'future','t0' FROM schema_migrations",
	} {
		t.Run(statement, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "check.db")
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			s.waitFeaturesReady()
			execSchemaFixture(t, s.db, statement)
			s.Close()
			if s, err := Open(path); err == nil {
				s.Close()
				t.Fatal("accepted unsupported/modified migration")
			} else if !strings.Contains(err.Error(), "v2.4.0 database baseline") {
				t.Fatal(err)
			}
		})
	}
}

func TestBaselineRejectsSchemaAndIndexDrift(t *testing.T) {
	for _, statement := range []string{
		"ALTER TABLE userdata ADD COLUMN unexpected TEXT",
		"ALTER TABLE schema_migrations RENAME TO old_ledger; CREATE TABLE schema_migrations(version INTEGER, checksum TEXT NOT NULL, applied_at TEXT NOT NULL); INSERT INTO schema_migrations SELECT * FROM old_ledger; DROP TABLE old_ledger",
		"DROP INDEX idx_movies_status; CREATE INDEX idx_movies_status ON movies(title)",
		"DROP INDEX idx_movies_visible_title; DROP INDEX idx_movies_visible_library_title; DROP INDEX idx_movies_visible_sortname; DROP TRIGGER movies_fts_insert; DROP TRIGGER movies_fts_update; DROP TRIGGER movies_fts_delete; DROP TABLE movies_fts; ALTER TABLE movies DROP COLUMN title",
		"ALTER TABLE movies ADD COLUMN generated_title TEXT GENERATED ALWAYS AS (title) VIRTUAL",
		"CREATE UNIQUE INDEX unexpected_unique_title ON movies(title)",
		"DROP INDEX idx_movies_status; CREATE INDEX idx_movies_status ON movies(status DESC)",
		"DROP INDEX idx_movies_status; CREATE INDEX idx_movies_status ON movies(status COLLATE NOCASE)",
		"DROP INDEX idx_movies_status; CREATE INDEX idx_movies_status ON movies(status) WHERE status='success'",
		"DROP INDEX idx_movies_library_status; CREATE INDEX idx_movies_library_status ON movies(status,library_id)",
	} {
		t.Run(statement, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "check.db")
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			s.waitFeaturesReady()
			execSchemaFixture(t, s.db, statement)
			s.Close()
			if s, err := Open(path); err == nil {
				s.Close()
				t.Fatal("accepted schema drift")
			} else if !strings.Contains(err.Error(), "schema drift") {
				t.Fatal(err)
			}
		})
	}
}

func TestBaselineReadOnlyEmptyDatabaseDoesNotCommit(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "empty.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	execSchemaFixture(t, db, "PRAGMA query_only=ON")
	if err := initializeSchema(db); err == nil {
		t.Fatal("initialized a read-only database")
	}
	var objects int
	if err := db.QueryRow("SELECT count(*) FROM sqlite_schema").Scan(&objects); err != nil || objects != 0 {
		t.Fatalf("failed bootstrap left %d objects: %v", objects, err)
	}
}

func TestBaselineRejectsMissingConstraints(t *testing.T) {
	for _, replacement := range [][2]string{
		{"source_path TEXT UNIQUE NOT NULL", "source_path TEXT NOT NULL"},
		{"path TEXT UNIQUE NOT NULL", "path TEXT NOT NULL"},
		{"username TEXT NOT NULL UNIQUE", "username TEXT NOT NULL"},
		{"CHECK(id=1)", "/* CHECK(id=1) is not a constraint */"},
		{"CHECK(id=1)", "CHECK(id>=1)"},
		{"PRIMARY KEY AUTOINCREMENT", "PRIMARY KEY"},
	} {
		t.Run(replacement[0]+replacement[1], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "invalid.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			execSchemaFixture(t, db, strings.Replace(baselineSchema, replacement[0], replacement[1], 1))
			for i, checksum := range baselineChecksums {
				if _, err := db.Exec("INSERT INTO schema_migrations VALUES(?,?,'fixture')", i+1, checksum); err != nil {
					t.Fatal(err)
				}
			}
			if s, err := Open(path); err == nil {
				s.Close()
				t.Fatal("accepted missing/mutated constraint")
			} else if !strings.Contains(err.Error(), "schema drift") {
				t.Fatal(err)
			}
			var count int
			if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE name='schema_migrations'").Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 1 {
				t.Fatal("invalid schema lost its existing ledger")
			}
		})
	}
}

func TestBaselineAcceptsEquivalentIndexSpelling(t *testing.T) {
	path := filepath.Join(t.TempDir(), "equivalent.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.waitFeaturesReady()
	execSchemaFixture(t, s.db, `DROP INDEX idx_movies_status;
create index if not exists "idx_movies_status" on "movies"("status" ASC)`)
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.waitFeaturesReady()
	s.Close()
}

func TestBaselineDoesNotDeleteHistoricalMovies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "retained.db")
	s := versionStore(t, path)
	execSchemaFixture(t, s.db, `INSERT INTO libraries(id,name,path) VALUES(1,'old','/old');
INSERT INTO movies(library_id,source_path,status,created_at,updated_at) VALUES(1,'/old/a.strm','incompatible','t0','t0')`)
	s.Close()
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reopened.waitFeaturesReady()
	var count int
	if err := reopened.db.QueryRow("SELECT COUNT(*) FROM movies WHERE status='incompatible'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("startup deleted historical records without an approved cleanup")
	}
}
