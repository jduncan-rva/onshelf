package library

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

func strptr(s string) *string { return &s }

func copiesFixture(t *testing.T) (*Store, string, *Copy, func(time.Time)) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	authStore := auth.NewStore(conn)
	user, err := authStore.SetupAdmin(context.Background(), "reader@example.test", "Reader", "password123")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}

	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	store := NewStore(conn, filepath.Join(dir, "covers"))
	store.now = func() time.Time { return now }

	ctx := context.Background()
	w, err := store.CreateWork(ctx, user.ID, CreateWorkInput{
		Title:   "Dune",
		Authors: []string{"Frank Herbert"},
		ISBN:    "9780441172719",
		Format:  "paperback",
	})
	if err != nil {
		t.Fatalf("create work: %v", err)
	}
	if len(w.Editions) == 0 {
		t.Fatal("expected work to have an edition")
	}
	c, err := store.AddCopy(ctx, user.ID, w.ID, CopyInput{
		EditionID:  w.Editions[0].ID,
		Format:     "paperback",
		Quantity:   1,
		LentTo:     "Alice",
		Notes:      "first print",
		AcquiredAt: "2026-01-01",
	})
	if err != nil {
		t.Fatalf("add copy: %v", err)
	}
	setNow := func(ts time.Time) { now = ts }
	return store, user.ID, c, setNow
}

func TestUpdateCopyPreservesOmittedFieldsAndNormalizes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, userID, initial, setNow := copiesFixture(t)

	// Simulate another household member updating format and quantity directly in DB.
	if _, err := store.db.ExecContext(ctx,
		`UPDATE copies SET format = ?, quantity = ? WHERE id = ?`,
		"hardcover", 3, initial.ID,
	); err != nil {
		t.Fatalf("direct db update: %v", err)
	}

	t1 := time.Date(2026, 6, 16, 9, 30, 0, 0, time.UTC)
	setNow(t1)
	got, err := store.UpdateCopy(ctx, userID, initial.ID, CopyUpdate{
		LentTo:     strptr("  Bob  "),
		Notes:      strptr("  signed  "),
		AcquiredAt: strptr(" 2026-02-03 "),
	})
	if err != nil {
		t.Fatalf("update copy omitting format/quantity: %v", err)
	}
	if got.ID != initial.ID || got.WorkID != initial.WorkID || got.EditionID != initial.EditionID || got.OwnerUserID != userID {
		t.Fatalf("unexpected identity fields: got=%+v initial=%+v", got, initial)
	}
	if got.Format != "hardcover" || got.Quantity != 3 {
		t.Fatalf("expected omitted format/quantity preserved as (hardcover, 3), got (%q, %d)", got.Format, got.Quantity)
	}
	if got.LentTo != "Bob" || got.Notes != "signed" || got.AcquiredAt != "2026-02-03" {
		t.Fatalf("expected trimmed fields, got lent_to=%q notes=%q acquired_at=%q", got.LentTo, got.Notes, got.AcquiredAt)
	}
	if got.Source != initial.Source || got.CreatedAt != initial.CreatedAt || got.UpdatedAt != t1.UnixMilli() {
		t.Fatalf("unexpected timestamps/source: got=%+v want updated_at=%d", got, t1.UnixMilli())
	}

	// Non-positive quantity and omitted text fields keep current values; format normalizes.
	t2 := t1.Add(time.Minute)
	setNow(t2)
	got2, err := store.UpdateCopy(ctx, userID, initial.ID, CopyUpdate{
		Format:   "Kindle",
		Quantity: -2,
	})
	if err != nil {
		t.Fatalf("update copy normalizing format: %v", err)
	}
	if got2.Format != "ebook" || got2.Quantity != 3 {
		t.Fatalf("expected (ebook, 3), got (%q, %d)", got2.Format, got2.Quantity)
	}
	if got2.LentTo != "Bob" || got2.Notes != "signed" || got2.AcquiredAt != "2026-02-03" || got2.UpdatedAt != t2.UnixMilli() {
		t.Fatalf("expected preserved text fields and updated_at=%d, got %+v", t2.UnixMilli(), got2)
	}

	// Confirm the persisted row matches what UpdateCopy returned.
	var persistedFormat, persistedLent, persistedNotes, persistedAcquired string
	var persistedQty int
	var persistedUpdated int64
	if err := store.db.QueryRowContext(ctx,
		`SELECT format, quantity, lent_to, notes, acquired_at, updated_at FROM copies WHERE id = ?`,
		initial.ID,
	).Scan(&persistedFormat, &persistedQty, &persistedLent, &persistedNotes, &persistedAcquired, &persistedUpdated); err != nil {
		t.Fatalf("verify persisted copy: %v", err)
	}
	if persistedFormat != got2.Format || persistedQty != got2.Quantity ||
		persistedLent != got2.LentTo || persistedNotes != got2.Notes ||
		persistedAcquired != got2.AcquiredAt || persistedUpdated != got2.UpdatedAt {
		t.Fatalf("persisted row (%q,%d,%q,%q,%q,%d) != returned %+v",
			persistedFormat, persistedQty, persistedLent, persistedNotes, persistedAcquired, persistedUpdated, got2)
	}
}

