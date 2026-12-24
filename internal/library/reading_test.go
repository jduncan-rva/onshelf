package library

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestAddReadRunEditionOwnership(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)

	workA, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Work A", ISBN: "9780441172719", Status: "tbr"})
	if err != nil {
		t.Fatal(err)
	}
	workB, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Work B", ISBN: "9780441013593"})
	if err != nil {
		t.Fatal(err)
	}
	edA := workA.Editions[0].ID
	edB := workB.Editions[0].ID

	if err := store.AddToUpNext(ctx, user, workA.ID, nil); err != nil {
		t.Fatal(err)
	}

	assertUnchanged := func() {
		t.Helper()
		d, err := store.GetWork(ctx, user, workA.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(d.ReadRuns) != 0 {
			t.Fatalf("expected 0 read runs, got %+v", d.ReadRuns)
		}
		if d.UserBook.Status != "tbr" {
			t.Fatalf("status mutated to %q, want tbr", d.UserBook.Status)
		}
		if d.UpNextPosition == nil || *d.UpNextPosition != 1 {
			t.Fatalf("workA evicted from Up Next: pos=%v", d.UpNextPosition)
		}
	}

	for _, badEd := range []string{edB, "missing-edition", "  missing-edition  "} {
		run, err := store.AddReadRun(ctx, user, workA.ID, ReadRunInput{EditionID: badEd, Status: "finished"})
		if !errors.Is(err, ErrInvalidInput) || run != nil {
			t.Fatalf("AddReadRun(%q) = (%+v, %v), want ErrInvalidInput", badEd, run, err)
		}
		assertUnchanged()
	}

	// Blank/whitespace edition succeeds and stays empty.
	blankRun, err := store.AddReadRun(ctx, user, workA.ID, ReadRunInput{
		EditionID: "   ", Status: "dnf", Source: "storygraph", SourceKey: "sg-blank",
	})
	if err != nil {
		t.Fatalf("AddReadRun(blank edition): %v", err)
	}
	if blankRun.EditionID != "" {
		t.Fatalf("blank edition stored as %q, want empty", blankRun.EditionID)
	}

	// Matching edition succeeds (with whitespace trimmed), updates status, and evicts Up Next.
	validRun, err := store.AddReadRun(ctx, user, workA.ID, ReadRunInput{
		EditionID: " " + edA + " ", Status: "finished", FinishedAt: "2026-02-01",
	})
	if err != nil {
		t.Fatalf("AddReadRun(valid edition): %v", err)
	}
	if validRun.EditionID != edA {
		t.Fatalf("valid edition = %q, want %q", validRun.EditionID, edA)
	}
	d, err := store.GetWork(ctx, user, workA.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.UserBook.Status != "read" || d.UpNextPosition != nil || len(d.ReadRuns) != 2 {
		t.Fatalf("post-valid state: status=%q pos=%v runs=%+v", d.UserBook.Status, d.UpNextPosition, d.ReadRuns)
	}
}

func TestUpdateReadRunPatchSemantics(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, alice, bob := audiobookFixture(t)

	work, err := store.CreateWork(ctx, alice, CreateWorkInput{Title: "Patch Work", ISBN: "9780441172719"})
	if err != nil {
		t.Fatal(err)
	}
	edID := work.Editions[0].ID
	pages := 320
	dur := 18000
	created, err := store.AddReadRun(ctx, alice, work.ID, ReadRunInput{
		EditionID:       edID,
		Format:          "audiobook",
		Status:          "finished",
		StartedAt:       "2026-01-01",
		FinishedAt:      "2026-01-10",
		PagesRead:       &pages,
		DurationSeconds: &dur,
		Source:          "manual",
		SourceKey:       "sk-1",
	})
	if err != nil {
		t.Fatal(err)
	}

	assertMatchesStored := func(got *ReadRun) {
		t.Helper()
		d, err := store.GetWork(ctx, alice, work.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(d.ReadRuns) != 1 {
			t.Fatalf("expected 1 run, got %d", len(d.ReadRuns))
		}
		if !reflect.DeepEqual(*got, d.ReadRuns[0]) {
			t.Fatalf("returned run %+v != stored run %+v", *got, d.ReadRuns[0])
		}
	}

	// Status-only PATCH preserves edition, format, dates, metrics, source, source_key.
	got, err := store.UpdateReadRun(ctx, alice, created.ID, ReadRunPatch{Status: "dnf"})
	if err != nil {
		t.Fatal(err)
	}
	want := *created
	want.Status = "dnf"
	if !reflect.DeepEqual(*got, want) {
		t.Fatalf("status-only PATCH = %+v, want %+v", *got, want)
	}
	assertMatchesStored(got)

	// Format-only PATCH normalizes format and preserves everything else.
	got, err = store.UpdateReadRun(ctx, alice, created.ID, ReadRunPatch{Format: "Hardcover"})
	if err != nil {
		t.Fatal(err)
	}
	want.Format = "hardcover"
	if !reflect.DeepEqual(*got, want) {
		t.Fatalf("format PATCH = %+v, want %+v", *got, want)
	}
	assertMatchesStored(got)

	// Zero values persist as non-nil 0 pointers.
	zero := 0
	got, err = store.UpdateReadRun(ctx, alice, created.ID, ReadRunPatch{
		PagesRead:       OptionalInt{Set: true, Value: &zero},
		DurationSeconds: OptionalInt{Set: true, Value: &zero},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.PagesRead == nil || *got.PagesRead != 0 || got.DurationSeconds == nil || *got.DurationSeconds != 0 {
		t.Fatalf("zero PATCH lost zero values: %+v", got)
	}
	assertMatchesStored(got)

	// Empty strings clear dates; explicit Set=true, Value=nil clears metrics.
	empty := ""
	spaces := "  "
	got, err = store.UpdateReadRun(ctx, alice, created.ID, ReadRunPatch{
		StartedAt:       &empty,
		FinishedAt:      &spaces,
		PagesRead:       OptionalInt{Set: true, Value: nil},
		DurationSeconds: OptionalInt{Set: true, Value: nil},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.StartedAt != "" || got.FinishedAt != "" || got.PagesRead != nil || got.DurationSeconds != nil {
		t.Fatalf("clear PATCH did not clear fields: %+v", got)
	}
	if got.EditionID != edID || got.Status != "dnf" || got.Format != "hardcover" || got.Source != "manual" || got.SourceKey != "sk-1" {
		t.Fatalf("clear PATCH altered preserved fields: %+v", got)
	}
	assertMatchesStored(got)

	// Empty PATCH preserves everything.
	before := *got
	got, err = store.UpdateReadRun(ctx, alice, created.ID, ReadRunPatch{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*got, before) {
		t.Fatalf("empty PATCH changed run: %+v -> %+v", before, *got)
	}

	// Unauthorized edit and invalid status fail without mutating stored run.
	if _, err := store.UpdateReadRun(ctx, bob, created.ID, ReadRunPatch{Status: "reading"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob UpdateReadRun = %v, want ErrNotFound", err)
	}
	if _, err := store.UpdateReadRun(ctx, alice, created.ID, ReadRunPatch{Status: "bogus"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid status UpdateReadRun = %v, want ErrInvalidInput", err)
	}
	assertMatchesStored(&before)
}

func TestReadingQueueRollback(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"upsert-existing", "upsert-absent", "upsert-complete", "add-sync", "add-dnf", "update"} {
		t.Run(operation, func(t *testing.T) {
			ctx := context.Background()
			s, user := catalogFixture(t)
			var ids []string
			for _, title := range []string{"Target", "Second", "Third"} {
				w, err := s.CreateWork(ctx, user, CreateWorkInput{Title: title, Status: "tbr"})
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, w.ID)
				if err := s.AddToUpNext(ctx, user, w.ID, nil); err != nil {
					t.Fatal(err)
				}
			}
			var runID string
			if operation == "update" {
				run, err := s.AddReadRun(ctx, user, ids[0], ReadRunInput{Status: "reading", Source: "storygraph"})
				if err != nil {
					t.Fatal(err)
				}
				runID = run.ID
			}
			if operation == "upsert-absent" || operation == "add-sync" {
				if _, err := s.db.Exec(`DELETE FROM user_books WHERE user_id=? AND work_id=?`, user, ids[0]); err != nil {
					t.Fatal(err)
				}
			}
			// Snapshot the complete personal state and runs, including an absent user_books row.
			snapshot := func() (string, string) {
				t.Helper()
				var state, runs string
				err := s.db.QueryRow(`SELECT COALESCE((SELECT json_array(status,rating,reflection,tags_json,impression_json,impression_locked,impression_overflow_json,date_added,updated_at) FROM user_books WHERE user_id=? AND work_id=?),'absent'), COALESCE((SELECT json_group_array(json_array(id,status,format,started_at,finished_at,pages_read,duration_seconds,source,source_key,created_at)) FROM read_runs WHERE user_id=? AND work_id=?),'[]')`, user, ids[0], user, ids[0]).Scan(&state, &runs)
				if err != nil {
					t.Fatal(err)
				}
				return state, runs
			}
			state, runs := snapshot()
			queue := rollbackQueue(t, s, user)
			perform := func() error {
				switch operation {
				case "upsert-existing", "upsert-absent":
					status, note := "reading", "changed"
					_, err := s.UpsertUserState(ctx, user, ids[0], UserStateInput{Status: &status, Reflection: &note})
					return err
				case "upsert-complete":
					status := "read"
					_, err := s.UpsertUserState(ctx, user, ids[0], UserStateInput{Status: &status, LogCompletion: true})
					return err
				case "add-sync":
					_, err := s.AddReadRun(ctx, user, ids[0], ReadRunInput{Status: "finished"})
					return err
				case "add-dnf":
					_, err := s.AddReadRun(ctx, user, ids[0], ReadRunInput{Status: "dnf"})
					return err
				default:
					_, err := s.UpdateReadRun(ctx, user, runID, ReadRunPatch{Status: "finished"})
					return err
				}
			}
			failFinalQueuePosition(t, s)
			if err := perform(); err == nil || !strings.Contains(err.Error(), "injected final queue position failure") {
				t.Fatalf("expected injected failure, got %v", err)
			}
			gotState, gotRuns := snapshot()
			if gotState != state || gotRuns != runs {
				t.Fatalf("reading state changed: (%s, %s) -> (%s, %s)", state, runs, gotState, gotRuns)
			}
			if got := rollbackQueue(t, s, user); !reflect.DeepEqual(got, queue) {
				t.Fatalf("queue after rollback = %+v, want %+v", got, queue)
			}
			clearQueueFault(t, s)
			if err := perform(); err != nil {
				t.Fatal(err)
			}
			got := rollbackQueue(t, s, user)
			if len(got) != 2 || got[0].work != ids[1] || got[0].position != 1 || got[1].work != ids[2] || got[1].position != 2 {
				t.Fatalf("retry queue = %+v", got)
			}
			gotState, gotRuns = snapshot()
			switch operation {
			case "upsert-existing", "upsert-absent":
				if !strings.Contains(gotState, `"reading"`) || !strings.Contains(gotState, `"changed"`) || gotRuns != runs {
					t.Fatalf("retry state = %s, runs = %s", gotState, gotRuns)
				}
			case "add-sync", "upsert-complete":
				if !strings.Contains(gotState, `"read"`) || !strings.Contains(gotRuns, `"finished"`) {
					t.Fatalf("retry state = %s, runs = %s", gotState, gotRuns)
				}
			case "add-dnf":
				if gotState != state || !strings.Contains(gotRuns, `"dnf"`) {
					t.Fatalf("retry state = %s, runs = %s", gotState, gotRuns)
				}
			case "update":
				if gotState != state || !strings.Contains(gotRuns, `"finished"`) {
					t.Fatalf("retry state = %s, runs = %s", gotState, gotRuns)
				}
			}
		})
	}
}

func TestMarkReadLogCompletion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	s.now = func() time.Time { return time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC) }
	read, tbrStatus := "read", "tbr"
	pages := 412
	work, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Dune", ISBN: "9780441172719", Format: "hardcover", PageCount: &pages, Status: "tbr"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddToUpNext(ctx, alice, work.ID, nil); err != nil {
		t.Fatal(err)
	}
	// Bob's finished history must not satisfy Alice's completion.
	revealTo(t, s, bob, work.ID)
	if _, err := s.AddReadRun(ctx, bob, work.ID, ReadRunInput{Status: "finished", FinishedAt: "2025-01-01"}); err != nil {
		t.Fatal(err)
	}
	runs := func(user, workID string) []ReadRun {
		t.Helper()
		d, err := s.GetWork(ctx, user, workID)
		if err != nil {
			t.Fatal(err)
		}
		return d.ReadRuns
	}

	for _, in := range []UserStateInput{{LogCompletion: true}, {Status: &tbrStatus, LogCompletion: true}} {
		if _, err := s.UpsertUserState(ctx, alice, work.ID, in); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("log_completion without read: err=%v", err)
		}
	}
	for i := 0; i < 2; i++ { // retry is idempotent: no reread logged
		ub, err := s.UpsertUserState(ctx, alice, work.ID, UserStateInput{Status: &read, LogCompletion: true})
		if err != nil || ub.Status != "read" {
			t.Fatalf("mark read: %+v, %v", ub, err)
		}
	}
	d, err := s.GetWork(ctx, alice, work.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.UpNextPosition != nil || len(d.ReadRuns) != 1 {
		t.Fatalf("after completion: pos=%v runs=%+v", d.UpNextPosition, d.ReadRuns)
	}
	r := d.ReadRuns[0]
	if r.Status != "finished" || r.FinishedAt != "2026-12-21" || r.Source != "manual" || r.Format != "" || r.DurationSeconds != nil || r.PagesRead == nil || *r.PagesRead != 412 {
		t.Fatalf("completion run = %+v", r)
	}
	stats, err := s.Stats(ctx, alice, "2026")
	if err != nil {
		t.Fatal(err)
	}
	if got := stats.BooksByMonth[11]; got.Books != 1 || got.Pages != 412 {
		t.Fatalf("december stats = %+v", got)
	}

	// An existing undated finished run counts as history.
	undated, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Undated"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddReadRun(ctx, alice, undated.ID, ReadRunInput{Status: "finished", Source: "storygraph", SourceKey: "sg-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertUserState(ctx, alice, undated.ID, UserStateInput{Status: &read, LogCompletion: true}); err != nil {
		t.Fatal(err)
	}
	if got := runs(alice, undated.ID); len(got) != 1 || got[0].FinishedAt != "" {
		t.Fatalf("undated history duplicated: %+v", got)
	}

	// Omitted/false opt-in stays snapshot-only for changed and unchanged Read.
	snap, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Snapshot", Status: "tbr"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.UpsertUserState(ctx, alice, snap.ID, UserStateInput{Status: &read}); err != nil {
			t.Fatal(err)
		}
	}
	if got := runs(alice, snap.ID); len(got) != 0 {
		t.Fatalf("snapshot status invented history: %+v", got)
	}
	if got := runs(bob, work.ID); len(got) != 1 || got[0].FinishedAt != "2025-01-01" {
		t.Fatalf("bob runs changed: %+v", got)
	}
}

func TestMarkDNFLogCompletionAndReconcile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	s.now = func() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }
	dnf := "dnf"
	pages := 500
	work, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "DNF Target", PageCount: &pages, Status: "tbr"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddToUpNext(ctx, alice, work.ID, nil); err != nil {
		t.Fatal(err)
	}
	// Bob's DNF run must not satisfy Alice's DNF outcome run.
	revealTo(t, s, bob, work.ID)
	if _, err := s.AddReadRun(ctx, bob, work.ID, ReadRunInput{Status: "dnf", FinishedAt: "2025-02-01"}); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ { // retry is idempotent: one dnf run only
		ub, err := s.UpsertUserState(ctx, alice, work.ID, UserStateInput{Status: &dnf, LogCompletion: true})
		if err != nil || ub.Status != "dnf" {
			t.Fatalf("mark dnf: %+v, %v", ub, err)
		}
	}
	d, err := s.GetWork(ctx, alice, work.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.UpNextPosition != nil || len(d.ReadRuns) != 1 {
		t.Fatalf("after dnf: pos=%v runs=%+v", d.UpNextPosition, d.ReadRuns)
	}
	r := d.ReadRuns[0]
	if r.Status != "dnf" || r.FinishedAt != "2026-12-22" || r.Source != "manual" || r.Format != "" || r.PagesRead != nil || r.DurationSeconds != nil {
		t.Fatalf("dnf run = %+v", r)
	}
	stats, err := s.Stats(ctx, alice, "2026")
	if err != nil {
		t.Fatal(err)
	}
	if stats.DNFSummary.Year != 1 || stats.DNFSummary.AllTime != 1 || stats.DNFSummary.CurrentWorks != 1 {
		t.Fatalf("dnf stats = %+v", stats.DNFSummary)
	}

	// Snapshot-only DNF leaves read history empty.
	snap, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Snapshot DNF", Status: "tbr"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertUserState(ctx, alice, snap.ID, UserStateInput{Status: &dnf}); err != nil {
		t.Fatal(err)
	}
	if sd, err := s.GetWork(ctx, alice, snap.ID); err != nil || len(sd.ReadRuns) != 0 {
		t.Fatalf("snapshot dnf invented history: %+v err=%v", sd.ReadRuns, err)
	}

	// Deleting the last dnf run reconciles status dnf -> none without touching Bob.
	if err := s.DeleteReadRun(ctx, alice, r.ID); err != nil {
		t.Fatal(err)
	}
	after, err := s.GetWork(ctx, alice, work.ID)
	if err != nil || after.UserBook.Status != "none" || len(after.ReadRuns) != 0 {
		t.Fatalf("after delete dnf run: status=%q runs=%+v err=%v", after.UserBook.Status, after.ReadRuns, err)
	}
	if bd, err := s.GetWork(ctx, bob, work.ID); err != nil || len(bd.ReadRuns) != 1 {
		t.Fatalf("bob runs changed: %+v err=%v", bd.ReadRuns, err)
	}
}

func TestRemovingLastFinishedRunReconcilesRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	work, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Dune", Status: "tbr"})
	if err != nil {
		t.Fatal(err)
	}
	note := "keep me"
	if _, err := s.UpsertUserState(ctx, alice, work.ID, UserStateInput{Reflection: &note}); err != nil {
		t.Fatal(err)
	}
	revealTo(t, s, bob, work.ID)
	if _, err := s.AddReadRun(ctx, bob, work.ID, ReadRunInput{Status: "finished"}); err != nil {
		t.Fatal(err)
	}
	add := func(in ReadRunInput) string {
		t.Helper()
		r, err := s.AddReadRun(ctx, alice, work.ID, in)
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	state := func(user string) UserBook {
		t.Helper()
		d, err := s.GetWork(ctx, user, work.ID)
		if err != nil {
			t.Fatal(err)
		}
		return d.UserBook
	}
	first := add(ReadRunInput{Status: "finished", FinishedAt: "2026-01-01"})
	second := add(ReadRunInput{Status: "finished", FinishedAt: "2026-02-01"})

	if err := s.DeleteReadRun(ctx, bob, first); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user delete err=%v", err)
	}
	if err := s.DeleteReadRun(ctx, alice, first); err != nil {
		t.Fatal(err)
	}
	if got := state(alice); got.Status != "read" {
		t.Fatalf("non-last delete status = %q", got.Status)
	}
	if err := s.DeleteReadRun(ctx, alice, second); err != nil {
		t.Fatal(err)
	}
	if got := state(alice); got.Status != "none" || got.Reflection != note {
		t.Fatalf("last delete state = %+v", got)
	}
	if got := state(bob); got.Status != "read" {
		t.Fatalf("bob status = %q", got.Status)
	}

	// Editing the last finished run away from finished reconciles too.
	third := add(ReadRunInput{Status: "finished"})
	if _, err := s.UpdateReadRun(ctx, alice, third, ReadRunPatch{Status: "dnf"}); err != nil {
		t.Fatal(err)
	}
	if got := state(alice); got.Status != "none" {
		t.Fatalf("patched away status = %q", got.Status)
	}

	// Other statuses survive removal of the last finished run.
	fourth := add(ReadRunInput{Status: "finished"})
	tbr := "tbr"
	if _, err := s.UpsertUserState(ctx, alice, work.ID, UserStateInput{Status: &tbr}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteReadRun(ctx, alice, fourth); err != nil {
		t.Fatal(err)
	}
	if got := state(alice); got.Status != "tbr" {
		t.Fatalf("tbr overwritten: %q", got.Status)
	}
}

