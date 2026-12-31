package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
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
	if _, _, _, err := store.LoginPasswordForUser(ctx, u.ID, u.Email, password); err != nil {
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
		{name: "omitted email", args: nil, wantExit0: false, wantText: "usage: onshelf user set-password [--family <id>] --email <email>"},
		{name: "empty email", args: []string{"--email", ""}, wantExit0: false, wantText: "usage: onshelf user set-password [--family <id>] --email <email>"},
		{name: "whitespace email", args: []string{"--email", "   "}, wantExit0: false, wantText: "usage: onshelf user set-password [--family <id>] --email <email>"},
		{name: "extra arg", args: []string{"--email", "reader@example.com", "extra"}, wantExit0: false, wantText: "usage: onshelf user set-password [--family <id>] --email <email>"},
	}

	absentDir := filepath.Join(dir, "absent")
	existingDir := filepath.Join(dir, "existing")
	if err := os.MkdirAll(existingDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(existingDir, "control.db")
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
	dir, ids := newOfflineFixture(t, 1)
	ctx := context.Background()
	h, err := openOfflineFamilyDB(ctx, dir, &ids[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	store, err := auth.NewFamilyStore(h.DB, ids[0])
	if err != nil {
		t.Fatal(err)
	}

	var stderr bytes.Buffer
	a, err := createFamilyUser(ctx, h.Families.Control, h.DB, ids[0], createUserOptions{
		Email: "a@example.com", Name: "A", Role: "member",
	}, strings.NewReader("stdin-pass-1\n"), &stderr)
	if err != nil {
		t.Fatalf("stdin create: %v", err)
	}
	if strings.Contains(stderr.String(), "deprecated") {
		t.Fatalf("unexpected warning: %q", stderr.String())
	}
	if _, _, _, err := store.LoginPasswordForUser(ctx, a.ID, "a@example.com", "stdin-pass-1"); err != nil {
		t.Fatalf("login with stdin password: %v", err)
	}
	if route, err := h.Families.Control.LookupEmail(ctx, "a@example.com"); err != nil || route != (db.ControlRoute{FamilyID: ids[0], UserID: a.ID}) {
		t.Fatalf("a route = %+v, %v", route, err)
	}

	stderr.Reset()
	b, err := createFamilyUser(ctx, h.Families.Control, h.DB, ids[0], createUserOptions{
		Email: "b@example.com", Name: "B", Password: "flag-pass-1", PasswordFlagSet: true, Role: "member",
	}, strings.NewReader(""), &stderr)
	if err != nil {
		t.Fatalf("flag create: %v", err)
	}
	if !strings.Contains(stderr.String(), "--password is deprecated") {
		t.Fatalf("missing deprecation warning: %q", stderr.String())
	}
	if route, err := h.Families.Control.LookupEmail(ctx, "b@example.com"); err != nil || route != (db.ControlRoute{FamilyID: ids[0], UserID: b.ID}) {
		t.Fatalf("b route = %+v, %v", route, err)
	}
}

func execSQLite(t *testing.T, path, query string) {
	t.Helper()
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Exec(query); err != nil {
		t.Fatal(err)
	}
}

func runCLICmd(bin, dataDir, stdin string, extraEnv []string, args ...string) (string, string, error) {
	cmd := exec.Command(bin, args...)
	env := cliEnv("ONSHELF_DATA_DIR=" + dataDir)
	env = append(env, extraEnv...)
	cmd.Env = env
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func countFamilyUsers(t *testing.T, dataDir, familyID string) int {
	t.Helper()
	conn, err := db.Open(filepath.Join(dataDir, "families", familyID, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	n, err := auth.NewStore(conn).UserCount(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func countControlAdmins(t *testing.T, controlPath, familyID string) int {
	t.Helper()
	conn, err := sql.Open("sqlite", controlPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM instance_admins WHERE family_id = ?`, familyID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOfflineCheckAndUser(t *testing.T) {
	t.Parallel()
	bin := onshelfBinary(t)

	t.Run("cross-family uniqueness and instance-admin gate bypass", func(t *testing.T) {
		t.Parallel()
		testOfflineUserUniquenessAndGrant(t, bin)
	})

	t.Run("selected-family isolation for set-password and check", func(t *testing.T) {
		t.Parallel()
		testOfflineFamilyIsolation(t, bin)
	})

	t.Run("injected publication failure and existing-account preservation", func(t *testing.T) {
		t.Parallel()
		testOfflineUserPublicationFailure(t, bin)
	})

	t.Run("check uses control openwarnings state and rejects legacy root db", func(t *testing.T) {
		t.Parallel()
		testOfflineCheckOpenWarningsAndNoLegacyFallback(t, bin)
	})
}

func testOfflineUserUniquenessAndGrant(t *testing.T, bin string) {
	dir, ids := newOfflineFixture(t, 2)
	famA, famB := ids[0], ids[1]
	gateOff := []string{"ONSHELF_ALLOW_INSTANCE_ADMIN_ROLES=0"}

	// Multiple families require --family; explicit empty is also rejected.
	for _, args := range [][]string{
		{"user", "create", "--email", "a@example.test", "--name", "A"},
		{"user", "create", "--family", "", "--email", "a@example.test", "--name", "A"},
	} {
		if _, _, err := runCLICmd(bin, dir, "password123\n", gateOff, args...); err == nil {
			t.Fatalf("expected family selection error for %v", args)
		}
	}

	// Family role semantics stay unchanged; instance_admin is not a family role.
	if _, _, err := runCLICmd(bin, dir, "password123\n", gateOff,
		"user", "create", "--family", famA, "--email", "bad@example.test", "--name", "Bad", "--role", "instance_admin"); err == nil {
		t.Fatal("expected invalid role error for --role instance_admin")
	}

	// Family admin without --instance-admin receives no instance-admin grant.
	out, stderr, err := runCLICmd(bin, dir, "password123\n", gateOff,
		"user", "create", "--family", famA, "--email", " Alice@Example.Test ", "--name", "Alice", "--role", "admin")
	if err != nil {
		t.Fatalf("create family admin: %v\nstderr=%s", err, stderr)
	}
	var alice auth.User
	if err := json.Unmarshal([]byte(out), &alice); err != nil {
		t.Fatalf("decode alice: %v (%s)", err, out)
	}

	// Member with --instance-admin receives the control.db grant even when gate is 0.
	out, stderr, err = runCLICmd(bin, dir, "password123\n", gateOff,
		"user", "create", "--family", famA, "--email", "ops@example.test", "--name", "Ops", "--role", "member", "--instance-admin")
	if err != nil {
		t.Fatalf("create instance admin member: %v\nstderr=%s", err, stderr)
	}
	var ops auth.User
	if err := json.Unmarshal([]byte(out), &ops); err != nil {
		t.Fatalf("decode ops: %v (%s)", err, out)
	}
	if ops.Role != "member" {
		t.Fatalf("ops role = %q, want member", ops.Role)
	}

	// Case-insensitive cross-family conflict must fail with no stray user or grant in famB.
	if _, _, err := runCLICmd(bin, dir, "password123\n", gateOff,
		"user", "create", "--family", famB, "--email", "ALICE@example.test", "--name", "Alice Clone", "--instance-admin"); err == nil {
		t.Fatal("cross-family duplicate email unexpectedly succeeded")
	}
	if n := countFamilyUsers(t, dir, famB); n != 0 {
		t.Fatalf("famB has %d stray users after cross-family rejection", n)
	}

	ctx := context.Background()
	control, err := db.OpenControl(filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = control.Close() }()
	if route, err := control.LookupEmail(ctx, "alice@example.test"); err != nil || route != (db.ControlRoute{FamilyID: famA, UserID: alice.ID}) {
		t.Fatalf("alice route = %+v, %v", route, err)
	}
	if ok, err := control.IsInstanceAdmin(ctx, famA, alice.ID); err != nil || ok {
		t.Fatalf("alice instance admin = %v, %v; want false", ok, err)
	}
	if route, err := control.LookupEmail(ctx, "ops@example.test"); err != nil || route != (db.ControlRoute{FamilyID: famA, UserID: ops.ID}) {
		t.Fatalf("ops route = %+v, %v", route, err)
	}
	if ok, err := control.IsInstanceAdmin(ctx, famA, ops.ID); err != nil || !ok {
		t.Fatalf("ops instance admin = %v, %v; want true", ok, err)
	}
	if n := countControlAdmins(t, filepath.Join(dir, "control.db"), famB); n != 0 {
		t.Fatalf("famB has %d unexpected instance_admins rows", n)
	}
}

func testOfflineFamilyIsolation(t *testing.T, bin string) {
	dir, ids := newOfflineFixture(t, 2)
	famA, famB := ids[0], ids[1]
	ctx := context.Background()

	seedUserAndBook := func(familyID, email, title, isbn string) (string, string) {
		t.Helper()
		out, stderr, err := runCLICmd(bin, dir, "old-password-1\n", nil,
			"user", "create", "--family", familyID, "--email", email, "--name", title+" Reader", "--role", "admin")
		if err != nil {
			t.Fatalf("create %s: %v\n%s", email, err, stderr)
		}
		var u auth.User
		if err := json.Unmarshal([]byte(out), &u); err != nil {
			t.Fatal(err)
		}
		conn, err := db.Open(filepath.Join(dir, "families", familyID, "onshelf.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		store, err := auth.NewFamilyStore(conn, familyID)
		if err != nil {
			t.Fatal(err)
		}
		tok, _, err := store.CreateSession(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		lib := library.NewStore(conn, filepath.Join(dir, "families", familyID, "covers"))
		if _, err := lib.CreateWork(ctx, u.ID, library.CreateWorkInput{
			Title: title, Authors: []string{"Author"}, ISBN: isbn, Format: "hardcover", Owned: true, Status: "tbr",
		}); err != nil {
			t.Fatal(err)
		}
		return u.ID, tok
	}

	_, tokA := seedUserAndBook(famA, "a@example.test", "Alpha Book", "9780441478125")
	_, tokB := seedUserAndBook(famB, "b@example.test", "Beta Book", "9780547773742")

	// set-password rejects cross-family user and only revokes sessions in selected family.
	if _, _, err := runCLICmd(bin, dir, "new-password-2\n", nil,
		"user", "set-password", "--family", famB, "--email", "a@example.test"); err == nil {
		t.Fatal("set-password accepted user from another family")
	}
	if _, stderr, err := runCLICmd(bin, dir, "new-password-2\n", nil,
		"user", "set-password", "--family", famA, "--email", "a@example.test"); err != nil {
		t.Fatalf("set-password famA: %v\n%s", err, stderr)
	}
	checkSession := func(familyID, token string, wantValid bool) {
		t.Helper()
		conn, err := db.Open(filepath.Join(dir, "families", familyID, "onshelf.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		store, err := auth.NewFamilyStore(conn, familyID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.AuthenticateSession(ctx, token)
		if wantValid && err != nil {
			t.Fatalf("family %s session unexpectedly invalid: %v", familyID, err)
		}
		if !wantValid && !errors.Is(err, auth.ErrUnauthorized) {
			t.Fatalf("family %s session err = %v, want ErrUnauthorized", familyID, err)
		}
	}
	checkSession(famA, tokA, false)
	checkSession(famB, tokB, true)

	// check requires --family with 2 families, isolates books, and isolates --user.
	if _, _, err := runCLICmd(bin, dir, "", nil, "check", "9780441478125"); err == nil {
		t.Fatal("check without --family succeeded with 2 families")
	}
	if _, _, err := runCLICmd(bin, dir, "", nil, "check", "--family", famB, "--user", "a@example.test", "9780547773742"); err == nil {
		t.Fatal("check accepted --user from another family")
	}
	out, stderr, err := runCLICmd(bin, dir, "", nil, "check", "--family", famA, "--user", "a@example.test", "9780441478125")
	if err != nil {
		t.Fatalf("check famA hit: %v\n%s", err, stderr)
	}
	var hit library.CheckResult
	if err := json.Unmarshal([]byte(out), &hit); err != nil || hit.Verdict != "owned_unread" {
		t.Fatalf("famA hit = %+v, err=%v", hit, err)
	}
	out, stderr, err = runCLICmd(bin, dir, "", nil, "check", "--family", famB, "--user", "b@example.test", "9780441478125")
	if err != nil {
		t.Fatalf("check famB miss: %v\n%s", err, stderr)
	}
	var miss library.CheckResult
	if err := json.Unmarshal([]byte(out), &miss); err != nil || miss.Verdict != "not_in_library" {
		t.Fatalf("famB leaked famA work: %+v, err=%v", miss, err)
	}
}

func testOfflineUserPublicationFailure(t *testing.T, bin string) {
	dir, ids := newOfflineFixture(t, 1)
	famID := ids[0]
	controlPath := filepath.Join(dir, "control.db")
	famDBPath := filepath.Join(dir, "families", famID, "onshelf.db")
	ctx := context.Background()

	// Pre-existing local account (even unrouted) must never be deleted on conflict/retry.
	conn, err := db.Open(famDBPath)
	if err != nil {
		t.Fatal(err)
	}
	existing, err := auth.NewStore(conn).CreateUser(ctx, "keep@example.test", "Keep", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLICmd(bin, dir, "otherpass123\n", nil,
		"user", "create", "--email", "KEEP@example.test", "--name", "Overwrite", "--instance-admin"); err == nil {
		t.Fatal("duplicate over existing local user unexpectedly succeeded")
	}
	conn, err = db.Open(famDBPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, _, _, err := auth.NewStore(conn).LoginPasswordForUser(ctx, existing.ID, "keep@example.test", "password123"); err != nil || got.ID != existing.ID {
		t.Fatalf("existing account altered or deleted: %+v, %v", got, err)
	}
	_ = conn.Close()

	// Injected grant failure rolls back both control.db and the newly created local row.
	execSQLite(t, controlPath, `CREATE TRIGGER fail_grant BEFORE INSERT ON instance_admins BEGIN SELECT RAISE(ABORT, 'injected grant failure'); END`)
	out, _, err := runCLICmd(bin, dir, "password123\n", nil,
		"user", "create", "--email", "fail@example.test", "--name", "Fail", "--instance-admin")
	if err == nil || strings.TrimSpace(out) != "" {
		t.Fatalf("injected failure must exit non-zero with no stdout: err=%v out=%q", err, out)
	}
	if n := countFamilyUsers(t, dir, famID); n != 1 {
		t.Fatalf("failed publication left stray local user: count=%d", n)
	}
	control, err := db.OpenControl(controlPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := control.LookupEmail(ctx, "fail@example.test"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("failed publication leaked route: %v", err)
	}
	_ = control.Close()
	if n := countControlAdmins(t, controlPath, famID); n != 0 {
		t.Fatalf("failed publication leaked %d instance_admins rows", n)
	}

	// Dropping the fault lets the retry succeed cleanly.
	execSQLite(t, controlPath, `DROP TRIGGER fail_grant`)
	if _, stderr, err := runCLICmd(bin, dir, "password123\n", nil,
		"user", "create", "--email", "fail@example.test", "--name", "Fail", "--instance-admin"); err != nil {
		t.Fatalf("retry after fault cleared: %v\n%s", err, stderr)
	}
	if n := countFamilyUsers(t, dir, famID); n != 2 {
		t.Fatalf("user count after retry = %d, want 2", n)
	}
}

func testOfflineCheckOpenWarningsAndNoLegacyFallback(t *testing.T, bin string) {
	// Legacy-only root database must never be opened as a fallback.
	legacyDir := seedLegacyDataDir(t)
	if _, _, err := runCLICmd(bin, legacyDir, "", nil, "check", "9780441478125"); err == nil {
		t.Fatal("check fell back to legacy root onshelf.db")
	}

	// check must load OpenWarnings state from control.db, leaving household state untouched.
	dir, ids := newOfflineFixture(t, 1)
	famID := ids[0]
	controlPath := filepath.Join(dir, "control.db")
	famDBPath := filepath.Join(dir, "families", famID, "onshelf.db")
	execSQLite(t, controlPath, `UPDATE openwarnings_state SET active_dir = 'missing-control-release' WHERE id = 1`)
	execSQLite(t, famDBPath, `UPDATE household_openwarnings_settings SET active_dir = 'household-sentinel' WHERE id = 1`)

	if _, stderr, err := runCLICmd(bin, dir, "", nil, "check", "9780441478125"); err != nil {
		t.Fatalf("check with single-family default: %v\n%s", err, stderr)
	}
	control, err := db.OpenControl(controlPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = control.Close() }()
	state, err := control.OpenWarnings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if state.ActiveDir != "" || state.LastError == "" {
		t.Fatalf("control.db openwarnings_state was not read by check: %+v", state)
	}
	conn, err := db.Open(famDBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	var householdDir string
	if err := conn.QueryRow(`SELECT active_dir FROM household_openwarnings_settings WHERE id = 1`).Scan(&householdDir); err != nil {
		t.Fatal(err)
	}
	if householdDir != "household-sentinel" {
		t.Fatalf("household_openwarnings_settings was unexpectedly modified: %q", householdDir)
	}
}

func TestCreateUserDeletingFamily(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir, ids := newOfflineFixture(t, 1)
	control, err := db.OpenControl(filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := control.MarkFamilyDeleting(ctx, ids[0]); err != nil {
		t.Fatal(err)
	}
	if err := control.Close(); err != nil {
		t.Fatal(err)
	}
	for _, admin := range []bool{false, true} {
		_, err := executeUserCreate(ctx, dir, createUserOptions{Family: &ids[0], Email: fmt.Sprintf("user-%t@example.com", admin), Name: "User", Password: "password123", PasswordFlagSet: true, Role: "member", InstanceAdmin: admin}, strings.NewReader(""), &bytes.Buffer{})
		if !errors.Is(err, db.ErrFamilyTransition) {
			t.Fatalf("create admin=%t: %v", admin, err)
		}
	}
	for path, queries := range map[string][]string{
		filepath.Join(dir, "families", ids[0], "onshelf.db"): {"SELECT count(*) FROM users"},
		filepath.Join(dir, "control.db"):                     {"SELECT count(*) FROM email_routes", "SELECT count(*) FROM instance_admins"},
	} {
		conn, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		for _, query := range queries {
			var count int
			if err := conn.QueryRow(query).Scan(&count); err != nil || count != 0 {
				t.Fatalf("%s: count=%d err=%v", query, count, err)
			}
		}
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWriteUserCreateResultNamesCreatedAccount(t *testing.T) {
	t.Parallel()
	err := writeUserCreateResult(failingWriter{}, &auth.User{Email: "alice@example.test"})
	if !errors.Is(err, errStdoutClosed) || !strings.Contains(err.Error(), "user alice@example.test was created") {
		t.Fatalf("want created-account write error, got %v", err)
	}
}
