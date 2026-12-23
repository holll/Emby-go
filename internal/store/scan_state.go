package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// ScanGroupSource is one disk dependency recorded for a committed group.
// ExpectedMovieID is zero for dependencies that produce no movie row. A part
// may still retain a positive ID when an existing manual record is preserved.
type ScanGroupSource struct {
	Path            string
	Role            string
	ExpectedMovieID int64
}

// ScanGroupState is the last committed baseline for one logical movie group.
type ScanGroupState struct {
	GroupKey           string
	FingerprintVersion int64
	Fingerprint        string
	Outcome            string
	Sources            []ScanGroupSource
}

// ScanGroupMovie is one indexed record produced by a group build. The same
// transaction writes every movie, its actors, features and the new baseline.
type ScanGroupMovie struct {
	Movie  Movie
	Size   int64
	Mtime  time.Time
	Actors []ActorRef
	// KeepIndexedMetadata 标记「NFO 存在但无法解析」。这类条目只跟随文件刷新
	// 派生列：已索引的元数据、演员、特征与可见状态原样保留，空构建不是
	// 「清空索引」指令。MetadataError 记录原因，写入 last_scrape_error。
	KeepIndexedMetadata bool
	MetadataError       string
}

// ScanNFONotePrefix 标记扫描期「NFO 存在但无法解析」的备注。它与刮削失败、
// 批量确认共用 last_scrape_error 一列（不新增 status 枚举），但前缀独立：
// NFO 恢复可解析后由扫描清除，不干扰刮削结论。
const ScanNFONotePrefix = "[NFO 不可读] "

// ScanConflict reports an old indexed row on a group dependency path that was
// kept because deleting it would erase user data, playback history or operator
// metadata. The row is left as an independent movie and the group continues.
type ScanConflict struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// ScanGroupCommitResult reports the business rows touched by one group commit.
type ScanGroupCommitResult struct {
	MovieIDs           map[string]int64
	AddedMissingNFOIDs []int64
	Conflicts          []ScanConflict
	Added              int
	AddedPending       int
	Updated            int
	Deleted            int
}

// ScanMovieEvidence is the part of a movie row that can prove an unchanged
// baseline still describes the live index.
type ScanMovieEvidence struct {
	ID              int64
	AdditionalParts []string
	VersionGroupKey string
	Manual          bool
	Protected       bool
}

// VersionGroupContext is the existing identity information a single-file
// rescan needs without loading the whole library: the current default path of
// the group (if any) and member rows whose metadata/user data must not be
// overwritten by promotion.
type VersionGroupContext struct {
	ExistingDefault string
	HasExisting     bool
	Protected       map[string]bool
}

