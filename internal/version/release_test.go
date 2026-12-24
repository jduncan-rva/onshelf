package version

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestReleaseCheckerUpdateAndHeaders(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/repos/jduncan-rva/onshelf/releases/latest" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected Authorization header: %q", r.Header.Get("Authorization"))
		}
		if got := r.Header.Get("User-Agent"); got == "" {
			t.Errorf("expected non-empty User-Agent header")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tag_name":"v2026.12.24-newsha","html_url":"https://evil.example/phish"}`))
	}))
	t.Cleanup(srv.Close)

	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	checker := newReleaseChecker(
		srv.URL,
		srv.Client(),
		time.Hour,
		5*time.Minute,
		func() time.Time { return now },
		func() Info {
			return Info{Version: "v2026.12.01-oldsha", Commit: "oldsha", BuildTime: "2026-12-01T00:00:00Z"}
		},
	)

	got := checker.Check(context.Background())
	if got.Version != "v2026.12.01-oldsha" || got.Commit != "oldsha" || got.BuildTime != "2026-12-01T00:00:00Z" {
		t.Fatalf("unexpected info: %+v", got.Info)
	}
	if got.Update == nil {
		t.Fatalf("expected update, got nil")
	}
	if got.Update.Tag != "v2026.12.24-newsha" {
		t.Fatalf("update.tag = %q, want %q", got.Update.Tag, "v2026.12.24-newsha")
	}
	wantURL := "https://github.com/jduncan-rva/onshelf/releases/tag/v2026.12.24-newsha"
	if got.Update.URL != wantURL {
		t.Fatalf("update.url = %q, want %q", got.Update.URL, wantURL)
	}

	// Second call within TTL hits cache.
	now = now.Add(59 * time.Minute)
	got2 := checker.Check(context.Background())
	if got2.Update == nil || got2.Update.Tag != "v2026.12.24-newsha" {
		t.Fatalf("cached check mismatch: %+v", got2)
	}
	if hits.Load() != 1 {
		t.Fatalf("upstream hits within TTL = %d, want 1", hits.Load())
	}

	// Call at TTL expiry refetches.
	now = now.Add(time.Minute)
	_ = checker.Check(context.Background())
	if hits.Load() != 2 {
		t.Fatalf("upstream hits after TTL = %d, want 2", hits.Load())
	}
}

func TestReleaseCheckerMatchingAndDevVersion(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tag_name":"v2026.12.24-abc1234"}`))
	}))
	t.Cleanup(srv.Close)

	// Dev build skips GitHub entirely.
	devChecker := NewReleaseCheckerForTest(srv.URL, srv.Client(), func() Info {
		return Info{Version: "dev", Commit: "unknown", BuildTime: "unknown"}
	})
	if st := devChecker.Check(context.Background()); st.Update != nil || st.Version != "dev" {
		t.Fatalf("dev check = %+v, want version dev and nil update", st)
	}
	if hits.Load() != 0 {
		t.Fatalf("dev build made %d upstream requests, want 0", hits.Load())
	}

	// Exact matching tag yields nil update.
	matchChecker := NewReleaseCheckerForTest(srv.URL, srv.Client(), func() Info {
		return Info{Version: "v2026.12.24-abc1234", Commit: "abc1234", BuildTime: "2026-12-24T00:00:00Z"}
	})
	if st := matchChecker.Check(context.Background()); st.Update != nil {
		t.Fatalf("matching tag update = %+v, want nil", st.Update)
	}

	// No normalization: missing leading "v" counts as differing.
	noVChecker := NewReleaseCheckerForTest(srv.URL, srv.Client(), func() Info {
		return Info{Version: "2026.12.24-abc1234", Commit: "abc1234", BuildTime: "2026-12-24T00:00:00Z"}
	})
	if st := noVChecker.Check(context.Background()); st.Update == nil || st.Update.Tag != "v2026.12.24-abc1234" {
		t.Fatalf("exact equality check update = %+v, want v2026.12.24-abc1234", st.Update)
	}
}

func TestReleaseCheckerEscapesTagInURL(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tag_name":"v2026.12.24/rc 1?x#y"}`))
	}))
	t.Cleanup(srv.Close)

	checker := NewReleaseCheckerForTest(srv.URL, srv.Client(), func() Info {
		return Info{Version: "v2026.12.01-old", Commit: "old", BuildTime: "2026-12-01T00:00:00Z"}
	})
	got := checker.Check(context.Background())
	wantURL := "https://github.com/jduncan-rva/onshelf/releases/tag/v2026.12.24%2Frc%201%3Fx%23y"
	if got.Update == nil || got.Update.URL != wantURL {
		t.Fatalf("update = %+v, want URL %q", got.Update, wantURL)
	}
}

func TestReleaseCheckerFailuresAreCachedAndBounded(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		handler http.HandlerFunc
	}{
		{"rate limit 403", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }},
		{"server error 500", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }},
		{"redirect refused", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/other", http.StatusFound)
		}},
		{"invalid json", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{not json`)) }},
		{"blank tag", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"tag_name":"   "}`)) }},
		{"oversized body", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"tag_name":"v1","pad":"` + strings.Repeat("a", int(maxReleaseBodyBytes)+16) + `"}`))
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				tc.handler(w, r)
			}))
			t.Cleanup(srv.Close)

			now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
			checker := newReleaseChecker(
				srv.URL,
				defaultReleaseHTTPClient(),
				time.Hour,
				10*time.Minute,
				func() time.Time { return now },
				func() Info { return Info{Version: "v2026.12.01-old", Commit: "old", BuildTime: "2026-12-01T00:00:00Z"} },
			)
			if st := checker.Check(context.Background()); st.Update != nil {
				t.Fatalf("expected nil update, got %+v", st.Update)
			}
			now = now.Add(9 * time.Minute)
			if st := checker.Check(context.Background()); st.Update != nil {
				t.Fatalf("expected cached nil update, got %+v", st.Update)
			}
			if hits.Load() != 1 {
				t.Fatalf("upstream hits within failure TTL = %d, want 1", hits.Load())
			}
			now = now.Add(time.Minute)
			_ = checker.Check(context.Background())
			if hits.Load() != 2 {
				t.Fatalf("upstream hits after failure TTL = %d, want 2", hits.Load())
			}
		})
	}
}

func TestReleaseCheckerCoalescesConcurrentRequests(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 {
			close(started)
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tag_name":"v2026.12.24-newsha"}`))
	}))
	t.Cleanup(srv.Close)

	checker := NewReleaseCheckerForTest(srv.URL, srv.Client(), func() Info {
		return Info{Version: "v2026.12.01-oldsha", Commit: "oldsha", BuildTime: "2026-12-01T00:00:00Z"}
	})

	const callers = 8
	results := make([]Status, callers)
	var wg sync.WaitGroup
	wg.Add(callers)

	go func() {
		defer wg.Done()
		results[0] = checker.Check(context.Background())
	}()
	<-started
	for i := 1; i < callers; i++ {
		go func(idx int) {
			defer wg.Done()
			results[idx] = checker.Check(context.Background())
		}(i)
	}
	time.Sleep(25 * time.Millisecond)
	close(release)
	wg.Wait()

	if hits.Load() != 1 {
		t.Fatalf("concurrent callers triggered %d upstream requests, want 1", hits.Load())
	}
	for i, res := range results {
		if res.Update == nil || res.Update.Tag != "v2026.12.24-newsha" {
			t.Fatalf("caller %d got %+v, want update v2026.12.24-newsha", i, res.Update)
		}
	}
}
