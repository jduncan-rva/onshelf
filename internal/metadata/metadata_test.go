package metadata

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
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

func TestGenreExtractionSourcesAndHardcoverPrecedence(t *testing.T) {
	t.Parallel()
	var hcGenres string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/isbn/9780441172719.json":
			_, _ = w.Write([]byte(`{"title":"Dune","works":[{"key":"/works/OL893415W"}]}`))
		case "/works/OL893415W.json":
			_, _ = w.Write([]byte(`{"title":"Dune","subjects":["Accessible book","Protected DAISY","In library","Lending library","Large type books","OverDrive","Open Library Staff Picks","Fiction: science fiction","Award=Hugo","Desert -- Ecology","813.54","PS3558.E63","a very long subject with five words","science fiction","sci-fi","Space Opera"]}`))
		case "/books/v1/volumes":
			if strings.Contains(r.URL.RawQuery, "9780553293357") {
				_, _ = w.Write([]byte(`{"items":[{"volumeInfo":{"title":"Foundation","categories":["Fiction / Science Fiction / General","Fiction / Space Opera"]}}]}`))
				return
			}
			http.NotFound(w, r)
		case "/graphql":
			_, _ = w.Write([]byte(`{"data":{"editions":[{"book":{"id":42,"title":"Dune","cached_tags":` + hcGenres + `}}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	res := NewResolver(Config{
		OpenLibraryBase: srv.URL,
		GoogleBooksBase: srv.URL,
		HardcoverURL:    srv.URL + "/graphql",
		HardcoverToken:  "hc-test",
		HTTPClient:      srv.Client(),
	})

	// Hardcover Genre tags empty -> keep cleaned OL subjects.
	hcGenres = `{"Mood":[{"tag":"Tense"}]}`
	cand, err := res.LookupISBN(context.Background(), "9780441172719")
	if err != nil || cand == nil {
		t.Fatalf("OL lookup: cand=%+v err=%v", cand, err)
	}
	wantOL := []string{"Science Fiction", "Sci-Fi", "Space Opera"}
	if !slices.Equal(cand.Genres, wantOL) {
		t.Fatalf("OL genres = %#v, want %#v", cand.Genres, wantOL)
	}

	// Hardcover Genre tags present -> prefer Hardcover top 5 in order.
	hcGenres = `{"Genre":[{"tag":"Science Fiction"},{"tag":"Fantasy"},{"tag":"Classic"},{"tag":"Space Opera"},{"tag":"Adventure"},{"tag":"Sixth Ignored"}]}`
	cand, err = res.LookupISBN(context.Background(), "9780441172719")
	if err != nil || cand == nil {
		t.Fatalf("HC lookup: cand=%+v err=%v", cand, err)
	}
	wantHC := []string{"Science Fiction", "Fantasy", "Classic", "Space Opera", "Adventure"}
	if !slices.Equal(cand.Genres, wantHC) {
		t.Fatalf("HC genres = %#v, want %#v", cand.Genres, wantHC)
	}

	// Google Books fallback splits on " / " and drops "General".
	hcGenres = `null`
	cand, err = res.LookupISBN(context.Background(), "9780553293357")
	if err != nil || cand == nil {
		t.Fatalf("Google lookup: cand=%+v err=%v", cand, err)
	}
	wantGoogle := []string{"Fiction", "Science Fiction", "Space Opera"}
	if !slices.Equal(cand.Genres, wantGoogle) {
		t.Fatalf("Google genres = %#v, want %#v", cand.Genres, wantGoogle)
	}
}
