package api

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/tenant"
)

type accountsFixture struct {
	accounts    *tenantAccounts
	control     *db.Control
	pool        *tenant.Pool
	controlPath string
	familiesDir string
}

func newAccountsFixture(t *testing.T, capacity int) accountsFixture {
	t.Helper()
	dir := t.TempDir()
	controlPath := filepath.Join(dir, "control.db")
	control, err := db.OpenControl(controlPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = control.Close() })
	pool, err := tenant.NewPool(dir, capacity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	return accountsFixture{newTenantAccounts(control, pool), control, pool, controlPath, filepath.Join(dir, "families")}
}

// execControl runs SQL against control.db through a separate connection, so
// tests can inject real write failures without a seam in production code.
func (f accountsFixture) execControl(t *testing.T, query string) {
	t.Helper()
	conn, err := sql.Open("sqlite", f.controlPath)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec(query); err != nil {
		t.Fatal(err)
	}
}

func (f accountsFixture) familyDirs(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(f.familiesDir)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func (f accountsFixture) lease(t *testing.T, familyID string) *sql.DB {
	t.Helper()
	lease, err := f.pool.Acquire(familyID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lease.Release() })
	return lease.DB
}

func TestTenantAccountsSetupPublishesFirstFamily(t *testing.T) {
	t.Parallel()
	f := newAccountsFixture(t, 2)
	ctx := context.Background()
	sess, err := f.accounts.Setup(ctx, " Owner@Example.com ", "Owner", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if sess.User.Role != "admin" || sess.Token == "" {
		t.Fatalf("setup session = %+v", sess)
	}
	if id, ok := auth.SessionFamilyID(sess.Token); !ok || id != sess.FamilyID {
		t.Fatalf("session token not bound to family %s", sess.FamilyID)
	}
	route, err := f.control.LookupEmail(ctx, "owner@example.com")
	if err != nil || route != (db.ControlRoute{FamilyID: sess.FamilyID, UserID: sess.User.ID}) {
		t.Fatalf("route = %+v, %v", route, err)
	}
	if ok, err := f.control.IsInstanceAdmin(ctx, sess.FamilyID, sess.User.ID); err != nil || !ok {
		t.Fatalf("instance admin = %v, %v", ok, err)
	}
	if _, err := f.accounts.Setup(ctx, "other@example.com", "Other", "password123"); !errors.Is(err, auth.ErrAlreadySetUp) {
		t.Fatalf("second setup err = %v", err)
	}
	if dirs := f.familyDirs(t); len(dirs) != 1 || dirs[0] != sess.FamilyID {
		t.Fatalf("family dirs = %v", dirs)
	}
}

func TestTenantAccountsCompetingSetupHasOneWinner(t *testing.T) {
	t.Parallel()
	const n = 4
	f := newAccountsFixture(t, n)
	var wg sync.WaitGroup
	results := make([]error, n)
	winners := make([]string, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sess, err := f.accounts.Setup(context.Background(), "owner@example.com", "Owner", "password123")
			results[i], winners[i] = err, sess.FamilyID
		}()
	}
	wg.Wait()
	winner := ""
	for i, err := range results {
		switch {
		case err == nil:
			if winner != "" {
				t.Fatal("more than one setup succeeded")
			}
			winner = winners[i]
		case !errors.Is(err, auth.ErrAlreadySetUp):
			t.Fatalf("losing setup err = %v", err)
		}
	}
	families, err := f.control.ListFamilies(context.Background())
	if err != nil || len(families) != 1 || families[0].ID != winner {
		t.Fatalf("families = %+v, %v (winner %q)", families, err, winner)
	}
	if dirs := f.familyDirs(t); len(dirs) != 1 || dirs[0] != winner {
		t.Fatalf("unpublished loser storage remains: %v", dirs)
	}
}

