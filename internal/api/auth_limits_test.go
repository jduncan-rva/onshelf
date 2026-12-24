package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

type limitsEnv struct {
	t     *testing.T
	store *auth.Store
	srv   *Server
	now   time.Time
}

func newLimitsEnv(t *testing.T) *limitsEnv {
	t.Helper()
	conn, err := db.Open(filepath.Join(t.TempDir(), "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	e := &limitsEnv{t: t, store: auth.NewStore(conn), now: time.Now()}
	if _, err := e.store.SetupAdmin(t.Context(), "admin@example.test", "Admin", "admin password"); err != nil {
		t.Fatal(err)
	}
	e.srv = NewServer(Config{Auth: e.store})
	e.srv.authLimits.now = func() time.Time { return e.now }
	return e
}

func (e *limitsEnv) do(method, path, body, remoteAddr string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = remoteAddr
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	e.srv.ServeHTTP(rec, req)
	return rec
}

func (e *limitsEnv) login(email, password, remoteAddr string, want int) *httptest.ResponseRecorder {
	e.t.Helper()
	rec := e.do("POST", "auth/login", fmt.Sprintf(`{"email":%q,"password":%q}`, email, password), remoteAddr, nil)
	if rec.Code != want {
		e.t.Fatalf("login %s from %s = %d, want %d: %s", email, remoteAddr, rec.Code, want, rec.Body.String())
	}
	return rec
}

func expectThrottled(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
	}
	if secs, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || secs < 1 || secs > int(authFailureWindow/time.Second) {
		t.Fatalf("Retry-After = %q", rec.Header().Get("Retry-After"))
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] != authThrottledMessage {
		t.Fatalf("429 body = %s (%v)", rec.Body.String(), err)
	}
}

func TestLoginThrottlesFailuresNotSuccesses(t *testing.T) {
	t.Parallel()
	e := newLimitsEnv(t)
	const peer = "203.0.113.7:4000"

	// Successful sign-ins never consume budget.
	for range authAccountFailures + 2 {
		e.login("admin@example.test", "admin password", peer, http.StatusOK)
	}
	// A success resets the account counter.
	for range authAccountFailures - 1 {
		e.login("admin@example.test", "wrong password", peer, http.StatusUnauthorized)
	}
	e.login(" Admin@Example.test ", "admin password", peer, http.StatusOK)
	for range authAccountFailures {
		e.login("ADMIN@example.test", "wrong password", peer, http.StatusUnauthorized)
	}
	// The account is now throttled from any client, even with the right password.
	expectThrottled(t, e.do("POST", "auth/login", `{"email":"admin@example.test","password":"admin password"}`, "198.51.100.9:1", nil))
	// Other accounts from the same client are unaffected.
	e.login("nobody@example.test", "wrong password", peer, http.StatusUnauthorized)

	e.now = e.now.Add(authFailureWindow)
	e.login("admin@example.test", "admin password", peer, http.StatusOK)
}

func TestLoginThrottlesPerClient(t *testing.T) {
	t.Parallel()
	e := newLimitsEnv(t)
	for i := range authClientFailures {
		e.srv.authLimits.fail(fmt.Sprintf("login:user%d@example.test", i), "203.0.113.7")
	}
	expectThrottled(t, e.do("POST", "auth/login", `{"email":"admin@example.test","password":"admin password"}`, "203.0.113.7:4000", nil))
	// Behind the loopback proxy, the forwarded client is throttled, not the proxy.
	proxied := func(xff string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"email":"admin@example.test","password":"admin password"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", xff)
		req.RemoteAddr = "127.0.0.1:5000"
		rec := httptest.NewRecorder()
		e.srv.ServeHTTP(rec, req)
		return rec
	}
	expectThrottled(t, proxied("10.9.9.9, 203.0.113.7"))
	if rec := proxied("203.0.113.7, 198.51.100.9"); rec.Code != http.StatusOK {
		t.Fatalf("different forwarded client = %d", rec.Code)
	}
	// A spoofed X-Forwarded-For from a non-loopback peer is ignored.
	req := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"email":"admin@example.test","password":"admin password"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-For", "198.51.100.9")
	req.RemoteAddr = "203.0.113.7:4000"
	rec := httptest.NewRecorder()
	e.srv.ServeHTTP(rec, req)
	expectThrottled(t, rec)
}

func TestPasswordChangeThrottlesWrongCurrentPassword(t *testing.T) {
	t.Parallel()
	e := newLimitsEnv(t)
	session := findCookie(e.login("admin@example.test", "admin password", "203.0.113.7:1", http.StatusOK), auth.SessionCookieName)
	change := func(current string) *httptest.ResponseRecorder {
		return e.do("PUT", "auth/password", fmt.Sprintf(`{"current_password":%q,"new_password":"new password"}`, current), "203.0.113.7:1", session)
	}
	for range authAccountFailures {
		if rec := change("wrong password"); rec.Code != http.StatusForbidden {
			t.Fatalf("wrong current password = %d: %s", rec.Code, rec.Body.String())
		}
	}
	expectThrottled(t, change("admin password"))
	e.now = e.now.Add(authFailureWindow)
	if rec := change("admin password"); rec.Code != http.StatusOK {
		t.Fatalf("change after window = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestLoginRevokesPresentedSession(t *testing.T) {
	t.Parallel()
	e := newLimitsEnv(t)
	first := findCookie(e.login("admin@example.test", "admin password", "203.0.113.7:1", http.StatusOK), auth.SessionCookieName)
	rec := e.do("POST", "auth/login", `{"email":"admin@example.test","password":"admin password"}`, "203.0.113.7:1", first)
	second := findCookie(rec, auth.SessionCookieName)
	if rec.Code != http.StatusOK || second == nil || second.Value == first.Value {
		t.Fatalf("re-login = %d cookie=%+v", rec.Code, second)
	}
	if me := e.do("GET", "auth/me", "", "203.0.113.7:1", first); me.Code != http.StatusUnauthorized {
		t.Fatalf("prior session after re-login: auth/me = %d", me.Code)
	}
	if me := e.do("GET", "auth/me", "", "203.0.113.7:1", second); me.Code != http.StatusOK {
		t.Fatalf("new session: auth/me = %d", me.Code)
	}
}

func TestClientAddr(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		remote string
		xff    []string
		want   string
	}{
		{"203.0.113.7:4000", nil, "203.0.113.7"},
		{"203.0.113.7:4000", []string{"198.51.100.9"}, "203.0.113.7"},
		{"10.0.0.2:4000", []string{"198.51.100.9"}, "10.0.0.2"},
		{"127.0.0.1:4000", nil, "127.0.0.1"},
		{"127.0.0.1:4000", []string{"1.1.1.1, 198.51.100.9 "}, "198.51.100.9"},
		{"127.0.0.1:4000", []string{"1.1.1.1", "2.2.2.2"}, "2.2.2.2"},
		{"[::1]:4000", []string{"2001:db8::1"}, "2001:db8::1"},
		{"127.0.0.1:4000", []string{"not-an-ip"}, "127.0.0.1"},
	} {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = tc.remote
		for _, v := range tc.xff {
			req.Header.Add("X-Forwarded-For", v)
		}
		if got := clientAddr(req); got != tc.want {
			t.Errorf("clientAddr(%s, %v) = %q, want %q", tc.remote, tc.xff, got, tc.want)
		}
	}
}

func TestAuthLimiterIsBounded(t *testing.T) {
	t.Parallel()
	l := newAuthLimiter()
	for i := range authMaxTracked + 50 {
		l.fail(fmt.Sprintf("login:%d", i), fmt.Sprintf("client-%d", i))
	}
	if len(l.account.windows) > authMaxTracked || len(l.client.windows) > authMaxTracked {
		t.Fatalf("tracked accounts=%d clients=%d exceed %d", len(l.account.windows), len(l.client.windows), authMaxTracked)
	}

	var releases []func()
	for range authMaxConcurrent {
		release, ok := l.acquire(context.Background())
		if !ok {
			t.Fatal("acquire below the concurrency cap failed")
		}
		releases = append(releases, release)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, ok := l.acquire(ctx); ok {
		t.Fatal("acquire beyond the concurrency cap succeeded")
	}
	for _, release := range releases {
		release()
	}
}
