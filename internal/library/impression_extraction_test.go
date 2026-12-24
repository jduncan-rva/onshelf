package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
)

func enableLLM(t *testing.T, s *Store, enabled bool) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO household_llm_settings (id, enabled, base_url, model_id, updated_at) VALUES (1, ?, 'http://llm.test/v1', 'm', 0)
		ON CONFLICT(id) DO UPDATE SET enabled = excluded.enabled`, enabled); err != nil {
		t.Fatal(err)
	}
}

func extractionRow(t *testing.T, s *Store, user, work string) (status, jobID string) {
	t.Helper()
	err := s.db.QueryRow(`SELECT status, job_id FROM impression_extractions WHERE user_id = ? AND work_id = ?`, user, work).Scan(&status, &jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return status, jobID
}

func onlyJob(t *testing.T, s *Store) ExtractionJob {
	t.Helper()
	jobs, err := s.ListPendingExtractions(context.Background(), 10)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("pending jobs %+v err=%v", jobs, err)
	}
	return jobs[0]
}

func TestImpressionExtractionEnqueueRules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, user := catalogFixture(t)
	w, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Secret Title", Status: "reading"})
	if err != nil {
		t.Fatal(err)
	}
	str := func(v string) *string { return &v }

	// Disabled LLM: the save succeeds and records a redacted disabled failure, not pending work.
	ub, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("loved it")})
	if err != nil || ub.ImpressionExtraction == nil || ub.ImpressionExtraction.Status != ExtractionFailed || ub.ImpressionExtraction.Error != ExtractionDisabledError {
		t.Fatalf("disabled save: %+v err=%v", ub.ImpressionExtraction, err)
	}
	if jobs, err := s.ListPendingExtractions(ctx, 10); err != nil || len(jobs) != 0 {
		t.Fatalf("disabled pending %+v err=%v", jobs, err)
	}

	enableLLM(t, s, true)
	ub, err = s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("loved the ending")})
	if err != nil || ub.ImpressionExtraction == nil || ub.ImpressionExtraction.Status != ExtractionPending {
		t.Fatalf("enqueue: %+v err=%v", ub, err)
	}
	_, queued := extractionRow(t, s, user, w.ID)
	// Unchanged reflection, status-only writes, and manual read runs never re-enqueue.
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("loved the ending"), Status: str("read")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddReadRun(ctx, user, w.ID, ReadRunInput{Status: "finished", FinishedAt: "2026-01-02"}); err != nil {
		t.Fatal(err)
	}
	if st, id := extractionRow(t, s, user, w.ID); st != ExtractionPending || id != queued {
		t.Fatalf("re-enqueued: %s job %s", st, id)
	}
	d, err := s.GetWork(ctx, user, w.ID)
	if err != nil || d.UserBook.ImpressionExtraction == nil || d.UserBook.ImpressionExtraction.Status != ExtractionPending {
		t.Fatalf("GetWork extraction: %+v err=%v", d.UserBook.ImpressionExtraction, err)
	}

	// A manual (locked) impression drops the job; later reflection edits stay unqueued.
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Impression: &Impression{Moods: []string{"sad"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("on reflection, sad")}); err != nil {
		t.Fatal(err)
	}
	if st, _ := extractionRow(t, s, user, w.ID); st != "" {
		t.Fatalf("locked impression queued %q", st)
	}

	// An import-style write with a locked legacy impression and reflection skips too.
	w2, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Imported"})
	if err != nil {
		t.Fatal(err)
	}
	imp, overflow := LegacyImpression([]string{"dark"}, "fast")
	if _, err := s.UpsertUserState(ctx, user, w2.ID, UserStateInput{Reflection: str("imported review"), Impression: imp, ImpressionOverflow: overflow}); err != nil {
		t.Fatal(err)
	}
	if st, _ := extractionRow(t, s, user, w2.ID); st != "" {
		t.Fatalf("imported locked impression queued %q", st)
	}
}

func TestImpressionExtractionPromptAndApply(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, user := catalogFixture(t)
	enableLLM(t, s, true)
	rating := 4.5
	w, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Secret Title", Description: "Secret blurb", Authors: []string{"Secret Author"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE works SET genres_json = '["Fantasy"]' WHERE id = ?`, w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddReadRun(ctx, user, w.ID, ReadRunInput{Status: "finished", Format: "audiobook", FinishedAt: "2026-01-02"}); err != nil {
		t.Fatal(err)
	}
	str := func(v string) *string { return &v }
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Rating: &rating, Reflection: str("narrator carried it")}); err != nil {
		t.Fatal(err)
	}
	job := onlyJob(t, s)
	raw, _ := json.Marshal(job.Prompt())
	for _, secret := range []string{"Secret Title", "Secret blurb", "Secret Author"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("prompt leaks %q: %s", secret, raw)
		}
	}
	if want := `{"disposition":"read","rating":4.5,"format":"audiobook","genres":["Fantasy"],"reflection":"narrator carried it"}`; string(raw) != want {
		t.Fatalf("prompt %s want %s", raw, want)
	}

	// Invalid output is rejected with a fixed message that never echoes model values.
	const sentinel = "sk-echoed-secret narrator carried it"
	if err := s.ApplyExtraction(ctx, job, &Impression{Moods: []string{sentinel}}); err != nil {
		t.Fatal(err)
	}
	d, _ := s.GetWork(ctx, user, w.ID)
	if e := d.UserBook.ImpressionExtraction; d.UserBook.Impression != nil || e.Status != ExtractionFailed || e.Error != "model returned an invalid impression" || strings.Contains(e.Error, "sk-echoed") {
		t.Fatalf("invalid applied: %+v %+v", d.UserBook.Impression, e)
	}

	// Re-extract queues a new job; a valid result applies unlocked.
	if _, err := s.RequestImpressionExtraction(ctx, user, w.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyExtraction(ctx, onlyJob(t, s), &Impression{Summary: "Great narration", Worked: []string{"narration"}}); err != nil {
		t.Fatal(err)
	}
	d, _ = s.GetWork(ctx, user, w.ID)
	if d.UserBook.Impression == nil || d.UserBook.Impression.Summary != "Great narration" || d.UserBook.ImpressionLocked || d.UserBook.ImpressionExtraction.Status != ExtractionSucceeded {
		t.Fatalf("apply: %+v locked=%v %+v", d.UserBook.Impression, d.UserBook.ImpressionLocked, d.UserBook.ImpressionExtraction)
	}
}

