package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
	"github.com/jduncan-rva/onshelf/internal/tenant"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type routerFixture struct {
	t       *testing.T
	url     string
	router  *TenantRouter
	dataDir string
	control *db.Control
	pool    *tenant.Pool
	logs    *lockedBuffer

	mu    sync.Mutex
	wakes []string
}

// newRouterFixture serves a TenantRouter over a capacity-one pool, so any
// leaked request lease makes the next request for another family fail.
func newRouterFixture(t *testing.T, sso *auth.SSOProvider) *routerFixture {
	t.Helper()
	return newRouterFixtureCap(t, sso, 1)
}

// newRouterFixtureCap is newRouterFixture over a pool of the given capacity,
// for tests that stage several families at once.
func newRouterFixtureCap(t *testing.T, sso *auth.SSOProvider, capacity int) *routerFixture {
	t.Helper()
	dir := t.TempDir()
	control, err := db.OpenControl(filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatalf("open control: %v", err)
	}
	t.Cleanup(func() { _ = control.Close() })
	pool, err := tenant.NewPool(dir, capacity)
	if err != nil {
		t.Fatalf("new pool: %v", err)
	}
	t.Cleanup(func() {
		if err := pool.Close(); err != nil {
			t.Errorf("close pool: %v", err)
		}
	})
	f := &routerFixture{t: t, dataDir: dir, control: control, pool: pool, logs: &lockedBuffer{}}
	router, err := NewTenantRouter(TenantRouterConfig{
		Control: control,
		Pool:    pool,
		Family: func(_ context.Context, _ string, lease *tenant.Lease) (Config, error) {
			return Config{Library: library.NewStore(lease.DB, lease.CoversDir)}, nil
		},
		Wake: func(id string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.wakes = append(f.wakes, id)
		},
		AuditLogger: slog.New(slog.NewJSONHandler(f.logs, nil)),
		Resolver:    metadata.NewResolver(metadata.Config{Disabled: true}),
		SSO:         sso,
	})
	if err != nil {
		t.Fatalf("new tenant router: %v", err)
	}
	hs := httptest.NewServer(router)
	t.Cleanup(hs.Close)
	f.url, f.router = hs.URL, router
	return f
}

type reqAuth struct {
	cookie *http.Cookie
	bearer string
}

func (f *routerFixture) do(method, path string, a reqAuth, body any) (*http.Response, []byte) {
	f.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req, _ := http.NewRequest(method, f.url+path, &buf)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if a.cookie != nil {
		req.AddCookie(a.cookie)
	}
	if a.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+a.bearer)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, b
}

func (f *routerFixture) want(status int, method, path string, a reqAuth, body any) []byte {
	f.t.Helper()
	res, b := f.do(method, path, a, body)
	if res.StatusCode != status {
		f.t.Fatalf("%s %s = %d, want %d: %s", method, path, res.StatusCode, status, b)
	}
	return b
}

func (f *routerFixture) signIn(path, email, password, name string) reqAuth {
	f.t.Helper()
	body := map[string]string{"email": email, "password": password}
	status := http.StatusOK
	if name != "" {
		body["display_name"], status = name, http.StatusCreated
	}
	res, b := f.do("POST", path, reqAuth{}, body)
	if res.StatusCode != status {
		f.t.Fatalf("%s %s = %d: %s", path, email, res.StatusCode, b)
	}
	for _, c := range res.Cookies() {
		if c.Name == auth.SessionCookieName {
			return reqAuth{cookie: c}
		}
	}
	f.t.Fatalf("%s %s set no session cookie", path, email)
	return reqAuth{}
}

func (f *routerFixture) apiKey(a reqAuth) string {
	f.t.Helper()
	var out struct{ Token string }
	_ = json.Unmarshal(f.want(http.StatusCreated, "POST", "/api/v1/api-keys", a, map[string]string{"name": "k"}), &out)
	return out.Token
}

// publishTestFamily publishes an active family under a unique owner email so
// fixtures never collide on routes.
func publishTestFamily(ctx context.Context, c *db.Control, name string) (db.Family, error) {
	id := db.NewID()
	return c.PublishFamily(ctx, id, name, id+"@example.test", "owner-"+id)
}

