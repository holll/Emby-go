package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrAPIKeyNotFound       = errors.New("api key not found")
	ErrAPIKeyVersionStale   = errors.New("api key version conflict")
	ErrAPIKeyPrecondition   = errors.New("api key precondition required")
	ErrAdminGenerationStale = errors.New("administrator authentication changed")
)

func newAPIKeyStableID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// APIKeyPublicID 把内部 stable_id 转成对外 id（ak_ 前缀），便于与摘要区分。
func APIKeyPublicID(stableID string) string { return "ak_" + stableID }

// parseAPIKeyPublicID 接受 ak_<stable> 或裸 stable id；其他形式原样返回。
func parseAPIKeyPublicID(id string) string {
	id = strings.TrimSpace(id)
	if after, ok := strings.CutPrefix(id, "ak_"); ok {
		return after
	}
	return id
}

// ResolveAPIKeyStableID 把接口参数解析为内部 stable_id：优先稳定 ID，兼容
// 升级前页面仍在用的摘要 ID 与旧明文（只用于定位当前行，不作为身份回显）。
func (s *Store) ResolveAPIKeyStableID(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", ErrAPIKeyNotFound
	}
	candidates := []string{parseAPIKeyPublicID(id)}
	if id != candidates[0] {
		candidates = append(candidates, id)
	}
	for _, candidate := range candidates {
		var stable string
		err := s.db.QueryRow("SELECT COALESCE(stable_id,'') FROM api_keys WHERE stable_id=? AND stable_id<>'' LIMIT 1", candidate).Scan(&stable)
		if err == nil && stable != "" {
			return stable, nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
	}
	// 兼容摘要 ID（64 位 hex）与旧明文：只按鉴权字段定位，不再把摘要当身份。
	var rowKey, stable string
	err := s.db.QueryRow("SELECT key,COALESCE(stable_id,'') FROM api_keys WHERE key_hash=? OR key=? LIMIT 1", apiKeyHash(id), id).Scan(&rowKey, &stable)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrAPIKeyNotFound
	}
	if err != nil {
		return "", err
	}
	if stable != "" {
		return stable, nil
	}
	// 升级后被直接 INSERT 的旧格式行（测试/外部工具）没有 stable_id：补一
	// 个稳定 ID，避免删除/轮转在空身份上静默失败。
	return s.backfillAPIKeyStableID(rowKey)
}

// apiKeyBackfillWaitBudget bounds how long the legacy stable_id backfill may
// queue for the writer lock. The backfill is a request-path write, so it must
// not inherit SQLite's 10s busy_timeout: 2s is short enough that a rotating
// administrator gets a prompt (retryable) failure instead of a request parked
// behind a long scan commit, and still long enough to absorb a normal commit.
const apiKeyBackfillWaitBudget = 2 * time.Second

// backfillAPIKeyStableID gives an old-format api_keys row (INSERTed without
// stable_id by pre-upgrade code or external tooling) a stable identity.
//
// P2-11: this used to be a bare s.db.Exec. That write bypassed s.writeMu, so it
// broke the "one in-process writer" invariant: racing a scan commit it either
// died with SQLITE_BUSY after busy_timeout (a 500 "database is locked" on an
// authentication/rotation path) or made the other writer's COMMIT fail. It now
// runs inside s.writeTx, which is the only path that owns both the writer gate
// and a pinned connection.
//
// Write frequency (why this is not a hot-path write): every INSERT this program
// makes already sets stable_id (AdminCreateAPIKey in admin_credentials.go),
// and migration 15 backfilled all
// pre-existing rows, so only rows written by external tools reach here, once
// each — the UPDATE's guard makes that explicit, and the re-read inside the
// transaction means concurrent resolvers of the same row converge on one ID
// instead of overwriting each other.
//
// Worst-case added latency on the request path: apiKeyBackfillWaitBudget (2s)
// while another writer holds the gate, and only for those legacy rows; modern
// rows resolve entirely on the read path above and never touch this function.
func (s *Store) backfillAPIKeyStableID(rowKey string) (string, error) {
	candidate, err := newAPIKeyStableID()
	if err != nil {
		return "", err
	}
	var stable string
	// writeTxContext (not writeTx) so the wait is bounded: the callback may be
	// re-run on SQLITE_BUSY, hence it re-reads the row every attempt and never
	// writes a value it did not just verify was missing.
	ctx, cancel := context.WithTimeout(context.Background(), apiKeyBackfillWaitBudget)
	defer cancel()
	err = s.writeTxContext(ctx, func(tx *sql.Tx) error {
		stable = ""
		err := tx.QueryRow("SELECT COALESCE(stable_id,'') FROM api_keys WHERE key=?", rowKey).Scan(&stable)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrAPIKeyNotFound
		}
		if err != nil {
			return err
		}
		if stable != "" {
			return nil
		}
		if _, err := tx.Exec("UPDATE api_keys SET stable_id=? WHERE key=? AND (stable_id IS NULL OR stable_id='')", candidate, rowKey); err != nil {
			return err
		}
		// 以事务内读回的值为准：UPDATE 带了"只补空值"的守卫，外部工具可能已经在我们
		// 读完那一行之后写过 stable_id，这时不能把没落库的候选 ID 当成身份返回。
		return tx.QueryRow("SELECT COALESCE(stable_id,'') FROM api_keys WHERE key=?", rowKey).Scan(&stable)
	})
	if err != nil {
		return "", fmt.Errorf("backfill api key stable id: %w", err)
	}
	if stable == "" {
		// 行在事务内被并发删除（或从未有 stable_id 可回填）。
		return "", ErrAPIKeyNotFound
	}
	return stable, nil
}