func TestImpressionExtractionStaleWriteGuards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, user := catalogFixture(t)
	enableLLM(t, s, true)
	w, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Guarded", Status: "read"})
	if err != nil {
		t.Fatal(err)
	}
	str := func(v string) *string { return &v }
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("first take")}); err != nil {
		t.Fatal(err)
	}
	result := &Impression{Summary: "stale"}

	// Reflection edited after the worker claimed the job: the stale result is discarded.
	stale := onlyJob(t, s)
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("second take")}); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyExtraction(ctx, stale, result); err != nil {
		t.Fatal(err)
	}
	if st, id := extractionRow(t, s, user, w.ID); st != ExtractionPending || id == stale.JobID {
		t.Fatalf("stale job recorded: %s job %s", st, id)
	}

	// Reflection cleared then restored to the same text: the job is recreated
	// with a new identity, so the slow original result cannot consume it.
	claimed := onlyJob(t, s)
	for _, text := range []string{" ", "second take"} {
		if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str(text)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ApplyExtraction(ctx, claimed, result); err != nil {
		t.Fatal(err)
	}
	if st, id := extractionRow(t, s, user, w.ID); st != ExtractionPending || id == claimed.JobID {
		t.Fatalf("recreated job consumed by stale result: %s job %s", st, id)
	}
	// Same for a manual impression edit followed by Re-extract.
	claimed = onlyJob(t, s)
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Impression: &Impression{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestImpressionExtraction(ctx, user, w.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyExtraction(ctx, claimed, result); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.GetWork(ctx, user, w.ID); d.UserBook.Impression == nil || d.UserBook.Impression.Summary == "stale" || d.UserBook.ImpressionExtraction.Status != ExtractionPending {
		t.Fatalf("re-extract consumed by stale result: %+v %+v", d.UserBook.Impression, d.UserBook.ImpressionExtraction)
	}
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str(" ")}); err != nil {
		t.Fatal(err)
	}

	// Impression locked behind the job's back (still the current job): skipped, not written.
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("third take")}); err != nil {
		t.Fatal(err)
	}
	claimed = onlyJob(t, s)
	if _, err := s.db.Exec(`UPDATE user_books SET impression_locked = 1 WHERE user_id = ?`, user); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyExtraction(ctx, claimed, result); err != nil {
		t.Fatal(err)
	}
	d, _ := s.GetWork(ctx, user, w.ID)
	if d.UserBook.Impression.Summary == "stale" || d.UserBook.ImpressionExtraction.Status != ExtractionSkipped {
		t.Fatalf("locked guard: %+v %+v", d.UserBook.Impression, d.UserBook.ImpressionExtraction)
	}

	// Re-extract clears the lock and requires a reflection.
	ub, err := s.RequestImpressionExtraction(ctx, user, w.ID)
	if err != nil || ub.ImpressionLocked || ub.ImpressionExtraction.Status != ExtractionPending {
		t.Fatalf("re-extract: %+v err=%v", ub, err)
	}
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestImpressionExtraction(ctx, user, w.ID); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("empty reflection re-extract err=%v", err)
	}
	if _, err := s.RequestImpressionExtraction(ctx, "someone-else", w.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other user re-extract err=%v", err)
	}
}