// addFamily registers a second family with a local admin that holds no
// instance grant.
func (f *routerFixture) addFamily(name, email, password string) string {
	f.t.Helper()
	ctx := context.Background()
	fam, err := publishTestFamily(ctx, f.control, name)
	if err != nil {
		f.t.Fatalf("create family: %v", err)
	}
	lease, err := f.pool.Acquire(fam.ID)
	if err != nil {
		f.t.Fatalf("acquire family: %v", err)
	}
	defer func() { _ = lease.Release() }()
	store, err := auth.NewFamilyStore(lease.DB, fam.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	u, err := store.SetupAdmin(ctx, email, name+" Admin", password)
	if err != nil {
		f.t.Fatalf("setup family admin: %v", err)
	}
	if err := f.control.RegisterEmail(ctx, u.Email, fam.ID, u.ID); err != nil {
		f.t.Fatalf("register email: %v", err)
	}
	return fam.ID
}

// linkSSO links a local user to a provider subject in its family and routes
// the subject to it in control.db.
func (f *routerFixture) linkSSO(familyID string, u userJSON, provider, subject string) {
	f.t.Helper()
	ctx := context.Background()
	lease, err := f.pool.Acquire(familyID)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = lease.Release() }()
	id := auth.SSOIdentity{Provider: provider, Subject: subject, Email: u.Email, DisplayName: "Linked", Role: "member"}
	if _, err := auth.NewStore(lease.DB).LinkSSOIdentity(ctx, id, u.ID, auth.SSOPolicy{AllowEmailLinking: true}); err != nil {
		f.t.Fatalf("link local sso: %v", err)
	}
	if err := f.control.WithSSORoute(ctx, provider, subject, familyID, u.ID, nil); err != nil {
		f.t.Fatalf("register sso route: %v", err)
	}
}

