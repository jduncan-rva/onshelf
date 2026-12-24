package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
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
	if err := setUserPassword(ctx, store, "missing@example.com", strings.NewReader("new password"), &stderr); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing user: %v", err)
	}
	password := " new password "
	if err := setUserPassword(ctx, store, "Reader@EXAMPLE.COM", strings.NewReader(password+"\r\nignored"), &stderr); err != nil {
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

func TestSetPasswordCLIValidation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bin := onshelfBinary(t)

	cases := []struct {
		name      string
		args      []string
		wantExit0 bool
		wantText  string
	}{
		{name: "long help", args: []string{"--help"}, wantExit0: true, wantText: "Usage of user set-password"},
		{name: "short help", args: []string{"-h"}, wantExit0: true, wantText: "Usage of user set-password"},
		{name: "unknown flag", args: []string{"--unknown"}, wantExit0: false, wantText: "flag provided but not defined"},
		{name: "missing flag value", args: []string{"--email"}, wantExit0: false, wantText: "flag needs an argument"},
		{name: "omitted email", args: nil, wantExit0: false, wantText: "usage: onshelf user set-password --email <email>"},
		{name: "empty email", args: []string{"--email", ""}, wantExit0: false, wantText: "usage: onshelf user set-password --email <email>"},
		{name: "whitespace email", args: []string{"--email", "   "}, wantExit0: false, wantText: "usage: onshelf user set-password --email <email>"},
		{name: "extra arg", args: []string{"--email", "reader@example.com", "extra"}, wantExit0: false, wantText: "usage: onshelf user set-password --email <email>"},
	}

	absentDir := filepath.Join(dir, "absent")
	existingDir := filepath.Join(dir, "existing")
	if err := os.MkdirAll(existingDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(existingDir, "onshelf.db")
	sentinel := []byte("not-a-sqlite-db-sentinel")
	if err := os.WriteFile(dbPath, sentinel, 0o600); err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}

	runCase := func(t *testing.T, dataDir string, tc struct {
		name      string
		args      []string
		wantExit0 bool
		wantText  string
	}) {
		t.Helper()
		cmdArgs := append([]string{"user", "set-password"}, tc.args...)
		cmd := exec.Command(bin, cmdArgs...)
		cmd.Env = append(os.Environ(), "ONSHELF_DATA_DIR="+dataDir)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		if tc.wantExit0 && err != nil {
			t.Fatalf("%s: expected exit 0, got %v (stderr=%q)", tc.name, err, stderr.String())
		}
		if !tc.wantExit0 && err == nil {
			t.Fatalf("%s: expected nonzero exit, got 0 (stderr=%q)", tc.name, stderr.String())
		}
		combined := stdout.String() + stderr.String()
		if !strings.Contains(stderr.String(), tc.wantText) {
			t.Fatalf("%s: stderr %q missing %q", tc.name, stderr.String(), tc.wantText)
		}
		if strings.Contains(combined, "help requested") {
			t.Fatalf("%s: unexpected help-requested output: %q", tc.name, combined)
		}
	}

	for _, tc := range cases {
		runCase(t, absentDir, tc)
		if _, err := os.Stat(absentDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: expected absent data dir %s not to be created, stat err=%v", tc.name, absentDir, err)
		}
	}

	for _, tc := range cases {
		runCase(t, existingDir, tc)
		afterInfo, err := os.Stat(dbPath)
		if err != nil {
			t.Fatalf("%s: stat existing db: %v", tc.name, err)
		}
		afterBytes, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatalf("%s: read existing db: %v", tc.name, err)
		}
		if !bytes.Equal(afterBytes, sentinel) || !afterInfo.ModTime().Equal(beforeInfo.ModTime()) {
			t.Fatalf("%s: existing db was modified", tc.name)
		}
		for _, suffix := range []string{"-wal", "-shm"} {
			if _, err := os.Stat(dbPath + suffix); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s: unexpected sidecar %s created (err=%v)", tc.name, dbPath+suffix, err)
			}
		}
	}
}

func TestCreateUserPasswordSources(t *testing.T) {
	t.Parallel()
	conn, err := db.Open(filepath.Join(t.TempDir(), "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	store := auth.NewStore(conn)
	ctx := context.Background()

	var stderr bytes.Buffer
	if _, err := createUser(ctx, store, "a@example.com", "A", "", false, "member", strings.NewReader("stdin-pass-1\n"), &stderr); err != nil {
		t.Fatalf("stdin create: %v", err)
	}
	if strings.Contains(stderr.String(), "deprecated") {
		t.Fatalf("unexpected warning: %q", stderr.String())
	}
	if _, err := store.AuthenticatePassword(ctx, "a@example.com", "stdin-pass-1"); err != nil {
		t.Fatalf("login with stdin password: %v", err)
	}

	stderr.Reset()
	if _, err := createUser(ctx, store, "b@example.com", "B", "flag-pass-1", true, "member", strings.NewReader(""), &stderr); err != nil {
		t.Fatalf("flag create: %v", err)
	}
	if !strings.Contains(stderr.String(), "--password is deprecated") {
		t.Fatalf("missing deprecation warning: %q", stderr.String())
	}
}
