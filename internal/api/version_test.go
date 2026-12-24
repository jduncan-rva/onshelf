package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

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

	srv := NewServer(Config{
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

func getHouseholdVersion(srv *Server, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/household/version", nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestHouseholdVersionAPI(t *testing.T) {
	t.Parallel()

	t.Run("auth and update available with caching", func(t *testing.T) {
		t.Parallel()
		var hits atomic.Int32
		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tag_name":"v2026.12.24-newsha","html_url":"https://evil.example/bad"}`))
		}))
		t.Cleanup(gh.Close)

		checker := version.NewReleaseCheckerForTest(gh.URL, gh.Client(), func() version.Info {
			return version.Info{Version: "v2026.12.01-oldsha", Commit: "oldsha", BuildTime: "2026-12-01T00:00:00Z"}
		})
		srv, adminCookie, memberCookie := newVersionTestServer(t, checker)

		if rec := getHouseholdVersion(srv, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauth GET: %d %s", rec.Code, rec.Body.String())
		}
		if rec := getHouseholdVersion(srv, memberCookie); rec.Code != http.StatusForbidden {
			t.Fatalf("member GET: %d %s", rec.Code, rec.Body.String())
		}

		rec := getHouseholdVersion(srv, adminCookie)
		if rec.Code != http.StatusOK {
			t.Fatalf("admin GET: %d %s", rec.Code, rec.Body.String())
		}
		var got version.Status
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if got.Version != "v2026.12.01-oldsha" || got.Commit != "oldsha" || got.BuildTime != "2026-12-01T00:00:00Z" {
			t.Fatalf("unexpected info: %+v", got.Info)
		}
		wantURL := "https://github.com/jduncan-rva/onshelf/releases/tag/v2026.12.24-newsha"
		if got.Update == nil || got.Update.Tag != "v2026.12.24-newsha" || got.Update.URL != wantURL {
			t.Fatalf("unexpected update: %+v", got.Update)
		}

		// Second call within TTL makes no upstream request.
		rec2 := getHouseholdVersion(srv, adminCookie)
		if rec2.Code != http.StatusOK {
			t.Fatalf("second admin GET: %d %s", rec2.Code, rec2.Body.String())
		}
		if hits.Load() != 1 {
			t.Fatalf("upstream hits = %d, want 1", hits.Load())
		}
	})

	t.Run("github error still returns 200 with null update", func(t *testing.T) {
		t.Parallel()
		var hits atomic.Int32
		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		}))
		t.Cleanup(gh.Close)

		checker := version.NewReleaseCheckerForTest(gh.URL, gh.Client(), func() version.Info {
			return version.Info{Version: "v2026.12.01-oldsha", Commit: "oldsha", BuildTime: "2026-12-01T00:00:00Z"}
		})
		srv, adminCookie, _ := newVersionTestServer(t, checker)

		rec := getHouseholdVersion(srv, adminCookie)
		if rec.Code != http.StatusOK {
			t.Fatalf("admin GET on github error: %d %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"update":null`) {
			t.Fatalf("expected explicit null update, got %s", rec.Body.String())
		}
		var got version.Status
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if got.Version != "v2026.12.01-oldsha" || got.Update != nil {
			t.Fatalf("unexpected payload: %+v", got)
		}
		if rec2 := getHouseholdVersion(srv, adminCookie); rec2.Code != http.StatusOK || hits.Load() != 1 {
			t.Fatalf("expected cached failure with 1 hit, code=%d hits=%d", rec2.Code, hits.Load())
		}
	})

	t.Run("matching tag and dev version return null update", func(t *testing.T) {
		t.Parallel()
		var hits atomic.Int32
		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tag_name":"v2026.12.24-abc1234"}`))
		}))
		t.Cleanup(gh.Close)

		devChecker := version.NewReleaseCheckerForTest(gh.URL, gh.Client(), func() version.Info {
			return version.Info{Version: "dev", Commit: "unknown", BuildTime: "unknown"}
		})
		devSrv, devAdmin, _ := newVersionTestServer(t, devChecker)
		devRec := getHouseholdVersion(devSrv, devAdmin)
		if devRec.Code != http.StatusOK || !strings.Contains(devRec.Body.String(), `"update":null`) {
			t.Fatalf("dev GET: %d %s", devRec.Code, devRec.Body.String())
		}
		if hits.Load() != 0 {
			t.Fatalf("dev version triggered %d upstream requests, want 0", hits.Load())
		}

		matchChecker := version.NewReleaseCheckerForTest(gh.URL, gh.Client(), func() version.Info {
			return version.Info{Version: "v2026.12.24-abc1234", Commit: "abc1234", BuildTime: "2026-12-24T00:00:00Z"}
		})
		matchSrv, matchAdmin, _ := newVersionTestServer(t, matchChecker)
		matchRec := getHouseholdVersion(matchSrv, matchAdmin)
		if matchRec.Code != http.StatusOK || !strings.Contains(matchRec.Body.String(), `"update":null`) {
			t.Fatalf("match GET: %d %s", matchRec.Code, matchRec.Body.String())
		}
	})

	t.Run("nil checker returns running version with null update", func(t *testing.T) {
		t.Parallel()
		srv, adminCookie, _ := newVersionTestServer(t, nil)
		rec := getHouseholdVersion(srv, adminCookie)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"update":null`) {
			t.Fatalf("nil checker GET: %d %s", rec.Code, rec.Body.String())
		}
	})
}