func (f *routerFixture) familyDirs() []string {
	f.t.Helper()
	entries, err := os.ReadDir(filepath.Join(f.dataDir, "families"))
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

type userJSON struct {
	ID                      string `json:"id"`
	Email                   string `json:"email"`
	Role                    string `json:"role"`
	FamilyID                string `json:"family_id"`
	FamilyName              string `json:"family_name"`
	IsInstanceAdmin         bool   `json:"is_instance_admin"`
	AllowInstanceAdminRoles bool   `json:"allow_instance_admin_roles"`
}

func (f *routerFixture) me(a reqAuth) userJSON {
	f.t.Helper()
	var u userJSON
	if err := json.Unmarshal(f.want(http.StatusOK, "GET", "/api/v1/auth/me", a, nil), &u); err != nil {
		f.t.Fatal(err)
	}
	return u
}

// forgedSecret is a well-formed native token secret of n bytes.
func forgedSecret(n int) string { return base64.RawURLEncoding.EncodeToString(make([]byte, n)) }

func TestTenantRouterServesZeroFamilyRegistry(t *testing.T) {
	t.Parallel()
	f := newRouterFixture(t, nil)

	var health map[string]any
	_ = json.Unmarshal(f.want(http.StatusOK, "GET", "/api/v1/health", reqAuth{}, nil), &health)
	if health["status"] != "ok" {
		t.Fatalf("health = %v", health)
	}
	f.want(http.StatusOK, "GET", "/api/v1/openapi.yaml", reqAuth{}, nil)
	f.want(http.StatusOK, "GET", "/", reqAuth{}, nil)
	f.want(http.StatusNotFound, "GET", "/api/v1/no-such-route", reqAuth{}, nil)

	var status map[string]any
	_ = json.Unmarshal(f.want(http.StatusOK, "GET", "/api/v1/auth/status", reqAuth{}, nil), &status)
	if status["needs_setup"] != true || status["authenticated"] != false || status["user"] != nil || status["sso_enabled"] != false {
		t.Fatalf("zero-family status = %v", status)
	}

	unknown := db.NewID()
	forgedKey := apiKeyPrefix + unknown + "_" + forgedSecret(24)
	forgedCookie := &http.Cookie{Name: auth.SessionCookieName, Value: "f." + unknown + "." + forgedSecret(32)}
	f.want(http.StatusUnauthorized, "GET", "/api/v1/works", reqAuth{}, nil)
	f.want(http.StatusUnauthorized, "GET", "/api/v1/works", reqAuth{bearer: forgedKey}, nil)
	f.want(http.StatusUnauthorized, "GET", "/api/v1/works", reqAuth{cookie: forgedCookie}, nil)
	f.want(http.StatusUnauthorized, "POST", "/api/v1/mcp", reqAuth{bearer: forgedKey}, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	f.want(http.StatusUnauthorized, "POST", "/api/v1/auth/login", reqAuth{}, map[string]string{"email": "nobody@example.test", "password": "password123"})
	if dirs := f.familyDirs(); len(dirs) != 0 {
		t.Fatalf("anonymous and forged requests created family storage: %v", dirs)
	}
}

func TestTenantRouterIsolatesFamilies(t *testing.T) {
	t.Parallel()
	f := newRouterFixture(t, nil)
	alice := f.signIn("/api/v1/auth/setup", "alice@example.test", "alice-pass-123", "Alice")
	famA := f.me(alice).FamilyID
	famB := f.addFamily("Bob Family", "bob@example.test", "bob-pass-456")
	bob := f.signIn("/api/v1/auth/login", "bob@example.test", "bob-pass-456", "")

	// User payloads and status carry family context; the control grant, not
	// the family role, marks the instance admin.
	ua, ub := f.me(alice), f.me(bob)
	if ua.FamilyID != famA || ua.FamilyName != "Alice's Library" || !ua.IsInstanceAdmin || ua.AllowInstanceAdminRoles || ua.Role != "admin" {
		t.Fatalf("alice payload = %+v", ua)
	}
	if ub.FamilyID != famB || ub.FamilyName != "Bob Family" || ub.IsInstanceAdmin || ub.Role != "admin" {
		t.Fatalf("bob payload = %+v", ub)
	}
	var status struct {
		NeedsSetup    bool      `json:"needs_setup"`
		Authenticated bool      `json:"authenticated"`
		User          *userJSON `json:"user"`
	}
	_ = json.Unmarshal(f.want(http.StatusOK, "GET", "/api/v1/auth/status", bob, nil), &status)
	if status.NeedsSetup || !status.Authenticated || status.User == nil || status.User.FamilyID != famB {
		t.Fatalf("bob status = %+v", status)
	}
	f.want(http.StatusConflict, "POST", "/api/v1/auth/setup", reqAuth{}, map[string]string{"email": "eve@example.test", "display_name": "Eve", "password": "password123"})

	// REST isolation, with wakes bound to the writing family.
	f.want(http.StatusCreated, "POST", "/api/v1/works", alice, map[string]any{"title": "Alice Only Book", "authors": []string{"A. Author"}, "isbn": "9780441478125"})
	f.want(http.StatusCreated, "POST", "/api/v1/works", bob, map[string]any{"title": "Bob Only Book", "authors": []string{"B. Author"}, "isbn": "9780807083697"})
	if a, b := string(f.want(http.StatusOK, "GET", "/api/v1/works", alice, nil)), string(f.want(http.StatusOK, "GET", "/api/v1/works", bob, nil)); !strings.Contains(a, "Alice Only Book") || strings.Contains(a, "Bob Only Book") ||
		!strings.Contains(b, "Bob Only Book") || strings.Contains(b, "Alice Only Book") {
		t.Fatalf("works leak across families:\nalice=%s\nbob=%s", a, b)
	}
	f.mu.Lock()
	wakes := strings.Join(f.wakes, ",")
	f.mu.Unlock()
	if wakes != famA+","+famB {
		t.Fatalf("wakes = %q, want family A then B", wakes)
	}

	// MCP isolation through each family's API key.
	keyA, keyB := f.apiKey(alice), f.apiKey(bob)
	search := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "search_library", "arguments": map[string]any{}}}
	if out := string(f.want(http.StatusOK, "POST", "/api/v1/mcp", reqAuth{bearer: keyB}, search)); !strings.Contains(out, "Bob Only Book") || strings.Contains(out, "Alice Only Book") {
		t.Fatalf("mcp search as bob = %s", out)
	}
	f.want(http.StatusUnauthorized, "POST", "/api/v1/mcp", bob, search)
	f.want(http.StatusMethodNotAllowed, "GET", "/api/v1/mcp", reqAuth{bearer: keyA}, nil)

	// Malformed and tampered native tokens are 401 and never cross families.
	secretB := keyB[len(apiKeyPrefix+famB+"_"):]
	tamperedCookie := *bob.cookie
	tamperedCookie.Value = "f." + famA + bob.cookie.Value[len("f."+famB):]
	for name, a := range map[string]reqAuth{
		"key moved to other family": {bearer: apiKeyPrefix + famA + "_" + secretB},
		"key bad secret":            {bearer: apiKeyPrefix + famB + "_" + forgedSecret(24)},
		"unscoped legacy key":       {bearer: apiKeyPrefix + secretB},
		"session as bearer":         {bearer: bob.cookie.Value},
		"cookie moved family":       {cookie: &tamperedCookie},
		"cookie truncated":          {cookie: &http.Cookie{Name: auth.SessionCookieName, Value: bob.cookie.Value[:len(bob.cookie.Value)-1]}},
	} {
		if res, body := f.do("GET", "/api/v1/auth/me", a, nil); res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s: auth/me = %d: %s", name, res.StatusCode, body)
		}
	}
	// A valid Bearer wins over a cookie from the other family.
	if u := f.me(reqAuth{cookie: alice.cookie, bearer: keyB}); u.FamilyID != famB {
		t.Fatalf("bearer precedence: got family %s", u.FamilyID)
	}

	// Instance operations need the control grant.
	f.want(http.StatusForbidden, "GET", "/api/v1/household/version", bob, nil)
	f.want(http.StatusForbidden, "POST", "/api/v1/household/version/check", bob, nil)
	f.want(http.StatusForbidden, "PUT", "/api/v1/household/openwarnings", bob, map[string]bool{"enabled": true})
	f.want(http.StatusForbidden, "POST", "/api/v1/household/openwarnings/refresh", bob, nil)
	f.want(http.StatusOK, "GET", "/api/v1/household/version", alice, nil)
	f.want(http.StatusServiceUnavailable, "PUT", "/api/v1/household/openwarnings", alice, map[string]bool{"enabled": true})
	f.want(http.StatusServiceUnavailable, "GET", "/api/v1/household/openwarnings", bob, nil)
	f.want(http.StatusUnauthorized, "GET", "/api/v1/household/openwarnings", reqAuth{}, nil)

	// Family admins create only member/admin accounts, with global email uniqueness.
	f.want(http.StatusBadRequest, "POST", "/api/v1/users", bob, map[string]string{"email": "root@example.test", "display_name": "Root", "password": "password123", "role": "instance_admin"})
	f.want(http.StatusConflict, "POST", "/api/v1/users", bob, map[string]string{"email": "alice@example.test", "display_name": "Copy", "password": "password123"})
	var created userJSON
	_ = json.Unmarshal(f.want(http.StatusCreated, "POST", "/api/v1/users", bob, map[string]string{"email": "carol@example.test", "display_name": "Carol", "password": "carol-pass-789"}), &created)
	if created.FamilyID != famB || created.IsInstanceAdmin || created.Role != "member" {
		t.Fatalf("created user = %+v", created)
	}
	carol := f.signIn("/api/v1/auth/login", "carol@example.test", "carol-pass-789", "")
	if u := f.me(carol); u.ID != created.ID || u.FamilyID != famB {
		t.Fatalf("carol routed to %+v", u)
	}
	if users := string(f.want(http.StatusOK, "GET", "/api/v1/users", bob, nil)); strings.Contains(users, "alice@example.test") || !strings.Contains(users, `"family_id":"`+famB+`"`) {
		t.Fatalf("bob user list = %s", users)
	}

	// Logout revokes only that session.
	f.want(http.StatusOK, "POST", "/api/v1/auth/logout", carol, nil)
	f.want(http.StatusUnauthorized, "GET", "/api/v1/auth/me", carol, nil)
	f.me(bob)

	logs := f.logs.String()
	for _, want := range []string{
		`"event":"auth.setup","outcome":"success"`,
		`"family_id":"` + famB + `","actor_id":"` + created.ID,
	} {
		if !strings.Contains(logs, want) {
			t.Fatalf("audit log lacks %s:\n%s", want, logs)
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		if strings.Contains(line, `"event":"user.create"`) && !strings.Contains(line, `"family_id":"`+famB+`"`) {
			t.Fatalf("user.create audit without family: %s", line)
		}
	}
}

