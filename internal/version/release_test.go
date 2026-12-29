package version

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestReleaseCheckerLiveHeadersAndNoCache(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != latestReleasePath {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected Authorization header: %q", r.Header.Get("Authorization"))
		}
		if got := r.Header.Get("User-Agent"); got == "" {
			t.Errorf("expected non-empty User-Agent header")
		}
		if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
			t.Errorf("Accept = %q, want application/vnd.github+json", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tag_name":"v2026.12.24-newsha","html_url":"https://evil.example/phish"}`))
	}))
	t.Cleanup(srv.Close)

	checker := NewReleaseCheckerForTest(srv.URL, srv.Client(), func() Info {
		return Info{Version: "v2026.12.01-oldsha", Commit: "oldsha", BuildTime: "2026-12-01T00:00:00Z"}
	})

	got, err := checker.Check(context.Background())
	if err != nil {
		t.Fatalf("first Check error: %v", err)
	}
	wantURL := "https://github.com/jduncan-rva/onshelf/releases/tag/v2026.12.24-newsha"
	if got.Tag != "v2026.12.24-newsha" || got.URL != wantURL || !got.UpdateAvailable {
		t.Fatalf("unexpected result: %+v", got)
	}

	got2, err := checker.Check(context.Background())
	if err != nil {
		t.Fatalf("second Check error: %v", err)
	}
	if got2 != got {
		t.Fatalf("second result = %+v, want %+v", got2, got)
	}
	if hits.Load() != 2 {
		t.Fatalf("upstream hits = %d, want 2", hits.Load())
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

	for _, ver := range []string{"dev", ""} {
		checker := NewReleaseCheckerForTest(srv.URL, srv.Client(), func() Info {
			return Info{Version: ver, Commit: "unknown", BuildTime: "unknown"}
		})
		if _, err := checker.Check(context.Background()); !errors.Is(err, ErrDevBuild) {
			t.Fatalf("version %q error = %v, want ErrDevBuild", ver, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("dev/empty builds made %d upstream requests, want 0", hits.Load())
	}

	matchChecker := NewReleaseCheckerForTest(srv.URL, srv.Client(), func() Info {
		return Info{Version: "v2026.12.24-abc1234", Commit: "abc1234", BuildTime: "2026-12-24T00:00:00Z"}
	})
	matchRes, err := matchChecker.Check(context.Background())
	if err != nil {
		t.Fatalf("matching Check error: %v", err)
	}
	if matchRes.UpdateAvailable || matchRes.Tag != "v2026.12.24-abc1234" {
		t.Fatalf("matching result = %+v, want up to date", matchRes)
	}

	// Exact equality: missing leading "v" counts as differing.
	noVChecker := NewReleaseCheckerForTest(srv.URL, srv.Client(), func() Info {
		return Info{Version: "2026.12.24-abc1234", Commit: "abc1234", BuildTime: "2026-12-24T00:00:00Z"}
	})
	noVRes, err := noVChecker.Check(context.Background())
	if err != nil {
		t.Fatalf("exact equality Check error: %v", err)
	}
	if !noVRes.UpdateAvailable || noVRes.Tag != "v2026.12.24-abc1234" {
		t.Fatalf("exact equality result = %+v, want update_available=true", noVRes)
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
	got, err := checker.Check(context.Background())
	if err != nil {
		t.Fatalf("Check error: %v", err)
	}
	wantURL := "https://github.com/jduncan-rva/onshelf/releases/tag/v2026.12.24%2Frc%201%3Fx%23y"
	if got.URL != wantURL {
		t.Fatalf("url = %q, want %q", got.URL, wantURL)
	}
}

func TestReleaseCheckerErrorsAreRedactedAndUncached(t *testing.T) {
	t.Parallel()

	const leaked = "upstream-secret-body-token"
	tests := []struct {
		name    string
		handler http.HandlerFunc
	}{
		{"rate limit 403", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(leaked))
		}},
		{"server error 500", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(leaked))
		}},
		{"redirect refused", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/other", http.StatusFound)
		}},
		{"invalid json", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{not json ` + leaked))
		}},
		{"blank tag", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"tag_name":"   "}`))
		}},
		{"missing tag", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"name":"v1"}`))
		}},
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

			checker := NewReleaseCheckerForTest(srv.URL, defaultReleaseHTTPClient(), func() Info {
				return Info{Version: "v2026.12.01-old", Commit: "old", BuildTime: "2026-12-01T00:00:00Z"}
			})

			for i := 1; i <= 2; i++ {
				_, err := checker.Check(context.Background())
				if err == nil {
					t.Fatalf("call %d: expected error, got nil", i)
				}
				var upErr *UpstreamError
				if !errors.As(err, &upErr) {
					t.Fatalf("call %d: expected *UpstreamError, got %T: %v", i, err, err)
				}
				if strings.Contains(upErr.Message, leaked) || strings.Contains(err.Error(), leaked) {
					t.Fatalf("call %d: error leaked upstream body: %v", i, err)
				}
				if hits.Load() != int32(i) {
					t.Fatalf("call %d: upstream hits = %d, want %d", i, hits.Load(), i)
				}
			}
		})
	}
}

func TestReleaseCheckerUnreachable(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.Close()

	checker := NewReleaseCheckerForTest(srv.URL, defaultReleaseHTTPClient(), func() Info {
		return Info{Version: "v2026.12.01-old", Commit: "old", BuildTime: "2026-12-01T00:00:00Z"}
	})
	_, err := checker.Check(context.Background())
	if err == nil {
		t.Fatal("expected error for unreachable upstream, got nil")
	}
	var upErr *UpstreamError
	if !errors.As(err, &upErr) {
		t.Fatalf("expected *UpstreamError, got %T: %v", err, err)
	}
	if strings.Contains(upErr.Message, srv.URL) {
		t.Fatalf("client message leaked upstream URL: %q", upErr.Message)
	}
}

func TestReleaseCheckerStalledUpstream(t *testing.T) {
	t.Parallel()

	const (
		clientTimeout = 100 * time.Millisecond
		maxDuration   = 2 * time.Second
		partialSecret = "partial-secret-tag-value"
	)

	tests := []struct {
		name         string
		afterHeaders bool
	}{
		{name: "stall before headers", afterHeaders: false},
		{name: "stall after headers", afterHeaders: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			release := make(chan struct{})
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if hits.Add(1) == 1 {
					if tc.afterHeaders {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusOK)
						_, _ = w.Write([]byte(`{"tag_name":"` + partialSecret))
						if f, ok := w.(http.Flusher); ok {
							f.Flush()
						}
					}
					select {
					case <-r.Context().Done():
					case <-release:
					}
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"tag_name":"v2026.12.24-newsha"}`))
			}))
			t.Cleanup(srv.Close)
			t.Cleanup(func() { close(release) })

			client := &http.Client{
				Timeout: clientTimeout,
				CheckRedirect: func(*http.Request, []*http.Request) error {
					return http.ErrUseLastResponse
				},
			}
			checker := NewReleaseCheckerForTest(srv.URL, client, func() Info {
				return Info{Version: "v2026.12.01-oldsha", Commit: "oldsha", BuildTime: "2026-12-01T00:00:00Z"}
			})

			start := time.Now()
			res, err := checker.Check(context.Background())
			elapsed := time.Since(start)

			if elapsed >= maxDuration {
				t.Fatalf("stalled check took %v, want < %v", elapsed, maxDuration)
			}
			if res != (ReleaseCheckResult{}) {
				t.Fatalf("expected zero ReleaseCheckResult on stall, got %+v", res)
			}
			if err == nil {
				t.Fatal("expected error on stalled upstream, got nil")
			}
			var upErr *UpstreamError
			if !errors.As(err, &upErr) {
				t.Fatalf("expected *UpstreamError, got %T: %v", err, err)
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expected context.DeadlineExceeded in error chain, got %T: %v", err, err)
			}
			if upErr.Message != "GitHub release check timed out" {
				t.Fatalf("UpstreamError.Message = %q, want %q (cause: %v)", upErr.Message, "GitHub release check timed out", upErr.Cause)
			}
			if strings.Contains(upErr.Message, srv.URL) || strings.Contains(upErr.Message, partialSecret) {
				t.Fatalf("UpstreamError.Message leaked upstream details: %q", upErr.Message)
			}
			if hits.Load() != 1 {
				t.Fatalf("upstream hits after stall = %d, want 1", hits.Load())
			}

			got, err := checker.Check(context.Background())
			if err != nil {
				t.Fatalf("subsequent healthy Check error: %v", err)
			}
			wantURL := "https://github.com/jduncan-rva/onshelf/releases/tag/v2026.12.24-newsha"
			if got.Tag != "v2026.12.24-newsha" || got.URL != wantURL || !got.UpdateAvailable {
				t.Fatalf("subsequent healthy result = %+v", got)
			}
			if hits.Load() != 2 {
				t.Fatalf("upstream hits after recovery = %d, want 2", hits.Load())
			}
		})
	}
}
