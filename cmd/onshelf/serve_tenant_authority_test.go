package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/audiobookshelf"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/metadata"
	"github.com/jduncan-rva/onshelf/internal/openwarnings"
	"github.com/jduncan-rva/onshelf/internal/tenant"
)

type authorityIdentity struct {
	ID                      string `json:"id"`
	FamilyID                string `json:"family_id"`
	Role                    string `json:"role"`
	IsInstanceAdmin         bool   `json:"is_instance_admin"`
	AllowInstanceAdminRoles bool   `json:"allow_instance_admin_roles"`
}

type authorityCase struct {
	name   string
	method string
	path   string
	body   any
}

func assertAuthorityIdentity(t *testing.T, f *tenantFixture, fam tenantFamily, wantAdmin, wantAllowRoles bool) {
	t.Helper()
	gotGrant, err := f.app.control.IsInstanceAdmin(t.Context(), fam.ID, fam.Admin.ID)
	mustServe(t, err)
	if gotGrant != wantAdmin {
		t.Fatalf("control.IsInstanceAdmin(%s, %s) = %v, want %v", fam.ID, fam.Admin.ID, gotGrant, wantAdmin)
	}
	raw := f.expect(http.StatusOK, http.MethodGet, "/api/v1/auth/me", nil, tenantCreds{cookie: fam.Admin.Cookie})
	var got authorityIdentity
	mustServe(t, json.Unmarshal(raw, &got))
	if got.ID != fam.Admin.ID || got.FamilyID != fam.ID || got.Role != "admin" ||
		got.IsInstanceAdmin != wantAdmin || got.AllowInstanceAdminRoles != wantAllowRoles {
		t.Fatalf("auth/me for %s = %+v, want id=%s family=%s role=admin is_instance_admin=%v allow_roles=%v",
			fam.Admin.Email, got, fam.Admin.ID, fam.ID, wantAdmin, wantAllowRoles)
	}
}

func familySnapshot(t *testing.T, f *tenantFixture) []db.Family {
	t.Helper()
	families, err := f.app.control.ListFamilies(t.Context())
	mustServe(t, err)
	return families
}

func assertABSUnlinked(t *testing.T, f *tenantFixture, label string, creds tenantCreds) {
	t.Helper()
	raw := f.expect(http.StatusOK, http.MethodGet, "/api/v1/audiobookshelf", nil, creds)
	var st audiobookshelf.Status
	mustServe(t, json.Unmarshal(raw, &st))
	if st.Linked || st.ServerURL != "" {
		t.Fatalf("%s: expected unlinked audiobookshelf status, got %+v", label, st)
	}
}

func assertDeniedAllCreds(t *testing.T, f *tenantFixture, label string, u tenantUser, cases []authorityCase, wantSubstr string) {
	t.Helper()
	credSets := []struct {
		name  string
		creds tenantCreds
	}{
		{"cookie", tenantCreds{cookie: u.Cookie}},
		{"bearer", tenantCreds{bearer: u.APIKey}},
	}
	for _, tc := range cases {
		for _, auth := range credSets {
			raw := f.expect(http.StatusForbidden, tc.method, tc.path, tc.body, auth.creds)
			if wantSubstr != "" && !strings.Contains(string(raw), wantSubstr) {
				t.Fatalf("%s %s (%s): body %q missing %q", label, tc.name, auth.name, raw, wantSubstr)
			}
		}
	}
}

