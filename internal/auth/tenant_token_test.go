package auth

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/db"
)

func TestTenantTokenRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, err := db.Open(filepath.Join(t.TempDir(), "family.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	family := db.NewID()
	store, err := NewFamilyStore(conn, family)
	if err != nil {
		t.Fatal(err)
	}
	// Share the DB so rejections must come from the token scope, not a missing row.
	other, err := NewFamilyStore(conn, db.NewID())
	if err != nil {
		t.Fatal(err)
	}
	legacy := NewStore(conn)
	const email, password = "alex@example.com", "correct horse battery"
	admin, err := store.SetupAdmin(ctx, email, "Alex", password)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := store.LoginPasswordForUser(ctx, db.NewID(), email, password); !errors.Is(err, ErrInvalidCreds) {
		t.Fatalf("login with wrong routed user ID: %v", err)
	}
	if _, _, _, err := store.LoginPasswordForUser(ctx, "", email, password); !errors.Is(err, ErrInvalidCreds) {
		t.Fatalf("login with missing routed user ID: %v", err)
	}
	u, session, expires, err := store.LoginPasswordForUser(ctx, admin.ID, " ALEX@EXAMPLE.COM ", password)
	if err != nil || u.ID != admin.ID {
		t.Fatalf("routed login: user=%+v err=%v", u, err)
	}
	if id, ok := SessionFamilyID(session); !ok || id != family {
		t.Fatalf("session route: id=%q ok=%v", id, ok)
	}
	u, exp, err := store.AuthenticateSessionWithExpiry(ctx, session)
	if err != nil || u.ID != admin.ID || exp != expires.UnixMilli() {
		t.Fatalf("session auth: user=%+v exp=%v err=%v", u, exp, err)
	}
	key, raw, err := store.CreateAPIKey(ctx, admin.ID, "Reader")
	if err != nil {
		t.Fatal(err)
	}
	if id, ok := APIKeyFamilyID(raw); !ok || id != family {
		t.Fatalf("API key route: id=%q ok=%v", id, ok)
	}
	u, err = store.AuthenticateAPIKey(ctx, raw)
	if err != nil || u.ID != admin.ID {
		t.Fatalf("API key auth: user=%+v err=%v", u, err)
	}
	var sessionHash, keyHash string
	if err := conn.QueryRowContext(ctx, "SELECT token_hash FROM sessions WHERE user_id = ?", admin.ID).Scan(&sessionHash); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRowContext(ctx, "SELECT key_hash FROM api_keys WHERE id = ?", key.ID).Scan(&keyHash); err != nil {
		t.Fatal(err)
	}
	if sessionHash != hashToken(session) || keyHash != hashToken(raw) {
		t.Fatal("stored hashes must cover complete tokens")
	}

	unscopedSession, _, err := legacy.CreateSession(ctx, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, unscopedKey, err := legacy.CreateAPIKey(ctx, admin.ID, "Old")
	if err != nil {
		t.Fatal(err)
	}
	assertTenantTokenRejected(t, other, session, raw)
	assertTenantTokenRejected(t, store, unscopedSession, unscopedKey)

	revoked, _, err := store.CreateSession(ctx, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ChangePassword(ctx, admin.ID, password, "another good password", session); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AuthenticateSession(ctx, revoked); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("password change did not revoke other session: %v", err)
	}
	if err := other.DeleteSession(ctx, session); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AuthenticateSession(ctx, session); err != nil {
		t.Fatalf("calling session did not survive change and wrong-family logout: %v", err)
	}
	if err := store.DeleteSession(ctx, session); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AuthenticateSession(ctx, session); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("logout did not revoke session: %v", err)
	}
	if err := store.DeleteAPIKey(ctx, admin.ID, key.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AuthenticateAPIKey(ctx, raw); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("deleted API key authenticated: %v", err)
	}

	expired, expires, err := store.CreateSession(ctx, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	store.now = func() time.Time { return expires }
	if _, err := store.AuthenticateSession(ctx, expired); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expired session authenticated: %v", err)
	}
}

func assertTenantTokenRejected(t *testing.T, store *Store, session, key string) {
	t.Helper()
	if _, err := store.AuthenticateSession(t.Context(), session); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("out-of-scope session: %v", err)
	}
	if _, err := store.AuthenticateAPIKey(t.Context(), key); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("out-of-scope API key: %v", err)
	}
}

func TestTenantTokenGrammar(t *testing.T) {
	t.Parallel()
	const id = "0123456789abcdef0123456789abcdef"
	validSession := "f." + id + "." + strings.Repeat("A", 42)
	// An underscore belongs to the secret alphabet and isn't another separator.
	validKey := "onshelf_" + id + "_" + strings.Repeat("_", 32)
	for _, tc := range []struct {
		parse func(string) (string, bool)
		raw   string
		want  bool
	}{
		{SessionFamilyID, validSession + "A", true},
		{SessionFamilyID, validSession + "B", false}, // noncanonical trailing bits
		{SessionFamilyID, validSession + "=", false},
		{SessionFamilyID, validSession, false},
		{SessionFamilyID, strings.Replace(validSession, id, strings.ToUpper(id), 1) + "A", false},
		{APIKeyFamilyID, validKey, true},
		{APIKeyFamilyID, validKey[:len(validKey)-1] + "/", false},
		{APIKeyFamilyID, "onshelf_" + strings.Repeat("A", 32), false},
	} {
		got, ok := tc.parse(tc.raw)
		if ok != tc.want || (ok && got != id) {
			t.Errorf("parse %q: got (%q, %v), want valid=%v", tc.raw, got, ok, tc.want)
		}
	}
}