func TestUpdateAndDeleteCopyNotFound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, userID, initial, _ := copiesFixture(t)

	if _, err := store.UpdateCopy(ctx, userID, "missing-copy-id", CopyUpdate{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing copy: got err=%v, want ErrNotFound", err)
	}
	if err := store.DeleteCopy(ctx, userID, initial.ID); err != nil {
		t.Fatalf("delete copy: %v", err)
	}
	if err := store.DeleteCopy(ctx, userID, initial.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete already-deleted copy: got err=%v, want ErrNotFound", err)
	}
	if _, err := store.UpdateCopy(ctx, userID, initial.ID, CopyUpdate{Format: "hardcover", Quantity: 2}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update deleted copy: got err=%v, want ErrNotFound", err)
	}
}

func TestManagedVsManualCopyMutations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, userID, manualCopy, _ := copiesFixture(t)

	// A manual copy whose caller-supplied source says "audiobookshelf" remains manually mutable.
	manualABS, err := store.AddCopy(ctx, userID, manualCopy.WorkID, CopyInput{
		Format:   "audiobook",
		Quantity: 1,
		Notes:    "manual audio note",
		Source:   "audiobookshelf",
	})
	if err != nil {
		t.Fatalf("add manual audiobookshelf-sourced copy: %v", err)
	}
	if manualABS.AudiobookshelfURL != "" {
		t.Fatalf("manual copy unexpectedly has audiobookshelf_url=%q", manualABS.AudiobookshelfURL)
	}
	updatedManual, err := store.UpdateCopy(ctx, userID, manualABS.ID, CopyUpdate{
		Format:   "audiobook",
		Quantity: 2,
		Notes:    strptr("edited manual audio"),
	})
	if err != nil {
		t.Fatalf("update manual audiobookshelf-sourced copy: %v", err)
	}
	if updatedManual.Quantity != 2 || updatedManual.Notes != "edited manual audio" || updatedManual.Source != "audiobookshelf" {
		t.Fatalf("unexpected updated manual copy: %+v", updatedManual)
	}
	if err := store.DeleteCopy(ctx, userID, manualABS.ID); err != nil {
		t.Fatalf("delete manual audiobookshelf-sourced copy: %v", err)
	}

	// Link connection and sync one provider-managed copy.
	const serverURL = "https://abs.example"
	const itemURL = "https://abs.example/item/li_dune"
	if _, err := store.db.ExecContext(ctx, `
		INSERT INTO audiobookshelf_connections(user_id,server_url,encrypted_token,created_at,updated_at)
		VALUES (?, ?, X'0102', 1, 1)
	`, userID, serverURL); err != nil {
		t.Fatalf("link abs: %v", err)
	}
	changed, err := store.ReconcileAudiobookInventory(ctx, userID, serverURL, []AudiobookInventoryItem{
		{Title: "Dune", Author: "Frank Herbert", ISBN: "9780441172719", ItemURL: itemURL},
	})
	if err != nil || !changed {
		t.Fatalf("reconcile managed copy: changed=%v err=%v", changed, err)
	}

	detail, err := store.GetWork(ctx, userID, manualCopy.WorkID)
	if err != nil {
		t.Fatalf("get work: %v", err)
	}
	var managed Copy
	for _, c := range detail.Copies {
		if c.AudiobookshelfURL != "" {
			managed = c
		}
	}
	if managed.ID == "" || managed.AudiobookshelfURL != itemURL {
		t.Fatalf("managed copy not found in detail: %+v", detail.Copies)
	}

	// Manual copy JSON omits audiobookshelf_url; managed copy JSON includes it.
	manualJSON, err := json.Marshal(manualCopy)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(manualJSON), "audiobookshelf_url") {
		t.Fatalf("manual copy JSON exposed audiobookshelf_url: %s", manualJSON)
	}
	managedJSON, err := json.Marshal(managed)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(managedJSON), `"audiobookshelf_url":"`+itemURL+`"`) {
		t.Fatalf("managed copy JSON missing audiobookshelf_url: %s", managedJSON)
	}

	// Managed copies reject manual edit and delete with ErrConflict and remain untouched.
	if _, err := store.UpdateCopy(ctx, userID, managed.ID, CopyUpdate{Quantity: 3}); !errors.Is(err, ErrConflict) {
		t.Fatalf("update managed copy err = %v, want ErrConflict", err)
	}
	if err := store.DeleteCopy(ctx, userID, managed.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("delete managed copy err = %v, want ErrConflict", err)
	}
	after, err := store.GetWork(ctx, userID, manualCopy.WorkID)
	if err != nil {
		t.Fatalf("get work after rejected mutations: %v", err)
	}
	var afterManaged Copy
	for _, c := range after.Copies {
		if c.ID == managed.ID {
			afterManaged = c
		}
	}
	if afterManaged != managed {
		t.Fatalf("managed copy mutated after conflict: got %+v, want %+v", afterManaged, managed)
	}
}

