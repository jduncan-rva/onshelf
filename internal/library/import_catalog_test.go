package library

import (
	"context"
	"testing"
)

func audiobookWorkFixture(t *testing.T, store *Store, user, title, author string) (string, string) {
	t.Helper()
	ctx := context.Background()
	res, err := store.CommitWork(ctx, user, CreateWorkInput{
		Title: title, Authors: []string{author}, ASIN: "B00AUDIO01", Format: "audiobook",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE editions SET duration_seconds = 36000 WHERE id = ?`, res.EditionID); err != nil {
		t.Fatal(err)
	}
	return res.WorkID, res.EditionID
}

func TestFillMissingIdentifierlessFormatSelection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ptr := func(v int) *int { return &v }

	t.Run("non_audiobook_formats_create_and_reuse_new_edition", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			inFormat   string
			wantFormat string
		}{
			{name: "paperback", inFormat: "paperback", wantFormat: "paperback"},
			{name: "hardcover", inFormat: "hardcover", wantFormat: "hardcover"},
			{name: "ebook", inFormat: "ebook", wantFormat: "ebook"},
			{name: "unknown", inFormat: "unknown", wantFormat: "unknown"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				store, user := catalogFixture(t)
				workID, audioEdID := audiobookWorkFixture(t, store, user, "Audio Book", "Writer")

				in := CreateWorkInput{
					Title: "Audio Book", Authors: []string{"Writer"},
					Format: tc.inFormat, PageCount: ptr(320), FillMissing: true,
				}
				first, err := store.CommitWork(ctx, user, in)
				if err != nil || first.Created || first.WorkID != workID || first.EditionID == "" || first.EditionID == audioEdID {
					t.Fatalf("first commit = %+v (work=%s audio=%s), err=%v", first, workID, audioEdID, err)
				}
				second, err := store.CommitWork(ctx, user, in)
				if err != nil || second.Created || second.EditionID != first.EditionID {
					t.Fatalf("retry commit = %+v (want edition=%s), err=%v", second, first.EditionID, err)
				}

				got, err := store.GetWork(ctx, user, workID)
				if err != nil || len(got.Editions) != 2 {
					t.Fatalf("detail = %+v, err=%v", got, err)
				}
				if got.PageCount == nil || *got.PageCount != 320 {
					t.Fatalf("canonical PageCount = %v, want 320", got.PageCount)
				}
				for _, ed := range got.Editions {
					if ed.ID == audioEdID {
						if ed.PageCount != nil {
							t.Fatalf("audiobook edition page_count polluted: %+v", ed)
						}
						continue
					}
					if ed.ID != first.EditionID || ed.Format != tc.wantFormat || ed.PageCount == nil || *ed.PageCount != 320 {
						t.Fatalf("new edition = %+v, want id=%s format=%s pages=320", ed, first.EditionID, tc.wantFormat)
					}
				}
			})
		}
	})

	t.Run("reuses_oldest_non_audiobook_edition_over_older_audio", func(t *testing.T) {
		t.Parallel()
		store, user := catalogFixture(t)
		workID, audioEdID := audiobookWorkFixture(t, store, user, "Mixed", "Writer")
		if _, err := store.db.ExecContext(ctx, `UPDATE editions SET created_at = created_at - 10000 WHERE id = ?`, audioEdID); err != nil {
			t.Fatal(err)
		}
		printRes, err := store.CommitWork(ctx, user, CreateWorkInput{
			Title: "Mixed", Authors: []string{"Writer"}, Format: "paperback", FillMissing: true,
		})
		if err != nil || printRes.EditionID == "" || printRes.EditionID == audioEdID {
			t.Fatalf("print commit = %+v (audio=%s), err=%v", printRes, audioEdID, err)
		}
		res, err := store.CommitWork(ctx, user, CreateWorkInput{
			Title: "Mixed", Authors: []string{"Writer"}, Format: "hardcover", PageCount: ptr(410), Publisher: "Ace", FillMissing: true,
		})
		if err != nil || res.EditionID != printRes.EditionID {
			t.Fatalf("seed commit = %+v, want print edition %s, err=%v", res, printRes.EditionID, err)
		}
		got, err := store.GetWork(ctx, user, workID)
		if err != nil || len(got.Editions) != 2 || got.PageCount == nil || *got.PageCount != 410 {
			t.Fatalf("got = %+v, err=%v", got, err)
		}
		if got.Editions[0].ID != audioEdID || got.Editions[0].PageCount != nil {
			t.Fatalf("audiobook edition modified: %+v", got.Editions[0])
		}
		if got.Editions[1].ID != printRes.EditionID || got.Editions[1].Publisher != "Ace" {
			t.Fatalf("print edition not seeded: %+v", got.Editions[1])
		}
	})

	t.Run("audiobook_row_reuses_existing_audiobook_edition", func(t *testing.T) {
		t.Parallel()
		store, user := catalogFixture(t)
		workID, audioEdID := audiobookWorkFixture(t, store, user, "Listen", "Writer")
		res, err := store.CommitWork(ctx, user, CreateWorkInput{
			Title: "Listen", Authors: []string{"Writer"}, Format: "audiobook", Publisher: "Audible", FillMissing: true,
		})
		if err != nil || res.EditionID != audioEdID {
			t.Fatalf("audiobook commit = %+v, want audio edition %s, err=%v", res, audioEdID, err)
		}
		got, err := store.GetWork(ctx, user, workID)
		if err != nil || len(got.Editions) != 1 || got.Editions[0].Publisher != "Audible" {
			t.Fatalf("got = %+v, err=%v", got, err)
		}
	})

	t.Run("audiobook_row_skips_older_hardcover", func(t *testing.T) {
		t.Parallel()
		store, user := catalogFixture(t)
		workID, audioEdID := audiobookWorkFixture(t, store, user, "Both", "Writer")
		hard, err := store.CommitWork(ctx, user, CreateWorkInput{
			Title: "Both", Authors: []string{"Writer"}, Format: "hardcover", FillMissing: true,
		})
		if err != nil || hard.EditionID == "" || hard.EditionID == audioEdID {
			t.Fatalf("hardcover commit = %+v, err=%v", hard, err)
		}
		if _, err := store.db.ExecContext(ctx, `UPDATE editions SET created_at = created_at - 10000 WHERE id = ?`, hard.EditionID); err != nil {
			t.Fatal(err)
		}
		res, err := store.CommitWork(ctx, user, CreateWorkInput{
			Title: "Both", Authors: []string{"Writer"}, Format: "audiobook", Publisher: "Audible", PageCount: ptr(300), FillMissing: true,
		})
		if err != nil || res.EditionID != audioEdID {
			t.Fatalf("audiobook commit = %+v, want %s, err=%v", res, audioEdID, err)
		}
		got, err := store.GetWork(ctx, user, workID)
		if err != nil || len(got.Editions) != 2 {
			t.Fatalf("got = %+v, err=%v", got, err)
		}
		for _, ed := range got.Editions {
			if ed.ID == hard.EditionID && (ed.Publisher != "" || ed.PageCount != nil) {
				t.Fatalf("hardcover edition seeded from audiobook row: %+v", ed)
			}
		}
	})

	t.Run("audiobook_row_on_print_only_work_creates_audiobook_edition", func(t *testing.T) {
		t.Parallel()
		store, user := catalogFixture(t)
		hard, err := store.CommitWork(ctx, user, CreateWorkInput{
			Title: "Print", Authors: []string{"Writer"}, Format: "hardcover", FillMissing: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := store.CommitWork(ctx, user, CreateWorkInput{
			Title: "Print", Authors: []string{"Writer"}, Format: "audiobook", Publisher: "Audible", FillMissing: true,
		})
		if err != nil || res.Created || res.WorkID != hard.WorkID || res.EditionID == "" || res.EditionID == hard.EditionID {
			t.Fatalf("audiobook commit = %+v (print=%s), err=%v", res, hard.EditionID, err)
		}
		got, err := store.GetWork(ctx, user, hard.WorkID)
		if err != nil || len(got.Editions) != 2 {
			t.Fatalf("got = %+v, err=%v", got, err)
		}
		for _, ed := range got.Editions {
			switch {
			case ed.ID == hard.EditionID && ed.Publisher != "":
				t.Fatalf("print edition polluted: %+v", ed)
			case ed.ID == res.EditionID && (ed.Format != "audiobook" || ed.Publisher != "Audible"):
				t.Fatalf("audiobook edition = %+v", ed)
			}
		}
	})

	t.Run("bare_unknown_row_creates_no_edition", func(t *testing.T) {
		t.Parallel()
		store, user := catalogFixture(t)
		workID, audioEdID := audiobookWorkFixture(t, store, user, "Wishlist", "Writer")
		res, err := store.CommitWork(ctx, user, CreateWorkInput{
			Title: "Wishlist", Authors: []string{"Writer"}, SeriesName: "Saga", FillMissing: true,
		})
		if err != nil || res.WorkID != workID || res.EditionID != "" {
			t.Fatalf("bare unknown commit = %+v (want empty editionID), err=%v", res, err)
		}
		got, err := store.GetWork(ctx, user, workID)
		if err != nil || len(got.Editions) != 1 || got.Editions[0].ID != audioEdID || len(got.Series) != 1 {
			t.Fatalf("got = %+v, err=%v", got, err)
		}
	})

	t.Run("page_count_lock_preserved_on_new_edition", func(t *testing.T) {
		t.Parallel()
		store, user := catalogFixture(t)
		workID, audioEdID := audiobookWorkFixture(t, store, user, "Locked Audio", "Writer")
		if _, err := store.db.ExecContext(ctx, `UPDATE works SET metadata_overrides_json = '["page_count"]' WHERE id = ?`, workID); err != nil {
			t.Fatal(err)
		}
		res, err := store.CommitWork(ctx, user, CreateWorkInput{
			Title: "Locked Audio", Authors: []string{"Writer"}, Format: "paperback", PageCount: ptr(350), FillMissing: true,
		})
		if err != nil || res.EditionID == "" || res.EditionID == audioEdID {
			t.Fatalf("commit = %+v, err=%v", res, err)
		}
		got, err := store.GetWork(ctx, user, workID)
		if err != nil || len(got.Editions) != 2 || got.PageCount != nil {
			t.Fatalf("got = %+v, err=%v", got, err)
		}
		for _, ed := range got.Editions {
			if ed.PageCount != nil {
				t.Fatalf("page_count lock violated on edition: %+v", ed)
			}
		}
	})
}
