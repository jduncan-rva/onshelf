package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
)

// limitsEnv drives the routed sign-in and password routes against the
// router's shared auth limiter with a controllable clock.
type limitsEnv struct {
	t      *testing.T
	router *TenantRouter
	limits *authLimiter
	now    time.Time
}

func newLimitsEnv(t *testing.T) *limitsEnv {
	t.Helper()
	f := newRouterFixture(t, nil)
	e := &limitsEnv{t: t, router: f.router, limits: f.router.base.authLimits, now: time.Now()}
	e.limits.now = func() time.Time { return e.now }
	if rec := e.do("POST", "auth/setup", `{"email":"admin@example.test","display_name":"Admin","password":"admin password"}`, "192.0.2.1:1", nil); rec.Code != http.StatusCreated {
		t.Fatalf("setup = %d: %s", rec.Code, rec.Body.String())
	}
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
	e.router.ServeHTTP(rec, req)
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
	if n := e.limits.client.windows["203.0.113.7"].count; n != 0 {
		t.Fatalf("client budget after successes = %d, want 0", n)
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

	// The success reset the account but kept the client's failures.
	if n := e.limits.client.windows["203.0.113.7"].count; n != 2*authAccountFailures {
		t.Fatalf("client budget = %d, want %d", n, 2*authAccountFailures)
	}

	e.now = e.now.Add(authFailureWindow)
	e.login("admin@example.test", "admin password", peer, http.StatusOK)
}

// concurrentCodes fires n requests at once and tallies their status codes.
func concurrentCodes(n int, do func() *httptest.ResponseRecorder) map[int]int {
	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		codes = map[int]int{}
	)
	start := make(chan struct{})
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			rec := do()
			mu.Lock()
			codes[rec.Code]++
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	return codes
}

func TestAuthConcurrentFailuresStayWithinAccountBudget(t *testing.T) {
	t.Parallel()
	e := newLimitsEnv(t)
	const n = 4 * authAccountFailures
	login := concurrentCodes(n, func() *httptest.ResponseRecorder {
		return e.do("POST", "auth/login", `{"email":"admin@example.test","password":"wrong password"}`, "203.0.113.7:1", nil)
	})
	if login[http.StatusUnauthorized] != authAccountFailures || login[http.StatusTooManyRequests] != n-authAccountFailures {
		t.Fatalf("concurrent wrong logins = %v, want %d verified and the rest 429", login, authAccountFailures)
	}

	e.now = e.now.Add(authFailureWindow)
	session := findCookie(e.login("admin@example.test", "admin password", "198.51.100.9:1", http.StatusOK), auth.SessionCookieName)
	change := concurrentCodes(n, func() *httptest.ResponseRecorder {
		return e.do("PUT", "auth/password", `{"current_password":"wrong password","new_password":"new password"}`, "198.51.100.9:1", session)
	})
	if change[http.StatusForbidden] != authAccountFailures || change[http.StatusTooManyRequests] != n-authAccountFailures {
		t.Fatalf("concurrent wrong password changes = %v, want %d verified and the rest 429", change, authAccountFailures)
	}
}

