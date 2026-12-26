package library

import (
	"context"
	"testing"
)

func TestWishlistSeriesVolumeKeepsReadyBibliography(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, user, _ := setupAuthorTestStore(t)
	p1 := 1.0
	anchor := mustCreateWork(t, ctx, s, user, CreateWorkInput{
		Title: "First Book", SeriesName: "Example Saga", SeriesPosition: &p1, Owned: true,
	})
	seriesID := anchor.Series[0].ID
	matched := mustCreateWork(t, ctx, s, user, CreateWorkInput{Title: "Third Book", ISBN: "9780547722030"})

	pending := pendingSeriesByName(t, s, "Example Saga")
	ok, err := s.ApplySeriesEnrichment(ctx, pending, []SeriesVolume{
		{Position: 2, Title: "Second Book", Authors: []string{"Example Author"}, CoverURL: "https://covers.example.com/2.jpg"},
		{Position: 3, Title: "Third Book", ISBN13: "9780547722030", OpenLibraryWorkKey: "/works/OL3W"},
	}, nil)
	if err != nil || !ok {
		t.Fatalf("apply series enrichment = %v, %v", ok, err)
	}
	// Nonzero values make accidental clearing by the membership trigger observable.
	mustExec(t, s, `UPDATE series SET bibliography_attempts = 2, bibliography_next_at = 123,
		bibliography_error = 'previous error' WHERE id = ?`, seriesID)
	snapshot := func() (state, cache string) {
		t.Helper()
		err := s.db.QueryRowContext(ctx, `
			SELECT json_array(bibliography_status, bibliography_generation, bibliography_attempts,
			                  bibliography_next_at, bibliography_error),
			       (SELECT json_group_array(json_array(position, title, authors_json, isbn10, isbn13,
			                   cover_url, first_published_year, hardcover_book_id, openlibrary_work_key)
			                   ORDER BY position) FROM series_volumes WHERE series_id = series.id)
			FROM series WHERE id = ?`, seriesID).Scan(&state, &cache)
		if err != nil {
			t.Fatal(err)
		}
		return state, cache
	}
	wantState, wantCache := snapshot()

	for _, tc := range []struct {
		position int
		matchID  string
	}{{2, ""}, {3, matched.ID}} {
		work, err := s.WishlistSeriesVolume(ctx, user, seriesID, tc.position)
		if err != nil {
			t.Fatalf("wishlist volume %d: %v", tc.position, err)
		}
		if work.Owned || work.UserStatus != "tbr" || (tc.matchID != "" && work.ID != tc.matchID) ||
			len(work.Series) != 1 || work.Series[0].ID != seriesID ||
			work.Series[0].Position == nil || *work.Series[0].Position != float64(tc.position) {
			t.Fatalf("wishlist volume %d: work = %+v", tc.position, work)
		}
		if state, cache := snapshot(); state != wantState || cache != wantCache {
			t.Fatalf("after wishlist volume %d: state = %s, want %s; cache = %s, want %s",
				tc.position, state, wantState, cache, wantCache)
		}
		jobs, err := s.ListPendingSeriesEnrichment(ctx, 10)
		if err != nil || len(jobs) != 0 {
			t.Fatalf("pending after wishlist volume %d: %v, %v", tc.position, jobs, err)
		}
	}

	p4 := 4.0
	mustCreateWork(t, ctx, s, user, CreateWorkInput{
		Title: "Fourth Book", SeriesName: "Example Saga", SeriesPosition: &p4, Owned: true,
	})
	if state, cache := snapshot(); state != wantState || cache != wantCache {
		t.Fatalf("after ordinary CreateWork: state = %s, want %s; cache = %s, want %s",
			state, wantState, cache, wantCache)
	}
	if jobs, err := s.ListPendingSeriesEnrichment(ctx, 10); err != nil || len(jobs) != 0 {
		t.Fatalf("pending after ordinary CreateWork: %v, %v", jobs, err)
	}

	if err := s.QueueSeriesEnrichment(ctx, seriesID); err != nil {
		t.Fatalf("manual queue series enrichment: %v", err)
	}
	if job := pendingSeriesByName(t, s, "Example Saga"); job.ID != seriesID || job.Generation != pending.Generation+1 {
		t.Fatalf("manual refresh queued %+v; want series %s at generation %d", job, seriesID, pending.Generation+1)
	}
}
