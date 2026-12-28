package store

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestAPIKeyHashingAndListing(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "keys.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	seedFixtureAdministrator(t, s, "owner", "fixture-password")
	proof := fixtureRequestProof(t, s, 1, "fixture-password")
	created, err := s.AdminCreateAPIKey(proof, "script")
	if err != nil {
		t.Fatal(err)
	}
	if len(created.Key) != 48 {
		t.Fatalf("plaintext key length=%d", len(created.Key))
	}
	if len(created.ID) != 35 || !strings.HasPrefix(created.ID, "ak_") || created.KeyPrefix != created.Key[:12] {
		t.Fatalf("created id/prefix=%q/%q", created.ID, created.KeyPrefix)
	}
	if created.Key == created.ID || created.ID == apiKeyHash(created.Key) {
		t.Fatalf("id must be a stable record identity, not credential material")
	}
	items, err := s.APIKeys()
	if err != nil || len(items) != 1 {
		t.Fatalf("list=%v err=%v", items, err)
	}
	if items[0].Key != "" || items[0].ID != created.ID || items[0].KeyPrefix != created.KeyPrefix {
		t.Fatalf("list leaked or lost fields: %+v", items[0])
	}
	if _, ok, err := s.APIKeyUser(created.Key); err != nil || !ok {
		t.Fatalf("plaintext credential rejected: ok=%v err=%v", ok, err)
	}
	// 首字符随机，固定换成 "0" 有 1/16 概率与原值相同；换成确定不同的字符。
	wrong := "0" + created.Key[1:]
	if created.Key[0] == '0' {
		wrong = "1" + created.Key[1:]
	}
	if _, ok, err := s.APIKeyUser(wrong); err != nil || ok {
		t.Fatalf("wrong credential accepted: ok=%v err=%v", ok, err)
	}
	var stored string
	if err := s.db.QueryRow("SELECT key FROM api_keys WHERE key_hash=?", apiKeyHash(created.Key)).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == created.Key {
		t.Fatal("plaintext key still stored")
	}
	if err := s.AdminDeleteAPIKey(proof, created.ID, 0); err != nil {
		t.Fatalf("delete by stable id: %v", err)
	}
	if _, ok, _ := s.APIKeyUser(created.Key); ok {
		t.Fatal("deleted key still valid")
	}
}
