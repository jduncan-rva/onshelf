package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/openwarnings"
)

const (
	envFamilyMaxMembers  = "ONSHELF_FAMILY_MAX_MEMBERS"
	envFamilyMaxWorks    = "ONSHELF_FAMILY_MAX_WORKS"
	envFamilyMaxCoverMiB = "ONSHELF_FAMILY_MAX_COVER_MIB"
)

// setFamilyLimitEnv sets all three caps; an empty value selects the default.
// t.Setenv restores the process environment, so these tests must not run in parallel.
func setFamilyLimitEnv(t *testing.T, members, works, coverMiB string) {
	t.Helper()
	t.Setenv(envFamilyMaxMembers, members)
	t.Setenv(envFamilyMaxWorks, works)
	t.Setenv(envFamilyMaxCoverMiB, coverMiB)
}

func TestServeLimitsDefaults(t *testing.T) {
	setFamilyLimitEnv(t, "", "", "")
	cfg, err := tenantServeConfig()
	mustServe(t, err)
	if cfg.router.MaxFamilyMembers != 50 {
		t.Errorf("members default = %d, want 50", cfg.router.MaxFamilyMembers)
	}
	if cfg.familyMaxWorks != 100000 {
		t.Errorf("works default = %d, want 100000", cfg.familyMaxWorks)
	}
	if want := int64(4096) << 20; cfg.metadata.MaxCoverBytes != want {
		t.Errorf("cover default = %d bytes, want %d", cfg.metadata.MaxCoverBytes, want)
	}
}

func TestServeLimitsZeroIsUnlimited(t *testing.T) {
	setFamilyLimitEnv(t, "0", "0", "0")
	cfg, err := tenantServeConfig()
	mustServe(t, err)
	if cfg.router.MaxFamilyMembers != 0 || cfg.familyMaxWorks != 0 || cfg.metadata.MaxCoverBytes != 0 {
		t.Fatalf("zero caps = members %d works %d cover %d, want all 0",
			cfg.router.MaxFamilyMembers, cfg.familyMaxWorks, cfg.metadata.MaxCoverBytes)
	}
}

func TestServeLimitsRejectInvalid(t *testing.T) {
	tests := []struct {
		name  string
		value string
		vars  [3]string // members, works, cover values; the rest use defaults
	}{
		{envFamilyMaxMembers, "-1", [3]string{"-1", "", ""}},
		{envFamilyMaxMembers, "many", [3]string{"many", "", ""}},
		{envFamilyMaxWorks, "1.5", [3]string{"", "1.5", ""}},
		{envFamilyMaxCoverMiB, "-4", [3]string{"", "", "-4"}},
		{envFamilyMaxCoverMiB, "9999999999999999", [3]string{"", "", "9999999999999999"}},
	}
	for _, tt := range tests {
		t.Run(tt.name+"="+tt.value, func(t *testing.T) {
			setFamilyLimitEnv(t, tt.vars[0], tt.vars[1], tt.vars[2])
			_, err := tenantServeConfig()
			if err == nil || !strings.Contains(err.Error(), tt.name) {
				t.Fatalf("tenantServeConfig() error = %v, want one naming %s", err, tt.name)
			}
		})
	}
}

// The member and work caps must reach the running app through the env wiring.
// The cover cap is only checked as a config value above: the resolver's config
// is unexported and its download path refuses non-public addresses.
func TestServeLimitsFamilyWiring(t *testing.T) {
	setFamilyLimitEnv(t, "1", "1", "1")
	cfg, err := tenantServeConfig()
	mustServe(t, err)
	cfg.metadata.Disabled = true
	cfg.openWarnings = openwarnings.Config{Disabled: true}
	app := startTenantTest(t, t.TempDir(), serveTestKey(t), cfg)
	_, cookie := tenantAdmin(t, app)

	body := tenantRequest(t, app, http.StatusForbidden, "POST", "/users", `{"email":"second@example.test","display_name":"Second","password":"password123"}`, cookie)
	if !strings.Contains(body.Body.String(), "family member limit reached") {
		t.Fatalf("member denial: %s", body.Body)
	}
	tenantRequest(t, app, http.StatusCreated, "POST", "/works", `{"title":"First"}`, cookie)
	body = tenantRequest(t, app, http.StatusForbidden, "POST", "/works", `{"title":"Second"}`, cookie)
	if !strings.Contains(body.Body.String(), "family work limit reached") {
		t.Fatalf("work denial: %s", body.Body)
	}
}

// Each family fills its own member and work budgets; denials leave counts
// unchanged and never consume the other family's budget. Cover enforcement is
// covered by the internal/metadata budget tests (cover denial is not an HTTP error).
func TestServeTenantIntegrationQuotas(t *testing.T) {
	t.Parallel()
	f := newTenantFixture(t, func(cfg *serveConfig) {
		cfg.router.MaxFamilyMembers = 2
		cfg.familyMaxWorks = 2
	})
	workCount := func(fam tenantFamily) int {
		body := f.expect(http.StatusOK, http.MethodGet, "/api/v1/works", nil, tenantCreds{cookie: fam.Admin.Cookie})
		var payload struct {
			Works []json.RawMessage `json:"works"`
		}
		mustServe(t, json.Unmarshal(body, &payload))
		return len(payload.Works)
	}
	deny := func(fam tenantFamily, path string, payload map[string]string, want string) {
		t.Helper()
		res, body := f.request(http.MethodPost, path, payload, tenantCreds{cookie: fam.Admin.Cookie})
		if res.StatusCode != http.StatusForbidden || !strings.Contains(string(body), want) {
			t.Fatalf("%s %s: got %d %s, want 403 containing %q", fam.ID, path, res.StatusCode, body, want)
		}
	}
	for i, fam := range []tenantFamily{f.first, f.second} {
		creds := tenantCreds{cookie: fam.Admin.Cookie}
		f.expect(http.StatusCreated, http.MethodPost, "/api/v1/users", map[string]string{
			"email": fmt.Sprintf("member%d@example.test", i), "display_name": "Member", "password": tenantTestPassword,
		}, creds)
		deny(fam, "/api/v1/users", map[string]string{
			"email": fmt.Sprintf("extra%d@example.test", i), "display_name": "Extra", "password": tenantTestPassword,
		}, "family member limit reached")
		assertUserCount(t, f, fam, 2)

		for _, title := range []string{"One", "Two"} {
			f.expect(http.StatusCreated, http.MethodPost, "/api/v1/works", map[string]string{"title": title}, creds)
		}
		deny(fam, "/api/v1/works", map[string]string{"title": "Three"}, "family work limit reached")
		if got := workCount(fam); got != 2 {
			t.Fatalf("family %s works = %d after denial, want 2", fam.ID, got)
		}
	}
	assertUserCount(t, f, f.first, 2)
}