// RotateAPIKeyForRequest binds password reauthentication to the still-live
// interactive session in the same writer transaction as credential replacement.
func (s *Store) RotateAPIKeyForRequest(actor, proof User, publicID string, expectedVersion int64) (APIKey, error) {
	if actor.ID != proof.ID || !proof.requestSession {
		return APIKey{}, ErrAdminGenerationStale
	}

	if actor.ID <= 0 || actor.authGeneration <= 0 || !actor.IsAdmin {
		return APIKey{}, ErrAdminGenerationStale
	}
	stable, err := s.ResolveAPIKeyStableID(publicID)
	if err != nil {
		return APIKey{}, err
	}
	plaintext, digest, prefix, err := newAPIKeyCredential()
	if err != nil {
		return APIKey{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var key APIKey
	write := func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE api_keys SET key=?,key_hash=?,key_prefix=?,version=version+1,rotated_at=?
   WHERE stable_id=? AND version=? AND EXISTS (
    SELECT 1 FROM users WHERE users.id=? AND users.auth_generation=? AND users.is_admin=1
   )`, digest, digest, prefix, now, stable, expectedVersion, actor.ID, actor.authGeneration)
		if err != nil {
			return err
		}
		changed, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if changed != 1 {
			return s.classifyAPIKeyConflict(tx, stable, expectedVersion, actor)
		}
		return tx.QueryRow(`SELECT COALESCE(stable_id,''),COALESCE(key_prefix,''),name,created_at,version,COALESCE(rotated_at,'') FROM api_keys WHERE stable_id=?`, stable).Scan(&key.ID, &key.KeyPrefix, &key.Name, &key.CreatedAt, &key.Version, &key.RotatedAt)
	}
	err = s.adminUserTx(actor.ID, write, proof)
	if err != nil {
		return APIKey{}, err
	}
	key.ID = APIKeyPublicID(stable)
	key.Key = plaintext
	return key, nil
}

func (s *Store) classifyAPIKeyConflict(tx *sql.Tx, stable string, expectedVersion int64, actor User) error {
	var version int64
	var userID int64
	err := tx.QueryRow("SELECT version,COALESCE(user_id,0) FROM api_keys WHERE stable_id=?", stable).Scan(&version, &userID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAPIKeyNotFound
	}
	if err != nil {
		return err
	}
	var generation int64
	var admin int
	err = tx.QueryRow("SELECT COALESCE(auth_generation,0),COALESCE(is_admin,0) FROM users WHERE id=?", actor.ID).Scan(&generation, &admin)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAdminGenerationStale
	}
	if err != nil {
		return err
	}
	if generation != actor.authGeneration || admin == 0 {
		return ErrAdminGenerationStale
	}
	if version != expectedVersion {
		return ErrAPIKeyVersionStale
	}
	// 版本号一致却未更新，只可能是 owner/约束变化；按版本冲突处理，不泄露细节。
	return ErrAPIKeyVersionStale
}

func newAPIKeyCredential() (plaintext, digest, prefix string, err error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", "", "", err
	}
	plaintext = hex.EncodeToString(buf)
	digest = apiKeyHash(plaintext)
	prefix = plaintext
	if len(prefix) > 12 {
		prefix = prefix[:12]
	}
	return plaintext, digest, prefix, nil
}
