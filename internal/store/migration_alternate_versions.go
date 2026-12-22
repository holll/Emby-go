package store

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strings"
)

const alternateVersionsMigrationVersion = 27

// Same-directory STRM alternate versions ride on the primary movie row as a
// JSON array. The column is only written by scan group commits so other scan
// and scrape paths keep the value by omission.
var migration27Statements = []string{
	`ALTER TABLE movies ADD COLUMN alternate_versions TEXT NOT NULL DEFAULT '[]'`,
}

func migration27Checksum() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(migration27Statements, "\n"))))
}

func applyMigration27(tx *sql.Tx) error {
	for _, statement := range migration27Statements {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("schema migration %d: %w", alternateVersionsMigrationVersion, err)
		}
	}
	return nil
}