// LoadScanGroups returns all committed group baselines for a library.
func (s *Store) LoadScanGroups(libraryID int64) (map[string]ScanGroupState, error) {
	rows, err := s.db.Query(`SELECT g.group_key, g.fingerprint_version, g.fingerprint, g.outcome,
		COALESCE(s.source_path, ''), COALESCE(s.role, ''), COALESCE(s.expected_movie_id, 0)
		FROM scan_groups g
		LEFT JOIN scan_group_sources s ON s.library_id = g.library_id AND s.group_key = g.group_key
		WHERE g.library_id = ?
		ORDER BY g.group_key, s.source_path`, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := make(map[string]ScanGroupState)
	for rows.Next() {
		var key string
		var fingerprintVersion int64
		var fingerprint, outcome, path, role string
		var expectedID int64
		if err := rows.Scan(&key, &fingerprintVersion, &fingerprint, &outcome, &path, &role, &expectedID); err != nil {
			return nil, err
		}
		state, ok := states[key]
		if !ok {
			state = ScanGroupState{GroupKey: key, FingerprintVersion: fingerprintVersion, Fingerprint: fingerprint, Outcome: outcome}
		}
		if path != "" {
			state.Sources = append(state.Sources, ScanGroupSource{Path: path, Role: role, ExpectedMovieID: expectedID})
		}
		states[key] = state
	}
	return states, rows.Err()
}

// LoadScanIndexEvidence loads every movie row for a library, keyed by source
// path. Scanner compares this evidence with the persisted source list; an
// unrelated rows rewrite invalidates the baseline through the write helpers.
func (s *Store) LoadScanIndexEvidence(libraryID int64) (map[string]ScanMovieEvidence, error) {
	rows, err := s.db.Query(`SELECT id, source_path, additional_parts, COALESCE(version_group_key,''),
		CASE WHEN status='manual' THEN 1 ELSE 0 END,
		CASE WHEN EXISTS(SELECT 1 FROM userdata WHERE movie_id=movies.id) OR EXISTS(SELECT 1 FROM playback_sessions WHERE movie_id=movies.id) THEN 1 ELSE 0 END
		FROM movies WHERE library_id = ?`, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	evidence := make(map[string]ScanMovieEvidence)
	for rows.Next() {
		var item ScanMovieEvidence
		var path, parts string
		var manual, protected int
		if err := rows.Scan(&item.ID, &path, &parts, &item.VersionGroupKey, &manual, &protected); err != nil {
			return nil, err
		}
		item.AdditionalParts = decodeAdditionalParts(parts)
		item.Manual = manual == 1
		item.Protected = protected == 1
		evidence[path] = item
	}
	return evidence, rows.Err()
}

// VersionGroupContext loads the identity evidence for one version group on a
// single-file rescan. It prefers the stable group identity, then the previous
// anchor-keyed baseline, overlapping baselines from an earlier grouping shape,
// and finally the legacy anchor row.
func (s *Store) VersionGroupContext(libraryID int64, groupKey string, memberPaths []string, anchorPath string) (VersionGroupContext, error) {
	ctx := VersionGroupContext{Protected: make(map[string]bool)}
	query := func(dst *string, q string, args ...any) (bool, error) {
		err := s.db.QueryRow(q, args...).Scan(dst)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	}
	found, err := query(&ctx.ExistingDefault,
		`SELECT source_path FROM movies WHERE library_id=? AND version_group_key=? LIMIT 1`, libraryID, groupKey)
	if err != nil {
		return ctx, err
	}
	if !found {
		found, err = query(&ctx.ExistingDefault,
			`SELECT p.source_path FROM scan_group_sources p
			 JOIN movies m ON m.library_id=p.library_id AND m.source_path=p.source_path
			 WHERE p.library_id=? AND p.group_key=? AND p.role='primary' AND p.expected_movie_id>0
			 LIMIT 1`, libraryID, groupKey)
		if err != nil {
			return ctx, err
		}
	}
	if !found && len(memberPaths) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(memberPaths)), ",")
		args := []any{libraryID}
		for _, path := range memberPaths {
			args = append(args, path)
		}
		found, err = query(&ctx.ExistingDefault,
			`SELECT p.source_path FROM scan_group_sources cur
			 JOIN scan_group_sources p ON p.library_id=cur.library_id AND p.group_key=cur.group_key AND p.role='primary'
			 JOIN movies m ON m.library_id=p.library_id AND m.source_path=p.source_path
			 WHERE cur.library_id=? AND cur.source_path IN (`+marks+`) AND p.expected_movie_id>0
			 LIMIT 1`, args...)
		if err != nil {
			return ctx, err
		}
	}
	if !found && anchorPath != "" {
		found, err = query(&ctx.ExistingDefault,
			`SELECT source_path FROM movies WHERE library_id=? AND source_path=?`, libraryID, anchorPath)
		if err != nil {
			return ctx, err
		}
	}
	ctx.HasExisting = found
	if len(memberPaths) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(memberPaths)), ",")
		args := []any{libraryID}
		for _, path := range memberPaths {
			args = append(args, path)
		}
		rows, err := s.db.Query(`SELECT source_path FROM movies WHERE library_id=? AND source_path IN (`+marks+`) AND
			(status='manual' OR EXISTS(SELECT 1 FROM userdata WHERE movie_id=movies.id) OR EXISTS(SELECT 1 FROM playback_sessions WHERE movie_id=movies.id))`, args...)
		if err != nil {
			return ctx, err
		}
		for rows.Next() {
			var path string
			if err := rows.Scan(&path); err != nil {
				rows.Close()
				return ctx, err
			}
			ctx.Protected[path] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return ctx, err
		}
		rows.Close()
	}
	return ctx, nil
}

func decodeAdditionalParts(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var parts []string
	if err := json.Unmarshal([]byte(text), &parts); err != nil {
		return nil
	}
	return parts
}

// ErrScanLibraryChanged rejects inputs read for a deleted or relocated library.
var ErrScanLibraryChanged = errors.New("scan library configuration changed")

// ErrScanInventoryChanged rejects stale or incomplete index evidence at cleanup.
var ErrScanInventoryChanged = errors.New("scan index inventory changed")

// CommitScanGroupCheckedContext checks cancellation after obtaining the writer
// and before any irreversible commit; all tentative work rolls back on cancel.
func (s *Store) CommitScanGroupCheckedContext(ctx context.Context, lib Library, groupKey, fingerprint string, fingerprintVersion int64, outcome string, movies []ScanGroupMovie, sources []ScanGroupSource) (ScanGroupCommitResult, error) {
	return s.commitScanGroup(ctx, lib, groupKey, fingerprint, fingerprintVersion, outcome, movies, sources)
}

