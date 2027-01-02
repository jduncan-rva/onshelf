package api

import (
	"errors"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/llm"
)

// testServer wraps a tenant-bound Server with the same security headers,
// cross-origin protection and long-request deadline middleware that
// TenantRouter applies in production.
type testServer struct {
	*Server
	handler http.Handler
	control *db.Control
}

func (ts *testServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	extendLongDeadline(w, r)
	ts.handler.ServeHTTP(w, r)
}

func (ts *testServer) grantInstanceAdmin(t testing.TB, userID string) {
	t.Helper()
	if err := ts.control.SetInstanceAdmin(t.Context(), ts.tenant.family.ID, userID, true); err != nil {
		t.Fatalf("grant instance admin to %s: %v", userID, err)
	}
}

// newTestServer builds a Server bound to an isolated test family and shared
// query embedding and rerank caches so tests exercise the same family-bound
// request path as TenantRouter.
func newTestServer(t testing.TB, cfg Config) *testServer {
	t.Helper()
	dir := t.TempDir()
	control, err := db.OpenControl(filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatalf("open test control db: %v", err)
	}
	t.Cleanup(func() { _ = control.Close() })
	fam, err := control.PublishBootstrap(t.Context(), db.NewID(), "Test Household", "test@example.test", "test-user")
	if err != nil {
		t.Fatalf("create test family: %v", err)
	}
	binding := &familyBinding{
		family:          fam,
		control:         control,
		queryEmbedCache: llm.NewQueryEmbedCache(),
		rerankCache:     llm.NewRerankCache(),
	}
	s := newServer(cfg, newSharedState(cfg.TrustedProxies), newEndpointLimiter(), binding)
	return &testServer{
		Server:  s,
		handler: protect(s.mux, cfg.CookieSecure),
		control: control,
	}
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
