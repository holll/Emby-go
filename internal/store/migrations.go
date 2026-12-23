package store

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"
)

// Migration 1 adopts the schema previously created by Open. It does not delete
// historical rows: destructive data cleanup needs a separate, approved migration.
// Keep these definitions immutable after release; append a new migration instead.
var baselineColumns = []struct{ table, name, definition string }{
	{"userdata", "last_stopped_ticks", "INTEGER DEFAULT -1"},
	{"userdata", "is_favorite", "INTEGER NOT NULL DEFAULT 0"},
	{"userdata", "likes", "INTEGER NOT NULL DEFAULT 0"},
	{"userdata", "hide_from_resume", "INTEGER NOT NULL DEFAULT 0"},
	{"movies", "landscape_path", "TEXT"},
	{"movies", "collection", "TEXT"},
	{"movies", "official_rating", "TEXT"},
	{"movies", "sortname", "TEXT"},
	{"movies", "taglines", "TEXT"},
	{"movies", "provider_id", "TEXT"},
	{"movies", "additional_parts", "TEXT NOT NULL DEFAULT '[]'"},
	{"actors", "avatar_tag", "TEXT"},
	{"movies", "last_scrape_at", "TEXT"},
	{"movies", "last_scrape_error", "TEXT"},
	{"libraries", "sort_order", "INTEGER NOT NULL DEFAULT 0"},
}

var baselineIndexes = []string{
	"CREATE INDEX IF NOT EXISTS idx_movies_library_status ON movies(library_id,status)",
	"CREATE INDEX IF NOT EXISTS idx_movies_status ON movies(status)",
	"CREATE INDEX IF NOT EXISTS idx_movies_collection ON movies(collection)",
	"CREATE INDEX IF NOT EXISTS idx_movie_features_lookup ON movie_features(kind,value,movie_id)",
}

const migrationLedgerSchema = `CREATE TABLE IF NOT EXISTS schema_migrations (
	version INTEGER PRIMARY KEY, checksum TEXT NOT NULL, applied_at TEXT NOT NULL
)`

var baselineTables = []string{
	"libraries", "movies", "userdata", "api_probe", "actors", "settings",
	"movie_actors", "movie_features", "kv", "administrators", "access_tokens",
	"api_keys", "scheduled_tasks",
}

type schemaDB interface {
	Exec(string, ...any) (sql.Result, error)
	Query(string, ...any) (*sql.Rows, error)
}

type schemaColumn struct {
	Name, Type          string
	NotNull, PrimaryKey int
	Hidden              int
	Default             sql.NullString
}

func tableColumns(db schemaDB, table string) (map[string]schemaColumn, error) {
	// table names come only from the frozen definitions above, never input.
	rows, err := db.Query("PRAGMA table_xinfo(" + table + ")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := make(map[string]schemaColumn)
	for rows.Next() {
		var cid int
		var c schemaColumn
		if err := rows.Scan(&cid, &c.Name, &c.Type, &c.NotNull, &c.Default, &c.PrimaryKey, &c.Hidden); err != nil {
			return nil, err
		}
		c.Type = strings.ToUpper(c.Type)
		columns[c.Name] = c
	}
	return columns, rows.Err()
}

func applyBaseline(db schemaDB) error {
	if _, err := db.Exec(baseSchema); err != nil {
		return fmt.Errorf("create base tables: %w", err)
	}
	for _, c := range baselineColumns {
		columns, err := tableColumns(db, c.table)
		if err != nil {
			return fmt.Errorf("inspect %s: %w", c.table, err)
		}
		if _, exists := columns[c.name]; exists {
			continue
		}
		if _, err := db.Exec("ALTER TABLE " + c.table + " ADD COLUMN " + c.name + " " + c.definition); err != nil {
			return fmt.Errorf("add %s.%s: %w", c.table, c.name, err)
		}
	}
	for _, statement := range baselineIndexes {
		if _, err := db.Exec(statement); err != nil {
			return fmt.Errorf("create baseline index: %w", err)
		}
	}
	return nil
}

func baselineChecksum() string {
	var b strings.Builder
	b.WriteString(baseSchema)
	for _, c := range baselineColumns {
		fmt.Fprintf(&b, "\n%s.%s %s", c.table, c.name, c.definition)
	}
	for _, statement := range baselineIndexes {
		b.WriteString("\n" + statement)
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(b.String())))
}

// Validate against an isolated canonical schema instead of maintaining a second
// hand-written list of expected columns. Column order may differ in legacy DBs.
// Unknown/malformed structures fail closed rather than earning a migration stamp.
// validateSchema 用「空库跑完全部迁移」的参考 schema 校验磁盘结构：
// 列/类型/默认值/主键/外键/唯一约束/CHECK/索引都必须一致。缺列、错类型、
// 多余列或索引漂移一律拒绝启动，而不是把错误拖到业务查询。
// 批次 97：登录会话只存 SHA-256 摘要（D03/P1）。旧行在迁移里原地改写；
// 摘要与明文都是 hex，迁移后行值固定 64 位。没有 DDL，参考库为空表时空跑。
// LatestSchemaVersion 是最新迁移的版本号，供跨包测试断言「已迁移到完整结构」。
// 新增迁移时同步改成新迁移的常量。
const LatestSchemaVersion = libraryPathsMigrationVersion

const tokenHashMigrationVersion = 12

func migration12Checksum() string {
	sum := sha256.Sum256([]byte("token-hash-v1"))
	return fmt.Sprintf("%x", sum)
}

