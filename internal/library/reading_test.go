package library

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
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

	// Whitespace-only status and format preserve existing values (never writing "unknown").
	got, err = store.UpdateReadRun(ctx, alice, created.ID, ReadRunPatch{Status: " \t ", Format: "   "})
	if err != nil {
		t.Fatalf("whitespace-only PATCH failed: %v", err)
	}
	if !reflect.DeepEqual(*got, before) {
		t.Fatalf("whitespace-only PATCH changed run: %+v -> %+v", before, *got)
	}
	assertMatchesStored(got)

	// Padded valid status and format trim and apply cleanly.
	got, err = store.UpdateReadRun(ctx, alice, created.ID, ReadRunPatch{Status: " reading ", Format: " Audiobook "})
	if err != nil {
		t.Fatalf("padded valid PATCH failed: %v", err)
	}
	want = before
	want.Status = "reading"
	want.Format = "audiobook"
	if !reflect.DeepEqual(*got, want) {
		t.Fatalf("padded valid PATCH = %+v, want %+v", *got, want)
	}
	assertMatchesStored(got)
	before = *got

	// Unauthorized edit and invalid (including padded invalid) status fail without mutating stored run.
	if _, err := store.UpdateReadRun(ctx, bob, created.ID, ReadRunPatch{Status: "reading"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob UpdateReadRun = %v, want ErrNotFound", err)
	}
	for _, badStatus := range []string{"bogus", " bogus "} {
		if _, err := store.UpdateReadRun(ctx, alice, created.ID, ReadRunPatch{Status: badStatus}); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("invalid status %q UpdateReadRun = %v, want ErrInvalidInput", badStatus, err)
		}
	}
	assertMatchesStored(&before)
}