func TestTenantRouterRejectsInactiveFamily(t *testing.T) {
	t.Parallel()
	f := newRouterFixture(t, nil)
	alice := f.signIn("/api/v1/auth/setup", "alice@example.test", "alice-pass-123", "Alice")
	key := f.apiKey(alice)
	u := f.me(alice)
	// Keep an active instance-admin family so suspending the bootstrap family passes the control guard.
	other, err := publishTestFamily(context.Background(), f.control, "Other")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.control.SetInstanceAdmin(context.Background(), other.ID, "other-admin", true); err != nil {
		t.Fatal(err)
	}
	if err := f.control.UpdateFamily(context.Background(), u.FamilyID, u.FamilyName, "suspended"); err != nil {
		t.Fatal(err)
	}
	f.want(http.StatusUnauthorized, "GET", "/api/v1/auth/me", alice, nil)
	f.want(http.StatusUnauthorized, "GET", "/api/v1/works", reqAuth{bearer: key}, nil)
	var status map[string]any
	_ = json.Unmarshal(f.want(http.StatusOK, "GET", "/api/v1/auth/status", alice, nil), &status)
	if status["authenticated"] != false || status["user"] != nil {
		t.Fatalf("inactive family status = %v", status)
	}
}

// continueReader signals when the transport receives the server's 100 Continue,
// which is sent only once the dispatched handler starts reading the body.
type continueReader struct {
	io.Reader
	started chan struct{}
	once    sync.Once
}

