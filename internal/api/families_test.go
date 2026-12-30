package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
	"github.com/jduncan-rva/onshelf/internal/tenant"
)

func (f *routerFixture) families(a reqAuth) []map[string]any {
	f.t.Helper()
	var out []map[string]any
	if err := json.Unmarshal(f.want(http.StatusOK, "GET", "/api/v1/families", a, nil), &out); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func familyStatus(families []map[string]any, id string) string {
	for _, fam := range families {
		if fam["id"] == id {
			return fam["status"].(string)
		}
	}
	return ""
}

func TestFamilyLifecycleAuthorityListAndCreate(t *testing.T) {
	t.Parallel()
	f := newRouterFixture(t, nil)
	alice := f.signIn("/api/v1/auth/setup", "alice@example.test", "alice-pass-123", "Alice")
	famA := f.me(alice).FamilyID
	famB := f.addFamily("Bob Family", "bob@example.test", "bob-pass-456")
	bob := f.signIn("/api/v1/auth/login", "bob@example.test", "bob-pass-456", "")

	// Authority is checked before any target lookup: unknown targets are 401/403, never 404.
	unknown := "/api/v1/families/" + strings.Repeat("0", 32)
	f.want(http.StatusUnauthorized, "GET", "/api/v1/families", reqAuth{}, nil)
	f.want(http.StatusUnauthorized, "DELETE", unknown, reqAuth{}, nil)
	f.want(http.StatusForbidden, "GET", "/api/v1/families", bob, nil)
	f.want(http.StatusForbidden, "POST", "/api/v1/families", bob, map[string]string{"name": "X", "email": "x@example.test", "display_name": "X", "password": "password123"})
	f.want(http.StatusForbidden, "PATCH", unknown, bob, map[string]string{"name": "X"})
	f.want(http.StatusForbidden, "DELETE", unknown, bob, nil)
	f.want(http.StatusNotFound, "PATCH", unknown, alice, map[string]string{"name": "X"})
	f.want(http.StatusNotFound, "DELETE", unknown, alice, nil)

	list := f.families(alice)
	if len(list) != 2 || list[0]["id"] != famA || list[1]["id"] != famB {
		t.Fatalf("families = %v", list)
	}
	for _, fam := range list {
		keys := make([]string, 0, len(fam))
		for k := range fam {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		if strings.Join(keys, ",") != "created_at,id,name,status,updated_at" {
			t.Fatalf("family payload discloses more than metadata: %v", fam)
		}
	}

	// Create works over the capacity-one pool and issues no session.
	dirs := len(f.familyDirs())
	res, body := f.do("POST", "/api/v1/families", alice, map[string]string{"name": " Carol Family ", "email": "Carol@Example.test", "display_name": "Carol", "password": "carol-pass-789"})
	if res.StatusCode != http.StatusCreated || len(res.Cookies()) != 0 {
		t.Fatalf("create = %d cookies=%v: %s", res.StatusCode, res.Cookies(), body)
	}
	var created struct{ ID, Name, Status string }
	_ = json.Unmarshal(body, &created)
	if created.Name != "Carol Family" || created.Status != "active" || len(created.ID) != 32 {
		t.Fatalf("created = %s", body)
	}
	carol := f.signIn("/api/v1/auth/login", "carol@example.test", "carol-pass-789", "")
	if u := f.me(carol); u.FamilyID != created.ID || u.Role != "admin" || u.IsInstanceAdmin {
		t.Fatalf("carol = %+v", u)
	}
	f.want(http.StatusForbidden, "GET", "/api/v1/families", carol, nil)

	// Invalid input and duplicate routes leave no staged storage behind.
	dirs++
	f.want(http.StatusBadRequest, "POST", "/api/v1/families", alice, map[string]string{"name": " ", "email": "d@example.test", "display_name": "D", "password": "password123"})
	f.want(http.StatusBadRequest, "POST", "/api/v1/families", alice, map[string]string{"name": "D", "email": "d@example.test", "display_name": "D", "password": "short"})
	f.want(http.StatusConflict, "POST", "/api/v1/families", alice, map[string]string{"name": "Dup", "email": "bob@example.test", "display_name": "Dup", "password": "password123"})
	if got := len(f.familyDirs()); got != dirs {
		t.Fatalf("family dirs = %d, want %d", got, dirs)
	}
	if len(f.families(alice)) != 3 {
		t.Fatal("failed creates published a family")
	}

	logs := f.logs.String()
	if !strings.Contains(logs, `"event":"family.create","outcome":"success"`) || strings.Contains(logs, "carol-pass-789") {
		t.Fatalf("family.create audit missing or leaks secrets:\n%s", logs)
	}
}

func TestFamilyLifecycleSuspendAndReactivate(t *testing.T) {
	t.Parallel()
	f := newRouterFixture(t, nil)
	alice := f.signIn("/api/v1/auth/setup", "alice@example.test", "alice-pass-123", "Alice")
	famA := f.me(alice).FamilyID
	famB := f.addFamily("Bob Family", "bob@example.test", "bob-pass-456")
	bob := f.signIn("/api/v1/auth/login", "bob@example.test", "bob-pass-456", "")
	key := reqAuth{bearer: f.apiKey(bob)}
	path := "/api/v1/families/" + famB
	mcpList := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}

	f.want(http.StatusBadRequest, "PATCH", path, alice, map[string]string{})
	f.want(http.StatusBadRequest, "PATCH", path, alice, map[string]string{"status": "deleting"})
	f.want(http.StatusBadRequest, "PATCH", path, alice, map[string]string{"name": "  "})
	f.want(http.StatusBadRequest, "PATCH", path, alice, map[string]string{"owner": "x"})

	var fam struct{ Name, Status string }
	_ = json.Unmarshal(f.want(http.StatusOK, "PATCH", path, alice, map[string]string{"status": "suspended"}), &fam)
	if fam.Status != "suspended" || fam.Name != "Bob Family" {
		t.Fatalf("suspended = %+v", fam)
	}
	f.want(http.StatusUnauthorized, "GET", "/api/v1/auth/me", bob, nil)
	f.want(http.StatusUnauthorized, "GET", "/api/v1/works", key, nil)
	f.want(http.StatusUnauthorized, "POST", "/api/v1/mcp", key, mcpList)
	f.want(http.StatusUnauthorized, "POST", "/api/v1/auth/login", reqAuth{}, map[string]string{"email": "bob@example.test", "password": "bob-pass-456"})

	// Rename leaves status untouched.
	_ = json.Unmarshal(f.want(http.StatusOK, "PATCH", path, alice, map[string]string{"name": "Renamed"}), &fam)
	if fam.Status != "suspended" || fam.Name != "Renamed" {
		t.Fatalf("renamed = %+v", fam)
	}

	_ = json.Unmarshal(f.want(http.StatusOK, "PATCH", path, alice, map[string]string{"status": "active"}), &fam)
	if fam.Status != "active" {
		t.Fatalf("reactivated = %+v", fam)
	}
	if u := f.me(bob); u.FamilyID != famB || u.FamilyName != "Renamed" {
		t.Fatalf("bob after reactivation = %+v", u)
	}
	f.want(http.StatusOK, "POST", "/api/v1/mcp", key, mcpList)
	f.signIn("/api/v1/auth/login", "bob@example.test", "bob-pass-456", "")

	// The only active instance-admin family cannot suspend itself.
	f.want(http.StatusConflict, "PATCH", "/api/v1/families/"+famA, alice, map[string]string{"status": "suspended"})
	if familyStatus(f.families(alice), famA) != "active" {
		t.Fatal("refused suspension changed status")
	}
}

// deleteFixture is an instance-admin family A plus a signed-in family B.
func newDeleteFixture(t *testing.T) (f *routerFixture, alice, bob reqAuth, famA, famB string) {
	t.Helper()
	f = newRouterFixture(t, nil)
	alice = f.signIn("/api/v1/auth/setup", "alice@example.test", "alice-pass-123", "Alice")
	famA = f.me(alice).FamilyID
	famB = f.addFamily("Bob Family", "bob@example.test", "bob-pass-456")
	bob = f.signIn("/api/v1/auth/login", "bob@example.test", "bob-pass-456", "")
	return f, alice, bob, famA, famB
}

// wantDeleted asserts famB's storage, listing and email route are gone and
// its credentials no longer route.
func (f *routerFixture) wantDeleted(alice, bob reqAuth, famB string) {
	f.t.Helper()
	if familyStatus(f.families(alice), famB) != "" || slices.Contains(f.familyDirs(), famB) {
		f.t.Fatal("deleted family remains listed or on disk")
	}
	if _, err := f.control.LookupEmail(context.Background(), "bob@example.test"); !errors.Is(err, sql.ErrNoRows) {
		f.t.Fatalf("bob email route after delete: %v", err)
	}
	f.want(http.StatusNotFound, "DELETE", "/api/v1/families/"+famB, alice, nil)
	f.want(http.StatusUnauthorized, "GET", "/api/v1/auth/me", bob, nil)
	f.want(http.StatusUnauthorized, "POST", "/api/v1/auth/login", reqAuth{}, map[string]string{"email": "bob@example.test", "password": "bob-pass-456"})
}

func TestFamilyLifecycleDelete(t *testing.T) {
	t.Parallel()
	f, alice, bob, famA, famB := newDeleteFixture(t)

	// A live lease refuses deletion before anything changes.
	lease, err := f.pool.Acquire(famA)
	if err != nil {
		t.Fatal(err)
	}
	f.want(http.StatusConflict, "DELETE", "/api/v1/families/"+famA, alice, nil)
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	// Deleting the only instance-admin family is refused by the control guard.
	f.want(http.StatusConflict, "DELETE", "/api/v1/families/"+famA, alice, nil)
	if familyStatus(f.families(alice), famA) != "active" {
		t.Fatal("refused deletion changed status")
	}

	f.want(http.StatusNoContent, "DELETE", "/api/v1/families/"+famB, alice, nil)
	f.wantDeleted(alice, bob, famB)
	if !strings.Contains(f.logs.String(), `"event":"family.delete","outcome":"success"`) {
		t.Fatal("audit log lacks family.delete success")
	}
}

// TestFamilyLifecycleDeleteRetriesFailedCleanup injects a cleanup failure
// after the family is marked deleting, then proves it stays non-routable,
// cannot be reactivated and a repeated DELETE finishes.
func TestFamilyLifecycleDeleteRetriesFailedCleanup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		inject func(t *testing.T, f *routerFixture, famB string) (heal func())
	}{
		{"control finalization", pinControlFamilies},
		{"storage removal", pinFamilyStorage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, alice, bob, _, famB := newDeleteFixture(t)
			heal := tc.inject(t, f, famB)
			path := "/api/v1/families/" + famB
			f.want(http.StatusInternalServerError, "DELETE", path, alice, nil)
			if familyStatus(f.families(alice), famB) != "deleting" {
				t.Fatal("failed cleanup did not leave the family deleting")
			}
			f.want(http.StatusUnauthorized, "GET", "/api/v1/auth/me", bob, nil)
			f.want(http.StatusUnauthorized, "POST", "/api/v1/auth/login", reqAuth{}, map[string]string{"email": "bob@example.test", "password": "bob-pass-456"})
			f.want(http.StatusConflict, "PATCH", path, alice, map[string]string{"status": "active"})
			if !strings.Contains(f.logs.String(), `"event":"family.delete","outcome":"failure"`) {
				t.Fatal("audit log lacks family.delete failure")
			}

			heal()
			f.want(http.StatusNoContent, "DELETE", path, alice, nil)
			f.wantDeleted(alice, bob, famB)
		})
	}
}

