package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Roots returns the configured roots in priority order. Path remains the first
// root for API compatibility; Paths may be empty on values built by older code.
func (l Library) Roots() []string {
	if len(l.Paths) > 0 {
		return l.Paths
	}
	if l.Path != "" {
		return []string{l.Path}
	}
	return nil
}

// RootForPath reports the configured root that contains path.
func (l Library) RootForPath(path string) (string, bool) {
	for _, root := range l.Roots() {
		if pathWithinRoot(root, path) {
			return root, true
		}
	}
	return "", false
}

// SameLibraryRoots compares the legacy first root and the complete root list.
func SameLibraryRoots(a, b Library) bool {
	return a.Path == b.Path && slices.Equal(a.Roots(), b.Roots())
}

func pathWithinRoot(root, path string) bool {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		absRoot = filepath.Clean(root)
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		absPath = filepath.Clean(path)
	}
	rel, err := filepath.Rel(absRoot, absPath)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}

func rootsOverlap(a, b string) bool {
	return pathWithinRoot(a, b) || pathWithinRoot(b, a)
}

type libraryQueryer interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}

var (
	ErrLibraryPathInvalid  = errors.New("invalid library path")
	ErrLibraryRootConflict = errors.New("library root conflict")
)

func readLibraryPaths(q libraryQueryer, libraryID int64) ([]string, error) {
	rows, err := q.Query("SELECT path FROM library_paths WHERE library_id=? ORDER BY position,path", libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var paths []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, rows.Err()
}

func attachLibraryPaths(q libraryQueryer, libs []Library) error {
	if len(libs) == 0 {
		return nil
	}
	rows, err := q.Query("SELECT library_id,path FROM library_paths ORDER BY library_id,position,path")
	if err != nil {
		return err
	}
	byID := make(map[int64][]string)
	for rows.Next() {
		var id int64
		var path string
		if err := rows.Scan(&id, &path); err != nil {
			rows.Close()
			return err
		}
		byID[id] = append(byID[id], path)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for i := range libs {
		if paths := byID[libs[i].ID]; len(paths) > 0 {
			libs[i].Paths = paths
		} else if libs[i].Path != "" {
			libs[i].Paths = []string{libs[i].Path}
		}
	}
	return nil
}

func libraryRootsByID(q libraryQueryer, id int64, enabledOnly bool) ([]string, error) {
	var path string
	query := "SELECT path FROM libraries WHERE id=?"
	if enabledOnly {
		query += " AND enabled=1"
	}
	if err := q.QueryRow(query, id).Scan(&path); err != nil {
		return nil, err
	}
	paths, err := readLibraryPaths(q, id)
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		paths = []string{path}
	}
	return paths, nil
}

func loadLibraryByID(q libraryQueryer, id int64) (Library, error) {
	var v Library
	if err := q.QueryRow("SELECT id,name,path FROM libraries WHERE id=?", id).Scan(&v.ID, &v.Name, &v.Path); err != nil {
		return Library{}, err
	}
	libs := []Library{v}
	if err := attachLibraryPaths(q, libs); err != nil {
		return Library{}, err
	}
	return libs[0], nil
}

type normalizedRoots struct {
	paths []string
	reals []string
}

func normalizeLibraryConfig(name string, paths []string) (string, normalizedRoots, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", normalizedRoots{}, fmt.Errorf("%w: name required", ErrLibraryPathInvalid)
	}
	if len(paths) == 0 {
		return "", normalizedRoots{}, fmt.Errorf("%w: at least one folder is required", ErrLibraryPathInvalid)
	}
	var out normalizedRoots
	for _, raw := range paths {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return "", normalizedRoots{}, fmt.Errorf("%w: empty path", ErrLibraryPathInvalid)
		}
		abs, err := filepath.Abs(raw)
		if err != nil {
			return "", normalizedRoots{}, fmt.Errorf("%w: %s: %v", ErrLibraryPathInvalid, raw, err)
		}
		abs = filepath.Clean(abs)
		info, err := os.Stat(abs)
		if err != nil {
			return "", normalizedRoots{}, fmt.Errorf("%w: %s: %v", ErrLibraryPathInvalid, abs, err)
		}
		if !info.IsDir() {
			return "", normalizedRoots{}, fmt.Errorf("%w: %s is not a directory", ErrLibraryPathInvalid, abs)
		}
		real, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return "", normalizedRoots{}, fmt.Errorf("%w: %s: %v", ErrLibraryPathInvalid, abs, err)
		}
		real = filepath.Clean(real)
		for i, existing := range out.paths {
			if abs == existing || real == out.reals[i] || rootsOverlap(existing, abs) || rootsOverlap(out.reals[i], real) {
				return "", normalizedRoots{}, fmt.Errorf("%w: %s overlaps %s", ErrLibraryPathInvalid, abs, existing)
			}
		}
		out.paths = append(out.paths, abs)
		out.reals = append(out.reals, real)
	}
	return name, out, nil
}

