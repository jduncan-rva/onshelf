package library

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/db"
)

type catalogSnapshot struct {
	work        string
	authors     string
	series      string
	workSeries  string
	editions    string
	copies      string
	userBooks   string
	readRuns    string
	worksFTS    string
	userTagsFTS string
}

func snapshotCatalog(t *testing.T, s *Store, workID string) catalogSnapshot {
	t.Helper()
	queryJSON := func(query string, args ...any) string {
		t.Helper()
		var out string
		if err := s.db.QueryRow(query, args...).Scan(&out); err != nil {
			t.Fatalf("snapshot query failed: %v\nquery: %s", err, query)
		}
		return out
	}
	return catalogSnapshot{
		work: queryJSON(`SELECT COALESCE((SELECT json_array(
			id, title, sort_title, normalized_key, description, first_published_year,
			openlibrary_work_key, hardcover_book_id, cover_path, cover_source_url,
			metadata_overrides_json, enrichment_status, enrichment_error,
			enrichment_attempts, enrichment_revisits, enrichment_next_at,
			enrichment_generation, enrichment_edition_id, genres_json,
			index_tags_json, index_tags_status, index_tags_error,
			index_tags_attempts, index_tags_next_at, index_tags_updated_at,
			created_at, updated_at
		) FROM works WHERE id = ?), 'absent')`, workID),
		authors: queryJSON(`SELECT COALESCE((SELECT json_group_array(row) FROM (
			SELECT json_array(wa.author_id, a.name, wa.role, wa.position) AS row
			FROM work_authors wa JOIN authors a ON a.id = wa.author_id
			WHERE wa.work_id = ? ORDER BY wa.position, wa.author_id
		)), '[]')`, workID),
		series: queryJSON(`SELECT COALESCE((SELECT json_group_array(row) FROM (
			SELECT json_array(id, name, normalized_name) AS row
			FROM series ORDER BY normalized_name, id
		)), '[]')`),
		workSeries: queryJSON(`SELECT COALESCE((SELECT json_group_array(row) FROM (
			SELECT json_array(series_id, position, position_label) AS row
			FROM work_series WHERE work_id = ? ORDER BY series_id
		)), '[]')`, workID),
		editions: queryJSON(`SELECT COALESCE((SELECT json_group_array(row) FROM (
			SELECT json_array(id, isbn10, isbn13, asin, format, title, publisher, published_year, page_count, duration_seconds, language, cover_path) AS row
			FROM editions WHERE work_id = ? ORDER BY created_at, id
		)), '[]')`, workID),
		copies: queryJSON(`SELECT COALESCE((SELECT json_group_array(row) FROM (
			SELECT json_array(id, edition_id, format, quantity, owner_user_id, lent_to, notes, acquired_at, source, created_at, updated_at) AS row
			FROM copies WHERE work_id = ? ORDER BY created_at, id
		)), '[]')`, workID),
		userBooks: queryJSON(`SELECT COALESCE((SELECT json_group_array(row) FROM (
			SELECT json_array(user_id, status, rating, reflection, tags_json, impression_json, impression_locked, impression_overflow_json, date_added, updated_at) AS row
			FROM user_books WHERE work_id = ? ORDER BY user_id
		)), '[]')`, workID),
		readRuns: queryJSON(`SELECT COALESCE((SELECT json_group_array(row) FROM (
			SELECT json_array(id, user_id, edition_id, format, status, started_at, finished_at, pages_read, duration_seconds, source, source_key, created_at) AS row
			FROM read_runs WHERE work_id = ? ORDER BY id
		)), '[]')`, workID),
		worksFTS: queryJSON(`SELECT COALESCE((SELECT json_group_array(row) FROM (
			SELECT json_array(work_id, title, authors, series, isbns, genres, index_tags, description) AS row
			FROM works_fts WHERE work_id = ? ORDER BY work_id
		)), '[]')`, workID),
		userTagsFTS: queryJSON(`SELECT COALESCE((SELECT json_group_array(row) FROM (
			SELECT json_array(user_id, work_id, tags) AS row
			FROM user_tags_fts WHERE work_id = ? ORDER BY user_id
		)), '[]')`, workID),
	}
}

