package main

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

func TestResolveUserID(t *testing.T) {
	t.Parallel()
	conn, err := db.Open(filepath.Join(t.TempDir(), "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ctx := context.Background()
	store := auth.NewStore(conn)
	u, err := store.CreateUser(ctx, "reader@example.com", "Reader", "password123", "member")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	for _, email := range []string{"reader@example.com", "  Reader@Example.COM "} {
		got, err := resolveUserID(ctx, store, email)
		if err != nil {
			t.Fatalf("resolveUserID(%q): %v", email, err)
		}
		if got != u.ID {
			t.Fatalf("resolveUserID(%q) = %q, want %q", email, got, u.ID)
		}
	}

	for _, email := range []string{"nobody@example.com", ""} {
		if _, err := resolveUserID(ctx, store, email); err == nil || err.Error() != fmt.Sprintf("user %q not found", email) {
			t.Fatalf("resolveUserID(%q) error = %v, want not found", email, err)
		}
	}

	if err := conn.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	if _, err := resolveUserID(ctx, store, "reader@example.com"); err == nil {
		t.Fatal("expected ListUsers failure on closed db to return an error")
	}
}
