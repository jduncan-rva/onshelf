package api

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
	"github.com/jduncan-rva/onshelf/internal/openwarnings"
	"github.com/jduncan-rva/onshelf/internal/openwarnings/taxonomy"
	_ "modernc.org/sqlite"
)

type owRelease struct {
	files    map[string][]byte
	manifest openwarnings.Manifest
}

func owSHA256(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func buildOWRelease(t *testing.T, version, extraLabel string) *owRelease {
	t.Helper()
	tax := *taxonomy.Embedded()
	tax.Version = "tax-" + version
	if extraLabel != "" {
		warnings := append([]taxonomy.Warning(nil), tax.Warnings...)
		warnings = append(warnings, taxonomy.Warning{
			ID:          "animals.test-" + version,
			Domain:      "animals",
			DomainLabel: "Animals",
			Label:       extraLabel,
			Aliases:     []string{"ow-alias-" + version},
		})
		tax.Warnings = warnings
	}
	taxRaw, err := json.Marshal(tax)
	if err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(t.TempDir(), "openwarnings.sqlite")
	conn, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"meta", "domains", "taxonomy", "works", "work_identifiers", "work_warnings", "work_assertions"} {
		stmt := "CREATE TABLE " + table + " (id TEXT)"
		if table == "meta" {
			stmt = "CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)"
		}
		if _, err := conn.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.Exec(`INSERT INTO meta(key, value) VALUES ('version', ?)`, version); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	dbRaw, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var gzBuf bytes.Buffer
	zw := gzip.NewWriter(&gzBuf)
	if _, err := zw.Write(dbRaw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"taxonomy.json":          taxRaw,
		"NOTICE.md":              []byte("# Notice " + version + "\n"),
		"openwarnings.sqlite.gz": gzBuf.Bytes(),
	}
	m := openwarnings.Manifest{
		Version:         version,
		SchemaVersion:   "0.1.0",
		TaxonomyVersion: tax.Version,
		GeneratedAt:     "2026-12-25T14:05:06Z",
		ContributeURL:   "https://github.com/jduncan-rva/openwarnings/issues/new",
		Counts:          openwarnings.Counts{Domains: 12, TaxonomyWarnings: int64(len(tax.Warnings)), Works: 10},
	}
	for _, name := range []string{"taxonomy.json", "NOTICE.md", "openwarnings.sqlite.gz"} {
		m.Artifacts = append(m.Artifacts, openwarnings.Artifact{
			Name:      name,
			SHA256:    owSHA256(files[name]),
			SizeBytes: int64(len(files[name])),
		})
	}
	m.Artifacts = append(m.Artifacts, openwarnings.Artifact{
		Name:      "openwarnings.sqlite",
		SHA256:    owSHA256(dbRaw),
		SizeBytes: int64(len(dbRaw)),
	})
	return &owRelease{files: files, manifest: m}
}

type owMirror struct {
	mu       sync.Mutex
	rel      *owRelease
	failCode int
	hits     int
}

func (m *owMirror) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	m.hits++
	rel, failCode := m.rel, m.failCode
	m.mu.Unlock()
	if failCode != 0 {
		http.Error(w, "mirror unavailable", failCode)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "manifest.json" {
		_ = json.NewEncoder(w).Encode(rel.manifest)
		return
	}
	raw, ok := rel.files[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write(raw)
}

func (m *owMirror) set(rel *owRelease, failCode int) {
	m.mu.Lock()
	m.rel = rel
	m.failCode = failCode
	m.mu.Unlock()
}

func (m *owMirror) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hits
}

type owFixture struct {
	t           *testing.T
	url         string
	mirror      *owMirror
	handler     http.Handler
	adminCookie *http.Cookie
	adminKey    string
	memberKey   string
	adminOIDC   string
	svc         *openwarnings.Service
}

func newOWFixture(t *testing.T, disabled bool, withService bool) *owFixture {
	t.Helper()
	mirror := &owMirror{rel: buildOWRelease(t, "0.2.0", "Release Beta Warning")}
	ms := httptest.NewServer(mirror)
	t.Cleanup(ms.Close)

	idp := newBearerIdP(t)
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	libStore := library.NewStore(conn, filepath.Join(dir, "covers"))
	var svc *openwarnings.Service
	if withService {
		control, err := db.OpenControl(filepath.Join(dir, "control.db"))
		if err != nil {
			t.Fatalf("open control db: %v", err)
		}
		t.Cleanup(func() { _ = control.Close() })
		owState, err := openwarnings.NewControlStateStore(control)
		if err != nil {
			t.Fatalf("new openwarnings state store: %v", err)
		}
		svc, err = openwarnings.NewService(t.Context(), openwarnings.Config{
			StateStore: owState,
			DataDir:    dir,
			BaseURL:    ms.URL + "/",
			Disabled:   disabled,
			HTTPClient: ms.Client(),
		})
		if err != nil {
			t.Fatalf("new openwarnings service: %v", err)
		}
		t.Cleanup(func() { _ = svc.Close() })
		libStore.SetTaxonomyProvider(svc.Taxonomy)
	}

	provider, err := auth.NewSSOProvider(auth.SSOConfig{
		ClientID: mockClientID, ClientSecret: mockClientSecret, RedirectURL: mockRedirectURL,
		IssuerURL: idp.srv.URL, ResourceURI: bearerResourceURI, Transport: idp.srv.Client().Transport,
	})
	if err != nil {
		t.Fatalf("new sso provider: %v", err)
	}
	authStore := auth.NewStore(conn)
	hs := httptest.NewServer(newTestServer(Config{
		Auth:         authStore,
		Library:      libStore,
		Resolver:     metadata.NewResolver(metadata.Config{Disabled: true}),
		OpenWarnings: svc,
		SSO:          provider,
	}))
	t.Cleanup(hs.Close)

	base := &mcpFixture{t: t, url: hs.URL, conn: conn}
	admin, err := authStore.SetupAdmin(t.Context(), "alex@example.test", "Alex Reader", "password123")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	member, err := authStore.CreateUser(t.Context(), "sam@example.test", "Sam", "password123", "member")
	if err != nil {
		t.Fatalf("create member: %v", err)
	}
	adminCookie := sessionCookieFor(t, authStore, admin.ID)
	adminKey := base.createKey(adminCookie)
	memberKey := base.createKey(sessionCookieFor(t, authStore, member.ID))

	adminLink := auth.SSOIdentity{Provider: idp.srv.URL, Subject: "alex-sub", Email: "alex@example.test", DisplayName: "Alex Reader", Role: "admin"}
	if _, err := authStore.ResolveSSOIdentity(t.Context(), adminLink, auth.SSOPolicy{AllowEmailLinking: true}); err != nil {
		t.Fatalf("link alex: %v", err)
	}
	return &owFixture{
		t:           t,
		url:         hs.URL,
		handler:     hs.Config.Handler,
		mirror:      mirror,
		adminCookie: adminCookie,
		adminKey:    adminKey,
		memberKey:   memberKey,
		adminOIDC:   idp.mint(t, "alex-sub", "openid onshelf:read onshelf:write", nil),
		svc:         svc,
	}
}

func (f *owFixture) call(method, path string, cookie *http.Cookie, bearer string, body any) (*http.Response, []byte) {
	f.t.Helper()
	var payload []byte
	if body != nil {
		payload, _ = json.Marshal(body)
	}
	req, _ := http.NewRequest(method, f.url+path, bytes.NewReader(payload))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(res.Body)
	return res, buf.Bytes()
}

func TestOpenWarningsAuthAndControls(t *testing.T) {
	t.Parallel()
	f := newOWFixture(t, false, true)

	// Unauthenticated callers get 401 on all three routes.
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/v1/household/openwarnings"},
		{"PUT", "/api/v1/household/openwarnings"},
		{"POST", "/api/v1/household/openwarnings/refresh"},
	} {
		res, body := f.call(tc.method, tc.path, nil, "", nil)
		if res.StatusCode != http.StatusUnauthorized {
			t.Errorf("unauth %s %s = %d, want 401: %s", tc.method, tc.path, res.StatusCode, body)
		}
	}

	// Members can GET status (embedded fallback before sync) but cannot PUT or POST refresh.
	res, body := f.call("GET", "/api/v1/household/openwarnings", nil, f.memberKey, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("member GET = %d: %s", res.StatusCode, body)
	}
	var st openwarnings.Status
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !st.Enabled || st.Installed || st.TaxonomySource != "embedded" || st.EnrichmentDisabled {
		t.Fatalf("initial status = %+v", st)
	}
	if res, body := f.call("PUT", "/api/v1/household/openwarnings", nil, f.memberKey, map[string]any{"enabled": false}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("member PUT = %d, want 403: %s", res.StatusCode, body)
	}
	if res, body := f.call("POST", "/api/v1/household/openwarnings/refresh", nil, f.memberKey, nil); res.StatusCode != http.StatusForbidden {
		t.Fatalf("member POST refresh = %d, want 403: %s", res.StatusCode, body)
	}

	// OIDC access token is rejected on PUT via denyAccessTokens.
	if res, body := f.call("PUT", "/api/v1/household/openwarnings", nil, f.adminOIDC, map[string]any{"enabled": false}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("admin OIDC PUT = %d, want 403: %s", res.StatusCode, body)
	}

	// Strict JSON and enabled validation on PUT.
	req, _ := http.NewRequest("PUT", f.url+"/api/v1/household/openwarnings", strings.NewReader(`{"enabled":false}`))
	req.AddCookie(f.adminCookie)
	req.Header.Set("Content-Type", "text/plain")
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("PUT text/plain = %v / %d, want 415", err, res.StatusCode)
	} else {
		_ = res.Body.Close()
	}
	for name, payload := range map[string]any{
		"missing enabled": map[string]any{},
		"unknown field":   map[string]any{"enabled": false, "extra": 1},
	} {
		if res, body := f.call("PUT", "/api/v1/household/openwarnings", f.adminCookie, "", payload); res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: PUT = %d, want 400: %s", name, res.StatusCode, body)
		}
	}

	// Admin can pause and resume weekly sync.
	res, body = f.call("PUT", "/api/v1/household/openwarnings", f.adminCookie, "", map[string]any{"enabled": false})
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &st) != nil || st.Enabled {
		t.Fatalf("PUT disable = %d (%+v): %s", res.StatusCode, st, body)
	}
	res, body = f.call("PUT", "/api/v1/household/openwarnings", nil, f.adminKey, map[string]any{"enabled": true})
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &st) != nil || !st.Enabled {
		t.Fatalf("PUT enable = %d (%+v): %s", res.StatusCode, st, body)
	}

	// Refresh rejects non-empty request bodies with 400.
	if res, body := f.call("POST", "/api/v1/household/openwarnings/refresh", f.adminCookie, "", map[string]any{"force": true}); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST refresh non-empty body = %d, want 400: %s", res.StatusCode, body)
	}

	// Content after a >1 KiB whitespace prefix is still a body; a body read
	// error is rejected rather than treated as empty. Neither starts a sync.
	hitsBefore := f.mirror.count()
	req, _ = http.NewRequest("POST", f.url+"/api/v1/household/openwarnings/refresh", strings.NewReader(strings.Repeat(" ", 2048)+"{}"))
	req.AddCookie(f.adminCookie)
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST refresh padded body = %v / %d, want 400", err, res.StatusCode)
	} else {
		_ = res.Body.Close()
	}
	rec := httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/api/v1/household/openwarnings/refresh", nil)
	req.Body = errBody{}
	req.AddCookie(f.adminCookie)
	f.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST refresh body read error = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if hits := f.mirror.count(); hits != hitsBefore {
		t.Fatalf("rejected refresh bodies made %d outbound requests, want 0", hits-hitsBefore)
	}
}

