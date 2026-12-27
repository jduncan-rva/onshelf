package library

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestCallerCatalogVisibility(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	create := func(uid string, in CreateWorkInput) *WorkDetail {
		t.Helper()
		w, err := s.CreateWork(ctx, uid, in)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	p1, p2, p3, p9 := 1.0, 2.0, 3.0, 9.0
	owned := create(bob, CreateWorkInput{Title: "Shared", ISBN: "9780441172719", Owned: true, Status: "dnf", Authors: []string{"Common"}, SeriesName: "Saga", SeriesPosition: &p1})
	none := create(alice, CreateWorkInput{Title: "Mine", Authors: []string{"Common"}, SeriesName: "Saga", SeriesPosition: &p3})
	tracked := create(alice, CreateWorkInput{Title: "Tracked", Status: "tbr"})
	runOnly := create(alice, CreateWorkInput{Title: "Run only", Authors: []string{"Run author"}, SeriesName: "Run series"})
	if _, err := s.AddReadRun(ctx, alice, runOnly.ID, ReadRunInput{Status: "finished", FinishedAt: "2025-01-01"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM user_books WHERE user_id = ? AND work_id = ?", alice, runOnly.ID); err != nil {
		t.Fatal(err)
	}
	hidden := create(bob, CreateWorkInput{Title: "Hidden", ISBN: "9780441478125", OpenLibraryWorkKey: "/works/hidden", Status: "reading", Authors: []string{"Common", "Secret author"}, SeriesName: "Saga", SeriesPosition: &p2})
	privateSeries := create(bob, CreateWorkInput{Title: "Secret", Authors: []string{"Secret author"}, SeriesName: "Secret series"})
	create(bob, CreateWorkInput{Title: "Hidden finale", SeriesName: "Saga", SeriesPosition: &p9})

	works, total, err := s.ListWorks(ctx, alice, ListFilter{})
	if err != nil || total != 3 || len(works) != 3 {
		t.Fatalf("visible works=%+v total=%d err=%v", works, total, err)
	}
	for _, w := range []*WorkDetail{none, tracked, runOnly} {
		d, err := s.GetWork(ctx, alice, w.ID)
		if err != nil || d.ID != w.ID {
			t.Fatalf("visible detail %s: %+v %v", w.ID, d, err)
		}
	}
	for _, w := range []*WorkDetail{owned, hidden, privateSeries} {
		if _, err := s.GetWork(ctx, alice, w.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("hidden detail %s: %v", w.ID, err)
		}
	}
	for _, q := range []string{"Hidden", "9780441478125", "0441478123", "Secret author"} {
		ws, total, err := s.ListWorks(ctx, alice, ListFilter{Query: q})
		if err != nil || total != 0 || len(ws) != 0 {
			t.Fatalf("hidden search %q: %+v %d %v", q, ws, total, err)
		}
		c, err := s.CheckBook(ctx, alice, q, nil)
		if err != nil || c.Work != nil || c.MatchedBy != "none" || c.Verdict != "not_in_library" || len(c.Matches) != 0 || len(c.HouseholdActivity) != 0 {
			t.Fatalf("hidden check %q: %+v %v", q, c, err)
		}
	}
	resolver := fakeResolver{byISBN: map[string]*CandidateBook{
		"9780441013593": {Title: hidden.Title, OpenLibraryWorkKey: "/works/hidden"},
	}}
	c, err := s.CheckBook(ctx, alice, "9780441013593", resolver)
	if err != nil || c.Work != nil || c.MatchedBy != "none" || c.Verdict != "not_in_library" || c.Candidate == nil {
		t.Fatalf("hidden resolver match: %+v %v", c, err)
	}

	authors, err := s.ListAuthors(ctx, alice)
	if err != nil || len(authors) != 2 || authors[0].Name != "Common" || authors[0].TotalWorks != 1 || authors[0].OwnedWorks != 0 || authors[0].ReadWorks != 0 {
		t.Fatalf("visible authors: %+v %v", authors, err)
	}
	series, err := s.ListSeries(ctx, alice)
	if err != nil || len(series) != 2 {
		t.Fatalf("visible series: %+v %v", series, err)
	}
	saga, err := s.GetSeries(ctx, alice, owned.Series[0].ID)
	if err != nil || saga.TotalBooks != 1 || saga.OwnedBooks != 0 || saga.Entries[0].Work.ID != none.ID || !reflect.DeepEqual(saga.MissingPositions, []int{1, 2}) {
		t.Fatalf("visible saga: %+v %v", saga, err)
	}
	if _, err := s.GetSeries(ctx, alice, privateSeries.Series[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("hidden series: %v", err)
	}
	stats, err := s.Stats(ctx, alice, "2025")
	if err != nil || stats.Summary.TotalWorks != 3 || stats.Summary.TotalAuthors != 2 || stats.Summary.TotalSeries != 2 || stats.Summary.OwnedWorks != 0 || stats.Summary.ReadThisYear != 1 || stats.Summary.TBRCount != 1 {
		t.Fatalf("visible stats: %+v %v", stats, err)
	}

	c, err = s.CheckBook(ctx, alice, owned.PrimaryISBN, nil)
	if err != nil || c.Work == nil || c.Work.Owned || len(c.Work.Copies) != 0 || c.Verdict != "not_in_library" || len(c.HouseholdActivity) != 1 || !reflect.DeepEqual(c.HouseholdActivity[0].OwnedFormats, []string{"paperback"}) || c.HouseholdActivity[0].Status != "unread" || c.HouseholdActivity[0].UserID != bob {
		t.Fatalf("owned check: %+v %v", c, err)
	}
	// Attaching a default-status row must reuse the hidden catalog work.
	reused := create(alice, CreateWorkInput{Title: hidden.Title, ISBN: hidden.PrimaryISBN})
	if reused.ID != hidden.ID || reused.UserBook.Status != "none" {
		t.Fatalf("create did not reuse hidden work: %+v", reused)
	}
	c, err = s.CheckBook(ctx, alice, hidden.PrimaryISBN, nil)
	if err != nil || c.Work == nil || c.Work.ID != hidden.ID || len(c.HouseholdActivity) != 0 {
		t.Fatalf("unowned shared catalog check: %+v %v", c, err)
	}

	// The audiobook import path also matches across user libraries.
	if err := s.UpsertAudiobookRun(ctx, alice, AudiobookRunInput{Title: privateSeries.Title, Author: "Secret author", SourceKey: "import", Status: "finished"}); err != nil {
		t.Fatal(err)
	}
	d, err := s.GetWork(ctx, alice, privateSeries.ID)
	if err != nil || len(d.ReadRuns) != 1 {
		t.Fatalf("import did not reuse hidden work: %+v %v", d, err)
	}
}

type recordingResolver struct {
	calls, searches int
	cand            *CandidateBook
	err             error
	found           []CandidateBook
	searchErr       error
}

func (r *recordingResolver) Search(context.Context, string) ([]CandidateBook, error) {
	r.searches++
	return r.found, r.searchErr
}

func (r *recordingResolver) LookupISBN(context.Context, string) (*CandidateBook, error) {
	r.calls++
	return r.cand, r.err
}

func (r *recordingResolver) LookupASIN(context.Context, string) (*CandidateBook, error) {
	return r.cand, r.err
}

func TestCheckBookPaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	mine, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Dune", ISBN: "9780441172719", Owned: true, Authors: []string{"Frank Herbert"}})
	if err != nil {
		t.Fatal(err)
	}
	hidden, err := s.CreateWork(ctx, bob, CreateWorkInput{Title: "Hidden", ISBN: "9780441478125", Status: "reading"})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.CheckBook(ctx, alice, "   ", nil); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("empty query: %v", err)
	}

	r := &recordingResolver{}
	c, err := s.CheckBook(ctx, alice, mine.PrimaryISBN, r)
	if err != nil || r.calls != 0 || c.Work == nil || c.Work.ID != mine.ID || c.Verdict != "owned_unread" {
		t.Fatalf("local visible: calls=%d %+v %v", r.calls, c, err)
	}

	r = &recordingResolver{}
	c, err = s.CheckBook(ctx, alice, hidden.PrimaryISBN, r)
	if err != nil || r.calls != 1 || c.Work != nil || c.MatchedBy != "none" {
		t.Fatalf("invisible local: calls=%d %+v %v", r.calls, c, err)
	}

	r = &recordingResolver{err: errors.New("upstream down")}
	c, err = s.CheckBook(ctx, alice, "9780441013593", r)
	if err != nil || c.LookupError != "upstream down" || c.Work != nil || c.Candidate != nil {
		t.Fatalf("resolver error: %+v %v", c, err)
	}

	// Candidate carries a different edition's ISBN; it matches via the work key.
	if _, err := s.db.ExecContext(ctx, "UPDATE works SET openlibrary_work_key = '/works/dune' WHERE id = ?", mine.ID); err != nil {
		t.Fatal(err)
	}
	r = &recordingResolver{cand: &CandidateBook{Title: "Dune", OpenLibraryWorkKey: "/works/dune"}}
	c, err = s.CheckBook(ctx, alice, "9780441013593", r)
	if err != nil || c.Candidate == nil || c.Work == nil || c.Work.ID != mine.ID || c.MatchedBy != "work_openlibrary_work_key" {
		t.Fatalf("candidate fallback: %+v %v", c, err)
	}

	c, err = s.CheckBook(ctx, alice, "Dune", nil)
	if err != nil || len(c.Matches) != 1 || c.MatchedBy != "search" || c.Work == nil || c.Work.ID != mine.ID {
		t.Fatalf("text search: %+v %v", c, err)
	}
}

func TestMissingSeriesPositionsBounded(t *testing.T) {
	t.Parallel()
	pos := func(v float64) *float64 { return &v }
	entries := func(vals ...float64) []SeriesEntry {
		out := make([]SeriesEntry, len(vals))
		for i, v := range vals {
			out[i] = SeriesEntry{Position: pos(v)}
		}
		return out
	}

	if got := missingSeriesPositions(entries(1, 3, 1e9)); !reflect.DeepEqual(got, []int{2}) {
		t.Fatalf("missing {1, 3, 1e9} = %v, want [2]", got)
	}
	if got := missingSeriesPositions(entries(1, 2.5, 3)); !reflect.DeepEqual(got, []int{2}) {
		t.Fatalf("missing {1, 2.5, 3} = %v, want [2]", got)
	}
	if got := missingSeriesPositions(entries(1, maxGapPosition+1, 3)); !reflect.DeepEqual(got, []int{2}) {
		t.Fatalf("missing {1, %d, 3} = %v, want [2]", maxGapPosition+1, got)
	}
	if got := missingSeriesPositions(entries(1, maxGapPosition)); len(got) != maxGapPosition-2 {
		t.Fatalf("len(missing {1, %d}) = %d, want %d", maxGapPosition, len(got), maxGapPosition-2)
	}
}

func TestReaderOwnedCopyBoundaries(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, alice, bob := audiobookFixture(t)
	work, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Owned by Alice", ISBN: "9780441172719", Owned: true, Format: "hardcover"})
	if err != nil {
		t.Fatal(err)
	}
	copyID := work.Copies[0].ID
	if _, err := s.UpdateCopy(ctx, bob, copyID, CopyUpdate{Quantity: 9}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unauthorized update: %v", err)
	}
	if err := s.DeleteCopy(ctx, bob, copyID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unauthorized delete: %v", err)
	}
	if err := s.DeleteWork(ctx, bob, work.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unauthorized work deletion: %v", err)
	}
	for _, query := range []string{work.PrimaryISBN, work.Title} {
		check, err := s.CheckBook(ctx, bob, query, nil)
		if err != nil || check.Work == nil || check.Work.ID != work.ID || check.Verdict != "not_in_library" ||
			len(check.Work.Copies) != 0 || len(check.HouseholdActivity) != 1 ||
			check.HouseholdActivity[0].UserID != alice || !reflect.DeepEqual(check.HouseholdActivity[0].OwnedFormats, []string{"hardcover"}) {
			t.Fatalf("family check %q: %+v %v", query, check, err)
		}
	}
	acquired, err := s.CreateWork(ctx, bob, CreateWorkInput{Title: work.Title, ISBN: work.PrimaryISBN, Owned: true, Format: "paperback"})
	if err != nil || acquired.ID != work.ID || acquired.OwnedCopies != 1 {
		t.Fatalf("acquisition %+v %v", acquired, err)
	}
	if err := s.DeleteWork(ctx, alice, work.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetWork(ctx, alice, work.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted work remains visible: %v", err)
	}
	detail, err := s.GetWork(ctx, bob, work.ID)
	if err != nil || detail.OwnedCopies != 1 || !reflect.DeepEqual(detail.OwnedFormats, []string{"paperback"}) {
		t.Fatalf("other owner %+v %v", detail, err)
	}
	if err := s.DeleteWork(ctx, bob, work.ID); err != nil {
		t.Fatal(err)
	}
	if n := countQuery(t, s, "SELECT COUNT(*) FROM works WHERE id=?", work.ID); n != 0 {
		t.Fatalf("unreferenced catalog work remains: %d", n)
	}
	if n := countQuery(t, s, "SELECT COUNT(*) FROM works_fts WHERE work_id=?", work.ID); n != 0 {
		t.Fatalf("unreferenced FTS remains: %d", n)
	}
}

func TestLegacyOwnerlessCopyDoesNotConferOwnership(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, alice, bob := audiobookFixture(t)
	work, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Legacy", ISBN: "9780441172719", Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	// Legacy rows are ownerless and carry no acquisition state.
	if _, err := s.db.ExecContext(ctx, `UPDATE copies SET owner_user_id=NULL WHERE work_id=?`, work.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM user_books WHERE work_id=?`, work.ID); err != nil {
		t.Fatal(err)
	}
	for _, uid := range []string{alice, bob} {
		owned, total, err := s.ListWorks(ctx, uid, ListFilter{Ownership: "owned"})
		if err != nil || total != 0 || len(owned) != 0 {
			t.Fatalf("legacy ownership %s %+v %d %v", uid, owned, total, err)
		}
		check, err := s.CheckBook(ctx, uid, work.PrimaryISBN, nil)
		if err != nil || check.Verdict != "not_in_library" || len(check.HouseholdActivity) != 0 {
			t.Fatalf("legacy check %+v %v", check, err)
		}
	}
}

func TestDeleteWorkQueueCompaction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, alice, bob := audiobookFixture(t)
	create := func(user, title string) string {
		t.Helper()
		w, err := s.CreateWork(ctx, user, CreateWorkInput{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		return w.ID
	}
	queued, second, third := create(alice, "Queued"), create(alice, "Second"), create(alice, "Third")
	unqueued := create(alice, "Unqueued")
	bobQueued := create(bob, "Bob queued")
	for _, id := range []string{queued, second, third} {
		if err := s.AddToUpNext(ctx, alice, id, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddToUpNext(ctx, bob, bobQueued, nil); err != nil {
		t.Fatal(err)
	}
	// Pre-existing gap for alice: positions 1, 5, 7.
	if _, err := s.db.ExecContext(ctx, `UPDATE user_up_next SET position = CASE work_id WHEN ? THEN 5 WHEN ? THEN 7 ELSE position END WHERE user_id = ?`, second, third, alice); err != nil {
		t.Fatal(err)
	}
	before := rollbackQueue(t, s, alice)

	if err := s.DeleteWork(ctx, alice, unqueued); err != nil {
		t.Fatal(err)
	}
	if after := rollbackQueue(t, s, alice); !reflect.DeepEqual(after, before) {
		t.Fatalf("unqueued delete changed queue: before=%+v after=%+v", before, after)
	}

	if err := s.DeleteWork(ctx, alice, queued); err != nil {
		t.Fatal(err)
	}
	got := rollbackQueue(t, s, alice)
	if len(got) != 2 || got[0].work != second || got[0].position != 1 || got[1].work != third || got[1].position != 2 {
		t.Fatalf("queued delete did not compact alice's queue: %+v", got)
	}
	bobRows := rollbackQueue(t, s, bob)
	if len(bobRows) != 1 || bobRows[0].work != bobQueued || bobRows[0].position != 1 {
		t.Fatalf("other user's queue changed: %+v", bobRows)
	}
}
