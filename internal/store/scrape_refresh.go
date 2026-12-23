package store

import (
	"context"
	"database/sql"
	"time"
)

// ScrapeIndexUpdate is the projection of files written by one scrape item.
// With no NFO write, only the artwork fields are eligible for replacement.
type ScrapeIndexUpdate struct {
	Movie           Movie
	Size            int64
	Mtime           time.Time
	Actors          []ActorRef
	MetadataWritten bool
}

// CommitScrapeRefresh updates already-indexed identities; it neither reconciles
// missing rows nor writes a new scan baseline for an inventory it did not read.
func (s *Store) CommitScrapeRefresh(ctx context.Context, lib Library, updates []ScrapeIndexUpdate) error {
	var version int64
	err := s.writeTxContext(ctx, func(tx *sql.Tx) error {
		var err error
		version, err = bumpVersionTx(tx, lib.ID)
		if err != nil {
			return err
		}
		if err := validateScanLibraryTx(tx, lib); err != nil {
			return err
		}
		var sources []string
		for _, update := range updates {
			m := update.Movie
			var status string
			if err := tx.QueryRowContext(ctx, `SELECT status FROM movies WHERE id = ? AND library_id = ? AND source_path = ?`, m.ID, lib.ID, m.SourcePath).Scan(&status); err != nil {
				return err
			}
			if update.MetadataWritten {
				switch status {
				case "manual":
					m.Status = status
				case "pending":
					// The parsed NFO reached disk, so the row is scraped now.
					// Image-only refreshes never take this branch.
					m.Status = "success"
				}
				if _, err := upsertMovieTx(tx, m, update.Size, update.Mtime, false); err != nil {
					return err
				}
				if err := updateScanActorsTx(tx, m.ID, update.Actors); err != nil {
					return err
				}
				if err := refreshFeaturesTx(tx, m.ID); err != nil {
					return err
				}
				if err := clearScanNoteTx(tx, m.ID); err != nil {
					return err
				}
			} else {
				extra := "[]"
				if len(m.ExtraBackdrops) > 0 {
					extra = jsonText(m.ExtraBackdrops)
				}
				if _, err := tx.ExecContext(ctx, `UPDATE movies SET poster_path = ?, backdrop_path = ?, landscape_path = ?, extra_backdrops = ?, updated_at = ? WHERE id = ?`,
					m.PosterPath, m.BackdropPath, m.LandscapePath, extra, time.Now().UTC().Format(time.RFC3339), m.ID); err != nil {
					return err
				}
			}
			sources = append(sources, m.SourcePath)
			sources = append(sources, m.AdditionalParts...)
		}
		return InvalidateScanGroupsForPathsTx(tx, lib.ID, sources)
	})
	if err != nil {
		return err
	}
	s.publishVersion(version)
	return nil
}
