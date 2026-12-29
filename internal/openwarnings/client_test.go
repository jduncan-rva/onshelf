package openwarnings

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func assertClientReleasePreserved(t *testing.T, s *Service, f *fixture, version string) {
	t.Helper()
	st := status(t, s)
	if !st.Installed || st.Version != version || st.LastError == "" || st.LastCheckedAt == "" || activeMetaVersion(t, s) != version {
		t.Fatalf("installed release %s not preserved: %+v", version, st)
	}
	dirs := releaseDirs(t, f)
	if len(dirs) != 1 || !strings.HasPrefix(dirs[0], version+"-") {
		t.Fatalf("release dirs = %v, want single %s-* directory", dirs, version)
	}
}

func startUnreachableLocalListener(t *testing.T) (addr string, closeAndCount func() int64) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var accepted atomic.Int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			_ = conn.Close()
		}
	}()
	var once sync.Once
	closeAndCount = func() int64 {
		once.Do(func() {
			_ = ln.Close()
			wg.Wait()
		})
		return accepted.Load()
	}
	t.Cleanup(func() { _ = closeAndCount() })
	return ln.Addr().String(), closeAndCount
}

func TestOpenWarningsClientCrossOriginRedirectBlocked(t *testing.T) {
	t.Parallel()
	localAddr, closeAndCount := startUnreachableLocalListener(t)

	cases := []struct {
		name      string
		target    string
		checkConn bool
	}{
		{name: "loopback", target: "https://" + localAddr + "/" + artifactManifest, checkConn: true},
		{name: "private rfc1918", target: "https://10.255.255.1/" + artifactManifest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			var originHits atomic.Int64
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				originHits.Add(1)
				http.Redirect(w, r, tc.target, http.StatusFound)
			}))
			t.Cleanup(origin.Close)

			// No HTTPClient override: exercises real newHTTPClient(base, true, nil).
			s := f.service(t, Config{BaseURL: origin.URL})
			err := s.SyncNow(context.Background())
			if !errors.Is(err, ErrSyncFailed) || !strings.Contains(err.Error(), "not allowed") {
				t.Fatalf("SyncNow err = %v, want ErrSyncFailed with address guard rejection", err)
			}
			if got := status(t, s).LastError; !strings.Contains(got, "not allowed") {
				t.Fatalf("LastError = %q, want address guard rejection", got)
			}
			if got := originHits.Load(); got != 1 {
				t.Fatalf("origin hits = %d, want 1", got)
			}
			if tc.checkConn {
				if got := closeAndCount(); got != 0 {
					t.Fatalf("disallowed local listener accepted %d connections, want 0", got)
				}
			}
		})
	}
}

func redirectChainHandler(rel *release, hits map[string]*atomic.Int64) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if c, ok := hits[r.URL.Path]; ok {
			c.Add(1)
		}
		if r.URL.Path == "/"+artifactManifest {
			http.Redirect(w, r, "/hop/1", http.StatusFound)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/hop/") {
			hop, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/hop/"))
			if err == nil && hop < maxRedirects {
				http.Redirect(w, r, "/hop/"+strconv.Itoa(hop+1), http.StatusFound)
				return
			}
			if err == nil && hop == maxRedirects {
				_ = json.NewEncoder(w).Encode(rel.manifest)
				return
			}
		}
		http.NotFound(w, r)
	}
}

func non200ArtifactHandler(rel *release, failName string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == failName {
			http.Error(w, "upstream unavailable", http.StatusServiceUnavailable)
			return
		}
		if name == artifactManifest {
			_ = json.NewEncoder(w).Encode(rel.manifest)
			return
		}
		body, ok := rel.files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}
}