func libraryPathConflictTx(tx *sql.Tx, libraryID int64, roots normalizedRoots) error {
	rows, err := tx.Query("SELECT id,path FROM libraries WHERE id<>?", libraryID)
	if err != nil {
		return err
	}
	owners := make(map[int64][]string)
	for rows.Next() {
		var id int64
		var path string
		if err := rows.Scan(&id, &path); err != nil {
			rows.Close()
			return err
		}
		owners[id] = append(owners[id], path)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	rows, err = tx.Query("SELECT library_id,path FROM library_paths WHERE library_id<>?", libraryID)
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
		owners[id] = append(owners[id], path)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, other := range owners {
		for _, path := range other {
			abs, err := filepath.Abs(path)
			if err != nil {
				abs = filepath.Clean(path)
			} else {
				abs = filepath.Clean(abs)
			}
			real := abs
			if resolved, err := filepath.EvalSymlinks(abs); err == nil {
				real = filepath.Clean(resolved)
			}
			for i, root := range roots.paths {
				if abs == root || real == roots.reals[i] || rootsOverlap(abs, root) || rootsOverlap(real, roots.reals[i]) {
					return fmt.Errorf("%w: %s is used by another library", ErrLibraryRootConflict, root)
				}
			}
		}
	}
	for i, root := range roots.paths {
		prefix := root + string(filepath.Separator)
		var archived int
		if err := tx.QueryRow(`SELECT 1 FROM movies WHERE library_id IS NOT NULL AND library_id<>? AND (source_path=? OR substr(source_path,1,?)=?) LIMIT 1`,
			libraryID, root, len(prefix), prefix).Scan(&archived); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if archived == 1 {
			return fmt.Errorf("%w: %s contains indexed sources of another library", ErrLibraryRootConflict, root)
		}
		realPrefix := roots.reals[i] + string(filepath.Separator)
		if realPrefix != prefix {
			archived = 0
			if err := tx.QueryRow(`SELECT 1 FROM movies WHERE library_id IS NOT NULL AND library_id<>? AND (source_path=? OR substr(source_path,1,?)=?) LIMIT 1`,
				libraryID, roots.reals[i], len(realPrefix), realPrefix).Scan(&archived); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if archived == 1 {
				return fmt.Errorf("%w: %s contains indexed sources of another library", ErrLibraryRootConflict, root)
			}
		}
	}
	return nil
}

// AddLibraryWithPaths creates a library with validated roots. Unlike the legacy
// AddLibrary used by fixtures, this administrative entry point requires every
// root to be an existing directory and rejects overlaps and owned sources.
func (s *Store) AddLibraryWithPaths(name string, paths []string) (Library, error) {
	cleanName, roots, err := normalizeLibraryConfig(name, paths)
	if err != nil {
		return Library{}, err
	}
	var out Library
	var version int64
	err = s.writeTx(func(tx *sql.Tx) error {
		out = Library{}
		version = 0
		if err := libraryPathConflictTx(tx, 0, roots); err != nil {
			return err
		}
		res, err := tx.Exec("INSERT INTO libraries(name,path) VALUES(?,?)", cleanName, roots.paths[0])
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		for pos, path := range roots.paths {
			if _, err := tx.Exec("INSERT INTO library_paths(library_id,path,position) VALUES(?,?,?)", id, path, pos); err != nil {
				return err
			}
		}
		version, err = bumpVersionTx(tx, id)
		if err != nil {
			return err
		}
		out, err = loadLibraryByID(tx, id)
		return err
	})
	if err != nil {
		return Library{}, err
	}
	if version > 0 {
		s.publishVersion(version)
	}
	return out, nil
}

// UpdateLibrary replaces the library name and complete root list in one write
// transaction. It deliberately does not scan; removed-root movies stay indexed
// until a later complete scan reconciles them.
func (s *Store) UpdateLibrary(id int64, name string, paths []string) (Library, error) {
	cleanName, roots, err := normalizeLibraryConfig(name, paths)
	if err != nil {
		return Library{}, err
	}
	var out Library
	var version int64
	err = s.writeTx(func(tx *sql.Tx) error {
		out = Library{}
		version = 0
		var exists int
		err := tx.QueryRow("SELECT 1 FROM libraries WHERE id=? AND enabled=1", id).Scan(&exists)
		if err != nil {
			return err
		}
		if err := libraryPathConflictTx(tx, id, roots); err != nil {
			return err
		}
		version, err = bumpVersionTx(tx, id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE libraries SET name=?, path=? WHERE id=?", cleanName, roots.paths[0], id); err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM library_paths WHERE library_id=?", id); err != nil {
			return err
		}
		for pos, path := range roots.paths {
			if _, err := tx.Exec("INSERT INTO library_paths(library_id,path,position) VALUES(?,?,?)", id, path, pos); err != nil {
				return err
			}
		}
		out, err = loadLibraryByID(tx, id)
		return err
	})
	if err != nil {
		return Library{}, err
	}
	if version > 0 {
		s.publishVersion(version)
	}
	return out, nil
}
