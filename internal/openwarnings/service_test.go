package openwarnings

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/openwarnings/taxonomy"
)

// release is a served set of artifacts plus the manifest describing them.
type release struct {
	files    map[string][]byte
	manifest Manifest
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func buildSQLite(t *testing.T, version string, tables []string) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ow.sqlite")
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		stmt := "CREATE TABLE " + table + " (id TEXT)"
		if table == "meta" {
			stmt = "CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)"
		}
		if _, err := conn.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if version != "" { // an empty version leaves meta.version absent
		if _, err := conn.Exec(`INSERT INTO meta(key, value) VALUES ('version', ?)`, version); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.Exec(`INSERT INTO works(id) VALUES ('w1')`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func gz(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newRelease(t *testing.T, version string) *release {
	t.Helper()
	tax := *taxonomy.Embedded()
	tax.Version = "tax-" + version
	taxRaw, err := json.Marshal(tax)
	if err != nil {
		t.Fatal(err)
	}
	dbRaw := buildSQLite(t, version, requiredTables)
	r := &release{files: map[string][]byte{
		artifactTaxonomy: taxRaw,
		artifactNotice:   []byte("# Notice " + version + "\n- **Source** — https://example.org\n"),
		artifactSQLiteGz: gz(t, dbRaw),
	}}
	r.manifest = Manifest{
		Version: version, SchemaVersion: "0.1.0", TaxonomyVersion: tax.Version, GeneratedAt: "2026-12-25T14:05:06Z",
		ContributeURL: "https://github.com/jduncan-rva/openwarnings/issues/new",
		Counts:        Counts{Domains: 12, TaxonomyWarnings: 193, Works: 1, Warnings: 2, Assertions: 3},
	}
	for _, name := range []string{artifactTaxonomy, artifactNotice, artifactSQLiteGz} {
		r.manifest.Artifacts = append(r.manifest.Artifacts, Artifact{Name: name, SHA256: sum(r.files[name]), SizeBytes: int64(len(r.files[name]))})
	}
	r.manifest.Artifacts = append(r.manifest.Artifacts, Artifact{Name: artifactSQLite, SHA256: sum(dbRaw), SizeBytes: int64(len(dbRaw))})
	return r
}

func (r *release) setArtifact(name string, fn func(*Artifact)) {
	for i := range r.manifest.Artifacts {
		if r.manifest.Artifacts[i].Name == name {
			fn(&r.manifest.Artifacts[i])
		}
	}
}

// replaceFile swaps an artifact body and updates its manifest checksum and size to match.
func (r *release) replaceFile(name string, body []byte) {
	r.files[name] = body
	r.setArtifact(name, func(a *Artifact) { a.SHA256, a.SizeBytes = sum(body), int64(len(body)) })
}

// replaceDB swaps the dataset body, keeping the gzip and uncompressed checksums and sizes valid.
func replaceDB(t *testing.T, r *release, raw []byte) {
	t.Helper()
	r.replaceFile(artifactSQLiteGz, gz(t, raw))
	r.setArtifact(artifactSQLite, func(a *Artifact) { a.SHA256, a.SizeBytes = sum(raw), int64(len(raw)) })
}

// mirror serves the current release and counts requests per path.
type mirror struct {
	mu   sync.Mutex
	rel  *release
	hits map[string]int
	auth []string
	gate chan struct{}
}

func (m *mirror) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/")
	m.mu.Lock()
	m.hits[name]++
	m.auth = append(m.auth, r.Header.Get("Authorization")+r.Header.Get("Cookie"))
	rel, gate := m.rel, m.gate
	m.mu.Unlock()
	if gate != nil && name == artifactManifest {
		<-gate
	}
	if name == artifactManifest {
		_ = json.NewEncoder(w).Encode(rel.manifest)
		return
	}
	body, ok := rel.files[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write(body)
}

func (m *mirror) publish(rel *release) {
	m.mu.Lock()
	m.rel = rel
	m.mu.Unlock()
}

func (m *mirror) count(name string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hits[name]
}

// artifactRequests counts downloads of every release artifact, excluding the manifest.
func (m *mirror) artifactRequests() int {
	return m.count(artifactSQLiteGz) + m.count(artifactTaxonomy) + m.count(artifactNotice) + m.count(artifactSQLite)
}

func (m *mirror) total() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, v := range m.hits {
		n += v
	}
	return n
}

func newMirror(t *testing.T, rel *release) (*mirror, *httptest.Server) {
	t.Helper()
	m := &mirror{rel: rel, hits: map[string]int{}}
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	return m, srv
}

type fixture struct {
	control *db.Control
	state   StateStore
	dataDir string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dataDir := t.TempDir()
	control, err := db.OpenControl(filepath.Join(dataDir, "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = control.Close() })
	state, err := NewControlStateStore(control)
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{control: control, state: state, dataDir: dataDir}
}

func (f *fixture) service(t *testing.T, cfg Config) *Service {
	t.Helper()
	cfg.StateStore, cfg.DataDir = f.state, f.dataDir
	s, err := NewService(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func status(t *testing.T, s *Service) Status {
	t.Helper()
	st, err := s.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func releaseDirs(t *testing.T, f *fixture) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(f.dataDir, "openwarnings", "releases"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func activeMetaVersion(t *testing.T, s *Service) string {
	t.Helper()
	var v string
	err := s.WithReadDB(context.Background(), func(conn *sql.DB) error {
		return conn.QueryRow(`SELECT value FROM meta WHERE key = 'version'`).Scan(&v)
	})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestEmbeddedFallbackBeforeInstall(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.service(t, Config{})
	if s.Taxonomy() != taxonomy.Embedded() {
		t.Fatal("expected embedded taxonomy before install")
	}
	st := status(t, s)
	if st.Installed || st.TaxonomySource != "embedded" || st.TaxonomyVersion != taxonomy.Embedded().Version || !st.Enabled || st.CustomBaseURL {
		t.Fatalf("status = %+v", st)
	}
	if err := s.WithReadDB(context.Background(), func(*sql.DB) error { return nil }); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("WithReadDB err = %v", err)
	}
}

func TestSyncInstallsSkipsUnchangedAndReloads(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m, srv := newMirror(t, newRelease(t, "1.0.0"))
	s := f.service(t, Config{BaseURL: srv.URL + "/"})
	if err := s.SyncNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := status(t, s)
	if !st.Installed || st.Version != "1.0.0" || st.TaxonomySource != "dataset" || st.TaxonomyVersion != "tax-1.0.0" ||
		st.Counts.Works != 1 || !strings.Contains(st.Notice, "Notice 1.0.0") || st.LastSyncedAt == "" || st.LastError != "" ||
		!st.CustomBaseURL || st.ContributeURL == "" {
		t.Fatalf("status = %+v", st)
	}
	if s.Taxonomy().Version != "tax-1.0.0" || activeMetaVersion(t, s) != "1.0.0" {
		t.Fatal("dataset taxonomy/db not active")
	}
	err := s.WithReadDB(context.Background(), func(conn *sql.DB) error {
		_, err := conn.Exec(`INSERT INTO works(id) VALUES ('w2')`)
		return err
	})
	if err == nil {
		t.Fatal("expected read-only dataset to reject writes")
	}

	if err := s.SyncNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.count(artifactManifest) != 2 || m.count(artifactSQLiteGz) != 1 || m.count(artifactTaxonomy) != 1 || m.count(artifactNotice) != 1 {
		t.Fatalf("unchanged release re-downloaded: %v", m.hits)
	}

	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	before := m.total()
	reloaded := f.service(t, Config{BaseURL: srv.URL + "/"})
	if reloaded.Taxonomy().Version != "tax-1.0.0" || activeMetaVersion(t, reloaded) != "1.0.0" || m.total() != before {
		t.Fatal("installed dataset not reloaded offline")
	}
}

func TestSyncUpgradeSwapsAndPrunes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m, srv := newMirror(t, newRelease(t, "1.0.0"))
	s := f.service(t, Config{BaseURL: srv.URL})
	if err := s.SyncNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.publish(newRelease(t, "2.0.0"))
	if err := s.SyncNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	if v := activeMetaVersion(t, s); v != "2.0.0" || status(t, s).Version != "2.0.0" || s.Taxonomy().Version != "tax-2.0.0" {
		t.Fatalf("upgrade not active: %s", v)
	}
	if dirs := releaseDirs(t, f); len(dirs) != 1 || !strings.HasPrefix(dirs[0], "2.0.0-") {
		t.Fatalf("release dirs = %v", dirs)
	}
}

// expectSyncRejected publishes rel and asserts the sync fails with ErrSyncFailed, records the reason
// when given, and leaves the prior 1.0.0 dataset installed and readable.
func expectSyncRejected(t *testing.T, f *fixture, s *Service, m *mirror, name string, rel *release, reason string) {
	t.Helper()
	m.publish(rel)
	if err := s.SyncNow(context.Background()); !errors.Is(err, ErrSyncFailed) {
		t.Fatalf("%s: err = %v", name, err)
	}
	st := status(t, s)
	if !st.Installed || st.Version != "1.0.0" || st.LastError == "" || st.LastCheckedAt == "" || activeMetaVersion(t, s) != "1.0.0" {
		t.Fatalf("%s: prior dataset not preserved: %+v", name, st)
	}
	if reason != "" && !strings.Contains(st.LastError, reason) {
		t.Fatalf("%s: last error %q lacks reason %q", name, st.LastError, reason)
	}
	if dirs := releaseDirs(t, f); len(dirs) != 1 || !strings.HasPrefix(dirs[0], "1.0.0-") {
		t.Fatalf("%s: release dirs = %v", name, dirs)
	}
}

func TestSyncFailuresPreservePriorDataset(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m, srv := newMirror(t, newRelease(t, "1.0.0"))
	s := f.service(t, Config{BaseURL: srv.URL})
	if err := s.SyncNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(t *testing.T, r *release){
		"gz checksum": func(_ *testing.T, r *release) {
			r.setArtifact(artifactSQLiteGz, func(a *Artifact) { a.SHA256 = strings.Repeat("0", 64) })
		},
		"notice checksum": func(_ *testing.T, r *release) {
			r.setArtifact(artifactNotice, func(a *Artifact) { a.SHA256 = strings.Repeat("a", 64) })
		},
		"taxonomy size":  func(_ *testing.T, r *release) { r.setArtifact(artifactTaxonomy, func(a *Artifact) { a.SizeBytes++ }) },
		"truncated body": func(_ *testing.T, r *release) { r.files[artifactSQLiteGz] = r.files[artifactSQLiteGz][:10] },
		"sqlite checksum": func(_ *testing.T, r *release) {
			r.setArtifact(artifactSQLite, func(a *Artifact) { a.SHA256 = strings.Repeat("b", 64) })
		},
		"sqlite size":  func(_ *testing.T, r *release) { r.setArtifact(artifactSQLite, func(a *Artifact) { a.SizeBytes-- }) },
		"corrupt gzip": func(_ *testing.T, r *release) { r.replaceFile(artifactSQLiteGz, []byte("not gzip")) },
		"bad taxonomy": func(_ *testing.T, r *release) { r.replaceFile(artifactTaxonomy, []byte(`{"version":"x"}`)) },
		"oversize declare": func(_ *testing.T, r *release) {
			r.setArtifact(artifactNotice, func(a *Artifact) { a.SizeBytes = maxNoticeBytes + 1 })
		},
		"missing table": func(t *testing.T, r *release) {
			replaceDB(t, r, buildSQLite(t, "9.9.9", []string{"meta", "domains", "taxonomy", "works"}))
		},
		"contribute http":        func(_ *testing.T, r *release) { r.manifest.ContributeURL = "http://example.org/contribute" },
		"contribute query":       func(_ *testing.T, r *release) { r.manifest.ContributeURL = "https://example.org/contribute?key=val" },
		"contribute bare query":  func(_ *testing.T, r *release) { r.manifest.ContributeURL = "https://example.org/contribute?" },
		"contribute fragment":    func(_ *testing.T, r *release) { r.manifest.ContributeURL = "https://example.org/contribute#frag" },
		"contribute bare hash":   func(_ *testing.T, r *release) { r.manifest.ContributeURL = "https://example.org/contribute#" },
		"contribute credentials": func(_ *testing.T, r *release) { r.manifest.ContributeURL = "https://u:p@example.org/" },
		"contribute localhost":   func(_ *testing.T, r *release) { r.manifest.ContributeURL = "https://localhost/contribute" },
		"contribute private":     func(_ *testing.T, r *release) { r.manifest.ContributeURL = "https://10.0.0.1/contribute" },
		"contribute malformed":   func(_ *testing.T, r *release) { r.manifest.ContributeURL = "https://exa mple.org/%zz" },
		"contribute javascript":  func(_ *testing.T, r *release) { r.manifest.ContributeURL = "javascript:alert(1)" },
		"bad version":            func(_ *testing.T, r *release) { r.manifest.Version = "../escape" },
	}
	for name, mutate := range cases {
		rel := newRelease(t, "9.9.9")
		mutate(t, rel)
		expectSyncRejected(t, f, s, m, name, rel, "")
	}

	wrongTax := newRelease(t, "9.9.9")
	tax := *taxonomy.Embedded()
	tax.Version = "tax-wrong"
	taxRaw, err := json.Marshal(tax)
	if err != nil {
		t.Fatal(err)
	}
	wrongTax.replaceFile(artifactTaxonomy, taxRaw)
	missingMeta := newRelease(t, "9.9.9")
	replaceDB(t, missingMeta, buildSQLite(t, "", requiredTables))
	badMeta := newRelease(t, "9.9.9")
	replaceDB(t, badMeta, buildSQLite(t, "0.0.1", requiredTables))
	// Same release as the active 1.0.0 install, so only the taxonomy_version mismatch can fail.
	sameRelease := newRelease(t, "1.0.0")
	sameRelease.manifest.TaxonomyVersion = "tax-conflict"

	expectSyncRejected(t, f, s, m, "taxonomy version", wrongTax, `taxonomy.json version "tax-wrong" does not match`)
	expectSyncRejected(t, f, s, m, "meta version missing", missingMeta, "read meta version")
	expectSyncRejected(t, f, s, m, "meta version mismatch", badMeta, `meta version "0.0.1" does not match`)
	before := m.artifactRequests()
	expectSyncRejected(t, f, s, m, "same release taxonomy conflict", sameRelease,
		`taxonomy.json version "tax-1.0.0" does not match manifest "tax-conflict"`)
	if after := m.artifactRequests(); after != before {
		t.Fatalf("same release re-downloaded artifacts: %d -> %d", before, after)
	}
}

func TestDisabledAndPausedMakeNoRequests(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m, srv := newMirror(t, newRelease(t, "1.0.0"))
	disabled := f.service(t, Config{BaseURL: srv.URL, Disabled: true})
	if err := disabled.SyncNow(context.Background()); !errors.Is(err, ErrEnrichmentDisabled) {
		t.Fatalf("err = %v", err)
	}
	disabled.Start()
	disabled.Stop()
	if !status(t, disabled).EnrichmentDisabled || disabled.Taxonomy() != taxonomy.Embedded() {
		t.Fatal("disabled status/taxonomy wrong")
	}

	s := f.service(t, Config{BaseURL: srv.URL})
	if err := s.SetEnabled(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	s.maybeSync()
	if m.total() != 0 {
		t.Fatalf("requests while disabled/paused: %v", m.hits)
	}
	if err := s.SetEnabled(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	s.maybeSync()
	if !status(t, s).Installed {
		t.Fatal("enabled due check did not install")
	}
	s.maybeSync()
	if m.count(artifactManifest) != 1 {
		t.Fatalf("fresh check repeated: %v", m.hits)
	}
}

func TestSyncNowDeduplicates(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m, srv := newMirror(t, newRelease(t, "1.0.0"))
	m.gate = make(chan struct{})
	s := f.service(t, Config{BaseURL: srv.URL})
	first, second := s.startSync(), s.startSync()
	if first != second || !status(t, s).Syncing {
		t.Fatal("concurrent syncs not deduplicated")
	}
	close(m.gate)
	<-first.done
	if first.err != nil || m.count(artifactManifest) != 1 {
		t.Fatalf("err=%v hits=%v", first.err, m.hits)
	}
}

func TestCrossOriginRedirectPolicy(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	target := &mirror{rel: newRelease(t, "1.0.0"), hits: map[string]int{}}
	tlsSrv := httptest.NewTLSServer(target)
	t.Cleanup(tlsSrv.Close)
	redirectTo := func(base string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "" {
				t.Errorf("mirror request missing credentials")
			}
			http.Redirect(w, r, base+r.URL.Path, http.StatusFound)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	origin := redirectTo(tlsSrv.URL)
	u, _ := url.Parse(origin.URL)
	u.User = url.UserPassword("reader", "s3cret")
	if _, err := NewService(context.Background(), Config{StateStore: f.state, DataDir: f.dataDir, BaseURL: u.String() + "/?token=hidden"}); err == nil ||
		strings.Contains(err.Error(), "hidden") || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("query base URL accepted or leaked: %v", err)
	}
	s := f.service(t, Config{BaseURL: u.String() + "/", HTTPClient: tlsSrv.Client()})
	if err := s.SyncNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, got := range target.auth {
		if got != "" {
			t.Fatalf("credentials forwarded cross-origin: %q", got)
		}
	}

	plain := httptest.NewServer(&mirror{rel: newRelease(t, "2.0.0"), hits: map[string]int{}})
	t.Cleanup(plain.Close)
	for name, base := range map[string]string{
		"cross-origin http": redirectTo(plain.URL).URL,
		"https downgrade":   tlsRedirect(t, plain.URL).URL,
	} {
		bu, _ := url.Parse(base)
		bu.User = url.UserPassword("reader", "s3cret")
		svc := f.service(t, Config{BaseURL: bu.String(), HTTPClient: tlsSrv.Client()})
		err := svc.SyncNow(context.Background())
		if !errors.Is(err, ErrSyncFailed) || strings.Contains(err.Error(), "s3cret") || strings.Contains(status(t, svc).LastError, "s3cret") {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
}

func tlsRedirect(t *testing.T, base string) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, base+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAddressGuards(t *testing.T) {
	t.Parallel()
	for addr, want := range map[string]bool{
		"127.0.0.1": true, "10.0.0.8": true, "192.168.1.2": true, "8.8.8.8": true,
		"169.254.169.254": false, "fe80::1": false, "0.0.0.0": false, "::": false, "224.0.0.1": false, "::ffff:169.254.1.1": false,
	} {
		if got := mirrorAddr(netip.MustParseAddr(addr)); got != want {
			t.Errorf("mirrorAddr(%s) = %v", addr, got)
		}
	}

	tlsSrv := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(tlsSrv.Close)
	def, err := parseBaseURL(DefaultBaseURL, false)
	if err != nil {
		t.Fatal(err)
	}
	client := newHTTPClient(def, false, nil)
	for _, target := range []string{tlsSrv.URL + "/manifest.json", "https://10.255.255.1/manifest.json"} {
		if _, err := client.Get(target); err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Fatalf("default client reached %s: %v", target, err)
		}
	}
	if _, err := client.Get(strings.Replace(tlsSrv.URL, "https", "http", 1)); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("default client allowed plain http: %v", err)
	}

	link := &url.URL{Scheme: "http", Host: "169.254.169.254"}
	if _, err := newHTTPClient(link, true, nil).Get(link.String() + "/manifest.json"); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("mirror client reached link-local: %v", err)
	}
	for _, raw := range []string{"http://169.254.169.254/latest/", "http://[fe80::1]/", "ftp://mirror.lan/", "http://0.0.0.0/"} {
		if _, err := NewService(context.Background(), Config{StateStore: newFixture(t).state, DataDir: t.TempDir(), BaseURL: raw}); err == nil {
			t.Errorf("NewService accepted base URL %s", raw)
		}
	}
	for _, raw := range []string{"http://github.com/", "https://10.0.0.1/"} {
		if _, err := parseBaseURL(raw, false); err == nil {
			t.Errorf("default base URL policy accepted %s", raw)
		}
	}
}

// persistActiveDir records a persisted install pointing at an arbitrary release directory name.
func persistActiveDir(name string) func(t *testing.T, f *fixture, _ string) {
	return func(t *testing.T, f *fixture, _ string) {
		t.Helper()
		m := newRelease(t, "1.0.0").manifest
		if err := f.state.RecordInstalled(context.Background(), &m, name); err != nil {
			t.Fatal(err)
		}
	}
}

// overwriteInstalled replaces an installed artifact with a zero-filled body of the given size.
func overwriteInstalled(name string, size int64) func(t *testing.T, f *fixture, dir string) {
	return func(t *testing.T, _ *fixture, dir string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUnloadableInstallFallsBackToEmbedded(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		reason string
		mutate func(t *testing.T, f *fixture, dir string)
	}{
		"missing sqlite": {artifactSQLite, func(t *testing.T, _ *fixture, dir string) {
			if err := os.Remove(filepath.Join(dir, artifactSQLite)); err != nil {
				t.Fatal(err)
			}
		}},
		"taxonomy over cap": {artifactTaxonomy + " exceeds", overwriteInstalled(artifactTaxonomy, maxTaxonomyBytes+1)},
		"notice over cap":   {artifactNotice + " exceeds", overwriteInstalled(artifactNotice, maxNoticeBytes+1)},
		"path separator":    {"invalid release directory", persistActiveDir("escape/x")},
		"parent traversal":  {"invalid release directory", persistActiveDir("../escape")},
		"leading dot":       {"invalid release directory", persistActiveDir(".hidden")},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			_, srv := newMirror(t, newRelease(t, "1.0.0"))
			s := f.service(t, Config{BaseURL: srv.URL})
			if err := s.SyncNow(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			tc.mutate(t, f, filepath.Join(f.dataDir, "openwarnings", "releases", releaseDirs(t, f)[0]))

			reloaded := f.service(t, Config{BaseURL: srv.URL})
			st := status(t, reloaded)
			if st.Installed || st.Version != "" || st.TaxonomySource != "embedded" || st.TaxonomyVersion != taxonomy.Embedded().Version ||
				!strings.Contains(st.LastError, tc.reason) || reloaded.Taxonomy() != taxonomy.Embedded() {
				t.Fatalf("status = %+v", st)
			}
		})
	}
}