func TestServeTenantIntegrationAuthority(t *testing.T) {
	t.Parallel()

	var providerHits atomic.Int32
	providerMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		providerHits.Add(1)
		http.Error(w, "stub", http.StatusTeapot)
	}))
	t.Cleanup(providerMock.Close)

	f := newTenantFixture(t, func(cfg *serveConfig) {
		cfg.router.AllowInstanceAdminRoles = true
	})

	assertAuthorityIdentity(t, f, f.first, true, true)
	assertAuthorityIdentity(t, f, f.second, false, true)

	familiesBefore := familySnapshot(t, f)
	owBefore := f.expect(http.StatusOK, http.MethodGet, "/api/v1/household/openwarnings", nil, tenantCreds{cookie: f.second.Admin.Cookie})
	providers := []string{"llm", "embeddings", "reranker"}
	providerBefore := make(map[string][]byte, len(providers))
	for _, name := range providers {
		providerBefore[name] = f.expect(http.StatusOK, http.MethodGet, "/api/v1/household/"+name, nil, tenantCreds{cookie: f.second.Admin.Cookie})
	}

	const rejectedEmail = "unauth-family@example.test"
	restrictedCases := []authorityCase{
		{"list families", http.MethodGet, "/api/v1/families", nil},
		{"create family", http.MethodPost, "/api/v1/families", map[string]string{
			"name":         "Unauthorized Family",
			"email":        rejectedEmail,
			"display_name": "Unauthorized Admin",
			"password":     tenantTestPassword,
		}},
		{"update family", http.MethodPatch, "/api/v1/families/" + f.first.ID, map[string]string{
			"name":   "Hijacked",
			"status": db.FamilySuspended,
		}},
		{"delete family", http.MethodDelete, "/api/v1/families/" + f.first.ID, nil},
		{"get version", http.MethodGet, "/api/v1/household/version", nil},
		{"check version", http.MethodPost, "/api/v1/household/version/check", nil},
		{"toggle openwarnings", http.MethodPut, "/api/v1/household/openwarnings", map[string]bool{"enabled": false}},
		{"refresh openwarnings", http.MethodPost, "/api/v1/household/openwarnings/refresh", nil},
		{"put llm", http.MethodPut, "/api/v1/household/llm", map[string]any{
			"enabled": true, "base_url": providerMock.URL, "model_id": "m", "api_key": "sk-test",
		}},
		{"test llm", http.MethodPost, "/api/v1/household/llm/test", nil},
		{"put embeddings", http.MethodPut, "/api/v1/household/embeddings", map[string]any{
			"enabled": true, "base_url": providerMock.URL, "model_id": "m", "api_key": "sk-test",
		}},
		{"test embeddings", http.MethodPost, "/api/v1/household/embeddings/test", nil},
		{"put reranker", http.MethodPut, "/api/v1/household/reranker", map[string]any{
			"enabled": true, "base_url": providerMock.URL, "model_id": "m", "api_key": "sk-test",
		}},
		{"test reranker", http.MethodPost, "/api/v1/household/reranker/test", nil},
		{"grant instance admin", http.MethodPut, "/api/v1/families/" + f.second.ID + "/instance-admins/" + f.second.Admin.ID, nil},
		{"revoke instance admin", http.MethodDelete, "/api/v1/families/" + f.first.ID + "/instance-admins/" + f.first.Admin.ID, nil},
	}

	t.Run("family admin denied instance routes", func(t *testing.T) {
		assertDeniedAllCreds(t, f, "family admin", f.second.Admin, restrictedCases, "")

		if got := familySnapshot(t, f); !reflect.DeepEqual(got, familiesBefore) {
			t.Fatalf("families changed after rejected requests: got %+v want %+v", got, familiesBefore)
		}
		if _, err := f.app.control.LookupEmail(t.Context(), rejectedEmail); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("rejected family create routed email %s: err=%v", rejectedEmail, err)
		}
		assertAuthorityIdentity(t, f, f.first, true, true)
		assertAuthorityIdentity(t, f, f.second, false, true)

		if owAfter := f.expect(http.StatusOK, http.MethodGet, "/api/v1/household/openwarnings", nil, tenantCreds{cookie: f.second.Admin.Cookie}); !bytes.Equal(owAfter, owBefore) {
			t.Fatalf("openwarnings changed after rejected toggle: %s -> %s", owBefore, owAfter)
		}
		for _, name := range providers {
			after := f.expect(http.StatusOK, http.MethodGet, "/api/v1/household/"+name, nil, tenantCreds{cookie: f.second.Admin.Cookie})
			if !bytes.Equal(after, providerBefore[name]) {
				t.Fatalf("%s settings changed after rejected requests: %s -> %s", name, providerBefore[name], after)
			}
		}
		if n := providerHits.Load(); n != 0 {
			t.Fatalf("provider mock received %d requests from unauthorized family admin", n)
		}
	})

	t.Run("instance admin controls succeed with gate enabled", func(t *testing.T) {
		owner := tenantCreds{cookie: f.first.Admin.Cookie}
		f.expect(http.StatusOK, http.MethodGet, "/api/v1/families", nil, owner)
		f.expect(http.StatusOK, http.MethodGet, "/api/v1/household/version", nil, owner)
		f.expect(http.StatusServiceUnavailable, http.MethodPost, "/api/v1/household/version/check", nil, owner)
		f.expect(http.StatusOK, http.MethodPut, "/api/v1/household/openwarnings", map[string]bool{"enabled": false}, owner)
		f.expect(http.StatusConflict, http.MethodPost, "/api/v1/household/openwarnings/refresh", nil, owner)

		for _, name := range providers {
			path := "/api/v1/household/" + name
			before := providerHits.Load()
			f.expect(http.StatusOK, http.MethodPut, path, map[string]any{
				"enabled": false, "base_url": providerMock.URL, "model_id": "m",
			}, owner)
			res, body := f.request(http.MethodPost, path+"/test", nil, owner)
			if res.StatusCode == http.StatusForbidden {
				t.Fatalf("instance admin %s test denied: %s", name, body)
			}
			if providerHits.Load() <= before {
				t.Fatalf("instance admin %s test did not reach provider mock", name)
			}
		}

		grantPath := "/api/v1/families/" + f.second.ID + "/instance-admins/" + f.second.Admin.ID
		f.expect(http.StatusNoContent, http.MethodPut, grantPath, nil, owner)
		assertAuthorityIdentity(t, f, f.second, true, true)
		f.expect(http.StatusNoContent, http.MethodDelete, grantPath, nil, owner)
		assertAuthorityIdentity(t, f, f.second, false, true)
	})

	t.Run("audiobookshelf disabled policy", func(t *testing.T) {
		for _, fam := range []tenantFamily{f.first, f.second} {
			creds := tenantCreds{cookie: fam.Admin.Cookie}
			f.expect(http.StatusServiceUnavailable, http.MethodPut, "/api/v1/audiobookshelf", map[string]string{
				"server_url": "https://abs.example.test",
				"token":      "abs-test-token",
			}, creds)
			f.expect(http.StatusServiceUnavailable, http.MethodPost, "/api/v1/audiobookshelf/test", nil, creds)
			f.expect(http.StatusServiceUnavailable, http.MethodPost, "/api/v1/audiobookshelf/sync", nil, creds)
			assertABSUnlinked(t, f, fam.Admin.Email, creds)
		}
	})

	t.Run("audiobookshelf allowlist policy", func(t *testing.T) {
		allowed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "stub", http.StatusTeapot)
		}))
		t.Cleanup(allowed.Close)

		var disallowedHits atomic.Int32
		disallowed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			disallowedHits.Add(1)
			http.Error(w, "stub", http.StatusTeapot)
		}))
		t.Cleanup(disallowed.Close)

		af := newTenantFixture(t, func(cfg *serveConfig) {
			cfg.abs = audiobookshelf.Config{
				AllowedURLsEnv: allowed.URL,
				HTTPClient:     allowed.Client(),
			}
		})
		for _, fam := range []tenantFamily{af.first, af.second} {
			creds := tenantCreds{cookie: fam.Admin.Cookie}
			af.expect(http.StatusBadRequest, http.MethodPut, "/api/v1/audiobookshelf", map[string]string{
				"server_url": disallowed.URL,
				"token":      "abs-test-token",
			}, creds)
			assertABSUnlinked(t, af, fam.Admin.Email, creds)
		}
		if n := disallowedHits.Load(); n != 0 {
			t.Fatalf("disallowed audiobookshelf server received %d requests", n)
		}
		creds := tenantCreds{cookie: af.second.Admin.Cookie}
		af.expect(http.StatusOK, http.MethodPut, "/api/v1/audiobookshelf", map[string]string{
			"server_url": allowed.URL,
			"token":      "abs-test-token",
		}, creds)
		af.expect(http.StatusNoContent, http.MethodDelete, "/api/v1/audiobookshelf", nil, creds)
		assertABSUnlinked(t, af, "after unlink", creds)
	})
}

