package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"
)

// insertTestFamily writes a family row directly so tests can create families
// without routes or grants.
func insertTestFamily(ctx context.Context, c *Control, name, status string) (Family, error) {
	now := time.Now().UnixMilli()
	f := Family{NewID(), name, status, now, now}
	_, err := c.db.ExecContext(ctx, `INSERT INTO families (id, name, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`, f.ID, f.Name, f.Status, f.CreatedAt, f.UpdatedAt)
	return f, err
}

func TestControlPersistence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "control.db")
	c, err := OpenControl(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := insertTestFamily(ctx, c, "House", "active")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.UpdateFamily(ctx, f.ID, "Home", "suspended"); err != nil {
		t.Fatal(err)
	}
	if err := c.RegisterEmail(ctx, " User@Example.COM ", f.ID, "user"); err != nil {
		t.Fatal(err)
	}
	if err := c.WithSSORoute(ctx, "issuer", "subject", f.ID, "user", nil); err != nil {
		t.Fatal(err)
	}
	if err := c.SetInstanceAdmin(ctx, f.ID, "user", true); err != nil {
		t.Fatal(err)
	}
	state := ControlOpenWarnings{Enabled: false, ActiveDir: "releases/a", InstalledVersion: "v1", SchemaVersion: "s", TaxonomyVersion: "t", GeneratedAt: "date", ContributeURL: "url", SQLiteSHA256: "a", TaxonomySHA256: "b", NoticeSHA256: "c", CountsJSON: `{"warnings":42}`}
	if err := c.SetOpenWarningsEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := c.RecordOpenWarningsInstalled(ctx, state); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c, err = OpenControl(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	got, err := c.Family(ctx, f.ID)
	if err != nil || got.Name != "Home" || got.Status != "suspended" || got.CreatedAt != f.CreatedAt || got.UpdatedAt < f.UpdatedAt {
		t.Fatalf("family: %+v %v", got, err)
	}
	other, err := insertTestFamily(ctx, c, "Other", "active")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RegisterEmail(ctx, "user@example.com", other.ID, "other"); err == nil {
		t.Fatal("duplicate email accepted")
	}
	if err := c.WithSSORoute(ctx, "issuer", "subject", other.ID, "other", nil); err == nil {
		t.Fatal("duplicate SSO accepted")
	}
	for _, lookup := range []func() (ControlRoute, error){func() (ControlRoute, error) { return c.LookupEmail(ctx, " USER@example.com ") }, func() (ControlRoute, error) { return c.LookupSSO(ctx, "issuer", "subject") }} {
		r, err := lookup()
		if err != nil || r != (ControlRoute{f.ID, "user"}) {
			t.Fatalf("route: %+v %v", r, err)
		}
	}
	if _, err := c.LookupSSO(ctx, "Issuer", "subject"); err == nil {
		t.Fatal("issuer unexpectedly normalized")
	}
	admin, err := c.IsInstanceAdmin(ctx, f.ID, "user")
	if err != nil || !admin {
		t.Fatalf("admin: %v %v", admin, err)
	}
	actual, err := c.OpenWarnings(ctx)
	state.LastCheckedAt, state.LastSyncedAt, state.UpdatedAt = actual.LastCheckedAt, actual.LastSyncedAt, actual.UpdatedAt
	if err != nil || actual != state || actual.UpdatedAt <= 0 || actual.LastCheckedAt != actual.UpdatedAt || actual.LastSyncedAt != actual.UpdatedAt {
		t.Fatalf("state: %+v %v", actual, err)
	}
	var n int
	if err := c.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 'schema_migrations'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("household schema: %d %v", n, err)
	}
}