// pinControlFamilies makes control-row finalization fail with a trigger,
// which works regardless of the test's UID.
func pinControlFamilies(t *testing.T, f *routerFixture, _ string) func() {
	t.Helper()
	conn, err := sql.Open("sqlite", "file:"+filepath.Join(f.dataDir, "control.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	exec := func(q string) {
		if _, err := conn.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`CREATE TRIGGER pin_families BEFORE DELETE ON families BEGIN SELECT RAISE(ABORT, 'pinned'); END`)
	return func() { exec(`DROP TRIGGER pin_families`) }
}

// pinFamilyStorage makes storage removal fail with a read-only covers
// directory; it skips where permissions do not block unlink (e.g. root).
func pinFamilyStorage(t *testing.T, f *routerFixture, famB string) func() {
	t.Helper()
	covers := filepath.Join(f.dataDir, "families", famB, "covers")
	pinned := filepath.Join(covers, "pinned.jpg")
	if err := os.WriteFile(pinned, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(covers, 0o500); err != nil {
		t.Fatal(err)
	}
	heal := func() {
		if err := os.Chmod(covers, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.Chmod(covers, 0o700) })
	probe := filepath.Join(covers, "probe")
	if err := os.Link(pinned, probe); err == nil {
		_ = os.Remove(probe)
		t.Skip("directory permissions do not block writes for this UID")
	}
	return heal
}

// newInstanceAdminRouterFixture serves a TenantRouter over a pool with the
// given capacity.
func newInstanceAdminRouterFixture(t *testing.T, allowRoles bool, capacity int) *routerFixture {
	t.Helper()
	dir := t.TempDir()
	control, err := db.OpenControl(filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatalf("open control: %v", err)
	}
	t.Cleanup(func() { _ = control.Close() })
	pool, err := tenant.NewPool(dir, capacity)
	if err != nil {
		t.Fatalf("new pool: %v", err)
	}
	t.Cleanup(func() {
		if err := pool.Close(); err != nil {
			t.Errorf("close pool: %v", err)
		}
	})
	f := &routerFixture{t: t, dataDir: dir, control: control, pool: pool, logs: &lockedBuffer{}}
	router, err := NewTenantRouter(TenantRouterConfig{
		Control: control,
		Pool:    pool,
		Family: func(_ context.Context, _ string, lease *tenant.Lease) (Config, error) {
			return Config{Library: library.NewStore(lease.DB, lease.CoversDir)}, nil
		},
		AuditLogger:             slog.New(slog.NewJSONHandler(f.logs, nil)),
		Resolver:                metadata.NewResolver(metadata.Config{Disabled: true}),
		AllowInstanceAdminRoles: allowRoles,
	})
	if err != nil {
		t.Fatalf("new tenant router: %v", err)
	}
	hs := httptest.NewServer(router)
	t.Cleanup(hs.Close)
	f.url, f.router = hs.URL, router
	return f
}

func TestFamilyInstanceAdminGateDisabled(t *testing.T) {
	t.Parallel()
	f := newInstanceAdminRouterFixture(t, false, 1)
	alice := f.signIn("/api/v1/auth/setup", "alice@example.test", "alice-pass-123", "Alice")
	aliceUser := f.me(alice)
	famB := f.addFamily("Bob Family", "bob@example.test", "bob-pass-456")
	bob := f.signIn("/api/v1/auth/login", "bob@example.test", "bob-pass-456", "")
	bobUser := f.me(bob)

	if aliceUser.AllowInstanceAdminRoles || bobUser.AllowInstanceAdminRoles {
		t.Fatalf("expected allow_instance_admin_roles=false: alice=%+v bob=%+v", aliceUser, bobUser)
	}
	var status struct {
		User *userJSON `json:"user"`
	}
	_ = json.Unmarshal(f.want(http.StatusOK, "GET", "/api/v1/auth/status", alice, nil), &status)
	if status.User == nil || status.User.AllowInstanceAdminRoles {
		t.Fatalf("status user = %+v, want allow_instance_admin_roles=false", status.User)
	}

	grantPath := "/api/v1/families/" + famB + "/instance-admins/" + bobUser.ID
	revokePath := "/api/v1/families/" + aliceUser.FamilyID + "/instance-admins/" + aliceUser.ID

	// Authorization runs before the gate check.
	f.want(http.StatusUnauthorized, "PUT", grantPath, reqAuth{}, nil)
	f.want(http.StatusUnauthorized, "DELETE", revokePath, reqAuth{}, nil)
	f.want(http.StatusForbidden, "PUT", grantPath, bob, nil)
	f.want(http.StatusForbidden, "DELETE", revokePath, bob, nil)

	// Gate disabled rejects authorized instance admins with 403 and writes nothing.
	grantBody := string(f.want(http.StatusForbidden, "PUT", grantPath, alice, nil))
	if !strings.Contains(grantBody, "instance admin role management is disabled") {
		t.Fatalf("grant disabled body = %s", grantBody)
	}
	revokeBody := string(f.want(http.StatusForbidden, "DELETE", revokePath, alice, nil))
	if !strings.Contains(revokeBody, "instance admin role management is disabled") {
		t.Fatalf("revoke disabled body = %s", revokeBody)
	}
	if ok, err := f.control.IsInstanceAdmin(t.Context(), famB, bobUser.ID); err != nil || ok {
		t.Fatalf("bob grant changed with gate=false: %v, %v", ok, err)
	}
	if ok, err := f.control.IsInstanceAdmin(t.Context(), aliceUser.FamilyID, aliceUser.ID); err != nil || !ok {
		t.Fatalf("alice grant changed with gate=false: %v, %v", ok, err)
	}

	// POST /users always rejects role instance_admin.
	f.want(http.StatusBadRequest, "POST", "/api/v1/users", alice, map[string]string{
		"email": "bad@example.test", "display_name": "Bad", "password": "password123", "role": "instance_admin",
	})

	logs := f.logs.String()
	for _, want := range []string{
		`"event":"family.instance_admin.grant","outcome":"failure"`,
		`"event":"family.instance_admin.revoke","outcome":"failure"`,
	} {
		if !strings.Contains(logs, want) {
			t.Fatalf("audit log missing %s:\n%s", want, logs)
		}
	}
}

func TestFamilyInstanceAdminGateEnabled(t *testing.T) {
	t.Parallel()
	f := newInstanceAdminRouterFixture(t, true, 1)
	alice := f.signIn("/api/v1/auth/setup", "alice@example.test", "alice-pass-123", "Alice")
	aliceUser := f.me(alice)
	famB := f.addFamily("Bob Family", "bob@example.test", "bob-pass-456")
	bob := f.signIn("/api/v1/auth/login", "bob@example.test", "bob-pass-456", "")
	var member userJSON
	_ = json.Unmarshal(f.want(http.StatusCreated, "POST", "/api/v1/users", bob, map[string]string{
		"email": "member@example.test", "display_name": "Member", "password": "member-pass-789", "role": "member",
	}), &member)
	memberAuth := f.signIn("/api/v1/auth/login", "member@example.test", "member-pass-789", "")

	// All User payloads report allow_instance_admin_roles=true.
	if !aliceUser.AllowInstanceAdminRoles || !member.AllowInstanceAdminRoles || !f.me(memberAuth).AllowInstanceAdminRoles {
		t.Fatalf("expected allow_instance_admin_roles=true: alice=%+v member=%+v", aliceUser, member)
	}
	var status struct {
		User *userJSON `json:"user"`
	}
	_ = json.Unmarshal(f.want(http.StatusOK, "GET", "/api/v1/auth/status", memberAuth, nil), &status)
	if status.User == nil || !status.User.AllowInstanceAdminRoles {
		t.Fatalf("status user = %+v, want allow_instance_admin_roles=true", status.User)
	}

	// POST /users still rejects role instance_admin when gate=true.
	f.want(http.StatusBadRequest, "POST", "/api/v1/users", alice, map[string]string{
		"email": "bad@example.test", "display_name": "Bad", "password": "password123", "role": "instance_admin",
	})

	// Family creation never grants instance admin.
	var createdFam struct{ ID string }
	_ = json.Unmarshal(f.want(http.StatusCreated, "POST", "/api/v1/families", alice, map[string]string{
		"name": "Carol Family", "email": "carol@example.test", "display_name": "Carol", "password": "carol-pass-789",
	}), &createdFam)
	carol := f.signIn("/api/v1/auth/login", "carol@example.test", "carol-pass-789", "")
	carolUser := f.me(carol)
	if carolUser.IsInstanceAdmin || !carolUser.AllowInstanceAdminRoles {
		t.Fatalf("carol = %+v, want is_instance_admin=false allow=true", carolUser)
	}

	// Target validation: unknown family (no storage opened), non-member user, malformed family.
	dirs := len(f.familyDirs())
	unknownFam := strings.Repeat("0", 32)
	if body := string(f.want(http.StatusNotFound, "PUT", "/api/v1/families/"+unknownFam+"/instance-admins/"+member.ID, alice, nil)); !strings.Contains(body, "family not found") {
		t.Fatalf("unknown family body = %s", body)
	}
	if body := string(f.want(http.StatusNotFound, "PUT", "/api/v1/families/not-hex/instance-admins/"+member.ID, alice, nil)); !strings.Contains(body, "family not found") {
		t.Fatalf("malformed family body = %s", body)
	}
	if len(f.familyDirs()) != dirs {
		t.Fatal("unknown family lookup created storage")
	}
	if body := string(f.want(http.StatusNotFound, "PUT", "/api/v1/families/"+aliceUser.FamilyID+"/instance-admins/"+member.ID, alice, nil)); !strings.Contains(body, "user not found") {
		t.Fatalf("non-member body = %s", body)
	}
	if body := string(f.want(http.StatusNotFound, "PUT", "/api/v1/families/"+famB+"/instance-admins/missing-user", alice, nil)); !strings.Contains(body, "user not found") {
		t.Fatalf("missing user body = %s", body)
	}

	// Authorization still denies non-instance-admins.
	memberGrant := "/api/v1/families/" + famB + "/instance-admins/" + member.ID
	f.want(http.StatusForbidden, "PUT", memberGrant, bob, nil)

	// Revoking from a user without the grant returns 404.
	f.want(http.StatusNotFound, "DELETE", memberGrant, alice, nil)

	// Grant to a member succeeds and is idempotent.
	f.want(http.StatusNoContent, "PUT", memberGrant, alice, nil)
	if !f.me(memberAuth).IsInstanceAdmin {
		t.Fatal("granted member does not report is_instance_admin=true")
	}
	f.want(http.StatusNoContent, "PUT", memberGrant, alice, nil)

	// Revoke succeeds while another grant remains.
	f.want(http.StatusNoContent, "DELETE", memberGrant, alice, nil)
	if f.me(memberAuth).IsInstanceAdmin {
		t.Fatal("revoked member still reports is_instance_admin=true")
	}
	f.want(http.StatusNotFound, "DELETE", memberGrant, alice, nil)

	// Revoking the last grant returns 409 and preserves it.
	aliceGrant := "/api/v1/families/" + aliceUser.FamilyID + "/instance-admins/" + aliceUser.ID
	f.want(http.StatusConflict, "DELETE", aliceGrant, alice, nil)
	if !f.me(alice).IsInstanceAdmin {
		t.Fatal("last instance admin grant was revoked")
	}

	// Deleting family returns 409.
	heal := pinControlFamilies(t, f, createdFam.ID)
	f.want(http.StatusInternalServerError, "DELETE", "/api/v1/families/"+createdFam.ID, alice, nil)
	f.want(http.StatusConflict, "PUT", "/api/v1/families/"+createdFam.ID+"/instance-admins/"+carolUser.ID, alice, nil)
	heal()

	logs := f.logs.String()
	for _, want := range []string{
		`"event":"family.instance_admin.grant","outcome":"success"`,
		`"event":"family.instance_admin.grant","outcome":"failure"`,
		`"event":"family.instance_admin.revoke","outcome":"success"`,
		`"event":"family.instance_admin.revoke","outcome":"failure"`,
	} {
		if !strings.Contains(logs, want) {
			t.Fatalf("audit log missing %s:\n%s", want, logs)
		}
	}
}

func TestFamilyInstanceAdminOpenAPI(t *testing.T) {
	t.Parallel()
	spec := string(openAPISpec)
	for _, want := range []string{
		"/families/{id}/instance-admins/{user_id}:",
		"ONSHELF_ALLOW_INSTANCE_ADMIN_ROLES",
		"PUT` and `DELETE /families/{id}/instance-admins/{user_id}",
	} {
		if !strings.Contains(spec, want) {
			t.Fatalf("openapi.yaml missing %q", want)
		}
	}
	if strings.Contains(spec, "always false in this release") || strings.Contains(spec, "bootstrap-only, so no route") {
		t.Fatal("openapi.yaml still contains stale bootstrap-only / always-false prose")
	}
}

// TestFamilyInstanceAdminRacesDelete races grant and revoke on a suspended
// family against DELETE of that family. Admission is serialized with the
// exclusive drop, so either the lookup's lease refuses the DELETE or the
// lookup fails cleanly as not-found/transition, and a deleted family's
// storage is never recreated.
func TestFamilyInstanceAdminRacesDelete(t *testing.T) {
	t.Parallel()
	for _, grant := range []bool{true, false} {
		name := map[bool]string{true: "grant", false: "revoke"}[grant]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Two handles let both racing requests hold alice's lease
			// alongside the target family's.
			f := newInstanceAdminRouterFixture(t, true, 2)
			alice := f.signIn("/api/v1/auth/setup", "alice@example.test", "alice-pass-123", "Alice")
			for i := range 6 {
				f.raceInstanceAdminDelete(alice, grant, i)
			}
		})
	}
}

