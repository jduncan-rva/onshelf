package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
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

func wantSSONotPermitted(t *testing.T, store *Store, name string, id SSOIdentity, policy SSOPolicy) {
	t.Helper()
	if _, err := store.ResolveSSOIdentity(context.Background(), id, policy); !errors.Is(err, ErrSSONotPermitted) {
		t.Fatalf("%s: got %v, want ErrSSONotPermitted", name, err)
	}
}

func TestResolveSSOIdentityRequiresSetupAndPolicy(t *testing.T) {
	t.Parallel()
	// Before the initial local admin exists nothing can be provisioned.
	empty, emptyConn := newSSOTestStore(t)
	wantSSONotPermitted(t, empty, "pre-setup", ssoReader, ssoAllowAll)
	if countRows(t, emptyConn, "users") != 0 {
		t.Fatal("pre-setup resolve created a user")
	}

	// Zero policy and single-permission policies reject what they do not cover.
	store, conn, _, _ := newSSOHousehold(t)
	wantSSONotPermitted(t, store, "provision with zero policy", ssoReader, SSOPolicy{})
	wantSSONotPermitted(t, store, "link with zero policy", ssoAsMember, SSOPolicy{})
	wantSSONotPermitted(t, store, "provision with linking only", ssoReader, SSOPolicy{AllowEmailLinking: true})
	wantSSONotPermitted(t, store, "link with provisioning only", ssoAsMember, SSOPolicy{AllowProvisioning: true, TrustAdminRole: true})
	wantSSONotPermitted(t, store, "admin trust alone", ssoReader, SSOPolicy{TrustAdminRole: true})
	if countRows(t, conn, "users") != 2 || countRows(t, conn, "sso_identities") != 0 {
		t.Fatal("rejected resolves changed users or identities")
	}
}

func TestResolveSSOIdentityLinksExistingAccountOnce(t *testing.T) {
	t.Parallel()
	store, conn, _, member := newSSOHousehold(t)
	ctx := context.Background()

	// Linking keeps the local account exactly as it was; the provider role
	// and name never overwrite it, and the password still works.
	linked, err := store.ResolveSSOIdentity(ctx, ssoAsMember, SSOPolicy{AllowEmailLinking: true})
	if err != nil || *linked != *member {
		t.Fatalf("link = %+v (err=%v), want %+v", linked, err, member)
	}
	if u, _, _, err := store.LoginPassword(ctx, "member@example.test", "password456"); err != nil || *u != *member {
		t.Fatalf("password login after linking: %+v %v", u, err)
	}

	// A second identity cannot link to an account that is already linked.
	rival := SSOIdentity{Provider: "idp", Subject: "rival", Email: "member@example.test", DisplayName: "Rival"}
	wantSSONotPermitted(t, store, "conflicting link", rival, ssoAllowAll)
	if countRows(t, conn, "users") != 2 || countRows(t, conn, "sso_identities") != 1 {
		t.Fatal("conflicting link changed users or identities")
	}
}

// Group mapping flows into provisioning only with the trust opt-in; when
// untrusted, malformed or oversized groups are ignored and never confer admin.
func TestSSOProvisioningMapsProviderGroups(t *testing.T) {
	t.Parallel()
	store, _, _, _ := newSSOHousehold(t)
	ctx := context.Background()
	for i, tc := range []struct {
		claim       string
		wantTrusted string
	}{
		{`["admin","family"]`, "admin"},
		{`["family","readers"]`, "member"},
		{"", "member"},
		{"null", "member"},
		{`"not-a-list"`, ""},
		{`["admin","` + strings.Repeat("g", ssoMaxClaimLength+1) + `"]`, ""},
	} {
		for _, trust := range []bool{false, true} {
			sub := fmt.Sprintf("role-%d-%t", i, trust)
			c := ssoClaims{Subject: sub, Email: sub + "@example.test", EmailVerified: true, Name: "R", Groups: json.RawMessage(tc.claim)}
			id, err := c.identity("idp", defaultAdminGroup, trust)
			if trust && tc.wantTrusted == "" {
				if !errors.Is(err, ErrSSOInvalidIdentity) {
					t.Fatalf("groups %q trust=true: got %+v %v, want ErrSSOInvalidIdentity", tc.claim, id, err)
				}
				continue
			}
			if err != nil {
				t.Fatalf("groups %q trust=%t: identity: %v", tc.claim, trust, err)
			}
			u, err := store.ResolveSSOIdentity(ctx, id, SSOPolicy{AllowProvisioning: true, TrustAdminRole: trust})
			want := "member"
			if trust {
				want = tc.wantTrusted
			}
			if err != nil || u.Role != want {
				t.Fatalf("groups %q trust=%t: %+v %v, want %s", tc.claim, trust, u, err, want)
			}
		}
	}
}

