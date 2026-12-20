package auth

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/db"
)

func TestSetupAuthSessionsAndAPIKeys(t *testing.T) {
	t.Parallel()
	conn, err := db.Open(filepath.Join(t.TempDir(), "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	store := NewStore(conn)
	now := time.Unix(1700000000, 0)
	store.now = func() time.Time { return now }
	ctx := context.Background()

	n, err := store.UserCount(ctx)
	if err != nil || n != 0 {
		t.Fatalf("expected 0 users, got %d (err=%v)", n, err)
	}

	admin, err := store.SetupAdmin(ctx, "Jamie@Example.com", "Jamie", "correct horse battery")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	if admin.Role != "admin" || admin.Email != "jamie@example.com" {
		t.Fatalf("unexpected admin: %+v", admin)
	}
	if _, err := store.SetupAdmin(ctx, "other@example.com", "Other", "another password"); !errors.Is(err, ErrAlreadySetUp) {
		t.Fatalf("expected ErrAlreadySetUp, got %v", err)
	}

	if _, err := store.AuthenticatePassword(ctx, "jamie@example.com", "wrong"); !errors.Is(err, ErrInvalidCreds) {
		t.Fatalf("expected ErrInvalidCreds, got %v", err)
	}
	u, err := store.AuthenticatePassword(ctx, "JAMIE@EXAMPLE.COM", "correct horse battery")
	if err != nil || u.ID != admin.ID {
		t.Fatalf("auth password failed: user=%v err=%v", u, err)
	}

	tok, expiry, err := store.CreateSession(ctx, admin.ID)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	su, err := store.AuthenticateSession(ctx, tok)
	if err != nil || su.ID != admin.ID {
		t.Fatalf("auth session failed: user=%v err=%v", su, err)
	}
	su, exp, err := store.AuthenticateSessionWithExpiry(ctx, tok)
	if err != nil || su.ID != admin.ID || exp != expiry.UnixMilli() {
		t.Fatalf("auth session expiry failed: user=%v expiry=%d err=%v", su, exp, err)
	}
	now = now.Add(31 * 24 * time.Hour)
	if _, err := store.AuthenticateSession(ctx, tok); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected expired session ErrUnauthorized, got %v", err)
	}

	key, raw, err := store.CreateAPIKey(ctx, admin.ID, "Sadie")
	if err != nil {
		t.Fatalf("create api key: %v", err)
	}
	ku, err := store.AuthenticateAPIKey(ctx, raw)
	if err != nil || ku.ID != admin.ID {
		t.Fatalf("auth api key failed: user=%v err=%v", ku, err)
	}
	keys, err := store.ListAPIKeys(ctx, admin.ID)
	if err != nil || len(keys) != 1 || keys[0].LastUsedAt == nil {
		t.Fatalf("expected 1 api key with last_used_at, got %+v err=%v", keys, err)
	}
	if err := store.DeleteAPIKey(ctx, admin.ID, key.ID); err != nil {
		t.Fatalf("delete api key: %v", err)
	}
	if _, err := store.AuthenticateAPIKey(ctx, raw); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected revoked key ErrUnauthorized, got %v", err)
	}
}