func TestDirectCreateAddEditDigitalCopyFormats(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, userID, _, _ := copiesFixture(t)

	for _, tc := range []struct {
		input string
		want  string
	}{
		{"audiobook", "audiobook"},
		{"Audible Audio", "audiobook"},
		{"ebook", "ebook"},
		{"Kindle", "ebook"},
	} {
		w, err := store.CreateWork(ctx, userID, CreateWorkInput{
			Title: "Direct " + tc.input, Authors: []string{"Author"}, Format: tc.input, Owned: true,
		})
		if err != nil {
			t.Fatalf("CreateWork(%q): %v", tc.input, err)
		}
		if len(w.Copies) != 1 || w.Copies[0].Format != tc.want {
			t.Fatalf("CreateWork(%q) copies=%+v, want format %q", tc.input, w.Copies, tc.want)
		}
		added, err := store.AddCopy(ctx, userID, w.ID, CopyInput{Format: tc.input, Quantity: 1})
		if err != nil || added.Format != tc.want {
			t.Fatalf("AddCopy(%q) = (%+v, %v), want %q", tc.input, added, err, tc.want)
		}
		updated, err := store.UpdateCopy(ctx, userID, added.ID, CopyUpdate{Format: tc.input, Quantity: 2})
		if err != nil || updated.Format != tc.want || updated.Quantity != 2 {
			t.Fatalf("UpdateCopy(%q) = (%+v, %v), want (%q, 2)", tc.input, updated, err, tc.want)
		}
	}
}

func TestUpdateCopyPartialFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, userID, c, _ := copiesFixture(t)
	if _, err := s.db.ExecContext(ctx, `UPDATE copies SET lent_to = 'Carol', notes = 'new', acquired_at = '2026-03-01' WHERE id = ?`, c.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.UpdateCopy(ctx, userID, c.ID, CopyUpdate{Format: "  ", Quantity: 2})
	if err != nil || got.Format != "paperback" || got.Quantity != 2 || got.LentTo != "Carol" || got.Notes != "new" || got.AcquiredAt != "2026-03-01" {
		t.Fatalf("partial update: %+v, %v", got, err)
	}
	got, err = s.UpdateCopy(ctx, userID, c.ID, CopyUpdate{LentTo: strptr(""), Notes: strptr(" "), AcquiredAt: strptr("")})
	if err != nil || got.LentTo != "" || got.Notes != "" || got.AcquiredAt != "" {
		t.Fatalf("clear fields: %+v, %v", got, err)
	}
	if _, err := s.UpdateCopy(ctx, userID, c.ID, CopyUpdate{Format: "unknown"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("unknown format: %v", err)
	}
}
