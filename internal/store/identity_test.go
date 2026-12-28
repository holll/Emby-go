package store

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func identityUser(t *testing.T, s *Store) User {
	t.Helper()
	if err := s.InitializeAdministrator("admin", "admin-password-1"); err != nil {
		t.Fatal(err)
	}
	u, err := s.AdminCreateUser(1, "viewer", "old-password-1", false, nil, fixtureRequestProof(t, s, 1, "admin-password-1"))
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func authenticatedIdentity(t *testing.T, s *Store, u User) User {
	t.Helper()
	got, ok, err := s.AuthenticateUser(u.Name, "old-password-1")
	if err != nil || !ok {
		t.Fatalf("authenticate ok=%v err=%v", ok, err)
	}
	return got
}

func TestIdentityRejectsLatePasswordTokens(t *testing.T) {
	for _, mode := range []string{"password", "role-change", "revoke-all", "delete"} {
		t.Run(mode, func(t *testing.T) {
			s := openUsersStore(t)
			u := identityUser(t, s)
			authenticated := authenticatedIdentity(t, s, u)
			if err := s.SaveAccessTokenForAuthenticatedUser("before", authenticated, time.Time{}); err != nil {
				t.Fatal(err)
			}
			var err error
			switch mode {
			case "password":
				password := "new-password-1"
				err = s.AdminUpdateUser(1, u.ID, AdminUserUpdate{Password: &password}, fixtureRequestProof(t, s, 1, "admin-password-1"))
			case "role-change":
				admin := true
				err = s.AdminUpdateUser(1, u.ID, AdminUserUpdate{IsAdmin: &admin}, fixtureRequestProof(t, s, 1, "admin-password-1"))
			case "revoke-all":
				_, err = s.AdminRevokeAllAccessTokens(fixtureRequestProof(t, s, 1, "admin-password-1"))
			case "delete":
				err = s.AdminDeleteUser(1, u.ID, fixtureRequestProof(t, s, 1, "admin-password-1"))
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := s.SaveAccessTokenForAuthenticatedUser("late", authenticated, time.Time{}); !errors.Is(err, ErrAuthenticationChanged) {
				t.Fatalf("late issuance err=%v", err)
			}
			for _, token := range []string{"before", "late"} {
				if _, valid, err := s.ValidateAccessTokenUser(token, time.Now(), 0); err != nil || valid {
					t.Fatalf("%s valid=%v err=%v", token, valid, err)
				}
			}
			if mode != "delete" {
				password := "old-password-1"
				if mode == "password" {
					password = "new-password-1"
				}
				current, ok, err := s.AuthenticateUser(u.Name, password)
				if err != nil || !ok {
					t.Fatal("current password rejected", err)
				}
				if err := s.SaveAccessTokenForAuthenticatedUser("current", current, time.Now().Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
				if _, valid, err := s.ValidateAccessTokenUser("current", time.Now(), 0); err != nil || !valid {
					t.Fatalf("fresh valid=%v err=%v", valid, err)
				}
			}
		})
	}
}

func TestIdentityNeverReusesDeletedAccount(t *testing.T) {
	s := openUsersStore(t)
	u := identityUser(t, s)
	authenticated := authenticatedIdentity(t, s, u)
	if err := s.RecordLoginEvent(u.ID, u.Name, "127.0.0.1", true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.AdminDeleteUser(1, u.ID, fixtureRequestProof(t, s, 1, "admin-password-1")); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveAccessTokenForAuthenticatedUser("orphan", authenticated, time.Time{}); !errors.Is(err, ErrAuthenticationChanged) {
		t.Fatalf("orphan issuance err=%v", err)
	}
	next, err := s.AdminCreateUser(1, "replacement-admin", "new-password-1", true, nil, fixtureRequestProof(t, s, 1, "admin-password-1"))
	if err != nil {
		t.Fatal(err)
	}
	if next.ID <= u.ID {
		t.Fatalf("reused identity: old=%d next=%d", u.ID, next.ID)
	}
	if err := s.SaveAccessTokenForAuthenticatedUser("late", authenticated, time.Time{}); !errors.Is(err, ErrAuthenticationChanged) {
		t.Fatal(err)
	}
	last, err := s.UserLastLogin()
	if err != nil {
		t.Fatal(err)
	}
	if last[next.ID] != "" {
		t.Fatal("replacement inherited login history")
	}
	if err := s.AdminDeleteUser(1, next.ID, fixtureRequestProof(t, s, 1, "admin-password-1")); err != nil {
		t.Fatal(err)
	}
	path := ""
	if err := s.db.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	newest, err := reopened.AdminCreateUser(1, "newest", "newest-password", false, nil, fixtureRequestProof(t, reopened, 1, "admin-password-1"))
	if err != nil {
		t.Fatal(err)
	}
	if newest.ID <= next.ID {
		t.Fatalf("reused after reopen: old=%d newest=%d", next.ID, newest.ID)
	}
}

func TestIdentityPasswordAndRevocationRollbackTogether(t *testing.T) {
	s := openUsersStore(t)
	u := identityUser(t, s)
	authenticated := authenticatedIdentity(t, s, u)
	if err := s.SaveAccessTokenForAuthenticatedUser("keep", authenticated, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER reject_identity_revoke BEFORE DELETE ON access_tokens BEGIN SELECT RAISE(ABORT,'injected revoke failure'); END`); err != nil {
		t.Fatal(err)
	}
	password := "new-password-1"
	if err := s.AdminUpdateUser(1, u.ID, AdminUserUpdate{Password: &password}, fixtureRequestProof(t, s, 1, "admin-password-1")); err == nil {
		t.Fatal("injected failure ignored")
	}
	if _, ok, err := s.AuthenticateUser(u.Name, "old-password-1"); err != nil || !ok {
		t.Fatalf("password partially committed: ok=%v err=%v", ok, err)
	}
	if _, valid, err := s.ValidateAccessTokenUser("keep", time.Now(), 0); err != nil || !valid {
		t.Fatalf("generation partially committed: valid=%v err=%v", valid, err)
	}
	if _, err := s.db.Exec("DROP TRIGGER reject_identity_revoke"); err != nil {
		t.Fatal(err)
	}
	password = "reset-password-1"
	if err := s.AdminUpdateUser(1, u.ID, AdminUserUpdate{Password: &password}, fixtureRequestProof(t, s, 1, "admin-password-1")); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAuthenticatedUserPassword(authenticated, "stale-password-1"); !errors.Is(err, ErrAuthenticationChanged) {
		t.Fatalf("stale password overwrite err=%v", err)
	}
}

func TestIdentityConcurrentLastAdminProtection(t *testing.T) {
	for _, mode := range []string{"demote", "delete"} {
		t.Run(mode, func(t *testing.T) {
			s := openUsersStore(t)
			if err := s.InitializeAdministrator("admin", "admin-password-1"); err != nil {
				t.Fatal(err)
			}
			other, err := s.AdminCreateUser(1, "second", "second-password-1", true, nil, fixtureRequestProof(t, s, 1, "admin-password-1"))
			if err != nil {
				t.Fatal(err)
			}
			ownerProof := fixtureRequestProof(t, s, 1, "admin-password-1")
			otherProof := fixtureRequestProof(t, s, other.ID, "second-password-1")
			no := false
			start := make(chan struct{})
			results := make(chan error, 2)
			var wg sync.WaitGroup
			for _, op := range []func() error{func() error { return s.AdminUpdateUser(1, 1, AdminUserUpdate{IsAdmin: &no}, ownerProof) }, func() error {
				if mode == "delete" {
					return s.AdminDeleteUser(other.ID, other.ID, otherProof)
				}
				return s.AdminUpdateUser(other.ID, other.ID, AdminUserUpdate{IsAdmin: &no}, otherProof)
			}} {
				wg.Add(1)
				go func(op func() error) { defer wg.Done(); <-start; results <- op() }(op)
			}
			close(start)
			wg.Wait()
			close(results)
			success, protected := 0, 0
			for err := range results {
				if err == nil {
					success++
				} else if errors.Is(err, ErrLastAdmin) {
					protected++
				} else {
					t.Fatal(err)
				}
			}
			var admins int
			if err := s.db.QueryRow("SELECT COUNT(*) FROM users WHERE is_admin=1").Scan(&admins); err != nil {
				t.Fatal(err)
			}
			if success != 1 || protected != 1 || admins != 1 {
				t.Fatalf("success=%d protected=%d admins=%d", success, protected, admins)
			}
		})
	}
}

func TestIdentityTokenGenerationAndLogoutIsolation(t *testing.T) {
	s := openUsersStore(t)
	u := identityUser(t, s)
	authenticated := authenticatedIdentity(t, s, u)
	key := seedLegacyAPIKey(t, s, u.ID, "keep-key")
	for _, token := range []string{"one", "two"} {
		if err := s.SaveAccessTokenForAuthenticatedUser(token, authenticated, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteAccessToken("one"); err != nil {
		t.Fatal(err)
	}
	if _, valid, err := s.ValidateAccessTokenUser("two", time.Now(), 0); err != nil || !valid {
		t.Fatalf("other session revoked valid=%v err=%v", valid, err)
	}
	if err := s.SaveAccessTokenForAuthenticatedUser("after-logout", authenticated, time.Time{}); err != nil {
		t.Fatal("logout changed account generation", err)
	}
	if _, err := s.db.Exec("UPDATE users SET auth_generation=auth_generation+1 WHERE id=?", u.ID); err != nil {
		t.Fatal(err)
	}
	if _, valid, err := s.ValidateAccessTokenUser("two", time.Now(), 0); err != nil || valid {
		t.Fatalf("stale generation valid=%v err=%v", valid, err)
	}
	if id, valid, err := s.APIKeyUser(key.Key); err != nil || !valid || id != u.ID {
		t.Fatalf("API key affected id=%d valid=%v err=%v", id, valid, err)
	}
}
