package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/version"
)

func newVersionTestServer(t *testing.T, checker *version.ReleaseChecker) (*Server, *http.Cookie, *http.Cookie) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	srv := newTestServer(Config{
		Auth:           auth.NewStore(conn),
		ReleaseChecker: checker,
	})

	setupReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", strings.NewReader(`{"email":"admin@example.test","display_name":"Admin","password":"password123"}`))
	setupReq.Header.Set("Content-Type", "application/json")
	setupRec := httptest.NewRecorder()
	srv.ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusCreated {
		t.Fatalf("setup admin: %d %s", setupRec.Code, setupRec.Body.String())
	}
	adminCookie := setupRec.Result().Cookies()[0]

	createMember := httptest.NewRequest(http.MethodPost, "/api/v1/users", strings.NewReader(`{"email":"member@example.test","display_name":"Member","password":"password123","role":"member"}`))
	createMember.Header.Set("Content-Type", "application/json")
	createMember.AddCookie(adminCookie)
	memberRec := httptest.NewRecorder()
	srv.ServeHTTP(memberRec, createMember)
	if memberRec.Code != http.StatusCreated {
		t.Fatalf("create member: %d %s", memberRec.Code, memberRec.Body.String())
	}
	loginReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"email":"member@example.test","password":"password123"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	srv.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login member: %d %s", loginRec.Code, loginRec.Body.String())
	}
	memberCookie := loginRec.Result().Cookies()[0]
	return srv, adminCookie, memberCookie
}