func TestTenantAccountsFailedPublicationDropsStagingAndRetries(t *testing.T) {
	t.Parallel()
	f := newAccountsFixture(t, 1)
	ctx := context.Background()
	f.execControl(t, `CREATE TRIGGER fail_grant BEFORE INSERT ON instance_admins BEGIN SELECT RAISE(ABORT, 'injected'); END`)
	if _, err := f.accounts.Setup(ctx, "owner@example.com", "Owner", "password123"); err == nil {
		t.Fatal("setup succeeded despite failed publication")
	}
	if dirs := f.familyDirs(t); len(dirs) != 0 {
		t.Fatalf("failed setup left storage: %v", dirs)
	}
	if _, err := f.control.LookupEmail(ctx, "owner@example.com"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("failed setup left a route: %v", err)
	}
	f.execControl(t, `DROP TRIGGER fail_grant`)
	sess, err := f.accounts.Setup(ctx, "owner@example.com", "Owner", "password123")
	if err != nil {
		t.Fatalf("retry setup: %v", err)
	}
	if _, err := f.accounts.Login(ctx, "owner@example.com", "password123"); err != nil {
		t.Fatalf("login after retry: %v", err)
	}
	if dirs := f.familyDirs(t); len(dirs) != 1 || dirs[0] != sess.FamilyID {
		t.Fatalf("family dirs = %v", dirs)
	}
}

func TestTenantAccountsLoginFailuresAreIndistinguishable(t *testing.T) {
	t.Parallel()
	f := newAccountsFixture(t, 1)
	ctx := context.Background()
	owner, err := f.accounts.Setup(ctx, "owner@example.com", "Owner", "password123")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := f.accounts.Login(ctx, "OWNER@example.com", "password123")
	if err != nil || sess.FamilyID != owner.FamilyID || sess.User.ID != owner.User.ID {
		t.Fatalf("login = %+v, %v", sess, err)
	}
	// A route to a user that does not exist locally fails like any other miss.
	if err := f.control.RegisterEmail(ctx, "stale@example.com", owner.FamilyID, db.NewID()); err != nil {
		t.Fatal(err)
	}
	var messages []string
	for _, attempt := range [][2]string{
		{"owner@example.com", "wrong-password"},
		{"nobody@example.com", "password123"},
		{"stale@example.com", "password123"},
	} {
		_, err := f.accounts.Login(ctx, attempt[0], attempt[1])
		if !errors.Is(err, auth.ErrInvalidCreds) {
			t.Fatalf("login %s err = %v", attempt[0], err)
		}
		messages = append(messages, err.Error())
	}
	if messages[0] != messages[1] || messages[0] != messages[2] {
		t.Fatalf("login failures differ: %q", messages)
	}
}