func TestServeTenantIntegrationAuthorityGateDisabled(t *testing.T) {
	t.Setenv("ONSHELF_ALLOW_INSTANCE_ADMIN_ROLES", "0")
	parsed, err := tenantServeConfig()
	mustServe(t, err)
	if parsed.router.AllowInstanceAdminRoles {
		t.Fatal("tenantServeConfig enabled AllowInstanceAdminRoles with env set to 0")
	}

	f := newTenantFixture(t, func(cfg *serveConfig) {
		*cfg = parsed
		cfg.metadata = metadata.Config{Disabled: true}
		cfg.openWarnings = openwarnings.Config{Disabled: true}
	})

	assertAuthorityIdentity(t, f, f.first, true, false)
	assertAuthorityIdentity(t, f, f.second, false, false)

	cases := []authorityCase{
		{"grant instance admin", http.MethodPut, "/api/v1/families/" + f.second.ID + "/instance-admins/" + f.second.Admin.ID, nil},
		{"revoke instance admin", http.MethodDelete, "/api/v1/families/" + f.first.ID + "/instance-admins/" + f.first.Admin.ID, nil},
	}
	assertDeniedAllCreds(t, f, "gate disabled", f.first.Admin, cases, "disabled")

	assertAuthorityIdentity(t, f, f.first, true, false)
	assertAuthorityIdentity(t, f, f.second, false, false)
}

