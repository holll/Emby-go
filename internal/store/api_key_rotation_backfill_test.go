package store

import (
	"errors"
	"strings"
	"testing"
)

func TestAPIKeyMissingStableIDIsNotBackfilled(t *testing.T) {
	s := openUsersStore(t)
	seedFixtureAdministrator(t, s, "owner", "fixture-password")
	owner := fixtureRequestProof(t, s, 1, "fixture-password")
	key, err := s.AdminCreateAPIKey(owner, "valid")
	if err != nil {
		t.Fatal(err)
	}
	stable := strings.TrimPrefix(key.ID, "ak_")
	for _, locator := range []string{key.ID, stable, key.Key, apiKeyHash(key.Key)} {
		if got, err := s.ResolveAPIKeyStableID(locator); err != nil || got != stable {
			t.Fatalf("valid key locator failed: %v", err)
		}
	}
	keyProof, err := s.RequestCredentialUser(key.Key, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an external writer removing identity after request admission.
	for _, missing := range []any{nil, ""} {
		if _, err := s.db.Exec("UPDATE api_keys SET stable_id=? WHERE key=?", missing, apiKeyHash(key.Key)); err != nil {
			t.Fatal(err)
		}
		if err := s.AdmitAdminOperation(keyProof); !errors.Is(err, ErrAdminGenerationStale) {
			t.Fatalf("accepted stale proof: %v", err)
		}
		if _, valid, err := s.APIKeyUser(key.Key); err != nil || valid {
			t.Fatalf("identity-less credential valid=%t err=%v", valid, err)
		}
		if _, err := s.RequestCredentialUser(key.Key, 1, false); !errors.Is(err, ErrUserNotFound) {
			t.Fatalf("credential lookup: %v", err)
		}
		if keys, err := s.APIKeys(); err != nil || len(keys) != 0 {
			t.Fatalf("listed identity-less key: count=%d err=%v", len(keys), err)
		}
		for _, locator := range []string{key.ID, key.Key, apiKeyHash(key.Key), "ak_"} {
			if got, err := s.ResolveAPIKeyStableID(locator); got != "" || !errors.Is(err, ErrAPIKeyNotFound) {
				t.Fatalf("resolved identity-less key: %v", err)
			}
			if err := s.AdminDeleteAPIKey(owner, locator, 0); !errors.Is(err, ErrAPIKeyNotFound) {
				t.Fatalf("delete: %v", err)
			}
			if _, err := s.RotateAPIKeyForRequest(owner, owner, locator, 1); !errors.Is(err, ErrAPIKeyNotFound) {
				t.Fatalf("rotate: %v", err)
			}
		}
		var unchanged int
		if err := s.db.QueryRow("SELECT COUNT(*) FROM api_keys WHERE key=? AND stable_id IS ? AND version=1", apiKeyHash(key.Key), missing).Scan(&unchanged); err != nil || unchanged != 1 {
			t.Fatalf("old row changed: count=%d err=%v", unchanged, err)
		}
	}
}