func applyMigration12(tx *sql.Tx) error {
	rows, err := tx.Query("SELECT token FROM access_tokens")
	if err != nil {
		return fmt.Errorf("迁移 12 读取会话: %w", err)
	}
	var legacy []string
	for rows.Next() {
		var token string
		if err := rows.Scan(&token); err != nil {
			rows.Close()
			return fmt.Errorf("迁移 12 读取会话: %w", err)
		}
		if !isTokenHash(token) {
			legacy = append(legacy, token)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("迁移 12 读取会话: %w", err)
	}
	rows.Close()
	for _, token := range legacy {
		if _, err := tx.Exec("UPDATE OR REPLACE access_tokens SET token=? WHERE token=?", tokenHash(token), token); err != nil {
			return fmt.Errorf("迁移 12 摘要会话: %w", err)
		}
	}
	return nil
}

// 批次 98：管理端写操作审计（只读查询接口）。90 天/5 万条裁剪在 store 层。
const adminAuditMigrationVersion = 13

var migration13Statements = []string{
	`CREATE TABLE IF NOT EXISTS admin_audit_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER NOT NULL,
		name TEXT NOT NULL DEFAULT '',
		method TEXT NOT NULL,
		path TEXT NOT NULL,
		status INTEGER NOT NULL,
		created_at TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_admin_audit_created ON admin_audit_events(created_at)`,
}

func migration13Checksum() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(migration13Statements, "\n"))))
}

func applyMigration13(tx *sql.Tx) error {
	for _, statement := range migration13Statements {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("迁移 13 失败: %w", err)
		}
	}
	return nil
}

