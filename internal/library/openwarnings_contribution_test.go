package library_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/openwarnings/taxonomy"
)

func seedPublicWorkMeta(t *testing.T, conn *sql.DB, workID, olKey string, firstYear any) {
	t.Helper()
	if _, err := conn.Exec(`UPDATE works SET openlibrary_work_key = ?, first_published_year = ? WHERE id = ?`, olKey, firstYear, workID); err != nil {
		t.Fatal(err)
	}
}

func seedWorkAuthorWithRole(t *testing.T, conn *sql.DB, workID, authorName, role string, pos int) {
	t.Helper()
	authorID := db.NewID()
	norm := strings.ToLower(strings.TrimSpace(authorName))
	if _, err := conn.Exec(`INSERT OR IGNORE INTO authors(id, name, normalized_name, created_at) VALUES (?, ?, ?, 1)`, authorID, authorName, norm); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(`SELECT id FROM authors WHERE normalized_name = ?`, norm).Scan(&authorID); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO work_authors(work_id, author_id, role, position) VALUES (?, ?, ?, ?)`, workID, authorID, role, pos); err != nil {
		t.Fatal(err)
	}
}

func seedEditionYear(t *testing.T, conn *sql.DB, workID, isbn13, isbn10 string, year any) {
	t.Helper()
	if _, err := conn.Exec(`INSERT INTO editions(id, work_id, isbn13, isbn10, format, published_year, created_at) VALUES (?, ?, ?, ?, 'paperback', ?, 1)`,
		db.NewID(), workID, isbn13, isbn10, year); err != nil {
		t.Fatal(err)
	}
}

func seedRawWarning(t *testing.T, conn *sql.DB, workID, openWarningsID, label, domain, severity, note, source, sourceURL string) string {
	t.Helper()
	id := db.NewID()
	norm := strings.ToLower(strings.Join(strings.Fields(label), " "))
	if _, err := conn.Exec(`
		INSERT INTO work_content_warnings (id, work_id, openwarnings_id, label, normalized_label, domain, severity, note, source, source_url, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, 1)
	`, id, workID, openWarningsID, label, norm, domain, severity, note, source, sourceURL); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestOpenWarningsContributionFirewallAndDeduplication(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	rel := makeRelease(t, "1.0.0", func(conn *sql.DB) {
		seedBook(t, conn, "ow-1", "Dune", "Frank Herbert", "has_warnings", [2]string{"isbn13", "9780441172719"})
		seedWarning(t, conn, "ow-1", "violence.gore", "Gore", "violence", "graphic", 0, "community", "Heavy battle scenes")
		seedWarning(t, conn, "ow-1", "animals.testing", "Animal testing", "animals", "moderate", 0, "community", "Brief lab scene")
		seedWarning(t, conn, "ow-1", "death.parent", "Death of a parent", "death", "minor", 0, "community", "Off-page mention")
		seedWarning(t, conn, "ow-1", "mental.grief", "Grief", "mental", "moderate", 0, "community", "Loss of mentor")
	})
	env := newOverlayEnv(t, rel)

	w, err := env.store.CreateWork(ctx, env.alice, library.CreateWorkInput{
		Title:              "Dune",
		Authors:            []string{"Frank Herbert"},
		ISBN:               "9780441172719",
		OpenLibraryWorkKey: "/works/OL893415W",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Clear first_published_year to exercise earliest positive edition fallback.
	seedPublicWorkMeta(t, env.conn, w.ID, "/works/OL893415W", nil)
	seedWorkAuthorWithRole(t, env.conn, w.ID, "Bruce Pennington", "illustrator", 1)
	seedWorkAuthorWithRole(t, env.conn, w.ID, "Empty Role Writer", "", 2)
	seedEditionYear(t, env.conn, w.ID, "", "", 0)
	seedEditionYear(t, env.conn, w.ID, "978-0-441-17271-9", "", 1987) // duplicate with hyphens
	seedEditionYear(t, env.conn, w.ID, "9780441013593", "0441013597", 1965)
	seedEditionYear(t, env.conn, w.ID, "9798212345675", "", 2020) // valid 979 ISBN-13 (no ISBN-10)
	seedEditionYear(t, env.conn, w.ID, "not-an-isbn", "bad10", 2021)

	// Private state that MUST never leak into contribution payloads.
	rating := 4.75
	reflection := "SECRET_REFLECTION_TOKEN"
	if _, err := env.store.UpsertUserState(ctx, env.alice, w.ID, library.UserStateInput{
		Rating:     &rating,
		Reflection: &reflection,
		Tags:       []string{"SECRET_PERSONAL_TAG"},
		Impression: &library.Impression{Summary: "SECRET_IMPRESSION_TOKEN"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.AddCopy(ctx, env.alice, w.ID, library.CopyInput{
		Format: "hardcover", Quantity: 1, Notes: "SECRET_COPY_NOTE",
	}); err != nil {
		t.Fatal(err)
	}

	// Excluded: closed-source StoryGraph row.
	sgID := seedRawWarning(t, env.conn, w.ID, "", "Animal cruelty", "violence", "moderate", "SECRET_STORYGRAPH_NOTE", "storygraph", "https://storygraph.example/book")
	// Excluded: direct openwarnings source row (defensive firewall check).
	owRowID := seedRawWarning(t, env.conn, w.ID, "violence.war", "War", "violence", "moderate", "From dataset", "openwarnings", "")
	// Excluded: manual row identical to OpenWarnings dataset (canonical ID, normalized severity, trimmed note).
	identicalID := seedRawWarning(t, env.conn, w.ID, "violence.gore", "Gore", "violence", "graphic", "  Heavy battle scenes  ", "manual", "")
	// Eligible: manual row matching dataset ID but changed severity.
	diffSeverityID := seedRawWarning(t, env.conn, w.ID, "death.parent", "Death of a parent", "death", "graphic", "Off-page mention", "manual", "")
	// Eligible: manual row matching dataset ID but changed note.
	diffNoteID := seedRawWarning(t, env.conn, w.ID, "mental.grief", "Grief", "mental", "moderate", "Runs through chapters 4-9", "manual", "")
	// Eligible: unmapped custom manual label.
	customID := seedRawWarning(t, env.conn, w.ID, "", "Found family betrayal", "", "minor", "Third act twist", "manual", "")

	// Note: "animals.testing" in the dataset has no local row, so it counts as ExcludedDatasetCount.
	draft, err := env.store.PrepareOpenWarningsContribution(ctx, env.alice, w.ID)
	if err != nil {
		t.Fatalf("PrepareOpenWarningsContribution: %v", err)
	}

	if draft.Work.MediaType != "book" || draft.Work.Title != "Dune" {
		t.Fatalf("unexpected work header: %+v", draft.Work)
	}
	if draft.Work.ReleaseYear == nil || *draft.Work.ReleaseYear != 1965 {
		t.Fatalf("expected earliest positive edition release_year 1965, got %v", draft.Work.ReleaseYear)
	}
	wantISBN13 := []string{"9780441172719", "9780441013593", "9798212345675"}
	wantISBN10 := []string{"0441172717", "0441013597"}
	if !reflect.DeepEqual(draft.Work.Identifiers.ISBN13, wantISBN13) ||
		!reflect.DeepEqual(draft.Work.Identifiers.ISBN10, wantISBN10) ||
		draft.Work.Identifiers.OpenLibraryWork != "OL893415W" {
		t.Fatalf("unexpected identifiers: %+v", draft.Work.Identifiers)
	}
	if len(draft.Work.Creators) != 3 ||
		draft.Work.Creators[0].Name != "Frank Herbert" || draft.Work.Creators[0].Role != "author" ||
		draft.Work.Creators[1].Name != "Bruce Pennington" || draft.Work.Creators[1].Role != "illustrator" ||
		draft.Work.Creators[2].Name != "Empty Role Writer" || draft.Work.Creators[2].Role != "author" {
		t.Fatalf("unexpected creators: %+v", draft.Work.Creators)
	}

	if draft.ExcludedClosedSourceCount != 1 {
		t.Fatalf("ExcludedClosedSourceCount = %d, want 1", draft.ExcludedClosedSourceCount)
	}
	if draft.ExcludedDatasetCount != 2 {
		// 1 unmodified overlaid dataset warning ("animals.testing") + 1 direct source='openwarnings' row.
		t.Fatalf("ExcludedDatasetCount = %d, want 2", draft.ExcludedDatasetCount)
	}
	if draft.ExcludedIdenticalCount != 1 {
		t.Fatalf("ExcludedIdenticalCount = %d, want 1", draft.ExcludedIdenticalCount)
	}
	if len(draft.EligibleWarnings) != 3 {
		t.Fatalf("expected 3 eligible warnings, got %+v", draft.EligibleWarnings)
	}

	byID := map[string]library.OpenWarningsContributionWarning{}
	for _, ew := range draft.EligibleWarnings {
		byID[ew.LocalID] = ew
	}
	if byID[diffSeverityID].Unmapped || byID[diffSeverityID].CanonicalID != "death.parent" {
		t.Fatalf("expected death.parent canonical, got %+v", byID[diffSeverityID])
	}
	if byID[diffNoteID].CanonicalID != "mental.grief" || byID[diffNoteID].Unmapped {
		t.Fatalf("expected mental.grief canonical, got %+v", byID[diffNoteID])
	}
	if !byID[customID].Unmapped || byID[customID].CanonicalID != "" || byID[customID].Label != "Found family betrayal" {
		t.Fatalf("expected unmapped custom warning, got %+v", byID[customID])
	}

	// Ensure private data never appears anywhere in serialized draft JSON,
	// and identifiers serialize with arrays for ISBNs and scalar openlibrary_work.
	draftJSON, err := json.Marshal(draft)
	if err != nil {
		t.Fatal(err)
	}
	var rawDraft struct {
		Work struct {
			Identifiers map[string]any `json:"identifiers"`
		} `json:"work"`
	}
	if err := json.Unmarshal(draftJSON, &rawDraft); err != nil {
		t.Fatalf("decode draft JSON: %v", err)
	}
	wantRawIDs := map[string]any{
		"isbn13":           []any{"9780441172719", "9780441013593", "9798212345675"},
		"isbn10":           []any{"0441172717", "0441013597"},
		"openlibrary_work": "OL893415W",
	}
	if !reflect.DeepEqual(rawDraft.Work.Identifiers, wantRawIDs) {
		t.Fatalf("serialized identifiers = %#v, want %#v", rawDraft.Work.Identifiers, wantRawIDs)
	}
	for _, secret := range []string{
		"SECRET_REFLECTION_TOKEN",
		"SECRET_PERSONAL_TAG",
		"SECRET_IMPRESSION_TOKEN",
		"SECRET_COPY_NOTE",
		"SECRET_STORYGRAPH_NOTE",
		"storygraph.example",
		env.alice,
		"4.75",
	} {
		if strings.Contains(string(draftJSON), secret) {
			t.Fatalf("draft JSON leaked %q: %s", secret, draftJSON)
		}
	}

	// Validate submission shapes canonical warnings separately from unmapped_labels.
	validated, err := env.store.ValidateOpenWarningsContribution(ctx, env.alice, w.ID, library.OpenWarningsContributionInput{
		CC0Confirmed:        true,
		OriginalObservation: true,
		Warnings: []library.OpenWarningsContributionWarningInput{
			{LocalID: diffSeverityID, Severity: "GRAPHIC", Spoiler: true, Scope: " book ", Note: "  Revised note  "},
			{LocalID: customID, Severity: "minor", Note: "Custom observation"},
		},
	})
	if err != nil {
		t.Fatalf("ValidateOpenWarningsContribution: %v", err)
	}
	if len(validated.Warnings) != 1 || validated.Warnings[0].WarningID != "death.parent" ||
		validated.Warnings[0].Severity != "graphic" || !validated.Warnings[0].Spoiler ||
		validated.Warnings[0].Scope != "book" || validated.Warnings[0].Note != "Revised note" {
		t.Fatalf("unexpected validated canonical warnings: %+v", validated.Warnings)
	}
	if len(validated.UnmappedLabels) != 1 || validated.UnmappedLabels[0] != "Found family betrayal" {
		t.Fatalf("unexpected validated unmapped_labels: %+v", validated.UnmappedLabels)
	}

	valJSON, err := json.Marshal(validated)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"SECRET_REFLECTION_TOKEN", "SECRET_PERSONAL_TAG", "SECRET_STORYGRAPH_NOTE", env.alice} {
		if strings.Contains(string(valJSON), secret) {
			t.Fatalf("validated JSON leaked %q: %s", secret, valJSON)
		}
	}

	// Editing a canonical warning into an identical dataset match is also refused.
	if _, err := env.store.ValidateOpenWarningsContribution(ctx, env.alice, w.ID, library.OpenWarningsContributionInput{
		CC0Confirmed:        true,
		OriginalObservation: true,
		Warnings: []library.OpenWarningsContributionWarningInput{
			{LocalID: diffSeverityID, Severity: "minor", Note: "Off-page mention"},
		},
	}); !errors.Is(err, library.ErrInvalidInput) {
		t.Fatalf("expected edited identical warning to be refused with ErrInvalidInput, got %v", err)
	}

	// Scope-only and spoiler-only corrections to the dataset assertion remain eligible.
	for _, item := range []library.OpenWarningsContributionWarningInput{
		{LocalID: diffSeverityID, Severity: "minor", Note: "Off-page mention", Scope: "chapter 1"},
		{LocalID: diffSeverityID, Severity: "minor", Note: "Off-page mention", Spoiler: true},
	} {
		got, err := env.store.ValidateOpenWarningsContribution(ctx, env.alice, w.ID, library.OpenWarningsContributionInput{
			CC0Confirmed: true, OriginalObservation: true, Warnings: []library.OpenWarningsContributionWarningInput{item},
		})
		if err != nil || len(got.Warnings) != 1 || got.Warnings[0].Scope != item.Scope || got.Warnings[0].Spoiler != item.Spoiler {
			t.Fatalf("correction %+v: got %+v, err %v", item, got, err)
		}
	}

	// Firewall refuses non-eligible warnings.
	for name, badID := range map[string]string{
		"storygraph":   sgID,
		"openwarnings": owRowID,
		"identical":    identicalID,
	} {
		_, err := env.store.ValidateOpenWarningsContribution(ctx, env.alice, w.ID, library.OpenWarningsContributionInput{
			CC0Confirmed:        true,
			OriginalObservation: true,
			Warnings:            []library.OpenWarningsContributionWarningInput{{LocalID: badID, Severity: "moderate"}},
		})
		if !errors.Is(err, library.ErrInvalidInput) {
			t.Fatalf("%s warning should be refused with ErrInvalidInput, got %v", name, err)
		}
	}

	// WorkDetail.OpenWarningsContributionEligible is true when intake is available.
	env.store.SetOpenWarningsContributionAvailable(func(context.Context) (bool, error) { return true, nil })
	detail, err := env.store.GetWork(ctx, env.alice, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !detail.OpenWarningsContributionEligible {
		t.Fatal("expected WorkDetail.OpenWarningsContributionEligible to be true")
	}
}

func TestOpenWarningsContributionTaxonomyReplacementAndNoteBytes(t *testing.T) {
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
		"version": "test-1",
		"domains": [{"id": "violence", "label": "Violence"}],
		"warnings": [
			{"id": "violence.old", "domain": "violence", "label": "Old violence", "aliases": ["legacy violence"], "deprecated": true, "replaced_by": "violence.mid"},
			{"id": "violence.mid", "domain": "violence", "label": "Mid violence", "deprecated": true, "replaced_by": "violence.new"},
			{"id": "violence.new", "domain": "violence", "label": "New violence"}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	store := library.NewStore(conn, filepath.Join(dir, "covers"))
	store.SetTaxonomyProvider(func() *taxonomy.Taxonomy { return tax })
	// Intentionally leave OpenWarningsLookup nil to verify manual fallback works.

	year := 2020
	w, err := store.CreateWork(ctx, alice.ID, library.CreateWorkInput{
		Title:              "Manual Fallback Book",
		Authors:            []string{"Jane Doe"},
		FirstPublishedYear: &year,
	})
	if err != nil {
		t.Fatal(err)
	}
	seedEditionYear(t, conn, w.ID, "", "", 2015)

	idByDeprecatedID := seedRawWarning(t, conn, w.ID, "violence.old", "Old violence", "", "moderate", "", "manual", "")
	idByAlias := seedRawWarning(t, conn, w.ID, "", "legacy violence", "", "minor", "", "manual", "")

	draft, err := store.PrepareOpenWarningsContribution(ctx, alice.ID, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if draft.Work.ReleaseYear == nil || *draft.Work.ReleaseYear != 2020 {
		t.Fatalf("expected first_published_year 2020 to take precedence over edition year, got %v", draft.Work.ReleaseYear)
	}
	if len(draft.EligibleWarnings) != 2 {
		t.Fatalf("expected 2 eligible warnings, got %+v", draft.EligibleWarnings)
	}
	for _, ew := range draft.EligibleWarnings {
		if ew.CanonicalID != "violence.new" || ew.CanonicalLabel != "New violence" || ew.Domain != "Violence" || ew.Unmapped {
			t.Fatalf("expected replacement chain to resolve to violence.new, got %+v", ew)
		}
	}

	// Duplicate canonical ID in one submission must fail.
	_, err = store.ValidateOpenWarningsContribution(ctx, alice.ID, w.ID, library.OpenWarningsContributionInput{
		CC0Confirmed:        true,
		OriginalObservation: true,
		Warnings: []library.OpenWarningsContributionWarningInput{
			{LocalID: idByDeprecatedID, Severity: "moderate"},
			{LocalID: idByAlias, Severity: "minor"},
		},
	})
	if !errors.Is(err, library.ErrInvalidInput) {
		t.Fatalf("expected duplicate canonical ID rejection, got %v", err)
	}

	// Exact 240 UTF-8 bytes with multi-byte characters (120 * 2-byte 'é' and 60 * 4-byte '📖') pass.
	for _, note := range []string{strings.Repeat("é", 120), strings.Repeat("📖", 60)} {
		if len(note) != 240 {
			t.Fatalf("test fixture bug: len(note) = %d, want 240", len(note))
		}
		res, err := store.ValidateOpenWarningsContribution(ctx, alice.ID, w.ID, library.OpenWarningsContributionInput{
			CC0Confirmed:        true,
			OriginalObservation: true,
			Warnings:            []library.OpenWarningsContributionWarningInput{{LocalID: idByDeprecatedID, Severity: "moderate", Note: note}},
		})
		if err != nil {
			t.Fatalf("240-byte multi-byte note rejected: %v", err)
		}
		if res.Warnings[0].Note != note {
			t.Fatalf("note corrupted: got %q", res.Warnings[0].Note)
		}
	}

	// Over 240 UTF-8 bytes even with < 240 runes must fail.
	for _, tooLong := range []string{strings.Repeat("é", 121), strings.Repeat("📖", 61)} {
		_, err := store.ValidateOpenWarningsContribution(ctx, alice.ID, w.ID, library.OpenWarningsContributionInput{
			CC0Confirmed:        true,
			OriginalObservation: true,
			Warnings:            []library.OpenWarningsContributionWarningInput{{LocalID: idByDeprecatedID, Severity: "moderate", Note: tooLong}},
		})
		if !errors.Is(err, library.ErrInvalidInput) {
			t.Fatalf("expected note >240 UTF-8 bytes (%d bytes) to fail with ErrInvalidInput, got %v", len(tooLong), err)
		}
	}

	// Empty ISBNs are omitted from draft JSON.
	emptyDraftJSON, err := json.Marshal(draft)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(emptyDraftJSON), `"isbn13"`) || strings.Contains(string(emptyDraftJSON), `"isbn10"`) {
		t.Fatalf("expected empty isbn13/isbn10 to be omitted: %s", emptyDraftJSON)
	}

	// Scope limit is 64 UTF-16 code units (BMP 2-byte chars and surrogate-pair emoji).
	for _, scope := range []string{strings.Repeat("é", 64), strings.Repeat("📖", 32)} {
		res, err := store.ValidateOpenWarningsContribution(ctx, alice.ID, w.ID, library.OpenWarningsContributionInput{
			CC0Confirmed:        true,
			OriginalObservation: true,
			Warnings:            []library.OpenWarningsContributionWarningInput{{LocalID: idByDeprecatedID, Severity: "moderate", Scope: scope}},
		})
		if err != nil {
			t.Fatalf("64 UTF-16 unit scope rejected: %v", err)
		}
		if res.Warnings[0].Scope != scope {
			t.Fatalf("scope corrupted: got %q", res.Warnings[0].Scope)
		}
	}
	for _, tooLong := range []string{strings.Repeat("s", 65), strings.Repeat("📖", 33)} {
		_, err := store.ValidateOpenWarningsContribution(ctx, alice.ID, w.ID, library.OpenWarningsContributionInput{
			CC0Confirmed:        true,
			OriginalObservation: true,
			Warnings:            []library.OpenWarningsContributionWarningInput{{LocalID: idByDeprecatedID, Severity: "moderate", Scope: tooLong}},
		})
		if !errors.Is(err, library.ErrInvalidInput) {
			t.Fatalf("expected scope >64 UTF-16 units to fail with ErrInvalidInput, got %v", err)
		}
	}
}

func TestOpenWarningsContributionConfirmationsVisibilityAndEligibilityFlag(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	rel := makeRelease(t, "1.0.0", func(conn *sql.DB) {
		seedBook(t, conn, "ow-2", "Only Dataset", "Some Author", "has_warnings", [2]string{"isbn13", "9780000000002"})
		seedWarning(t, conn, "ow-2", "violence.gore", "Gore", "violence", "minor", 0, "community", "Mild")
	})
	env := newOverlayEnv(t, rel)

	w, err := env.store.CreateWork(ctx, env.alice, library.CreateWorkInput{
		Title:   "Only Dataset",
		Authors: []string{"Some Author"},
		ISBN:    "9780000000002",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Only a StoryGraph row and an unmodified dataset warning: not eligible, and hook is not consulted.
	seedRawWarning(t, env.conn, w.ID, "", "Spiders", "", "minor", "", "storygraph", "")
	hookCalls := 0
	env.store.SetOpenWarningsContributionAvailable(func(context.Context) (bool, error) {
		hookCalls++
		return true, nil
	})

	detail, err := env.store.GetWork(ctx, env.alice, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.OpenWarningsContributionEligible || hookCalls != 0 {
		t.Fatalf("expected OpenWarningsContributionEligible=false and 0 hook calls without eligible manual warnings, got (%v, %d)", detail.OpenWarningsContributionEligible, hookCalls)
	}
	rawDetail, err := json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawDetail), "openwarnings_contribution_eligible") {
		t.Fatalf("expected false openwarnings_contribution_eligible to be omitted from JSON: %s", rawDetail)
	}

	// Add a manual row identical to dataset: still ineligible and hook is not consulted.
	seedRawWarning(t, env.conn, w.ID, "violence.gore", "Gore", "violence", "minor", "Mild", "manual", "")
	detail, err = env.store.GetWork(ctx, env.alice, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.OpenWarningsContributionEligible || hookCalls != 0 {
		t.Fatalf("expected OpenWarningsContributionEligible=false and 0 hook calls when manual row matches dataset identically, got (%v, %d)", detail.OpenWarningsContributionEligible, hookCalls)
	}

	// Add one eligible manual row.
	manualID := seedRawWarning(t, env.conn, w.ID, "", "Claustrophobia", "", "moderate", "Cave sequence", "manual", "")
	// Unset hook defaults to false.
	env.store.SetOpenWarningsContributionAvailable(nil)
	detail, err = env.store.GetWork(ctx, env.alice, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.OpenWarningsContributionEligible {
		t.Fatal("expected OpenWarningsContributionEligible to default to false when hook is unset")
	}

	// Hook returning false keeps the flag false.
	env.store.SetOpenWarningsContributionAvailable(func(context.Context) (bool, error) { return false, nil })
	detail, err = env.store.GetWork(ctx, env.alice, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.OpenWarningsContributionEligible {
		t.Fatal("expected OpenWarningsContributionEligible to remain false when intake is unavailable")
	}

	// Hook returning true enables the flag.
	env.store.SetOpenWarningsContributionAvailable(func(context.Context) (bool, error) {
		hookCalls++
		return true, nil
	})
	detail, err = env.store.GetWork(ctx, env.alice, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !detail.OpenWarningsContributionEligible || hookCalls != 1 {
		t.Fatalf("expected OpenWarningsContributionEligible=true and 1 hook call, got (%v, %d)", detail.OpenWarningsContributionEligible, hookCalls)
	}

	// Hook error fails GetWork loudly.
	sentinel := errors.New("intake check boom")
	env.store.SetOpenWarningsContributionAvailable(func(context.Context) (bool, error) { return false, sentinel })
	if _, err := env.store.GetWork(ctx, env.alice, w.ID); !errors.Is(err, sentinel) {
		t.Fatalf("expected GetWork to wrap availability error %v, got %v", sentinel, err)
	}

	// Refuse without both confirmations.
	for _, tc := range []library.OpenWarningsContributionInput{
		{CC0Confirmed: false, OriginalObservation: true, Warnings: []library.OpenWarningsContributionWarningInput{{LocalID: manualID, Severity: "moderate"}}},
		{CC0Confirmed: true, OriginalObservation: false, Warnings: []library.OpenWarningsContributionWarningInput{{LocalID: manualID, Severity: "moderate"}}},
		{CC0Confirmed: false, OriginalObservation: false, Warnings: []library.OpenWarningsContributionWarningInput{{LocalID: manualID, Severity: "moderate"}}},
		{CC0Confirmed: true, OriginalObservation: true, Warnings: nil},
		{CC0Confirmed: true, OriginalObservation: true, Warnings: []library.OpenWarningsContributionWarningInput{{LocalID: manualID, Severity: "extreme"}}},
	} {
		if _, err := env.store.ValidateOpenWarningsContribution(ctx, env.alice, w.ID, tc); !errors.Is(err, library.ErrInvalidInput) {
			t.Fatalf("input %+v: expected ErrInvalidInput, got %v", tc, err)
		}
	}

	// Refuse invisible user (Bob cannot see Alice's work).
	if _, err := env.store.PrepareOpenWarningsContribution(ctx, env.bob, w.ID); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("PrepareOpenWarningsContribution for invisible work: got %v, want ErrNotFound", err)
	}
	if _, err := env.store.ValidateOpenWarningsContribution(ctx, env.bob, w.ID, library.OpenWarningsContributionInput{
		CC0Confirmed:        true,
		OriginalObservation: true,
		Warnings:            []library.OpenWarningsContributionWarningInput{{LocalID: manualID, Severity: "moderate"}},
	}); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("ValidateOpenWarningsContribution for invisible work: got %v, want ErrNotFound", err)
	}
}

func TestOpenWarningsContributionLookupErrorPropagates(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx := context.Background()
	alice, err := auth.NewStore(conn).CreateUser(ctx, "alice@example.test", "Alice", "password123", "admin")
	if err != nil {
		t.Fatal(err)
	}
	store := library.NewStore(conn, filepath.Join(dir, "covers"))
	w, err := store.CreateWork(ctx, alice.ID, library.CreateWorkInput{Title: "Contribution Lookup Fail", Authors: []string{"Jane Doe"}})
	if err != nil {
		t.Fatal(err)
	}
	localID := seedRawWarning(t, conn, w.ID, "", "Local Gore", "Violence", "minor", "", "manual", "")
	sentinel := errors.New("openwarnings unavailable")
	store.SetOpenWarningsLookup(failingOWLookup{err: sentinel})

	draft, err := store.PrepareOpenWarningsContribution(ctx, alice.ID, w.ID)
	if !errors.Is(err, sentinel) || draft != nil {
		t.Fatalf("prepare: draft=%+v err=%v", draft, err)
	}
	validated, err := store.ValidateOpenWarningsContribution(ctx, alice.ID, w.ID, library.OpenWarningsContributionInput{
		CC0Confirmed:        true,
		OriginalObservation: true,
		Warnings:            []library.OpenWarningsContributionWarningInput{{LocalID: localID, Severity: "minor"}},
	})
	if !errors.Is(err, sentinel) || validated != nil {
		t.Fatalf("validate: result=%+v err=%v", validated, err)
	}
}

func TestOpenWarningsContributionRepeatedLocalIDRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	rel := makeRelease(t, "1.0.0", func(conn *sql.DB) {
		seedBook(t, conn, "ow-3", "Repeat Check", "Some Author", "has_warnings", [2]string{"isbn13", "9780000000003"})
	})
	env := newOverlayEnv(t, rel)

	w, err := env.store.CreateWork(ctx, env.alice, library.CreateWorkInput{
		Title:   "Repeat Check",
		Authors: []string{"Some Author"},
		ISBN:    "9780000000003",
	})
	if err != nil {
		t.Fatal(err)
	}
	unmappedID := seedRawWarning(t, env.conn, w.ID, "", "Found family betrayal", "", "minor", "Third act twist", "manual", "")
	canonicalID := seedRawWarning(t, env.conn, w.ID, "death.parent", "Death of a parent", "death", "moderate", "Off-page mention", "manual", "")

	for name, localID := range map[string]string{
		"unmapped":  unmappedID,
		"canonical": canonicalID,
	} {
		out, err := env.store.ValidateOpenWarningsContribution(ctx, env.alice, w.ID, library.OpenWarningsContributionInput{
			CC0Confirmed:        true,
			OriginalObservation: true,
			Warnings: []library.OpenWarningsContributionWarningInput{
				{LocalID: localID, Severity: "minor"},
				{LocalID: localID, Severity: "minor"},
			},
		})
		if !errors.Is(err, library.ErrInvalidInput) {
			t.Fatalf("%s: repeated local_id: expected ErrInvalidInput, got %v", name, err)
		}
		if out != nil {
			t.Fatalf("%s: repeated local_id: expected nil payload, got %+v", name, out)
		}
	}
}

func TestOpenWarningsEligibilityAgreementAcrossDetailPreviewAndSubmission(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	alice, err := auth.NewStore(conn).CreateUser(ctx, "alice@example.test", "Alice", "password123", "admin")
	if err != nil {
		t.Fatal(err)
	}
	tax, err := taxonomy.Parse([]byte(`{
		"version": "agree-1",
		"domains": [{"id": "violence", "label": "Violence"}],
		"warnings": [
			{"id": "violence.old", "domain": "violence", "label": "Old violence", "deprecated": true, "replaced_by": "violence.new"},
			{"id": "violence.new", "domain": "violence", "label": "New violence"},
			{"id": "violence.gore", "domain": "violence", "label": "Gore"}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}

	const author = "Agreement Author"
	store := library.NewStore(conn, filepath.Join(dir, "covers"))
	store.SetTaxonomyProvider(func() *taxonomy.Taxonomy { return tax })
	store.SetOpenWarningsLookup(staticOWLookup{
		byAuthor: map[string]*library.OpenWarningsResult{
			author: {
				WarningStatus: library.ContentWarningStatusHasWarnings,
				Warnings: []library.OpenWarningsRolledUpWarning{
					{
						WarningID: "violence.gore",
						Label:     "Gore",
						Domain:    "Violence",
						Severity:  "graphic",
						Note:      "Battle scenes",
						Assertions: []library.ContentWarningAssertion{
							{Severity: "graphic", Note: "Battle scenes"},
							{Severity: "moderate", Scope: "ch. 3", Spoiler: true, Note: "Brief skirmish"},
						},
					},
					{
						WarningID: "violence.old",
						Label:     "Old violence",
						Domain:    "Violence",
						Severity:  "moderate",
						Note:      "Legacy note",
					},
				},
			},
		},
	})
	hookCalls := 0
	store.SetOpenWarningsContributionAvailable(func(context.Context) (bool, error) {
		hookCalls++
		return true, nil
	})

	createWork := func(title string) string {
		t.Helper()
		w, err := store.CreateWork(ctx, alice.ID, library.CreateWorkInput{
			Title:   title,
			Authors: []string{author},
			Owned:   true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return w.ID
	}

	// Work 1: only ineligible local warnings. Detail, preview, and submission agree none may contribute.
	wIneligible := createWork("Ineligible Book")
	sgID := seedRawWarning(t, conn, wIneligible, "", "Spiders", "", "minor", "", "storygraph", "")
	owID := seedRawWarning(t, conn, wIneligible, "violence.war", "War", "Violence", "minor", "", "openwarnings", "")
	identicalID := seedRawWarning(t, conn, wIneligible, "violence.gore", "Gore", "Violence", "graphic", "  Battle scenes  ", "manual", "")
	identicalDeprecatedID := seedRawWarning(t, conn, wIneligible, "violence.old", "Old violence", "Violence", "moderate", "Legacy note", "manual", "")

	detail, err := store.GetWork(ctx, alice.ID, wIneligible)
	if err != nil {
		t.Fatal(err)
	}
	if detail.OpenWarningsContributionEligible || hookCalls != 0 {
		t.Fatalf("ineligible work: detail eligible=%v hookCalls=%d, want (false, 0)", detail.OpenWarningsContributionEligible, hookCalls)
	}
	draft, err := store.PrepareOpenWarningsContribution(ctx, alice.ID, wIneligible)
	if err != nil {
		t.Fatal(err)
	}
	if len(draft.EligibleWarnings) != 0 || draft.ExcludedClosedSourceCount != 1 || draft.ExcludedDatasetCount != 1 || draft.ExcludedIdenticalCount != 2 {
		t.Fatalf("ineligible work: unexpected draft %+v", draft)
	}
	for name, id := range map[string]string{
		"storygraph":           sgID,
		"openwarnings":         owID,
		"identical":            identicalID,
		"identical-deprecated": identicalDeprecatedID,
	} {
		if _, err := store.ValidateOpenWarningsContribution(ctx, alice.ID, wIneligible, library.OpenWarningsContributionInput{
			CC0Confirmed:        true,
			OriginalObservation: true,
			Warnings:            []library.OpenWarningsContributionWarningInput{{LocalID: id, Severity: "minor", Note: "Edited"}},
		}); !errors.Is(err, library.ErrInvalidInput) {
			t.Fatalf("ineligible %s (%s): got %v, want ErrInvalidInput", name, id, err)
		}
	}

	// Work 2: mix of ineligible rows and eligible manual rows (changed note vs dataset, deprecated ID, unmapped custom).
	wEligible := createWork("Eligible Book")
	exclSG := seedRawWarning(t, conn, wEligible, "", "Spiders", "", "minor", "", "storygraph", "")
	exclOW := seedRawWarning(t, conn, wEligible, "violence.war", "War", "Violence", "minor", "", "openwarnings", "")
	eligibleGoreID := seedRawWarning(t, conn, wEligible, "violence.gore", "Gore", "Violence", "minor", "Brief mention", "manual", "")
	eligibleDeprecatedID := seedRawWarning(t, conn, wEligible, "violence.old", "Old violence", "Violence", "graphic", "Revised detail", "manual", "")
	eligibleCustomID := seedRawWarning(t, conn, wEligible, "", "Custom hazard", "", "minor", "Scene note", "manual", "")

	detail, err = store.GetWork(ctx, alice.ID, wEligible)
	if err != nil {
		t.Fatal(err)
	}
	if !detail.OpenWarningsContributionEligible || hookCalls != 1 {
		t.Fatalf("eligible work: detail eligible=%v hookCalls=%d, want (true, 1)", detail.OpenWarningsContributionEligible, hookCalls)
	}
	draft, err = store.PrepareOpenWarningsContribution(ctx, alice.ID, wEligible)
	if err != nil {
		t.Fatal(err)
	}
	gotEligible := map[string]bool{}
	for _, ew := range draft.EligibleWarnings {
		gotEligible[ew.LocalID] = true
	}
	if !reflect.DeepEqual(gotEligible, map[string]bool{eligibleGoreID: true, eligibleDeprecatedID: true, eligibleCustomID: true}) {
		t.Fatalf("eligible work: draft eligible=%+v, want {%s, %s, %s}", draft.EligibleWarnings, eligibleGoreID, eligibleDeprecatedID, eligibleCustomID)
	}
	if draft.ExcludedClosedSourceCount != 1 || draft.ExcludedDatasetCount != 1 || draft.ExcludedIdenticalCount != 0 {
		t.Fatalf("eligible work: unexpected draft counts %+v", draft)
	}

	// Submission rejects excluded rows, accepts every draft-eligible warning, and rejects edited duplicates of dataset assertions or deprecated entries.
	for name, id := range map[string]string{
		"storygraph":   exclSG,
		"openwarnings": exclOW,
	} {
		if _, err := store.ValidateOpenWarningsContribution(ctx, alice.ID, wEligible, library.OpenWarningsContributionInput{
			CC0Confirmed:        true,
			OriginalObservation: true,
			Warnings:            []library.OpenWarningsContributionWarningInput{{LocalID: id, Severity: "minor", Note: "Edited"}},
		}); !errors.Is(err, library.ErrInvalidInput) {
			t.Fatalf("mixed work %s (%s): got %v, want ErrInvalidInput", name, id, err)
		}
	}
	out, err := store.ValidateOpenWarningsContribution(ctx, alice.ID, wEligible, library.OpenWarningsContributionInput{
		CC0Confirmed:        true,
		OriginalObservation: true,
		Warnings: []library.OpenWarningsContributionWarningInput{
			{LocalID: eligibleGoreID, Severity: "minor", Note: "Brief mention"},
			{LocalID: eligibleDeprecatedID, Severity: "graphic", Note: "Revised detail"},
			{LocalID: eligibleCustomID, Severity: "minor", Note: "Scene note"},
		},
	})
	if err != nil {
		t.Fatalf("eligible submission failed: %v", err)
	}
	if len(out.Warnings) != 2 || out.Warnings[0].WarningID != "violence.gore" || out.Warnings[1].WarningID != "violence.new" || !reflect.DeepEqual(out.UnmappedLabels, []string{"Custom hazard"}) {
		t.Fatalf("unexpected validated output: %+v", out)
	}
	for name, item := range map[string]library.OpenWarningsContributionWarningInput{
		"deprecated dataset warning": {LocalID: eligibleDeprecatedID, Severity: "moderate", Note: "Legacy note"},
		"assertion-level match":      {LocalID: eligibleGoreID, Severity: "moderate", Scope: "ch. 3", Spoiler: true, Note: "Brief skirmish"},
	} {
		if _, err := store.ValidateOpenWarningsContribution(ctx, alice.ID, wEligible, library.OpenWarningsContributionInput{
			CC0Confirmed:        true,
			OriginalObservation: true,
			Warnings:            []library.OpenWarningsContributionWarningInput{item},
		}); !errors.Is(err, library.ErrInvalidInput) {
			t.Fatalf("submission matching %s should fail with ErrInvalidInput, got %v", name, err)
		}
	}
}
