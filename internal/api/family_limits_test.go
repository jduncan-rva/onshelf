package api

import (
	"context"
	"encoding/json"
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

func TestFamilyLimitDiscoverWishlist(t *testing.T) {
	t.Parallel()
	f := newRouterFixture(t, nil)
	f.router.cfg.Family = func(_ context.Context, _ string, lease *tenant.Lease) (Config, error) {
		lib := library.NewStore(lease.DB, lease.CoversDir)
		lib.SetMaxWorks(1)
		return Config{Library: lib}, nil
	}
	admin := f.signIn("/api/v1/auth/setup", "admin@example.test", "password123", "Admin")
	f.want(http.StatusCreated, "POST", "/api/v1/works", admin, map[string]string{"title": "Existing"})
	me := f.me(admin)

	// Seed a candidate that would need a new work, then read the family's
	// work count and the caller's rail directly from the family database.
	withFamily := func(fn func(lease *tenant.Lease)) {
		t.Helper()
		lease, err := f.pool.Acquire(me.FamilyID)
		if err != nil {
			t.Fatalf("acquire family: %v", err)
		}
		defer func() { _ = lease.Release() }()
		fn(lease)
	}
	withFamily(func(lease *tenant.Lease) {
		lib := library.NewStore(lease.DB, lease.CoversDir)
		if err := lib.ReplaceDiscoverCandidates(context.Background(), me.ID, []library.DiscoverCandidate{
			{Title: "Dawn", Authors: []string{"Octavia E. Butler"}, OpenLibraryWorkKey: "/works/OL2W", Reason: "More Butler"},
		}, 5, library.DiscoverRequest{}); err != nil {
			t.Fatalf("seed candidate: %v", err)
		}
	})
	var worksBefore int
	withFamily(func(lease *tenant.Lease) {
		if err := lease.DB.QueryRow(`SELECT COUNT(*) FROM works`).Scan(&worksBefore); err != nil {
			t.Fatal(err)
		}
	})
	rail := func() library.DiscoverRail {
		t.Helper()
		var r library.DiscoverRail
		if err := json.Unmarshal(f.want(http.StatusOK, "GET", "/api/v1/discover", admin, nil), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	before := rail()
	if len(before.Candidates) != 1 {
		t.Fatalf("seeded rail: %+v", before)
	}
	candidateID := before.Candidates[0].ID

	body := f.want(http.StatusForbidden, "POST", "/api/v1/discover/"+candidateID+"/wishlist", admin, nil)
	if !strings.Contains(string(body), `"family work limit reached"`) {
		t.Fatalf("wishlist denial: %s", body)
	}
	var denials []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(f.logs.String()), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("audit line %q: %v", line, err)
		}
		if rec["event"] == "family_limit" {
			denials = append(denials, rec)
		}
	}
	if len(denials) != 1 {
		t.Fatalf("family_limit records = %d, want 1: %s", len(denials), f.logs.String())
	}
	if d := denials[0]; d["outcome"] != "denied" || d["limit"] != "works" || d["max"] != float64(1) || d["family_id"] != me.FamilyID {
		t.Fatalf("family_limit audit = %v, want denied works max=1 family %s", d, me.FamilyID)
	}

	var worksAfter int
	withFamily(func(lease *tenant.Lease) {
		if err := lease.DB.QueryRow(`SELECT COUNT(*) FROM works`).Scan(&worksAfter); err != nil {
			t.Fatal(err)
		}
	})
	if worksAfter != worksBefore {
		t.Fatalf("family works changed: %d -> %d", worksBefore, worksAfter)
	}
	after := rail()
	if len(after.Candidates) != 1 || after.Candidates[0].ID != candidateID {
		t.Fatalf("candidate left the rail: %+v", after)
	}
}

func TestFamilyLimitMCPMapping(t *testing.T) {
	t.Parallel()
	if err := toolErr("create", library.ErrWorkLimit); !errors.Is(err, library.ErrWorkLimit) || err.Error() != "family work limit reached" {
		t.Fatalf("tool error: %v", err)
	}
}
