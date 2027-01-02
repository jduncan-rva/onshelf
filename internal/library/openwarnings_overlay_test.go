package library_test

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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/openwarnings"
	"github.com/jduncan-rva/onshelf/internal/openwarnings/taxonomy"
	_ "modernc.org/sqlite"
)

const testOWSchema = `
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE domains (id TEXT PRIMARY KEY, label TEXT NOT NULL, description TEXT NOT NULL);
CREATE TABLE taxonomy (
	id TEXT PRIMARY KEY, domain TEXT NOT NULL, parent TEXT NOT NULL DEFAULT '',
	label TEXT NOT NULL, description TEXT NOT NULL, media_types_json TEXT NOT NULL,
	aliases_json TEXT NOT NULL, deprecated INTEGER NOT NULL DEFAULT 0, replaced_by TEXT NOT NULL DEFAULT ''
);
CREATE TABLE works (
	id TEXT PRIMARY KEY, media_type TEXT NOT NULL, title TEXT NOT NULL,
	creators_json TEXT NOT NULL, release_year INTEGER, match_key TEXT NOT NULL,
	warning_status TEXT NOT NULL, updated_at TEXT NOT NULL
);
CREATE INDEX idx_works_media_match ON works (media_type, match_key);
CREATE TABLE work_identifiers (
	work_id TEXT NOT NULL, namespace TEXT NOT NULL, value TEXT NOT NULL,
	PRIMARY KEY (work_id, namespace, value)
);
CREATE INDEX idx_work_identifiers_ns_val ON work_identifiers (namespace, value);
CREATE TABLE work_warnings (
	work_id TEXT NOT NULL, warning_id TEXT NOT NULL, severity TEXT NOT NULL,
	spoiler INTEGER NOT NULL, sources_json TEXT NOT NULL, last_updated_at TEXT NOT NULL,
	PRIMARY KEY (work_id, warning_id)
);
CREATE TABLE work_assertions (
	work_id TEXT NOT NULL, warning_id TEXT NOT NULL, source_id TEXT NOT NULL,
	severity TEXT NOT NULL, spoiler INTEGER NOT NULL, scope TEXT NOT NULL DEFAULT '',
	source_url TEXT NOT NULL DEFAULT '', source_rev TEXT NOT NULL DEFAULT '',
	source_updated_at TEXT NOT NULL DEFAULT '', ingested_at TEXT NOT NULL, note TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_work_assertions_work ON work_assertions (work_id);
`

type owAdapter struct{ svc *openwarnings.Service }

func (a owAdapter) LookupBook(ctx context.Context, q library.OpenWarningsQuery) (*library.OpenWarningsResult, error) {
	res, err := a.svc.LookupBook(ctx, openwarnings.LookupQuery{
		ISBN13:            q.ISBN13,
		ISBN10:            q.ISBN10,
		OpenLibraryWorkID: q.OpenLibraryWorkID,
		Title:             q.Title,
		Author:            q.Author,
	})
	return convertOWResult(res), err
}

func (a owAdapter) LookupBooksBatch(ctx context.Context, qs []library.OpenWarningsQuery) ([]*library.OpenWarningsResult, error) {
	in := make([]openwarnings.LookupQuery, len(qs))
	for i, q := range qs {
		in[i] = openwarnings.LookupQuery{
			ISBN13:            q.ISBN13,
			ISBN10:            q.ISBN10,
			OpenLibraryWorkID: q.OpenLibraryWorkID,
			Title:             q.Title,
			Author:            q.Author,
		}
	}
	res, err := a.svc.LookupBooksBatch(ctx, in)
	if err != nil {
		return nil, err
	}
	out := make([]*library.OpenWarningsResult, len(res))
	for i, r := range res {
		out[i] = convertOWResult(r)
	}
	return out, nil
}

func convertOWResult(res *openwarnings.LookupResult) *library.OpenWarningsResult {
	if res == nil {
		return nil
	}
	warnings := make([]library.OpenWarningsRolledUpWarning, len(res.Warnings))
	for i, w := range res.Warnings {
		assertions := make([]library.ContentWarningAssertion, len(w.Assertions))
		for j, as := range w.Assertions {
			assertions[j] = library.ContentWarningAssertion{
				SourceID:        as.SourceID,
				SourceLabel:     as.SourceLabel,
				Severity:        as.Severity,
				Spoiler:         as.Spoiler,
				Scope:           as.Scope,
				SourceURL:       as.SourceURL,
				SourceRev:       as.SourceRev,
				SourceUpdatedAt: as.SourceUpdatedAt,
				IngestedAt:      as.IngestedAt,
				Note:            as.Note,
			}
		}
		warnings[i] = library.OpenWarningsRolledUpWarning{
			WarningID:     w.WarningID,
			Label:         w.Label,
			Domain:        w.Domain,
			Severity:      w.Severity,
			Spoiler:       w.Spoiler,
			Sources:       w.Sources,
			SourceLabel:   w.SourceLabel,
			SourceURL:     w.SourceURL,
			Note:          w.Note,
			LastUpdatedAt: w.LastUpdatedAt,
			Assertions:    assertions,
		}
	}
	return &library.OpenWarningsResult{
		WarningStatus: res.WarningStatus,
		Warnings:      warnings,
	}
}