func TestOpenWarningsRefreshUpgradeAndFailurePreservation(t *testing.T) {
	t.Parallel()
	f := newOWFixture(t, false, true)

	// First manual refresh installs 0.2.0 and swaps the live vocabulary immediately.
	res, body := f.call("POST", "/api/v1/household/openwarnings/refresh", f.adminCookie, "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("refresh 0.2.0 = %d: %s", res.StatusCode, body)
	}
	var st openwarnings.Status
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !st.Installed || st.Version != "0.2.0" || st.TaxonomySource != "dataset" || st.TaxonomyVersion != "tax-0.2.0" || st.LastError != "" {
		t.Fatalf("after 0.2.0 refresh = %+v", st)
	}
	res, body = f.call("GET", "/api/v1/content-warnings?q=ow-alias-0.2.0", nil, f.memberKey, nil)
	var vocab library.ContentWarningVocabulary
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &vocab) != nil {
		t.Fatalf("GET vocab after 0.2.0 = %d: %s", res.StatusCode, body)
	}
	if vocab.TaxonomyVersion != "tax-0.2.0" || len(vocab.Canonical) != 1 || vocab.Canonical[0].Label != "Release Beta Warning" {
		t.Fatalf("vocab after 0.2.0 = %+v", vocab)
	}

	// Failing refresh returns 502 with error, records last_error, and keeps 0.2.0 active.
	f.mirror.set(nil, http.StatusInternalServerError)
	res, body = f.call("POST", "/api/v1/household/openwarnings/refresh", f.adminCookie, "", nil)
	if res.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), `"error"`) {
		t.Fatalf("failing refresh = %d, want 502: %s", res.StatusCode, body)
	}
	res, body = f.call("GET", "/api/v1/household/openwarnings", nil, f.memberKey, nil)
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &st) != nil {
		t.Fatalf("GET status after failure = %d: %s", res.StatusCode, body)
	}
	if !st.Installed || st.Version != "0.2.0" || st.TaxonomyVersion != "tax-0.2.0" || st.LastError == "" {
		t.Fatalf("status after failure did not preserve 0.2.0: %+v", st)
	}

	// Subsequent successful refresh upgrades to 0.3.0 and clears last_error.
	f.mirror.set(buildOWRelease(t, "0.3.0", "Release Gamma Warning"), 0)
	res, body = f.call("POST", "/api/v1/household/openwarnings/refresh", f.adminCookie, "", nil)
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &st) != nil {
		t.Fatalf("refresh 0.3.0 = %d: %s", res.StatusCode, body)
	}
	if st.Version != "0.3.0" || st.TaxonomyVersion != "tax-0.3.0" || st.LastError != "" {
		t.Fatalf("after 0.3.0 refresh = %+v", st)
	}
	res, body = f.call("GET", "/api/v1/content-warnings?q=ow-alias-0.3.0", nil, f.memberKey, nil)
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &vocab) != nil {
		t.Fatalf("GET vocab after 0.3.0 = %d: %s", res.StatusCode, body)
	}
	if vocab.TaxonomyVersion != "tax-0.3.0" || len(vocab.Canonical) != 1 || vocab.Canonical[0].Label != "Release Gamma Warning" {
		t.Fatalf("vocab after 0.3.0 = %+v", vocab)
	}
}

