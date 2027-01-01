package library

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

func setupAuthorTestStore(t *testing.T) (*Store, string, string) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	authStore := auth.NewStore(conn)
	u1, err := authStore.SetupAdmin(context.Background(), "alice@example.com", "Alice", "password123")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	u2, err := authStore.CreateUser(context.Background(), "bob@example.com", "Bob", "password123", "member")
	if err != nil {
		t.Fatalf("create member: %v", err)
	}
	coversDir := filepath.Join(dir, "covers")
	if err := os.MkdirAll(coversDir, 0o755); err != nil {
		t.Fatalf("mkdir covers: %v", err)
	}
	return NewStore(conn, coversDir), u1.ID, u2.ID
}

func TestAuthorDetailVisibilityStatsAndSeries(t *testing.T) {
	t.Parallel()
	store, u1, u2 := setupAuthorTestStore(t)
	ctx := context.Background()

	pos1, pos2 := 1.0, 2.0
	rating4, rating5 := 4.0, 5.0
	y1, y2 := 1965, 1969

	w1, err := store.CreateWork(ctx, u1, CreateWorkInput{
		Title:              "Dune",
		Authors:            []string{"Frank Herbert"},
		FirstPublishedYear: &y1,
		SeriesName:         "Dune",
		SeriesPosition:     &pos1,
		Status:             "read",
		Rating:             &rating5,
		Owned:              true,
		Format:             "hardcover",
	})
	if err != nil {
		t.Fatalf("create w1: %v", err)
	}
	w2, err := store.CreateWork(ctx, u1, CreateWorkInput{
		Title:              "Dune Messiah",
		Authors:            []string{"Frank Herbert"},
		FirstPublishedYear: &y2,
		SeriesName:         "Dune",
		SeriesPosition:     &pos2,
		Status:             "tbr",
		Rating:             &rating4,
		Owned:              false,
	})
	if err != nil {
		t.Fatalf("create w2: %v", err)
	}
	authorID := w1.Authors[0].ID

	// Private-only author for u1 must return ErrNotFound for u2.
	wPriv, err := store.CreateWork(ctx, u1, CreateWorkInput{
		Title:   "Private Journal",
		Authors: []string{"Secret Writer"},
		Status:  "tbr",
		Owned:   false,
	})
	if err != nil {
		t.Fatalf("create private work: %v", err)
	}
	privAuthorID := wPriv.Authors[0].ID

	// Enrich Frank Herbert with bio & photo.
	photoName := "author-" + authorID + ".jpg"
	if err := os.WriteFile(filepath.Join(store.coversDir, photoName), []byte("img"), 0o644); err != nil {
		t.Fatalf("write photo: %v", err)
	}
	committed, err := store.ApplyAuthorEnrichment(ctx, PendingAuthor{ID: authorID, Name: "Frank Herbert"}, &CandidateAuthor{
		OpenLibraryAuthorKey: "OL79034A",
		Bio:                  "American science-fiction author.",
		ShortDescription:     "American science-fiction author (1920–1986)",
		BirthDate:            "1920",
		DeathDate:            "1986",
		WikidataID:           "Q7934",
		WikipediaURL:         "https://en.m.wikipedia.org/wiki/Frank_Herbert",
		WebsiteURL:           "https://dunenovels.com",
	}, photoName, "")
	if err != nil || !committed {
		t.Fatalf("apply enrichment: committed=%v err=%v", committed, err)
	}

	// Re-queueing and applying empty candidate must NOT wipe populated fields.
	if err := store.QueueAuthorEnrichment(ctx, authorID); err != nil {
		t.Fatalf("queue enrichment: %v", err)
	}
	if _, err := store.ApplyAuthorEnrichment(ctx, PendingAuthor{ID: authorID}, &CandidateAuthor{}, "", ""); err != nil {
		t.Fatalf("re-apply empty enrichment: %v", err)
	}

	// ListAuthors exposes photo_url and short_description.
	list, err := store.ListAuthors(ctx, u1)
	if err != nil {
		t.Fatalf("list authors: %v", err)
	}
	var found *AuthorListItem
	for i := range list {
		if list[i].ID == authorID {
			found = &list[i]
		}
	}
	if found == nil {
		t.Fatalf("author %s not in list", authorID)
	}
	if !found.HasPhoto || found.PhotoURL != "/api/v1/authors/"+authorID+"/photo" {
		t.Fatalf("unexpected photo fields: %+v", found)
	}
	if found.ShortDescription == "" {
		t.Fatalf("expected short_description in list item")
	}

	// GetAuthor for u1 includes stats, both works, series, and preserved bio.
	detail, err := store.GetAuthor(ctx, u1, authorID)
	if err != nil {
		t.Fatalf("get author u1: %v", err)
	}
	if detail.TotalWorks != 2 || detail.OwnedWorks != 1 || detail.OwnedCopies != 1 || detail.ReadWorks != 1 {
		t.Fatalf("unexpected stats: %+v", detail)
	}
	if detail.AverageRating == nil || *detail.AverageRating != 4.5 {
		t.Fatalf("expected avg rating 4.5, got %v", detail.AverageRating)
	}
	if detail.Bio != "American science-fiction author." || detail.WikipediaURL == "" || detail.WebsiteURL == "" {
		t.Fatalf("populated fields were wiped: %+v", detail)
	}
	if len(detail.Series) != 1 || detail.Series[0].Name != "Dune" {
		t.Fatalf("expected Dune series, got %+v", detail.Series)
	}
	if len(detail.Works) != 2 || detail.Works[0].ID != w1.ID || detail.Works[1].ID != w2.ID {
		t.Fatalf("unexpected works order: %+v", detail.Works)
	}

	// u2 cannot see the author until acquiring a copy of w1.
	if _, err := store.GetAuthor(ctx, u2, authorID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other reader author: %v", err)
	}
	if _, err := store.AddCopy(ctx, u2, w1.ID, CopyInput{Format: "ebook"}); err != nil {
		t.Fatal(err)
	}
	u2Detail, err := store.GetAuthor(ctx, u2, authorID)
	if err != nil {
		t.Fatalf("get author u2: %v", err)
	}
	if u2Detail.TotalWorks != 1 || u2Detail.OwnedWorks != 1 || u2Detail.ReadWorks != 0 || u2Detail.AverageRating != nil {
		t.Fatalf("u2 privacy/stats leak: %+v", u2Detail)
	}
	if _, err := store.GetAuthor(ctx, u2, privAuthorID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for hidden author, got %v", err)
	}

	// GetAuthorPhotoPath resolves inside coversDir.
	photoPath, err := store.GetAuthorPhotoPath(ctx, u1, authorID)
	if err != nil {
		t.Fatalf("get author photo path: %v", err)
	}
	if filepath.Base(photoPath) != photoName {
		t.Fatalf("unexpected photo path %q", photoPath)
	}
}

