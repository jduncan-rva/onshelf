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
	"github.com/jduncan-rva/onshelf/internal/openwarnings/taxonomy"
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
	if wUnsetB.Domain != "Disasters, Horror & Phobias" || wUnsetB.Source != "manual" || wUnsetB.CreatedAt != now.UnixMilli() || wUnsetB.UpdatedAt != now.UnixMilli() {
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

	// Vocabulary scopes household labels strictly to caller-visible works and includes all 12 OpenWarnings domains / 193 entries.
	aliceVocab, err := s.ContentWarningVocabulary(ctx, alice)
	if err != nil {
		t.Fatalf("alice vocab: %v", err)
	}
	if aliceVocab.TaxonomyVersion != "0.1.0" {
		t.Fatalf("taxonomy_version = %q, want 0.1.0", aliceVocab.TaxonomyVersion)
	}
	if len(aliceVocab.Canonical) != 193 {
		t.Fatalf("canonical count = %d, want 193", len(aliceVocab.Canonical))
	}
	wantDomains := map[string]bool{
		"Animals": true, "Violence & Crime": true, "Sexual Content & Violence": true,
		"Abuse & Relationships": true, "Mental Health & Self-Harm": true, "Death & Grief": true,
		"Substances & Addiction": true, "Medical & Bodily Harm": true, "Pregnancy & Childbirth": true,
		"Discrimination & Oppression": true, "War & Atrocities": true, "Disasters, Horror & Phobias": true,
	}
	seenDomains := map[string]bool{}
	seenLabels := map[string]bool{}
	seenIDs := map[string]bool{}
	for _, entry := range aliceVocab.Canonical {
		if entry.ID == "" || entry.DomainID == "" || entry.Domain == "" || entry.Label == "" {
			t.Fatalf("incomplete canonical entry: %+v", entry)
		}
		if seenIDs[entry.ID] {
			t.Fatalf("duplicate canonical id %q", entry.ID)
		}
		seenIDs[entry.ID] = true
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
	if v := byLabel["Violence"]; v.Source != "StoryGraph" || v.Severity != "graphic" || v.Note != "First wins" || v.Domain != "Violence & Crime" {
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

func TestContentWarningsTaxonomySearchAndRollups(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, alice, bob := openCWTestStore(t)

	aliceWork, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Alice Search", Owned: true})
	if err != nil {
		t.Fatalf("create alice work: %v", err)
	}
	// Alias lookup resolves domain on add, update, and import; custom labels keep empty domain.
	byAlias, err := s.AddContentWarning(ctx, alice, aliceWork.ID, ContentWarningInput{Label: "  puppy   dies  "})
	if err != nil {
		t.Fatalf("add alias warning: %v", err)
	}
	if byAlias.Domain != "Animals" {
		t.Fatalf("alias domain = %q, want Animals", byAlias.Domain)
	}
	updated, err := s.UpdateContentWarning(ctx, alice, byAlias.ID, ContentWarningInput{Label: "arachnophobia"})
	if err != nil {
		t.Fatalf("update alias warning: %v", err)
	}
	if updated.Domain != "Disasters, Horror & Phobias" {
		t.Fatalf("updated alias domain = %q, want Disasters, Horror & Phobias", updated.Domain)
	}
	if err := s.ImportContentWarnings(ctx, alice, aliceWork.ID, []ContentWarningInput{
		{Label: "pet death"},
		{Label: "Custom household warning"},
	}, "StoryGraph"); err != nil {
		t.Fatalf("import alias and custom: %v", err)
	}
	gotWork, err := s.GetWork(ctx, alice, aliceWork.ID)
	if err != nil {
		t.Fatalf("get work: %v", err)
	}
	domainsByLabel := map[string]string{}
	for _, cw := range gotWork.ContentWarnings {
		domainsByLabel[cw.Label] = cw.Domain
	}
	if domainsByLabel["pet death"] != "Animals" {
		t.Fatalf("imported alias domain = %q, want Animals", domainsByLabel["pet death"])
	}
	if domainsByLabel["Custom household warning"] != "" {
		t.Fatalf("custom warning domain = %q, want empty", domainsByLabel["Custom household warning"])
	}

	bobWork, err := s.CreateWork(ctx, bob, CreateWorkInput{Title: "Bob Search", Owned: true})
	if err != nil {
		t.Fatalf("create bob work: %v", err)
	}
	if _, err := s.AddContentWarning(ctx, bob, bobWork.ID, ContentWarningInput{Label: "Custom bob secret"}); err != nil {
		t.Fatalf("add bob custom warning: %v", err)
	}

	// Alias search finds child entry with resolved parent rollup metadata.
	aliasRes, err := s.SearchContentWarningVocabulary(ctx, alice, "  PUPPY   DIES ")
	if err != nil {
		t.Fatalf("alias search: %v", err)
	}
	if len(aliasRes.Canonical) != 1 {
		t.Fatalf("alias search count = %d, want 1: %+v", len(aliasRes.Canonical), aliasRes.Canonical)
	}
	dog := aliasRes.Canonical[0]
	if dog.ID != "animals.dog-death" || dog.Label != "Dog death" || dog.Domain != "Animals" || dog.DomainID != "animals" ||
		dog.Parent != "animals.death" || dog.ParentLabel != "Animal death" {
		t.Fatalf("unexpected dog-death entry: %+v", dog)
	}

	// Domain ID, domain label, and warning ID searches match accurately.
	for _, tc := range []struct {
		query  string
		wantID string
	}{
		{"disasters-phobias", "disasters-phobias.arachnids-insects"},
		{"War & Atrocities", "war.combat"},
		{"animals.dog-death", "animals.dog-death"},
	} {
		res, err := s.SearchContentWarningVocabulary(ctx, alice, tc.query)
		if err != nil {
			t.Fatalf("search %q: %v", tc.query, err)
		}
		found := false
		for _, entry := range res.Canonical {
			if entry.ID == tc.wantID {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("search %q missing expected id %q (got %d results)", tc.query, tc.wantID, len(res.Canonical))
		}
	}

	// Household filter is case/whitespace insensitive and visibility-scoped.
	householdRes, err := s.SearchContentWarningVocabulary(ctx, alice, "  custom   household ")
	if err != nil {
		t.Fatalf("household search: %v", err)
	}
	wantHousehold := []LabelCount{{Label: "Custom household warning", Count: 1}}
	if !reflect.DeepEqual(householdRes.Household, wantHousehold) {
		t.Fatalf("alice filtered household = %+v, want %+v", householdRes.Household, wantHousehold)
	}
	emptyRes, err := s.SearchContentWarningVocabulary(ctx, alice, "no-such-warning-xyz")
	if err != nil {
		t.Fatalf("empty search: %v", err)
	}
	if emptyRes.Canonical == nil || len(emptyRes.Canonical) != 0 || emptyRes.Household == nil || len(emptyRes.Household) != 0 {
		t.Fatalf("empty search want non-nil empty slices, got %+v", emptyRes)
	}

	// Blank query returns the same result as ContentWarningVocabulary.
	fullVocab, err := s.ContentWarningVocabulary(ctx, alice)
	if err != nil {
		t.Fatalf("full vocab: %v", err)
	}
	blankVocab, err := s.SearchContentWarningVocabulary(ctx, alice, "   ")
	if err != nil {
		t.Fatalf("blank vocab: %v", err)
	}
	if !reflect.DeepEqual(blankVocab, fullVocab) {
		t.Fatalf("blank SearchContentWarningVocabulary != ContentWarningVocabulary")
	}
}

func TestContentWarningsDynamicTaxonomyProvider(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, alice, _ := openCWTestStore(t)

	work, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Dynamic Taxonomy", Owned: true})
	if err != nil {
		t.Fatalf("create work: %v", err)
	}
	// Existing warning stored under the embedded taxonomy remains untouched across swaps.
	existing, err := s.AddContentWarning(ctx, alice, work.ID, ContentWarningInput{Label: "Spiders"})
	if err != nil {
		t.Fatalf("add spiders: %v", err)
	}
	if existing.Domain != "Disasters, Horror & Phobias" {
		t.Fatalf("initial spiders domain = %q", existing.Domain)
	}

	customTax, err := taxonomy.Parse([]byte(`{
		"version": "0.9.0",
		"domains": [{"id": "custom", "label": "Custom Domain"}],
		"warnings": [
			{
				"id": "custom.parent",
				"domain": "custom",
				"label": "Parent hazard",
				"media_types": ["book"]
			},
			{
				"id": "custom.child",
				"domain": "custom",
				"parent": "custom.parent",
				"label": "Child hazard",
				"aliases": ["tiny hazard"],
				"media_types": ["book", "audiobook"],
				"deprecated": true,
				"replaced_by": "custom.parent"
			}
		]
	}`))
	if err != nil {
		t.Fatalf("parse custom taxonomy: %v", err)
	}

	active := customTax
	s.SetTaxonomyProvider(func() *taxonomy.Taxonomy { return active })

	vocab, err := s.ContentWarningVocabulary(ctx, alice)
	if err != nil {
		t.Fatalf("custom vocab: %v", err)
	}
	if vocab.TaxonomyVersion != "0.9.0" || len(vocab.Canonical) != 2 {
		t.Fatalf("custom vocab = version %q count %d, want 0.9.0 / 2", vocab.TaxonomyVersion, len(vocab.Canonical))
	}
	child := vocab.Canonical[1]
	if child.ID != "custom.child" || child.Domain != "Custom Domain" || child.DomainID != "custom" ||
		child.Parent != "custom.parent" || child.ParentLabel != "Parent hazard" ||
		!reflect.DeepEqual(child.Aliases, []string{"tiny hazard"}) ||
		!reflect.DeepEqual(child.MediaTypes, []string{"book", "audiobook"}) ||
		!child.Deprecated || child.ReplacedBy != "custom.parent" {
		t.Fatalf("unexpected custom child entry: %+v", child)
	}

	// Mutating returned slices must not corrupt subsequent reads.
	child.Aliases[0] = "mutated"
	child.MediaTypes[0] = "mutated"
	vocabAgain, err := s.SearchContentWarningVocabulary(ctx, alice, "tiny hazard")
	if err != nil {
		t.Fatalf("search custom alias: %v", err)
	}
	if len(vocabAgain.Canonical) != 1 || vocabAgain.Canonical[0].Aliases[0] != "tiny hazard" || vocabAgain.Canonical[0].MediaTypes[0] != "book" {
		t.Fatalf("taxonomy slice was mutated: %+v", vocabAgain.Canonical)
	}

	// Domain resolution uses the dynamic taxonomy.
	added, err := s.AddContentWarning(ctx, alice, work.ID, ContentWarningInput{Label: "tiny hazard"})
	if err != nil {
		t.Fatalf("add dynamic alias warning: %v", err)
	}
	if added.Domain != "Custom Domain" {
		t.Fatalf("dynamic alias domain = %q, want Custom Domain", added.Domain)
	}

	// Existing rows keep their stored domain.
	gotWork, err := s.GetWork(ctx, alice, work.ID)
	if err != nil {
		t.Fatalf("get work: %v", err)
	}
	foundSpiders := false
	for _, cw := range gotWork.ContentWarnings {
		if cw.ID == existing.ID && cw.Domain == "Disasters, Horror & Phobias" {
			foundSpiders = true
		}
	}
	if !foundSpiders {
		t.Fatalf("existing warning was not preserved: %+v", gotWork.ContentWarnings)
	}

	// Provider returning nil falls back to the embedded 193-entry taxonomy.
	active = nil
	fallbackVocab, err := s.ContentWarningVocabulary(ctx, alice)
	if err != nil {
		t.Fatalf("fallback vocab: %v", err)
	}
	if fallbackVocab.TaxonomyVersion != "0.1.0" || len(fallbackVocab.Canonical) != 193 {
		t.Fatalf("fallback vocab = version %q count %d, want 0.1.0 / 193", fallbackVocab.TaxonomyVersion, len(fallbackVocab.Canonical))
	}
}

func TestContentWarningsOverridesAndDismissalsLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, alice, bob := openCWTestStore(t)
	now := time.UnixMilli(1700000100000)
	s.now = func() time.Time { return now }

	work, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Override Lifecycle", Owned: true})
	if err != nil {
		t.Fatalf("create work: %v", err)
	}
	spiders, ok := taxonomy.Embedded().LookupWarning("Spiders")
	if !ok {
		t.Fatal("missing canonical Spiders warning in embedded taxonomy")
	}

	// Dismissing is idempotent and preserves original created_at.
	d1, err := s.DismissContentWarning(ctx, alice, work.ID, spiders.ID, "")
	if err != nil {
		t.Fatalf("dismiss spiders: %v", err)
	}
	if d1.WarningID != spiders.ID || d1.Label != spiders.Label || d1.CreatedAt != now.UnixMilli() {
		t.Fatalf("unexpected dismissal: %+v", d1)
	}
	later := now.Add(time.Minute)
	s.now = func() time.Time { return later }
	d2, err := s.DismissContentWarning(ctx, alice, work.ID, spiders.ID, "Renamed")
	if err != nil {
		t.Fatalf("repeat dismiss spiders: %v", err)
	}
	if !reflect.DeepEqual(d1, d2) {
		t.Fatalf("repeat dismissal changed: got %+v want %+v", d2, d1)
	}

	// Visibility and validation checks for dismiss/restore.
	if _, err := s.DismissContentWarning(ctx, bob, work.ID, spiders.ID, "Spiders"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob dismiss err = %v, want ErrNotFound", err)
	}
	if err := s.RestoreContentWarning(ctx, bob, work.ID, spiders.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob restore err = %v, want ErrNotFound", err)
	}
	if _, err := s.DismissContentWarning(ctx, alice, work.ID, "   ", "Blank"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("blank warning_id dismiss err = %v, want ErrInvalidInput", err)
	}

	// Adding an override with OpenWarningsID clears the matching dismissal.
	added, err := s.AddContentWarning(ctx, alice, work.ID, ContentWarningInput{
		Label:          "Custom Arachnid Note",
		Severity:       "minor",
		Note:           "Brief scene",
		OpenWarningsID: spiders.ID,
	})
	if err != nil {
		t.Fatalf("add override: %v", err)
	}
	if added.WarningID != spiders.ID || added.Origin != ContentWarningOriginLocal || added.Domain != spiders.DomainLabel {
		t.Fatalf("unexpected override row: %+v", added)
	}
	detail, err := s.GetWork(ctx, alice, work.ID)
	if err != nil {
		t.Fatalf("get work after override: %v", err)
	}
	if len(detail.DismissedContentWarnings) != 0 {
		t.Fatalf("expected dismissal cleared on override add, got %+v", detail.DismissedContentWarnings)
	}

	// Duplicate openwarnings_id override is rejected with ErrInvalidInput.
	if _, err := s.AddContentWarning(ctx, alice, work.ID, ContentWarningInput{
		Label:          "Different label",
		OpenWarningsID: spiders.ID,
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("duplicate openwarnings_id err = %v, want ErrInvalidInput", err)
	}

	// Repeated UpdateContentWarning without OpenWarningsID preserves the override link.
	edit1, err := s.UpdateContentWarning(ctx, alice, added.ID, ContentWarningInput{
		Label:    "Custom Arachnid Note",
		Severity: "moderate",
		Note:     "First edit",
	})
	if err != nil {
		t.Fatalf("first update: %v", err)
	}
	edit2, err := s.UpdateContentWarning(ctx, alice, added.ID, ContentWarningInput{
		Label:    "Even More Custom Label",
		Severity: "graphic",
		Note:     "Second edit",
	})
	if err != nil {
		t.Fatalf("second update: %v", err)
	}
	if edit1.WarningID != spiders.ID || edit2.WarningID != spiders.ID || edit2.Origin != ContentWarningOriginLocal || edit2.Domain != spiders.DomainLabel {
		t.Fatalf("openwarnings_id not preserved across repeated edits: edit1=%+v edit2=%+v", edit1, edit2)
	}

	// Deleting a plain manual row does NOT record a dismissal.
	plain, err := s.AddContentWarning(ctx, alice, work.ID, ContentWarningInput{Label: "Fire"})
	if err != nil {
		t.Fatalf("add plain warning: %v", err)
	}
	if err := s.DeleteContentWarning(ctx, alice, plain.ID); err != nil {
		t.Fatalf("delete plain warning: %v", err)
	}
	detail, err = s.GetWork(ctx, alice, work.ID)
	if err != nil {
		t.Fatalf("get work after plain delete: %v", err)
	}
	if len(detail.DismissedContentWarnings) != 0 {
		t.Fatalf("deleting plain manual row recorded unexpected dismissal: %+v", detail.DismissedContentWarnings)
	}

	// Deleting an override row atomically records a dismissal.
	if err := s.DeleteContentWarning(ctx, alice, added.ID); err != nil {
		t.Fatalf("delete override warning: %v", err)
	}
	detail, err = s.GetWork(ctx, alice, work.ID)
	if err != nil {
		t.Fatalf("get work after override delete: %v", err)
	}
	if len(detail.ContentWarnings) != 0 || len(detail.DismissedContentWarnings) != 1 {
		t.Fatalf("after override delete: warnings=%+v dismissals=%+v", detail.ContentWarnings, detail.DismissedContentWarnings)
	}
	if got := detail.DismissedContentWarnings[0]; got.WarningID != spiders.ID || got.Label != "Even More Custom Label" {
		t.Fatalf("unexpected dismissal after override delete: %+v", got)
	}

	// Restore removes the dismissal; second restore returns ErrNotFound.
	if err := s.RestoreContentWarning(ctx, alice, work.ID, spiders.ID); err != nil {
		t.Fatalf("restore dismissal: %v", err)
	}
	if err := s.RestoreContentWarning(ctx, alice, work.ID, spiders.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second restore err = %v, want ErrNotFound", err)
	}
}

func TestContentWarningsRejectedWritesHaveNoSideEffects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, alice, bob := openCWTestStore(t)

	spiders, ok := taxonomy.Embedded().LookupWarning("Spiders")
	if !ok {
		t.Fatal("missing canonical Spiders warning in embedded taxonomy")
	}
	gore, ok := taxonomy.Embedded().LookupWarning("Gore")
	if !ok {
		t.Fatal("missing canonical Gore warning in embedded taxonomy")
	}
	dogDeath, ok := taxonomy.Embedded().ByID("animals.dog-death")
	if !ok {
		t.Fatal("missing canonical animals.dog-death warning in embedded taxonomy")
	}

	aliceWork, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Alice Private Work", Owned: true})
	if err != nil {
		t.Fatalf("create alice work: %v", err)
	}
	alicePlain, err := s.AddContentWarning(ctx, alice, aliceWork.ID, ContentWarningInput{Label: "Fire", Severity: "minor"})
	if err != nil {
		t.Fatalf("add plain warning: %v", err)
	}
	aliceOverride, err := s.AddContentWarning(ctx, alice, aliceWork.ID, ContentWarningInput{
		Label:          "Graphic violence",
		Severity:       "graphic",
		OpenWarningsID: gore.ID,
	})
	if err != nil {
		t.Fatalf("add override warning: %v", err)
	}
	if _, err := s.DismissContentWarning(ctx, alice, aliceWork.ID, spiders.ID, spiders.Label); err != nil {
		t.Fatalf("dismiss spiders: %v", err)
	}

	before, err := s.GetWork(ctx, alice, aliceWork.ID)
	if err != nil {
		t.Fatalf("get work before rejected writes: %v", err)
	}

	// Hidden writes by bob must all return ErrNotFound without mutating warnings or dismissals.
	if _, err := s.AddContentWarning(ctx, bob, aliceWork.ID, ContentWarningInput{Label: "Bob add", OpenWarningsID: spiders.ID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob add err = %v, want ErrNotFound", err)
	}
	if _, err := s.UpdateContentWarning(ctx, bob, alicePlain.ID, ContentWarningInput{Label: "Bob edit", OpenWarningsID: spiders.ID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob update err = %v, want ErrNotFound", err)
	}
	if err := s.DeleteContentWarning(ctx, bob, aliceOverride.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob delete err = %v, want ErrNotFound", err)
	}
	if _, err := s.DismissContentWarning(ctx, bob, aliceWork.ID, dogDeath.ID, dogDeath.Label); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob dismiss err = %v, want ErrNotFound", err)
	}
	if err := s.RestoreContentWarning(ctx, bob, aliceWork.ID, spiders.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob restore err = %v, want ErrNotFound", err)
	}
	if err := s.ImportContentWarnings(ctx, bob, aliceWork.ID, []ContentWarningInput{{Label: "Bob import"}}, "StoryGraph"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob import err = %v, want ErrNotFound", err)
	}

	// Missing target writes by alice must all return ErrNotFound without side effects.
	if _, err := s.AddContentWarning(ctx, alice, "missing-work", ContentWarningInput{Label: "Fire", OpenWarningsID: spiders.ID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing add err = %v, want ErrNotFound", err)
	}
	if _, err := s.UpdateContentWarning(ctx, alice, "missing-warning", ContentWarningInput{Label: "Fire", OpenWarningsID: spiders.ID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing update err = %v, want ErrNotFound", err)
	}
	if err := s.DeleteContentWarning(ctx, alice, "missing-warning"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing delete err = %v, want ErrNotFound", err)
	}
	if _, err := s.DismissContentWarning(ctx, alice, "missing-work", spiders.ID, spiders.Label); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing dismiss err = %v, want ErrNotFound", err)
	}
	if err := s.RestoreContentWarning(ctx, alice, "missing-work", spiders.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing restore err = %v, want ErrNotFound", err)
	}
	if err := s.ImportContentWarnings(ctx, alice, "missing-work", []ContentWarningInput{{Label: "Fire"}}, "StoryGraph"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing import err = %v, want ErrNotFound", err)
	}

	after, err := s.GetWork(ctx, alice, aliceWork.ID)
	if err != nil {
		t.Fatalf("get work after rejected writes: %v", err)
	}
	if !reflect.DeepEqual(after.ContentWarnings, before.ContentWarnings) {
		t.Fatalf("warnings mutated by rejected writes: got %+v want %+v", after.ContentWarnings, before.ContentWarnings)
	}
	if !reflect.DeepEqual(after.DismissedContentWarnings, before.DismissedContentWarnings) {
		t.Fatalf("dismissals mutated by rejected writes: got %+v want %+v", after.DismissedContentWarnings, before.DismissedContentWarnings)
	}

	// Updating a deleted warning returns ErrNotFound and does not clear dismissals.
	if err := s.DeleteContentWarning(ctx, alice, alicePlain.ID); err != nil {
		t.Fatalf("delete plain warning: %v", err)
	}
	if _, err := s.UpdateContentWarning(ctx, alice, alicePlain.ID, ContentWarningInput{Label: "Revived", OpenWarningsID: spiders.ID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update deleted warning err = %v, want ErrNotFound", err)
	}
	var totalWarnings, totalDismissals int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_content_warnings`).Scan(&totalWarnings); err != nil {
		t.Fatalf("count warnings: %v", err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_content_warning_dismissals`).Scan(&totalDismissals); err != nil {
		t.Fatalf("count dismissals: %v", err)
	}
	if totalWarnings != 1 || totalDismissals != 1 {
		t.Fatalf("row counts after rejected writes = (%d warnings, %d dismissals), want (1, 1)", totalWarnings, totalDismissals)
	}
}

func TestContentWarningsUpdateLinksDismissedIDAtomically(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, alice, _ := openCWTestStore(t)
	now := time.UnixMilli(1700000200000)
	s.now = func() time.Time { return now }

	spiders, ok := taxonomy.Embedded().LookupWarning("Spiders")
	if !ok {
		t.Fatal("missing canonical Spiders warning in embedded taxonomy")
	}
	dogDeath, ok := taxonomy.Embedded().ByID("animals.dog-death")
	if !ok {
		t.Fatal("missing canonical animals.dog-death warning in embedded taxonomy")
	}

	work, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Link Update Work", Owned: true})
	if err != nil {
		t.Fatalf("create work: %v", err)
	}
	otherWork, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Other Work", Owned: true})
	if err != nil {
		t.Fatalf("create other work: %v", err)
	}

	if _, err := s.DismissContentWarning(ctx, alice, work.ID, spiders.ID, spiders.Label); err != nil {
		t.Fatalf("dismiss spiders on work: %v", err)
	}
	if _, err := s.DismissContentWarning(ctx, alice, work.ID, dogDeath.ID, dogDeath.Label); err != nil {
		t.Fatalf("dismiss dogDeath on work: %v", err)
	}
	if _, err := s.DismissContentWarning(ctx, alice, otherWork.ID, spiders.ID, spiders.Label); err != nil {
		t.Fatalf("dismiss spiders on other work: %v", err)
	}

	local, err := s.AddContentWarning(ctx, alice, work.ID, ContentWarningInput{
		Label:    "Custom arachnid note",
		Severity: "minor",
		Note:     "Initial",
	})
	if err != nil {
		t.Fatalf("add local warning: %v", err)
	}
	sibling, err := s.AddContentWarning(ctx, alice, work.ID, ContentWarningInput{Label: "Fire"})
	if err != nil {
		t.Fatalf("add sibling warning: %v", err)
	}

	// A failing update (label collision) rolls back and does not clear the dismissal.
	if _, err := s.UpdateContentWarning(ctx, alice, local.ID, ContentWarningInput{
		Label:          "fire",
		OpenWarningsID: spiders.ID,
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("colliding label update err = %v, want ErrInvalidInput", err)
	}
	detail, err := s.GetWork(ctx, alice, work.ID)
	if err != nil {
		t.Fatalf("get work after failed update: %v", err)
	}
	if len(detail.DismissedContentWarnings) != 2 {
		t.Fatalf("failed update altered dismissals: %+v", detail.DismissedContentWarnings)
	}

	// Updating local warning to link a dismissed OpenWarnings ID clears only that work's matching dismissal.
	later := now.Add(2 * time.Minute)
	s.now = func() time.Time { return later }
	linked, err := s.UpdateContentWarning(ctx, alice, local.ID, ContentWarningInput{
		Label:          "Custom arachnid note",
		Severity:       "moderate",
		Note:           "Linked override",
		OpenWarningsID: "  " + spiders.ID + "  ",
	})
	if err != nil {
		t.Fatalf("link update: %v", err)
	}
	if linked.WarningID != spiders.ID || linked.Domain != spiders.DomainLabel || linked.Origin != ContentWarningOriginLocal ||
		linked.Source != "manual" || linked.Severity != "moderate" || linked.Note != "Linked override" ||
		linked.CreatedAt != now.UnixMilli() || linked.UpdatedAt != later.UnixMilli() {
		t.Fatalf("unexpected linked warning: %+v", linked)
	}

	detail, err = s.GetWork(ctx, alice, work.ID)
	if err != nil {
		t.Fatalf("get work after link update: %v", err)
	}
	var foundLinked bool
	for _, cw := range detail.ContentWarnings {
		if cw.ID == local.ID && cw.WarningID == spiders.ID {
			foundLinked = true
		}
	}
	if !foundLinked {
		t.Fatalf("linked warning missing or unlinked in GetWork: %+v", detail.ContentWarnings)
	}
	if len(detail.DismissedContentWarnings) != 1 || detail.DismissedContentWarnings[0].WarningID != dogDeath.ID {
		t.Fatalf("dismissals after link update = %+v, want only %q", detail.DismissedContentWarnings, dogDeath.ID)
	}

	otherDetail, err := s.GetWork(ctx, alice, otherWork.ID)
	if err != nil {
		t.Fatalf("get other work: %v", err)
	}
	if len(otherDetail.DismissedContentWarnings) != 1 || otherDetail.DismissedContentWarnings[0].WarningID != spiders.ID {
		t.Fatalf("other work dismissals affected = %+v, want %q", otherDetail.DismissedContentWarnings, spiders.ID)
	}

	// Updating with blank OpenWarningsID preserves the existing link without touching unrelated dismissals.
	preserved, err := s.UpdateContentWarning(ctx, alice, local.ID, ContentWarningInput{
		Label:          "Still custom arachnid note",
		Severity:       "graphic",
		OpenWarningsID: "   ",
	})
	if err != nil {
		t.Fatalf("blank openwarnings_id update: %v", err)
	}
	if preserved.WarningID != spiders.ID || preserved.Domain != spiders.DomainLabel {
		t.Fatalf("blank openwarnings_id did not preserve link: %+v", preserved)
	}

	// Updating another warning on the same work to link an already-linked OpenWarnings ID fails with ErrInvalidInput.
	if _, err := s.UpdateContentWarning(ctx, alice, sibling.ID, ContentWarningInput{
		Label:          "Fire",
		OpenWarningsID: spiders.ID,
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("duplicate openwarnings_id update err = %v, want ErrInvalidInput", err)
	}
}

func TestContentWarningExportOfflineParity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, alice, bob := openCWTestStore(t)
	work, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Visible", Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	hidden, err := s.CreateWork(ctx, bob, CreateWorkInput{Title: "Hidden", Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ user, id, label, severity string }{{alice, work.ID, "Fire", "minor"}, {alice, work.ID, "Violence", "graphic"}, {bob, hidden.ID, "Hidden warning", "minor"}} {
		if _, err := s.AddContentWarning(ctx, item.user, item.id, ContentWarningInput{Label: item.label, Severity: item.severity}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DismissContentWarning(ctx, alice, work.ID, "dismissed", "Dismissed"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DismissContentWarning(ctx, bob, hidden.ID, "hidden", "Hidden"); err != nil {
		t.Fatal(err)
	}
	exported, err := s.ExportWorks(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if len(exported) != 1 || exported[0].ID != work.ID {
		t.Fatalf("visible exports: %+v", exported)
	}
	warnings, dismissals, err := s.loadOfflineWarningSnapshot(ctx, alice, map[string]int{work.ID: 0, hidden.ID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(warnings[0], exported[0].ContentWarnings) || !reflect.DeepEqual(dismissals[0], exported[0].DismissedContentWarnings) {
		t.Fatalf("offline persisted warnings or dismissals differ from export: %v %v", warnings, dismissals)
	}
	if len(warnings[1]) != 0 || len(dismissals[1]) != 0 {
		t.Fatalf("hidden work leaked: %v %v", warnings, dismissals)
	}
	offline, err := s.OfflineWorks(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if len(offline) != 1 || !reflect.DeepEqual(offline[0].ContentWarnings, projectOfflineContentWarnings(exported[0].ContentWarnings)) {
		t.Fatalf("offline warnings differ from export: %+v", offline)
	}
}
