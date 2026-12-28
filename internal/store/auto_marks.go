package store

import (
	"database/sql"
)

// SetAutoMarks records scraper-owned provenance without changing tags or the
// scrape outcome. Ordinary indexing must never infer or replace this ownership.
func (s *Store) SetAutoMarks(movieID int64, marks []string) error {
	raw := "[]"
	if len(marks) > 0 {
		raw = jsonText(marks)
	}
	var version int64
	err := s.writeTx(func(tx *sql.Tx) error {
		var err error
		version, err = bumpGlobalVersionTx(tx)
		if err != nil {
			return err
		}
		var libraryID sql.NullInt64
		if err := tx.QueryRow("UPDATE movies SET auto_marks=? WHERE id=? RETURNING library_id", raw, movieID).Scan(&libraryID); err != nil {
			return err
		}
		if libraryID.Valid {
			return bumpLibraryVersionTx(tx, libraryID.Int64)
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.publishVersion(version)
	return nil
}