func validateSchema(db schemaDB) error {
	reference, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return err
	}
	defer reference.Close()
	reference.SetMaxOpenConns(1)
	if err := applyBaseline(reference); err != nil {
		return fmt.Errorf("build reference schema: %w", err)
	}
	if _, err := reference.Exec(migrationLedgerSchema); err != nil {
		return err
	}
	// 与 migrate() 相同的顺序应用全部迁移；参考库为空表，数据回填不产生行。
	migrations := []func(*sql.Tx) error{
		applyMigration2, applyMigration3, applyMigration4, applyMigration5,
		applyMigration6, applyMigration7, applyMigration8, applyMigration9,
		applyMigration10, applyMigration11, applyMigration12, applyMigration13, applyMigration14, applyMigration15, applyMigration16, applyMigration17, applyMigration18, applyMigration19, applyMigration20, applyMigration21, applyMigration22, applyMigration23,
		applyMigration24, applyMigration25, applyMigration26, applyMigration27, applyMigration28, applyMigration29,
	}
	for _, apply := range migrations {
		tx, err := reference.Begin()
		if err != nil {
			return fmt.Errorf("build reference schema: %w", err)
		}
		if err := apply(tx); err != nil {
			tx.Rollback()
			return fmt.Errorf("build reference schema: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	tables, err := schemaTables(reference)
	if err != nil {
		return err
	}
	for _, table := range tables {
		want, err := tableColumns(reference, table)
		if err != nil {
			return err
		}
		got, err := tableColumns(db, table)
		if err != nil {
			return fmt.Errorf("schema drift in table %s: %w", table, err)
		}
		if !reflect.DeepEqual(got, want) {
			return fmt.Errorf("schema drift in table %s (columns, types, defaults or constraints)", table)
		}
		wantFK, err := foreignKeys(reference, table)
		if err != nil {
			return err
		}
		gotFK, err := foreignKeys(db, table)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(gotFK, wantFK) {
			return fmt.Errorf("schema drift in table %s (foreign keys)", table)
		}
		wantUnique, err := uniqueConstraints(reference, table)
		if err != nil {
			return err
		}
		gotUnique, err := uniqueConstraints(db, table)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(gotUnique, wantUnique) {
			return fmt.Errorf("schema drift in table %s (unique constraints)", table)
		}
		wantChecks, err := checkConstraints(reference, table)
		if err != nil {
			return err
		}
		gotChecks, err := checkConstraints(db, table)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(gotChecks, wantChecks) {
			return fmt.Errorf("schema drift in table %s (check constraints)", table)
		}
	}
	return validateIndexes(reference, db)
}

func schemaTables(db schemaDB) ([]string, error) {
	rows, err := db.Query("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		tables = append(tables, name)
	}
	return tables, rows.Err()
}

// validateIndexes 比对索引集合与语义签名：缺索引、多索引、列顺序/排序/
// 部分索引谓词变化都会失败；引号、大小写、显式 ASC 等等价写法可通过。
func validateIndexes(reference, db schemaDB) error {
	want, err := indexSignatures(reference)
	if err != nil {
		return err
	}
	got, err := indexSignatures(db)
	if err != nil {
		return err
	}
	for name, wantSig := range want {
		gotSig, ok := got[name]
		if !ok {
			return fmt.Errorf("schema drift: missing index %s", name)
		}
		if gotSig != wantSig {
			return fmt.Errorf("schema drift in index %s", name)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			return fmt.Errorf("schema drift: unexpected index %s", name)
		}
	}
	return nil
}

// indexSignatures 把每个索引归一化为 table/unique/partial/列/排序/部分谓词。
// PRAGMA 拿不到部分索引的 WHERE 谓词，因此从 sqlite_master.sql 里截取并
// 做去引号、去空白、小写的保守归一化。
//
// FTS5 的影子表（movies_fts_config/_data/_idx/_docsize）自带
// sqlite_autoindex_* 唯一索引；它们随虚拟表一起在参考库与磁盘库中
// 必然存在，跳过以免把实现细节误报为漂移（表本身已在 schemaTables
// 中按名比对）。
func indexSignatures(db schemaDB) (map[string]string, error) {
	rows, err := db.Query("SELECT name,tbl_name,sql FROM sqlite_master WHERE type='index' AND name NOT LIKE 'sqlite_%' AND name NOT LIKE '%_fts_%'")
	if err != nil {
		return nil, err
	}
	type rawIndex struct {
		table, sqlText string
	}
	raw := map[string]rawIndex{}
	for rows.Next() {
		var name, table string
		var sqlText sql.NullString
		if err := rows.Scan(&name, &table, &sqlText); err != nil {
			rows.Close()
			return nil, err
		}
		raw[name] = rawIndex{table: table, sqlText: sqlText.String}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	signatures := make(map[string]string, len(raw))
	for name, index := range raw {
		unique, partial, err := lookupIndexFlags(db, index.table, name)
		if err != nil {
			return nil, err
		}
		keys, err := indexKeyColumns(db, name, index.sqlText)
		if err != nil {
			return nil, err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s/unique=%d/partial=%d", index.table, unique, partial)
		for _, key := range keys {
			b.WriteString("/" + key)
		}
		if partial == 1 {
			b.WriteString("/where=" + normalizePredicate(index.sqlText))
		}
		signatures[name] = b.String()
	}
	return signatures, nil
}

func lookupIndexFlags(db schemaDB, table, name string) (unique, partial int, err error) {
	rows, err := db.Query("PRAGMA index_list(" + quoteIdentifier(table) + ")")
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var seq int
		var idxName, origin string
		var u, p int
		if err := rows.Scan(&seq, &idxName, &u, &origin, &p); err != nil {
			return 0, 0, err
		}
		if idxName == name {
			return u, p, nil
		}
	}
	return 0, 0, fmt.Errorf("schema drift: index %s not listed on table %s", name, table)
}

func indexKeyColumns(db schemaDB, name, indexSQL string) ([]string, error) {
	_ = indexSQL
	rows, err := db.Query("PRAGMA index_xinfo(" + quoteIdentifier(name) + ")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var seq, cid, desc, key int
		var column, collation sql.NullString
		if err := rows.Scan(&seq, &cid, &column, &desc, &collation, &key); err != nil {
			return nil, err
		}
		if key == 0 {
			continue
		}
		if cid == -2 {
			// Expression indexes exist for the whitelisted SortName fallback.
			// Include the normalized definition so equivalent rewrites still
			// validate against the reference schema built from this migration.
			keys = append(keys, "expr/"+normalizeIndexSQL(indexSQL))
		} else if !column.Valid {
			return nil, fmt.Errorf("schema drift: expression index %s is not supported", name)
		} else {
			keys = append(keys, fmt.Sprintf("%s/%d/%s", column.String, desc, collation.String))
		}
	}
	return keys, rows.Err()
}

// normalizeIndexSQL 与 normalizePredicate 一样做小写、去引号、去全部空白，
// 仅用于把表达式索引定义归一化，避免等价重写被误报为 schema drift。
func normalizeIndexSQL(text string) string {
	text = strings.ToLower(text)
	text = strings.ReplaceAll(text, `"`, "")
	var b strings.Builder
	for _, r := range text {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// normalizePredicate 只用于部分索引谓词：小写、去引号、去全部空白。
func normalizePredicate(text string) string {
	at := strings.Index(strings.ToLower(text), " where ")
	if at < 0 {
		return ""
	}
	predicate := text[at+len(" where "):]
	predicate = strings.ToLower(predicate)
	predicate = strings.ReplaceAll(predicate, `"`, "")
	var b strings.Builder
	for _, r := range predicate {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func quoteIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func foreignKeys(db schemaDB, table string) ([]string, error) {
	rows, err := db.Query("PRAGMA foreign_key_list(" + table + ")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []string
	for rows.Next() {
		var id, seq int
		var target, from, to, update, delete, match string
		if err := rows.Scan(&id, &seq, &target, &from, &to, &update, &delete, &match); err != nil {
			return nil, err
		}
		result = append(result, fmt.Sprintf("%d/%d/%s/%s/%s/%s/%s/%s", id, seq, target, from, to, update, delete, match))
	}
	return result, rows.Err()
}

// indexSignature includes key order, collation, direction, uniqueness and
// partial status. Baseline indexes contain no expressions or partial predicates;
// either extension is rejected instead of being mistaken for a full index.
func indexSignature(db schemaDB, name string) (string, error) {
	rows, err := db.Query("SELECT tbl_name FROM sqlite_master WHERE type='index' AND name=?", name)
	if err != nil {
		return "", err
	}
	var table string
	if rows.Next() {
		err = rows.Scan(&table)
	} else {
		err = fmt.Errorf("schema drift: missing index %s", name)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return "", err
	}
	indexes, err := tableIndexes(db, table)
	if err != nil {
		return "", err
	}
	flags, ok := indexes[name]
	if !ok {
		return "", fmt.Errorf("schema drift: missing index %s", name)
	}
	if flags.partial != 0 {
		return "", fmt.Errorf("schema drift: unexpected partial index %s", name)
	}
	quote := func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
	rows, err = db.Query("PRAGMA index_xinfo(" + quote(name) + ")")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	fmt.Fprintf(&b, "%s/unique=%d", table, flags.unique)
	for rows.Next() {
		var seq, cid, desc, key int
		var column, collation sql.NullString
		if err := rows.Scan(&seq, &cid, &column, &desc, &collation, &key); err != nil {
			return "", err
		}
		if key == 0 {
			continue
		}
		if cid < 0 || !column.Valid {
			return "", fmt.Errorf("schema drift: unexpected expression index %s", name)
		}
		fmt.Fprintf(&b, "/%s:%s:%d", column.String, strings.ToUpper(collation.String), desc)
	}
	return b.String(), rows.Err()
}

type indexFlags struct{ unique, partial int }

func tableIndexes(db schemaDB, table string) (map[string]indexFlags, error) {
	quoted := `"` + strings.ReplaceAll(table, `"`, `""`) + `"`
	rows, err := db.Query("PRAGMA index_list(" + quoted + ")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]indexFlags)
	for rows.Next() {
		var seq int
		var name, origin string
		var flags indexFlags
		if err := rows.Scan(&seq, &name, &flags.unique, &origin, &flags.partial); err != nil {
			return nil, err
		}
		result[name] = flags
	}
	return result, rows.Err()
}

func uniqueConstraints(db schemaDB, table string) ([]string, error) {
	indexes, err := tableIndexes(db, table)
	if err != nil {
		return nil, err
	}
	var result []string
	for name, flags := range indexes {
		if flags.unique == 0 {
			continue
		}
		// FTS5 shadow tables (movies_fts_config) carry autoindex entries
		// that are implementation details of the virtual table; the
		// reference build creates them identically, so comparing their
		// signatures via indexSignature (which rejects the autoindex
		// name mismatch path) adds no signal. Skip _fts_ tables here;
		// their existence is already covered by the table comparison.
		if strings.HasSuffix(table, "_fts_config") || strings.HasSuffix(table, "_fts_data") || strings.HasSuffix(table, "_fts_idx") || strings.HasSuffix(table, "_fts_docsize") {
			continue
		}
		signature, err := indexSignature(db, name)
		if err != nil {
			return nil, err
		}
		result = append(result, signature)
	}
	sort.Strings(result)
	return result, nil
}

// SQLite exposes no CHECK/AUTOINCREMENT pragma. Tokenize DDL to compare these
// properties without treating comments or string literals as SQL keywords.
func schemaTokens(s string) []string {
	var tokens []string
	for i := 0; i < len(s); {
		c := s[i]
		if c == ' ' || c == '\n' || c == '\r' || c == '\t' {
			i++
			continue
		}
		if i+1 < len(s) && s[i:i+2] == "--" {
			for i < len(s) && s[i] != '\n' {
				i++
			}
			continue
		}
		if i+1 < len(s) && s[i:i+2] == "/*" {
			i += 2
			for i+1 < len(s) && s[i:i+2] != "*/" {
				i++
			}
			i += 2
			continue
		}
		if c == '\'' || c == '"' || c == '`' || c == '[' {
			start := i
			i++
			end := c
			if c == '[' {
				end = ']'
			}
			for i < len(s) {
				if s[i] == end {
					i++
					if i < len(s) && s[i] == end && c != '[' {
						i++
						continue
					}
					break
				}
				i++
			}
			tokens = append(tokens, s[start:i])
			continue
		}
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			start := i
			i++
			for i < len(s) {
				c = s[i]
				if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
					break
				}
				i++
			}
			tokens = append(tokens, strings.ToLower(s[start:i]))
			continue
		}
		tokens = append(tokens, string(c))
		i++
	}
	return tokens
}

func checkConstraints(db schemaDB, table string) ([]string, error) {
	rows, err := db.Query("SELECT sql FROM sqlite_master WHERE type='table' AND name=?", table)
	if err != nil {
		return nil, err
	}
	var ddl string
	if rows.Next() {
		err = rows.Scan(&ddl)
	} else {
		err = fmt.Errorf("schema drift: missing table %s", table)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, err
	}
	tokens := schemaTokens(ddl)
	var result []string
	for i := 0; i < len(tokens); i++ {
		switch tokens[i] {
		case "autoincrement", "strict":
			result = append(result, tokens[i])
		case "without":
			if i+1 < len(tokens) && tokens[i+1] == "rowid" {
				result = append(result, "without rowid")
			}
		case "check":
			if i+1 >= len(tokens) || tokens[i+1] != "(" {
				return nil, fmt.Errorf("schema drift: malformed CHECK in %s", table)
			}
			start := i
			i++
			depth := 0
			for ; i < len(tokens); i++ {
				if tokens[i] == "(" {
					depth++
				}
				if tokens[i] == ")" {
					depth--
					if depth == 0 {
						break
					}
				}
			}
			if depth != 0 {
				return nil, fmt.Errorf("schema drift: malformed CHECK in %s", table)
			}
			result = append(result, strings.Join(tokens[start:i+1], " "))
		}
	}
	sort.Strings(result)
	return result, nil
}

// Migration 2（D07 已批）：播放会话/事件表，承载「一次播放只计一次」的
// 序列号协议。sessions 以客户端 PlaySessionId（缺失时回退 item:<id>）为主键，
// last_event_seq 单调递增；stopped 幂等由「仅在 stopped=0 时迁移」保证。
const playbackMigrationVersion = 2

var migration2Statements = []string{
	`CREATE TABLE IF NOT EXISTS playback_sessions (
		session_key TEXT PRIMARY KEY,
		movie_id INTEGER NOT NULL REFERENCES movies(id) ON DELETE CASCADE,
		device_id TEXT NOT NULL DEFAULT '',
		started_at TEXT NOT NULL,
		last_event_seq INTEGER NOT NULL DEFAULT 0,
		position_ticks INTEGER NOT NULL DEFAULT 0,
		stopped INTEGER NOT NULL DEFAULT 0,
		stopped_at TEXT
	)`,
	`CREATE TABLE IF NOT EXISTS playback_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		session_key TEXT NOT NULL REFERENCES playback_sessions(session_key) ON DELETE CASCADE,
		seq INTEGER NOT NULL,
		kind TEXT NOT NULL,
		position_ticks INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		UNIQUE(session_key, seq)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_playback_sessions_movie ON playback_sessions(movie_id)`,
	`CREATE INDEX IF NOT EXISTS idx_playback_events_session ON playback_events(session_key, seq)`,
}

func migration2Checksum() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(migration2Statements, "\n"))))
}

func applyMigration2(tx *sql.Tx) error {
	for _, statement := range migration2Statements {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("schema migration 2: %w", err)
		}
	}
	return nil
}

// userdataMigrationVersion 8：userdata 重建为 (user_id, movie_id) 复合主键，
// playback_sessions 增 user_id，新增 login_events 登录审计表。
const userLibrariesMigrationVersion = 9

// migration9Statements 增加“用户-媒体库”授权表（批次 86）：默认无授权，
// 管理员显式分配后才可见；管理员账户不受该表限制（见 server 层）。
var migration9Statements = []string{
	`CREATE TABLE IF NOT EXISTS user_libraries (
		user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		library_id INTEGER NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
		PRIMARY KEY(user_id, library_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_user_libraries_library ON user_libraries(library_id)`,
}

func migration9Checksum() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(migration9Statements, "\n"))))
}