func reserveScanWriterTxContext(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `UPDATE scan_groups SET fingerprint = fingerprint WHERE 0`)
	return err
}

func validateScanLibraryTx(tx *sql.Tx, lib Library) error {
	var path string
	err := tx.QueryRow(`SELECT path FROM libraries WHERE id = ?`, lib.ID).Scan(&path)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && path != lib.Path) {
		return ErrScanLibraryChanged
	}
	if err != nil {
		return err
	}
	paths, err := readLibraryPaths(tx, lib.ID)
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		paths = []string{path}
	}
	if !slices.Equal(paths, lib.Roots()) {
		return ErrScanLibraryChanged
	}
	return nil
}

// resolveVersionGroupMovieTx finds the row that already owns this version
// group's identity, before any old baseline is invalidated. When promotion
// changes the default member, the same row is rekeyed to the new SourcePath so
// userdata, playlists and manual metadata keep their movie ID.
func resolveVersionGroupMovieTx(tx *sql.Tx, libraryID int64, groupKey string, sourcePaths []string, anchorPath string) (id int64, path string, found bool, err error) {
	lookup := func(dstID *int64, dstPath *string, q string, args ...any) (bool, error) {
		e := tx.QueryRow(q, args...).Scan(dstID, dstPath)
		if errors.Is(e, sql.ErrNoRows) {
			return false, nil
		}
		return e == nil, e
	}
	if found, err = lookup(&id, &path, `SELECT id, source_path FROM movies WHERE library_id=? AND version_group_key=? LIMIT 1`, libraryID, groupKey); err != nil {
		return 0, "", false, err
	}
	if !found {
		found, err = lookup(&id, &path, `SELECT m.id, m.source_path FROM scan_group_sources p JOIN movies m ON m.library_id=p.library_id AND m.source_path=p.source_path
			WHERE p.library_id=? AND p.group_key=? AND p.role='primary' AND p.expected_movie_id>0 LIMIT 1`, libraryID, groupKey)
		if err != nil {
			return 0, "", false, err
		}
	}
	if !found && len(sourcePaths) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(sourcePaths)), ",")
		args := []any{libraryID}
		for _, sp := range sourcePaths {
			args = append(args, sp)
		}
		found, err = lookup(&id, &path, `SELECT m.id, m.source_path FROM scan_group_sources cur
			JOIN scan_group_sources p ON p.library_id=cur.library_id AND p.group_key=cur.group_key AND p.role='primary'
			JOIN movies m ON m.library_id=p.library_id AND m.source_path=p.source_path
			WHERE cur.library_id=? AND cur.source_path IN (`+marks+`) AND p.expected_movie_id>0 LIMIT 1`, args...)
		if err != nil {
			return 0, "", false, err
		}
	}
	if !found && anchorPath != "" {
		found, err = lookup(&id, &path, `SELECT id, source_path FROM movies WHERE library_id=? AND source_path=?`, libraryID, anchorPath)
		if err != nil {
			return 0, "", false, err
		}
	}
	return id, path, found, nil
}

func movieRowProtectedTx(tx *sql.Tx, id int64) (bool, error) {
	var status string
	var used int
	err := tx.QueryRow(`SELECT status, CASE WHEN EXISTS(SELECT 1 FROM userdata WHERE movie_id=?) OR EXISTS(SELECT 1 FROM playback_sessions WHERE movie_id=?) THEN 1 ELSE 0 END FROM movies WHERE id=?`, id, id, id).Scan(&status, &used)
	if err != nil {
		return false, err
	}
	return status == "manual" || used == 1, nil
}