func TestOpenWarningsClientSyncFailuresPreserveInstalled(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	v1 := newRelease(t, "1.0.0")
	v2 := newRelease(t, "2.0.0")

	var mu sync.Mutex
	handler := non200ArtifactHandler(v1, "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		h := handler
		mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(srv.Close)

	setHandler := func(h http.HandlerFunc) {
		mu.Lock()
		handler = h
		mu.Unlock()
	}

	s := f.service(t, Config{BaseURL: srv.URL})
	if err := s.SyncNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	if activeMetaVersion(t, s) != "1.0.0" {
		t.Fatalf("initial dataset not installed")
	}

	t.Run("redirect cap", func(t *testing.T) {
		hits := map[string]*atomic.Int64{
			"/hop/4": {},
			"/hop/5": {},
		}
		setHandler(redirectChainHandler(v2, hits))
		err := s.SyncNow(context.Background())
		if !errors.Is(err, ErrSyncFailed) || !strings.Contains(err.Error(), "too many OpenWarnings redirects") {
			t.Fatalf("err = %v, want redirect cap failure", err)
		}
		if hits["/hop/4"].Load() != 1 || hits["/hop/5"].Load() != 0 {
			t.Fatalf("hop counts: hop4=%d hop5=%d, want hop4=1 hop5=0", hits["/hop/4"].Load(), hits["/hop/5"].Load())
		}
		assertClientReleasePreserved(t, s, f, "1.0.0")
	})

	t.Run("manifest body cap", func(t *testing.T) {
		var artifactHits atomic.Int64
		oversized := []byte("{" + strings.Repeat(" ", maxManifestBytes))
		setHandler(func(w http.ResponseWriter, r *http.Request) {
			if strings.TrimPrefix(r.URL.Path, "/") != artifactManifest {
				artifactHits.Add(1)
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(oversized)
		})
		err := s.SyncNow(context.Background())
		if !errors.Is(err, ErrSyncFailed) || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("err = %v, want manifest size cap failure", err)
		}
		if artifactHits.Load() != 0 {
			t.Fatalf("unexpected artifact requests after oversized manifest: %d", artifactHits.Load())
		}
		assertClientReleasePreserved(t, s, f, "1.0.0")
	})

	for _, name := range []string{artifactManifest, artifactTaxonomy, artifactNotice, artifactSQLiteGz} {
		t.Run("non-200 "+name, func(t *testing.T) {
			setHandler(non200ArtifactHandler(v2, name))
			err := s.SyncNow(context.Background())
			if !errors.Is(err, ErrSyncFailed) || !strings.Contains(err.Error(), "HTTP 503") {
				t.Fatalf("err = %v, want HTTP 503 failure for %s", err, name)
			}
			assertClientReleasePreserved(t, s, f, "1.0.0")
		})
	}
}

func TestOpenWarningsClientOptionalSQLiteOmitted(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	rel := newRelease(t, "1.0.0")
	filtered := rel.manifest.Artifacts[:0]
	removed := false
	for _, a := range rel.manifest.Artifacts {
		if a.Name == artifactSQLite {
			removed = true
			continue
		}
		filtered = append(filtered, a)
	}
	if !removed {
		t.Fatalf("fixture release did not include optional %s entry", artifactSQLite)
	}
	rel.manifest.Artifacts = filtered

	_, srv := newMirror(t, rel)
	s := f.service(t, Config{BaseURL: srv.URL})
	if err := s.SyncNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := status(t, s)
	if !st.Installed || st.Version != "1.0.0" || st.TaxonomySource != "dataset" || st.TaxonomyVersion != "tax-1.0.0" {
		t.Fatalf("status = %+v", st)
	}
	if s.Taxonomy().Version != "tax-1.0.0" || activeMetaVersion(t, s) != "1.0.0" {
		t.Fatal("dataset taxonomy or SQLite DB not active")
	}
	var works int
	err := s.WithReadDB(context.Background(), func(conn *sql.DB) error {
		return conn.QueryRow(`SELECT COUNT(*) FROM works`).Scan(&works)
	})
	if err != nil || works != 1 {
		t.Fatalf("works count = %d, err = %v; want 1, nil", works, err)
	}
}

func TestOpenWarningsClientWriteLimitedNonExactCap(t *testing.T) {
	t.Parallel()
	const limit int64 = 16
	dir := t.TempDir()

	cases := []struct {
		name    string
		payload []byte
		wantErr bool
	}{
		{name: "under cap", payload: bytes.Repeat([]byte("a"), int(limit-1))},
		{name: "at cap", payload: bytes.Repeat([]byte("b"), int(limit))},
		{name: "over cap", payload: bytes.Repeat([]byte("c"), int(limit+1)), wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dst := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "_"))
			gotSum, err := writeLimited(dst, bytes.NewReader(tc.payload), limit, false)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "size mismatch") {
					t.Fatalf("writeLimited err = %v, want size mismatch", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("writeLimited unexpected err = %v", err)
			}
			if wantSum := sum(tc.payload); gotSum != wantSum {
				t.Fatalf("sha256 = %s, want %s", gotSum, wantSum)
			}
			raw, err := os.ReadFile(dst)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(raw, tc.payload) {
				t.Fatalf("written bytes mismatch: got %d bytes, want %d", len(raw), len(tc.payload))
			}
		})
	}
}
