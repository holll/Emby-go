package store

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strings"
)

const versionGroupsMigrationVersion = 28

// Same-directory version groups get an identity independent of whichever
// source is currently the default, plus materialized derived tags and the
// read-only legacy NFO fallback path. All three columns are group-owned and
// intentionally excluded from movie upserts.
var migration28Statements = []string{
	`ALTER TABLE movies ADD COLUMN version_group_key TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE movies ADD COLUMN version_tags TEXT NOT NULL DEFAULT '[]'`,
	`ALTER TABLE movies ADD COLUMN version_nfo_path TEXT NOT NULL DEFAULT ''`,
	`CREATE INDEX IF NOT EXISTS idx_movies_version_group ON movies(library_id, version_group_key) WHERE version_group_key <> ''`,
}

func migration28Checksum() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(migration28Statements, "\n"))))
}

func applyMigration28(tx *sql.Tx) error {
	for _, statement := range migration28Statements {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("schema migration %d: %w", versionGroupsMigrationVersion, err)
		}
	}
	return nil
}
