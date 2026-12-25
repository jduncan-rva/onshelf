package library

import (
	"context"
	"errors"
	"testing"
	"time"
)

type seriesBibState struct {
	status, errMsg, source string
	attempts               int
	nextAt, checkedAt      int64
}

func seriesBib(t *testing.T, s *Store, seriesID string) seriesBibState {
	t.Helper()
	var st seriesBibState
	if err := s.db.QueryRow(`SELECT bibliography_status, bibliography_error, bibliography_source,
		bibliography_attempts, bibliography_next_at, bibliography_checked_at FROM series WHERE id = ?`, seriesID).
		Scan(&st.status, &st.errMsg, &st.source, &st.attempts, &st.nextAt, &st.checkedAt); err != nil {
		t.Fatal(err)
	}
	return st
}

func seriesVolumeTitles(t *testing.T, s *Store, seriesID string) map[int]string {
	t.Helper()
	rows, err := s.db.Query(`SELECT position, title FROM series_volumes WHERE series_id = ?`, seriesID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[int]string{}
	for rows.Next() {
		var pos int
		var title string
		if err := rows.Scan(&pos, &title); err != nil {
			t.Fatal(err)
		}
		out[pos] = title
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func pendingSeriesByName(t *testing.T, s *Store, name string) PendingSeries {
	t.Helper()
	list, err := s.ListPendingSeriesEnrichment(context.Background(), 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("series %q not pending in %+v", name, list)
	return PendingSeries{}
}

func countRows(t *testing.T, s *Store, table string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSeriesBibliographyLifecycle(t *testing.T) {
	t.Parallel()
	s, alice, _ := setupAuthorTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	// Rows inserted without the new columns (as pre-026 series were) default to pending.
	mustExec(t, s, `INSERT INTO series (id, name, normalized_name, created_at) VALUES ('legacy', 'Legacy', 'legacy', 0)`)
	if got := seriesBib(t, s, "legacy").status; got != "pending" {
		t.Fatalf("legacy series status = %q, want pending", got)
	}

	one, three := 1.0, 3.0
	w := mustCreateWork(t, ctx, s, alice, CreateWorkInput{Title: "The Fifth Season", Authors: []string{"N. K. Jemisin"}, SeriesName: "Broken Earth", SeriesPosition: &one})
	mustCreateWork(t, ctx, s, alice, CreateWorkInput{Title: "The Stone Sky", Authors: []string{"N. K. Jemisin"}, SeriesName: "Broken Earth", SeriesPosition: &three})
	seriesID := w.Series[0].ID

	p := pendingSeriesByName(t, s, "Broken Earth")
	if len(p.Anchors) != 2 || p.Anchors[0].Title != "The Fifth Season" || *p.Anchors[0].Position != 1 ||
		len(p.Anchors[0].Authors) != 1 || p.Anchors[0].Authors[0] != "N. K. Jemisin" {
		t.Fatalf("anchors = %+v", p.Anchors)
	}
	worksBefore, membersBefore := countRows(t, s, "works"), countRows(t, s, "work_series")

	year := 2016
	ok, err := s.ApplySeriesEnrichment(ctx, p, []SeriesVolume{
		{Position: 1, Title: "The Fifth Season", Source: "hardcover", CoverURL: "https://covers.example.com/1.jpg"},
		{Position: 2, Title: "The Obelisk Gate", Authors: []string{"N. K. Jemisin"}, ISBN13: "9780316229265", FirstPublishedYear: &year, Source: "hardcover", CoverURL: "https://127.0.0.1/c.jpg"},
		{Position: 2.5, Title: "Novella", Source: "hardcover"},
		{Position: 0, Title: "Prequel", Source: "hardcover"},
		{Position: -1, Title: "Negative", Source: "hardcover"},
		{Position: 3, Title: "The Stone Sky", Source: "hardcover", CoverURL: "http://covers.example.com/3.jpg"},
	}, nil)
	if err != nil || !ok {
		t.Fatalf("apply success = %v, %v", ok, err)
	}
	if got := seriesVolumeTitles(t, s, seriesID); len(got) != 3 || got[2] != "The Obelisk Gate" {
		t.Fatalf("volumes = %v", got)
	}
	var covers int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM series_volumes WHERE series_id = ? AND cover_url IS NOT NULL`, seriesID).Scan(&covers); err != nil || covers != 1 {
		t.Fatalf("kept covers = %d, %v (want only the public https cover)", covers, err)
	}
	if st := seriesBib(t, s, seriesID); st.status != "ready" || st.source != "hardcover" || st.checkedAt != now.UnixMilli() {
		t.Fatalf("state after success = %+v", st)
	}
	if countRows(t, s, "works") != worksBefore || countRows(t, s, "work_series") != membersBefore {
		t.Fatal("enrichment created works or work_series rows")
	}

	// A membership change requeues; repeated upserts with the same position do not.
	if err := s.QueueSeriesEnrichment(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("queue unknown series err = %v", err)
	}
	mustExec(t, s, `UPDATE work_series SET position = position WHERE series_id = ?`, seriesID)
	if st := seriesBib(t, s, seriesID); st.status != "ready" {
		t.Fatalf("no-op update requeued: %+v", st)
	}
	two := 2.0
	mustCreateWork(t, ctx, s, alice, CreateWorkInput{Title: "The Obelisk Gate", Authors: []string{"N. K. Jemisin"}, SeriesName: "Broken Earth", SeriesPosition: &two})
	p = pendingSeriesByName(t, s, "Broken Earth")

	// Failures keep prior volumes and back off; due retries are promoted back to pending.
	for i, wait := range failureBackoff {
		ok, err := s.ApplySeriesEnrichment(ctx, p, nil, errors.New("hardcover: 503"))
		if err != nil || !ok {
			t.Fatalf("apply failure %d = %v, %v", i, ok, err)
		}
		st := seriesBib(t, s, seriesID)
		if st.status != "failed" || st.attempts != i+1 || st.nextAt != now.Add(wait).UnixMilli() || st.errMsg != "hardcover: 503" {
			t.Fatalf("state after failure %d = %+v", i, st)
		}
		if len(seriesVolumeTitles(t, s, seriesID)) != 3 {
			t.Fatal("failure dropped prior volumes")
		}
		list, err := s.ListPendingSeriesEnrichment(ctx, 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range list {
			if q.ID == seriesID {
				t.Fatal("failed series listed before its retry is due")
			}
		}
		now = now.Add(wait)
		p = pendingSeriesByName(t, s, "Broken Earth")
	}
	if _, err := s.ApplySeriesEnrichment(ctx, p, nil, errors.New("hardcover: 503")); err != nil {
		t.Fatal(err)
	}
	if st := seriesBib(t, s, seriesID); st.status != "failed" || st.nextAt != 0 {
		t.Fatalf("expected give-up after max attempts, got %+v", st)
	}
	now = now.Add(365 * 24 * time.Hour)
	list, err := s.ListPendingSeriesEnrichment(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range list {
		if q.ID == seriesID || q.ID == "legacy" {
			t.Fatalf("unexpected pending series listed: %+v", q)
		}
	}

	// Manual refresh resets attempts; a lookup listed before a requeue cannot overwrite it.
	if err := s.QueueSeriesEnrichment(ctx, seriesID); err != nil {
		t.Fatal(err)
	}
	if st := seriesBib(t, s, seriesID); st.status != "pending" || st.attempts != 0 {
		t.Fatalf("state after queue = %+v", st)
	}
	stale := pendingSeriesByName(t, s, "Broken Earth")
	if err := s.QueueSeriesEnrichment(ctx, seriesID); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ApplySeriesEnrichment(ctx, stale, nil, nil); err != nil || ok {
		t.Fatalf("stale apply = %v, %v; want skipped", ok, err)
	}

	// A verified-empty result clears volumes and records empty.
	p = pendingSeriesByName(t, s, "Broken Earth")
	if ok, err := s.ApplySeriesEnrichment(ctx, p, []SeriesVolume{{Position: 1.5, Title: "Only Fractional", Source: "llm"}}, nil); err != nil || !ok {
		t.Fatalf("apply empty = %v, %v", ok, err)
	}
	if st := seriesBib(t, s, seriesID); st.status != "empty" || st.source != "" || len(seriesVolumeTitles(t, s, seriesID)) != 0 {
		t.Fatalf("state after empty = %+v", st)
	}

	// Removing a member requeues too.
	mustExec(t, s, `DELETE FROM work_series WHERE work_id = ? AND series_id = ?`, w.ID, seriesID)
	if st := seriesBib(t, s, seriesID); st.status != "pending" {
		t.Fatalf("state after member removal = %+v", st)
	}
}
