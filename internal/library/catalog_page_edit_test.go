package library

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func insertTestEdition(t *testing.T, s *Store, id, workID, format, isbn10, isbn13 string, pages, duration *int, createdAt int64) {
	t.Helper()
	if _, err := s.db.ExecContext(context.Background(), `
		INSERT INTO editions (id, work_id, isbn10, isbn13, format, title, page_count, duration_seconds, created_at)
		VALUES (?, ?, ?, ?, ?, '', ?, ?, ?)
	`, id, workID, isbn10, isbn13, format, pages, duration, createdAt); err != nil {
		t.Fatalf("insert edition %s: %v", id, err)
	}
}

func assertCanonicalPagesEverywhere(t *testing.T, s *Store, user, workID string, want int, wantBucket string) {
	t.Helper()
	ctx := context.Background()

	got, err := s.GetWork(ctx, user, workID)
	if err != nil {
		t.Fatalf("GetWork: %v", err)
	}
	if got.PageCount == nil || *got.PageCount != want {
		t.Fatalf("GetWork PageCount = %v, want %d", got.PageCount, want)
	}
	if !slices.Contains(got.MetadataOverrides, "page_count") {
		t.Fatalf("MetadataOverrides = %v, want page_count", got.MetadataOverrides)
	}

	summaries, total, err := s.ListWorks(ctx, user, ListFilter{MinPages: intp(want), MaxPages: intp(want)})
	if err != nil || total != 1 || len(summaries) != 1 || summaries[0].ID != workID {
		t.Fatalf("ListWorks exact page filter (%d): total=%d summaries=%+v err=%v", want, total, summaries, err)
	}
	if summaries[0].PageCount == nil || *summaries[0].PageCount != want {
		t.Fatalf("ListWorks summary PageCount = %v, want %d", summaries[0].PageCount, want)
	}

	bucketed, _, err := s.ListWorks(ctx, user, ListFilter{Length: wantBucket})
	if err != nil || len(bucketed) != 1 || bucketed[0].ID != workID {
		t.Fatalf("ListWorks length=%s filter: %+v err=%v", wantBucket, bucketed, err)
	}

	exported, err := s.ExportWorks(ctx, user)
	if err != nil || len(exported) != 1 || exported[0].ID != workID {
		t.Fatalf("ExportWorks: %+v err=%v", exported, err)
	}
	if exported[0].PageCount == nil || *exported[0].PageCount != want {
		t.Fatalf("ExportWorks PageCount = %v, want %d", exported[0].PageCount, want)
	}
}

func assertEnrichmentKeepsPages(t *testing.T, s *Store, user, workID string, want int) {
	t.Helper()
	ctx := context.Background()
	enrichmentPages := want + 111
	if committed, err := s.ApplyEnrichment(ctx, queuedSnapshot(t, s, workID), &CandidateBook{PageCount: &enrichmentPages}, "", ""); !committed || err != nil {
		t.Fatalf("ApplyEnrichment committed=%v err=%v", committed, err)
	}
	got, err := s.GetWork(ctx, user, workID)
	if err != nil || got.PageCount == nil || *got.PageCount != want {
		t.Fatalf("after enrichment PageCount = %v, want locked %d (err=%v)", got.PageCount, want, err)
	}
}

func editionPageCount(t *testing.T, s *Store, edID string) *int {
	t.Helper()
	var pages *int
	if err := s.db.QueryRowContext(context.Background(), `SELECT page_count FROM editions WHERE id = ?`, edID).Scan(&pages); err != nil {
		t.Fatalf("read edition %s page_count: %v", edID, err)
	}
	return pages
}

