package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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

func TestFamilyLifecycleDelete(t *testing.T) {
	t.Parallel()
	f := newRouterFixture(t, nil)
	alice := f.signIn("/api/v1/auth/setup", "alice@example.test", "alice-pass-123", "Alice")
	famA := f.me(alice).FamilyID
	famB := f.addFamily("Bob Family", "bob@example.test", "bob-pass-456")
	bob := f.signIn("/api/v1/auth/login", "bob@example.test", "bob-pass-456", "")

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

	// A storage cleanup failure leaves the family deleting and non-routable.
	covers := filepath.Join(f.dataDir, "families", famB, "covers")
	if err := os.WriteFile(filepath.Join(covers, "pinned.jpg"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(covers, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(covers, 0o700) })
	path := "/api/v1/families/" + famB
	f.want(http.StatusInternalServerError, "DELETE", path, alice, nil)
	if familyStatus(f.families(alice), famB) != "deleting" {
		t.Fatal("failed cleanup did not leave the family deleting")
	}
	f.want(http.StatusUnauthorized, "GET", "/api/v1/auth/me", bob, nil)
	f.want(http.StatusUnauthorized, "POST", "/api/v1/auth/login", reqAuth{}, map[string]string{"email": "bob@example.test", "password": "bob-pass-456"})
	f.want(http.StatusConflict, "PATCH", path, alice, map[string]string{"status": "active"})

	// Retry finishes cleanup and removes storage and routes.
	if err := os.Chmod(covers, 0o700); err != nil {
		t.Fatal(err)
	}
	f.want(http.StatusNoContent, "DELETE", path, alice, nil)
	if familyStatus(f.families(alice), famB) != "" || slices.Contains(f.familyDirs(), famB) {
		t.Fatal("deleted family remains listed or on disk")
	}
	if _, err := f.control.LookupEmail(context.Background(), "bob@example.test"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("bob email route after delete: %v", err)
	}
	f.want(http.StatusNotFound, "DELETE", path, alice, nil)
	f.want(http.StatusUnauthorized, "GET", "/api/v1/auth/me", bob, nil)

	logs := f.logs.String()
	for _, want := range []string{`"event":"family.delete","outcome":"failure"`, `"event":"family.delete","outcome":"success"`} {
		if !strings.Contains(logs, want) {
			t.Fatalf("audit log lacks %s", want)
		}
	}
}