func applyMigration9(tx *sql.Tx) error {
	for _, statement := range migration9Statements {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("迁移 9 失败: %w", err)
		}
	}
	return nil
}

// 批次 90（P0）：播放会话按用户隔离。旧 schema 以客户端 PlaySessionId 为全局主键，
// 不同用户撞同一 key 时会互相停止/覆盖计数；这里重建 sessions 为 (user_id,session_key)
// 复合主键，并给 events 增 user_id，事件唯一键改为 (user_id,session_key,seq)。
const playbackIsolationMigrationVersion = 10

var migration10Statements = []string{
	// 先把旧事件搬到无约束的临时表，避免重建 sessions 时外键指向旧表。
	`CREATE TABLE playback_events_stage (
		id INTEGER,
		user_id INTEGER,
		session_key TEXT,
		seq INTEGER,
		kind TEXT,
		position_ticks INTEGER,
		created_at TEXT
	)`,
	`INSERT INTO playback_events_stage(id,user_id,session_key,seq,kind,position_ticks,created_at)
		SELECT e.id,COALESCE(s.user_id,1),e.session_key,e.seq,e.kind,e.position_ticks,e.created_at
		FROM playback_events e LEFT JOIN playback_sessions s ON s.session_key=e.session_key`,
	`DROP TABLE playback_events`,
	`CREATE TABLE playback_sessions_new (
		user_id INTEGER NOT NULL DEFAULT 1,
		session_key TEXT NOT NULL,
		movie_id INTEGER NOT NULL REFERENCES movies(id) ON DELETE CASCADE,
		device_id TEXT NOT NULL DEFAULT '',
		started_at TEXT NOT NULL,
		last_event_seq INTEGER NOT NULL DEFAULT 0,
		position_ticks INTEGER NOT NULL DEFAULT 0,
		stopped INTEGER NOT NULL DEFAULT 0,
		stopped_at TEXT,
		PRIMARY KEY(user_id, session_key)
	)`,
	`INSERT INTO playback_sessions_new(user_id,session_key,movie_id,device_id,started_at,last_event_seq,position_ticks,stopped,stopped_at)
		SELECT COALESCE(user_id,1),session_key,movie_id,device_id,started_at,last_event_seq,position_ticks,stopped,stopped_at FROM playback_sessions`,
	`DROP TABLE playback_sessions`,
	`ALTER TABLE playback_sessions_new RENAME TO playback_sessions`,
	`CREATE INDEX idx_playback_sessions_movie ON playback_sessions(movie_id)`,
	`CREATE TABLE playback_events_new (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER NOT NULL DEFAULT 1,
		session_key TEXT NOT NULL,
		seq INTEGER NOT NULL,
		kind TEXT NOT NULL,
		position_ticks INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		UNIQUE(user_id, session_key, seq),
		FOREIGN KEY(user_id, session_key) REFERENCES playback_sessions(user_id, session_key) ON DELETE CASCADE
	)`,
	`INSERT INTO playback_events_new(id,user_id,session_key,seq,kind,position_ticks,created_at)
		SELECT id,COALESCE(user_id,1),session_key,seq,kind,position_ticks,created_at FROM playback_events_stage`,
	`DROP TABLE playback_events_stage`,
	`ALTER TABLE playback_events_new RENAME TO playback_events`,
	`CREATE INDEX idx_playback_events_session ON playback_events(user_id, session_key, seq)`,
}

