package store

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strings"
)

const playbackActivityMigrationVersion = 25

// Track activity on the session because the audit log is pruned independently.
var migration25Statements = []string{
	`ALTER TABLE playback_sessions ADD COLUMN last_activity_at TEXT NOT NULL DEFAULT ''`,
	`UPDATE playback_sessions AS s SET last_activity_at=COALESCE((
		SELECT e.created_at FROM playback_events e
		WHERE e.user_id=s.user_id AND e.session_key=s.session_key AND e.seq=s.last_event_seq
			AND e.kind IN ('start','progress')
	), s.started_at) WHERE s.stopped=0`,
}

func migration25Checksum() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(migration25Statements, "\n"))))
}

func applyMigration25(tx *sql.Tx) error {
	for _, statement := range migration25Statements {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("schema migration %d: %w", playbackActivityMigrationVersion, err)
		}
	}
	return nil
}
