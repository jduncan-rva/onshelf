package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestCatalogRoutesAuthAndHouseholdVisibility(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	authStore := auth.NewStore(conn)
	libStore := library.NewStore(conn, filepath.Join(dir, "covers"))
	srv := newTestServer(t, Config{Auth: authStore, Library: libStore})

	alice, err := authStore.SetupAdmin(ctx, "alice@example.com", "Alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	_, aliceKey, err := authStore.CreateAPIKey(ctx, alice.ID, "alice")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := authStore.CreateUser(ctx, "bob@example.com", "Bob", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	_, bobKey, err := authStore.CreateAPIKey(ctx, bob.ID, "bob")
	if err != nil {
		t.Fatal(err)
	}

	// Each member's unowned work exists only in that member's personal library,
	// so its author and series are private to that member.
	position := 1.0
	for _, in := range []struct {
		owner  string
		title  string
		author string
		series string
		status string
	}{
		{alice.ID, "Alice Book", "Alice Author", "Alice Saga", "read"},
		{bob.ID, "Bob Book", "Bob Author", "Bob Saga", "reading"},
	} {
		if _, err := libStore.CreateWork(ctx, in.owner, library.CreateWorkInput{
			Title:          in.title,
			Authors:        []string{in.author},
			SeriesName:     in.series,
			SeriesPosition: &position,
			Status:         in.status,
		}); err != nil {
			t.Fatal(err)
		}
	}
	aliceSeries := seriesIDByName(t, ctx, libStore, alice.ID, "Alice Saga")
	bobSeries := seriesIDByName(t, ctx, libStore, bob.ID, "Bob Saga")

	get := func(key, path string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	for _, path := range []string{"/api/v1/authors", "/api/v1/series", "/api/v1/series/" + aliceSeries} {
		if rec := get("", path); rec.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous GET %s = %d, want 401", path, rec.Code)
		}
	}

	// Authors: each caller sees only their own private author.
	for _, tc := range []struct {
		name string
		key  string
		want []string
	}{
		{"alice", aliceKey, []string{"Alice Author"}},
		{"bob", bobKey, []string{"Bob Author"}},
	} {
		rec := get(tc.key, "/api/v1/authors")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s authors = %d: %s", tc.name, rec.Code, rec.Body.String())
		}
		var body struct {
			Authors []library.AuthorListItem `json:"authors"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if got := authorNames(body.Authors); !slices.Equal(got, tc.want) {
			t.Fatalf("%s authors = %v, want %v", tc.name, got, tc.want)
		}
	}

	// Series: each caller sees only their own private series.
	for _, tc := range []struct {
		name string
		key  string
		want []string
	}{
		{"alice", aliceKey, []string{"Alice Saga"}},
		{"bob", bobKey, []string{"Bob Saga"}},
	} {
		rec := get(tc.key, "/api/v1/series")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s series = %d: %s", tc.name, rec.Code, rec.Body.String())
		}
		var body struct {
			Series []library.SeriesDetail `json:"series"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if got := seriesNames(body.Series); !slices.Equal(got, tc.want) {
			t.Fatalf("%s series = %v, want %v", tc.name, got, tc.want)
		}
	}

	// Series detail: visible series return 200; unknown and other-member-private series return 404.
	for _, tc := range []struct {
		name   string
		key    string
		id     string
		status int
	}{
		{"alice own", aliceKey, aliceSeries, http.StatusOK},
		{"bob own", bobKey, bobSeries, http.StatusOK},
		{"bob on alice-private", bobKey, aliceSeries, http.StatusNotFound},
		{"alice on bob-private", aliceKey, bobSeries, http.StatusNotFound},
		{"unknown", bobKey, "missing-series-id", http.StatusNotFound},
	} {
		if rec := get(tc.key, "/api/v1/series/"+tc.id); rec.Code != tc.status {
			t.Fatalf("%s GET series %s = %d, want %d: %s", tc.name, tc.id, rec.Code, tc.status, rec.Body.String())
		}
	}
}

func seriesIDByName(t *testing.T, ctx context.Context, store *library.Store, userID, name string) string {
	t.Helper()
	items, err := store.ListSeries(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range items {
		if s.Name == name {
			return s.ID
		}
	}
	t.Fatalf("series %q not visible to %s", name, userID)
	return ""
}

func authorNames(items []library.AuthorListItem) []string {
	out := make([]string, 0, len(items))
	for _, a := range items {
		out = append(out, a.Name)
	}
	return out
}

func seriesNames(items []library.SeriesDetail) []string {
	out := make([]string, 0, len(items))
	for _, s := range items {
		out = append(out, s.Name)
	}
	return out
}