func TestControlCompetingRegistrations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "control.db")
	a, err := OpenControl(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	b, err := OpenControl(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	f, err := insertTestFamily(ctx, a, "house", "active")
	if err != nil {
		t.Fatal(err)
	}
	other, err := insertTestFamily(ctx, a, "other", "active")
	if err != nil {
		t.Fatal(err)
	}
	families := []string{f.ID, other.ID}
	for _, sso := range []bool{false, true} {
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, c := range []*Control{a, b} {
			wg.Add(1)
			go func(i int, c *Control) {
				defer wg.Done()
				if sso {
					errs[i] = c.WithSSORoute(ctx, "i", "s", families[i], string(rune('a'+i)), nil)
				} else {
					errs[i] = c.RegisterEmail(ctx, " X@EXAMPLE.COM ", families[i], string(rune('a'+i)))
				}
			}(i, c)
		}
		wg.Wait()
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("registration errors: %v", errs)
		}
		var route ControlRoute
		if sso {
			route, err = a.LookupSSO(ctx, "i", "s")
		} else {
			route, err = a.LookupEmail(ctx, "x@example.com")
		}
		winner := "a"
		winnerFamily := f.ID
		loser := 1
		if errs[1] == nil {
			loser = 0
			winner = "b"
			winnerFamily = other.ID
		}
		if !errors.Is(errs[loser], ErrRouteConflict) {
			t.Fatalf("loser: %v", errs[loser])
		}
		if err != nil || route != (ControlRoute{winnerFamily, winner}) {
			t.Fatalf("winner: %+v %v", route, err)
		}
	}
}