func TestOpenWarningsDisabledAndUnavailable(t *testing.T) {
	t.Parallel()
	disabled := newOWFixture(t, true, true)

	res, body := disabled.call("GET", "/api/v1/household/openwarnings", nil, disabled.memberKey, nil)
	var st openwarnings.Status
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &st) != nil || !st.EnrichmentDisabled {
		t.Fatalf("disabled GET = %d (%+v): %s", res.StatusCode, st, body)
	}
	res, body = disabled.call("POST", "/api/v1/household/openwarnings/refresh", disabled.adminCookie, "", nil)
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("disabled POST refresh = %d, want 409: %s", res.StatusCode, body)
	}
	if hits := disabled.mirror.count(); hits != 0 {
		t.Fatalf("disabled refresh made %d outbound requests, want 0", hits)
	}

	unavail := newOWFixture(t, false, false)
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/v1/household/openwarnings", nil},
		{"PUT", "/api/v1/household/openwarnings", map[string]any{"enabled": false}},
		{"POST", "/api/v1/household/openwarnings/refresh", nil},
	} {
		res, body := unavail.call(tc.method, tc.path, unavail.adminCookie, "", tc.body)
		if res.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("nil service %s %s = %d, want 503: %s", tc.method, tc.path, res.StatusCode, body)
		}
	}
}

func TestOpenWarningsLongDeadlineAndOpenAPIParity(t *testing.T) {
	t.Parallel()
	req, _ := http.NewRequest(http.MethodPost, "http://example.test/api/v1/household/openwarnings/refresh", nil)
	if !hasLongDeadline(req) {
		t.Fatal("POST /api/v1/household/openwarnings/refresh must use long request deadline")
	}

	b, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatalf("read openapi.yaml: %v", err)
	}
	spec := string(b)
	for _, want := range []string{
		"    OpenWarningsCounts:",
		"    OpenWarningsStatus:",
		"    OpenWarningsSettingsInput:",
		"  /household/openwarnings:",
		"  /household/openwarnings/refresh:",
		"taxonomy_version:",
		"domain_id:",
		"parent_label:",
		"aliases:",
		"media_types:",
		"deprecated:",
		"replaced_by:",
	} {
		if !strings.Contains(spec, want) {
			t.Errorf("openapi.yaml missing %q", want)
		}
	}
}