var providerSettingTables = []string{
	"household_llm_settings",
	"household_embedding_settings",
	"household_reranker_settings",
}

func seedEnabledProviders(t *testing.T, conn *sql.DB) {
	t.Helper()
	for _, table := range providerSettingTables {
		_, err := conn.ExecContext(t.Context(), `
			INSERT INTO `+table+` (id, enabled, base_url, model_id, updated_at)
			VALUES (1, 1, 'https://provider.example/v1', 'm1', 1)
			ON CONFLICT(id) DO UPDATE SET enabled = 1, updated_at = 2
		`)
		mustServe(t, err)
	}
}

func assertProviderDBEnabled(t *testing.T, label string, conn *sql.DB, want int) {
	t.Helper()
	for _, table := range providerSettingTables {
		var enabled int
		mustServe(t, conn.QueryRowContext(t.Context(), `SELECT enabled FROM `+table+` WHERE id = 1`).Scan(&enabled))
		if enabled != want {
			t.Fatalf("%s %s enabled = %d, want %d", label, table, enabled, want)
		}
	}
}

func assertProviderConfigsEnabled(t *testing.T, label string, fam *serveFamily, want bool) {
	t.Helper()
	ctx := t.Context()
	llmCfg, err := fam.LLM.Config(ctx)
	mustServe(t, err)
	if llmCfg.Enabled != want {
		t.Fatalf("%s LLM.Config().Enabled = %v, want %v", label, llmCfg.Enabled, want)
	}
	embCfg, err := fam.Embeddings.Config(ctx)
	mustServe(t, err)
	if embCfg.Enabled != want {
		t.Fatalf("%s Embeddings.Config().Enabled = %v, want %v", label, embCfg.Enabled, want)
	}
	rerankCfg, err := fam.Reranker.Config(ctx)
	mustServe(t, err)
	if rerankCfg.Enabled != want {
		t.Fatalf("%s Reranker.Config().Enabled = %v, want %v", label, rerankCfg.Enabled, want)
	}
}

func expectRetryCapacity(t *testing.T, f *tenantFixture, want int, method, path string, body any, creds tenantCreds) []byte {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		res, raw := f.request(method, path, body, creds)
		if res.StatusCode == want {
			return raw
		}
		if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Retry-After") != "1" || time.Now().After(deadline) {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, res.StatusCode, want, raw)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func assertHTTPProvidersEnabled(t *testing.T, f *tenantFixture, label string, creds tenantCreds, want bool) {
	t.Helper()
	for _, name := range []string{"llm", "embeddings", "reranker"} {
		raw := expectRetryCapacity(t, f, http.StatusOK, http.MethodGet, "/api/v1/household/"+name, nil, creds)
		var st struct {
			Enabled bool `json:"enabled"`
		}
		mustServe(t, json.Unmarshal(raw, &st))
		if st.Enabled != want {
			t.Fatalf("%s %s enabled = %v, want %v (%s)", label, name, st.Enabled, want, raw)
		}
	}
}

