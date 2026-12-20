package library

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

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
	got, err := store.UpdateCopy(ctx, initial.ID, CopyInput{
		LentTo:     "  Bob  ",
		Notes:      "  signed  ",
		AcquiredAt: " 2026-02-03 ",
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

	// Non-positive quantity keeps current DB value; explicit format normalizes; omitted text fields clear.
	t2 := t1.Add(time.Minute)
	setNow(t2)
	got2, err := store.UpdateCopy(ctx, initial.ID, CopyInput{
		Format:   "Kindle",
		Quantity: -2,
	})
	if err != nil {
		t.Fatalf("update copy normalizing format: %v", err)
	}
	if got2.Format != "ebook" || got2.Quantity != 3 {
		t.Fatalf("expected (ebook, 3), got (%q, %d)", got2.Format, got2.Quantity)
	}
	if got2.LentTo != "" || got2.Notes != "" || got2.AcquiredAt != "" || got2.UpdatedAt != t2.UnixMilli() {
		t.Fatalf("expected cleared text fields and updated_at=%d, got %+v", t2.UnixMilli(), got2)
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
	store, _, initial, _ := copiesFixture(t)

	if _, err := store.UpdateCopy(ctx, "missing-copy-id", CopyInput{Notes: "ghost"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing copy: got err=%v, want ErrNotFound", err)
	}
	if err := store.DeleteCopy(ctx, initial.ID); err != nil {
		t.Fatalf("delete copy: %v", err)
	}
	if err := store.DeleteCopy(ctx, initial.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete already-deleted copy: got err=%v, want ErrNotFound", err)
	}
	if _, err := store.UpdateCopy(ctx, initial.ID, CopyInput{Format: "hardcover", Quantity: 2}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update deleted copy: got err=%v, want ErrNotFound", err)
	}
}
