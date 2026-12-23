package store

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strings"
)

const libraryPathsMigrationVersion = 29

// A library may own several roots. libraries.path stays the first root for
// compatibility with existing readers and API clients; library_paths is the
// full ordered list. Rows are backfilled from the legacy column.
var migration29Statements = []string{
	`CREATE TABLE IF NOT EXISTS library_paths (library_id INTEGER NOT NULL, path TEXT NOT NULL UNIQUE, position INTEGER NOT NULL, PRIMARY KEY(library_id, position), FOREIGN KEY(library_id) REFERENCES libraries(id) ON DELETE CASCADE)`,
	`INSERT INTO library_paths(library_id,path,position) SELECT id,path,0 FROM libraries`,
}

func migration29Checksum() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(migration29Statements, "\n"))))
}

func applyMigration29(tx *sql.Tx) error {
	for _, statement := range migration29Statements {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("schema migration %d: %w", libraryPathsMigrationVersion, err)
		}
	}
	return nil
}