func TestServeTenantCachedProviderAuthorityGuard(t *testing.T) {
	t.Parallel()

	t.Run("cached forLease disables revoked family and guards stale enabled writes", func(t *testing.T) {
		t.Parallel()
		dir, ctx := t.TempDir(), t.Context()
		control, err := db.OpenControl(filepath.Join(dir, "control.db"))
		mustServe(t, err)
		t.Cleanup(func() { mustServe(t, control.Close()) })
		pool, err := tenant.NewPool(dir, 2)
		mustServe(t, err)
		t.Cleanup(func() { mustServe(t, pool.Close()) })
		warnings, err := serveWarnings(ctx, control, dir, openwarnings.Config{Disabled: true})
		mustServe(t, err)
		t.Cleanup(func() { mustServe(t, warnings.Close()) })
		families := &serveFamilies{control: control, key: serveTestKey(t), warnings: warnings, wake: func(string) {}}

		famA, err := control.PublishBootstrap(ctx, db.NewID(), "Family A", "a@example.test", "a-admin")
		mustServe(t, err)
		famB, err := publishTestFamily(ctx, control, "Family B")
		mustServe(t, err)
		mustServe(t, control.SetInstanceAdmin(ctx, famB.ID, "b-admin", true))

		leaseA, err := pool.Acquire(famA.ID)
		mustServe(t, err)
		t.Cleanup(func() { mustServe(t, leaseA.Release()) })
		leaseB, err := pool.Acquire(famB.ID)
		mustServe(t, err)
		t.Cleanup(func() { mustServe(t, leaseB.Release()) })

		seedEnabledProviders(t, leaseA.DB)
		seedEnabledProviders(t, leaseB.DB)

		gotA, err := families.forLease(t.Context(), famA.ID, leaseA)
		mustServe(t, err)
		assertProviderDBEnabled(t, "family A initial", leaseA.DB, 1)
		assertProviderConfigsEnabled(t, "family A initial", gotA, true)

		gotB, err := families.forLease(t.Context(), famB.ID, leaseB)
		mustServe(t, err)
		if e := families.entries[famB.ID]; e.conn != leaseB.DB {
			t.Fatalf("expected family B to be cached in serveFamilies")
		}
		assertProviderDBEnabled(t, "family B before revoke", leaseB.DB, 1)
		assertProviderConfigsEnabled(t, "family B before revoke", gotB, true)

		// Revoke family B's last instance-admin grant while its handle stays cached.
		mustServe(t, control.SetInstanceAdmin(ctx, famB.ID, "b-admin", false))

		gotBAfter, err := families.forLease(t.Context(), famB.ID, leaseB)
		mustServe(t, err)
		if gotBAfter != gotB {
			t.Fatalf("expected cached serveFamily reuse on leaseB")
		}
		assertProviderDBEnabled(t, "family B after cached forLease", leaseB.DB, 0)
		assertProviderConfigsEnabled(t, "family B after cached forLease", gotBAfter, false)

		// A stale authorized PUT writing enabled=1 directly still cannot produce an enabled Config.
		seedEnabledProviders(t, leaseB.DB)
		assertProviderDBEnabled(t, "family B stale write", leaseB.DB, 1)
		assertProviderConfigsEnabled(t, "family B after stale write", gotBAfter, false)

		assertProviderCacheIsolation(t, families, famA.ID, leaseA, famB.ID, leaseB)

		gotBAfter, err = families.forLease(ctx, famB.ID, leaseB)
		mustServe(t, err)
		if gotBAfter != gotB {
			t.Fatal("expected cached family reuse after cancelled enforcement")
		}
		assertProviderDBEnabled(t, "family B after stale write cleanup", leaseB.DB, 0)

		// Family A kept its instance admin and stays unaffected.
		assertProviderDBEnabled(t, "family A unaffected", leaseA.DB, 1)
		assertProviderConfigsEnabled(t, "family A unaffected", gotA, true)
	})

	t.Run("cached forLease returns errors instead of cached family", func(t *testing.T) {
		t.Parallel()
		dir, ctx := t.TempDir(), t.Context()
		control, err := db.OpenControl(filepath.Join(dir, "control.db"))
		mustServe(t, err)
		warnings, err := serveWarnings(ctx, control, dir, openwarnings.Config{Disabled: true})
		mustServe(t, err)
		t.Cleanup(func() { mustServe(t, warnings.Close()) })
		families := &serveFamilies{control: control, key: serveTestKey(t), warnings: warnings, wake: func(string) {}}

		famA, err := control.PublishBootstrap(ctx, db.NewID(), "Family A", "a@example.test", "a-admin")
		mustServe(t, err)
		famB, err := publishTestFamily(ctx, control, "Family B")
		mustServe(t, err)
		mustServe(t, control.SetInstanceAdmin(ctx, famB.ID, "b-admin", true))

		connB, err := db.Open(filepath.Join(dir, "b.db"))
		mustServe(t, err)
		leaseB := &tenant.Lease{DB: connB, CoversDir: filepath.Join(dir, "covers-b")}
		if _, err := families.forLease(t.Context(), famB.ID, leaseB); err != nil {
			t.Fatalf("initial forLease: %v", err)
		}

		// Revoke grant and close leaseB.DB so DisableProviders fails on the cached path.
		mustServe(t, control.SetInstanceAdmin(ctx, famB.ID, "b-admin", false))
		mustServe(t, connB.Close())
		if fam, err := families.forLease(t.Context(), famB.ID, leaseB); err == nil || fam != nil {
			t.Fatalf("forLease with failing DisableProviders: got (%v, %v), want (nil, error)", fam, err)
		}

		// Close control so FamilyHasInstanceAdmin fails on the cached path.
		connA, err := db.Open(filepath.Join(dir, "a.db"))
		mustServe(t, err)
		t.Cleanup(func() { _ = connA.Close() })
		leaseA := &tenant.Lease{DB: connA, CoversDir: filepath.Join(dir, "covers-a")}
		if _, err := families.forLease(t.Context(), famA.ID, leaseA); err != nil {
			t.Fatalf("initial forLease A: %v", err)
		}
		mustServe(t, control.Close())
		if fam, err := families.forLease(t.Context(), famA.ID, leaseA); err == nil || fam != nil {
			t.Fatalf("forLease with failing FamilyHasInstanceAdmin: got (%v, %v), want (nil, error)", fam, err)
		}
	})

	t.Run("HTTP self-revoke disables cached family providers", func(t *testing.T) {
		t.Parallel()
		providerMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "stub", http.StatusTeapot)
		}))
		t.Cleanup(providerMock.Close)

		f := newTenantFixture(t, func(cfg *serveConfig) {
			cfg.router.AllowInstanceAdminRoles = true
		})
		owner := tenantCreds{cookie: f.first.Admin.Cookie}
		second := tenantCreds{cookie: f.second.Admin.Cookie}

		for _, name := range []string{"llm", "embeddings", "reranker"} {
			expectRetryCapacity(t, f, http.StatusOK, http.MethodPut, "/api/v1/household/"+name, map[string]any{
				"enabled": true, "base_url": providerMock.URL, "model_id": "m",
			}, owner)
		}
		grantPath := "/api/v1/families/" + f.second.ID + "/instance-admins/" + f.second.Admin.ID
		expectRetryCapacity(t, f, http.StatusNoContent, http.MethodPut, grantPath, nil, owner)

		for _, name := range []string{"llm", "embeddings", "reranker"} {
			expectRetryCapacity(t, f, http.StatusOK, http.MethodPut, "/api/v1/household/"+name, map[string]any{
				"enabled": true, "base_url": providerMock.URL, "model_id": "m",
			}, second)
		}
		assertHTTPProvidersEnabled(t, f, "family B before self-revoke", second, true)

		// Self-revoke keeps family B's DB handle cached in the pool.
		expectRetryCapacity(t, f, http.StatusNoContent, http.MethodDelete, grantPath, nil, second)
		assertHTTPProvidersEnabled(t, f, "family B after self-revoke", second, false)

		// Rejected revoke on family A (sole remaining instance admin) leaves its providers enabled.
		firstGrantPath := "/api/v1/families/" + f.first.ID + "/instance-admins/" + f.first.Admin.ID
		expectRetryCapacity(t, f, http.StatusConflict, http.MethodDelete, firstGrantPath, nil, owner)
		assertHTTPProvidersEnabled(t, f, "family A after rejected revoke", owner, true)
	})
}

