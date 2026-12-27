package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/audiobookshelf"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/metadata"
	"github.com/jduncan-rva/onshelf/internal/openwarnings"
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