func TestLoginThrottlesPerClient(t *testing.T) {
	t.Parallel()
	e := newLimitsEnv(t)
	for i := range authClientFailures {
		e.limits.client.reserve("203.0.113.7", e.now)
		e.limits.account.reserve(fmt.Sprintf("login:user%d@example.test", i), e.now)
	}
	expectThrottled(t, e.do("POST", "auth/login", `{"email":"admin@example.test","password":"admin password"}`, "203.0.113.7:4000", nil))
	// Behind the loopback proxy, the forwarded client is throttled, not the proxy.
	proxied := func(xff string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"email":"admin@example.test","password":"admin password"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", xff)
		req.RemoteAddr = "127.0.0.1:5000"
		rec := httptest.NewRecorder()
		e.router.ServeHTTP(rec, req)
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
	e.router.ServeHTTP(rec, req)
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

func TestFailedLoginKeepsPresentedSession(t *testing.T) {
	t.Parallel()
	e := newLimitsEnv(t)
	session := findCookie(e.login("admin@example.test", "admin password", "203.0.113.7:1", http.StatusOK), auth.SessionCookieName)
	rec := e.do("POST", "auth/login", `{"email":"admin@example.test","password":"wrong password"}`, "203.0.113.7:1", session)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("failed login with live session = %d, want 401: %s", rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.SessionCookieName {
			t.Fatalf("failed login set session cookie %+v", c)
		}
	}
	me := e.do("GET", "auth/me", "", "203.0.113.7:1", session)
	if me.Code != http.StatusOK {
		t.Fatalf("original session after failed login: auth/me = %d", me.Code)
	}
	var body struct {
		Email string `json:"email"`
	}
	if err := json.Unmarshal(me.Body.Bytes(), &body); err != nil || body.Email != "admin@example.test" {
		t.Fatalf("auth/me body = %s (%v)", me.Body.String(), err)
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
		if got := clientAddr(req, nil); got != tc.want {
			t.Errorf("clientAddr(%s, %v) = %q, want %q", tc.remote, tc.xff, got, tc.want)
		}
	}
}

func TestAuthLimiterIsBounded(t *testing.T) {
	t.Parallel()
	l := newAuthLimiter(nil)
	for i := range authMaxTracked + 50 {
		l.account.reserve(fmt.Sprintf("login:%d", i), time.Now())
		l.client.reserve(fmt.Sprintf("client-%d", i), time.Now())
	}
	if len(l.account.windows) > authMaxTracked || len(l.client.windows) > authMaxTracked {
		t.Fatalf("tracked accounts=%d clients=%d exceed %d", len(l.account.windows), len(l.client.windows), authMaxTracked)
	}

	var finishes []func(error, bool)
	for i := range authMaxConcurrent {
		req := httptest.NewRequest("POST", "/", nil)
		finish, ok := l.begin(httptest.NewRecorder(), req, fmt.Sprintf("slot:%d", i))
		if !ok {
			t.Fatal("begin below the concurrency cap failed")
		}
		finishes = append(finishes, finish)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	rec := httptest.NewRecorder()
	if _, ok := l.begin(rec, httptest.NewRequestWithContext(ctx, "POST", "/", nil), "slot:extra"); ok || rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("begin beyond the concurrency cap: ok=%v code=%d body=%q", ok, rec.Code, rec.Body.String())
	}
	for _, finish := range finishes {
		finish(nil, false)
	}
}

func TestTrustedProxies(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"10.0.0.0/33", "nope", "10.0.0.1,,10.0.0.2"} {
		if _, err := ParseTrustedProxies(value); err == nil {
			t.Errorf("ParseTrustedProxies(%q) error = %v", value, err)
		}
	}
	prefixes, err := ParseTrustedProxies(" 10.0.0.0/8, 192.0.2.1, ::ffff:192.0.2.2 ")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		remote string
		xff    []string
		want   string
	}{
		{"10.0.0.2:80", []string{"198.51.100.1, 203.0.113.5", "192.0.2.1, 10.0.0.3"}, "203.0.113.5"},
		{"10.0.0.2:80", []string{"198.51.100.1, bad, 10.0.0.3"}, "10.0.0.2"},
		{"10.0.0.2:80", []string{"192.0.2.1, ::ffff:192.0.2.2"}, "10.0.0.2"},
		{"203.0.113.1:80", []string{"198.51.100.1"}, "203.0.113.1"},
		{"10.0.0.2:80", []string{"::ffff:198.51.100.1"}, "198.51.100.1"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tc.remote
		for _, value := range tc.xff {
			r.Header.Add("X-Forwarded-For", value)
		}
		if got := clientAddr(r, prefixes); got != tc.want {
			t.Errorf("clientAddr(%q, %v) = %q, want %q", tc.remote, tc.xff, got, tc.want)
		}
	}
}