func migration10Checksum() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(migration10Statements, "\n"))))
}

func applyMigration10(tx *sql.Tx) error {
	for _, statement := range migration10Statements {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("迁移 10 失败: %w", err)
		}
	}
	return nil
}

const userdataMigrationVersion = 8

var migration8Statements = []string{
	`CREATE TABLE userdata_new (
		user_id INTEGER NOT NULL DEFAULT 1,
		movie_id INTEGER NOT NULL REFERENCES movies(id) ON DELETE CASCADE,
		position_ticks INTEGER DEFAULT 0,
		play_count INTEGER DEFAULT 0,
		played INTEGER DEFAULT 0,
		last_played_at TEXT,
		last_stopped_ticks INTEGER DEFAULT -1,
		is_favorite INTEGER NOT NULL DEFAULT 0,
		likes INTEGER NOT NULL DEFAULT 0,
		hide_from_resume INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY(user_id, movie_id)
	)`,
	`INSERT INTO userdata_new(user_id,movie_id,position_ticks,play_count,played,last_played_at,last_stopped_ticks,is_favorite,likes,hide_from_resume)
		SELECT 1,movie_id,position_ticks,play_count,played,last_played_at,last_stopped_ticks,is_favorite,likes,hide_from_resume FROM userdata`,
	`DROP TABLE userdata`,
	`ALTER TABLE userdata_new RENAME TO userdata`,
	`CREATE INDEX IF NOT EXISTS idx_userdata_user_movie ON userdata(user_id, movie_id)`,
	`ALTER TABLE playback_sessions ADD COLUMN user_id INTEGER NOT NULL DEFAULT 1`,
	`CREATE INDEX IF NOT EXISTS idx_playback_sessions_user_started ON playback_sessions(user_id, started_at)`,
	`CREATE TABLE IF NOT EXISTS login_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER,
		name TEXT NOT NULL,
		ip TEXT,
		success INTEGER NOT NULL,
		created_at TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_login_events_created ON login_events(created_at)`,
}

func migration8Checksum() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(migration8Statements, "\n"))))
}

func applyMigration8(tx *sql.Tx) error {
	for _, statement := range migration8Statements {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("迁移 8 失败: %w", err)
		}
	}
	return nil
}

const sessionExpiryMigrationVersion = 3

// migration3Statements 给登录会话加过期时间（unix 秒，NULL=不过期）。
// 旧行按 created_at + 30 天回填；created_at 无法解析时保持 NULL（不过期），
// 避免把未知历史数据误判为已过期。
var migration3Statements = []string{
	`ALTER TABLE access_tokens ADD COLUMN expires_at INTEGER`,
	`UPDATE access_tokens SET expires_at = CAST(strftime('%s', created_at) AS INTEGER) + 2592000 WHERE expires_at IS NULL`,
}