func TestListAuthorsCallerScopedCounts(t *testing.T) {
	t.Parallel()
	store, u1, u2 := setupAuthorTestStore(t)
	ctx := context.Background()
	read := "read"

	// Bob owns the work and has read it.
	bobWork, err := store.CreateWork(ctx, u2, CreateWorkInput{
		Title:   "Shared Book",
		Authors: []string{"Shared Author"},
		Status:  "read",
		Owned:   true,
		Format:  "ebook",
	})
	if err != nil {
		t.Fatalf("bob create work: %v", err)
	}
	authorID := bobWork.Authors[0].ID

	// Alice adds the same title/author; it matches the shared catalog work, so she sees it via her TBR entry only.
	aliceWork, err := store.CreateWork(ctx, u1, CreateWorkInput{
		Title:   "Shared Book",
		Authors: []string{"Shared Author"},
		Status:  "tbr",
	})
	if err != nil {
		t.Fatalf("alice create work: %v", err)
	}
	if aliceWork.ID != bobWork.ID {
		t.Fatalf("expected alice to match shared work %s, got %s", bobWork.ID, aliceWork.ID)
	}

	listItem := func(userID string) AuthorListItem {
		t.Helper()
		list, err := store.ListAuthors(ctx, userID)
		if err != nil {
			t.Fatalf("list authors for %s: %v", userID, err)
		}
		for _, a := range list {
			if a.ID == authorID {
				return a
			}
		}
		t.Fatalf("author %s not visible to %s", authorID, userID)
		return AuthorListItem{}
	}

	if got := listItem(u1); got.TotalWorks != 1 || got.OwnedWorks != 0 || got.ReadWorks != 0 {
		t.Fatalf("alice counts leak bob's state: %+v", got)
	}

	// Alice's own copy and read status are counted for her alone.
	if _, err := store.AddCopy(ctx, u1, bobWork.ID, CopyInput{Format: "hardcover"}); err != nil {
		t.Fatalf("alice add copy: %v", err)
	}
	if _, err := store.UpsertUserState(ctx, u1, bobWork.ID, UserStateInput{Status: &read}); err != nil {
		t.Fatalf("alice mark read: %v", err)
	}
	if got := listItem(u1); got.TotalWorks != 1 || got.OwnedWorks != 1 || got.ReadWorks != 1 {
		t.Fatalf("alice counts after own state: %+v", got)
	}
	if got := listItem(u2); got.TotalWorks != 1 || got.OwnedWorks != 1 || got.ReadWorks != 1 {
		t.Fatalf("bob counts changed by alice's state: %+v", got)
	}
}

