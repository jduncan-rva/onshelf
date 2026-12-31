package auth

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/db"
)

func newSSOTestStore(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	conn, err := db.Open(filepath.Join(t.TempDir(), "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return NewStore(conn), conn
}

func countRows(t *testing.T, conn *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := conn.QueryRow(`SELECT COUNT(1) FROM ` + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

var (
	ssoAllowAll = SSOPolicy{AllowEmailLinking: true, AllowProvisioning: true, TrustAdminRole: true}
	ssoReader   = SSOIdentity{Provider: "idp", Subject: "reader", Email: "reader@example.test", DisplayName: "Reader", Role: "admin"}
	// ssoAsMember carries the verified email of the fixture's local member.
	ssoAsMember = SSOIdentity{Provider: "idp", Subject: "member-sub", Email: "member@example.test", DisplayName: "Changed", Role: "admin"}
)

// newSSOHousehold returns a store with a local admin and a local member.
func newSSOHousehold(t *testing.T) (store *Store, conn *sql.DB, admin, member *User) {
	t.Helper()
	store, conn = newSSOTestStore(t)
	admin, err := store.SetupAdmin(context.Background(), "admin@example.test", "Admin", "password123")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	member, err = store.CreateUser(context.Background(), "member@example.test", "Member", "password456", "member")
	if err != nil {
		t.Fatalf("create member: %v", err)
	}
	return store, conn, admin, member
}

func TestSSOIdentitiesMigrationConstraints(t *testing.T) {
	t.Parallel()
	store, conn := newSSOTestStore(t)
	ctx := context.Background()
	a, err := store.SetupAdmin(ctx, "a@example.test", "A", "password123")
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	b, err := store.CreateUser(ctx, "b@example.test", "B", "password123", "member")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	insert := func(provider, subject, userID string) error {
		_, err := conn.Exec(`INSERT INTO sso_identities (provider, subject, user_id, created_at) VALUES (?, ?, ?, 1)`, provider, subject, userID)
		return err
	}
	if err := insert("idp", "sub", a.ID); err != nil {
		t.Fatalf("insert identity: %v", err)
	}
	if err := insert("idp", "sub", b.ID); err == nil {
		t.Fatal("duplicate provider+subject accepted")
	}
	if err := insert("idp", "sub-2", a.ID); err == nil {
		t.Fatal("second identity for one user accepted")
	}
	if err := insert("idp", "sub-3", "no-such-user"); err == nil {
		t.Fatal("identity for a missing user accepted")
	}
	if err := insert("idp-2", "sub", b.ID); err != nil {
		t.Fatalf("same subject in another namespace: %v", err)
	}
	if _, err := conn.Exec(`DELETE FROM users WHERE id = ?`, a.ID); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	if got := countRows(t, conn, "sso_identities"); got != 1 {
		t.Fatalf("identities after user delete = %d, want 1", got)
	}
}

func TestSSOLocalPassword(t *testing.T) {
	t.Parallel()
	store, conn, admin, member := newSSOHousehold(t)
	ctx := context.Background()
	if _, err := conn.ExecContext(ctx, `UPDATE users SET password_hash = '' WHERE id = ?`, member.ID); err != nil {
		t.Fatalf("clear password hash: %v", err)
	}
	u, err := store.LinkSSOIdentity(ctx, ssoAsMember, member.ID, SSOPolicy{AllowEmailLinking: true})
	if err != nil || u.ID != member.ID || u.HasPassword || !admin.HasPassword {
		t.Fatalf("link passwordless user: %+v %v", u, err)
	}
	if err := store.ChangePassword(ctx, u.ID, "", "new password", ""); err != nil {
		t.Fatal(err)
	}
	if err := store.ChangePassword(ctx, u.ID, "", "another password", ""); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("second change: %v", err)
	}
	linked, err := store.LinkedSSOUser(ctx, ssoAsMember.Provider, ssoAsMember.Subject)
	if err != nil || linked == nil || linked.ID != u.ID || !linked.HasPassword {
		t.Fatalf("linked: %+v %v", linked, err)
	}
	users, err := store.ListUsers(ctx)
	if err != nil || len(users) != 2 {
		t.Fatalf("list: %v %v", users, err)
	}
	for _, user := range users {
		if !user.HasPassword {
			t.Fatalf("missing has_password for %s", user.Email)
		}
	}
}

func TestSSOIdentityLinkPreservesAccount(t *testing.T) {
	t.Parallel()
	store, conn, admin, member := newSSOHousehold(t)
	ctx := context.Background()

	// Linking requires AllowEmailLinking and an exact matching user ID + normalized email.
	if _, err := store.LinkSSOIdentity(ctx, ssoAsMember, member.ID, SSOPolicy{AllowProvisioning: true, TrustAdminRole: true}); !errors.Is(err, ErrSSONotPermitted) {
		t.Fatalf("linking disabled: got %v, want ErrSSONotPermitted", err)
	}
	if _, err := store.LinkSSOIdentity(ctx, ssoReader, member.ID, ssoAllowAll); !errors.Is(err, ErrSSONotPermitted) {
		t.Fatalf("email mismatch: got %v, want ErrSSONotPermitted", err)
	}
	if _, err := store.LinkSSOIdentity(ctx, ssoAsMember, admin.ID, ssoAllowAll); !errors.Is(err, ErrSSONotPermitted) {
		t.Fatalf("user id mismatch: got %v, want ErrSSONotPermitted", err)
	}
	if countRows(t, conn, "users") != 2 || countRows(t, conn, "sso_identities") != 0 {
		t.Fatal("rejected links mutated users or sso_identities")
	}

	// Normalized email links once and preserves exact account, password, and role.
	padded := ssoAsMember
	padded.Email = "  Member@Example.Test  "
	linked, err := store.LinkSSOIdentity(ctx, padded, member.ID, ssoAllowAll)
	if err != nil || *linked != *member {
		t.Fatalf("link existing = %+v (err=%v), want %+v", linked, err, member)
	}
	if got, err := store.LinkedSSOUser(ctx, padded.Provider, padded.Subject); err != nil || got == nil || *got != *member {
		t.Fatalf("linked user = %+v (err=%v), want %+v", got, err, member)
	}
	if got, err := store.LinkedSSOUser(ctx, "", padded.Subject); err != nil || got != nil {
		t.Fatalf("blank provider lookup = %+v (err=%v), want nil", got, err)
	}
	if u, _, _, err := store.LoginPasswordForUser(ctx, member.ID, member.Email, "password456"); err != nil || *u != *member {
		t.Fatalf("password after link = %+v (err=%v)", u, err)
	}
}

func TestSSOIdentityLinkConflictsAndAdoption(t *testing.T) {
	t.Parallel()
	store, conn, admin, member := newSSOHousehold(t)
	ctx := context.Background()

	if _, err := store.LinkSSOIdentity(ctx, ssoAsMember, member.ID, ssoAllowAll); err != nil {
		t.Fatalf("initial link: %v", err)
	}
	// Retrying the exact identity for the same user and verified email adopts
	// the existing link (interrupted first link recovery) without a new row.
	if got, err := store.LinkSSOIdentity(ctx, ssoAsMember, member.ID, ssoAllowAll); err != nil || *got != *member {
		t.Fatalf("adopt exact link = %+v (err=%v), want %+v", got, err, member)
	}
	if countRows(t, conn, "sso_identities") != 1 {
		t.Fatal("adoption inserted a second link")
	}
	// Adoption still requires linking policy and the verified email to match.
	if _, err := store.LinkSSOIdentity(ctx, ssoAsMember, member.ID, SSOPolicy{AllowProvisioning: true}); !errors.Is(err, ErrSSONotPermitted) {
		t.Fatalf("adopt without linking policy: got %v, want ErrSSONotPermitted", err)
	}
	staleEmail := ssoAsMember
	staleEmail.Email = "renamed@example.test"
	if _, err := store.LinkSSOIdentity(ctx, staleEmail, member.ID, ssoAllowAll); !errors.Is(err, ErrSSONotPermitted) {
		t.Fatalf("adopt with mismatched email: got %v, want ErrSSONotPermitted", err)
	}
	// Conflicting subject for the same user and the same subject for another user both fail.
	rival := SSOIdentity{Provider: "idp", Subject: "rival-sub", Email: member.Email, DisplayName: "Rival"}
	if _, err := store.LinkSSOIdentity(ctx, rival, member.ID, ssoAllowAll); !errors.Is(err, ErrSSONotPermitted) {
		t.Fatalf("rival subject: got %v, want ErrSSONotPermitted", err)
	}
	sameSubOtherEmail := SSOIdentity{Provider: ssoAsMember.Provider, Subject: ssoAsMember.Subject, Email: admin.Email, DisplayName: "Admin"}
	if _, err := store.LinkSSOIdentity(ctx, sameSubOtherEmail, admin.ID, ssoAllowAll); !errors.Is(err, ErrSSONotPermitted) {
		t.Fatalf("reused subject: got %v, want ErrSSONotPermitted", err)
	}
	if got, err := store.LinkedSSOUser(ctx, ssoAsMember.Provider, ssoAsMember.Subject); err != nil || got == nil || got.ID != member.ID || countRows(t, conn, "sso_identities") != 1 {
		t.Fatalf("rejected links changed state: %+v (err=%v)", got, err)
	}
}
