package openwarnings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/openwarnings/taxonomy"
)

const openWarningsSchemaSQL = `
CREATE TABLE meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE domains (
	id TEXT PRIMARY KEY,
	label TEXT NOT NULL,
	description TEXT NOT NULL
);
CREATE TABLE taxonomy (
	id TEXT PRIMARY KEY,
	domain TEXT NOT NULL,
	parent TEXT NOT NULL DEFAULT '',
	label TEXT NOT NULL,
	description TEXT NOT NULL,
	media_types_json TEXT NOT NULL,
	aliases_json TEXT NOT NULL,
	deprecated INTEGER NOT NULL DEFAULT 0,
	replaced_by TEXT NOT NULL DEFAULT ''
);
CREATE TABLE works (
	id TEXT PRIMARY KEY,
	media_type TEXT NOT NULL,
	title TEXT NOT NULL,
	creators_json TEXT NOT NULL,
	release_year INTEGER,
	match_key TEXT NOT NULL,
	warning_status TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX idx_works_media_match ON works (media_type, match_key);
CREATE TABLE work_identifiers (
	work_id TEXT NOT NULL,
	namespace TEXT NOT NULL,
	value TEXT NOT NULL,
	PRIMARY KEY (work_id, namespace, value)
);
CREATE INDEX idx_work_identifiers_ns_val ON work_identifiers (namespace, value);
CREATE TABLE work_warnings (
	work_id TEXT NOT NULL,
	warning_id TEXT NOT NULL,
	severity TEXT NOT NULL,
	spoiler INTEGER NOT NULL,
	sources_json TEXT NOT NULL,
	last_updated_at TEXT NOT NULL,
	PRIMARY KEY (work_id, warning_id)
);
CREATE TABLE work_assertions (
	work_id TEXT NOT NULL,
	warning_id TEXT NOT NULL,
	source_id TEXT NOT NULL,
	severity TEXT NOT NULL,
	spoiler INTEGER NOT NULL,
	scope TEXT NOT NULL DEFAULT '',
	source_url TEXT NOT NULL DEFAULT '',
	source_rev TEXT NOT NULL DEFAULT '',
	source_updated_at TEXT NOT NULL DEFAULT '',
	ingested_at TEXT NOT NULL,
	note TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_work_assertions_work ON work_assertions (work_id);
`

