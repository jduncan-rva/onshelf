package main

import (
	"database/sql"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/db"
)

func TestServeTenantIntegrationLifecycle(t *testing.T) {
	t.Parallel()
	f := newTenantFixture(t)
	// Exercise the sweep input directly without a background pass competing
	// with requests for the single pool slot.
	f.app.coordinator.Stop()
	target, survivor := f.second, f.first
	path := "/api/v1/families/" + target.ID
	survivorCreds := tenantCreds{cookie: survivor.Admin.Cookie}
	const survivorTitle = "Surviving catalog sentinel"
	f.seedWork(survivor, survivorTitle)

	ctx := t.Context()
	control := f.app.control
	// Authorize the leased delete through the target itself: resolving a
	// different family's administrator would require a second pool slot.
	mustServe(t, control.SetInstanceAdmin(ctx, target.ID, target.Admin.ID, true))
	const issuer, subject = "https://identity.example.test", "target-admin"
	mustServe(t, control.WithSSORoute(ctx, issuer, subject, target.ID, target.Admin.ID, nil))

	assertLeasedTenantDeleteConflict(t, f, target, path)
	assertTenantLifecycleIdentity(t, f, target, issuer, subject, true)

	f.expect(http.StatusOK, http.MethodPatch, path, map[string]string{"status": db.FamilySuspended}, survivorCreds)
	assertSuspendedTenantCredentials(t, f, target)
	ids, err := f.app.activeFamilies(ctx)
	mustServe(t, err)
	if !slices.Equal(ids, []string{survivor.ID}) {
		t.Fatalf("active sweep families = %v, want only %s", ids, survivor.ID)
	}
	f.expect(http.StatusOK, http.MethodGet, "/api/v1/auth/me", nil, survivorCreds)

	f.expect(http.StatusNoContent, http.MethodDelete, path, nil, survivorCreds)
	dir := filepath.Dir(f.familyDBPath(target.ID))
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted family storage %s: stat returned %v, want not exist", dir, err)
	}
	if _, err := control.Family(ctx, target.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleted family registry lookup: %v, want no rows", err)
	}
	assertTenantLifecycleIdentity(t, f, target, issuer, subject, false)

	works := f.expect(http.StatusOK, http.MethodGet, "/api/v1/works", nil, survivorCreds)
	if !strings.Contains(string(works), survivorTitle) {
		t.Fatalf("surviving catalog lost its work: %s", works)
	}
	res, body := f.login(survivor.Admin.Email, tenantTestPassword)
	if res.StatusCode != http.StatusOK || !hasSessionCookie(res) {
		t.Fatalf("surviving admin login: status %d, body %s", res.StatusCode, body)
	}
}

func assertLeasedTenantDeleteConflict(t *testing.T, f *tenantFixture, target tenantFamily, path string) {
	t.Helper()
	control := f.app.control
	before, lease, err := f.app.pool.AcquireActive(t.Context(), control, target.ID)
	mustServe(t, err)
	defer func() { mustServe(t, lease.Release()) }()

	cover := filepath.Join(lease.CoversDir, "sentinel.jpg")
	const contents = "target cover sentinel"
	mustServe(t, os.WriteFile(cover, []byte(contents), 0o600))
	f.expect(http.StatusConflict, http.MethodDelete, path, nil, tenantCreds{cookie: target.Admin.Cookie})

	after, err := control.Family(t.Context(), target.ID)
	mustServe(t, err)
	if after != before {
		t.Fatalf("leased delete changed family: before %+v, after %+v", before, after)
	}
	_, err = os.Stat(f.familyDBPath(target.ID))
	mustServe(t, err)
	got, err := os.ReadFile(cover)
	mustServe(t, err)
	if string(got) != contents {
		t.Fatalf("leased delete changed cover: got %q, want %q", got, contents)
	}
}

func assertSuspendedTenantCredentials(t *testing.T, f *tenantFixture, target tenantFamily) {
	t.Helper()
	key := tenantCreds{bearer: target.Admin.APIKey}
	for _, creds := range []tenantCreds{{cookie: target.Admin.Cookie}, key} {
		res, body := f.request(http.MethodGet, "/api/v1/auth/me", nil, creds)
		assertUnauthorizedNoData(t, "suspended REST", res, body, target.Admin.Email)
	}
	res, body := f.mcpCall(key, "tools/list", map[string]any{})
	assertUnauthorizedNoData(t, "suspended MCP", res, body, target.Admin.Email)
	res, body = f.login(target.Admin.Email, tenantTestPassword)
	assertUnauthorizedNoData(t, "suspended login", res, body, target.Admin.Email)
}

func assertTenantLifecycleIdentity(t *testing.T, f *tenantFixture, target tenantFamily, issuer, subject string, present bool) {
	t.Helper()
	ctx := t.Context()
	control := f.app.control
	checkRoute := func(label string, route db.ControlRoute, err error) {
		t.Helper()
		want := db.ControlRoute{FamilyID: target.ID, UserID: target.Admin.ID}
		if present && (err != nil || route != want) {
			t.Fatalf("%s route: got %+v, %v; want %+v", label, route, err, want)
		}
		if !present && !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("%s route after delete: got %+v, %v; want no rows", label, route, err)
		}
	}
	route, err := control.LookupEmail(ctx, target.Admin.Email)
	checkRoute("email", route, err)
	route, err = control.LookupSSO(ctx, issuer, subject)
	checkRoute("SSO", route, err)
	granted, err := control.IsInstanceAdmin(ctx, target.ID, target.Admin.ID)
	mustServe(t, err)
	if granted != present {
		t.Fatalf("target instance admin grant = %v, want %v", granted, present)
	}
}