func (f *routerFixture) raceInstanceAdminDelete(alice reqAuth, grant bool, i int) {
	f.t.Helper()
	email := "race" + strconv.Itoa(i) + "@example.test"
	fam := f.addFamily("Race Family", email, "race-pass-123")
	route, err := f.control.LookupEmail(context.Background(), email)
	if err != nil {
		f.t.Fatal(err)
	}
	famPath := "/api/v1/families/" + fam
	adminPath := famPath + "/instance-admins/" + route.UserID
	f.want(http.StatusOK, "PATCH", famPath, alice, map[string]string{"status": "suspended"})
	method := "PUT"
	if !grant {
		// A genuinely suspended family's users stay manageable.
		f.want(http.StatusNoContent, "PUT", adminPath, alice, nil)
		method = "DELETE"
	}

	type result struct {
		status int
		body   string
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	var del, op result
	run := func(out *result, method, path string) {
		defer wg.Done()
		<-start
		resp, body := f.do(method, path, alice, nil)
		*out = result{resp.StatusCode, string(body)}
	}
	wg.Add(2)
	go run(&del, "DELETE", famPath)
	go run(&op, method, adminPath)
	close(start)
	wg.Wait()

	switch {
	case del.status == http.StatusNoContent:
		if slices.Contains(f.familyDirs(), fam) {
			f.t.Fatalf("%s %s recreated deleted family storage (op %+v)", method, adminPath, op)
		}
		if familyStatus(f.families(alice), fam) != "" {
			f.t.Fatal("deleted family still listed")
		}
	case del.status == http.StatusConflict && strings.Contains(del.body, "family is in use"):
		// The lookup's lease won; the family is untouched and the op succeeded.
		if op.status != http.StatusNoContent || familyStatus(f.families(alice), fam) != "suspended" {
			f.t.Fatalf("delete refused by lease but op = %+v", op)
		}
		f.want(http.StatusNoContent, "DELETE", famPath, alice, nil)
	default:
		f.t.Fatalf("DELETE = %+v (op %+v)", del, op)
	}
	switch op.status {
	case http.StatusNoContent:
	case http.StatusNotFound:
		if !strings.Contains(op.body, "family not found") && !strings.Contains(op.body, "instance admin grant not found") {
			f.t.Fatalf("op not-found body = %s", op.body)
		}
	case http.StatusConflict:
		if !strings.Contains(op.body, "family lifecycle transition not allowed") {
			f.t.Fatalf("op conflict body = %s", op.body)
		}
	default:
		f.t.Fatalf("%s %s = %+v", method, adminPath, op)
	}
	if slices.Contains(f.familyDirs(), fam) {
		f.t.Fatal("orphan family directory remains after delete")
	}
	// Once deleted, both operations report not-found without storage.
	f.want(http.StatusNotFound, method, adminPath, alice, nil)
	if slices.Contains(f.familyDirs(), fam) {
		f.t.Fatal("lookup after delete recreated storage")
	}
}

func TestFamilyInstanceAdminList(t *testing.T) {
	t.Parallel()
	idp := newBearerIdP(t)
	provider, err := auth.NewSSOProvider(auth.SSOConfig{
		ClientID: mockClientID, ClientSecret: mockClientSecret, RedirectURL: mockRedirectURL,
		IssuerURL: idp.srv.URL, ResourceURI: bearerResourceURI, Transport: idp.srv.Client().Transport,
	})
	if err != nil {
		t.Fatal(err)
	}
	f := newRouterFixture(t, provider) // role gate off
	ctx := t.Context()
	alice := f.signIn("/api/v1/auth/setup", "alice@example.test", "alice-pass-123", "Alice")
	aliceUser := f.me(alice)
	f.linkSSO(aliceUser.FamilyID, aliceUser, idp.srv.URL, "alice-sub")
	f.addFamily("Bob Family", "bob@example.test", "bob-pass-456")
	bob := f.signIn("/api/v1/auth/login", "bob@example.test", "bob-pass-456", "")

	// Control-only families: one active, one suspended, one routeless grant.
	active, err := f.control.PublishFamilyWithInstanceAdmin(ctx, db.NewID(), "Ghost", "ghost@example.test", "ghost-user")
	if err != nil {
		t.Fatal(err)
	}
	suspended, err := f.control.PublishFamilyWithInstanceAdmin(ctx, db.NewID(), "Asleep", "asleep@example.test", "asleep-user")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.control.UpdateFamily(ctx, suspended.ID, "", db.FamilySuspended); err != nil {
		t.Fatal(err)
	}
	if err := f.control.SetInstanceAdmin(ctx, active.ID, "routeless-user", true); err != nil {
		t.Fatal(err)
	}

	f.want(http.StatusUnauthorized, "GET", "/api/v1/families/instance-admins", reqAuth{}, nil)
	f.want(http.StatusForbidden, "GET", "/api/v1/families/instance-admins", bob, nil)
	token := reqAuth{bearer: idp.mint(t, "alice-sub", "onshelf:read onshelf:write", nil)}
	f.want(http.StatusForbidden, "GET", "/api/v1/families/instance-admins", token, nil)

	dirs := f.familyDirs()
	var got []map[string]any
	if err := json.Unmarshal(f.want(http.StatusOK, "GET", "/api/v1/families/instance-admins", alice, nil), &got); err != nil {
		t.Fatal(err)
	}
	if after := f.familyDirs(); !slices.Equal(after, dirs) || slices.Contains(after, active.ID) || slices.Contains(after, suspended.ID) {
		t.Fatalf("listing admitted family storage: %v -> %v", dirs, after)
	}
	want := []map[string]any{
		{"family_id": aliceUser.FamilyID, "family_name": aliceUser.FamilyName, "user_id": aliceUser.ID, "email": "alice@example.test"},
		{"family_id": active.ID, "family_name": "Ghost", "user_id": "ghost-user", "email": "ghost@example.test"},
		{"family_id": active.ID, "family_name": "Ghost", "user_id": "routeless-user", "email": nil},
		{"family_id": suspended.ID, "family_name": "Asleep", "user_id": "asleep-user", "email": "asleep@example.test"},
	}
	slices.SortFunc(want, func(a, b map[string]any) int {
		return strings.Compare(a["family_id"].(string)+a["user_id"].(string), b["family_id"].(string)+b["user_id"].(string))
	})
	gotJSON, _ := json.Marshal(got)
	if wantJSON, _ := json.Marshal(want); string(gotJSON) != string(wantJSON) {
		t.Fatalf("instance admins = %s, want %s", gotJSON, wantJSON)
	}
}

func TestFamilyLifecycleCreateInstanceAdmin(t *testing.T) {
	t.Parallel()
	create := func(name, email string, grant *bool) map[string]any {
		body := map[string]any{"name": name, "email": email, "display_name": name, "password": "create-pass-123"}
		if grant != nil {
			body["instance_admin"] = *grant
		}
		return body
	}
	yes, no := true, false

	off := newRouterFixture(t, nil)
	alice := off.signIn("/api/v1/auth/setup", "alice@example.test", "alice-pass-123", "Alice")
	dirs := off.familyDirs()
	off.want(http.StatusForbidden, "POST", "/api/v1/families", alice, create("Denied", "denied@example.test", &yes))
	nullGrant := create("Denied", "denied@example.test", nil)
	nullGrant["instance_admin"] = nil
	off.want(http.StatusBadRequest, "POST", "/api/v1/families", alice, nullGrant)
	if grants, err := off.control.ListInstanceAdmins(t.Context()); err != nil || len(grants) != 1 || len(off.families(alice)) != 1 || !slices.Equal(off.familyDirs(), dirs) {
		t.Fatalf("denied create had side effects: grants=%v err=%v", grants, err)
	}
	if _, err := off.control.LookupEmail(t.Context(), "denied@example.test"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("denied create routed email: %v", err)
	}
	logs := off.logs.String()
	if !strings.Contains(logs, `"event":"family.create","outcome":"failure"`) || !strings.Contains(logs, `"event":"family.instance_admin.grant","outcome":"failure"`) ||
		strings.Contains(logs, `"event":"family.create","outcome":"success"`) {
		t.Fatalf("gate-off audit:\n%s", logs)
	}
	// Explicit false behaves like omission even with the gate off.
	var fam map[string]any
	_ = json.Unmarshal(off.want(http.StatusCreated, "POST", "/api/v1/families", alice, create("Plain", "plain@example.test", &no)), &fam)
	if len(fam) != 5 || fam["status"] != "active" {
		t.Fatalf("plain family = %v", fam)
	}
	if off.me(off.signIn("/api/v1/auth/login", "plain@example.test", "create-pass-123", "")).IsInstanceAdmin {
		t.Fatal("instance_admin=false granted the role")
	}

	on := newInstanceAdminRouterFixture(t, true, 1)
	alice = on.signIn("/api/v1/auth/setup", "alice@example.test", "alice-pass-123", "Alice")
	res, raw := on.do("POST", "/api/v1/families", alice, create("Dana", "dana@example.test", &yes))
	fam = nil
	_ = json.Unmarshal(raw, &fam)
	if res.StatusCode != http.StatusCreated || len(res.Cookies()) != 0 || len(fam) != 5 || fam["name"] != "Dana" {
		t.Fatalf("gate-on create = %d cookies=%v: %s", res.StatusCode, res.Cookies(), raw)
	}
	dana := on.signIn("/api/v1/auth/login", "dana@example.test", "create-pass-123", "")
	danaUser := on.me(dana)
	if danaUser.FamilyID != fam["id"] || danaUser.Role != "admin" || !danaUser.IsInstanceAdmin {
		t.Fatalf("dana = %+v", danaUser)
	}
	on.want(http.StatusOK, "GET", "/api/v1/families/instance-admins", dana, nil)
	logs = on.logs.String()
	if !strings.Contains(logs, `"event":"family.create","outcome":"success"`) ||
		!strings.Contains(logs, `"target_id":"`+danaUser.FamilyID+`","target_user_id":"`+danaUser.ID+`"`) ||
		!strings.Contains(logs, `"event":"family.instance_admin.grant","outcome":"success"`) ||
		strings.Contains(logs, "create-pass-123") {
		t.Fatalf("gate-on audit:\n%s", logs)
	}
}