func TestAddReadRunAttachability(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)

	assertNoBobState := func(t *testing.T, workID string) {
		t.Helper()
		var runs, states int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM read_runs WHERE user_id = ? AND work_id = ?`, bob, workID).Scan(&runs); err != nil {
			t.Fatal(err)
		}
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM user_books WHERE user_id = ? AND work_id = ?`, bob, workID).Scan(&states); err != nil {
			t.Fatal(err)
		}
		if runs != 0 || states != 0 {
			t.Fatalf("bob state persisted for %s: runs=%d user_books=%d", workID, runs, states)
		}
	}

	privateWork, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Alice Private"})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name   string
		workID string
	}{
		{"missing work", "missing-work"},
		{"private work", privateWork.ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if run, err := s.AddReadRun(ctx, bob, tc.workID, ReadRunInput{Status: "finished", Source: "manual"}); !errors.Is(err, ErrNotFound) || run != nil {
				t.Fatalf("AddReadRun = (%+v, %v), want (nil, ErrNotFound)", run, err)
			}
			r, err := s.newReadRun(bob, tc.workID, ReadRunInput{Status: "finished", Source: "manual"})
			if err != nil {
				t.Fatal(err)
			}
			// insertReadRun itself must enforce attachability inside its transaction.
			if err := s.insertReadRun(ctx, r); !errors.Is(err, ErrNotFound) {
				t.Fatalf("insertReadRun = %v, want ErrNotFound", err)
			}
			assertNoBobState(t, tc.workID)
		})
	}

	newSharedWork := func(t *testing.T, title string) (*WorkDetail, string) {
		t.Helper()
		w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: title, Format: "hardcover", Owned: true, Status: "tbr"})
		if err != nil {
			t.Fatal(err)
		}
		if len(w.Copies) != 1 {
			t.Fatalf("expected 1 copy for %s, got %d", title, len(w.Copies))
		}
		return w, w.Copies[0].ID
	}
	removeWork := func(removal, workID, copyID string) error {
		switch removal {
		case "delete-work":
			return s.DeleteWork(ctx, alice, workID)
		case "delete-copy":
			return s.DeleteCopy(ctx, alice, copyID)
		case "leave-tbr":
			_, err := s.LeaveTBR(ctx, alice, workID, []ConfirmedCopy{{ID: copyID, Format: "hardcover", Quantity: 1}})
			return err
		default:
			t.Fatalf("unknown removal %q", removal)
			return nil
		}
	}

	for _, removal := range []string{"delete-work", "delete-copy", "leave-tbr"} {
		t.Run("concurrent "+removal, func(t *testing.T) {
			w, copyID := newSharedWork(t, "Shared "+removal)

			var wg sync.WaitGroup
			var aliceErr, bobErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				aliceErr = removeWork(removal, w.ID, copyID)
			}()
			go func() {
				defer wg.Done()
				_, bobErr = s.AddReadRun(ctx, bob, w.ID, ReadRunInput{Status: "finished", Source: "manual"})
			}()
			wg.Wait()

			if aliceErr != nil {
				t.Fatalf("alice %s failed: %v", removal, aliceErr)
			}
			if bobErr != nil {
				if !errors.Is(bobErr, ErrNotFound) {
					t.Fatalf("bob AddReadRun during %s = %v, want nil or ErrNotFound", removal, bobErr)
				}
				assertNoBobState(t, w.ID)
				return
			}
			var runs int
			if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM read_runs WHERE user_id = ? AND work_id = ?`, bob, w.ID).Scan(&runs); err != nil {
				t.Fatal(err)
			}
			if runs != 1 {
				t.Fatalf("bob AddReadRun succeeded but found %d runs", runs)
			}
		})
	}

	// Sequential post-removal checks guarantee ErrNotFound when work is gone or private.
	for _, removal := range []string{"delete-work", "delete-copy", "leave-tbr"} {
		t.Run("after "+removal, func(t *testing.T) {
			w, copyID := newSharedWork(t, "Removed "+removal)
			if err := removeWork(removal, w.ID, copyID); err != nil {
				t.Fatalf("alice %s failed: %v", removal, err)
			}
			if run, err := s.AddReadRun(ctx, bob, w.ID, ReadRunInput{Status: "finished", Source: "manual"}); !errors.Is(err, ErrNotFound) || run != nil {
				t.Fatalf("bob AddReadRun after %s = (%+v, %v), want (nil, ErrNotFound)", removal, run, err)
			}
			assertNoBobState(t, w.ID)
		})
	}
}

func TestUpsertUserStateNormalizesTags(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, user := catalogFixture(t)

	work, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Tag Work"})
	if err != nil {
		t.Fatal(err)
	}

	assertTagsMatch := func(got *UserBook, want []string, wantJSON string) {
		t.Helper()
		if !reflect.DeepEqual(got.Tags, want) {
			t.Fatalf("returned tags = %#v, want %#v", got.Tags, want)
		}
		var raw string
		if err := s.db.QueryRowContext(ctx, `SELECT tags_json FROM user_books WHERE user_id = ? AND work_id = ?`, user, work.ID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if raw != wantJSON {
			t.Fatalf("committed tags_json = %q, want %q", raw, wantJSON)
		}
		detail, err := s.GetWork(ctx, user, work.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(detail.UserBook.Tags, want) {
			t.Fatalf("GetWork tags = %#v, want %#v", detail.UserBook.Tags, want)
		}
	}

	got, err := s.UpsertUserState(ctx, user, work.ID, UserStateInput{
		Tags: []string{"  Sci-Fi ", "sci-fi", "", "   ", "Favorite", "favorite"},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertTagsMatch(got, []string{"Sci-Fi", "Favorite"}, `["Sci-Fi","Favorite"]`)

	// Blank-only slice normalizes to non-nil empty slice matching "[]".
	got, err = s.UpsertUserState(ctx, user, work.ID, UserStateInput{
		Tags: []string{"   ", ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertTagsMatch(got, []string{}, `[]`)

	// Pre-existing unnormalized tags_json is also normalized on status-only upsert.
	if _, err := s.db.ExecContext(ctx, `UPDATE user_books SET tags_json = ? WHERE user_id = ? AND work_id = ?`, `["  Legacy ", "legacy", ""]`, user, work.ID); err != nil {
		t.Fatal(err)
	}
	reading := "reading"
	got, err = s.UpsertUserState(ctx, user, work.ID, UserStateInput{Status: &reading})
	if err != nil {
		t.Fatal(err)
	}
	assertTagsMatch(got, []string{"Legacy"}, `["Legacy"]`)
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

	// Read-run reconciliation changes status through the same trigger path; a
	// stale dnf_reason must not survive leaving dnf.
	seedDNFRun := func(t *testing.T, s *Store, user string) (string, string) {
		t.Helper()
		imp := base()
		imp.DNFReason = &reason
		id := seed(t, s, user, "DNF Run", dnf, imp)
		run, err := s.AddReadRun(ctx, user, id, ReadRunInput{Status: "dnf", Source: manual})
		if err != nil {
			t.Fatal(err)
		}
		return id, run.ID
	}
	assertLeftDNFCleared := func(t *testing.T, s *Store, user, id string) {
		t.Helper()
		d, err := s.GetWork(ctx, user, id)
		if err != nil {
			t.Fatal(err)
		}
		if d.UserBook.Status == dnf {
			t.Fatalf("status = %q, want left dnf", d.UserBook.Status)
		}
		assertImpression(t, s, user, id, base())
		rating := 4.0
		if _, err := s.UpsertUserState(ctx, user, id, UserStateInput{Rating: &rating}); err != nil {
			t.Fatalf("rating-only upsert after leaving dnf: %v", err)
		}
	}

	t.Run("update dnf run off dnf clears dnf_reason", func(t *testing.T) {
		s, user := catalogFixture(t)
		id, runID := seedDNFRun(t, s, user)
		if _, err := s.UpdateReadRun(ctx, user, runID, ReadRunPatch{Status: "finished"}); err != nil {
			t.Fatal(err)
		}
		assertLeftDNFCleared(t, s, user, id)
	})

	t.Run("delete dnf run clears dnf_reason", func(t *testing.T) {
		s, user := catalogFixture(t)
		id, runID := seedDNFRun(t, s, user)
		if err := s.DeleteReadRun(ctx, user, runID); err != nil {
			t.Fatal(err)
		}
		assertLeftDNFCleared(t, s, user, id)
	})
}

func TestUserBookDetailAndEditParity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, user := catalogFixture(t)

	// The owned print copy keeps the work visible once the user_books row is removed.
	work, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Parity Work", Owned: true, Format: "print"})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, `DELETE FROM user_books WHERE user_id = ? AND work_id = ?`, user, work.ID)

	// Absent row: detail returns unset defaults; edit creates the row with today's DateAdded.
	d, err := s.GetWork(ctx, user, work.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.UserBook.Status != "none" || d.UserBook.DateAdded != "" || !reflect.DeepEqual(d.UserBook.Tags, []string{}) || d.UserBook.Rating != nil {
		t.Fatalf("absent-row detail = %+v, want unset defaults", d.UserBook)
	}

	first := "first thoughts"
	edited, err := s.UpsertUserState(ctx, user, work.ID, UserStateInput{Reflection: &first})
	if err != nil {
		t.Fatal(err)
	}
	if edited.Status != "none" || edited.DateAdded == "" || edited.Rating != nil || !reflect.DeepEqual(edited.Tags, []string{}) || edited.Reflection != first {
		t.Fatalf("absent-row edit = %+v, want none status, today's DateAdded, nil rating, empty tags", edited)
	}
	assertDetailMatches := func(want *UserBook, label string) {
		t.Helper()
		d, err := s.GetWork(ctx, user, work.ID)
		if err != nil {
			t.Fatal(err)
		}
		got := d.UserBook
		if got.Status != want.Status || got.DateAdded != want.DateAdded || got.Reflection != want.Reflection ||
			!reflect.DeepEqual(got.Tags, want.Tags) || !reflect.DeepEqual(got.Rating, want.Rating) ||
			got.UpdatedAt != want.UpdatedAt {
			t.Fatalf("%s: detail = %+v, edit returned %+v", label, got, want)
		}
	}
	assertDetailMatches(edited, "after absent-row edit")

	// Non-null rating survives an untouched-field edit, then clears on request.
	rating := 4.5
	edited, err = s.UpsertUserState(ctx, user, work.ID, UserStateInput{Rating: &rating})
	if err != nil {
		t.Fatal(err)
	}
	assertDetailMatches(edited, "after rating")

	second := "second thoughts"
	edited, err = s.UpsertUserState(ctx, user, work.ID, UserStateInput{Reflection: &second})
	if err != nil {
		t.Fatal(err)
	}
	if edited.Rating == nil || *edited.Rating != 4.5 {
		t.Fatalf("reflection edit dropped rating: %+v", edited)
	}
	assertDetailMatches(edited, "after reflection edit keeps rating")

	edited, err = s.UpsertUserState(ctx, user, work.ID, UserStateInput{ClearRating: true})
	if err != nil {
		t.Fatal(err)
	}
	if edited.Rating != nil {
		t.Fatalf("clear_rating left rating %v", *edited.Rating)
	}
	assertDetailMatches(edited, "after clear_rating")
}

func TestUserBookImpressionOverflowParity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, user := catalogFixture(t)

	work, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Overflow Work"})
	if err != nil {
		t.Fatal(err)
	}
	// Legacy overflow is read-only: it must surface in detail and survive edits unchanged.
	mustExec(t, s, `UPDATE user_books SET impression_overflow_json = ? WHERE user_id = ? AND work_id = ?`, `{"moods":["cozy"],"pace":null}`, user, work.ID)
	want := &ImpressionOverflow{Moods: []string{"cozy"}}

	d, err := s.GetWork(ctx, user, work.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(d.UserBook.ImpressionOverflow, want) {
		t.Fatalf("detail overflow = %+v, want %+v", d.UserBook.ImpressionOverflow, want)
	}

	reflection := "overflow stays"
	edited, err := s.UpsertUserState(ctx, user, work.ID, UserStateInput{Reflection: &reflection})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(edited.ImpressionOverflow, want) {
		t.Fatalf("edit overflow = %+v, want %+v", edited.ImpressionOverflow, want)
	}
	d, err = s.GetWork(ctx, user, work.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(d.UserBook.ImpressionOverflow, want) {
		t.Fatalf("detail overflow after edit = %+v, want %+v", d.UserBook.ImpressionOverflow, want)
	}
}