func buildDatasetSQLite(t *testing.T, version string, seed func(*sql.DB)) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ow.sqlite")
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(openWarningsSchemaSQL); err != nil {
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
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func newDatasetRelease(t *testing.T, version string, seed func(*sql.DB)) *release {
	t.Helper()
	tax := *taxonomy.Embedded()
	tax.Version = "tax-" + version
	taxRaw, err := json.Marshal(tax)
	if err != nil {
		t.Fatal(err)
	}
	dbRaw := buildDatasetSQLite(t, version, seed)
	r := &release{files: map[string][]byte{
		artifactTaxonomy: taxRaw,
		artifactNotice:   []byte("# Notice " + version + "\n"),
		artifactSQLiteGz: gz(t, dbRaw),
	}}
	r.manifest = Manifest{
		Version: version, SchemaVersion: "0.1.0", TaxonomyVersion: tax.Version, GeneratedAt: "2026-12-25T14:05:06Z",
		Counts: Counts{Domains: 12, TaxonomyWarnings: int64(len(tax.Warnings)), Works: 4, Warnings: 4, Assertions: 5},
	}
	for _, name := range []string{artifactTaxonomy, artifactNotice, artifactSQLiteGz} {
		r.manifest.Artifacts = append(r.manifest.Artifacts, Artifact{Name: name, SHA256: sum(r.files[name]), SizeBytes: int64(len(r.files[name]))})
	}
	r.manifest.Artifacts = append(r.manifest.Artifacts, Artifact{Name: artifactSQLite, SHA256: sum(dbRaw), SizeBytes: int64(len(dbRaw))})
	return r
}

func mustExec(t *testing.T, conn *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(query, args...); err != nil {
		t.Fatalf("exec %s: %v", query, err)
	}
}

func seedLookupDataset(t *testing.T, conn *sql.DB) {
	mustExec(t, conn, `INSERT INTO domains (id, label, description) VALUES ('violence', 'Violence', 'Violence domain')`)
	mustExec(t, conn, `INSERT INTO taxonomy (id, domain, label, description, media_types_json, aliases_json) VALUES
		('gore', 'violence', 'Gore', '', '["book"]', '[]'),
		('blood', 'violence', 'Blood', '', '["book"]', '[]'),
		('gun-violence', 'violence', 'Gun Violence', '', '["book"]', '[]')`)

	// Book w1: matches isbn13 (also has isbn10/OL/match_key to verify precedence).
	mustExec(t, conn, `INSERT INTO works (id, media_type, title, creators_json, match_key, warning_status, updated_at) VALUES
		('w1', 'book', 'The Book One', '["Alice Author"]', 'book one::alice author', 'has_warnings', '2026-01-02T00:00:00Z'),
		('w2', 'book', 'Book Two', '["Bob Writer"]', 'book two::bob writer', 'verified_none', '2026-01-03T00:00:00Z'),
		('w3', 'book', 'Café Noir', '["José Núñez"]', 'café noir::josé núñez', 'unreviewed', '2026-01-04T00:00:00Z'),
		('w4', 'book', 'Untitled Solo', '[]', 'untitled solo::', 'has_warnings', '2026-01-05T00:00:00Z'),
		('m1', 'film', 'The Film', '["Alice Author"]', 'film::alice author', 'has_warnings', '2026-01-06T00:00:00Z')`)

	mustExec(t, conn, `INSERT INTO work_identifiers (work_id, namespace, value) VALUES
		('w1', 'isbn13', '9780441172719'),
		('w1', 'isbn10', '0441172717'),
		('w1', 'openlibrary_work', 'OL1W'),
		('w2', 'isbn10', '012345678X'),
		('w3', 'openlibrary_work', 'OL3W'),
		('m1', 'isbn13', '9789999999999'),
		('m1', 'isbn10', '999999999X'),
		('m1', 'openlibrary_work', 'OLFILM1W')`)

	// w1 warnings: gore (graphic, spoiler=1, two sources), blood (moderate), gun-violence (unknown -> ''), custom-missing (no taxonomy row, no assertions).
	mustExec(t, conn, `INSERT INTO work_warnings (work_id, warning_id, severity, spoiler, sources_json, last_updated_at) VALUES
		('w1', 'gore', 'graphic', 1, '["btw","community"]', '2026-02-01T00:00:00Z'),
		('w1', 'blood', 'moderate', 0, '["btw"]', '2026-01-10T00:00:00Z'),
		('w1', 'gun-violence', 'unknown', 0, '["custom_src"]', '2026-01-11T00:00:00Z'),
		('w1', 'custom-missing', 'minor', 0, '[]', '2026-01-12T00:00:00Z'),
		('w4', 'blood', 'minor', 0, '["btw"]', '2026-01-15T00:00:00Z')`)

	mustExec(t, conn, `INSERT INTO work_assertions (work_id, warning_id, source_id, severity, spoiler, scope, source_url, source_rev, source_updated_at, ingested_at, note) VALUES
		('w1', 'gore', 'btw', 'moderate', 0, 'chapter', 'https://btw.example/old', 'r1', '2026-01-15T00:00:00Z', '2026-01-16T00:00:00Z', 'Older note'),
		('w1', 'gore', 'community', 'graphic', 1, 'book', 'https://ow.example/new', 'r2', '2026-02-01T00:00:00Z', '2026-02-02T00:00:00Z', 'Newest note'),
		('w1', 'gore', 'aaa_tie', 'minor', 0, 'book', 'https://tie.example', 'r3', '2026-02-01T00:00:00Z', '2026-02-02T00:00:00Z', 'Tiebreak comes before community'),
		('w1', 'gun-violence', 'custom_src', 'unknown', 0, '', 'https://custom.example', '', '2026-01-11T00:00:00Z', '2026-01-12T00:00:00Z', 'Unknown severity'),
		('w1', 'blood', 'btw', 'moderate', 0, '', '', '', '', '2026-01-10T00:00:00Z', '')`)
}

func TestMatchKeyAndNormalizeOpenLibraryWorkID(t *testing.T) {
	t.Parallel()
	matchCases := []struct {
		title, author, matchKey string
		wantMiss                bool
	}{
		{title: "The Left Hand of Darkness", author: "Ursula K. Le Guin", matchKey: "left hand of darkness::ursula k le guin"},
		{title: "An Unkindness of Ghosts", author: "Rivers Solomon", matchKey: "unkindness of ghosts::rivers solomon"},
		{title: "A Wizard of Earthsea", author: "Ursula K. Le Guin", matchKey: "wizard of earthsea::ursula k le guin"},
		{title: "The A-Team: (Vol. 1) — Revisited!", author: "O’Connor & Co.", matchKey: "a team vol 1 revisited::o connor co"},
		{title: "Café Noir", author: "José Núñez", matchKey: "café noir::josé núñez"},
		{title: "Solo Title", author: "", matchKey: "solo title::"},
		{title: "The", author: "Author", matchKey: "the::author"},
		{title: "The the Book", author: "Author", matchKey: "the book::author"},
		{title: "   ", author: "Author", matchKey: "::author", wantMiss: true},
	}
	f := newFixture(t)
	_, srv := newMirror(t, newDatasetRelease(t, "1.0.0", func(conn *sql.DB) {
		for i, tc := range matchCases {
			id := fmt.Sprintf("mk-%d", i)
			mustExec(t, conn, `INSERT INTO works (id, media_type, title, creators_json, match_key, warning_status, updated_at) VALUES (?, 'book', ?, '[]', ?, 'verified_none', '2026-01-01T00:00:00Z')`,
				id, tc.title, tc.matchKey)
		}
	}))
	s := f.service(t, Config{BaseURL: srv.URL})
	if err := s.SyncNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i, tc := range matchCases {
		got, err := s.LookupBook(context.Background(), LookupQuery{Title: tc.title, Author: tc.author})
		if err != nil {
			t.Fatalf("LookupBook(%q, %q) err = %v", tc.title, tc.author, err)
		}
		if tc.wantMiss {
			if got != nil {
				t.Errorf("LookupBook(%q, %q) = %+v, want nil", tc.title, tc.author, got)
			}
			continue
		}
		wantID := fmt.Sprintf("mk-%d", i)
		if got == nil || got.WorkID != wantID || got.MatchedBy != "match_key" {
			t.Errorf("LookupBook(%q, %q) = %+v, want work_id=%q matched_by=match_key", tc.title, tc.author, got, wantID)
		}
	}

	olCases := map[string]string{
		"/works/OL893415W":   "OL893415W",
		"  /works/OL123W  ":  "OL123W",
		"OL456W":             "OL456W",
		"/works/":            "",
		"   ":                "",
		"/works//works/OL1W": "/works/OL1W",
	}
	for in, want := range olCases {
		if got := NormalizeOpenLibraryWorkID(in); got != want {
			t.Errorf("NormalizeOpenLibraryWorkID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLookupNotInstalledAndEmptyBatch(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.service(t, Config{})

	res, err := s.LookupBook(context.Background(), LookupQuery{ISBN13: "9780441172719"})
	if err != nil || res != nil {
		t.Fatalf("LookupBook uninstalled = (%+v, %v), want (nil, nil)", res, err)
	}
	batch, err := s.LookupBooksBatch(context.Background(), []LookupQuery{{ISBN13: "9780441172719"}})
	if err != nil || batch != nil {
		t.Fatalf("LookupBooksBatch uninstalled = (%+v, %v), want (nil, nil)", batch, err)
	}
	empty, err := s.LookupBooksBatch(context.Background(), nil)
	if err != nil || empty != nil {
		t.Fatalf("LookupBooksBatch empty = (%+v, %v), want (nil, nil)", empty, err)
	}
}

func TestLookupCascadeStatusesAndRollup(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, srv := newMirror(t, newDatasetRelease(t, "1.0.0", func(conn *sql.DB) { seedLookupDataset(t, conn) }))
	s := f.service(t, Config{BaseURL: srv.URL})
	if err := s.SyncNow(context.Background()); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()

	// Step 1: isbn13 wins over isbn10/OL/match_key pointing to other works.
	r1, err := s.LookupBook(ctx, LookupQuery{
		ISBN13:            "978-0-441-17271-9",
		ISBN10:            "012345678x",
		OpenLibraryWorkID: "/works/OL3W",
		Title:             "Untitled Solo",
	})
	if err != nil || r1 == nil || r1.WorkID != "w1" || r1.MatchedBy != "isbn13" || r1.WarningStatus != "has_warnings" {
		t.Fatalf("isbn13 hit = (%+v, %v)", r1, err)
	}
	assertW1Rollup(t, r1.Warnings)

	// Step 2: isbn10 wins over OL/match_key; lowercased 'x' normalized; verified_none has non-nil empty Warnings.
	r2, err := s.LookupBook(ctx, LookupQuery{
		ISBN13:            "978-0-000-00000-0",
		ISBN10:            "0-1234 5678-x",
		OpenLibraryWorkID: "/works/OL3W",
		Title:             "Untitled Solo",
	})
	if err != nil || r2 == nil || r2.WorkID != "w2" || r2.MatchedBy != "isbn10" || r2.WarningStatus != "verified_none" || r2.Warnings == nil || len(r2.Warnings) != 0 {
		t.Fatalf("isbn10 verified_none = (%+v, %v)", r2, err)
	}

	// Step 3: openlibrary_work strips /works/ prefix; unreviewed has non-nil empty Warnings.
	r3, err := s.LookupBook(ctx, LookupQuery{
		OpenLibraryWorkID: "/works/OL3W",
		Title:             "Untitled Solo",
	})
	if err != nil || r3 == nil || r3.WorkID != "w3" || r3.MatchedBy != "openlibrary_work" || r3.WarningStatus != "unreviewed" || r3.Warnings == nil || len(r3.Warnings) != 0 {
		t.Fatalf("openlibrary_work unreviewed = (%+v, %v)", r3, err)
	}

	// Step 4: Unicode match_key and empty-author match_key ("title::").
	r4, err := s.LookupBook(ctx, LookupQuery{Title: "Café Noir!", Author: "José Núñez"})
	if err != nil || r4 == nil || r4.WorkID != "w3" || r4.MatchedBy != "match_key" {
		t.Fatalf("unicode match_key = (%+v, %v)", r4, err)
	}
	r5, err := s.LookupBook(ctx, LookupQuery{Title: "The Untitled Solo"})
	if err != nil || r5 == nil || r5.WorkID != "w4" || r5.MatchedBy != "match_key" {
		t.Fatalf("empty author match_key = (%+v, %v)", r5, err)
	}

	// Film media_type is never matched even with exact identifiers or match_key.
	for _, q := range []LookupQuery{
		{ISBN13: "9789999999999"},
		{ISBN10: "999999999X"},
		{OpenLibraryWorkID: "/works/OLFILM1W"},
		{Title: "The Film", Author: "Alice Author"},
		{Title: "!!!", Author: "Alice Author"},
	} {
		miss, err := s.LookupBook(ctx, q)
		if err != nil || miss != nil {
			t.Fatalf("expected miss for %+v, got (%+v, %v)", q, miss, err)
		}
	}
}

func assertW1Rollup(t *testing.T, warnings []RolledUpWarning) {
	t.Helper()
	if len(warnings) != 4 {
		t.Fatalf("len(warnings) = %d, want 4: %+v", len(warnings), warnings)
	}
	wantOrder := []string{"gore", "blood", "custom-missing", "gun-violence"}
	for i, want := range wantOrder {
		if warnings[i].WarningID != want {
			t.Fatalf("warnings[%d].WarningID = %q, want %q", i, warnings[i].WarningID, want)
		}
	}

	gore := warnings[0]
	if gore.Label != "Gore" || gore.Domain != "violence" || gore.Severity != "graphic" || !gore.Spoiler ||
		!reflect.DeepEqual(gore.Sources, []string{"btw", "community"}) || gore.LastUpdatedAt != "2026-02-01T00:00:00Z" {
		t.Fatalf("gore rollup = %+v", gore)
	}
	// Tie-break on source_updated_at DESC, source_id ASC puts aaa_tie before community.
	if len(gore.Assertions) != 3 ||
		gore.Assertions[0].SourceID != "aaa_tie" || gore.Assertions[0].SourceLabel != "aaa_tie" ||
		gore.Assertions[1].SourceID != "community" || gore.Assertions[1].SourceLabel != "OpenWarnings Community" || !gore.Assertions[1].Spoiler ||
		gore.Assertions[2].SourceID != "btw" || gore.Assertions[2].SourceLabel != "BookTriggerWarnings" {
		t.Fatalf("gore assertions = %+v", gore.Assertions)
	}
	if gore.SourceLabel != "aaa_tie" || gore.SourceURL != "https://tie.example" || gore.Note != "Tiebreak comes before community" {
		t.Fatalf("gore primary provenance = (%q, %q, %q)", gore.SourceLabel, gore.SourceURL, gore.Note)
	}

	missing := warnings[2]
	if missing.Label != "custom-missing" || missing.Domain != "" || missing.Severity != "minor" ||
		missing.Assertions == nil || len(missing.Assertions) != 0 || missing.Sources == nil || len(missing.Sources) != 0 {
		t.Fatalf("missing taxonomy warning = %+v", missing)
	}

	gun := warnings[3]
	if gun.Severity != "" || len(gun.Assertions) != 1 || gun.Assertions[0].Severity != "" || gun.Assertions[0].SourceLabel != "custom_src" {
		t.Fatalf("unknown severity warning = %+v", gun)
	}
}

func TestLookupBatchAndLiveDatasetSwap(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m, srv := newMirror(t, newDatasetRelease(t, "1.0.0", func(conn *sql.DB) {
		mustExec(t, conn, `INSERT INTO domains (id, label, description) VALUES ('themes', 'Themes', '')`)
		mustExec(t, conn, `INSERT INTO taxonomy (id, domain, label, description, media_types_json, aliases_json) VALUES ('grief', 'themes', 'Grief', '', '["book"]', '[]')`)
		mustExec(t, conn, `INSERT INTO works (id, media_type, title, creators_json, match_key, warning_status, updated_at) VALUES
			('b1', 'book', 'Swap Book', '["Ann"]', 'swap book::ann', 'has_warnings', '2026-01-01T00:00:00Z')`)
		mustExec(t, conn, `INSERT INTO work_identifiers (work_id, namespace, value) VALUES ('b1', 'isbn13', '9780000000001')`)
		mustExec(t, conn, `INSERT INTO work_warnings (work_id, warning_id, severity, spoiler, sources_json, last_updated_at) VALUES
			('b1', 'grief', 'minor', 0, '["btw"]', '2026-01-01T00:00:00Z')`)
	}))
	s := f.service(t, Config{BaseURL: srv.URL})
	if err := s.SyncNow(context.Background()); err != nil {
		t.Fatal(err)
	}

	batch, err := s.LookupBooksBatch(context.Background(), []LookupQuery{
		{ISBN13: "9780000000001"},
		{ISBN13: "9780000000002"},
		{Title: "Swap Book", Author: "Ann"},
	})
	if err != nil || len(batch) != 3 || batch[0] == nil || batch[0].Warnings[0].Severity != "minor" || batch[1] != nil || batch[2] == nil || batch[2].MatchedBy != "match_key" {
		t.Fatalf("v1 batch = (%+v, %v)", batch, err)
	}

	m.publish(newDatasetRelease(t, "2.0.0", func(conn *sql.DB) {
		mustExec(t, conn, `INSERT INTO domains (id, label, description) VALUES ('themes', 'Themes', '')`)
		mustExec(t, conn, `INSERT INTO taxonomy (id, domain, label, description, media_types_json, aliases_json) VALUES ('grief', 'themes', 'Grief', '', '["book"]', '[]')`)
		mustExec(t, conn, `INSERT INTO works (id, media_type, title, creators_json, match_key, warning_status, updated_at) VALUES
			('b1', 'book', 'Swap Book', '["Ann"]', 'swap book::ann', 'has_warnings', '2026-03-01T00:00:00Z')`)
		mustExec(t, conn, `INSERT INTO work_identifiers (work_id, namespace, value) VALUES ('b1', 'isbn13', '9780000000001')`)
		mustExec(t, conn, `INSERT INTO work_warnings (work_id, warning_id, severity, spoiler, sources_json, last_updated_at) VALUES
			('b1', 'grief', 'graphic', 1, '["community"]', '2026-03-01T00:00:00Z')`)
	}))
	if err := s.SyncNow(context.Background()); err != nil {
		t.Fatal(err)
	}

	got, err := s.LookupBook(context.Background(), LookupQuery{ISBN13: "9780000000001"})
	if err != nil || got == nil || len(got.Warnings) != 1 || got.Warnings[0].Severity != "graphic" || !got.Warnings[0].Spoiler ||
		!reflect.DeepEqual(got.Warnings[0].Sources, []string{"community"}) {
		t.Fatalf("v2 lookup after swap = (%+v, %v)", got, err)
	}
}

func TestLookupSourceNormalizationAndErrors(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, srv := newMirror(t, newDatasetRelease(t, "1.0.0", func(conn *sql.DB) {
		mustExec(t, conn, `INSERT INTO works (id, media_type, title, creators_json, match_key, warning_status, updated_at) VALUES
			('w-empty-sources', 'book', 'Empty Sources', '["Author"]', 'empty sources::author', 'has_warnings', '2026-01-01T00:00:00Z'),
			('w-bad-sources', 'book', 'Bad Sources', '["Author"]', 'bad sources::author', 'has_warnings', '2026-01-02T00:00:00Z')`)
		mustExec(t, conn, `INSERT INTO work_identifiers (work_id, namespace, value) VALUES
			('w-empty-sources', 'isbn13', '9780000000101'),
			('w-bad-sources', 'isbn13', '9780000000102')`)
		mustExec(t, conn, `INSERT INTO work_warnings (work_id, warning_id, severity, spoiler, sources_json, last_updated_at) VALUES
			('w-empty-sources', 'src-blank', 'minor', 0, '', '2026-01-01T00:00:00Z'),
			('w-empty-sources', 'src-space', 'minor', 0, '   ' || char(9) || char(10) || '  ', '2026-01-01T00:00:00Z'),
			('w-empty-sources', 'src-null', 'minor', 0, 'null', '2026-01-01T00:00:00Z'),
			('w-bad-sources', 'src-corrupt', 'minor', 0, '{not-json', '2026-01-02T00:00:00Z')`)
	}))
	s := f.service(t, Config{BaseURL: srv.URL})
	if err := s.SyncNow(context.Background()); err != nil {
		t.Fatal(err)
	}

	okQuery := LookupQuery{ISBN13: "9780000000101"}
	badQuery := LookupQuery{ISBN13: "9780000000102"}

	// Blank, whitespace, and JSON null sources normalize to non-nil empty slices.
	res, err := s.LookupBook(context.Background(), okQuery)
	if err != nil || res == nil || len(res.Warnings) != 3 {
		t.Fatalf("empty sources lookup = (%+v, %v), want 3 warnings", res, err)
	}
	for _, w := range res.Warnings {
		if w.Sources == nil || len(w.Sources) != 0 {
			t.Errorf("warning %s Sources = %#v, want non-nil empty slice", w.WarningID, w.Sources)
		}
	}

	// Malformed sources fail with contextual decode error on LookupBook.
	badRes, err := s.LookupBook(context.Background(), badQuery)
	if err == nil || badRes != nil {
		t.Fatalf("LookupBook corrupt sources = (%+v, %v), want (nil, error)", badRes, err)
	}
	for _, want := range []string{"decode sources", "w-bad-sources", "src-corrupt"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("LookupBook corrupt sources err = %q, want substring %q", err.Error(), want)
		}
	}

	// Malformed sources after a valid earlier item fail the entire batch without partial results.
	batch, err := s.LookupBooksBatch(context.Background(), []LookupQuery{okQuery, badQuery})
	if err == nil || batch != nil {
		t.Fatalf("LookupBooksBatch corrupt sources = (%+v, %v), want (nil, error)", batch, err)
	}
	for _, want := range []string{"decode sources", "w-bad-sources", "src-corrupt"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("LookupBooksBatch corrupt sources err = %q, want substring %q", err.Error(), want)
		}
	}

	// Canceled context is preserved by both LookupBook and non-empty LookupBooksBatch.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	cRes, err := s.LookupBook(canceledCtx, okQuery)
	if cRes != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("LookupBook canceled = (%+v, %v), want (nil, context.Canceled)", cRes, err)
	}
	cBatch, err := s.LookupBooksBatch(canceledCtx, []LookupQuery{okQuery})
	if cBatch != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("LookupBooksBatch canceled = (%+v, %v), want (nil, context.Canceled)", cBatch, err)
	}
}
