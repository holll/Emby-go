package store

import (
	"database/sql"
	_ "embed"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"
)

// LatestSchemaVersion is the schema written by the v2.4.0 baseline.
const LatestSchemaVersion = 29

//go:embed schema_v29.sql
var baselineSchema string

// Keep the v2.4.0 ledger values as data for validation and fresh installs.
// None of the historical migrations is run, including when creating a database.
var baselineChecksums = [LatestSchemaVersion]string{
	"9d69f4dc7203e14d0c93bc1bfb9bb2875fa34bde2578c56f2da2c7a62426e100",
	"cbe9586da2cc5ab2b92fb29e0dcd07f0452f9e3e6e577b31a7de8dc220bdf3b9",
	"cead16764f66814daac8cea506be3423bfd813049980011beab4db67cc0bd3ff",
	"fb89a994f66bbdf70992dcb84e67b09f859f543855574eb0e8d030ff75eace85",
	"9e077ffa634b59bc43d7676347ff8f66b46333627108dd8be47c887d08e7f8cc",
	"3bb138e21bd3fe28fad450762463bac95b2c26329c2534f7d3559b7604f77501",
	"8c1ecf56f4601d83c028a858739687609973f55f139277971c36d65388b1aa91",
	"1f62bb2c036f7e1ff81b9ced8035b88d488d98d0e06ccf9d5388172ebebcf1d9",
	"6e0ae223b8235340138596d29d209fa5bed78242c62444ae41cf8d0d0c753ec3",
	"156596257ca4b405b877d28032417511872543f046ee2daee4f5ecaa061b3105",
	"84055e39fd0d3096f5b1c33166d9f44ffb4f55068e460f4424969673a8a4e33d",
	"5a5f2d112634a0c9a13fec898c2200236a921a0d792c1e6d755b32c48fe2cff4",
	"2c02cbbd3c7140ce4222182d0abf389f85e497f76b45886ece2ac8d6c887774b",
	"4cde88a4c09562b4f7234bec899845a5b470f2b94d18aa106de3797f69e8c6de",
	"085c1b9cf3c0298f90b31d16761b495a03a352cb1f1e827ac1accd386ddaedad",
	"ef41d7e5a47589fc49ad443c297afa8c2ce9578ff6471fbd86b3de05cc80a0f5",
	"c622caa2ff3910740171a348613e6919a2ad92d444d3993c3bb09242003818d0",
	"e4f3e4fb9d375ad9c493ecb017a30ff7f3d3e241e76db371c23763e68beaa949",
	"99630c8a35d57f25f67fc561d7c7d57fa416e2cd66762b54ace5ec06c3f6244f",
	"dd605c7fdab1e1565cc4e8dc28460d0acad583eaa90239724e3c0a77af3baafb",
	"f50d8d742edf15326b681449e2dc4661eec5a7dc99b634bc35073b906a89386c",
	"31b506b0e24fccf68037043e4b6bc9ee58ea637c847934c1bb48f03d7bc6731f",
	"7903070cdb8664ae46592551d9d0fdac2726d7e6d4ebf0f177f42c32edad7d56",
	"a3544929e9d44cdd878742c86495340ec0ebb6ef46edb4e1718bdf489336136a",
	"51b67bd0789566f448e415163c6e4aa7b49ab21aba914f752279c96455e15bef",
	"0c49f4e23a1760449ec89b806a46418efa56ed140817a941c609033ae1f53247",
	"be9fb2480fca5ccda3be0e3f0eda09ea03ed7bc3893607ede10d3bab19c9a86e",
	"904242a81f253559c2f33c9c636c83ce0605eb75fef93ad388c670a1b0f99c66",
	"dedc4c59c25e684321363c42e5fd93b1d73372d142ad7d89c9ccec0f50c1d1af",
}

func initializeSchema(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(baselineSchema); err != nil {
		return fmt.Errorf("create baseline schema: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for i, checksum := range baselineChecksums {
		if _, err := tx.Exec(`INSERT INTO schema_migrations(version,checksum,applied_at) VALUES(?,?,?)`, i+1, checksum, now); err != nil {
			return fmt.Errorf("record baseline entry %d: %w", i+1, err)
		}
	}
	return tx.Commit()
}

func validateExistingSchema(readOnlyDSN string) (bool, error) {
	db, err := sql.Open("sqlite", readOnlyDSN)
	if err != nil {
		return false, err
	}
	defer db.Close()
	// Opening read-write and closing can checkpoint an existing WAL, even
	// if our only SQL statements were reads. Use mode=ro until accepted.
	tx, err := db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var objects int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_schema WHERE name NOT GLOB 'sqlite_*'`).Scan(&objects); err != nil || objects == 0 {
		return false, err
	}
	if err := validateBaselineLedger(tx); err != nil {
		return false, fmt.Errorf("v3.0.0 requires the v2.4.0 database baseline (schema %d): %w", LatestSchemaVersion, err)
	}
	return true, validateSchema(tx)
}

func validateBaselineLedger(tx *sql.Tx) error {
	rows, err := tx.Query(`SELECT version, checksum FROM schema_migrations ORDER BY version`)
	if err != nil {
		return fmt.Errorf("read schema ledger: %w", err)
	}
	defer rows.Close()
	i := 0
	for rows.Next() {
		var version int
		var checksum string
		if err := rows.Scan(&version, &checksum); err != nil {
			return err
		}
		if i >= len(baselineChecksums) || version != i+1 || checksum != baselineChecksums[i] {
			return fmt.Errorf("unsupported or modified schema ledger entry %d (expected entry %d)", version, i+1)
		}
		i++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if i != LatestSchemaVersion {
		return fmt.Errorf("incomplete schema ledger: found %d entries", i)
	}
	return nil
}

type schemaDB interface {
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

func validateSchema(db schemaDB) error {
	reference, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return err
	}
	defer reference.Close()
	reference.SetMaxOpenConns(1)
	if _, err := reference.Exec(baselineSchema); err != nil {
		return fmt.Errorf("build reference schema: %w", err)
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