func (r *continueReader) Read(p []byte) (int, error) {
	r.once.Do(func() { close(r.started) })
	return r.Reader.Read(p)
}

func TestTenantRouterImportBudgetIsInstanceWide(t *testing.T) {
	t.Parallel()
	f := newRouterFixtureCap(t, nil, 2)
	alice := f.signIn("/api/v1/auth/setup", "alice@example.test", "alice-pass-123", "Alice")
	f.addFamily("Bob Family", "bob@example.test", "bob-pass-456")
	bob := f.signIn("/api/v1/auth/login", "bob@example.test", "bob-pass-456", "")

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ExpectContinueTimeout = 30 * time.Second
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	t.Cleanup(transport.CloseIdleConnections)
	type result struct {
		status int
		err    error
	}
	results := make(chan result, maxConcurrentImports)
	writers := make([]*io.PipeWriter, 0, maxConcurrentImports)
	t.Cleanup(func() {
		for _, w := range writers {
			_ = w.Close()
		}
	})
	for range maxConcurrentImports {
		pr, pw := io.Pipe()
		writers = append(writers, pw)
		body := &continueReader{Reader: pr, started: make(chan struct{})}
		req, err := http.NewRequest("POST", f.url+"/api/v1/import/storygraph", body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "text/csv")
		req.Header.Set("Expect", "100-continue")
		req.AddCookie(alice.cookie)
		go func() {
			res, err := client.Do(req)
			if err != nil {
				results <- result{err: err}
				return
			}
			_, err = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
			results <- result{status: res.StatusCode, err: err}
		}()
		select {
		case <-body.started:
		case r := <-results:
			t.Fatalf("family A import ended before reading: %+v", r)
		case <-time.After(5 * time.Second):
			t.Fatal("family A import did not start reading")
		}
	}

	importBob := func() *http.Response {
		t.Helper()
		req, err := http.NewRequest("POST", f.url+"/api/v1/import/storygraph", strings.NewReader("Title,Authors\n"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "text/csv")
		req.AddCookie(bob.cookie)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := importBob()
	if res.StatusCode != http.StatusTooManyRequests || res.Header.Get("Retry-After") == "" {
		t.Fatalf("saturated family B import: status %d, Retry-After %q", res.StatusCode, res.Header.Get("Retry-After"))
	}
	for _, w := range writers {
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for range writers {
		r := <-results
		if r.err != nil {
			t.Fatalf("family A import: %v", r.err)
		}
	}
	if res := importBob(); res.StatusCode != http.StatusOK {
		t.Fatalf("family B import after release: status %d", res.StatusCode)
	}
}