func TestImpressionExtractionBackfillIsCallerScoped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice := catalogFixture(t)
	bob, err := auth.NewStore(s.db).CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	str := func(v string) *string { return &v }
	works := map[string]string{}
	for _, title := range []string{"plain", "locked", "has-impression", "empty"} {
		w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: title, Status: "read"})
		if err != nil {
			t.Fatal(err)
		}
		works[title] = w.ID
	}
	// Saved while disabled: recorded as failed (disabled), not pending, and still eligible for backfill.
	for _, u := range []string{alice, bob.ID} {
		revealTo(t, s, u, works["plain"])
		if _, err := s.UpsertUserState(ctx, u, works["plain"], UserStateInput{Reflection: str("thoughts")}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.UpsertUserState(ctx, alice, works["locked"], UserStateInput{Reflection: str("x"), Impression: &Impression{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertUserState(ctx, alice, works["has-impression"], UserStateInput{Reflection: str("x")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE user_books SET impression_json = '{"summary":"auto","moods":[],"pace":null,"worked":[],"dragged":[],"dnf_reason":null,"keep":null}' WHERE user_id = ? AND work_id = ?`, alice, works["has-impression"]); err != nil {
		t.Fatal(err)
	}
	if n, err := s.BackfillImpressionExtractions(ctx, alice); err != nil || n != 1 {
		t.Fatalf("backfill n=%d err=%v", n, err)
	}
	if n, err := s.BackfillImpressionExtractions(ctx, alice); err != nil || n != 0 {
		t.Fatalf("repeat backfill n=%d err=%v", n, err)
	}
	if st, _ := extractionRow(t, s, alice, works["plain"]); st != ExtractionPending {
		t.Fatalf("alice plain %q", st)
	}
	if st, _ := extractionRow(t, s, bob.ID, works["plain"]); st != ExtractionFailed {
		t.Fatalf("bob touched: %q", st)
	}
}
