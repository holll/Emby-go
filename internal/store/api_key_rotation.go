package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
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

// ResolveAPIKeyStableID 只读定位：优先公开/裸稳定 ID，再兼容 Emby 明文或摘要。
// 外部写入的 NULL、空 stable_id 行没有可操作的身份，不补写也不返回。
func (s *Store) ResolveAPIKeyStableID(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", ErrAPIKeyNotFound
	}
	bare := strings.TrimPrefix(id, "ak_")
	var stable string
	err := s.db.QueryRow(`SELECT stable_id FROM api_keys WHERE stable_id IN (?,?) AND stable_id<>''
		ORDER BY stable_id=? DESC LIMIT 1`, bare, id, bare).Scan(&stable)
	if errors.Is(err, sql.ErrNoRows) {
		err = s.db.QueryRow(`SELECT stable_id FROM api_keys WHERE (key_hash=? OR key=?) AND stable_id<>'' LIMIT 1`, apiKeyHash(id), id).Scan(&stable)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrAPIKeyNotFound
	}
	return stable, err
}

// RotateAPIKeyForRequest 仅按已确定的稳定 ID 轮转，事务内复核交互会话和版本。
func (s *Store) RotateAPIKeyForRequest(actor, proof User, publicID string, expectedVersion int64) (APIKey, error) {
	if actor.ID != proof.ID || !proof.requestSession {
		return APIKey{}, ErrAdminGenerationStale
	}
	if actor.ID <= 0 || actor.authGeneration <= 0 || !actor.IsAdmin {
		return APIKey{}, ErrAdminGenerationStale
	}
	stable := strings.TrimPrefix(strings.TrimSpace(publicID), "ak_")
	if stable == "" {
		return APIKey{}, ErrAPIKeyNotFound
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