func TestUpdateWorkCanonicalPageCount(t *testing.T) {
	t.Parallel()

	strPtr := func(v string) *string { return &v }

	t.Run("audiobook first updates non-audio edition", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		s, user := catalogFixture(t)
		w, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Audio First"})
		if err != nil {
			t.Fatal(err)
		}
		insertTestEdition(t, s, "ed-audio", w.ID, "audiobook", "", "", nil, intp(36000), 1)
		insertTestEdition(t, s, "ed-paper", w.ID, "paperback", "", "", nil, nil, 2)

		updated, err := s.UpdateWork(ctx, user, w.ID, UpdateWorkInput{PageCount: intp(280)})
		if err != nil {
			t.Fatalf("UpdateWork: %v", err)
		}
		if updated.PageCount == nil || *updated.PageCount != 280 {
			t.Fatalf("UpdateWork PageCount = %v, want 280", updated.PageCount)
		}
		if p := editionPageCount(t, s, "ed-audio"); p != nil {
			t.Fatalf("audiobook edition page_count = %v, want nil", *p)
		}
		if p := editionPageCount(t, s, "ed-paper"); p == nil || *p != 280 {
			t.Fatalf("paperback edition page_count = %v, want 280", p)
		}
		assertCanonicalPagesEverywhere(t, s, user, w.ID, 280, "short")
		assertEnrichmentKeepsPages(t, s, user, w.ID, 280)
	})

	t.Run("isbn-shadowed edition receives page edit", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		s, user := catalogFixture(t)
		w, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "ISBN Shadowed"})
		if err != nil {
			t.Fatal(err)
		}
		insertTestEdition(t, s, "ed-old", w.ID, "paperback", "", "", intp(180), nil, 1)
		insertTestEdition(t, s, "ed-isbn10", w.ID, "paperback", "0441172717", "", intp(260), nil, 2)
		insertTestEdition(t, s, "ed-isbn13", w.ID, "paperback", "0441478123", "9780441478125", intp(310), nil, 3)

		updated, err := s.UpdateWork(ctx, user, w.ID, UpdateWorkInput{PageCount: intp(520)})
		if err != nil {
			t.Fatalf("UpdateWork: %v", err)
		}
		if updated.PageCount == nil || *updated.PageCount != 520 {
			t.Fatalf("UpdateWork PageCount = %v, want 520", updated.PageCount)
		}
		if p := editionPageCount(t, s, "ed-old"); p == nil || *p != 180 {
			t.Fatalf("older ISBN-less edition mutated: %v", p)
		}
		if p := editionPageCount(t, s, "ed-isbn10"); p == nil || *p != 260 {
			t.Fatalf("isbn10 edition mutated: %v", p)
		}
		if p := editionPageCount(t, s, "ed-isbn13"); p == nil || *p != 520 {
			t.Fatalf("isbn13 edition page_count = %v, want 520", p)
		}
		assertCanonicalPagesEverywhere(t, s, user, w.ID, 520, "long")
		assertEnrichmentKeepsPages(t, s, user, w.ID, 520)
	})

	t.Run("combined isbn and page edit follows new canonical target", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		s, user := catalogFixture(t)
		w, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Combined ISBN"})
		if err != nil {
			t.Fatal(err)
		}
		insertTestEdition(t, s, "ed-oldest", w.ID, "paperback", "", "", intp(200), nil, 1)
		insertTestEdition(t, s, "ed-isbn10", w.ID, "paperback", "0441172717", "", intp(320), nil, 2)
		settle(t, s, w.ID)

		updated, err := s.UpdateWork(ctx, user, w.ID, UpdateWorkInput{
			ISBN:      strPtr("9780441478125"),
			PageCount: intp(420),
		})
		if err != nil {
			t.Fatalf("UpdateWork: %v", err)
		}
		if updated.PageCount == nil || *updated.PageCount != 420 {
			t.Fatalf("UpdateWork PageCount = %v, want 420", updated.PageCount)
		}
		if updated.EnrichmentStatus != "pending" {
			t.Fatalf("EnrichmentStatus = %q, want pending after ISBN edit", updated.EnrichmentStatus)
		}
		if p := editionPageCount(t, s, "ed-oldest"); p == nil || *p != 420 {
			t.Fatalf("newly-ISBN13 oldest edition page_count = %v, want 420", p)
		}
		if p := editionPageCount(t, s, "ed-isbn10"); p == nil || *p != 320 {
			t.Fatalf("isbn10 edition page_count = %v, want unchanged 320", p)
		}
		assertCanonicalPagesEverywhere(t, s, user, w.ID, 420, "medium")
		assertEnrichmentKeepsPages(t, s, user, w.ID, 420)
	})

	t.Run("combined format promotion shifts canonical target", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		s, user := catalogFixture(t)
		w, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Combined Format"})
		if err != nil {
			t.Fatal(err)
		}
		insertTestEdition(t, s, "ed-oldest", w.ID, "audiobook", "0441172717", "9780441172719", intp(200), intp(36000), 1)
		insertTestEdition(t, s, "ed-paper", w.ID, "paperback", "", "", intp(320), nil, 2)

		updated, err := s.UpdateWork(ctx, user, w.ID, UpdateWorkInput{
			Format:    strPtr("hardcover"),
			PageCount: intp(450),
		})
		if err != nil {
			t.Fatalf("UpdateWork: %v", err)
		}
		if updated.PageCount == nil || *updated.PageCount != 450 {
			t.Fatalf("UpdateWork PageCount = %v, want 450", updated.PageCount)
		}
		if p := editionPageCount(t, s, "ed-oldest"); p == nil || *p != 450 {
			t.Fatalf("promoted edition page_count = %v, want 450", p)
		}
		if p := editionPageCount(t, s, "ed-paper"); p == nil || *p != 320 {
			t.Fatalf("paperback edition page_count = %v, want unchanged 320", p)
		}
		assertCanonicalPagesEverywhere(t, s, user, w.ID, 450, "medium")
		assertEnrichmentKeepsPages(t, s, user, w.ID, 450)
	})

	t.Run("audio-only positive page edits fail cleanly and roll back", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name  string
			setup func(t *testing.T, s *Store, user string) string
			in    UpdateWorkInput
		}{
			{
				name: "existing audiobook only",
				setup: func(t *testing.T, s *Store, user string) string {
					w, err := s.CreateWork(context.Background(), user, CreateWorkInput{Title: "Audio Only", Owned: true, Format: "audiobook"})
					if err != nil {
						t.Fatal(err)
					}
					insertTestEdition(t, s, "ed-audio-only", w.ID, "audiobook", "", "", nil, intp(36000), 1)
					return w.ID
				},
				in: UpdateWorkInput{Title: strPtr("Renamed"), PageCount: intp(300)},
			},
			{
				name: "format changed to audiobook leaves no non-audio edition",
				setup: func(t *testing.T, s *Store, user string) string {
					w, err := s.CreateWork(context.Background(), user, CreateWorkInput{Title: "Becomes Audio", Owned: true, Format: "paperback"})
					if err != nil {
						t.Fatal(err)
					}
					insertTestEdition(t, s, "ed-paper-only", w.ID, "paperback", "", "", intp(220), nil, 1)
					return w.ID
				},
				in: UpdateWorkInput{Format: strPtr("audiobook"), PageCount: intp(300)},
			},
			{
				name: "editionless work with audiobook format",
				setup: func(t *testing.T, s *Store, user string) string {
					w, err := s.CreateWork(context.Background(), user, CreateWorkInput{Title: "Bare Audio"})
					if err != nil {
						t.Fatal(err)
					}
					return w.ID
				},
				in: UpdateWorkInput{Format: strPtr("audiobook"), PageCount: intp(300)},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				s, user := catalogFixture(t)
				workID := tc.setup(t, s, user)

				before, err := s.GetWork(ctx, user, workID)
				if err != nil {
					t.Fatal(err)
				}
				_, err = s.UpdateWork(ctx, user, workID, tc.in)
				if !errors.Is(err, ErrInvalidInput) || !strings.Contains(strings.ToLower(err.Error()), "audiobook") {
					t.Fatalf("err = %v, want ErrInvalidInput mentioning audiobook", err)
				}
				after, err := s.GetWork(ctx, user, workID)
				if err != nil {
					t.Fatal(err)
				}
				if after.Title != before.Title ||
					!reflect.DeepEqual(after.Editions, before.Editions) ||
					!reflect.DeepEqual(after.Copies, before.Copies) ||
					!reflect.DeepEqual(after.MetadataOverrides, before.MetadataOverrides) {
					t.Fatalf("state changed after rejected audio-only page edit:\nbefore=%+v\nafter=%+v", before, after)
				}
			})
		}
	})

	t.Run("non-positive page edits fail cleanly and roll back", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name  string
			setup func(t *testing.T, s *Store, user string) string
			in    UpdateWorkInput
		}{
			{
				name: "mixed editions",
				setup: func(t *testing.T, s *Store, user string) string {
					w, err := s.CreateWork(context.Background(), user, CreateWorkInput{Title: "Mixed Editions", Owned: true, Format: "paperback"})
					if err != nil {
						t.Fatal(err)
					}
					insertTestEdition(t, s, "ed-mixed-audio", w.ID, "audiobook", "", "", nil, intp(36000), 1)
					insertTestEdition(t, s, "ed-mixed-paper", w.ID, "paperback", "", "", intp(220), nil, 2)
					settle(t, s, w.ID)
					return w.ID
				},
				in: UpdateWorkInput{Title: strPtr("Renamed"), ISBN: strPtr("9780441478125")},
			},
			{
				name: "audiobook only",
				setup: func(t *testing.T, s *Store, user string) string {
					w, err := s.CreateWork(context.Background(), user, CreateWorkInput{Title: "Audio Only", Owned: true, Format: "audiobook"})
					if err != nil {
						t.Fatal(err)
					}
					insertTestEdition(t, s, "ed-audio-only", w.ID, "audiobook", "", "", nil, intp(36000), 1)
					return w.ID
				},
				in: UpdateWorkInput{Title: strPtr("Renamed")},
			},
			{
				name: "editionless",
				setup: func(t *testing.T, s *Store, user string) string {
					w, err := s.CreateWork(context.Background(), user, CreateWorkInput{Title: "Bare Work"})
					if err != nil {
						t.Fatal(err)
					}
					return w.ID
				},
				in: UpdateWorkInput{Title: strPtr("Renamed"), Format: strPtr("paperback")},
			},
		}

		for _, tc := range cases {
			for _, bad := range []struct {
				label string
				pages int
			}{
				{label: "zero", pages: 0},
				{label: "negative", pages: -12},
			} {
				t.Run(tc.name+"/"+bad.label, func(t *testing.T) {
					t.Parallel()
					ctx := context.Background()
					s, user := catalogFixture(t)
					workID := tc.setup(t, s, user)

					before, err := s.GetWork(ctx, user, workID)
					if err != nil {
						t.Fatal(err)
					}
					in := tc.in
					pages := bad.pages
					in.PageCount = &pages
					_, err = s.UpdateWork(ctx, user, workID, in)
					if !errors.Is(err, ErrInvalidInput) {
						t.Fatalf("err = %v, want ErrInvalidInput", err)
					}
					after, err := s.GetWork(ctx, user, workID)
					if err != nil {
						t.Fatal(err)
					}
					if after.Title != before.Title ||
						after.EnrichmentStatus != before.EnrichmentStatus ||
						!reflect.DeepEqual(after.PageCount, before.PageCount) ||
						!reflect.DeepEqual(after.Editions, before.Editions) ||
						!reflect.DeepEqual(after.Copies, before.Copies) ||
						!reflect.DeepEqual(after.MetadataOverrides, before.MetadataOverrides) {
						t.Fatalf("state changed after rejected page_count=%d edit:\nbefore=%+v\nafter=%+v", bad.pages, before, after)
					}
				})
			}
		}
	})
}