type authorEnrichRow struct {
	status   string
	err      string
	attempts int
	nextAt   int64
}

func readAuthorEnrichRow(t *testing.T, store *Store, authorID string) authorEnrichRow {
	t.Helper()
	var r authorEnrichRow
	err := store.db.QueryRowContext(context.Background(), `
		SELECT enrichment_status, enrichment_error, enrichment_attempts, enrichment_next_at
		FROM authors WHERE id = ?
	`, authorID).Scan(&r.status, &r.err, &r.attempts, &r.nextAt)
	if err != nil {
		t.Fatalf("read author enrich row %s: %v", authorID, err)
	}
	return r
}

func TestAuthorEnrichmentBackoffAndQueue(t *testing.T) {
	t.Parallel()
	store, u1, _ := setupAuthorTestStore(t)
	ctx := context.Background()

	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	advance := func(d time.Duration) { now = now.Add(d) }

	w, err := store.CreateWork(ctx, u1, CreateWorkInput{
		Title:   "Unknown Book",
		Authors: []string{"Rare Author"},
	})
	if err != nil {
		t.Fatalf("create work: %v", err)
	}
	authorID := w.Authors[0].ID

	wantBackoff := []time.Duration{15 * time.Minute, time.Hour, 6 * time.Hour, 24 * time.Hour}
	for i, wait := range wantBackoff {
		pending, err := store.ListPendingAuthorEnrichment(ctx, 10)
		if err != nil || len(pending) != 1 || pending[0].ID != authorID {
			t.Fatalf("attempt %d: expected 1 pending author, got %+v err=%v", i+1, pending, err)
		}

		enrichErr := "upstream timeout"
		wantNext := now.Add(wait).UnixMilli()
		committed, err := store.ApplyAuthorEnrichment(ctx, pending[0], nil, "", enrichErr)
		if err != nil || !committed {
			t.Fatalf("attempt %d: apply failure: committed=%v err=%v", i+1, committed, err)
		}

		got := readAuthorEnrichRow(t, store, authorID)
		if got.status != "failed" || got.err != enrichErr || got.attempts != i+1 || got.nextAt != wantNext {
			t.Fatalf("attempt %d: row=%+v, want status=failed err=%q attempts=%d nextAt=%d", i+1, got, enrichErr, i+1, wantNext)
		}

		advance(wait - time.Millisecond)
		pending, err = store.ListPendingAuthorEnrichment(ctx, 10)
		if err != nil || len(pending) != 0 {
			t.Fatalf("attempt %d: promoted early: %+v err=%v", i+1, pending, err)
		}
		if got = readAuthorEnrichRow(t, store, authorID); got.status != "failed" || got.nextAt != wantNext {
			t.Fatalf("attempt %d: early check mutated row: %+v", i+1, got)
		}

		advance(time.Millisecond)
		pending, err = store.ListPendingAuthorEnrichment(ctx, 10)
		if err != nil || len(pending) != 1 || pending[0].ID != authorID {
			t.Fatalf("attempt %d: not due at exact backoff boundary: %+v err=%v", i+1, pending, err)
		}
		if got = readAuthorEnrichRow(t, store, authorID); got.status != "pending" || got.err != "" || got.attempts != i+1 || got.nextAt != 0 {
			t.Fatalf("attempt %d: promoted row=%+v", i+1, got)
		}
	}

	// Fifth failure exhausts automatic retries and leaves no scheduled next_at.
	pending, err := store.ListPendingAuthorEnrichment(ctx, 10)
	if err != nil || len(pending) != 1 || pending[0].ID != authorID {
		t.Fatalf("fifth attempt: expected 1 pending author, got %+v err=%v", pending, err)
	}
	committed, err := store.ApplyAuthorEnrichment(ctx, pending[0], nil, "", "final failure")
	if err != nil || !committed {
		t.Fatalf("fifth attempt: committed=%v err=%v", committed, err)
	}
	got := readAuthorEnrichRow(t, store, authorID)
	if got.status != "failed" || got.err != "final failure" || got.attempts != 5 || got.nextAt != 0 {
		t.Fatalf("fifth attempt: row=%+v", got)
	}
	advance(365 * 24 * time.Hour)
	pending, err = store.ListPendingAuthorEnrichment(ctx, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("exhausted author promoted after cap: %+v err=%v", pending, err)
	}
	if got = readAuthorEnrichRow(t, store, authorID); got.status != "failed" || got.err != "final failure" || got.attempts != 5 || got.nextAt != 0 {
		t.Fatalf("exhausted author row mutated: %+v", got)
	}

	// Explicit manual requeue resets error/counters and schedules immediately.
	if err := store.QueueAuthorEnrichment(ctx, authorID); err != nil {
		t.Fatalf("requeue exhausted author: %v", err)
	}
	if got = readAuthorEnrichRow(t, store, authorID); got.status != "pending" || got.err != "" || got.attempts != 0 || got.nextAt != 0 {
		t.Fatalf("after manual requeue: row=%+v", got)
	}
	pending, err = store.ListPendingAuthorEnrichment(ctx, 10)
	if err != nil || len(pending) != 1 || pending[0].ID != authorID {
		t.Fatalf("expected immediate pending author after requeue, got %+v err=%v", pending, err)
	}

	// Fresh retry budget: a failure after manual requeue backs off 15m again.
	wantFreshNext := now.Add(wantBackoff[0]).UnixMilli()
	committed, err = store.ApplyAuthorEnrichment(ctx, pending[0], nil, "", "transient")
	if err != nil || !committed {
		t.Fatalf("fresh budget failure: committed=%v err=%v", committed, err)
	}
	if got = readAuthorEnrichRow(t, store, authorID); got.status != "failed" || got.err != "transient" || got.attempts != 1 || got.nextAt != wantFreshNext {
		t.Fatalf("fresh budget failure row=%+v, want nextAt=%d", got, wantFreshNext)
	}

	// Subsequent success clears failure state and schedule with no automatic retry.
	advance(wantBackoff[0])
	pending, err = store.ListPendingAuthorEnrichment(ctx, 10)
	if err != nil || len(pending) != 1 || pending[0].ID != authorID {
		t.Fatalf("expected due retry after fresh backoff, got %+v err=%v", pending, err)
	}
	committed, err = store.ApplyAuthorEnrichment(ctx, pending[0], &CandidateAuthor{Bio: "Recovered bio."}, "", "")
	if err != nil || !committed {
		t.Fatalf("apply recovery enrichment: committed=%v err=%v", committed, err)
	}
	if got = readAuthorEnrichRow(t, store, authorID); got.status != "complete" || got.err != "" || got.attempts != 0 || got.nextAt != 0 {
		t.Fatalf("after success: row=%+v", got)
	}
	advance(365 * 24 * time.Hour)
	pending, err = store.ListPendingAuthorEnrichment(ctx, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("completed author re-promoted: %+v err=%v", pending, err)
	}

	if err := store.QueueAuthorEnrichment(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing author, got %v", err)
	}
}

