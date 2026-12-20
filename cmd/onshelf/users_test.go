package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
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
		gotUser, err := resolveUser(ctx, store, email)
		got := gotUser.ID
		if err != nil {
			t.Fatalf("resolveUser(%q): %v", email, err)
		}
		if got != u.ID {
			t.Fatalf("resolveUser(%q) = %q, want %q", email, got, u.ID)
		}
	}

	for _, email := range []string{"nobody@example.com", ""} {
		if _, err := resolveUser(ctx, store, email); err == nil || err.Error() != fmt.Sprintf("user %q not found", email) {
			t.Fatalf("resolveUser(%q) error = %v, want not found", email, err)
		}
	}

	if err := conn.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	if _, err := resolveUser(ctx, store, "reader@example.com"); err == nil {
		t.Fatal("expected ListUsers failure on closed db to return an error")
	}
}

func TestSetUserPassword(t *testing.T) {
	t.Parallel()
	conn, err := db.Open(filepath.Join(t.TempDir(), "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx := context.Background()
	store := auth.NewStore(conn)
	u, err := store.CreateUser(ctx, "reader@example.com", "Reader", "old password", "member")
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := store.CreateSession(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if err := setUserPassword(ctx, store, []string{"--email", "missing@example.com"}, strings.NewReader("new password"), &stderr); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing user: %v", err)
	}
	password := " new password "
	if err := setUserPassword(ctx, store, []string{"--email", "Reader@EXAMPLE.COM"}, strings.NewReader(password+"\r\nignored"), &stderr); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stderr.String(), password) || !strings.Contains(stderr.String(), "all sessions revoked") {
		t.Fatal("unexpected confirmation")
	}
	if _, err := store.AuthenticatePassword(ctx, u.Email, password); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AuthenticateSession(ctx, token); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("old session: %v", err)
	}
}