// Hold B's only DB connection to park enforcement without blocking the
// registry. A's lease must still get through the cache before B is released.
func assertProviderCacheIsolation(t *testing.T, families *serveFamilies, a string, leaseA *tenant.Lease, b string, leaseB *tenant.Lease) {
	t.Helper()
	held, err := leaseB.DB.Conn(t.Context())
	mustServe(t, err)
	defer func() { mustServe(t, held.Close()) }()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	waitCount := leaseB.DB.Stats().WaitCount
	blocked := make(chan error, 1)
	go func() {
		_, err := families.requestConfig(ctx, b, leaseB)
		blocked <- err
	}()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for leaseB.DB.Stats().WaitCount == waitCount {
		select {
		case err := <-blocked:
			t.Fatalf("family B returned before waiting for its connection: %v", err)
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("family B did not wait for its connection")
		}
	}
	other := make(chan error, 1)
	go func() {
		_, err := families.requestConfig(ctx, a, leaseA)
		other <- err
	}()
	select {
	case err := <-other:
		mustServe(t, err)
	case <-ctx.Done():
		t.Fatal("family A cache path was blocked by family B enforcement")
	}

	cancel()
	select {
	case err := <-blocked:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("family B enforcement returned %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("family B enforcement did not return after cancellation")
	}
}