// readAuthorRow snapshots every column of an authors row for whole-row comparison.
func readAuthorRow(t *testing.T, store *Store, authorID string) map[string]any {
	t.Helper()
	rows, err := store.db.QueryContext(context.Background(), `SELECT * FROM authors WHERE id = ?`, authorID)
	if err != nil {
		t.Fatalf("query author row %s: %v", authorID, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatalf("author columns: %v", err)
	}
	if !rows.Next() {
		t.Fatalf("author %s missing: %v", authorID, rows.Err())
	}
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		t.Fatalf("scan author row %s: %v", authorID, err)
	}
	row := make(map[string]any, len(cols))
	for i, c := range cols {
		row[c] = vals[i]
	}
	return row
}

func TestApplyAuthorEnrichmentStaleAndMissing(t *testing.T) {
	t.Parallel()
	store, u1, _ := setupAuthorTestStore(t)
	ctx := context.Background()

	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	completeWork, err := store.CreateWork(ctx, u1, CreateWorkInput{Title: "Complete Book", Authors: []string{"Complete Author"}})
	if err != nil {
		t.Fatalf("create complete work: %v", err)
	}
	failedWork, err := store.CreateWork(ctx, u1, CreateWorkInput{Title: "Failed Book", Authors: []string{"Failed Author"}})
	if err != nil {
		t.Fatalf("create failed work: %v", err)
	}
	pending, err := store.ListPendingAuthorEnrichment(ctx, 10)
	if err != nil || len(pending) != 2 {
		t.Fatalf("expected 2 pending authors, got %+v err=%v", pending, err)
	}
	byID := map[string]PendingAuthor{}
	for _, p := range pending {
		byID[p.ID] = p
	}
	completeStale := byID[completeWork.Authors[0].ID]
	failedStale := byID[failedWork.Authors[0].ID]

	// Stale success snapshot against a row that a prior claim already completed.
	if committed, err := store.ApplyAuthorEnrichment(ctx, completeStale, &CandidateAuthor{Bio: "First bio."}, "", ""); err != nil || !committed {
		t.Fatalf("complete the author: committed=%v err=%v", committed, err)
	}
	completeBefore := readAuthorRow(t, store, completeStale.ID)
	now = now.Add(time.Hour)
	if committed, err := store.ApplyAuthorEnrichment(ctx, completeStale, &CandidateAuthor{Bio: "Other bio.", WikidataID: "Q1"}, "other.jpg", ""); err != nil || committed {
		t.Fatalf("stale success against complete row: committed=%v err=%v, want false nil", committed, err)
	}
	if after := readAuthorRow(t, store, completeStale.ID); !reflect.DeepEqual(after, completeBefore) {
		t.Fatalf("stale success mutated complete row:\nbefore=%v\nafter=%v", completeBefore, after)
	}

	// Stale success and failure snapshots against a row that a prior claim failed.
	if committed, err := store.ApplyAuthorEnrichment(ctx, failedStale, nil, "", "first failure"); err != nil || !committed {
		t.Fatalf("fail the author: committed=%v err=%v", committed, err)
	}
	failedBefore := readAuthorRow(t, store, failedStale.ID)
	now = now.Add(time.Hour)
	if committed, err := store.ApplyAuthorEnrichment(ctx, failedStale, &CandidateAuthor{Bio: "Late bio."}, "late.jpg", ""); err != nil || committed {
		t.Fatalf("stale success against failed row: committed=%v err=%v, want false nil", committed, err)
	}
	if committed, err := store.ApplyAuthorEnrichment(ctx, failedStale, nil, "", "stale failure"); err != nil || committed {
		t.Fatalf("stale failure against failed row: committed=%v err=%v, want false nil", committed, err)
	}
	if after := readAuthorRow(t, store, failedStale.ID); !reflect.DeepEqual(after, failedBefore) {
		t.Fatalf("stale calls mutated failed row:\nbefore=%v\nafter=%v", failedBefore, after)
	}

	// Unknown author IDs are a loud not-found error, not a silent no-op.
	if committed, err := store.ApplyAuthorEnrichment(ctx, PendingAuthor{ID: "missing-author"}, &CandidateAuthor{Bio: "x"}, "x.jpg", ""); !errors.Is(err, ErrNotFound) || committed {
		t.Fatalf("unknown author: committed=%v err=%v, want false ErrNotFound", committed, err)
	}
}
