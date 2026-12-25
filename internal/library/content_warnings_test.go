package library

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

func openCWTestStore(t *testing.T) (*Store, *auth.Store, string, string) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	as := auth.NewStore(conn)
	ctx := context.Background()
	alice, err := as.CreateUser(ctx, "alice@example.test", "Alice", "password123", "admin")
	if err != nil {
		t.Fatalf("create alice: %v", err)
	}
	bob, err := as.CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}
	return NewStore(conn, filepath.Join(dir, "covers")), as, alice.ID, bob.ID
}

func TestContentWarningsCRUDAndOrdering(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, alice, _ := openCWTestStore(t)
	now := time.UnixMilli(1700000000000)
	s.now = func() time.Time { return now }

	work, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Ordering Test", Owned: true})
	if err != nil {
		t.Fatalf("create work: %v", err)
	}

	// Empty state returns non-nil empty arrays in both GetWork and ExportWorks JSON.
	if work.ContentWarnings == nil || len(work.ContentWarnings) != 0 {
		t.Fatalf("initial GetWork ContentWarnings = %#v, want non-nil empty slice", work.ContentWarnings)
	}
	raw, err := json.Marshal(work)
	if err != nil {
		t.Fatalf("marshal work: %v", err)
	}
	if !strings.Contains(string(raw), `"content_warnings":[]`) {
		t.Fatalf("marshaled WorkDetail missing empty content_warnings array: %s", raw)
	}
	exported, err := s.ExportWorks(ctx, alice)
	if err != nil {
		t.Fatalf("export empty warnings: %v", err)
	}
	if len(exported) != 1 || exported[0].ContentWarnings == nil || len(exported[0].ContentWarnings) != 0 {
		t.Fatalf("initial ExportWorks ContentWarnings = %#v, want non-nil empty slice", exported[0].ContentWarnings)
	}

	// Add warnings across severities, canonical and custom.
	wUnsetB, err := s.AddContentWarning(ctx, alice, work.ID, ContentWarningInput{Label: "  Spiders  "})
	if err != nil {
		t.Fatalf("add spiders: %v", err)
	}
	if wUnsetB.Domain != "Disasters & Phobias" || wUnsetB.Source != "manual" || wUnsetB.CreatedAt != now.UnixMilli() || wUnsetB.UpdatedAt != now.UnixMilli() {
		t.Fatalf("unexpected canonical warning: %+v", wUnsetB)
	}
	wUnsetA, err := s.AddContentWarning(ctx, alice, work.ID, ContentWarningInput{Label: "custom   plague", Note: "Brief mention", SourceURL: "https://example.test/cw"})
	if err != nil {
		t.Fatalf("add custom: %v", err)
	}
	if wUnsetA.Label != "custom plague" || wUnsetA.Domain != "" || wUnsetA.SourceURL != "https://example.test/cw" {
		t.Fatalf("unexpected custom warning: %+v", wUnsetA)
	}
	if _, err := s.AddContentWarning(ctx, alice, work.ID, ContentWarningInput{Label: "Animal death", Severity: "minor"}); err != nil {
		t.Fatalf("add minor: %v", err)
	}
	if _, err := s.AddContentWarning(ctx, alice, work.ID, ContentWarningInput{Label: "Violence", Severity: "MODERATE"}); err != nil {
		t.Fatalf("add moderate: %v", err)
	}
	wGraphic, err := s.AddContentWarning(ctx, alice, work.ID, ContentWarningInput{Label: "Gore", Severity: "graphic"})
	if err != nil {
		t.Fatalf("add graphic: %v", err)
	}
	if _, err := s.AddContentWarning(ctx, alice, work.ID, ContentWarningInput{Label: "Animal abuse", Severity: "graphic"}); err != nil {
		t.Fatalf("add second graphic: %v", err)
	}

	// Duplicate normalized label is rejected with ErrInvalidInput.
	if _, err := s.AddContentWarning(ctx, alice, work.ID, ContentWarningInput{Label: "  SPIDERS  "}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("duplicate add err = %v, want ErrInvalidInput", err)
	}

	wantOrder := []string{"Animal abuse", "Gore", "Violence", "Animal death", "custom plague", "Spiders"}
	gotDetail, err := s.GetWork(ctx, alice, work.ID)
	if err != nil {
		t.Fatalf("get work: %v", err)
	}
	assertWarningLabels(t, "GetWork", gotDetail.ContentWarnings, wantOrder)

	exported, err = s.ExportWorks(ctx, alice)
	if err != nil {
		t.Fatalf("export works: %v", err)
	}
	assertWarningLabels(t, "ExportWorks", exported[0].ContentWarnings, wantOrder)
	if !reflect.DeepEqual(gotDetail.ContentWarnings, exported[0].ContentWarnings) {
		t.Fatalf("ExportWorks warnings != GetWork warnings")
	}

	// Import a warning, then update it to verify manual edit sets source='manual' and preserves created_at.
	if err := s.ImportContentWarnings(ctx, alice, work.ID, []ContentWarningInput{
		{Label: "Grief", Severity: "minor", Note: "Imported note"},
	}, "StoryGraph"); err != nil {
		t.Fatalf("import warning: %v", err)
	}
	gotDetail, err = s.GetWork(ctx, alice, work.ID)
	if err != nil {
		t.Fatalf("get work after import: %v", err)
	}
	var griefID string
	for _, cw := range gotDetail.ContentWarnings {
		if cw.Label == "Grief" {
			griefID = cw.ID
		}
	}
	if griefID == "" {
		t.Fatal("imported Grief warning missing")
	}

	later := now.Add(5 * time.Minute)
	s.now = func() time.Time { return later }
	updated, err := s.UpdateContentWarning(ctx, alice, griefID, ContentWarningInput{
		Label:     "grief",
		Severity:  "moderate",
		Note:      "Edited note",
		SourceURL: "https://example.test/note",
	})
	if err != nil {
		t.Fatalf("update warning: %v", err)
	}
	if updated.Source != "manual" || updated.Domain != "Death & Grief" || updated.Severity != "moderate" ||
		updated.Note != "Edited note" || updated.CreatedAt != now.UnixMilli() || updated.UpdatedAt != later.UnixMilli() {
		t.Fatalf("unexpected updated warning: %+v", updated)
	}

	// Updating to collide with another warning on the same work fails with ErrInvalidInput.
	if _, err := s.UpdateContentWarning(ctx, alice, wGraphic.ID, ContentWarningInput{Label: "spiders"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("colliding update err = %v, want ErrInvalidInput", err)
	}

	// Delete warning, then confirm second delete returns ErrNotFound.
	if err := s.DeleteContentWarning(ctx, alice, wGraphic.ID); err != nil {
		t.Fatalf("delete warning: %v", err)
	}
	if err := s.DeleteContentWarning(ctx, alice, wGraphic.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete err = %v, want ErrNotFound", err)
	}

	// Deleting the work cascades to work_content_warnings.
	if err := s.DeleteWork(ctx, alice, work.ID); err != nil {
		t.Fatalf("delete work: %v", err)
	}
	var remaining int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_content_warnings WHERE work_id = ?`, work.ID).Scan(&remaining); err != nil {
		t.Fatalf("count cascaded warnings: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("remaining warnings after work delete = %d, want 0", remaining)
	}
}

func assertWarningLabels(t *testing.T, label string, warnings []ContentWarning, want []string) {
	t.Helper()
	got := make([]string, len(warnings))
	for i, w := range warnings {
		got[i] = w.Label
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s labels = %v, want %v", label, got, want)
	}
}

func TestContentWarningsValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, alice, _ := openCWTestStore(t)
	work, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Validation", Owned: true})
	if err != nil {
		t.Fatalf("create work: %v", err)
	}

	cases := []struct {
		name string
		in   ContentWarningInput
	}{
		{"empty label", ContentWarningInput{Label: ""}},
		{"whitespace label", ContentWarningInput{Label: "   \t\n  "}},
		{"label too long", ContentWarningInput{Label: strings.Repeat("é", 81)}},
		{"bad severity", ContentWarningInput{Label: "Fire", Severity: "severe"}},
		{"note too long", ContentWarningInput{Label: "Fire", Note: strings.Repeat("a", 501)}},
		{"javascript url", ContentWarningInput{Label: "Fire", SourceURL: "javascript:alert(1)"}},
		{"ftp url", ContentWarningInput{Label: "Fire", SourceURL: "ftp://example.test/x"}},
		{"relative url", ContentWarningInput{Label: "Fire", SourceURL: "/cw/1"}},
		{"empty host url", ContentWarningInput{Label: "Fire", SourceURL: "https://"}},
		{"whitespace in url", ContentWarningInput{Label: "Fire", SourceURL: "https://example.test/a b"}},
		{"url too long", ContentWarningInput{Label: "Fire", SourceURL: "https://example.test/" + strings.Repeat("a", 2000)}},
	}
	for _, tc := range cases {
		if _, err := s.AddContentWarning(ctx, alice, work.ID, tc.in); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: err = %v, want ErrInvalidInput", tc.name, err)
		}
	}

	// Exact rune boundaries succeed.
	if _, err := s.AddContentWarning(ctx, alice, work.ID, ContentWarningInput{
		Label:     strings.Repeat("é", 80),
		Severity:  "minor",
		Note:      strings.Repeat("n", 500),
		SourceURL: "http://example.test/cw",
	}); err != nil {
		t.Fatalf("boundary valid input rejected: %v", err)
	}
}

func TestContentWarningsVisibilityAndVocabulary(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, alice, bob := openCWTestStore(t)

	aliceWork, err := s.CreateWork(ctx, alice, CreateWorkInput{
		Title:   "Alice Only Book",
		Authors: []string{"Alice Author"},
		ISBN:    "9780441172719",
		Owned:   true,
	})
	if err != nil {
		t.Fatalf("create alice work: %v", err)
	}
	aliceCW, err := s.AddContentWarning(ctx, alice, aliceWork.ID, ContentWarningInput{Label: "Animal abuse", Severity: "graphic"})
	if err != nil {
		t.Fatalf("add alice cw: %v", err)
	}
	if _, err := s.AddContentWarning(ctx, alice, aliceWork.ID, ContentWarningInput{Label: "Alice custom"}); err != nil {
		t.Fatalf("add alice custom cw: %v", err)
	}

	bobWork, err := s.CreateWork(ctx, bob, CreateWorkInput{Title: "Bob Only Book", Owned: true})
	if err != nil {
		t.Fatalf("create bob work: %v", err)
	}
	if _, err := s.AddContentWarning(ctx, bob, bobWork.ID, ContentWarningInput{Label: "Bob custom"}); err != nil {
		t.Fatalf("add bob custom cw: %v", err)
	}

	// Bob cannot mutate Alice's warnings or attach/import to Alice's work.
	if _, err := s.AddContentWarning(ctx, bob, aliceWork.ID, ContentWarningInput{Label: "Fire"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob add on alice work = %v, want ErrNotFound", err)
	}
	if _, err := s.UpdateContentWarning(ctx, bob, aliceCW.ID, ContentWarningInput{Label: "Fire"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob update on alice cw = %v, want ErrNotFound", err)
	}
	if err := s.DeleteContentWarning(ctx, bob, aliceCW.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob delete on alice cw = %v, want ErrNotFound", err)
	}
	if err := s.ImportContentWarnings(ctx, bob, aliceWork.ID, []ContentWarningInput{{Label: "Fire"}}, "StoryGraph"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob import on alice work = %v, want ErrNotFound", err)
	}

	// CheckBook exposes warnings on family-owned works via shared getWork.
	check, err := s.CheckBook(ctx, bob, "9780441172719", nil)
	if err != nil {
		t.Fatalf("bob check book: %v", err)
	}
	if check.Work == nil {
		t.Fatal("expected CheckBook to match Alice's owned work")
	}
	assertWarningLabels(t, "CheckBook", check.Work.ContentWarnings, []string{"Animal abuse", "Alice custom"})

	// Vocabulary scopes household labels strictly to caller-visible works and includes all 12 domains.
	aliceVocab, err := s.ContentWarningVocabulary(ctx, alice)
	if err != nil {
		t.Fatalf("alice vocab: %v", err)
	}
	wantDomains := map[string]bool{
		"Animals": true, "Violence & Gore": true, "Sexual Violence": true,
		"Abuse & Relationships": true, "Mental Health & Suicide": true, "Death & Grief": true,
		"Substance Use": true, "Medical & Bodily Harm": true, "Pregnancy & Childbirth": true,
		"Discrimination": true, "War & Genocide": true, "Disasters & Phobias": true,
	}
	seenDomains := map[string]bool{}
	seenLabels := map[string]bool{}
	for _, entry := range aliceVocab.Canonical {
		norm := normalizeContentWarningLabel(entry.Label)
		if seenLabels[norm] {
			t.Fatalf("duplicate canonical label %q", entry.Label)
		}
		seenLabels[norm] = true
		seenDomains[entry.Domain] = true
	}
	if !reflect.DeepEqual(seenDomains, wantDomains) {
		t.Fatalf("canonical domains = %v, want %v", seenDomains, wantDomains)
	}
	wantAliceHousehold := []LabelCount{{Label: "Alice custom", Count: 1}, {Label: "Animal abuse", Count: 1}}
	if !reflect.DeepEqual(aliceVocab.Household, wantAliceHousehold) {
		t.Fatalf("alice household vocab = %+v, want %+v", aliceVocab.Household, wantAliceHousehold)
	}

	bobVocab, err := s.ContentWarningVocabulary(ctx, bob)
	if err != nil {
		t.Fatalf("bob vocab: %v", err)
	}
	wantBobHousehold := []LabelCount{{Label: "Bob custom", Count: 1}}
	if !reflect.DeepEqual(bobVocab.Household, wantBobHousehold) {
		t.Fatalf("bob household vocab = %+v, want %+v", bobVocab.Household, wantBobHousehold)
	}
}

func TestContentWarningsImportIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, alice, _ := openCWTestStore(t)
	work, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Import Test", Owned: true})
	if err != nil {
		t.Fatalf("create work: %v", err)
	}

	if err := s.ImportContentWarnings(ctx, alice, work.ID, []ContentWarningInput{{Label: "Fire"}}, "  "); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("empty source err = %v, want ErrInvalidInput", err)
	}
	// Invalid item in batch rolls back / prevents any insert.
	if err := s.ImportContentWarnings(ctx, alice, work.ID, []ContentWarningInput{
		{Label: "Fire"},
		{Label: "War", Severity: "invalid"},
	}, "StoryGraph"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid batch err = %v, want ErrInvalidInput", err)
	}
	got, err := s.GetWork(ctx, alice, work.ID)
	if err != nil {
		t.Fatalf("get work: %v", err)
	}
	if len(got.ContentWarnings) != 0 {
		t.Fatalf("invalid batch left partial rows: %+v", got.ContentWarnings)
	}

	// Pre-existing manual warning must remain untouched.
	manual, err := s.AddContentWarning(ctx, alice, work.ID, ContentWarningInput{
		Label:    "Animal death",
		Severity: "moderate",
		Note:     "Manual note",
	})
	if err != nil {
		t.Fatalf("add manual: %v", err)
	}

	batch := []ContentWarningInput{
		{Label: "animal death", Severity: "graphic", Note: "Should be ignored"},
		{Label: "Violence", Severity: "graphic", Note: "First wins"},
		{Label: "violence", Severity: "minor", Note: "Duplicate in batch"},
		{Label: "Grief"},
	}
	if err := s.ImportContentWarnings(ctx, alice, work.ID, batch, "StoryGraph"); err != nil {
		t.Fatalf("first import: %v", err)
	}
	if err := s.ImportContentWarnings(ctx, alice, work.ID, batch, "StoryGraph"); err != nil {
		t.Fatalf("re-import: %v", err)
	}

	got, err = s.GetWork(ctx, alice, work.ID)
	if err != nil {
		t.Fatalf("get work after import: %v", err)
	}
	if len(got.ContentWarnings) != 3 {
		t.Fatalf("warnings count = %d, want 3: %+v", len(got.ContentWarnings), got.ContentWarnings)
	}
	byLabel := map[string]ContentWarning{}
	for _, cw := range got.ContentWarnings {
		byLabel[cw.Label] = cw
	}
	if m := byLabel["Animal death"]; m.ID != manual.ID || m.Source != "manual" || m.Severity != "moderate" || m.Note != "Manual note" {
		t.Fatalf("manual warning was overwritten: %+v", m)
	}
	if v := byLabel["Violence"]; v.Source != "StoryGraph" || v.Severity != "graphic" || v.Note != "First wins" || v.Domain != "Violence & Gore" {
		t.Fatalf("imported Violence unexpected: %+v", v)
	}
	if g := byLabel["Grief"]; g.Source != "StoryGraph" || g.Severity != "" || g.Domain != "Death & Grief" {
		t.Fatalf("imported Grief unexpected: %+v", g)
	}
}

func TestContentWarningMigrationConstraints(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, alice, _ := openCWTestStore(t)
	work, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Constraints", Owned: true})
	if err != nil {
		t.Fatalf("create work: %v", err)
	}
	for _, stmt := range []string{
		`INSERT INTO work_content_warnings (id, work_id, label, normalized_label, severity, created_at, updated_at) VALUES ('c1', '` + work.ID + `', '   ', 'x', '', 1, 1)`,
		`INSERT INTO work_content_warnings (id, work_id, label, normalized_label, severity, created_at, updated_at) VALUES ('c2', '` + work.ID + `', 'Fire', 'fire', 'bogus', 1, 1)`,
		`INSERT INTO work_content_warnings (id, work_id, label, normalized_label, severity, created_at, updated_at) VALUES ('c3', 'missing-work', 'Fire', 'fire', '', 1, 1)`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err == nil {
			t.Fatalf("expected constraint failure for: %s", stmt)
		}
	}
	rows, err := s.db.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatalf("foreign_key_check: %v", err)
	}
	defer rows.Close()
	if rows.Next() || rows.Err() != nil {
		t.Fatalf("foreign key violation detected: %v", rows.Err())
	}
}