type testRelease struct {
	files    map[string][]byte
	manifest openwarnings.Manifest
}

type testMirror struct {
	mu  sync.Mutex
	rel *testRelease
}

func (m *testMirror) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/")
	m.mu.Lock()
	rel := m.rel
	m.mu.Unlock()
	if name == "manifest.json" {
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

func (m *testMirror) publish(rel *testRelease) {
	m.mu.Lock()
	m.rel = rel
	m.mu.Unlock()
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func makeRelease(t *testing.T, version string, seed func(*sql.DB)) *testRelease {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ow.sqlite")
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(testOWSchema); err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO meta(key, value) VALUES ('version', ?)`, version); err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	if seed != nil {
		seed(conn)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	dbRaw, err := os.ReadFile(path)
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
	tax := *taxonomy.Embedded()
	tax.Version = "tax-" + version
	taxRaw, err := json.Marshal(tax)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"taxonomy.json":          taxRaw,
		"NOTICE.md":              []byte("# Notice " + version + "\n"),
		"openwarnings.sqlite.gz": gzBuf.Bytes(),
	}
	manifest := openwarnings.Manifest{
		Version:         version,
		SchemaVersion:   "0.1.0",
		TaxonomyVersion: tax.Version,
		GeneratedAt:     "2026-12-25T14:00:00Z",
		Counts:          openwarnings.Counts{Domains: int64(len(tax.Domains)), TaxonomyWarnings: int64(len(tax.Warnings))},
	}
	for _, name := range []string{"taxonomy.json", "NOTICE.md", "openwarnings.sqlite.gz"} {
		manifest.Artifacts = append(manifest.Artifacts, openwarnings.Artifact{
			Name:      name,
			SHA256:    sha256Hex(files[name]),
			SizeBytes: int64(len(files[name])),
		})
	}
	manifest.Artifacts = append(manifest.Artifacts, openwarnings.Artifact{
		Name:      "openwarnings.sqlite",
		SHA256:    sha256Hex(dbRaw),
		SizeBytes: int64(len(dbRaw)),
	})
	return &testRelease{files: files, manifest: manifest}
}

func seedWarning(t *testing.T, conn *sql.DB, workID, warningID, label, domain, severity string, spoiler int, sourceID, note string) {
	t.Helper()
	srcJSON, _ := json.Marshal([]string{sourceID})
	stmts := []struct {
		q    string
		args []any
	}{
		{`INSERT OR IGNORE INTO domains(id, label, description) VALUES (?, ?, '')`, []any{domain, domain}},
		{`INSERT OR IGNORE INTO taxonomy(id, domain, label, description, media_types_json, aliases_json) VALUES (?, ?, ?, '', '["book"]', '[]')`, []any{warningID, domain, label}},
		{`INSERT INTO work_warnings(work_id, warning_id, severity, spoiler, sources_json, last_updated_at) VALUES (?, ?, ?, ?, ?, '2026-12-01T00:00:00Z')`, []any{workID, warningID, severity, spoiler, string(srcJSON)}},
		{`INSERT INTO work_assertions(work_id, warning_id, source_id, severity, spoiler, source_url, source_updated_at, ingested_at, note) VALUES (?, ?, ?, ?, ?, 'https://example.test/src', '2026-12-01T00:00:00Z', '2026-12-02T00:00:00Z', ?)`, []any{workID, warningID, sourceID, severity, spoiler, note}},
	}
	for _, st := range stmts {
		if _, err := conn.Exec(st.q, st.args...); err != nil {
			t.Fatal(err)
		}
	}
}

func seedBook(t *testing.T, conn *sql.DB, id, title, author, status string, ids ...[2]string) {
	t.Helper()
	creators, _ := json.Marshal([]string{author})
	if _, err := conn.Exec(`INSERT INTO works(id, media_type, title, creators_json, match_key, warning_status, updated_at) VALUES (?, 'book', ?, ?, '', ?, '2026-12-01T00:00:00Z')`,
		id, title, string(creators), status); err != nil {
		t.Fatal(err)
	}
	for _, pair := range ids {
		if _, err := conn.Exec(`INSERT INTO work_identifiers(work_id, namespace, value) VALUES (?, ?, ?)`, id, pair[0], pair[1]); err != nil {
			t.Fatal(err)
		}
	}
}

type overlayEnv struct {
	store  *library.Store
	conn   *sql.DB
	owSvc  *openwarnings.Service
	mirror *testMirror
	alice  string
	bob    string
}

func newOverlayEnv(t *testing.T, initial *testRelease) overlayEnv {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	m := &testMirror{rel: initial}
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)

	control, err := db.OpenControl(filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = control.Close() })
	owState, err := openwarnings.NewControlStateStore(control)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := openwarnings.NewService(context.Background(), openwarnings.Config{
		StateStore: owState,
		DataDir:    dir,
		BaseURL:    srv.URL + "/",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.SyncNow(context.Background()); err != nil {
		t.Fatal(err)
	}

	store := library.NewStore(conn, filepath.Join(dir, "covers"))
	store.SetTaxonomyProvider(svc.Taxonomy)
	store.SetOpenWarningsLookup(owAdapter{svc: svc})

	as := auth.NewStore(conn)
	alice, err := as.CreateUser(context.Background(), "alice@example.test", "Alice", "password123", "admin")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := as.CreateUser(context.Background(), "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	return overlayEnv{store: store, conn: conn, owSvc: svc, mirror: m, alice: alice.ID, bob: bob.ID}
}

type stubResolver struct {
	isbn map[string]*library.CandidateBook
	find []library.CandidateBook
}

func (r stubResolver) LookupISBN(_ context.Context, isbn string) (*library.CandidateBook, error) {
	return r.isbn[isbn], nil
}

func (r stubResolver) LookupASIN(context.Context, string) (*library.CandidateBook, error) {
	return nil, nil
}

func (r stubResolver) Search(context.Context, string) ([]library.CandidateBook, error) {
	return r.find, nil
}

func TestOpenWarningsOverlayCascadeSuppressionsAndLiveSwap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	spiders, ok := taxonomy.Embedded().LookupWarning("Spiders")
	if !ok {
		t.Fatal("missing Spiders in taxonomy")
	}

	v1 := makeRelease(t, "1.0.0", func(c *sql.DB) {
		seedBook(t, c, "b-isbn13", "Book 13", "Author 13", "has_warnings", [2]string{"isbn13", "9780441172719"})
		seedWarning(t, c, "b-isbn13", "ow.gore", "Gore", "Violence", "graphic", 0, "btw", "v1 gore note")
		seedWarning(t, c, "b-isbn13", spiders.ID, spiders.Label, spiders.DomainLabel, "moderate", 1, "community", "v1 spiders")
		seedWarning(t, c, "b-isbn13", "ow.grief", "Grief", "Death & Grief", "minor", 0, "btw", "v1 grief")
		seedWarning(t, c, "b-isbn13", "ow.exactlabel", "Custom Exact", "Other", "minor", 0, "btw", "v1 exact")

		seedBook(t, c, "b-isbn10", "Book 10", "Author 10", "has_warnings", [2]string{"isbn10", "0441478123"})
		seedWarning(t, c, "b-isbn10", "ow.war", "War", "Violence", "moderate", 0, "btw", "via isbn10")

		seedBook(t, c, "b-olkey", "Book OL", "Author OL", "has_warnings", [2]string{"openlibrary_work", "OL999W"})
		seedWarning(t, c, "b-olkey", "ow.fire", "Fire", "Disasters", "minor", 0, "btw", "via olkey")

		seedBook(t, c, "b-match", "The Great Quest", "Jane Doe", "has_warnings")
		if _, err := c.Exec(`UPDATE works SET match_key = 'great quest::jane doe' WHERE id = 'b-match'`); err != nil {
			t.Fatal(err)
		}
		seedWarning(t, c, "b-match", "ow.storm", "Storm", "Disasters", "minor", 0, "btw", "via match key")

		seedBook(t, c, "b-none", "Clean Book", "Calm Author", "verified_none", [2]string{"isbn13", "9780140449136"})
	})
	env := newOverlayEnv(t, v1)

	// 1. isbn13 match + all suppression rules (override ID, alias taxonomy ID, normalized label, dismissal).
	w13, err := env.store.CreateWork(ctx, env.alice, library.CreateWorkInput{
		Title: "Book 13", ISBN: "9780441172719", Owned: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.AddContentWarning(ctx, env.alice, w13.ID, library.ContentWarningInput{
		Label: "My Gore Note", Severity: "minor", Note: "Local override wins", OpenWarningsID: "ow.gore",
	}); err != nil {
		t.Fatal(err)
	}
	// Alias "arachnophobia" maps to canonical Spiders ID -> suppresses spiders.ID dataset row.
	if _, err := env.store.AddContentWarning(ctx, env.alice, w13.ID, library.ContentWarningInput{
		Label: "Arachnophobia", Severity: "graphic",
	}); err != nil {
		t.Fatal(err)
	}
	// StoryGraph imported row suppresses dataset row with same normalized label.
	if err := env.store.ImportContentWarnings(ctx, env.alice, w13.ID, []library.ContentWarningInput{
		{Label: "  custom   exact ", Severity: "moderate"},
	}, "StoryGraph"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.DismissContentWarning(ctx, env.alice, w13.ID, "ow.grief", "Grief"); err != nil {
		t.Fatal(err)
	}

	d13, err := env.store.GetWork(ctx, env.alice, w13.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d13.ContentWarningStatus != library.ContentWarningStatusHasWarnings || len(d13.ContentWarnings) != 3 {
		t.Fatalf("w13 warnings=%+v status=%q, want 3 local winners", d13.ContentWarnings, d13.ContentWarningStatus)
	}
	for _, cw := range d13.ContentWarnings {
		if cw.Origin != library.ContentWarningOriginLocal {
			t.Fatalf("expected only local rows after suppression, got %+v", cw)
		}
	}

	// Bulk dataset rows must never be persisted into onshelf.db.
	var storedCount int
	if err := env.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_content_warnings WHERE work_id = ?`, w13.ID).Scan(&storedCount); err != nil {
		t.Fatal(err)
	}
	if storedCount != 3 {
		t.Fatalf("onshelf.db work_content_warnings count = %d, want 3", storedCount)
	}

	// 2. isbn10, openlibrary_work, and match_key cascade hits.
	w10, err := env.store.CreateWork(ctx, env.alice, library.CreateWorkInput{Title: "Other Title", Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.conn.ExecContext(ctx, `INSERT INTO editions(id, work_id, isbn10, isbn13, created_at) VALUES ('ed-10', ?, '0441478123', '', 1)`, w10.ID); err != nil {
		t.Fatal(err)
	}
	d10, err := env.store.GetWork(ctx, env.alice, w10.ID)
	if err != nil || len(d10.ContentWarnings) != 1 || d10.ContentWarnings[0].Label != "War" || d10.ContentWarnings[0].Origin != library.ContentWarningOriginOpenWarnings {
		t.Fatalf("isbn10 cascade got=%+v err=%v", d10, err)
	}

	wOL, err := env.store.CreateWork(ctx, env.alice, library.CreateWorkInput{
		Title: "Different OL Title", OpenLibraryWorkKey: "/works/OL999W", Owned: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	dOL, err := env.store.GetWork(ctx, env.alice, wOL.ID)
	if err != nil || len(dOL.ContentWarnings) != 1 || dOL.ContentWarnings[0].Label != "Fire" || len(dOL.ContentWarnings[0].Assertions) != 1 {
		t.Fatalf("openlibrary_work cascade got=%+v err=%v", dOL, err)
	}

	wMK, err := env.store.CreateWork(ctx, env.alice, library.CreateWorkInput{
		Title: "The Great Quest", Authors: []string{"Jane Doe"}, Owned: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	dMK, err := env.store.GetWork(ctx, env.alice, wMK.ID)
	if err != nil || len(dMK.ContentWarnings) != 1 || dMK.ContentWarnings[0].Label != "Storm" {
		t.Fatalf("match_key cascade got=%+v err=%v", dMK, err)
	}

	// Dismissing the only dataset warning yields status='unreviewed'.
	if _, err := env.store.DismissContentWarning(ctx, env.alice, wMK.ID, "ow.storm", "Storm"); err != nil {
		t.Fatal(err)
	}
	dMK, err = env.store.GetWork(ctx, env.alice, wMK.ID)
	if err != nil || len(dMK.ContentWarnings) != 0 || dMK.ContentWarningStatus != library.ContentWarningStatusUnreviewed {
		t.Fatalf("all-dismissed status got=%+v err=%v, want unreviewed", dMK, err)
	}

	// 3. verified_none stays verified_none when empty, flips to has_warnings when a local warning exists.
	wNone, err := env.store.CreateWork(ctx, env.alice, library.CreateWorkInput{
		Title: "Clean Book", ISBN: "9780140449136", Owned: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	dNone, err := env.store.GetWork(ctx, env.alice, wNone.ID)
	if err != nil || dNone.ContentWarningStatus != library.ContentWarningStatusVerifiedNone {
		t.Fatalf("verified_none got=%+v err=%v", dNone, err)
	}
	if _, err := env.store.AddContentWarning(ctx, env.alice, wNone.ID, library.ContentWarningInput{Label: "Personal Note"}); err != nil {
		t.Fatal(err)
	}
	dNone, err = env.store.GetWork(ctx, env.alice, wNone.ID)
	if err != nil || dNone.ContentWarningStatus != library.ContentWarningStatusHasWarnings {
		t.Fatalf("verified_none + local warning got=%+v err=%v, want has_warnings", dNone, err)
	}

	// 4. Live dataset version swap preserves local overrides and dismissals while surfacing new dataset warnings.
	v2 := makeRelease(t, "2.0.0", func(c *sql.DB) {
		seedBook(t, c, "b-isbn13", "Book 13", "Author 13", "has_warnings", [2]string{"isbn13", "9780441172719"})
		seedWarning(t, c, "b-isbn13", "ow.gore", "Gore Updated", "Violence", "graphic", 0, "btw", "v2 gore note")
		seedWarning(t, c, "b-isbn13", "ow.grief", "Grief Renamed", "Death & Grief", "graphic", 1, "btw", "v2 grief")
		seedWarning(t, c, "b-isbn13", "ow.new", "New Hazard", "Other", "moderate", 0, "community", "added in v2")
	})
	env.mirror.publish(v2)
	if err := env.owSvc.SyncNow(ctx); err != nil {
		t.Fatal(err)
	}

	d13v2, err := env.store.GetWork(ctx, env.alice, w13.ID)
	if err != nil {
		t.Fatal(err)
	}
	gotLabels := map[string]string{}
	for _, cw := range d13v2.ContentWarnings {
		gotLabels[cw.Label] = cw.Origin
	}
	if gotLabels["My Gore Note"] != library.ContentWarningOriginLocal ||
		gotLabels["New Hazard"] != library.ContentWarningOriginOpenWarnings ||
		gotLabels["Gore Updated"] != "" || gotLabels["Grief Renamed"] != "" {
		t.Fatalf("unexpected warnings after v2 swap: %+v", d13v2.ContentWarnings)
	}
}

func TestCheckBookUnownedOverlaysAndPrivateWishlistIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	rel := makeRelease(t, "1.0.0", func(c *sql.DB) {
		seedBook(t, c, "b-priv", "Secret Wish", "Wish Author", "has_warnings", [2]string{"isbn13", "9780441172719"})
		seedWarning(t, c, "b-priv", "ow.dataset", "Dataset Warning", "Violence", "moderate", 0, "btw", "public dataset note")

		seedBook(t, c, "b-cand1", "First Candidate", "Author One", "has_warnings", [2]string{"openlibrary_work", "OLCAND1W"})
		seedWarning(t, c, "b-cand1", "ow.cand1", "Cand One Hazard", "Violence", "graphic", 0, "btw", "")

		seedBook(t, c, "b-cand2", "Second Candidate", "Author Two", "verified_none", [2]string{"isbn13", "9780140449136"})
	})
	env := newOverlayEnv(t, rel)

	// Bob has a private unowned wishlist entry with local warnings and a dismissal of ow.dataset.
	bobWish, err := env.store.CreateWork(ctx, env.bob, library.CreateWorkInput{
		Title: "Secret Wish", Authors: []string{"Wish Author"}, ISBN: "9780441172719", Status: "tbr",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.AddContentWarning(ctx, env.bob, bobWish.ID, library.ContentWarningInput{
		Label: "Bob Private Warning", Severity: "graphic", Note: "secret bob note",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.DismissContentWarning(ctx, env.bob, bobWish.ID, "ow.dataset", "Dataset Warning"); err != nil {
		t.Fatal(err)
	}

	// Alice checks the same ISBN with no resolver (bare ISBN miss): must NOT expose Bob's local row or dismissal.
	bare, err := env.store.CheckBook(ctx, env.alice, "9780441172719", nil)
	if err != nil {
		t.Fatal(err)
	}
	if bare.Work != nil || bare.Verdict != "not_in_library" {
		t.Fatalf("expected unowned miss for Bob's private wishlist, got %+v", bare)
	}
	if bare.ContentWarningStatus != library.ContentWarningStatusHasWarnings || len(bare.ContentWarnings) != 1 || bare.ContentWarnings[0].Label != "Dataset Warning" {
		t.Fatalf("bare ISBN privacy isolation failed: warnings=%+v status=%q", bare.ContentWarnings, bare.ContentWarningStatus)
	}

	// Text check miss returning multiple unowned candidates overlays every candidate and matches top-level verdict to candidate[0].
	res, err := env.store.CheckBook(ctx, env.alice, "unknown query", stubResolver{
		find: []library.CandidateBook{
			{Title: "First Candidate", Authors: []string{"Author One"}, OpenLibraryWorkKey: "/works/OLCAND1W"},
			{Title: "Second Candidate", Authors: []string{"Author Two"}, ISBN13: "9780140449136"},
			{Title: "Third Unknown", Authors: []string{"Nobody"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Candidates) != 3 {
		t.Fatalf("candidates len = %d, want 3", len(res.Candidates))
	}
	if res.ContentWarningStatus != library.ContentWarningStatusHasWarnings || len(res.ContentWarnings) != 1 || res.ContentWarnings[0].Label != "Cand One Hazard" {
		t.Fatalf("top-level verdict missing candidate[0] overlay: %+v", res.CheckVerdict)
	}
	if res.Candidates[0].ContentWarningStatus != library.ContentWarningStatusHasWarnings || len(res.Candidates[0].ContentWarnings) != 1 {
		t.Fatalf("candidate[0] overlay unexpected: %+v", res.Candidates[0].CheckVerdict)
	}
	if res.Candidates[1].ContentWarningStatus != library.ContentWarningStatusVerifiedNone || res.Candidates[1].ContentWarnings == nil || len(res.Candidates[1].ContentWarnings) != 0 {
		t.Fatalf("candidate[1] overlay unexpected: %+v", res.Candidates[1].CheckVerdict)
	}
	if res.Candidates[2].ContentWarningStatus != library.ContentWarningStatusUnreviewed || res.Candidates[2].ContentWarnings == nil || len(res.Candidates[2].ContentWarnings) != 0 {
		t.Fatalf("candidate[2] overlay unexpected: %+v", res.Candidates[2].CheckVerdict)
	}
}

func TestOpenWarningsOfflineISBNSelectionParity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	rel := makeRelease(t, "1.0.0", func(c *sql.DB) {
		seedBook(t, c, "b-979-order", "Dataset Only Title", "Dataset Author", "has_warnings", [2]string{"isbn13", "9798212345675"})
		seedWarning(t, c, "b-979-order", "ow.fire", "Fire", "Disasters", "moderate", 0, "btw", "indexed 979")

		seedBook(t, c, "b-979-tie", "Another Dataset Title", "Other Author", "has_warnings", [2]string{"isbn13", "9798200000012"})
		seedWarning(t, c, "b-979-tie", "ow.storm", "Storm", "Disasters", "minor", 0, "btw", "tiebreak 979")
	})
	env := newOverlayEnv(t, rel)

	wOrder, err := env.store.CreateWork(ctx, env.alice, library.CreateWorkInput{Title: "Unmatched Local Title", Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	wTie, err := env.store.CreateWork(ctx, env.alice, library.CreateWorkInput{Title: "Unmatched Tie Title", Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	// First-added ISBN-13-only edition has the indexed 979 ISBN; later edition is lexically smaller and unindexed.
	// Tied-timestamp editions insert unindexed ed-b before indexed ed-a so id ASC breaks the tie identically online and offline.
	editions := []struct {
		id, workID, isbn13 string
		createdAt          int64
	}{
		{"ed-first", wOrder.ID, "9798212345675", 1},
		{"ed-later", wOrder.ID, "9791234567896", 2},
		{"ed-b", wTie.ID, "9791200000013", 5},
		{"ed-a", wTie.ID, "9798200000012", 5},
	}
	for _, ed := range editions {
		if _, err := env.conn.ExecContext(ctx, `INSERT INTO editions(id, work_id, isbn10, isbn13, created_at) VALUES (?, ?, '', ?, ?)`,
			ed.id, ed.workID, ed.isbn13, ed.createdAt); err != nil {
			t.Fatal(err)
		}
	}

	offline, err := env.store.OfflineWorks(ctx, env.alice)
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]library.OfflineWork, len(offline))
	for _, w := range offline {
		byID[w.ID] = w
	}

	for _, tc := range []struct {
		workID    string
		wantID    string
		wantLabel string
		wantISBNs []string
	}{
		{wOrder.ID, "ow.fire", "Fire", []string{"9791234567896", "9798212345675"}},
		{wTie.ID, "ow.storm", "Storm", []string{"9791200000013", "9798200000012"}},
	} {
		detail, err := env.store.GetWork(ctx, env.alice, tc.workID)
		if err != nil {
			t.Fatal(err)
		}
		if detail.ContentWarningStatus != library.ContentWarningStatusHasWarnings ||
			len(detail.ContentWarnings) != 1 ||
			detail.ContentWarnings[0].WarningID != tc.wantID ||
			detail.ContentWarnings[0].Label != tc.wantLabel ||
			detail.ContentWarnings[0].Origin != library.ContentWarningOriginOpenWarnings {
			t.Fatalf("online %s got status=%q warnings=%+v, want %s", tc.workID, detail.ContentWarningStatus, detail.ContentWarnings, tc.wantID)
		}
		off := byID[tc.workID]
		if off.ContentWarningStatus != library.ContentWarningStatusHasWarnings ||
			len(off.ContentWarnings) != 1 ||
			off.ContentWarnings[0].WarningID != tc.wantID ||
			off.ContentWarnings[0].Label != tc.wantLabel ||
			off.ContentWarnings[0].Origin != library.ContentWarningOriginOpenWarnings {
			t.Fatalf("offline %s got status=%q warnings=%+v, want %s", tc.workID, off.ContentWarningStatus, off.ContentWarnings, tc.wantID)
		}
		if !slices.Equal(off.ISBN13s, tc.wantISBNs) || len(off.ISBN10s) != 0 {
			t.Fatalf("offline %s ISBN lists got13=%v got10=%v, want13=%v empty10", tc.workID, off.ISBN13s, off.ISBN10s, tc.wantISBNs)
		}
	}
}

type failingOWLookup struct{ err error }

func (l failingOWLookup) LookupBook(context.Context, library.OpenWarningsQuery) (*library.OpenWarningsResult, error) {
	return nil, l.err
}

func (l failingOWLookup) LookupBooksBatch(context.Context, []library.OpenWarningsQuery) ([]*library.OpenWarningsResult, error) {
	return nil, l.err
}

func TestGetWorkOpenWarningsLookupErrorPropagates(t *testing.T) {
	t.Parallel()
	env := newOverlayEnv(t, makeRelease(t, "1.0.0", func(*sql.DB) {}))
	ctx := context.Background()
	w, err := env.store.CreateWork(ctx, env.alice, library.CreateWorkInput{
		Title: "Local Warned", ISBN: "9780441172719", Owned: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.AddContentWarning(ctx, env.alice, w.ID, library.ContentWarningInput{
		Label: "Local Gore", Severity: "minor",
	}); err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("openwarnings unavailable")
	env.store.SetOpenWarningsLookup(failingOWLookup{err: sentinel})

	detail, err := env.store.GetWork(ctx, env.alice, w.ID)
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected wrapped sentinel, got err=%v", err)
	}
	if detail != nil {
		t.Fatalf("expected nil detail on lookup failure, got %+v", detail)
	}
}

type staticOWLookup struct {
	byAuthor map[string]*library.OpenWarningsResult
}

func (l staticOWLookup) LookupBook(_ context.Context, q library.OpenWarningsQuery) (*library.OpenWarningsResult, error) {
	return l.byAuthor[q.Author], nil
}

func (l staticOWLookup) LookupBooksBatch(_ context.Context, qs []library.OpenWarningsQuery) ([]*library.OpenWarningsResult, error) {
	out := make([]*library.OpenWarningsResult, len(qs))
	for i, q := range qs {
		out[i] = l.byAuthor[q.Author]
	}
	return out, nil
}

func TestOpenWarningsOverlayDeprecatedTaxonomySuppression(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	as := auth.NewStore(conn)
	alice, err := as.CreateUser(ctx, "alice@example.test", "Alice", "password123", "admin")
	if err != nil {
		t.Fatal(err)
	}

	tax, err := taxonomy.Parse([]byte(`{
		"version": "dep-1",
		"domains": [{"id": "violence", "label": "Violence"}],
		"warnings": [
			{"id": "violence.old", "domain": "violence", "label": "Old violence", "aliases": ["legacy violence"], "deprecated": true, "replaced_by": "violence.new"},
			{"id": "violence.new", "domain": "violence", "label": "New violence"}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}

	const (
		authorNew = "Author New"
		authorOld = "Author Old"
	)
	store := library.NewStore(conn, filepath.Join(dir, "covers"))
	store.SetTaxonomyProvider(func() *taxonomy.Taxonomy { return tax })
	store.SetOpenWarningsLookup(staticOWLookup{
		byAuthor: map[string]*library.OpenWarningsResult{
			authorNew: {
				WarningStatus: library.ContentWarningStatusHasWarnings,
				Warnings: []library.OpenWarningsRolledUpWarning{
					{WarningID: "violence.new", Label: "New violence", Domain: "Violence", Severity: "moderate", Note: "dataset note"},
				},
			},
			authorOld: {
				WarningStatus: library.ContentWarningStatusHasWarnings,
				Warnings: []library.OpenWarningsRolledUpWarning{
					{WarningID: "violence.old", Label: "Old violence", Domain: "Violence", Severity: "moderate", Note: "dataset note"},
				},
			},
		},
	})

	create := func(title, author string) string {
		t.Helper()
		w, err := store.CreateWork(ctx, alice.ID, library.CreateWorkInput{
			Title: title, Authors: []string{author}, Owned: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return w.ID
	}

	// 1. Local deprecated X suppresses dataset Y in merge, and countUnmodifiedDatasetWarnings excludes Y.
	wLocalX := create("Local X Overrides Dataset Y", authorNew)
	if _, err := store.AddContentWarning(ctx, alice.ID, wLocalX, library.ContentWarningInput{
		Label: "My Old Note", Severity: "graphic", Note: "local override", OpenWarningsID: "violence.old",
	}); err != nil {
		t.Fatal(err)
	}
	dLocalX, err := store.GetWork(ctx, alice.ID, wLocalX)
	if err != nil {
		t.Fatal(err)
	}
	if len(dLocalX.ContentWarnings) != 1 || dLocalX.ContentWarnings[0].Origin != library.ContentWarningOriginLocal || dLocalX.ContentWarnings[0].Label != "My Old Note" {
		t.Fatalf("local X should suppress dataset Y in merge, got %+v", dLocalX.ContentWarnings)
	}
	draftX, err := store.PrepareOpenWarningsContribution(ctx, alice.ID, wLocalX)
	if err != nil {
		t.Fatal(err)
	}
	if draftX.ExcludedDatasetCount != 0 || len(draftX.EligibleWarnings) != 1 || draftX.EligibleWarnings[0].CanonicalID != "violence.new" {
		t.Fatalf("countUnmodifiedDatasetWarnings should exclude Y when local X exists, got %+v", draftX)
	}

	// Identical local deprecated X vs dataset Y agrees with classifyManualWarning.
	wIdentical := create("Identical Local X vs Dataset Y", authorNew)
	if _, err := store.AddContentWarning(ctx, alice.ID, wIdentical, library.ContentWarningInput{
		Label: "Old violence", Severity: "moderate", Note: "dataset note", OpenWarningsID: "violence.old",
	}); err != nil {
		t.Fatal(err)
	}
	draftIdent, err := store.PrepareOpenWarningsContribution(ctx, alice.ID, wIdentical)
	if err != nil {
		t.Fatal(err)
	}
	if draftIdent.ExcludedDatasetCount != 0 || draftIdent.ExcludedIdenticalCount != 1 || len(draftIdent.EligibleWarnings) != 0 {
		t.Fatalf("expected excludedDataset=0 excludedIdentical=1 eligible=0, got %+v", draftIdent)
	}

	// 2. Dismissal of deprecated X hides dataset Y.
	wDismissX := create("Dismiss X Hides Y", authorNew)
	if _, err := store.DismissContentWarning(ctx, alice.ID, wDismissX, "violence.old", "Old violence"); err != nil {
		t.Fatal(err)
	}
	dDismissX, err := store.GetWork(ctx, alice.ID, wDismissX)
	if err != nil {
		t.Fatal(err)
	}
	if len(dDismissX.ContentWarnings) != 0 || dDismissX.ContentWarningStatus != library.ContentWarningStatusUnreviewed {
		t.Fatalf("dismissal of X should hide dataset Y, got warnings=%+v status=%q", dDismissX.ContentWarnings, dDismissX.ContentWarningStatus)
	}

	// 3. Local canonical Y suppresses dataset deprecated X.
	wLocalY := create("Local Y Overrides Dataset X", authorOld)
	if _, err := store.AddContentWarning(ctx, alice.ID, wLocalY, library.ContentWarningInput{
		Label: "My New Note", Severity: "minor", Note: "local canonical", OpenWarningsID: "violence.new",
	}); err != nil {
		t.Fatal(err)
	}
	dLocalY, err := store.GetWork(ctx, alice.ID, wLocalY)
	if err != nil {
		t.Fatal(err)
	}
	if len(dLocalY.ContentWarnings) != 1 || dLocalY.ContentWarnings[0].Origin != library.ContentWarningOriginLocal || dLocalY.ContentWarnings[0].Label != "My New Note" {
		t.Fatalf("local Y should suppress dataset X in merge, got %+v", dLocalY.ContentWarnings)
	}
	draftY, err := store.PrepareOpenWarningsContribution(ctx, alice.ID, wLocalY)
	if err != nil {
		t.Fatal(err)
	}
	if draftY.ExcludedDatasetCount != 0 || len(draftY.EligibleWarnings) != 1 {
		t.Fatalf("countUnmodifiedDatasetWarnings should exclude X when local Y exists, got %+v", draftY)
	}

	// 4. Local warning matching deprecated X by alias/label (without WarningID) suppresses dataset Y.
	wAliasX := create("Alias X Overrides Dataset Y", authorNew)
	if _, err := store.AddContentWarning(ctx, alice.ID, wAliasX, library.ContentWarningInput{
		Label: "legacy violence", Severity: "minor",
	}); err != nil {
		t.Fatal(err)
	}
	dAliasX, err := store.GetWork(ctx, alice.ID, wAliasX)
	if err != nil {
		t.Fatal(err)
	}
	if len(dAliasX.ContentWarnings) != 1 || dAliasX.ContentWarnings[0].Origin != library.ContentWarningOriginLocal || dAliasX.ContentWarnings[0].Label != "legacy violence" {
		t.Fatalf("local alias for deprecated X should suppress dataset Y, got %+v", dAliasX.ContentWarnings)
	}
}