func TestResolveSSOIdentityProvisionsAndKeepsMapping(t *testing.T) {
	t.Parallel()
	store, _, admin, _ := newSSOHousehold(t)
	ctx := context.Background()

	// Omitted role is a member; a provider admin role needs the trust opt-in.
	plain := SSOIdentity{Provider: "idp", Subject: "plain", Email: "plain@example.test", DisplayName: "Plain"}
	if u, err := store.ResolveSSOIdentity(ctx, plain, ssoAllowAll); err != nil || u.Role != "member" {
		t.Fatalf("provision without role: %+v %v", u, err)
	}
	untrusted := SSOIdentity{Provider: "idp", Subject: "untrusted", Email: "untrusted@example.test", DisplayName: "U", Role: "admin"}
	if u, err := store.ResolveSSOIdentity(ctx, untrusted, SSOPolicy{AllowProvisioning: true}); err != nil || u.Role != "member" {
		t.Fatalf("provision with untrusted admin role: %+v %v", u, err)
	}
	created, err := store.ResolveSSOIdentity(ctx, ssoReader, ssoAllowAll)
	want := User{Email: "reader@example.test", DisplayName: "Reader", Role: "admin"}
	if err != nil {
		t.Fatalf("provision with trusted admin role: %v", err)
	}
	if want.ID, want.CreatedAt = created.ID, created.CreatedAt; *created != want {
		t.Fatalf("provisioned %+v, want %+v", created, want)
	}
	if _, _, _, err := store.LoginPassword(ctx, "reader@example.test", ""); !errors.Is(err, ErrInvalidCreds) {
		t.Fatalf("sso-only user accepted an empty password: %v", err)
	}

	// A mapped subject resolves first under any policy. Changing its email
	// to another account's address neither moves nor relinks it.
	moved := ssoReader
	moved.Email, moved.Role = "admin@example.test", "member"
	again, err := store.ResolveSSOIdentity(ctx, moved, SSOPolicy{})
	if err != nil || *again != *created {
		t.Fatalf("repeat login = %+v (err=%v), want %+v", again, err, created)
	}
	// The same subject under another provider namespace is a different identity.
	other := ssoReader
	other.Provider = "other-idp"
	wantSSONotPermitted(t, store, "cross-namespace subject", other, SSOPolicy{AllowEmailLinking: true})
	if got, _, _, err := store.LoginPassword(ctx, "admin@example.test", "password123"); err != nil || *got != *admin {
		t.Fatalf("admin changed: %+v %v", got, err)
	}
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

func TestResolveSSOIdentityRollsBackOnIdentityInsertFailure(t *testing.T) {
	t.Parallel()
	store, conn, _, _ := newSSOHousehold(t)
	ctx := context.Background()

	const trigger = `CREATE TRIGGER fail_sso_identity_insert
		BEFORE INSERT ON sso_identities
		BEGIN
			SELECT RAISE(ABORT, 'sso identity insert failed');
		END`
	if _, err := conn.Exec(trigger); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	if _, err := store.ResolveSSOIdentity(ctx, ssoReader, SSOPolicy{AllowProvisioning: true}); err == nil {
		t.Fatal("expected error when sso_identities insert fails, got nil")
	} else if errors.Is(err, ErrSSONotPermitted) {
		t.Fatalf("got ErrSSONotPermitted, want persistence error: %v", err)
	}
	if users, identities := countRows(t, conn, "users"), countRows(t, conn, "sso_identities"); users != 2 || identities != 0 {
		t.Fatalf("after failed insert: users=%d identities=%d, want 2 and 0", users, identities)
	}

	if _, err := conn.Exec(`DROP TRIGGER fail_sso_identity_insert`); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}

	u, err := store.ResolveSSOIdentity(ctx, ssoReader, SSOPolicy{AllowProvisioning: true})
	if err != nil {
		t.Fatalf("resolve after dropping trigger: %v", err)
	}
	if u.Email != ssoReader.Email || u.DisplayName != ssoReader.DisplayName || u.Role != "member" {
		t.Fatalf("provisioned user = %+v, want email=%q name=%q role=member", u, ssoReader.Email, ssoReader.DisplayName)
	}
	if users, identities := countRows(t, conn, "users"), countRows(t, conn, "sso_identities"); users != 3 || identities != 1 {
		t.Fatalf("after retry: users=%d identities=%d, want 3 and 1", users, identities)
	}
}

func TestSSOLocalPassword(t *testing.T) {
	t.Parallel()
	store, _, admin, _ := newSSOHousehold(t)
	ctx := context.Background()
	u, err := store.ResolveSSOIdentity(ctx, ssoReader, ssoAllowAll)
	if err != nil || u.HasPassword || !admin.HasPassword {
		t.Fatalf("provision: %v %v", u, err)
	}
	if err := store.ChangePassword(ctx, u.ID, "", "new password", ""); err != nil {
		t.Fatal(err)
	}
	if err := store.ChangePassword(ctx, u.ID, "", "another password", ""); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("second change: %v", err)
	}
	linked, err := store.ResolveSSOIdentity(ctx, ssoReader, SSOPolicy{})
	if err != nil || linked.ID != u.ID || !linked.HasPassword {
		t.Fatalf("linked: %v %v", linked, err)
	}
	users, err := store.ListUsers(ctx)
	if err != nil || len(users) != 3 {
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
	if u, _, _, err := store.LoginPassword(ctx, member.Email, "password456"); err != nil || *u != *member {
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
