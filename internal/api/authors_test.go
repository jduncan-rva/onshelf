package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestAuthorRoutesAuthPrivacyPhotoAndEnrich(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	coversDir := filepath.Join(dir, "covers")
	if err := os.MkdirAll(coversDir, 0o755); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	authStore := auth.NewStore(conn)
	libStore := library.NewStore(conn, coversDir)
	srv := newTestServer(t, Config{Auth: authStore, Library: libStore})

	u1, err := authStore.SetupAdmin(ctx, "alice@example.com", "Alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	_, key1, err := authStore.CreateAPIKey(ctx, u1.ID, "k1")
	if err != nil {
		t.Fatal(err)
	}
	u2, err := authStore.CreateUser(ctx, "bob@example.com", "Bob", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	_, key2, err := authStore.CreateAPIKey(ctx, u2.ID, "k2")
	if err != nil {
		t.Fatal(err)
	}

	w, err := libStore.CreateWork(ctx, u1.ID, library.CreateWorkInput{
		Title:   "The Left Hand of Darkness",
		Authors: []string{"Ursula K. Le Guin"},
		Status:  "read",
		Owned:   false,
	})
	if err != nil {
		t.Fatal(err)
	}
	authorID := w.Authors[0].ID

	photoName := "author-" + authorID + ".jpg"
	// Minimal JPEG header
	photoBytes := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10}
	if err := os.WriteFile(filepath.Join(coversDir, photoName), photoBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := libStore.ApplyAuthorEnrichment(ctx, library.PendingAuthor{ID: authorID}, &library.CandidateAuthor{
		Bio:              "Renowned sci-fi and fantasy writer.",
		ShortDescription: "American author (1929–2018)",
	}, photoName, ""); err != nil {
		t.Fatal(err)
	}

	// Photo route requires auth, hides authors with no visible work, and serves privately.
	photoGet := func(key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/authors/"+authorID+"/photo", nil)
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}
	if rec := photoGet(""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous photo status=%d", rec.Code)
	}
	if rec := photoGet(key2); rec.Code != http.StatusNotFound {
		t.Fatalf("invisible photo status=%d", rec.Code)
	}
	photoRec := photoGet(key1)
	if photoRec.Code != http.StatusOK {
		t.Fatalf("photo status=%d body=%q", photoRec.Code, photoRec.Body.String())
	}
	if got := photoRec.Header().Get("Cache-Control"); got != "private, max-age=86400" {
		t.Fatalf("unexpected Cache-Control %q", got)
	}

	// Unauthenticated detail returns 401.
	unauthRec := httptest.NewRecorder()
	srv.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "/api/v1/authors/"+authorID, nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", unauthRec.Code)
	}

	// Caller u1 gets full author detail.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/authors/"+authorID, nil)
	req.Header.Set("Authorization", "Bearer "+key1)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("get author status=%d body=%q", rec.Code, rec.Body.String())
	}
	var detail library.AuthorDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	if detail.Name != "Ursula K. Le Guin" || !detail.HasPhoto || detail.Bio == "" || len(detail.Works) != 1 {
		t.Fatalf("unexpected detail: %+v", detail)
	}

	// Caller u2 cannot view or trigger enrich on u1-only author.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/authors/" + authorID},
		{http.MethodPost, "/api/v1/authors/" + authorID + "/enrich"},
	} {
		r2 := httptest.NewRequest(tc.method, tc.path, nil)
		r2.Header.Set("Authorization", "Bearer "+key2)
		w2 := httptest.NewRecorder()
		srv.ServeHTTP(w2, r2)
		if w2.Code != http.StatusNotFound {
			t.Fatalf("%s %s for u2: expected 404, got %d", tc.method, tc.path, w2.Code)
		}
	}

	// Once u1 owns a copy, u2 can load the cached photo bytes through household visibility
	// while author detail remains 404 without a personal link.
	if _, err := libStore.AddCopy(ctx, u1.ID, w.ID, library.CopyInput{Format: "hardcover", Quantity: 1}); err != nil {
		t.Fatal(err)
	}
	u2PhotoRec := photoGet(key2)
	if u2PhotoRec.Code != http.StatusOK {
		t.Fatalf("household-owned photo for u2 status=%d body=%q", u2PhotoRec.Code, u2PhotoRec.Body.String())
	}
	if got := u2PhotoRec.Header().Get("Cache-Control"); got != "private, max-age=86400" {
		t.Fatalf("unexpected u2 photo Cache-Control %q", got)
	}
	if !bytes.Equal(u2PhotoRec.Body.Bytes(), photoBytes) {
		t.Fatalf("u2 photo bytes=%x, want %x", u2PhotoRec.Body.Bytes(), photoBytes)
	}
	u2DetailReq := httptest.NewRequest(http.MethodGet, "/api/v1/authors/"+authorID, nil)
	u2DetailReq.Header.Set("Authorization", "Bearer "+key2)
	u2DetailRec := httptest.NewRecorder()
	srv.ServeHTTP(u2DetailRec, u2DetailReq)
	if u2DetailRec.Code != http.StatusNotFound {
		t.Fatalf("GET /api/v1/authors/%s for u2 after u1 copy: expected 404, got %d", authorID, u2DetailRec.Code)
	}

	// Caller u1 queues enrichment refresh.
	enrichReq := httptest.NewRequest(http.MethodPost, "/api/v1/authors/"+authorID+"/enrich", nil)
	enrichReq.Header.Set("Authorization", "Bearer "+key1)
	enrichRec := httptest.NewRecorder()
	srv.ServeHTTP(enrichRec, enrichReq)
	if enrichRec.Code != http.StatusAccepted {
		t.Fatalf("enrich status=%d body=%q", enrichRec.Code, enrichRec.Body.String())
	}
}
