package metadata

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDownloadCoverSizeLimits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		switch r.URL.Path {
		case "/oversized.png":
			flusher, ok := w.(http.Flusher)
			if !ok {
				http.Error(w, "flushing unsupported", http.StatusInternalServerError)
				return
			}
			// Flushing before writing the rest forces chunked encoding with no Content-Length.
			if _, err := w.Write(testPNG); err != nil {
				return
			}
			flusher.Flush()
			chunk := make([]byte, 64<<10)
			for remaining := maxCoverBytes + 1 - len(testPNG); remaining > 0; {
				n := min(len(chunk), remaining)
				if _, err := w.Write(chunk[:n]); err != nil {
					return
				}
				remaining -= n
			}
		case "/empty.png":
			w.WriteHeader(http.StatusOK)
		case "/valid.png":
			_, _ = w.Write(testPNG)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	coversDir := filepath.Join(t.TempDir(), "covers")
	res := NewResolver(Config{CoversDir: coversDir})
	allowLoopbackCovers(res)

	var sawChunked bool
	base := res.coverClient.Transport
	res.coverClient.Transport = coverTestTransport(func(req *http.Request) (*http.Response, error) {
		resp, err := base.RoundTrip(req)
		if err == nil && req.URL.Path == "/oversized.png" {
			sawChunked = resp.ContentLength == -1 && slices.Contains(resp.TransferEncoding, "chunked")
		}
		return resp, err
	})

	for _, tc := range []struct {
		name   string
		workID string
		path   string
	}{
		{"oversized chunked", "oversized", "/oversized.png"},
		{"empty body", "empty", "/empty.png"},
	} {
		name, err := res.DownloadCover(ctx, tc.workID, srv.URL+tc.path)
		if err == nil || name != "" || !strings.Contains(err.Error(), "out of range") {
			t.Fatalf("%s: name=%q err=%v, want size out-of-range error", tc.name, name, err)
		}
		entries, readErr := os.ReadDir(coversDir)
		if readErr != nil && !os.IsNotExist(readErr) {
			t.Fatalf("%s: read covers dir: %v", tc.name, readErr)
		}
		if len(entries) != 0 {
			t.Fatalf("%s: expected no cached files, got %v", tc.name, entries)
		}
	}
	if !sawChunked {
		t.Fatal("oversized test response was not sent chunked without Content-Length")
	}

	name, err := res.DownloadCover(ctx, "valid", srv.URL+"/valid.png")
	if err != nil || name != "valid.png" {
		t.Fatalf("valid cover: name=%q err=%v", name, err)
	}
	got, err := os.ReadFile(filepath.Join(coversDir, name))
	if err != nil || !slices.Equal(got, testPNG) {
		t.Fatalf("cached bytes mismatch: len=%d err=%v", len(got), err)
	}
}
