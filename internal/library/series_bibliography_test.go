package library

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

type seriesBibState struct {
	status, errMsg string
	attempts       int
	nextAt         int64
	generation     int64
}

func seriesBib(t *testing.T, s *Store, seriesID string) seriesBibState {
	t.Helper()
	var st seriesBibState
	if err := s.db.QueryRow(`SELECT bibliography_status, bibliography_error,
		bibliography_attempts, bibliography_next_at, bibliography_generation FROM series WHERE id = ?`, seriesID).
		Scan(&st.status, &st.errMsg, &st.attempts, &st.nextAt, &st.generation); err != nil {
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

func assertSeriesListStatus(t *testing.T, label string, items []SeriesDetail, seriesID, want string) {
	t.Helper()
	for _, item := range items {
		if item.ID != seriesID {
			continue
		}
		if item.BibliographyStatus != want {
			t.Fatalf("%s bibliography_status = %q, want %q", label, item.BibliographyStatus, want)
		}
		return
	}
	t.Fatalf("%s missing series %s", label, seriesID)
}

func assertSeriesDetailStatus(t *testing.T, s *Store, userID, seriesID, authorID, want string) {
	t.Helper()
	ctx := context.Background()
	detail, err := s.GetSeries(ctx, userID, seriesID)
	if err != nil {
		t.Fatalf("GetSeries(%s): %v", seriesID, err)
	}
	if detail.BibliographyStatus != want {
		t.Fatalf("GetSeries bibliography_status = %q, want %q", detail.BibliographyStatus, want)
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		t.Fatalf("marshal SeriesDetail: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal SeriesDetail JSON: %v", err)
	}
	if got, ok := payload["bibliography_status"].(string); !ok || got != want {
		t.Fatalf("SeriesDetail JSON bibliography_status = %#v, want %q", payload["bibliography_status"], want)
	}
	list, err := s.ListSeries(ctx, userID)
	if err != nil {
		t.Fatalf("ListSeries: %v", err)
	}
	assertSeriesListStatus(t, "ListSeries", list, seriesID, want)
	author, err := s.GetAuthor(ctx, userID, authorID)
	if err != nil {
		t.Fatalf("GetAuthor(%s): %v", authorID, err)
	}
	assertSeriesListStatus(t, "GetAuthor series", author.Series, seriesID, want)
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
	authorID := w.Authors[0].ID
	assertSeriesDetailStatus(t, s, alice, seriesID, authorID, "pending")

	p := pendingSeriesByName(t, s, "Broken Earth")
	if len(p.Anchors) != 2 || p.Anchors[0].Title != "The Fifth Season" || *p.Anchors[0].Position != 1 ||
		len(p.Anchors[0].Authors) != 1 || p.Anchors[0].Authors[0] != "N. K. Jemisin" {
		t.Fatalf("anchors = %+v", p.Anchors)
	}
	worksBefore, membersBefore := countRows(t, s, "works"), countRows(t, s, "work_series")

	year := 2016
	ok, err := s.ApplySeriesEnrichment(ctx, p, []SeriesVolume{
		{Position: 1, Title: "The Fifth Season", CoverURL: "https://covers.example.com/1.jpg"},
		{Position: 2, Title: "The Obelisk Gate", Authors: []string{"N. K. Jemisin"}, ISBN13: "9780316229265", FirstPublishedYear: &year, CoverURL: "https://127.0.0.1/c.jpg"},
		{Position: 2.5, Title: "Novella"},
		{Position: 0, Title: "Prequel"},
		{Position: -1, Title: "Negative"},
		{Position: 3, Title: "The Stone Sky", CoverURL: "http://covers.example.com/3.jpg"},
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
	if st := seriesBib(t, s, seriesID); st.status != "ready" || st.attempts != 0 || st.nextAt != 0 || st.errMsg != "" {
		t.Fatalf("state after success = %+v", st)
	}
	assertSeriesDetailStatus(t, s, alice, seriesID, authorID, "ready")
	if countRows(t, s, "works") != worksBefore || countRows(t, s, "work_series") != membersBefore {
		t.Fatal("enrichment created works or work_series rows")
	}

	// Membership changes on a ready series leave status, generation, and cached volumes untouched;
	// explicit QueueSeriesEnrichment forces a refresh.
	if err := s.QueueSeriesEnrichment(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("queue unknown series err = %v", err)
	}
	readyState := seriesBib(t, s, seriesID)
	mustExec(t, s, `UPDATE work_series SET position = position WHERE series_id = ?`, seriesID)
	if st := seriesBib(t, s, seriesID); st != readyState {
		t.Fatalf("no-op update changed ready series: %+v, want %+v", st, readyState)
	}
	two := 2.0
	mustCreateWork(t, ctx, s, alice, CreateWorkInput{Title: "The Obelisk Gate", Authors: []string{"N. K. Jemisin"}, SeriesName: "Broken Earth", SeriesPosition: &two})
	if st := seriesBib(t, s, seriesID); st != readyState {
		t.Fatalf("adding member changed ready series: %+v, want %+v", st, readyState)
	}
	if got := seriesVolumeTitles(t, s, seriesID); len(got) != 3 || got[2] != "The Obelisk Gate" {
		t.Fatalf("volumes after adding member to ready series = %v", got)
	}
	if err := s.QueueSeriesEnrichment(ctx, seriesID); err != nil {
		t.Fatal(err)
	}
	p = pendingSeriesByName(t, s, "Broken Earth")
	if p.Generation != readyState.generation+1 {
		t.Fatalf("manual refresh generation = %d, want %d", p.Generation, readyState.generation+1)
	}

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
	assertSeriesDetailStatus(t, s, alice, seriesID, authorID, "failed")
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
	assertSeriesDetailStatus(t, s, alice, seriesID, authorID, "pending")
	stale := pendingSeriesByName(t, s, "Broken Earth")
	if err := s.QueueSeriesEnrichment(ctx, seriesID); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ApplySeriesEnrichment(ctx, stale, nil, nil); err != nil || ok {
		t.Fatalf("stale apply = %v, %v; want skipped", ok, err)
	}

	// A verified-empty result clears volumes and records empty.
	p = pendingSeriesByName(t, s, "Broken Earth")
	if ok, err := s.ApplySeriesEnrichment(ctx, p, []SeriesVolume{{Position: 1.5, Title: "Only Fractional"}}, nil); err != nil || !ok {
		t.Fatalf("apply empty = %v, %v", ok, err)
	}
	if st := seriesBib(t, s, seriesID); st.status != "empty" || st.attempts != 0 || st.nextAt != 0 || st.errMsg != "" || len(seriesVolumeTitles(t, s, seriesID)) != 0 {
		t.Fatalf("state after empty = %+v", st)
	}
	assertSeriesDetailStatus(t, s, alice, seriesID, authorID, "empty")

	// Removing a member requeues too.
	mustExec(t, s, `DELETE FROM work_series WHERE work_id = ? AND series_id = ?`, w.ID, seriesID)
	if st := seriesBib(t, s, seriesID); st.status != "pending" {
		t.Fatalf("state after member removal = %+v", st)
	}
}

func TestSeriesBibliographyNonReadyRequeues(t *testing.T) {
	t.Parallel()
	s, alice, _ := setupAuthorTestStore(t)
	ctx := context.Background()
	for _, tc := range []struct {
		status   string
		name     string
		attempts int
		nextAt   int64
		errMsg   string
	}{
		{"pending", "Pending Saga", 1, 500, "retry"},
		{"empty", "Empty Saga", 0, 0, ""},
		{"failed", "Failed Saga", 3, 99999, "hardcover: 503"},
	} {
		one, two := 1.0, 2.0
		w := mustCreateWork(t, ctx, s, alice, CreateWorkInput{
			Title: tc.name + " 1", SeriesName: tc.name, SeriesPosition: &one,
		})
		seriesID := w.Series[0].ID
		mustExec(t, s, `UPDATE series SET bibliography_status = ?, bibliography_attempts = ?,
			bibliography_next_at = ?, bibliography_error = ? WHERE id = ?`,
			tc.status, tc.attempts, tc.nextAt, tc.errMsg, seriesID)
		before := seriesBib(t, s, seriesID)

		mustCreateWork(t, ctx, s, alice, CreateWorkInput{
			Title: tc.name + " 2", SeriesName: tc.name, SeriesPosition: &two,
		})
		after := seriesBib(t, s, seriesID)
		if after.status != "pending" || after.attempts != 0 || after.nextAt != 0 || after.errMsg != "" || after.generation != before.generation+1 {
			t.Fatalf("%s series after CreateWork = %+v, before = %+v", tc.status, after, before)
		}
		if job := pendingSeriesByName(t, s, tc.name); job.ID != seriesID || job.Generation != after.generation {
			t.Fatalf("%s series pending job = %+v, want %s at gen %d", tc.status, job, seriesID, after.generation)
		}
	}
}
