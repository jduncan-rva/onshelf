package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/importer"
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

func TestFamilyLimitCompetingMemberCreates(t *testing.T) {
	t.Parallel()
	const competitors = 4
	f := newRouterFixture(t, nil)
	f.router.accounts.maxMembers = 2
	admin := f.signIn("/api/v1/auth/setup", "admin@example.test", "password123", "Admin")
	me := f.me(admin)

	type outcome struct {
		email  string
		status int
		body   []byte
		err    error
	}
	results := make([]outcome, competitors)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range competitors {
		email := fmt.Sprintf("comp-%d@example.test", i)
		payload, err := json.Marshal(map[string]string{
			"email":        email,
			"display_name": fmt.Sprintf("Competitor %d", i),
			"password":     "password123",
		})
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func(idx int, email string, body []byte) {
			defer wg.Done()
			req, err := http.NewRequest("POST", f.url+"/api/v1/users", bytes.NewReader(body))
			if err != nil {
				results[idx] = outcome{email: email, err: err}
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(admin.cookie)
			<-start
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				results[idx] = outcome{email: email, err: err}
				return
			}
			defer res.Body.Close()
			respBody, readErr := io.ReadAll(res.Body)
			results[idx] = outcome{email: email, status: res.StatusCode, body: respBody, err: readErr}
		}(i, email, payload)
	}
	close(start)
	wg.Wait()

	var created, denied []string
	for _, r := range results {
		if r.err != nil {
			t.Fatalf("create %s: %v", r.email, r.err)
		}
		switch r.status {
		case http.StatusCreated:
			created = append(created, r.email)
		case http.StatusForbidden:
			if !strings.Contains(string(r.body), `"family member limit reached"`) {
				t.Fatalf("denied %s unexpected body: %s", r.email, r.body)
			}
			denied = append(denied, r.email)
		default:
			t.Fatalf("create %s status = %d: %s", r.email, r.status, r.body)
		}
	}
	if len(created) != 1 || len(denied) != competitors-1 {
		t.Fatalf("created=%v denied=%v, want 1 created and %d denied", created, denied, competitors-1)
	}

	lease, err := f.pool.Acquire(me.FamilyID)
	if err != nil {
		t.Fatalf("acquire family: %v", err)
	}
	defer func() { _ = lease.Release() }()
	ctx := context.Background()

	var winnerID string
	if err := lease.DB.QueryRowContext(ctx, `SELECT id FROM users WHERE email = ?`, created[0]).Scan(&winnerID); err != nil {
		t.Fatalf("winner local user %s: %v", created[0], err)
	}
	route, err := f.control.LookupEmail(ctx, created[0])
	if err != nil || route != (db.ControlRoute{FamilyID: me.FamilyID, UserID: winnerID}) {
		t.Fatalf("winner route %s = %+v, %v", created[0], route, err)
	}
	for _, email := range denied {
		var id string
		if err := lease.DB.QueryRowContext(ctx, `SELECT id FROM users WHERE email = ?`, email).Scan(&id); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("denied email %s local user = %q, err = %v; want sql.ErrNoRows", email, id, err)
		}
		if route, err := f.control.LookupEmail(ctx, email); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("denied email %s control route = %+v, err = %v; want sql.ErrNoRows", email, route, err)
		}
	}
}

func TestFamilyLimitMCPMapping(t *testing.T) {
	t.Parallel()
	if err := toolErr("create", library.ErrWorkLimit); !errors.Is(err, library.ErrWorkLimit) || err.Error() != "family work limit reached" {
		t.Fatalf("tool error: %v", err)
	}
}

func TestCSVImportFamilyWorkLimit(t *testing.T) {
	t.Parallel()
	formats := []struct {
		path   string
		header string
		row    string
	}{
		{"/api/v1/import/storygraph", "Title,Authors\n", "%s,Writer\n"},
		{"/api/v1/import/goodreads", "Title,Author,Exclusive Shelf\n", "%s,Writer,to-read\n"},
	}
	for _, format := range formats {
		t.Run(format.path, func(t *testing.T) {
			t.Parallel()
			row := func(title string) string { return fmt.Sprintf(format.row, title) }

			t.Run("mixed upload audits one denial without titles", func(t *testing.T) {
				t.Parallel()
				f, admin := familyLimitCSVFixture(t)
				sum := postCSVUpload(t, f, admin, format.path, format.header+row("Secret Denied Title")+row("Kept"))
				if sum.Skipped != 1 || sum.WorksUpdated != 1 || sum.WorksCreated != 0 || len(sum.Errors) != 1 {
					t.Fatalf("summary = %+v", sum)
				}
				logs := f.logs.String()
				if n := strings.Count(logs, `"event":"family_limit"`); n != 1 {
					t.Fatalf("family_limit audits = %d, want 1: %s", n, logs)
				}
				if !strings.Contains(logs, `"limit":"works"`) || strings.Contains(logs, "Secret Denied Title") {
					t.Fatalf("family_limit audit = %s", logs)
				}
			})

			t.Run("matched-only upload writes no audit", func(t *testing.T) {
				t.Parallel()
				f, admin := familyLimitCSVFixture(t)
				sum := postCSVUpload(t, f, admin, format.path, format.header+row("Kept"))
				if sum.Skipped != 0 || len(sum.Errors) != 0 || sum.WorksUpdated != 1 {
					t.Fatalf("summary = %+v", sum)
				}
				if logs := f.logs.String(); strings.Contains(logs, `"event":"family_limit"`) {
					t.Fatalf("unexpected family_limit audit: %s", logs)
				}
			})
		})
	}
}

// familyLimitCSVFixture serves a family capped at one work that already holds "Kept".
func familyLimitCSVFixture(t *testing.T) (*routerFixture, reqAuth) {
	t.Helper()
	f := newRouterFixture(t, nil)
	f.router.cfg.Family = func(_ context.Context, _ string, lease *tenant.Lease) (Config, error) {
		lib := library.NewStore(lease.DB, lease.CoversDir)
		lib.SetMaxWorks(1)
		return Config{Library: lib}, nil
	}
	admin := f.signIn("/api/v1/auth/setup", "admin@example.test", "password123", "Admin")
	f.want(http.StatusCreated, "POST", "/api/v1/works", admin, map[string]any{"title": "Kept", "authors": []string{"Writer"}})
	return f, admin
}

// postCSVUpload sends data as the multipart "file" field and returns the decoded summary.
func postCSVUpload(t *testing.T, f *routerFixture, a reqAuth, path, data string) importer.Summary {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", "library.csv")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, f.url+path, &body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.AddCookie(a.cookie)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("POST %s: %s %s", path, res.Status, b)
	}
	var sum importer.Summary
	if err := json.Unmarshal(b, &sum); err != nil {
		t.Fatal(err)
	}
	return sum
}