func TestControlValidationAndHouseholdIndependence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := OpenControl(":memory:"); err == nil {
		t.Fatal("in-memory control accepted")
	}
	c, err := OpenControl(filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	household, err := Open(filepath.Join(dir, "household.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = household.Close() })
	f, err := insertTestFamily(ctx, c, "House", "active")
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []struct{ id, role string }{{"admin", "admin"}, {"member", "member"}} {
		if _, err := household.Exec(`INSERT INTO users (id,email,display_name,password_hash,role,created_at,updated_at) VALUES (?, ?, ?, '', ?, 1, 1)`, u.id, u.id+"@example.com", u.id, u.role); err != nil {
			t.Fatal(err)
		}
	}
	checkAdmin := func(user string, want bool) {
		t.Helper()
		got, err := c.IsInstanceAdmin(ctx, f.ID, user)
		if err != nil || got != want {
			t.Fatalf("admin %s: %v, %v", user, got, err)
		}
	}
	checkAdmin("admin", false)
	checkAdmin("member", false)
	if err := c.SetInstanceAdmin(ctx, "missing", "member", true); err == nil {
		t.Fatal("unknown family accepted")
	}
	for i := 0; i < 2; i++ {
		if err := c.SetInstanceAdmin(ctx, f.ID, "member", true); err != nil {
			t.Fatal(err)
		}
	}
	checkAdmin("member", true)
	checkAdmin("admin", false)
	if err := c.SetInstanceAdmin(ctx, f.ID, "member", false); !errors.Is(err, ErrInstanceAdminRequired) {
		t.Fatalf("revoke last grant: %v", err)
	}
	if err := c.SetInstanceAdmin(ctx, f.ID, "admin", true); err != nil {
		t.Fatal(err)
	}
	if err := c.SetInstanceAdmin(ctx, f.ID, "member", false); err != nil {
		t.Fatal(err)
	}
	checkAdmin("member", false)
	checkAdmin("admin", true)
	state := ControlOpenWarnings{Enabled: false, CountsJSON: `{"total":7}`, ActiveDir: "release"}
	if err := c.SetOpenWarningsEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := c.RecordOpenWarningsInstalled(ctx, state); err != nil {
		t.Fatal(err)
	}
	var enabled bool
	var counts string
	if err := household.QueryRow(`SELECT enabled, counts_json FROM household_openwarnings_settings WHERE id=1`).Scan(&enabled, &counts); err != nil || !enabled || counts != "{}" {
		t.Fatalf("household state: %v %q %v", enabled, counts, err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c, err = OpenControl(filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.OpenWarnings(ctx)
	state.LastCheckedAt, state.LastSyncedAt, state.UpdatedAt = got.LastCheckedAt, got.LastSyncedAt, got.UpdatedAt
	if err != nil || got != state {
		t.Fatalf("control state: %+v %v", got, err)
	}
	invalid := []func() error{
		func() error { return c.UpdateFamily(ctx, f.ID, "name", " ") },
		func() error { return c.RegisterEmail(ctx, " \t", f.ID, "u") },
		func() error { return c.RegisterEmail(ctx, "a", f.ID, "") },
		func() error { return c.WithSSORoute(ctx, "", "subject", f.ID, "u", nil) },
		func() error { return c.WithSSORoute(ctx, "issuer", "", f.ID, "u", nil) },
		func() error { return c.WithSSORoute(ctx, "issuer", "subject", f.ID, "", nil) },
		func() error { return c.SetInstanceAdmin(ctx, f.ID, "", true) },
		func() error { return c.SetInstanceAdmin(ctx, f.ID, "", false) },
	}
	for i, fn := range invalid {
		if err := fn(); err == nil {
			t.Errorf("invalid input %d accepted", i)
		}
	}
}

func openControlTest(t *testing.T, path string) *Control {
	t.Helper()
	c, err := OpenControl(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestControlBootstrap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "control.db")
	a, b := openControlTest(t, path), openControlTest(t, path)
	if rows, err := a.ListFamilies(ctx); err != nil || rows == nil || len(rows) != 0 {
		t.Fatalf("empty listing: %#v, %v", rows, err)
	}

	var families [2]Family
	var errs [2]error
	var wg sync.WaitGroup
	for i, c := range []*Control{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			families[i], errs[i] = c.PublishBootstrap(ctx, []string{"a", "b"}[i], "House", " OWNER@example.com ", "owner")
		}()
	}
	wg.Wait()
	winner := 0
	if errs[1] == nil {
		winner = 1
	}
	f := families[winner]
	if errs[winner] != nil || !errors.Is(errs[1-winner], ErrAlreadyBootstrapped) || f.Status != "active" {
		t.Fatalf("bootstrap: %+v, %v", families, errs)
	}
	if route, err := b.LookupEmail(ctx, "owner@example.com"); err != nil || route != (ControlRoute{f.ID, "owner"}) {
		t.Fatalf("owner route: %+v, %v", route, err)
	}
	if granted, err := b.IsInstanceAdmin(ctx, f.ID, "owner"); err != nil || !granted {
		t.Fatalf("owner grant: %v, %v", granted, err)
	}
	if rows, err := a.ListFamilies(ctx); err != nil || !slices.Equal(rows, []Family{f}) {
		t.Fatalf("bootstrap listing: %+v, %v", rows, err)
	}

	// Insert out of order with tied timestamps to verify deterministic ordering.
	if _, err := a.db.Exec(`INSERT INTO families VALUES ('z', 'Later ID', 'active', 1, 1), ('m', 'Earlier ID', 'suspended', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if rows, err := b.ListFamilies(ctx); err != nil || len(rows) != 3 || rows[0].ID != "m" || rows[1].ID != "z" || rows[2] != f {
		t.Fatalf("populated listing: %+v, %v", rows, err)
	}
}

func TestControlBootstrapRollback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := openControlTest(t, filepath.Join(t.TempDir(), "control.db"))
	if _, err := c.db.Exec(`CREATE TRIGGER reject_owner_grant BEFORE INSERT ON instance_admins
		WHEN NEW.user_id = 'rejected' BEGIN SELECT RAISE(ABORT, 'grant failed'); END`); err != nil {
		t.Fatal(err)
	}
	if f, err := c.PublishBootstrap(ctx, "a", "House", "owner@example.com", "rejected"); err == nil || f != (Family{}) {
		t.Fatalf("failed publication: %+v, %v", f, err)
	}
	if rows, err := c.ListFamilies(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("failed publication leaked a family: %+v, %v", rows, err)
	}
	if _, err := c.LookupEmail(ctx, "owner@example.com"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("failed publication leaked email: %v", err)
	}
	if granted, err := c.IsInstanceAdmin(ctx, "a", "rejected"); err != nil || granted {
		t.Fatalf("failed publication leaked a grant: %v, %v", granted, err)
	}
	if _, err := c.PublishBootstrap(ctx, "a", "House", "owner@example.com", "owner"); err != nil {
		t.Fatalf("retry publication: %v", err)
	}
}

func TestControlDeleteFamily(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := openControlTest(t, filepath.Join(t.TempDir(), "control.db"))
	for _, id := range []string{"deleted", "retained"} {
		if _, err := c.db.Exec(`INSERT INTO families VALUES (?, 'House', 'active', 1, 1)`, id); err != nil {
			t.Fatal(err)
		}
		if err := c.RegisterEmail(ctx, id+"@example.com", id, "owner"); err != nil {
			t.Fatal(err)
		}
		if err := c.WithSSORoute(ctx, "issuer", id, id, "owner", nil); err != nil {
			t.Fatal(err)
		}
		if err := c.SetInstanceAdmin(ctx, id, "owner", true); err != nil {
			t.Fatal(err)
		}
	}
	check := func(id string, present bool) {
		t.Helper()
		_, familyErr := c.Family(ctx, id)
		email, emailErr := c.LookupEmail(ctx, id+"@example.com")
		sso, ssoErr := c.LookupSSO(ctx, "issuer", id)
		admin, err := c.IsInstanceAdmin(ctx, id, "owner")
		if err != nil || admin != present {
			t.Fatalf("%s grant: %v, %v", id, admin, err)
		}
		for _, err := range []error{familyErr, emailErr, ssoErr} {
			if present && err != nil || !present && !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("%s lookup (present=%v): %v", id, present, err)
			}
		}
		if want := (ControlRoute{id, "owner"}); present && (email != want || sso != want) {
			t.Fatalf("%s routes: email=%+v, SSO=%+v", id, email, sso)
		}
	}
	if err := c.DeleteFamily(ctx, "deleted"); !errors.Is(err, ErrFamilyTransition) {
		t.Fatalf("delete unmarked family: %v", err)
	}
	marked, err := c.MarkFamilyDeleting(ctx, "deleted")
	if err != nil || marked.Status != FamilyDeleting {
		t.Fatalf("mark deleting: %+v, %v", marked, err)
	}
	if _, err := c.db.Exec(`CREATE TRIGGER reject_family_delete BEFORE DELETE ON families
		BEGIN SELECT RAISE(ABORT, 'delete failed'); END`); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteFamily(ctx, "deleted"); err == nil {
		t.Fatal("family deletion unexpectedly succeeded")
	}
	check("deleted", true)
	// A failed finalization keeps the durable non-routable deleting record for retry.
	if retry, err := c.MarkFamilyDeleting(ctx, "deleted"); err != nil || retry != marked {
		t.Fatalf("retry mark: %+v, %v; want %+v", retry, err, marked)
	}
	if _, err := c.db.Exec(`DROP TRIGGER reject_family_delete`); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteFamily(ctx, "deleted"); err != nil {
		t.Fatal(err)
	}
	check("deleted", false)
	check("retained", true)
	if err := c.DeleteFamily(ctx, "deleted"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("delete missing family: %v", err)
	}
}

func TestControlRouteWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "control.db")
	c, reader := openControlTest(t, path), openControlTest(t, path)
	f, err := insertTestFamily(ctx, c, "House", "active")
	if err != nil {
		t.Fatal(err)
	}
	register := func(write func() error) error {
		return c.WithSSORoute(ctx, "https://issuer.example", "subject-1", f.ID, "owner", write)
	}
	localFailure := errors.New("local account write failed")
	if err := register(func() error {
		if _, err := reader.LookupSSO(ctx, "https://issuer.example", "subject-1"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("route visible before local write: %v", err)
		}
		return localFailure
	}); !errors.Is(err, localFailure) {
		t.Fatalf("local write error: %v", err)
	}
	if _, err := reader.LookupSSO(ctx, "https://issuer.example", "subject-1"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("failed local write left route behind: %v", err)
	}
	if err := register(func() error { return nil }); err != nil {
		t.Fatalf("retry route: %v", err)
	}
	if got, err := reader.LookupSSO(ctx, "https://issuer.example", "subject-1"); err != nil || got != (ControlRoute{FamilyID: f.ID, UserID: "owner"}) {
		t.Fatalf("committed route: %+v, %v", got, err)
	}
	if err := register(func() error {
		t.Fatal("conflicting route invoked local writer")
		return nil
	}); !errors.Is(err, ErrRouteConflict) {
		t.Fatalf("duplicate: %v", err)
	}
}

func TestControlOpenWarningsMutations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := openControlTest(t, filepath.Join(t.TempDir(), "control.db"))
	if err := c.SetOpenWarningsEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := c.RecordOpenWarningsInstalled(ctx, ControlOpenWarnings{
		Enabled: true, ActiveDir: "release", InstalledVersion: "v1", CountsJSON: `{"total":7}`,
	}); err != nil {
		t.Fatal(err)
	}
	installed, err := c.OpenWarnings(ctx)
	if err != nil || installed.Enabled || installed.LastSyncedAt == 0 {
		t.Fatalf("installed: %+v, %v", installed, err)
	}
	if err := c.RecordOpenWarningsChecked(ctx, "check failed"); err != nil {
		t.Fatal(err)
	}
	checked, err := c.OpenWarnings(ctx)
	want := installed
	want.LastCheckedAt, want.UpdatedAt, want.LastError = checked.LastCheckedAt, checked.LastCheckedAt, "check failed"
	if err != nil || checked != want || checked.LastCheckedAt < installed.LastCheckedAt {
		t.Fatalf("checked: %+v, %v; want %+v", checked, err, want)
	}
	if err := c.SetOpenWarningsEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	enabled, err := c.OpenWarnings(ctx)
	want.Enabled, want.UpdatedAt = true, enabled.UpdatedAt
	if err != nil || enabled != want {
		t.Fatalf("enabled: %+v, %v; want %+v", enabled, err, want)
	}
	// Stale or empty expectedDir must leave newer installed metadata, last_error and updated_at intact.
	for _, stale := range []string{"older-release", ""} {
		if err := c.ClearOpenWarningsInstalled(ctx, stale, "stale error"); err != nil {
			t.Fatalf("stale clear %q: %v", stale, err)
		}
		unchanged, err := c.OpenWarnings(ctx)
		if err != nil || unchanged != enabled {
			t.Fatalf("stale clear %q mutated state: got %+v, want %+v (err=%v)", stale, unchanged, enabled, err)
		}
	}
	if err := c.ClearOpenWarningsInstalled(ctx, "release", "release missing"); err != nil {
		t.Fatal(err)
	}
	cleared, err := c.OpenWarnings(ctx)
	want = ControlOpenWarnings{Enabled: true, CountsJSON: "{}", LastError: "release missing",
		LastCheckedAt: checked.LastCheckedAt, LastSyncedAt: installed.LastSyncedAt, UpdatedAt: cleared.UpdatedAt}
	if err != nil || cleared != want {
		t.Fatalf("cleared: %+v, %v; want %+v", cleared, err, want)
	}
	if err := c.ClearOpenWarningsInstalled(ctx, "release", "second error"); err != nil {
		t.Fatal(err)
	}
	if after, err := c.OpenWarnings(ctx); err != nil || after != cleared {
		t.Fatalf("repeat clear mutated already-cleared state: got %+v, want %+v (err=%v)", after, cleared, err)
	}
}

func TestControlCLIAccountPublication(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("route and optional grant", func(t *testing.T) {
		t.Parallel()
		c := openControlTest(t, filepath.Join(t.TempDir(), "control.db"))
		famA, err := insertTestFamily(ctx, c, "A", "active")
		if err != nil {
			t.Fatal(err)
		}
		famB, err := insertTestFamily(ctx, c, "B", "active")
		if err != nil {
			t.Fatal(err)
		}
		if err := c.PublishAccount(ctx, " Member@Example.COM ", famA.ID, "u-member", false); err != nil {
			t.Fatalf("publish member: %v", err)
		}
		if err := c.PublishAccount(ctx, " Ops@Example.COM ", famA.ID, "u-ops", true); err != nil {
			t.Fatalf("publish instance admin: %v", err)
		}
		if route, err := c.LookupEmail(ctx, "member@example.com"); err != nil || route != (ControlRoute{famA.ID, "u-member"}) {
			t.Fatalf("member route: %+v, %v", route, err)
		}
		if ok, err := c.IsInstanceAdmin(ctx, famA.ID, "u-member"); err != nil || ok {
			t.Fatalf("member grant: %v, %v", ok, err)
		}
		if route, err := c.LookupEmail(ctx, "ops@example.com"); err != nil || route != (ControlRoute{famA.ID, "u-ops"}) {
			t.Fatalf("ops route: %+v, %v", route, err)
		}
		if ok, err := c.IsInstanceAdmin(ctx, famA.ID, "u-ops"); err != nil || !ok {
			t.Fatalf("ops grant: %v, %v", ok, err)
		}

		// Case-insensitive conflicts preserve existing routes and grants and never grant on the loser.
		if err := c.PublishAccount(ctx, "MEMBER@example.com", famB.ID, "u-dup", true); !errors.Is(err, ErrRouteConflict) {
			t.Fatalf("cross-family duplicate: %v", err)
		}
		if err := c.PublishAccount(ctx, "ops@example.com", famA.ID, "u-ops-2", false); !errors.Is(err, ErrRouteConflict) {
			t.Fatalf("same-family duplicate: %v", err)
		}
		if ok, err := c.IsInstanceAdmin(ctx, famB.ID, "u-dup"); err != nil || ok {
			t.Fatalf("rejected cross-family user got grant: %v, %v", ok, err)
		}
		if ok, err := c.IsInstanceAdmin(ctx, famA.ID, "u-member"); err != nil || ok {
			t.Fatalf("existing member grant changed: %v, %v", ok, err)
		}
		if ok, err := c.IsInstanceAdmin(ctx, famA.ID, "u-ops"); err != nil || !ok {
			t.Fatalf("existing ops grant lost: %v, %v", ok, err)
		}
		if err := c.PublishAccount(ctx, " ", famA.ID, "u-empty", true); err == nil {
			t.Fatal("empty email accepted")
		}
		if err := c.PublishAccount(ctx, "missing@example.com", "unknown-family", "u-missing", true); err == nil {
			t.Fatal("unknown family accepted")
		}
	})

	t.Run("atomic rollback on grant failure", func(t *testing.T) {
		t.Parallel()
		c := openControlTest(t, filepath.Join(t.TempDir(), "control.db"))
		fam, err := insertTestFamily(ctx, c, "A", "active")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.db.Exec(`CREATE TRIGGER reject_grant BEFORE INSERT ON instance_admins
			WHEN NEW.user_id = 'u-fail' BEGIN SELECT RAISE(ABORT, 'grant failed'); END`); err != nil {
			t.Fatal(err)
		}
		if err := c.PublishAccount(ctx, "admin@example.com", fam.ID, "u-fail", true); err == nil {
			t.Fatal("expected grant failure")
		}
		if _, err := c.LookupEmail(ctx, "admin@example.com"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("failed publication leaked email route: %v", err)
		}
		if ok, err := c.IsInstanceAdmin(ctx, fam.ID, "u-fail"); err != nil || ok {
			t.Fatalf("failed publication leaked grant: %v, %v", ok, err)
		}
		if err := c.PublishAccount(ctx, "admin@example.com", fam.ID, "u-retry", true); err != nil {
			t.Fatalf("retry after rollback: %v", err)
		}
	})
}

func TestControlPublishFamily(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := openControlTest(t, filepath.Join(t.TempDir(), "control.db"))
	first, err := c.PublishBootstrap(ctx, "a", "House", "owner@example.com", "owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.PublishFamily(ctx, "b", "Other", " OWNER@Example.com ", "admin"); !errors.Is(err, ErrRouteConflict) {
		t.Fatalf("duplicate email: %v", err)
	}
	if rows, err := c.ListFamilies(ctx); err != nil || !slices.Equal(rows, []Family{first}) {
		t.Fatalf("duplicate email leaked a family: %+v, %v", rows, err)
	}
	f, err := c.PublishFamily(ctx, "b", "Other", " Admin@Example.com ", "admin")
	if err != nil || f.ID != "b" || f.Status != FamilyActive {
		t.Fatalf("publish: %+v, %v", f, err)
	}
	if route, err := c.LookupEmail(ctx, "admin@example.com"); err != nil || route != (ControlRoute{"b", "admin"}) {
		t.Fatalf("route: %+v, %v", route, err)
	}
	if granted, err := c.IsInstanceAdmin(ctx, "b", "admin"); err != nil || granted {
		t.Fatalf("published family granted instance admin: %v, %v", granted, err)
	}
}

func TestControlFamilyLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "control.db")
	a, b := openControlTest(t, path), openControlTest(t, path)
	if _, err := a.PublishBootstrap(ctx, "one", "One", "one@example.com", "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.PublishFamily(ctx, "two", "Two", "two@example.com", "owner"); err != nil {
		t.Fatal(err)
	}
	want := func(id, name, status string) {
		t.Helper()
		if f, err := b.Family(ctx, id); err != nil || f.Name != name || f.Status != status {
			t.Fatalf("family %s: %+v, %v; want %s/%s", id, f, err, name, status)
		}
	}
	if err := a.UpdateFamily(ctx, "two", "", FamilySuspended); err != nil {
		t.Fatal(err)
	}
	if err := a.UpdateFamily(ctx, "two", "Renamed", ""); err != nil {
		t.Fatal(err)
	}
	want("two", "Renamed", FamilySuspended)
	if err := a.UpdateFamily(ctx, "two", "", FamilyActive); err != nil {
		t.Fatal(err)
	}
	want("two", "Renamed", FamilyActive)
	if err := a.UpdateFamily(ctx, "two", "", FamilyDeleting); !errors.Is(err, ErrInvalidFamilyStatus) {
		t.Fatalf("patch to deleting: %v", err)
	}
	if err := a.UpdateFamily(ctx, "missing", "", FamilyActive); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing family: %v", err)
	}

	// "one" holds the only grant: neither suspension, deletion nor revocation may strand it.
	for i, fn := range []func() error{
		func() error { return a.UpdateFamily(ctx, "one", "", FamilySuspended) },
		func() error { _, err := a.MarkFamilyDeleting(ctx, "one"); return err },
		func() error { return a.SetInstanceAdmin(ctx, "one", "owner", false) },
	} {
		if err := fn(); !errors.Is(err, ErrInstanceAdminRequired) {
			t.Fatalf("guard %d: %v", i, err)
		}
	}
	want("one", "One", FamilyActive)

	if err := a.SetInstanceAdmin(ctx, "two", "owner", true); err != nil {
		t.Fatal(err)
	}
	competing := func(fn func(*Control, string) error) int {
		t.Helper()
		var errs [2]error
		var wg sync.WaitGroup
		for i, c := range []*Control{a, b} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = fn(c, []string{"one", "two"}[i])
			}()
		}
		wg.Wait()
		winner := 0
		if errs[1] == nil {
			winner = 1
		}
		if errs[winner] != nil || !errors.Is(errs[1-winner], ErrInstanceAdminRequired) {
			t.Fatalf("competing transitions: %v", errs)
		}
		return winner
	}
	winner := competing(func(c *Control, id string) error { return c.UpdateFamily(ctx, id, "", FamilySuspended) })
	suspended := []string{"one", "two"}[winner]
	if err := a.UpdateFamily(ctx, suspended, "", FamilyActive); err != nil {
		t.Fatal(err)
	}
	winner = competing(func(c *Control, id string) error { _, err := c.MarkFamilyDeleting(ctx, id); return err })
	deleting, survivor := []string{"one", "two"}[winner], []string{"one", "two"}[1-winner]

	for i, fn := range []func() error{
		func() error { return a.UpdateFamily(ctx, deleting, "", FamilyActive) },
		func() error { return a.UpdateFamily(ctx, deleting, "Renamed again", "") },
		func() error { return a.SetInstanceAdmin(ctx, deleting, "member", true) },
	} {
		if err := fn(); !errors.Is(err, ErrFamilyTransition) {
			t.Fatalf("deleting transition %d: %v", i, err)
		}
	}
	if err := a.UpdateFamily(ctx, survivor, "", FamilySuspended); !errors.Is(err, ErrInstanceAdminRequired) {
		t.Fatalf("deleting grant counted for suspension: %v", err)
	}
	if err := a.DeleteFamily(ctx, deleting); err != nil {
		t.Fatal(err)
	}
	if rows, err := b.ListFamilies(ctx); err != nil || len(rows) != 1 || rows[0].ID != survivor {
		t.Fatalf("remaining families: %+v, %v", rows, err)
	}
}

func TestControlFamilyHasInstanceAdmin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := openControlTest(t, filepath.Join(t.TempDir(), "control.db"))
	f, err := c.PublishBootstrap(ctx, "fam", "House", "owner@example.com", "owner")
	if err != nil {
		t.Fatal(err)
	}
	other, err := insertTestFamily(ctx, c, "Other", "active")
	if err != nil {
		t.Fatal(err)
	}
	has := func(id string) bool {
		t.Helper()
		ok, err := c.FamilyHasInstanceAdmin(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !has(f.ID) || has(other.ID) {
		t.Fatalf("grants: bootstrap=%v other=%v", has(f.ID), has(other.ID))
	}
	// Grant the other family first so the last-grant guard permits the revoke.
	if err := c.SetInstanceAdmin(ctx, other.ID, "admin", true); err != nil {
		t.Fatal(err)
	}
	if err := c.SetInstanceAdmin(ctx, f.ID, "owner", false); err != nil {
		t.Fatal(err)
	}
	if has(f.ID) || !has(other.ID) {
		t.Fatal("revoked family still reports an instance admin")
	}
}

func TestControlPublishAccountDeletingFamily(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := openControlTest(t, filepath.Join(t.TempDir(), "control.db"))
	fam, err := insertTestFamily(ctx, c, "family", FamilyActive)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.MarkFamilyDeleting(ctx, fam.ID); err != nil {
		t.Fatal(err)
	}
	for _, admin := range []bool{false, true} {
		email := fmt.Sprintf("user-%t@example.com", admin)
		userID := fmt.Sprintf("user-%t", admin)
		if err := c.PublishAccount(ctx, email, fam.ID, userID, admin); !errors.Is(err, ErrFamilyTransition) {
			t.Fatalf("publish admin=%t: %v", admin, err)
		}
		if _, err := c.LookupEmail(ctx, email); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("route admin=%t: %v", admin, err)
		}
		if ok, err := c.IsInstanceAdmin(ctx, fam.ID, userID); err != nil || ok {
			t.Fatalf("grant admin=%t: %v, %v", admin, ok, err)
		}
	}
}

func TestControlListInstanceAdmins(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := openControlTest(t, filepath.Join(t.TempDir(), "control.db"))
	if got, err := c.ListInstanceAdmins(ctx); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty listing: %#v, %v", got, err)
	}
	// Only control.db exists. The families reuse a user ID, but each has its
	// own route. The unrouted admin must not inherit a route from either.
	if _, err := c.PublishBootstrap(ctx, "z", "First", "z@example.com", "shared"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PublishFamilyWithInstanceAdmin(ctx, "a", "Second", "second@example.com", "shared"); err != nil {
		t.Fatal(err)
	}
	if err := c.RegisterEmail(ctx, "alias@example.com", "a", "shared"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetInstanceAdmin(ctx, "a", "missing", true); err != nil {
		t.Fatal(err)
	}
	if err := c.UpdateFamily(ctx, "a", "Renamed", FamilySuspended); err != nil {
		t.Fatal(err)
	}

	alias, first := "alias@example.com", "z@example.com"
	want := []InstanceAdminGrant{
		{FamilyID: "a", FamilyName: "Renamed", UserID: "missing"},
		{FamilyID: "a", FamilyName: "Renamed", UserID: "shared", Email: &alias},
		{FamilyID: "z", FamilyName: "First", UserID: "shared", Email: &first},
	}
	got, err := c.ListInstanceAdmins(ctx)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("listing mismatch: %+v, %v", got, err)
	}
}

func TestControlPublishFamilyWithInstanceAdmin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := openControlTest(t, filepath.Join(t.TempDir(), "control.db"))
	if _, err := c.PublishBootstrap(ctx, "a", "First", "first@example.com", "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.db.Exec(`CREATE TRIGGER reject_family_grant BEFORE INSERT ON instance_admins
		WHEN NEW.user_id = 'rejected' BEGIN SELECT RAISE(ABORT, 'grant failed'); END`); err != nil {
		t.Fatal(err)
	}
	if f, err := c.PublishFamilyWithInstanceAdmin(ctx, "b", "Second", "second@example.com", "rejected"); err == nil || f != (Family{}) {
		t.Fatalf("failed publication: %+v, %v", f, err)
	}
	if _, err := c.Family(ctx, "b"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("failed publication family lookup: %v", err)
	}
	if _, err := c.LookupEmail(ctx, "second@example.com"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("failed publication email lookup: %v", err)
	}
	if ok, err := c.IsInstanceAdmin(ctx, "b", "rejected"); err != nil || ok {
		t.Fatalf("failed publication grant: %v, %v", ok, err)
	}
	if f, err := c.PublishFamilyWithInstanceAdmin(ctx, "b", "Second", " Second@Example.com ", "owner"); err != nil || f.ID != "b" || f.Status != FamilyActive {
		t.Fatalf("publish with grant: %+v, %v", f, err)
	}
	if route, err := c.LookupEmail(ctx, "second@example.com"); err != nil || route != (ControlRoute{"b", "owner"}) {
		t.Fatalf("route: %+v, %v", route, err)
	}
	if ok, err := c.IsInstanceAdmin(ctx, "b", "owner"); err != nil || !ok {
		t.Fatalf("owner grant: %v, %v", ok, err)
	}
}
