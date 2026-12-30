package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
)

func TestDiscoverREST(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	dir := t.TempDir()
	lib := library.NewStore(f.conn, filepath.Join(dir, "covers"))
	var notified atomic.Int32
	srv := newTestServer(t, Config{
		Auth:     auth.NewStore(f.conn),
		Library:  lib,
		Resolver: metadata.NewResolver(metadata.Config{Disabled: true}),
	})
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := WithWorkerWake(r.Context(), func() { notified.Add(1) })
		srv.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(hs.Close)
	f.url = hs.URL

	var adminID string
	if err := f.conn.QueryRow(`SELECT id FROM users WHERE email = 'alex@example.test'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := lib.ReplaceDiscoverCandidates(ctx, adminID, []library.DiscoverCandidate{
		{Title: "Parable of the Sower", Authors: []string{"Octavia E. Butler"}, OpenLibraryWorkKey: "/works/OL1W", Reason: "Matches your taste"},
		{Title: "Dawn", Authors: []string{"Octavia E. Butler"}, OpenLibraryWorkKey: "/works/OL2W", Reason: "More Butler"},
	}, 5, library.DiscoverRequest{}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	seeded, err := lib.GetDiscoverRail(ctx, adminID)
	if err != nil {
		t.Fatalf("seed rail: %v", err)
	}
	cands := seeded.Candidates

	get := func(key string) library.DiscoverRail {
		t.Helper()
		res, b := f.restAs(key, "GET", "/api/v1/discover", nil)
		if res.StatusCode != 200 {
			t.Fatalf("get: %d %s", res.StatusCode, b)
		}
		var r library.DiscoverRail
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := get(f.adminKey); len(r.Candidates) != 2 || r.Candidates[0].Title != "Parable of the Sower" {
		t.Fatalf("admin rail: %+v", r)
	}
	if r := get(f.memberKey); len(r.Candidates) != 0 {
		t.Fatalf("member leak: %+v", r)
	}

	// Cross-user candidate IDs are 404.
	for _, act := range []string{"dismiss", "wishlist"} {
		if res, b := f.restAs(f.memberKey, "POST", "/api/v1/discover/"+cands[0].ID+"/"+act, nil); res.StatusCode != 404 {
			t.Fatalf("member %s: %d %s", act, res.StatusCode, b)
		}
	}

	// Refresh queues pending, keeps candidates, and notifies.
	profileBeforeRefresh, err := lib.GetDiscoverProfile(ctx, adminID)
	if err != nil {
		t.Fatalf("profile before refresh: %v", err)
	}
	if res, b := f.restAs(f.adminKey, "POST", "/api/v1/discover/refresh", nil); res.StatusCode != 202 {
		t.Fatalf("refresh: %d %s", res.StatusCode, b)
	}
	if notified.Load() != 1 {
		t.Fatalf("notify = %d", notified.Load())
	}
	if r := get(f.adminKey); r.Status != "pending" || len(r.Candidates) != 2 {
		t.Fatalf("after refresh: %+v", r)
	}
	// A stale worker completion that did not observe this refresh must leave it pending.
	if err := lib.SetDiscoverStatus(ctx, adminID, library.DiscoverStatusUnavailable, "stale run", 5, profileBeforeRefresh.Request); err != nil {
		t.Fatalf("stale status write: %v", err)
	}
	if r := get(f.adminKey); r.Status != "pending" || len(r.Candidates) != 2 {
		t.Fatalf("after stale completion: %+v", r)
	}

	// Dismiss.
	if res, b := f.restAs(f.adminKey, "POST", "/api/v1/discover/"+cands[1].ID+"/dismiss", nil); res.StatusCode != 204 {
		t.Fatalf("dismiss: %d %s", res.StatusCode, b)
	}
	if res, _ := f.restAs(f.adminKey, "POST", "/api/v1/discover/"+cands[1].ID+"/dismiss", nil); res.StatusCode != 404 {
		t.Fatalf("re-dismiss: %d", res.StatusCode)
	}

	// Wishlist lands as not-owned TBR.
	res, b := f.restAs(f.adminKey, "POST", "/api/v1/discover/"+cands[0].ID+"/wishlist", nil)
	if res.StatusCode != 200 {
		t.Fatalf("wishlist: %d %s", res.StatusCode, b)
	}
	var w library.WorkDetail
	if err := json.Unmarshal(b, &w); err != nil {
		t.Fatal(err)
	}
	if w.Title != "Parable of the Sower" || w.UserBook.Status != "tbr" || w.Owned {
		t.Fatalf("wishlisted work: %+v", w)
	}
	if r := get(f.adminKey); len(r.Candidates) != 0 {
		t.Fatalf("candidates remain: %+v", r)
	}
}

func TestDiscoverOpenAPIRoutes(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"  /discover:", "  /discover/refresh:", "  /discover/{id}/dismiss:", "  /discover/{id}/wishlist:"} {
		if !strings.Contains(string(b), p) {
			t.Fatalf("openapi missing %q", p)
		}
	}
}
