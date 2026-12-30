package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/tenant"
)

func TestFamilyLimitMembersAndWorks(t *testing.T) {
	t.Parallel()
	f := newRouterFixture(t, nil)
	f.router.accounts.maxMembers = 2
	f.router.cfg.Family = func(_ context.Context, _ string, lease *tenant.Lease) (Config, error) {
		lib := library.NewStore(lease.DB, lease.CoversDir)
		lib.SetMaxWorks(1)
		return Config{Library: lib}, nil
	}
	admin := f.signIn("/api/v1/auth/setup", "admin@example.test", "password123", "Admin")
	f.addFamily("Other", "other@example.test", "password123")
	other := f.signIn("/api/v1/auth/login", "other@example.test", "password123", "")
	member := map[string]string{"email": "first@example.test", "display_name": "First", "password": "password123"}
	f.want(http.StatusCreated, "POST", "/api/v1/users", admin, member)
	denied := map[string]string{"email": "secret-denied@example.test", "display_name": "Denied", "password": "password123"}
	body := f.want(http.StatusForbidden, "POST", "/api/v1/users", admin, denied)
	if !strings.Contains(string(body), `"family member limit reached"`) {
		t.Fatalf("member denial: %s", body)
	}
	member["email"] = "other-member@example.test"
	f.want(http.StatusCreated, "POST", "/api/v1/users", other, member)
	f.want(http.StatusCreated, "POST", "/api/v1/works", admin, map[string]string{"title": "Existing"})
	body = f.want(http.StatusForbidden, "POST", "/api/v1/works", admin, map[string]string{"title": "Secret Denied Title"})
	if !strings.Contains(string(body), `"family work limit reached"`) {
		t.Fatalf("work denial: %s", body)
	}
	f.want(http.StatusCreated, "POST", "/api/v1/works", other, map[string]string{"title": "Other"})
	req, err := http.NewRequest("POST", f.url+"/api/v1/import/isbns?format=paperback", strings.NewReader("9780441172719"))
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(admin.cookie)
	req.Header.Set("Content-Type", "text/plain")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("import status: %s", res.Status)
	}

	logs := f.logs.String()
	if strings.Count(logs, `"limit":"works"`) != 2 {
		t.Fatalf("expected work and import denial audits: %s", logs)
	}
	for _, want := range []string{`"event":"family_limit"`, `"limit":"members"`, `"limit":"works"`, `"max":2`, `"max":1`, `"family_id":`} {
		if !strings.Contains(logs, want) {
			t.Errorf("audit missing %s: %s", want, logs)
		}
	}
	if strings.Contains(logs, "secret-denied@example.test") || strings.Contains(logs, "Secret Denied Title") {
		t.Fatalf("private data in audit: %s", logs)
	}
}

func TestFamilyLimitMCPMapping(t *testing.T) {
	t.Parallel()
	if err := toolErr("create", library.ErrWorkLimit); !errors.Is(err, library.ErrWorkLimit) || err.Error() != "family work limit reached" {
		t.Fatalf("tool error: %v", err)
	}
}
