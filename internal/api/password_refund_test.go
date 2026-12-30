package api

import (
	"net/http"
	"testing"
)

// TestPasswordChangeValidationRefunds drives PUT /api/v1/auth/password through
// TenantRouter. Rejected new passwords must neither spend an account or client
// slot nor erase earlier wrong-current-password failures, so each budget still
// reaches its 429 boundary.
func TestPasswordChangeValidationRefunds(t *testing.T) {
	t.Parallel()
	const invalid = "short"
	const valid = "new password"

	// throttled asserts the request is answered 429 with a Retry-After hint.
	throttled := func(t *testing.T, f *routerFixture, a reqAuth, current string) {
		t.Helper()
		res, b := f.do("PUT", "/api/v1/auth/password", a, map[string]string{"current_password": current, "new_password": valid})
		if res.StatusCode != http.StatusTooManyRequests || res.Header.Get("Retry-After") == "" {
			t.Fatalf("status=%d retry-after=%q, want 429 with Retry-After: %s", res.StatusCode, res.Header.Get("Retry-After"), b)
		}
	}
	change := func(t *testing.T, f *routerFixture, a reqAuth, current, next string, want int) {
		t.Helper()
		f.want(want, "PUT", "/api/v1/auth/password", a, map[string]string{"current_password": current, "new_password": next})
	}

	t.Run("account budget", func(t *testing.T) {
		f := newRouterFixture(t, nil)
		admin := f.signIn("/api/v1/auth/setup", "admin@example.test", "password123", "Admin")
		f.want(http.StatusCreated, "POST", "/api/v1/users", admin, map[string]string{"email": "member@example.test", "display_name": "Member", "password": "member password"})
		member := f.signIn("/api/v1/auth/login", "member@example.test", "member password", "")

		for range authAccountFailures - 1 {
			change(t, f, member, "wrong password", valid, http.StatusForbidden)
		}
		for range authAccountFailures + 2 {
			change(t, f, member, "member password", invalid, http.StatusBadRequest)
		}
		// The fifth wrong-current failure is still admitted; the budget then closes.
		change(t, f, member, "wrong password", valid, http.StatusForbidden)
		throttled(t, f, member, "member password")

		// The account budget is per user: the admin is unaffected.
		change(t, f, admin, "password123", valid, http.StatusOK)
	})

	t.Run("client budget", func(t *testing.T) {
		f := newRouterFixture(t, nil)
		admin := f.signIn("/api/v1/auth/setup", "admin@example.test", "password123", "Admin")
		// Requests from the loopback test client are keyed as 127.0.0.1.
		limits := f.router.base.authLimits
		for range authClientFailures - 1 {
			limits.client.reserve("127.0.0.1", limits.now())
		}

		for range authClientFailures + 3 {
			change(t, f, admin, "password123", invalid, http.StatusBadRequest)
		}
		// The last client slot is spent by a real wrong-current failure.
		change(t, f, admin, "wrong password", valid, http.StatusForbidden)
		throttled(t, f, admin, "password123")
	})
}