func TestUpsertUserStateExistenceCheckErrorIsNotNotFound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, user := catalogFixture(t)
	work, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Live"})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	status := "reading"
	_, err = s.upsertUserStateTx(canceled, tx, user, work.ID, UserStateInput{Status: &status})
	_ = tx.Rollback()
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrNotFound) {
		t.Fatalf("existence-check failure = %v, want wrapped context.Canceled and not ErrNotFound", err)
	}
	if _, err := s.UpsertUserState(ctx, user, "missing-work", UserStateInput{Status: &status}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing work = %v, want ErrNotFound", err)
	}
}

func TestStatusOnlyChangeCleansImpressionFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reading, dnf := "reading", "dnf"
	manual := "manual"
	base := func() Impression {
		pace := "slow"
		return Impression{Summary: "slow start", Moods: []string{"tense"}, Pace: &pace, Worked: []string{"writing"}, Dragged: []string{"pacing"}}
	}
	reason, keep := "pacing", "reread"
	seed := func(t *testing.T, s *Store, user, title, status string, imp Impression) string {
		t.Helper()
		w, err := s.CreateWork(ctx, user, CreateWorkInput{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Status: &status, Impression: &imp}); err != nil {
			t.Fatal(err)
		}
		return w.ID
	}
	assertImpression := func(t *testing.T, s *Store, user, workID string, want Impression) {
		t.Helper()
		d, err := s.GetWork(ctx, user, workID)
		if err != nil {
			t.Fatal(err)
		}
		if d.UserBook.Impression == nil || !reflect.DeepEqual(*d.UserBook.Impression, want) || !d.UserBook.ImpressionLocked {
			t.Fatalf("impression = %+v locked=%v, want %+v locked", d.UserBook.Impression, d.UserBook.ImpressionLocked, want)
		}
	}

	t.Run("leave dnf via upsert clears dnf_reason", func(t *testing.T) {
		s, user := catalogFixture(t)
		imp := base()
		imp.DNFReason = &reason
		id := seed(t, s, user, "Leave DNF", dnf, imp)
		if _, err := s.UpsertUserState(ctx, user, id, UserStateInput{Status: &reading}); err != nil {
			t.Fatal(err)
		}
		want := base()
		assertImpression(t, s, user, id, want)
	})

	t.Run("leave dnf via manual run clears dnf_reason", func(t *testing.T) {
		s, user := catalogFixture(t)
		imp := base()
		imp.DNFReason = &reason
		id := seed(t, s, user, "Finish DNF", dnf, imp)
		if _, err := s.AddReadRun(ctx, user, id, ReadRunInput{Status: "finished", Source: manual}); err != nil {
			t.Fatal(err)
		}
		want := base()
		assertImpression(t, s, user, id, want)
	})

	t.Run("enter dnf clears keep reread", func(t *testing.T) {
		s, user := catalogFixture(t)
		imp := base()
		imp.Keep = &keep
		id := seed(t, s, user, "Enter DNF", reading, imp)
		if _, err := s.UpsertUserState(ctx, user, id, UserStateInput{Status: &dnf}); err != nil {
			t.Fatal(err)
		}
		want := base()
		assertImpression(t, s, user, id, want)
	})
}