func doVersionReq(srv *Server, method, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestHouseholdVersionAPI(t *testing.T) {
	t.Parallel()

	t.Run("auth, GET has zero upstream hits, consecutive POSTs hit upstream each time", func(t *testing.T) {
		t.Parallel()
		var hits atomic.Int32
		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tag_name":"v2026.12.24-newsha","html_url":"https://evil.example/bad"}`))
		}))
		t.Cleanup(gh.Close)

		checker := version.NewReleaseCheckerForTest(gh.URL, gh.Client(), func() version.Info {
			return version.Info{Version: "v2026.12.01-oldsha", Commit: "oldsha", BuildTime: "2026-12-01T00:00:00Z"}
		})
		srv, adminCookie, memberCookie := newVersionTestServer(t, checker)

		for _, tc := range []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/v1/household/version"},
			{http.MethodPost, "/api/v1/household/version/check"},
		} {
			if rec := doVersionReq(srv, tc.method, tc.path, nil); rec.Code != http.StatusUnauthorized {
				t.Fatalf("unauth %s %s: %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
			}
			if rec := doVersionReq(srv, tc.method, tc.path, memberCookie); rec.Code != http.StatusForbidden {
				t.Fatalf("member %s %s: %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
			}
		}

		getRec := doVersionReq(srv, http.MethodGet, "/api/v1/household/version", adminCookie)
		if getRec.Code != http.StatusOK {
			t.Fatalf("admin GET: %d %s", getRec.Code, getRec.Body.String())
		}
		var rawInfo map[string]any
		if err := json.Unmarshal(getRec.Body.Bytes(), &rawInfo); err != nil {
			t.Fatalf("decode GET response: %v", err)
		}
		if len(rawInfo) != 3 || rawInfo["version"] != "v2026.12.01-oldsha" || rawInfo["commit"] != "oldsha" || rawInfo["build_time"] != "2026-12-01T00:00:00Z" {
			t.Fatalf("unexpected GET payload: %v", rawInfo)
		}
		if hits.Load() != 0 {
			t.Fatalf("GET triggered %d upstream hits, want 0", hits.Load())
		}

		wantURL := "https://github.com/jduncan-rva/onshelf/releases/tag/v2026.12.24-newsha"
		for i := 1; i <= 2; i++ {
			rec := doVersionReq(srv, http.MethodPost, "/api/v1/household/version/check", adminCookie)
			if rec.Code != http.StatusOK {
				t.Fatalf("POST check #%d: %d %s", i, rec.Code, rec.Body.String())
			}
			var got version.ReleaseCheckResult
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode POST check #%d: %v", i, err)
			}
			if got.Tag != "v2026.12.24-newsha" || got.URL != wantURL || !got.UpdateAvailable {
				t.Fatalf("POST check #%d payload = %+v", i, got)
			}
			if hits.Load() != int32(i) {
				t.Fatalf("after POST #%d upstream hits = %d, want %d", i, hits.Load(), i)
			}
		}
	})

	t.Run("matching tag returns up to date", func(t *testing.T) {
		t.Parallel()
		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tag_name":"v2026.12.24-abc1234"}`))
		}))
		t.Cleanup(gh.Close)

		checker := version.NewReleaseCheckerForTest(gh.URL, gh.Client(), func() version.Info {
			return version.Info{Version: "v2026.12.24-abc1234", Commit: "abc1234", BuildTime: "2026-12-24T00:00:00Z"}
		})
		srv, adminCookie, _ := newVersionTestServer(t, checker)

		rec := doVersionReq(srv, http.MethodPost, "/api/v1/household/version/check", adminCookie)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST check up-to-date: %d %s", rec.Code, rec.Body.String())
		}
		var got version.ReleaseCheckResult
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if got.Tag != "v2026.12.24-abc1234" || got.UpdateAvailable {
			t.Fatalf("unexpected up-to-date payload: %+v", got)
		}
	})

	t.Run("dev and empty version builds return 409 without upstream hit", func(t *testing.T) {
		t.Parallel()
		var hits atomic.Int32
		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			_, _ = w.Write([]byte(`{"tag_name":"v2026.12.24-abc1234"}`))
		}))
		t.Cleanup(gh.Close)

		for _, ver := range []string{"dev", ""} {
			checker := version.NewReleaseCheckerForTest(gh.URL, gh.Client(), func() version.Info {
				return version.Info{Version: ver, Commit: "unknown", BuildTime: "unknown"}
			})
			srv, adminCookie, _ := newVersionTestServer(t, checker)
			rec := doVersionReq(srv, http.MethodPost, "/api/v1/household/version/check", adminCookie)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"error"`) {
				t.Fatalf("version %q POST check = %d %s, want 409 error JSON", ver, rec.Code, rec.Body.String())
			}
		}
		if hits.Load() != 0 {
			t.Fatalf("dev/empty version triggered %d upstream hits, want 0", hits.Load())
		}
	})

	t.Run("upstream failures return 502 with concise redacted error", func(t *testing.T) {
		t.Parallel()
		const secret = "super-secret-upstream-body"
		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(secret))
		}))
		t.Cleanup(gh.Close)

		checker := version.NewReleaseCheckerForTest(gh.URL, gh.Client(), func() version.Info {
			return version.Info{Version: "v2026.12.01-oldsha", Commit: "oldsha", BuildTime: "2026-12-01T00:00:00Z"}
		})
		srv, adminCookie, _ := newVersionTestServer(t, checker)

		rec := doVersionReq(srv, http.MethodPost, "/api/v1/household/version/check", adminCookie)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("upstream failure = %d %s, want 502", rec.Code, rec.Body.String())
		}
		var errBody map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil || errBody["error"] == "" {
			t.Fatalf("expected error JSON, got %s", rec.Body.String())
		}
		if strings.Contains(errBody["error"], secret) {
			t.Fatalf("502 leaked upstream body: %q", errBody["error"])
		}

		// Closed upstream must also return 502 without leaking internal URL.
		gh.Close()
		rec2 := doVersionReq(srv, http.MethodPost, "/api/v1/household/version/check", adminCookie)
		if rec2.Code != http.StatusBadGateway {
			t.Fatalf("unreachable upstream = %d %s, want 502", rec2.Code, rec2.Body.String())
		}
		if strings.Contains(rec2.Body.String(), gh.URL) {
			t.Fatalf("502 leaked upstream URL: %s", rec2.Body.String())
		}
	})

	t.Run("nil checker returns running version on GET and 503 on POST", func(t *testing.T) {
		t.Parallel()
		srv, adminCookie, _ := newVersionTestServer(t, nil)

		getRec := doVersionReq(srv, http.MethodGet, "/api/v1/household/version", adminCookie)
		if getRec.Code != http.StatusOK || strings.Contains(getRec.Body.String(), `"update"`) {
			t.Fatalf("nil checker GET: %d %s", getRec.Code, getRec.Body.String())
		}
		postRec := doVersionReq(srv, http.MethodPost, "/api/v1/household/version/check", adminCookie)
		if postRec.Code != http.StatusServiceUnavailable || !strings.Contains(postRec.Body.String(), `"error"`) {
			t.Fatalf("nil checker POST: %d %s", postRec.Code, postRec.Body.String())
		}
	})

	t.Run("stalled upstream before and after headers returns redacted 502 and recovers", func(t *testing.T) {
		t.Parallel()
		const (
			clientTimeout = 100 * time.Millisecond
			maxDuration   = 2 * time.Second
			partialSecret = "partial-secret-tag-value"
		)
		for _, tc := range []struct {
			name         string
			afterHeaders bool
		}{
			{name: "before headers", afterHeaders: false},
			{name: "after headers", afterHeaders: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				release := make(chan struct{})
				var hits atomic.Int32
				gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				t.Cleanup(gh.Close)
				t.Cleanup(func() { close(release) })

				client := &http.Client{
					Timeout: clientTimeout,
					CheckRedirect: func(*http.Request, []*http.Request) error {
						return http.ErrUseLastResponse
					},
				}
				checker := version.NewReleaseCheckerForTest(gh.URL, client, func() version.Info {
					return version.Info{Version: "v2026.12.01-oldsha", Commit: "oldsha", BuildTime: "2026-12-01T00:00:00Z"}
				})
				srv, adminCookie, _ := newVersionTestServer(t, checker)

				start := time.Now()
				rec := doVersionReq(srv, http.MethodPost, "/api/v1/household/version/check", adminCookie)
				elapsed := time.Since(start)

				if elapsed >= maxDuration {
					t.Fatalf("stalled POST took %v, want < %v", elapsed, maxDuration)
				}
				if rec.Code != http.StatusBadGateway {
					t.Fatalf("stalled POST = %d %s, want 502", rec.Code, rec.Body.String())
				}
				var errBody map[string]string
				if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil || errBody["error"] == "" {
					t.Fatalf("expected error JSON, got %s", rec.Body.String())
				}
				if errBody["error"] != "GitHub release check timed out" {
					t.Fatalf("502 error = %q, want %q", errBody["error"], "GitHub release check timed out")
				}
				if strings.Contains(rec.Body.String(), gh.URL) || strings.Contains(rec.Body.String(), partialSecret) {
					t.Fatalf("502 leaked upstream details: %s", rec.Body.String())
				}
				if strings.Contains(rec.Body.String(), `"tag"`) || strings.Contains(rec.Body.String(), `"update_available"`) {
					t.Fatalf("502 included release result fields: %s", rec.Body.String())
				}
				if hits.Load() != 1 {
					t.Fatalf("upstream hits after stall = %d, want 1", hits.Load())
				}

				rec2 := doVersionReq(srv, http.MethodPost, "/api/v1/household/version/check", adminCookie)
				if rec2.Code != http.StatusOK {
					t.Fatalf("subsequent healthy POST = %d %s, want 200", rec2.Code, rec2.Body.String())
				}
				var got version.ReleaseCheckResult
				if err := json.Unmarshal(rec2.Body.Bytes(), &got); err != nil {
					t.Fatalf("decode healthy POST: %v", err)
				}
				wantURL := "https://github.com/jduncan-rva/onshelf/releases/tag/v2026.12.24-newsha"
				if got.Tag != "v2026.12.24-newsha" || got.URL != wantURL || !got.UpdateAvailable {
					t.Fatalf("subsequent healthy POST payload = %+v", got)
				}
				if hits.Load() != 2 {
					t.Fatalf("upstream hits after recovery = %d, want 2", hits.Load())
				}
			})
		}
	})
}