func migration3Checksum() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(migration3Statements, "\n"))))
}

func applyMigration3(tx *sql.Tx) error {
	for _, statement := range migration3Statements {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("schema migration 3: %w", err)
		}
	}
	return nil
}

const apiKeyHashMigrationVersion = 4

// migration4Statements 把 API 密钥改为 SHA-256 摘要存储：保留 key 列作为非敏感标识，
// 列表只回显前缀。旧明文行由 applyMigration4 逐行改写，原文不保留。
var migration4Statements = []string{
	`ALTER TABLE api_keys ADD COLUMN key_hash TEXT`,
	`ALTER TABLE api_keys ADD COLUMN key_prefix TEXT`,
	`CREATE INDEX IF NOT EXISTS idx_api_keys_hash ON api_keys(key_hash)`,
}

func migration4Checksum() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(migration4Statements, "\n"))))
}

func applyMigration4(tx *sql.Tx) error {
	for _, statement := range migration4Statements[:2] {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("schema migration 4: %w", err)
		}
	}
	rows, err := tx.Query("SELECT key FROM api_keys WHERE key_hash IS NULL")
	if err != nil {
		return fmt.Errorf("schema migration 4: %w", err)
	}
	var legacy []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return fmt.Errorf("schema migration 4: %w", err)
		}
		legacy = append(legacy, key)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("schema migration 4: %w", err)
	}
	for _, key := range legacy {
		hash := apiKeyHash(key)
		prefix := key
		if len(prefix) > 12 {
			prefix = prefix[:12]
		}
		if _, err := tx.Exec("UPDATE api_keys SET key_hash=?, key_prefix=?, key=? WHERE key=?", hash, prefix, hash, key); err != nil {
			return fmt.Errorf("schema migration 4: %w", err)
		}
	}
	if _, err := tx.Exec(migration4Statements[2]); err != nil {
		return fmt.Errorf("schema migration 4: %w", err)
	}
	return nil
}

const editFailureMigrationVersion = 5

// migration5Statements 记录「NFO 已保存但索引未完成」的条目，供恢复入口与
// 超过 7 天的提示使用。表只由失败/成功路径写入，不参与基线 schema 比对。
var migration5Statements = []string{
	`CREATE TABLE IF NOT EXISTS edit_failures(
		movie_id INTEGER PRIMARY KEY REFERENCES movies(id) ON DELETE CASCADE,
		code TEXT NOT NULL,
		attempts INTEGER NOT NULL DEFAULT 1,
		first_failed_at TEXT NOT NULL,
		last_failed_at TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_edit_failures_last ON edit_failures(last_failed_at)`,
}

func migration5Checksum() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(migration5Statements, "\n"))))
}

func applyMigration5(tx *sql.Tx) error {
	for _, statement := range migration5Statements {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("schema migration 5: %w", err)
		}
	}
	return nil
}

const secondaryIndexMigrationVersion = 6

// migration6Statements 为列表与演员查询补索引（DB-05/06，批次 80）：
//   - movie_actors(actor_name, movie_id)：`ActorsMissingAvatar` 等按演员起步的连接
//     可走 actor_name 首列（原主键只以 movie_id 为先），实测 200 演员/9,950 关系时
//     头像候选查询 9.01ms → 0.96ms。
//   - movies(title,id)、movies(library_id,title,id) 的部分索引只覆盖可见状态，
//     让默认列表去掉排序临时 B 树：全局深页 3.00ms → 0.15ms、单库首页 1.58ms → 0.05ms。
//
// 索引只增不改；回退为 DROP INDEX，不触碰数据。
var migration6Statements = []string{
	`CREATE INDEX IF NOT EXISTS idx_movie_actors_actor_movie ON movie_actors(actor_name, movie_id)`,
	`CREATE INDEX IF NOT EXISTS idx_movies_visible_title ON movies(title, id) WHERE status IN ('success','manual')`,
	`CREATE INDEX IF NOT EXISTS idx_movies_visible_library_title ON movies(library_id, title, id) WHERE status IN ('success','manual')`,
	// 没有统计信息时 SQLite 可能仍按 idx_movies_status 扫描再临时排序；迁移时补一次
	// ANALYZE，让部分索引在既有大库上立即被选中（实测全局深页 3.08ms → 0.15ms）。
	`ANALYZE`,
}

func migration6Checksum() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(migration6Statements, "\n"))))
}

func applyMigration6(tx *sql.Tx) error {
	for _, statement := range migration6Statements {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("schema migration %d: %w", secondaryIndexMigrationVersion, err)
		}
	}
	return nil
}

const usersMigrationVersion = 7

// migration7Statements 引入多用户（批次 84）：
//   - users 表从原单管理员 administrators 复制 id=1，保留管理员标记；
//   - access_tokens/api_keys 增加 user_id，默认 1，旧行自动归管理员；
//   - administrators 表暂时保留以支持回退，代码不再写入。
//
// userdata 仍是单用户结构；按用户隔离在后续批次重建（需要新主键）。
var migration7Statements = []string{
	`CREATE TABLE IF NOT EXISTS users (
		id INTEGER PRIMARY KEY,
		name TEXT NOT NULL UNIQUE,
		password_hash TEXT NOT NULL,
		is_admin INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`,
	`INSERT OR IGNORE INTO users(id,name,password_hash,is_admin,created_at,updated_at)
	 SELECT id,username,password_hash,1,created_at,created_at FROM administrators WHERE id=1`,
	`ALTER TABLE access_tokens ADD COLUMN user_id INTEGER NOT NULL DEFAULT 1`,
	`ALTER TABLE api_keys ADD COLUMN user_id INTEGER NOT NULL DEFAULT 1`,
}

func migration7Checksum() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(migration7Statements, "\n"))))
}