func ftsMatchesWork(t *testing.T, s *Store, query, workID string) bool {
	t.Helper()
	var matched int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM works_fts WHERE works_fts MATCH ? AND work_id = ?`, db.FTSQuery(query), workID).Scan(&matched)
	if err != nil {
		t.Fatalf("fts query %q failed: %v", query, err)
	}
	return matched > 0
}

func mustExec(t *testing.T, s *Store, query string, args ...any) {
	t.Helper()
	if _, err := s.db.Exec(query, args...); err != nil {
		t.Fatalf("exec failed: %v\nquery: %s", err, query)
	}
}

func mustQueue(t *testing.T, ctx context.Context, s *Store, userID string, workIDs ...string) {
	t.Helper()
	for _, id := range workIDs {
		if err := s.AddToUpNext(ctx, userID, id, nil); err != nil {
			t.Fatal(err)
		}
	}
}

func mustCreateWork(t *testing.T, ctx context.Context, s *Store, userID string, in CreateWorkInput) *WorkDetail {
	t.Helper()
	w, err := s.CreateWork(ctx, userID, in)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func expectCompactedWithoutFirst(t *testing.T, got, before []rollbackQueueRow) {
	t.Helper()
	want := make([]rollbackQueueRow, len(before)-1)
	for i, row := range before[1:] {
		want[i] = rollbackQueueRow{work: row.work, position: i + 1, addedAt: row.addedAt}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("compacted queue = %+v, want %+v", got, want)
	}
}

func TestCatalogQueueRollback(t *testing.T) {
	t.Parallel()
	t.Run("matched-commit", testMatchedCommitQueueRollback)
	t.Run("delete", testDeleteWorkQueueRollback)
}

func testMatchedCommitQueueRollback(t *testing.T) {
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)

	target := mustCreateWork(t, ctx, s, alice, CreateWorkInput{
		Title:            "Rollback Wizard",
		Authors:          []string{"Ursula K. Le Guin"},
		Status:           "tbr",
		Tags:             []string{"keep-tag"},
		EnrichmentStatus: "failed",
	})
	second := mustCreateWork(t, ctx, s, alice, CreateWorkInput{Title: "Second Queued", Status: "tbr"})
	third := mustCreateWork(t, ctx, s, alice, CreateWorkInput{Title: "Third Queued", Status: "tbr"})

	// Seed prior enrichment state and older timestamps so retries visibly change them.
	mustExec(t, s, `UPDATE works SET enrichment_status = 'failed', enrichment_error = 'prior err',
		enrichment_attempts = 2, enrichment_revisits = 1, enrichment_next_at = 99999,
		enrichment_generation = 4, enrichment_edition_id = 'old-ed', updated_at = 1000
		WHERE id = ?`, target.ID)
	mustExec(t, s, `UPDATE user_books SET reflection = 'alice note', updated_at = 1000 WHERE user_id = ? AND work_id = ?`, alice, target.ID)

	revealTo(t, s, bob, target.ID)
	bobStatus, bobNote := "tbr", "bob private note"
	if _, err := s.UpsertUserState(ctx, bob, target.ID, UserStateInput{
		Status: &bobStatus, Reflection: &bobNote, Tags: []string{"bob-shelf"},
	}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, `UPDATE user_books SET updated_at = 2000 WHERE user_id = ? AND work_id = ?`, bob, target.ID)

	bobSecond := mustCreateWork(t, ctx, s, bob, CreateWorkInput{Title: "Bob Queued", Status: "tbr"})
	mustQueue(t, ctx, s, alice, target.ID, second.ID, third.ID)
	mustQueue(t, ctx, s, bob, bobSecond.ID, target.ID)

	before := snapshotCatalog(t, s, target.ID)
	aliceQueueBefore := rollbackQueue(t, s, alice)
	bobQueueBefore := rollbackQueue(t, s, bob)

	year, pages := 1968, 205
	seriesPos, rating := 1.0, 4.5
	commitInput := CreateWorkInput{
		Title:              target.Title,
		Authors:            []string{"Ursula K. Le Guin"},
		FirstPublishedYear: &year,
		SeriesName:         "Earthsea Rollback",
		SeriesPosition:     &seriesPos,
		ISBN:               "9780441172719",
		Format:             "hardcover",
		Publisher:          "Parnassus",
		PageCount:          &pages,
		Owned:              true,
		Status:             "reading",
		Rating:             &rating,
		FillMissing:        true,
	}

	failFinalQueuePosition(t, s)
	res, err := s.CommitWork(ctx, alice, commitInput)
	if err == nil || !strings.Contains(err.Error(), "injected final queue position failure") {
		t.Fatalf("expected injected failure, got result=%+v err=%v", res, err)
	}
	if res != (CommitResult{}) {
		t.Fatalf("failed CommitWork returned non-zero result: %+v", res)
	}
	if got := snapshotCatalog(t, s, target.ID); got != before {
		t.Fatalf("catalog state mutated after rollback:\ngot:  %+v\nwant: %+v", got, before)
	}
	if ftsMatchesWork(t, s, "Earthsea Rollback", target.ID) || ftsMatchesWork(t, s, "9780441172719", target.ID) {
		t.Fatal("works_fts retained rolled-back series or ISBN terms")
	}
	if got := rollbackQueue(t, s, alice); !reflect.DeepEqual(got, aliceQueueBefore) {
		t.Fatalf("alice queue after rollback = %+v, want %+v", got, aliceQueueBefore)
	}
	if got := rollbackQueue(t, s, bob); !reflect.DeepEqual(got, bobQueueBefore) {
		t.Fatalf("bob queue after rollback = %+v, want %+v", got, bobQueueBefore)
	}

	clearQueueFault(t, s)
	res, err = s.CommitWork(ctx, alice, commitInput)
	if err != nil {
		t.Fatalf("retry CommitWork failed: %v", err)
	}
	if res.Created || res.WorkID != target.ID || res.EditionID == "" || !res.EnrichmentPending {
		t.Fatalf("unexpected retry CommitResult: %+v", res)
	}
	expectCompactedWithoutFirst(t, rollbackQueue(t, s, alice), aliceQueueBefore)
	if got := rollbackQueue(t, s, bob); !reflect.DeepEqual(got, bobQueueBefore) {
		t.Fatalf("bob queue changed on alice commit: %+v, want %+v", got, bobQueueBefore)
	}
	verifyCommittedState(t, s, alice, bob, target.ID, res.EditionID)
}

func verifyCommittedState(t *testing.T, s *Store, alice, bob, workID, editionID string) {
	t.Helper()
	var year sql.NullInt64
	var enrichStatus, enrichErr, enrichEdID string
	var attempts, revisits, nextAt, gen int
	if err := s.db.QueryRow(`SELECT first_published_year, enrichment_status, enrichment_error,
		enrichment_attempts, enrichment_revisits, enrichment_next_at, enrichment_generation, enrichment_edition_id
		FROM works WHERE id = ?`, workID).
		Scan(&year, &enrichStatus, &enrichErr, &attempts, &revisits, &nextAt, &gen, &enrichEdID); err != nil {
		t.Fatal(err)
	}
	if !year.Valid || year.Int64 != 1968 || enrichStatus != "pending" || enrichErr != "" ||
		attempts != 0 || revisits != 0 || nextAt != 0 || gen != 5 || enrichEdID != editionID {
		t.Fatalf("work metadata after retry = year:%v status:%q err:%q attempts:%d revisits:%d next:%d gen:%d ed:%q",
			year, enrichStatus, enrichErr, attempts, revisits, nextAt, gen, enrichEdID)
	}

	var seriesCount, editionCount, copyCount, ftsCount int
	if err := s.db.QueryRow(`SELECT
		(SELECT COUNT(*) FROM work_series ws JOIN series se ON se.id = ws.series_id WHERE ws.work_id = ? AND se.name = 'Earthsea Rollback'),
		(SELECT COUNT(*) FROM editions WHERE work_id = ? AND id = ? AND isbn13 = '9780441172719'),
		(SELECT COUNT(*) FROM copies WHERE work_id = ? AND owner_user_id = ? AND edition_id = ?),
		(SELECT COUNT(*) FROM works_fts WHERE work_id = ?)`,
		workID, workID, editionID, workID, alice, editionID, workID).
		Scan(&seriesCount, &editionCount, &copyCount, &ftsCount); err != nil {
		t.Fatal(err)
	}
	if seriesCount != 1 || editionCount != 1 || copyCount != 1 || ftsCount != 1 {
		t.Fatalf("counts after retry = series:%d edition:%d copy:%d fts:%d, want all 1",
			seriesCount, editionCount, copyCount, ftsCount)
	}
	if !ftsMatchesWork(t, s, "Earthsea Rollback", workID) || !ftsMatchesWork(t, s, "9780441172719", workID) {
		t.Fatal("works_fts missing committed series or ISBN terms")
	}

	var aliceStatus, aliceNote, aliceTags string
	var aliceRating sql.NullFloat64
	if err := s.db.QueryRow(`SELECT status, rating, reflection, tags_json FROM user_books WHERE user_id = ? AND work_id = ?`, alice, workID).
		Scan(&aliceStatus, &aliceRating, &aliceNote, &aliceTags); err != nil {
		t.Fatal(err)
	}
	if aliceStatus != "reading" || !aliceRating.Valid || aliceRating.Float64 != 4.5 || aliceNote != "alice note" || aliceTags != `["keep-tag"]` {
		t.Fatalf("alice user_book = status:%q rating:%v note:%q tags:%s", aliceStatus, aliceRating, aliceNote, aliceTags)
	}

	var bobStatus, bobNote, bobTags string
	var bobUpdated int64
	if err := s.db.QueryRow(`SELECT status, reflection, tags_json, updated_at FROM user_books WHERE user_id = ? AND work_id = ?`, bob, workID).
		Scan(&bobStatus, &bobNote, &bobTags, &bobUpdated); err != nil {
		t.Fatal(err)
	}
	if bobStatus != "tbr" || bobNote != "bob private note" || bobTags != `["bob-shelf"]` || bobUpdated != 2000 {
		t.Fatalf("bob user_book mutated = status:%q note:%q tags:%s updated:%d", bobStatus, bobNote, bobTags, bobUpdated)
	}
}

func testDeleteWorkQueueRollback(t *testing.T) {
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)

	seriesPos := 2.0
	target := mustCreateWork(t, ctx, s, alice, CreateWorkInput{
		Title:          "Disposable Tome",
		Authors:        []string{"Robin Hobb"},
		SeriesName:     "Rollback Trilogy",
		SeriesPosition: &seriesPos,
		ISBN:           "9780553573404",
		Owned:          true,
		Status:         "tbr",
		Tags:           []string{"purge-tag"},
	})
	if _, err := s.AddReadRun(ctx, alice, target.ID, ReadRunInput{
		EditionID: target.Editions[0].ID,
		Status:    "reading",
		Source:    "storygraph",
		SourceKey: "sg-delete-target",
	}); err != nil {
		t.Fatal(err)
	}
	second := mustCreateWork(t, ctx, s, alice, CreateWorkInput{Title: "Second After Delete", Status: "tbr"})
	third := mustCreateWork(t, ctx, s, alice, CreateWorkInput{Title: "Third After Delete", Status: "tbr"})
	bobWork := mustCreateWork(t, ctx, s, bob, CreateWorkInput{Title: "Bob Separate Book", Status: "tbr", Tags: []string{"bob-only"}})

	// Persist a real cached cover file for target.
	if err := os.MkdirAll(s.coversDir, 0o755); err != nil {
		t.Fatal(err)
	}
	coverName := "target-cover.png"
	coverPath := filepath.Join(s.coversDir, coverName)
	coverBytes := []byte("original-cover-bytes-12345")
	if err := os.WriteFile(coverPath, coverBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, `UPDATE works SET cover_path = ? WHERE id = ?`, coverName, target.ID)

	mustQueue(t, ctx, s, alice, target.ID, second.ID, third.ID)
	mustQueue(t, ctx, s, bob, bobWork.ID)

	before := snapshotCatalog(t, s, target.ID)
	bobBefore := snapshotCatalog(t, s, bobWork.ID)
	for name, val := range map[string]string{
		"authors": before.authors, "workSeries": before.workSeries, "editions": before.editions,
		"copies": before.copies, "userBooks": before.userBooks, "readRuns": before.readRuns,
		"worksFTS": before.worksFTS, "userTagsFTS": before.userTagsFTS,
	} {
		if val == "[]" {
			t.Fatalf("expected populated %s before delete", name)
		}
	}
	aliceQueueBefore := rollbackQueue(t, s, alice)
	bobQueueBefore := rollbackQueue(t, s, bob)

	failFinalQueuePosition(t, s)
	err := s.DeleteWork(ctx, alice, target.ID)
	if err == nil || !strings.Contains(err.Error(), "injected final queue position failure") {
		t.Fatalf("expected injected failure, got %v", err)
	}
	if got := snapshotCatalog(t, s, target.ID); got != before {
		t.Fatalf("deleted work state mutated after rollback:\ngot:  %+v\nwant: %+v", got, before)
	}
	if !ftsMatchesWork(t, s, "Disposable Tome", target.ID) {
		t.Fatal("works_fts entry missing after rolled-back delete")
	}
	if got := rollbackQueue(t, s, alice); !reflect.DeepEqual(got, aliceQueueBefore) {
		t.Fatalf("alice queue after rollback = %+v, want %+v", got, aliceQueueBefore)
	}
	if got := rollbackQueue(t, s, bob); !reflect.DeepEqual(got, bobQueueBefore) {
		t.Fatalf("bob queue after rollback = %+v, want %+v", got, bobQueueBefore)
	}
	gotCoverPath, err := s.GetCoverPath(ctx, alice, target.ID)
	if err != nil || gotCoverPath != coverPath {
		t.Fatalf("GetCoverPath after rollback = (%q, %v), want %q", gotCoverPath, err, coverPath)
	}
	gotBytes, err := os.ReadFile(coverPath)
	if err != nil || !bytes.Equal(gotBytes, coverBytes) {
		t.Fatalf("cover file after rollback = (%q, %v), want %q", gotBytes, err, coverBytes)
	}

	clearQueueFault(t, s)
	if err := s.DeleteWork(ctx, alice, target.ID); err != nil {
		t.Fatalf("retry DeleteWork failed: %v", err)
	}
	after := snapshotCatalog(t, s, target.ID)
	wantDeleted := catalogSnapshot{
		work:        "absent",
		authors:     "[]",
		series:      before.series,
		workSeries:  "[]",
		editions:    "[]",
		copies:      "[]",
		userBooks:   "[]",
		readRuns:    "[]",
		worksFTS:    "[]",
		userTagsFTS: "[]",
	}
	if after != wantDeleted {
		t.Fatalf("state after delete retry = %+v, want %+v", after, wantDeleted)
	}
	if ftsMatchesWork(t, s, "Disposable Tome", target.ID) {
		t.Fatal("works_fts retained deleted work")
	}
	if _, err := os.Stat(coverPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cover file still present after delete: err=%v", err)
	}
	if _, err := s.GetCoverPath(ctx, alice, target.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetCoverPath after delete = %v, want ErrNotFound", err)
	}
	expectCompactedWithoutFirst(t, rollbackQueue(t, s, alice), aliceQueueBefore)
	if got := rollbackQueue(t, s, bob); !reflect.DeepEqual(got, bobQueueBefore) {
		t.Fatalf("bob queue changed after alice delete: %+v, want %+v", got, bobQueueBefore)
	}
	if got := snapshotCatalog(t, s, bobWork.ID); got != bobBefore {
		t.Fatalf("bob work changed after alice delete:\ngot:  %+v\nwant: %+v", got, bobBefore)
	}
	if err := s.DeleteWork(ctx, alice, target.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second DeleteWork after retry = %v, want ErrNotFound", err)
	}
}