func (s *Store) commitScanGroup(ctx context.Context, lib Library, groupKey, fingerprint string, fingerprintVersion int64, outcome string, movies []ScanGroupMovie, sources []ScanGroupSource) (ScanGroupCommitResult, error) {
	libraryID := lib.ID
	if groupKey == "" || fingerprint == "" || fingerprintVersion <= 0 || len(sources) == 0 {
		return ScanGroupCommitResult{}, ErrScanInventoryChanged
	}
	sourcePaths := make([]string, 0, len(sources))
	seenSources := make(map[string]bool, len(sources))
	for _, source := range sources {
		if source.Path == "" || seenSources[source.Path] || source.ExpectedMovieID < 0 {
			return ScanGroupCommitResult{}, ErrScanInventoryChanged
		}
		seenSources[source.Path] = true
		sourcePaths = append(sourcePaths, source.Path)
	}
	seenMovies := make(map[string]bool, len(movies))
	for _, entry := range movies {
		if entry.Movie.LibraryID != libraryID || !seenSources[entry.Movie.SourcePath] || seenMovies[entry.Movie.SourcePath] {
			return ScanGroupCommitResult{}, ErrScanInventoryChanged
		}
		seenMovies[entry.Movie.SourcePath] = true
	}
	result := ScanGroupCommitResult{MovieIDs: make(map[string]int64)}
	var version int64
	// writeTxContext, not writeTx: a cancelled scan commit must abandon the
	// writer-lock spin loop instead of holding the caller's goroutine until the
	// current writer (possibly doing disk IO) finishes.
	err := s.writeTxContext(ctx, func(tx *sql.Tx) error {
		result = ScanGroupCommitResult{MovieIDs: make(map[string]int64)}
		version = 0
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := reserveScanWriterTxContext(ctx, tx); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := validateScanLibraryTx(tx, lib); err != nil {
			return err
		}
		var rekeyID int64
		var rekeyPath string
		rekeyFound := false
		if strings.HasPrefix(groupKey, "versions:") && len(movies) > 0 {
			anchorPath := legacyVersionAnchorPath(movies[0].Movie.SourcePath)
			var err error
			rekeyID, rekeyPath, rekeyFound, err = resolveVersionGroupMovieTx(tx, libraryID, groupKey, sourcePaths, anchorPath)
			if err != nil {
				return err
			}
		}
		// A source changing groups retires every overlapping old baseline before
		// the replacement is saved. Otherwise a later old-group commit could
		// delete a retained movie through obsolete expected_movie_id evidence.
		if err := InvalidateScanGroupsForPathsTx(tx, libraryID, sourcePaths); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM scan_groups WHERE library_id = ? AND group_key = ?`, libraryID, groupKey); err != nil {
			return err
		}
		if rekeyFound && rekeyPath != movies[0].Movie.SourcePath {
			oldID, oldPath := rekeyID, rekeyPath
			targetPath := movies[0].Movie.SourcePath
			{
				var targetID int64
				err := tx.QueryRow(`SELECT id FROM movies WHERE library_id=? AND source_path=?`, libraryID, targetPath).Scan(&targetID)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				if err == nil && targetID != oldID {
					protectedTarget, err := movieRowProtectedTx(tx, targetID)
					if err != nil {
						return err
					}
					if protectedTarget {
						return ErrScanInventoryChanged
					}
					res, err := tx.Exec(`DELETE FROM movies WHERE id=?`, targetID)
					if err != nil {
						return err
					}
					removed, err := res.RowsAffected()
					if err != nil {
						return err
					}
					result.Deleted += int(removed)
				}
				if err := InvalidateScanGroupsForPathsTx(tx, libraryID, []string{oldPath}); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE movies SET source_path=?, updated_at=? WHERE id=?`, targetPath, time.Now().UTC().Format(time.RFC3339), oldID); err != nil {
					return err
				}
			}
		}

		// Protected old rows on dependency paths are kept rather than deleted.
		// The primary's version list drops such paths so the same file does not
		// appear as both a version and an independent movie.
		moviePaths := make(map[string]bool, len(movies))
		for _, entry := range movies {
			moviePaths[entry.Movie.SourcePath] = true
		}
		protected := make(map[string]protectedMovie)
		for _, source := range sources {
			if source.Role != "version" || moviePaths[source.Path] {
				continue
			}
			var id, rowLibrary int64
			var status string
			err := tx.QueryRow(`SELECT id, library_id, status FROM movies WHERE source_path = ?`, source.Path).Scan(&id, &rowLibrary, &status)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if rowLibrary != libraryID {
				continue
			}
			if status == "manual" {
				protected[source.Path] = protectedMovie{id: id, reason: "人工录入元数据"}
				continue
			}
			var used bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM userdata WHERE movie_id=?) OR EXISTS(SELECT 1 FROM playback_sessions WHERE movie_id=?)`, id, id).Scan(&used); err != nil {
				return err
			}
			if used {
				protected[source.Path] = protectedMovie{id: id, reason: "用户数据或播放历史"}
			}
		}

		for _, entry := range movies {
			if err := ctx.Err(); err != nil {
				return err
			}
			var previousID, previousLibrary sql.NullInt64
			var previousStatus string
			if err := tx.QueryRow(`SELECT id, library_id, status FROM movies WHERE source_path = ?`, entry.Movie.SourcePath).Scan(&previousID, &previousLibrary, &previousStatus); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			entry.Movie.AlternateVersions = filterProtectedVersions(entry.Movie.AlternateVersions, protected)
			if entry.KeepIndexedMetadata && previousID.Valid {
				// The sidecar exists but cannot be parsed. That is a read failure,
				// not an instruction to erase metadata: keep the row visible with
				// what is already indexed and only follow the file.
				if !previousLibrary.Valid || previousLibrary.Int64 != libraryID {
					return ErrScanInventoryChanged
				}
				changed, err := preserveIndexedMetadataTx(tx, previousID.Int64, entry)
				if err != nil {
					return err
				}
				versionsChanged, err := syncVersionGroupFieldsTx(tx, previousID.Int64, entry.Movie)
				if err != nil {
					return err
				}
				nfoChanged, err := syncVersionGroupNFOPathTx(tx, previousID.Int64, entry.Movie)
				if err != nil {
					return err
				}
				if changed || versionsChanged || nfoChanged {
					result.Updated++
				}
				result.MovieIDs[entry.Movie.SourcePath] = previousID.Int64
				continue
			}
			if previousStatus == "manual" {
				// A missing/invalid NFO produces an empty pending build, not an
				// instruction to erase operator metadata, actors or features.
				if entry.Movie.Status != "success" && entry.Movie.Status != "manual" {
					if !previousLibrary.Valid || previousLibrary.Int64 != libraryID {
						return ErrScanInventoryChanged
					}
					changed, err := updateManualScanStructureTx(tx, previousID.Int64, entry)
					if err != nil {
						return err
					}
					versionsChanged, err := syncVersionGroupFieldsTx(tx, previousID.Int64, entry.Movie)
					if err != nil {
						return err
					}
					nfoChanged, err := syncVersionGroupNFOPathTx(tx, previousID.Int64, entry.Movie)
					if err != nil {
						return err
					}
					if changed || versionsChanged || nfoChanged {
						result.Updated++
					}
					result.MovieIDs[entry.Movie.SourcePath] = previousID.Int64
					continue
				}
				entry.Movie.Status = "manual"
			}
			if previousLibrary.Valid && previousLibrary.Int64 != libraryID {
				if err := InvalidateScanGroupsForPathsTx(tx, previousLibrary.Int64, []string{entry.Movie.SourcePath}); err != nil {
					return err
				}
				if err := bumpLibraryVersionTx(tx, previousLibrary.Int64); err != nil {
					return err
				}
			}
			id, err := upsertMovieTx(tx, entry.Movie, entry.Size, entry.Mtime, false)
			if err != nil {
				return err
			}
			if _, err := syncVersionGroupFieldsTx(tx, id, entry.Movie); err != nil {
				return err
			}
			if err := updateScanActorsTx(tx, id, entry.Actors); err != nil {
				return err
			}
			if err := refreshFeaturesTx(tx, id); err != nil {
				return err
			}
			if entry.KeepIndexedMetadata {
				// New row for an unreadable sidecar: it is legitimately pending,
				// but the reason must be visible to the operator.
				if err := setScanNoteTx(tx, id, entry.MetadataError); err != nil {
					return err
				}
			} else if entry.Movie.Status == "success" || entry.Movie.Status == "manual" {
				// Metadata refreshed normally; a previous "unreadable" note is stale.
				if err := clearScanNoteTx(tx, id); err != nil {
					return err
				}
			}
			if previousID.Valid {
				result.Updated++
			} else {
				result.Added++
				if entry.Movie.Status == "pending" {
					result.AddedPending++
					if !entry.KeepIndexedMetadata && entry.Movie.NFOPath == "" {
						result.AddedMissingNFOIDs = append(result.AddedMissingNFOIDs, id)
					}
				}
			}
			result.MovieIDs[entry.Movie.SourcePath] = id
		}

		// Protected version rows stay under their existing identity, including
		// manual records or rows carrying user/playback state. Carry their IDs
		// into the result and baseline so final reconciliation retains them.
		for _, source := range sources {
			if err := ctx.Err(); err != nil {
				return err
			}
			if _, keeps := result.MovieIDs[source.Path]; keeps {
				continue
			}
			item, ok := protected[source.Path]
			if !ok {
				continue
			}
			result.MovieIDs[source.Path] = item.id
			result.Conflicts = append(result.Conflicts, ScanConflict{Path: source.Path, Reason: item.reason})
		}

		// Non-version sources keep the original rule: a still-present manual
		// record stays under operator control, including a CD2 that has just
		// become another movie's part. Other old rows are replaced normally.
		for _, source := range sources {
			if err := ctx.Err(); err != nil {
				return err
			}
			if source.Role == "version" {
				continue
			}
			if _, keeps := result.MovieIDs[source.Path]; keeps {
				continue
			}
			var id int64
			err := tx.QueryRow(`SELECT id FROM movies WHERE library_id = ? AND source_path = ? AND status = 'manual'`, libraryID, source.Path).Scan(&id)
			if err == nil {
				result.MovieIDs[source.Path] = id
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}

		// Do not delete paths merely absent from this replacement group. They
		// may have moved into a different current group that has not committed
		// yet. Only final, complete-inventory reconciliation can prove absence.

		// A group's own source paths may still own rows that were indexed by an
		// earlier code path and therefore have no scan_group_sources evidence
		// (protocol changes, legacy CD part rows). Remove them now that the
		// group has been re-evaluated. Manual rows stay under operator control.
		for _, source := range sources {
			if err := ctx.Err(); err != nil {
				return err
			}
			if _, keeps := result.MovieIDs[source.Path]; keeps {
				continue
			}
			res, err := tx.Exec(`DELETE FROM movies WHERE library_id = ? AND source_path = ? AND status <> 'manual'`, libraryID, source.Path)
			if err != nil {
				return err
			}
			removed, err := res.RowsAffected()
			if err != nil {
				return err
			}
			result.Deleted += int(removed)
		}

		if _, err := tx.Exec(`INSERT INTO scan_groups(library_id, group_key, fingerprint_version, fingerprint, outcome) VALUES(?,?,?,?,?)`,
			libraryID, groupKey, fingerprintVersion, fingerprint, outcome); err != nil {
			return err
		}
		for _, source := range sources {
			expected := result.MovieIDs[source.Path]
			if source.ExpectedMovieID != 0 && source.ExpectedMovieID != expected {
				return ErrScanInventoryChanged
			}
			if _, err := tx.Exec(`INSERT INTO scan_group_sources(library_id, group_key, source_path, role, expected_movie_id) VALUES(?,?,?,?,?)`,
				libraryID, groupKey, source.Path, source.Role, nullableID(expected)); err != nil {
				return err
			}
		}

		if result.Added+result.Updated+result.Deleted > 0 {
			var err error
			version, err = bumpVersionTx(tx, libraryID)
			if err != nil {
				return err
			}
		}
		return ctx.Err()
	})
	if err != nil {
		return ScanGroupCommitResult{MovieIDs: map[string]int64{}}, err
	}
	if version > 0 {
		s.publishVersion(version)
	}
	return result, nil
}

type protectedMovie struct {
	id     int64
	reason string
}

func filterProtectedVersions(versions []AlternateVersion, protected map[string]protectedMovie) []AlternateVersion {
	if len(versions) == 0 {
		return versions
	}
	kept := make([]AlternateVersion, 0, len(versions))
	for _, version := range versions {
		if _, ok := protected[version.Path]; !ok {
			kept = append(kept, version)
		}
	}
	return kept
}

func syncVersionGroupFieldsTx(tx *sql.Tx, id int64, m Movie) (bool, error) {
	versions := m.AlternateVersions
	if versions == nil {
		versions = []AlternateVersion{}
	}
	encodedVersions, err := json.Marshal(versions)
	if err != nil {
		return false, err
	}
	tags := m.VersionTags
	if tags == nil {
		tags = []string{}
	}
	encodedTags, err := json.Marshal(tags)
	if err != nil {
		return false, err
	}
	res, err := tx.Exec(`UPDATE movies SET alternate_versions=?,version_group_key=?,version_tags=?,version_nfo_path=?,updated_at=?
		WHERE id=? AND (COALESCE(alternate_versions,'[]')<>? OR COALESCE(version_group_key,'')<>? OR COALESCE(version_tags,'[]')<>? OR COALESCE(version_nfo_path,'')<>?)`,
		string(encodedVersions), m.VersionGroupKey, string(encodedTags), m.VersionNFOPath, time.Now().UTC().Format(time.RFC3339), id,
		string(encodedVersions), m.VersionGroupKey, string(encodedTags), m.VersionNFOPath)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// legacyVersionAnchorPath returns the canonical unmarked anchor path for a
// version-group member (its directory's <folder>.strm). It is only a lookup
// hint for legacy baselines; the anchor is never required to exist.
func legacyVersionAnchorPath(memberPath string) string {
	dir := filepath.Dir(memberPath)
	return filepath.Join(dir, filepath.Base(dir)+".strm")
}

// syncVersionGroupNFOPathTx keeps a version group's read/write NFO paths
// aligned when metadata is preserved instead of being re-applied. Legacy
// version NFOs are recorded only as a read-only fallback source.
func syncVersionGroupNFOPathTx(tx *sql.Tx, id int64, m Movie) (bool, error) {
	if m.VersionGroupKey == "" || (m.NFOPath == "" && m.VersionNFOPath == "") {
		return false, nil
	}
	res, err := tx.Exec(`UPDATE movies SET nfo_path=?, version_nfo_path=? WHERE id=? AND (nfo_path<>? OR version_nfo_path<>?)`,
		m.NFOPath, m.VersionNFOPath, id, m.NFOPath, m.VersionNFOPath)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// updateManualScanStructureTx refreshes disk-derived playback structure without
// replacing operator metadata or its actor/feature projections. Its predicate
// avoids touching updated_at or versions when those structural fields match.
func updateManualScanStructureTx(tx *sql.Tx, id int64, entry ScanGroupMovie) (bool, error) {
	m := entry.Movie
	parts, mtime := jsonText(m.AdditionalParts), entry.Mtime.UTC().Format(time.RFC3339)
	extraBackdrops := "[]"
	if len(m.ExtraBackdrops) > 0 {
		extraBackdrops = jsonText(m.ExtraBackdrops)
	}
	result, err := tx.Exec(`UPDATE movies SET file_size=?,file_mtime=?,source_protocol=?,source_container=?,additional_parts=?,extra_backdrops=?,updated_at=?
  WHERE id=? AND (COALESCE(file_size,0)<>? OR COALESCE(file_mtime,'')<>? OR COALESCE(source_protocol,'')<>? OR COALESCE(source_container,'')<>? OR COALESCE(additional_parts,'null')<>? OR extra_backdrops<>?)`,
		entry.Size, mtime, m.SourceProtocol, m.SourceContainer, parts, extraBackdrops, time.Now().UTC().Format(time.RFC3339), id,
		entry.Size, mtime, m.SourceProtocol, m.SourceContainer, parts, extraBackdrops)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}

// updateScanActorsTx compares normalized names and explicitly supplied avatars.
// Empty avatar input preserves the shared actor's existing URL.
func updateScanActorsTx(tx *sql.Tx, id int64, actors []ActorRef) error {
	want := make(map[string]string, len(actors))
	for _, actor := range actors {
		if name := strings.TrimSpace(actor.Name); name != "" {
			url := strings.TrimSpace(actor.AvatarURL)
			if _, exists := want[name]; !exists || url != "" {
				want[name] = url
			}
		}
	}
	rows, err := tx.Query(`SELECT ma.actor_name, COALESCE(a.avatar_url,'') FROM movie_actors ma JOIN actors a ON a.name=ma.actor_name WHERE ma.movie_id=?`, id)
	if err != nil {
		return err
	}
	count, changed := 0, false
	for rows.Next() {
		var name, url string
		if err := rows.Scan(&name, &url); err != nil {
			rows.Close()
			return err
		}
		expected, ok := want[name]
		changed = changed || !ok || expected != "" && expected != url
		count++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if changed || count != len(want) {
		return replaceActorsTx(tx, id, actors)
	}
	return nil
}

// preserveIndexedMetadataTx follows the file for a row whose sidecar exists but
// cannot be parsed. Structure columns move with the source; metadata, actors,
// features and status stay exactly as indexed, so the row stays visible and a
// repaired NFO can refresh it later.
func preserveIndexedMetadataTx(tx *sql.Tx, id int64, entry ScanGroupMovie) (bool, error) {
	changed, err := updateManualScanStructureTx(tx, id, entry)
	if err != nil {
		return false, err
	}
	return changed, setScanNoteTx(tx, id, entry.MetadataError)
}

// setScanNoteTx records why a scan pass could not refresh metadata. The note
// shares last_scrape_error with scrape outcomes but keeps its own prefix.
func setScanNoteTx(tx *sql.Tx, id int64, note string) error {
	if note == "" {
		return nil
	}
	_, err := tx.Exec(`UPDATE movies SET last_scrape_error=? WHERE id=? AND COALESCE(last_scrape_error,'')<>?`, note, id, note)
	return err
}

// clearScanNoteTx drops a note left by an earlier scan pass once the sidecar
// parses again. Scrape failures and operator confirmations use the same column
// but different prefixes, so they survive.
func clearScanNoteTx(tx *sql.Tx, id int64) error {
	_, err := tx.Exec(`UPDATE movies SET last_scrape_error='' WHERE id=? AND last_scrape_error LIKE ?`, id, ScanNFONotePrefix+"%")
	return err
}

func nullableID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// ScanReconcileResult reports rows removed by a complete inventory pass.
type ScanReconcileResult struct {
	DeletedMovies int
	DeletedGroups int
}

func (s *Store) ReconcileScanInventoryCheckedContext(ctx context.Context, lib Library, expected map[string]int64, groupKeys []string) (ScanReconcileResult, error) {
	return s.reconcileScanInventory(ctx, lib, expected, groupKeys)
}

func (s *Store) reconcileScanInventory(ctx context.Context, lib Library, expected map[string]int64, groupKeys []string) (ScanReconcileResult, error) {
	libraryID := lib.ID
	if expected == nil {
		return ScanReconcileResult{}, ErrScanInventoryChanged
	}
	for path, id := range expected {
		if path == "" || id <= 0 {
			return ScanReconcileResult{}, ErrScanInventoryChanged
		}
	}
	keepGroups := make(map[string]bool, len(groupKeys))
	for _, key := range groupKeys {
		keepGroups[key] = true
	}
	result := ScanReconcileResult{}
	var version int64
	// See commitScanGroup: keep the caller's cancellation visible while this
	// commit waits for the in-process writer lock and for a pooled connection.
	err := s.writeTxContext(ctx, func(tx *sql.Tx) error {
		result = ScanReconcileResult{}
		version = 0
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := reserveScanWriterTxContext(ctx, tx); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := validateScanLibraryTx(tx, lib); err != nil {
			return err
		}
		staleGroups := make([]string, 0)
		rows, err := tx.Query(`SELECT group_key FROM scan_groups WHERE library_id = ?`, libraryID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				rows.Close()
				return err
			}
			if !keepGroups[key] {
				staleGroups = append(staleGroups, key)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, key := range staleGroups {
			if err := ctx.Err(); err != nil {
				return err
			}
			res, err := tx.Exec(`DELETE FROM scan_groups WHERE library_id = ? AND group_key = ?`, libraryID, key)
			if err != nil {
				return err
			}
			removed, err := res.RowsAffected()
			if err != nil {
				return err
			}
			result.DeletedGroups += int(removed)
		}

		var deleteIDs []int64
		var deletePaths []string
		matchedExpected := 0
		rows, err = tx.Query(`SELECT id, source_path FROM movies WHERE library_id = ?`, libraryID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			var path string
			if err := rows.Scan(&id, &path); err != nil {
				rows.Close()
				return err
			}
			if expectedID, ok := expected[path]; !ok {
				deleteIDs = append(deleteIDs, id)
				deletePaths = append(deletePaths, path)
			} else if expectedID != id {
				rows.Close()
				return ErrScanInventoryChanged
			} else {
				matchedExpected++
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if matchedExpected != len(expected) {
			return ErrScanInventoryChanged
		}
		if err := InvalidateScanGroupsForPathsTx(tx, libraryID, deletePaths); err != nil {
			return err
		}
		for start := 0; start < len(deleteIDs); start += 500 {
			if err := ctx.Err(); err != nil {
				return err
			}
			end := min(start+500, len(deleteIDs))
			batch := deleteIDs[start:end]
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
			args := make([]any, 0, len(batch))
			for _, id := range batch {
				args = append(args, id)
			}
			if _, err := tx.Exec(`DELETE FROM movies WHERE id IN (`+placeholders+`)`, args...); err != nil {
				return err
			}
		}
		result.DeletedMovies = len(deleteIDs)
		if result.DeletedMovies > 0 {
			var err error
			version, err = bumpVersionTx(tx, libraryID)
			if err != nil {
				return err
			}
		}
		return ctx.Err()
	})
	if err != nil {
		return ScanReconcileResult{}, err
	}
	if version > 0 {
		s.publishVersion(version)
	}
	return result, nil
}

// InvalidateScanGroupsForPathsTx drops baselines that depend on any changed
// source path. The scanner's own commit writes its replacement baseline in the
// same transaction, after this helper has retired overlapping old baselines.
func InvalidateScanGroupsForPathsTx(tx *sql.Tx, libraryID int64, paths []string) error {
	seen := make(map[string]bool, len(paths))
	unique := make([]string, 0, len(paths))
	for _, path := range paths {
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		unique = append(unique, path)
	}
	if len(unique) == 0 {
		return nil
	}
	for start := 0; start < len(unique); start += 400 {
		end := min(start+400, len(unique))
		batch := unique[start:end]
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		args := make([]any, 0, len(batch)+2)
		args = append(args, libraryID, libraryID)
		for _, path := range batch {
			args = append(args, path)
		}
		if _, err := tx.Exec(`DELETE FROM scan_groups WHERE library_id = ? AND group_key IN (
			SELECT group_key FROM scan_group_sources WHERE library_id = ? AND source_path IN (`+placeholders+`))`, args...); err != nil {
			return err
		}
	}
	return nil
}

// LibraryMovieCount returns how many indexed movies a library currently has.
// The scanner uses it to distinguish a legitimately empty library from a
// missing mount without relying on settings or filesystem identity.
func (s *Store) LibraryMovieCount(libraryID int64) (int, error) {
	var count int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM movies WHERE library_id = ?`, libraryID).Scan(&count)
	return count, err
}