func TestTenantLoginRejectsInactiveFamiliesAndRecovers(t *testing.T) {
	t.Parallel()
	f := newAccountsFixture(t, 1)
	ctx := context.Background()
	owner, err := f.accounts.Setup(ctx, "owner@example.com", "Owner", "password123")
	if err != nil {
		t.Fatal(err)
	}
	_, wrongErr := f.accounts.Login(ctx, "owner@example.com", "wrong-password")
	if !errors.Is(wrongErr, auth.ErrInvalidCreds) {
		t.Fatalf("wrong password err = %v", wrongErr)
	}
	wantMsg := wrongErr.Error()

	// Add a second active instance-admin family so the bootstrap family may be suspended.
	famB, err := publishTestFamily(ctx, f.control, "Family B")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.control.SetInstanceAdmin(ctx, famB.ID, db.NewID(), true); err != nil {
		t.Fatal(err)
	}
	if err := f.control.UpdateFamily(ctx, owner.FamilyID, "", db.FamilySuspended); err != nil {
		t.Fatal(err)
	}
	famC, err := publishTestFamily(ctx, f.control, "Family C")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.control.RegisterEmail(ctx, "deleting@example.com", famC.ID, db.NewID()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.control.MarkFamilyDeleting(ctx, famC.ID); err != nil {
		t.Fatal(err)
	}
	vanishedID := db.NewID()
	f.execControl(t, `INSERT INTO email_routes (email, family_id, user_id) VALUES ('vanished@example.com', '`+vanishedID+`', '`+db.NewID()+`')`)

	// Hold the single pool slot on Family B to prove inactive and vanished
	// logins reject without opening storage or requiring a pool slot.
	held, err := f.pool.Acquire(famB.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, attempt := range []struct{ name, email string }{
		{"suspended", "owner@example.com"},
		{"deleting", "deleting@example.com"},
		{"vanished", "vanished@example.com"},
		{"unknown", "nobody@example.com"},
	} {
		_, err := f.accounts.Login(ctx, attempt.email, "password123")
		if !errors.Is(err, auth.ErrInvalidCreds) || err.Error() != wantMsg {
			t.Fatalf("%s login err = %v, want %q", attempt.name, err, wantMsg)
		}
	}
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	for name, id := range map[string]string{"deleting": famC.ID, "vanished": vanishedID} {
		if _, err := os.Stat(filepath.Join(f.familiesDir, id)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s family storage opened: %v", name, err)
		}
	}

	countSessions := func() int {
		t.Helper()
		lease, err := f.pool.Acquire(owner.FamilyID)
		if err != nil {
			t.Fatal(err)
		}
		defer lease.Release()
		var n int
		if err := lease.DB.QueryRow(`SELECT COUNT(1) FROM sessions`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := countSessions(); n != 1 {
		t.Fatalf("sessions while suspended = %d, want 1", n)
	}

	if err := f.control.UpdateFamily(ctx, owner.FamilyID, "", db.FamilyActive); err != nil {
		t.Fatal(err)
	}
	sess, err := f.accounts.Login(ctx, "owner@example.com", "password123")
	if err != nil || sess.FamilyID != owner.FamilyID || sess.User.ID != owner.User.ID || sess.Token == "" {
		t.Fatalf("login after reactivation = %+v, %v", sess, err)
	}
	if n := countSessions(); n != 2 {
		t.Fatalf("sessions after reactivation login = %d, want 2", n)
	}
}

func TestFamilyLimitTenantAccountsCreateUserKeepsRoutesAndRowsConsistent(t *testing.T) {
	t.Parallel()
	f := newAccountsFixture(t, 2)
	ctx := context.Background()
	owner, err := f.accounts.Setup(ctx, "owner@example.com", "Owner", "password123")
	if err != nil {
		t.Fatal(err)
	}
	conn := f.lease(t, owner.FamilyID)
	store, err := auth.NewFamilyStore(conn, owner.FamilyID)
	if err != nil {
		t.Fatal(err)
	}
	countUsers := func() int {
		t.Helper()
		n, err := store.UserCount(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	for _, role := range []string{"instance_admin", "owner"} {
		if _, err := f.accounts.CreateUser(ctx, conn, owner.FamilyID, "bad@example.com", "Bad", "password123", role); !errors.Is(err, auth.ErrInvalidInput) {
			t.Fatalf("role %q err = %v", role, err)
		}
	}
	if _, err := f.accounts.CreateUser(ctx, conn, owner.FamilyID, "Owner@Example.com", "Dup", "password123", "member"); !errors.Is(err, auth.ErrEmailTaken) {
		t.Fatalf("local duplicate err = %v", err)
	}

	// An email routed to another family is a global duplicate; the local row
	// created before the conflict must not survive.
	other, err := publishTestFamily(ctx, f.control, "Other")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.control.RegisterEmail(ctx, "taken@example.com", other.ID, db.NewID()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.accounts.CreateUser(ctx, conn, owner.FamilyID, "taken@example.com", "Taken", "password123", "member"); !errors.Is(err, auth.ErrEmailTaken) {
		t.Fatalf("global duplicate err = %v", err)
	}
	if n := countUsers(); n != 1 {
		t.Fatalf("users after rejected creates = %d, want 1", n)
	}

	// A failed route write removes the local row so a retry can succeed.
	f.execControl(t, `CREATE TRIGGER fail_route BEFORE INSERT ON email_routes BEGIN SELECT RAISE(ABORT, 'injected'); END`)
	if _, err := f.accounts.CreateUser(ctx, conn, owner.FamilyID, "member@example.com", "Member", "password123", "member"); err == nil || errors.Is(err, auth.ErrEmailTaken) {
		t.Fatalf("create with failing route err = %v", err)
	}
	if n := countUsers(); n != 1 {
		t.Fatalf("failed route left a local user: %d users", n)
	}
	f.execControl(t, `DROP TRIGGER fail_route`)
	member, err := f.accounts.CreateUser(ctx, conn, owner.FamilyID, "member@example.com", "Member", "password123", "member")
	if err != nil {
		t.Fatalf("retry create: %v", err)
	}
	sess, err := f.accounts.Login(ctx, "member@example.com", "password123")
	if err != nil || sess.User.ID != member.ID || sess.FamilyID != owner.FamilyID {
		t.Fatalf("member login = %+v, %v", sess, err)
	}
	if ok, err := f.control.IsInstanceAdmin(ctx, owner.FamilyID, member.ID); err != nil || ok {
		t.Fatalf("member instance admin = %v, %v", ok, err)
	}

	// A row left unrouted by a crash between the two commits is repaired.
	orphan, err := store.CreateUser(ctx, "crash@example.com", "Crash", "password123", "admin")
	if err != nil {
		t.Fatal(err)
	}
	f.accounts.maxMembers = 3
	admin, err := f.accounts.CreateUser(ctx, conn, owner.FamilyID, "crash@example.com", "Crash", "password123", "admin")
	if err != nil {
		t.Fatalf("create over unrouted orphan: %v", err)
	}
	if admin.ID == orphan.ID || admin.Role != "admin" {
		t.Fatalf("repaired user = %+v", admin)
	}
	route, err := f.control.LookupEmail(ctx, "crash@example.com")
	if err != nil || route.UserID != admin.ID {
		t.Fatalf("crash route = %+v, %v", route, err)
	}
	if n := countUsers(); n != 3 {
		t.Fatalf("users = %d, want 3", n)
	}
}

func TestFamilyLimitTenantAccountsStagedRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state string
		want  error
	}{
		{state: "unrouted"},
		{state: "different route"},
		{state: "routed", want: errFamilyMemberLimit},
		{state: "session", want: errFamilyMemberLimit},
		{state: "API key", want: errFamilyMemberLimit},
		{state: "lookup failure"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			t.Parallel()
			f := newAccountsFixture(t, 1)
			ctx := context.Background()
			owner, err := f.accounts.Setup(ctx, "owner@example.com", "Owner", "password123")
			if err != nil {
				t.Fatal(err)
			}
			conn := f.lease(t, owner.FamilyID)
			store, err := auth.NewFamilyStore(conn, owner.FamilyID)
			if err != nil {
				t.Fatal(err)
			}
			staged, err := store.CreateUser(ctx, "staged@example.com", "Staged", "password123", "member")
			if err != nil {
				t.Fatal(err)
			}
			switch tc.state {
			case "different route":
				err = f.control.RegisterEmail(ctx, staged.Email, owner.FamilyID, db.NewID())
			case "routed":
				err = f.control.RegisterEmail(ctx, staged.Email, owner.FamilyID, staged.ID)
			case "session":
				_, _, err = store.CreateSession(ctx, staged.ID)
			case "API key":
				_, _, err = store.CreateAPIKey(ctx, staged.ID, "test")
			case "lookup failure":
				f.execControl(t, `ALTER TABLE email_routes RENAME TO unavailable_routes`)
			}
			if err != nil {
				t.Fatal(err)
			}

			f.accounts.maxMembers = 2
			const email = "member@example.com"
			member, err := f.accounts.CreateUser(ctx, conn, owner.FamilyID, email, "Member", "password123", "member")
			switch {
			case tc.state == "lookup failure":
				if member != nil || err == nil || errors.Is(err, errFamilyMemberLimit) {
					t.Fatalf("create with unavailable routes = %+v, %v", member, err)
				}
			case tc.want != nil:
				if member != nil || !errors.Is(err, tc.want) {
					t.Fatalf("create = %+v, %v; want %v", member, err, tc.want)
				}
			default:
				if err != nil || member == nil {
					t.Fatalf("create = %+v, %v", member, err)
				}
				route, err := f.control.LookupEmail(ctx, email)
				if err != nil || route != (db.ControlRoute{FamilyID: owner.FamilyID, UserID: member.ID}) {
					t.Fatalf("new member route = %+v, %v", route, err)
				}
			}
			var stagedID string
			if err := conn.QueryRowContext(ctx, `SELECT id FROM users WHERE email = ?`, staged.Email).Scan(&stagedID); err != nil || stagedID != staged.ID {
				t.Fatalf("staged user = %q, %v; want %q", stagedID, err, staged.ID)
			}
			if member == nil {
				if err := conn.QueryRowContext(ctx, `SELECT id FROM users WHERE email = ?`, email).Scan(new(string)); !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("rejected create left a row or lookup failed: %v", err)
				}
			}
		})
	}
}
