package api

import (
	"errors"
	"net/http"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
)

// newTestServer builds a standalone Server with fresh shared state, mirroring
// production wiring without a tenant family binding.
func newTestServer(cfg Config) *Server {
	return newServer(cfg, newSharedState(cfg.TrustedProxies), newEndpointLimiter(), nil)
}

// sessionCookieFor issues a real session for an existing user through the
// auth store and returns it as the session cookie the server expects. It
// fails the test on issuance error so fixtures never run with a bogus cookie.
func sessionCookieFor(t testing.TB, store *auth.Store, userID string) *http.Cookie {
	t.Helper()
	token, expires, err := store.CreateSession(t.Context(), userID)
	if err != nil {
		t.Fatalf("create session for user %s: %v", userID, err)
	}
	return &http.Cookie{Name: auth.SessionCookieName, Value: token, Path: "/", Expires: expires}
}

// errBody is a request body whose every read fails, for exercising the
// body-read-error path of request guards.
type errBody struct{}

func (errBody) Read([]byte) (int, error) { return 0, errors.New("body read failed") }

func (errBody) Close() error { return nil }
