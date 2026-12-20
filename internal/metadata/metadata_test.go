package metadata

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestOpenLibraryLookupAndCoverCache(t *testing.T) {
	t.Parallel()
	// Minimal valid 1x1 PNG bytes.
	pngBytes := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
		0xde, 0x00, 0x00, 0x00, 0x0c, 0x49, 0x44, 0x41,
		0x54, 0x08, 0xd7, 0x63, 0xf8, 0xcf, 0xc0, 0x00,
		0x00, 0x03, 0x01, 0x01, 0x00, 0x18, 0xdd, 0x8d,
		0xb0, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e,
		0x44, 0xae, 0x42, 0x60, 0x82,
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/isbn/9780441172719.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"title":"Dune","number_of_pages":658,"publishers":["Ace"],"publish_date":"1965","works":[{"key":"/works/OL893415W"}],"authors":[{"key":"/authors/OL79034A"}]}`))
		case "/works/OL893415W.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"title":"Dune","description":{"value":"Arrakis, desert planet."}}`))
		case "/authors/OL79034A.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"Frank Herbert"}`))
		case "/cover.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case "/bad.html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html>not an image</html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	coversDir := filepath.Join(t.TempDir(), "covers")
	res := NewResolver(Config{
		OpenLibraryBase: srv.URL,
		GoogleBooksBase: srv.URL,
		CoversDir:       coversDir,
		HTTPClient:      srv.Client(),
	})

	cand, err := res.LookupISBN(context.Background(), "978-0-441-17271-9")
	if err != nil {
		t.Fatalf("lookup isbn: %v", err)
	}
	if cand == nil || cand.Title != "Dune" || cand.OpenLibraryWorkKey != "/works/OL893415W" || len(cand.Authors) != 1 || cand.Authors[0] != "Frank Herbert" {
		t.Fatalf("unexpected candidate: %+v", cand)
	}
	if cand.Description != "Arrakis, desert planet." || cand.PageCount == nil || *cand.PageCount != 658 {
		t.Fatalf("missing work/edition fields: %+v", cand)
	}

	name, err := res.DownloadCover(context.Background(), "work123", srv.URL+"/cover.png")
	if err != nil || name != "work123.png" {
		t.Fatalf("expected work123.png, got %q (err=%v)", name, err)
	}
	if _, err := res.DownloadCover(context.Background(), "workbad", srv.URL+"/bad.html"); err == nil {
		t.Fatal("expected non-image cover to be rejected")
	}
}
