package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
)

// entityScope intersects an explicit library with grants as well as applying
// collection/status filters. A JSON-bound set uses one parameter at any size.
func entityScope(libraryID int64, visible []int64, collection string) (string, []any) {
	where := "movies.status IN ('success','manual')"
	args := []any{}
	if libraryID > 0 {
		where += " AND movies.library_id=?"
		args = append(args, libraryID)
	}
	if visible != nil {
		if len(visible) == 0 {
			where += " AND 1=0"
		} else {
			raw, _ := json.Marshal(visible)
			where += " AND movies.library_id IN (SELECT value FROM json_each(?))"
			args = append(args, string(raw))
		}
	}
	if collection == "*" {
		where += " AND COALESCE(movies.collection,'')<>''"
	} else if collection != "" {
		where += " AND movies.collection=?"
		args = append(args, collection)
	}
	return where, args
}

// entityScalarColumns 实体类型 → movies 上存单个值的标量列（不是 JSON 数组）。
// Year / OfficialRating 在库里就是标量，不能走 entityColumns 的 JSON 解析路径。
var entityScalarColumns = map[string]string{
	"Year":           "year",
	"OfficialRating": "official_rating",
}

// EntityScalarNamesVisible 聚合标量列（Year / OfficialRating）的去重取值。
// 数值列用 CAST 转文本，空值跳过；结果按字典序排序（年份请调用方自行按数值重排）。
func (s *Store) EntityScalarNamesVisible(kind string, libraryID int64, visible []int64, collection string) ([]string, error) {
	column, ok := entityScalarColumns[kind]
	if !ok {
		return []string{}, nil
	}
	where, args := entityScope(libraryID, visible, collection)
	expr := "COALESCE(CAST(movies." + column + " AS TEXT),'')"
	if kind == "Year" {
		where += " AND COALESCE(movies.year,0) > 0"
	} else {
		where += " AND COALESCE(movies." + column + ",'') <> ''"
	}
	rows, err := s.db.Query("SELECT DISTINCT "+expr+" FROM movies WHERE "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if raw = strings.TrimSpace(raw); raw != "" {
			seen[raw] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// EntityNamesVisible filters the movie set before aggregating entity names.
// nil visible is unrestricted; an empty, non-nil set grants no libraries.
func (s *Store) EntityNamesVisible(kind string, libraryID int64, visible []int64, collection string) ([]string, error) {
	column, ok := entityColumns[kind]
	if !ok && kind != "Person" {
		return []string{}, nil
	}
	where, args := entityScope(libraryID, visible, collection)
	query := "SELECT COALESCE(movies." + column + ",'') FROM movies WHERE " + where
	if kind == "Person" {
		query = "SELECT DISTINCT ma.actor_name FROM movies JOIN movie_actors ma ON ma.movie_id=movies.id WHERE " + where
	} else if kind == "Tag" {
		query = "SELECT COALESCE(movies.tags,''),COALESCE(movies.version_tags,'[]') FROM movies WHERE " + where
	}
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var raw string
		var names []string
		if kind == "Tag" {
			var derived string
			if err := rows.Scan(&raw, &derived); err != nil {
				return nil, err
			}
			names = append(parseStrings(raw), parseStrings(derived)...)
		} else if err := rows.Scan(&raw); err != nil {
			return nil, err
		} else if kind == "Person" {
			names = []string{raw}
		} else {
			names = parseStrings(raw)
		}
		for _, name := range names {
			if name = strings.TrimSpace(name); name != "" {
				seen[name] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// EntityPosterVisible chooses art only from the same authorized movie scope.
func (s *Store) EntityPosterVisible(kind, name string, libraryID int64, visible []int64, collection string) (string, error) {
	column, ok := entityColumns[kind]
	if !ok && kind != "Person" {
		return "", nil
	}
	where, args := entityScope(libraryID, visible, collection)
	where += " AND COALESCE(movies.poster_path,'')<>''"
	if kind == "Person" {
		where += " AND EXISTS (SELECT 1 FROM movie_actors ma WHERE ma.movie_id=movies.id AND ma.actor_name=?)"
		args = append(args, name)
	} else {
		pattern := "%\"" + escapeLike(strings.ReplaceAll(name, `"`, "")) + "\"%"
		if kind == "Tag" {
			where += " AND (movies.tags LIKE ? ESCAPE '\\' OR movies.version_tags LIKE ? ESCAPE '\\')"
			args = append(args, pattern, pattern)
		} else {
			where += " AND movies." + column + " LIKE ? ESCAPE '\\'"
			args = append(args, pattern)
		}
	}
	var path string
	err := s.db.QueryRow("SELECT movies.poster_path FROM movies WHERE "+where+" ORDER BY movies.id DESC LIMIT 1", args...).Scan(&path)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return path, err
}