func applyMigration7(tx *sql.Tx) error {
	for _, statement := range migration7Statements {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("schema migration %d: %w", usersMigrationVersion, err)
		}
	}
	return nil
}

const statsIndexMigrationVersion = 11

// migration11Statements 补两类高频查询的索引并刷新统计信息：
//   - userdata(movie_id)：删库/删片时按 movie_id 级联删除，缺索引会全表扫；
//   - login_events(user_id, created_at)：管理端按用户查最近登录事件；
//   - ANALYZE：让新索引在既有大库上立即被查询规划器选中（统计信息缺失时
//     SQLite 仍可能选 idx_movies_status 再临时排序）。
var migration11Statements = []string{
	`CREATE INDEX IF NOT EXISTS idx_userdata_movie ON userdata(movie_id)`,
	`CREATE INDEX IF NOT EXISTS idx_login_events_user_created ON login_events(user_id, created_at)`,
	`ANALYZE`,
}

func migration11Checksum() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(migration11Statements, "\n"))))
}

func applyMigration11(tx *sql.Tx) error {
	for _, statement := range migration11Statements {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("schema migration %d: %w", statsIndexMigrationVersion, err)
		}
	}
	return nil
}

func (s *Store) migrate() error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin schema migration: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(migrationLedgerSchema); err != nil {
		return fmt.Errorf("create migration ledger: %w", err)
	}
	rows, err := tx.Query("SELECT version,checksum FROM schema_migrations ORDER BY version")
	if err != nil {
		return fmt.Errorf("read migration ledger: %w", err)
	}
	applied := map[int]bool{}
	for rows.Next() {
		var version int
		var checksum string
		if err := rows.Scan(&version, &checksum); err != nil {
			rows.Close()
			return err
		}
		switch version {
		case 1:
			if checksum != baselineChecksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case playbackMigrationVersion:
			if checksum != migration2Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case sessionExpiryMigrationVersion:
			if checksum != migration3Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case apiKeyHashMigrationVersion:
			if checksum != migration4Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case editFailureMigrationVersion:
			if checksum != migration5Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case secondaryIndexMigrationVersion:
			if checksum != migration6Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case usersMigrationVersion:
			if checksum != migration7Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case userdataMigrationVersion:
			if checksum != migration8Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case userLibrariesMigrationVersion:
			if checksum != migration9Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case playbackIsolationMigrationVersion:
			if checksum != migration10Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case statsIndexMigrationVersion:
			if checksum != migration11Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case tokenHashMigrationVersion:
			if checksum != migration12Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case adminAuditMigrationVersion:
			if checksum != migration13Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case identityMigrationVersion:
			if checksum != migration14Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case apiKeyStableMigrationVersion:
			if checksum != migration15Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case scanStateMigrationVersion:
			if checksum != migration16Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case extraBackdropsMigrationVersion:
			if checksum != migration17Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case autoMarksMigrationVersion:
			if checksum != migration18Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case taskRecordsMigrationVersion:
			if checksum != migration19Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case webhookDeliveriesMigrationVersion:
			if checksum != migration20Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case visibleSortIndexMigrationVersion:
			if checksum != migration21Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case searchFtsMigrationVersion:
			if checksum != migration22Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case collectionCoverMigrationVersion:
			if checksum != migration23Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case playbackActivityMigrationVersion:
			if checksum != migration25Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case libraryCoverMigrationVersion:
			if checksum != migration24Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case recentMoviesSortMigrationVersion:
			if checksum != migration26Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case alternateVersionsMigrationVersion:
			if checksum != migration27Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case versionGroupsMigrationVersion:
			if checksum != migration28Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		case libraryPathsMigrationVersion:
			if checksum != migration29Checksum() {
				rows.Close()
				return fmt.Errorf("unsupported or modified schema migration %d", version)
			}
		default:
			rows.Close()
			return fmt.Errorf("unsupported or modified schema migration %d", version)
		}
		applied[version] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if !applied[1] {
		if err := applyBaseline(tx); err != nil {
			return fmt.Errorf("schema migration 1: %w", err)
		}
	}
	if !applied[playbackMigrationVersion] {
		if err := applyMigration2(tx); err != nil {
			return err
		}
	}
	if !applied[sessionExpiryMigrationVersion] {
		if err := applyMigration3(tx); err != nil {
			return err
		}
	}
	if !applied[apiKeyHashMigrationVersion] {
		if err := applyMigration4(tx); err != nil {
			return err
		}
	}
	if !applied[editFailureMigrationVersion] {
		if err := applyMigration5(tx); err != nil {
			return err
		}
	}
	if !applied[secondaryIndexMigrationVersion] {
		if err := applyMigration6(tx); err != nil {
			return err
		}
	}
	if !applied[usersMigrationVersion] {
		if err := applyMigration7(tx); err != nil {
			return err
		}
	}
	if !applied[userdataMigrationVersion] {
		if err := applyMigration8(tx); err != nil {
			return err
		}
	}
	if !applied[userLibrariesMigrationVersion] {
		if err := applyMigration9(tx); err != nil {
			return err
		}
	}
	if !applied[playbackIsolationMigrationVersion] {
		if err := applyMigration10(tx); err != nil {
			return err
		}
	}
	if !applied[statsIndexMigrationVersion] {
		if err := applyMigration11(tx); err != nil {
			return err
		}
	}
	if !applied[tokenHashMigrationVersion] {
		if err := applyMigration12(tx); err != nil {
			return err
		}
	}
	if !applied[adminAuditMigrationVersion] {
		if err := applyMigration13(tx); err != nil {
			return err
		}
	}
	if !applied[identityMigrationVersion] {
		if err := applyMigration14(tx); err != nil {
			return err
		}
	}
	if !applied[apiKeyStableMigrationVersion] {
		if err := applyMigration15(tx); err != nil {
			return err
		}
	}
	if !applied[scanStateMigrationVersion] {
		if err := applyMigration16(tx); err != nil {
			return err
		}
	}
	if !applied[extraBackdropsMigrationVersion] {
		if err := applyMigration17(tx); err != nil {
			return err
		}
	}
	if !applied[autoMarksMigrationVersion] {
		if err := applyMigration18(tx); err != nil {
			return err
		}
	}
	if !applied[taskRecordsMigrationVersion] {
		if err := applyMigration19(tx); err != nil {
			return err
		}
	}
	if !applied[webhookDeliveriesMigrationVersion] {
		if err := applyMigration20(tx); err != nil {
			return err
		}
	}
	if !applied[visibleSortIndexMigrationVersion] {
		if err := applyMigration21(tx); err != nil {
			return err
		}
	}
	if !applied[searchFtsMigrationVersion] {
		if err := applyMigration22(tx); err != nil {
			return err
		}
	}
	if !applied[collectionCoverMigrationVersion] {
		if err := applyMigration23(tx); err != nil {
			return err
		}
	}
	if !applied[libraryCoverMigrationVersion] {
		if err := applyMigration24(tx); err != nil {
			return err
		}
	}
	if !applied[playbackActivityMigrationVersion] {
		if err := applyMigration25(tx); err != nil {
			return err
		}
	}
	if !applied[recentMoviesSortMigrationVersion] {
		if err := applyMigration26(tx); err != nil {
			return err
		}
	}
	if !applied[alternateVersionsMigrationVersion] {
		if err := applyMigration27(tx); err != nil {
			return err
		}
	}
	if !applied[versionGroupsMigrationVersion] {
		if err := applyMigration28(tx); err != nil {
			return err
		}
	}
	if !applied[libraryPathsMigrationVersion] {
		if err := applyMigration29(tx); err != nil {
			return err
		}
	}
	if err := validateSchema(tx); err != nil {
		return fmt.Errorf("validate schema: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if !applied[1] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(1,?,?)", baselineChecksum(), now); err != nil {
			return fmt.Errorf("record schema migration 1: %w", err)
		}
	}
	if !applied[playbackMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", playbackMigrationVersion, migration2Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", playbackMigrationVersion, err)
		}
	}
	if !applied[sessionExpiryMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", sessionExpiryMigrationVersion, migration3Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", sessionExpiryMigrationVersion, err)
		}
	}
	if !applied[apiKeyHashMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", apiKeyHashMigrationVersion, migration4Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", apiKeyHashMigrationVersion, err)
		}
	}
	if !applied[editFailureMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", editFailureMigrationVersion, migration5Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", editFailureMigrationVersion, err)
		}
	}
	if !applied[secondaryIndexMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", secondaryIndexMigrationVersion, migration6Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", secondaryIndexMigrationVersion, err)
		}
	}
	if !applied[usersMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", usersMigrationVersion, migration7Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", usersMigrationVersion, err)
		}
	}
	if !applied[userdataMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", userdataMigrationVersion, migration8Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", userdataMigrationVersion, err)
		}
	}
	if !applied[userLibrariesMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", userLibrariesMigrationVersion, migration9Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", userLibrariesMigrationVersion, err)
		}
	}
	if !applied[playbackIsolationMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", playbackIsolationMigrationVersion, migration10Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", playbackIsolationMigrationVersion, err)
		}
	}
	if !applied[statsIndexMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", statsIndexMigrationVersion, migration11Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", statsIndexMigrationVersion, err)
		}
	}
	if !applied[tokenHashMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", tokenHashMigrationVersion, migration12Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", tokenHashMigrationVersion, err)
		}
	}
	if !applied[adminAuditMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", adminAuditMigrationVersion, migration13Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", adminAuditMigrationVersion, err)
		}
	}
	if !applied[identityMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", identityMigrationVersion, migration14Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", identityMigrationVersion, err)
		}
	}
	if !applied[apiKeyStableMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", apiKeyStableMigrationVersion, migration15Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", apiKeyStableMigrationVersion, err)
		}
	}
	if !applied[scanStateMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", scanStateMigrationVersion, migration16Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", scanStateMigrationVersion, err)
		}
	}
	if !applied[extraBackdropsMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", extraBackdropsMigrationVersion, migration17Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", extraBackdropsMigrationVersion, err)
		}
	}
	if !applied[autoMarksMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", autoMarksMigrationVersion, migration18Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", autoMarksMigrationVersion, err)
		}
	}
	if !applied[taskRecordsMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", taskRecordsMigrationVersion, migration19Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", taskRecordsMigrationVersion, err)
		}
	}
	if !applied[webhookDeliveriesMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", webhookDeliveriesMigrationVersion, migration20Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", webhookDeliveriesMigrationVersion, err)
		}
	}
	if !applied[visibleSortIndexMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", visibleSortIndexMigrationVersion, migration21Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", visibleSortIndexMigrationVersion, err)
		}
	}
	if !applied[searchFtsMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", searchFtsMigrationVersion, migration22Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", searchFtsMigrationVersion, err)
		}
	}
	if !applied[collectionCoverMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", collectionCoverMigrationVersion, migration23Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", collectionCoverMigrationVersion, err)
		}
	}
	if !applied[libraryCoverMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", libraryCoverMigrationVersion, migration24Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", libraryCoverMigrationVersion, err)
		}
	}
	if !applied[playbackActivityMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", playbackActivityMigrationVersion, migration25Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", playbackActivityMigrationVersion, err)
		}
	}
	if !applied[recentMoviesSortMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", recentMoviesSortMigrationVersion, migration26Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", recentMoviesSortMigrationVersion, err)
		}
	}
	if !applied[alternateVersionsMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", alternateVersionsMigrationVersion, migration27Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", alternateVersionsMigrationVersion, err)
		}
	}
	if !applied[versionGroupsMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", versionGroupsMigrationVersion, migration28Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", versionGroupsMigrationVersion, err)
		}
	}
	if !applied[libraryPathsMigrationVersion] {
		if _, err := tx.Exec("INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)", libraryPathsMigrationVersion, migration29Checksum(), now); err != nil {
			return fmt.Errorf("record schema migration %d: %w", libraryPathsMigrationVersion, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit schema migration: %w", err)
	}
	return nil
}
