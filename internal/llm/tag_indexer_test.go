package llm

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestExtractorIndexesWorkTags(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	var sawPrompt library.WorkIndexPrompt
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		for _, m := range body.Messages {
			if m.Role == "user" {
				_ = json.Unmarshal([]byte(m.Content), &sawPrompt)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"tags\":[\"Cold War\",\"espionage\",\"cold war\"]}"}}]}`))
	}))
	t.Cleanup(srv.Close)

	settings, err := NewFamilyStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := settings.Save(ctx, Update{Enabled: true, BaseURL: srv.URL, ModelID: "m"}); err != nil {
		t.Fatal(err)
	}
	users := auth.NewStore(conn)
	admin, err := users.SetupAdmin(ctx, "a@test.test", "Admin", "password123")
	if err != nil {
		t.Fatal(err)
	}
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	lib.SetLLMEnabledLookup(EnabledTx)
	work, err := lib.CreateWork(ctx, admin.ID, library.CreateWorkInput{
		Title:       "The Spy Who Came In",
		Authors:     []string{"John le Carré"},
		Description: "An intelligence agent navigates Berlin.",
		Owned:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if work.IndexTagsStatus != "pending" {
		t.Fatalf("new work index_tags_status = %q, want pending", work.IndexTagsStatus)
	}

	ext := NewExtractor(lib, settings)
	ext.RunOnce(ctx)

	got, err := lib.GetWork(ctx, admin.ID, work.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.IndexTagsStatus != "complete" || !reflect.DeepEqual(got.IndexTags, []string{"cold war", "espionage"}) {
		t.Fatalf("indexed work = status=%q tags=%v err=%q", got.IndexTagsStatus, got.IndexTags, got.IndexTagsError)
	}
	if sawPrompt.Title != "The Spy Who Came In" || sawPrompt.Description == "" {
		t.Fatalf("unexpected prompt payload: %+v", sawPrompt)
	}

	// Simulate a legacy unindexed work created before LLM was enabled: RunOnce auto-backfills it.
	legacy, err := lib.CreateWork(ctx, admin.ID, library.CreateWorkInput{
		Title:       "Legacy Novel",
		Description: "An old sea voyage.",
		Owned:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE works SET index_tags_status = '', index_tags_json = '[]' WHERE id = ?`, legacy.ID); err != nil {
		t.Fatal(err)
	}
	ext.RunOnce(ctx)
	gotLegacy, err := lib.GetWork(ctx, admin.ID, legacy.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotLegacy.IndexTagsStatus != "complete" || !reflect.DeepEqual(gotLegacy.IndexTags, []string{"cold war", "espionage"}) {
		t.Fatalf("auto-backfilled legacy work = status=%q tags=%v err=%q", gotLegacy.IndexTagsStatus, gotLegacy.IndexTags, gotLegacy.IndexTagsError)
	}
}

// tagOutcomeState reads the persisted tag-indexing outcome and retry schedule.
func tagOutcomeState(t *testing.T, conn *sql.DB, workID string) (status, errMsg string, attempts int, nextAt int64) {
	t.Helper()
	if err := conn.QueryRow(`SELECT index_tags_status, index_tags_error, index_tags_attempts, index_tags_next_at FROM works WHERE id = ?`, workID).
		Scan(&status, &errMsg, &attempts, &nextAt); err != nil {
		t.Fatal(err)
	}
	return
}

func TestExtractorRecordsTagIndexFailures(t *testing.T) {
	t.Parallel()
	const secret = "sk-secret-key"
	const upstream = "upstream-body-leak"
	cases := []struct {
		name  string
		reply func(w http.ResponseWriter)
		want  string
	}{
		{"provider failure", func(w http.ResponseWriter) {
			http.Error(w, `{"error":"bad key `+secret+` `+upstream+`"}`, http.StatusUnauthorized)
		}, "rejected the API key"},
		{"unknown fields", func(w http.ResponseWriter) { reply(w, `{"tags":["a b"],"extra":1}`) }, "do not match the schema"},
		{"empty after normalization", func(w http.ResponseWriter) { reply(w, `{"tags":["  ",""]}`) }, "no valid index tags"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			settings, conn, dir := newTestStore(t)
			lib := library.NewStore(conn, filepath.Join(dir, "covers"))
			lib.SetLLMEnabledLookup(EnabledTx)
			user, err := auth.NewStore(conn).SetupAdmin(ctx, "r@example.test", "R", "password123")
			if err != nil {
				t.Fatal(err)
			}
			srv, _ := mockLLM(t, func(_ int, _ map[string]any, w http.ResponseWriter) { tc.reply(w) })
			if _, err := settings.Save(ctx, Update{Enabled: true, BaseURL: srv.URL + "/v1", ModelID: "m", APIKey: ptr(secret)}); err != nil {
				t.Fatal(err)
			}
			w, err := lib.CreateWork(ctx, user.ID, library.CreateWorkInput{Title: "T", Description: "d"})
			if err != nil {
				t.Fatal(err)
			}
			ext := NewExtractor(lib, settings)
			before := time.Now().UnixMilli()
			ext.RunOnce(ctx)

			status, msg, attempts, nextAt := tagOutcomeState(t, conn, w.ID)
			if status != "failed" || !strings.Contains(msg, tc.want) || strings.Contains(msg, secret) || strings.Contains(msg, upstream) {
				t.Fatalf("status=%q error=%q, want failed containing %q", status, msg, tc.want)
			}
			if attempts != 1 || nextAt <= before {
				t.Fatalf("retry state attempts=%d next_at=%d (before=%d), want scheduled retry", attempts, nextAt, before)
			}
		})
	}
}

func TestExtractorRecordsDisabledAndDecryptOutcomes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	settings, conn, dir := newTestStore(t)
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	lib.SetLLMEnabledLookup(EnabledTx)
	user, err := auth.NewStore(conn).SetupAdmin(ctx, "r@example.test", "R", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := settings.Save(ctx, Update{Enabled: true, BaseURL: "http://127.0.0.1:1/v1", ModelID: "m", APIKey: ptr("sk-secret-key")}); err != nil {
		t.Fatal(err)
	}
	w, err := lib.CreateWork(ctx, user.ID, library.CreateWorkInput{Title: "T", Description: "d", Status: "read"})
	if err != nil {
		t.Fatal(err)
	}
	reflection := "fine"
	if _, err := lib.UpsertUserState(ctx, user.ID, w.ID, library.UserStateInput{Reflection: &reflection}); err != nil {
		t.Fatal(err)
	}
	check := func(label, want string) {
		t.Helper()
		status, msg, attempts, nextAt := tagOutcomeState(t, conn, w.ID)
		if status != "failed" || !strings.Contains(msg, want) || attempts != 1 || nextAt == 0 {
			t.Fatalf("%s tag state = %q %q attempts=%d next=%d", label, status, msg, attempts, nextAt)
		}
		d, err := lib.GetWork(ctx, user.ID, w.ID)
		if err != nil {
			t.Fatal(err)
		}
		if e := d.UserBook.ImpressionExtraction; e == nil || e.Status != library.ExtractionFailed || !strings.Contains(e.Error, want) {
			t.Fatalf("%s impression state = %+v", label, e)
		}
		if strings.Contains(msg, "sk-secret") {
			t.Fatalf("%s leaked secret", label)
		}
	}

	// Disabled after both jobs were explicitly queued.
	if _, err := lib.RequestImpressionExtraction(ctx, user.ID, w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.RequestWorkTagIndexing(ctx, user.ID, w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := settings.Save(ctx, Update{Enabled: false, BaseURL: "http://127.0.0.1:1/v1", ModelID: "m"}); err != nil {
		t.Fatal(err)
	}
	ext := NewExtractor(lib, settings)
	for range 2 {
		ext.RunOnce(ctx)
		status, msg, attempts, nextAt := tagOutcomeState(t, conn, w.ID)
		if status != "pending" || msg != "" || attempts != 0 || nextAt != 0 {
			t.Fatalf("disabled tag state = %q %q attempts=%d next=%d", status, msg, attempts, nextAt)
		}
	}
	d, err := lib.GetWork(ctx, user.ID, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if e := d.UserBook.ImpressionExtraction; e == nil || e.Status != library.ExtractionFailed || e.Error != library.ExtractionDisabledError {
		t.Fatalf("disabled impression state = %+v", e)
	}

	srv, _ := mockLLM(t, func(_ int, _ map[string]any, w http.ResponseWriter) {
		reply(w, `{"tags":["cold war"]}`)
	})
	if _, err := settings.Save(ctx, Update{Enabled: true, BaseURL: srv.URL + "/v1", ModelID: "m"}); err != nil {
		t.Fatal(err)
	}
	ext.RunOnce(ctx)
	status, msg, attempts, _ := tagOutcomeState(t, conn, w.ID)
	if status != "complete" || msg != "" || attempts != 0 {
		t.Fatalf("re-enabled tag state = %q %q attempts=%d", status, msg, attempts)
	}
	got, err := lib.GetWork(ctx, user.ID, w.ID)
	if err != nil || !reflect.DeepEqual(got.IndexTags, []string{"cold war"}) {
		t.Fatalf("re-enabled tags = %v err=%v", got.IndexTags, err)
	}

	// A different master key cannot decrypt the stored credential.
	if _, err := settings.Save(ctx, Update{Enabled: true, BaseURL: "http://127.0.0.1:1/v1", ModelID: "m", APIKey: ptr("sk-secret-key")}); err != nil {
		t.Fatal(err)
	}
	wrongKey, err := NewFamilyStore(conn, fixtureFamilyID, otherMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lib.RequestImpressionExtraction(ctx, user.ID, w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.RequestWorkTagIndexing(ctx, user.ID, w.ID); err != nil {
		t.Fatal(err)
	}
	ext = NewExtractor(lib, wrongKey)
	ext.RunOnce(ctx)
	check("decrypt", ErrDecrypt.Error())
}

func TestExtractorSkipsTagApplyAfterManualOverride(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	settings, conn, dir := newTestStore(t)
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	lib.SetLLMEnabledLookup(EnabledTx)
	user, err := auth.NewStore(conn).SetupAdmin(ctx, "r@example.test", "R", "password123")
	if err != nil {
		t.Fatal(err)
	}
	var overrideID string
	srv, _ := mockLLM(t, func(_ int, _ map[string]any, w http.ResponseWriter) {
		if overrideID != "" { // manual edit lands while the LLM call is in flight
			tags := []string{"manual"}
			if _, err := lib.UpdateWork(ctx, user.ID, overrideID, library.UpdateWorkInput{IndexTags: &tags}); err != nil {
				t.Errorf("override: %v", err)
			}
		}
		reply(w, `{"tags":["Cold War"]}`)
	})
	if _, err := settings.Save(ctx, Update{Enabled: true, BaseURL: srv.URL + "/v1", ModelID: "m"}); err != nil {
		t.Fatal(err)
	}
	ext := NewExtractor(lib, settings)

	w, err := lib.CreateWork(ctx, user.ID, library.CreateWorkInput{Title: "Skipped", Description: "d"})
	if err != nil {
		t.Fatal(err)
	}
	overrideID = w.ID
	ext.RunOnce(ctx)
	if got, err := lib.GetWork(ctx, user.ID, w.ID); err != nil || !reflect.DeepEqual(got.IndexTags, []string{"manual"}) {
		t.Fatalf("manual tags = %v err=%v", got.IndexTags, err)
	}

	overrideID = ""
	w2, err := lib.CreateWork(ctx, user.ID, library.CreateWorkInput{Title: "Committed", Description: "d"})
	if err != nil {
		t.Fatal(err)
	}
	ext.RunOnce(ctx)
	if got, err := lib.GetWork(ctx, user.ID, w2.ID); err != nil || !reflect.DeepEqual(got.IndexTags, []string{"cold war"}) {
		t.Fatalf("committed tags = %v err=%v", got.IndexTags, err)
	}
}

func TestExtractorTagRetryRecoversAfterProviderFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	settings, conn, dir := newTestStore(t)
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	lib.SetLLMEnabledLookup(EnabledTx)
	user, err := auth.NewStore(conn).SetupAdmin(ctx, "r@example.test", "R", "password123")
	if err != nil {
		t.Fatal(err)
	}
	// Call 1 fails transiently; every later call succeeds.
	srv, calls := mockLLM(t, func(n int, _ map[string]any, w http.ResponseWriter) {
		if n == 1 {
			http.Error(w, `{"error":"overloaded"}`, http.StatusServiceUnavailable)
			return
		}
		reply(w, `{"tags":["Cold War","espionage"]}`)
	})
	if _, err := settings.Save(ctx, Update{Enabled: true, BaseURL: srv.URL + "/v1", ModelID: "m"}); err != nil {
		t.Fatal(err)
	}
	w, err := lib.CreateWork(ctx, user.ID, library.CreateWorkInput{Title: "T", Description: "d"})
	if err != nil {
		t.Fatal(err)
	}
	ext := NewExtractor(lib, settings)

	// Pass 1: the transient failure is recorded and a retry is scheduled.
	before := time.Now().UnixMilli()
	ext.RunOnce(ctx)
	if n := len(*calls); n != 1 {
		t.Fatalf("pass 1 provider calls = %d, want 1", n)
	}
	status, msg, attempts, nextAt := tagOutcomeState(t, conn, w.ID)
	if status != "failed" || msg == "" || attempts != 1 || nextAt <= before {
		t.Fatalf("pass 1 state = status=%q error=%q attempts=%d next_at=%d, want failed with scheduled retry", status, msg, attempts, nextAt)
	}

	// Pass 2: the retry is not due yet, so the provider is not called and the failure stands.
	ext.RunOnce(ctx)
	if n := len(*calls); n != 1 {
		t.Fatalf("pass 2 provider calls = %d, want 1 (retry not due)", n)
	}
	status, msg, attempts, nextAt2 := tagOutcomeState(t, conn, w.ID)
	if status != "failed" || msg == "" || attempts != 1 || nextAt2 != nextAt {
		t.Fatalf("pass 2 state = status=%q error=%q attempts=%d next_at=%d, want unchanged failure", status, msg, attempts, nextAt2)
	}

	// Pass 3: make the retry due; the recovered provider tags the work and retry state clears.
	if _, err := conn.ExecContext(ctx, `UPDATE works SET index_tags_next_at = ? WHERE id = ?`, time.Now().Add(-time.Minute).UnixMilli(), w.ID); err != nil {
		t.Fatal(err)
	}
	ext.RunOnce(ctx)
	if n := len(*calls); n != 2 {
		t.Fatalf("pass 3 provider calls = %d, want 2", n)
	}
	status, msg, attempts, nextAt = tagOutcomeState(t, conn, w.ID)
	if status != "complete" || msg != "" || attempts != 0 || nextAt != 0 {
		t.Fatalf("pass 3 state = status=%q error=%q attempts=%d next_at=%d, want complete with cleared retry state", status, msg, attempts, nextAt)
	}
	got, err := lib.GetWork(ctx, user.ID, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.IndexTags, []string{"cold war", "espionage"}) || got.IndexTagsError != "" {
		t.Fatalf("recovered tags = %v error=%q", got.IndexTags, got.IndexTagsError)
	}
}

func TestExtractorRunOnceAbortsTagIndexingOnPersistenceError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		decrypt bool
		reply   func(w http.ResponseWriter)
		wantLLM int
	}{
		{
			name:    "apply",
			reply:   func(w http.ResponseWriter) { reply(w, `{"tags":["cold war"]}`) },
			wantLLM: 1,
		},
		{
			name: "fail",
			reply: func(w http.ResponseWriter) {
				http.Error(w, `{"error":"boom"}`, http.StatusInternalServerError)
			},
			wantLLM: 1,
		},
		{
			name:    "decrypt",
			decrypt: true,
			wantLLM: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runTagPersistenceAbortCase(t, tc.decrypt, tc.reply, tc.wantLLM)
		})
	}
}

func runTagPersistenceAbortCase(t *testing.T, decrypt bool, respond func(http.ResponseWriter), wantLLM int) {
	t.Helper()
	ctx := context.Background()
	settings, conn, dir := newTestStore(t)
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	lib.SetLLMEnabledLookup(EnabledTx)
	user, err := auth.NewStore(conn).SetupAdmin(ctx, "r@example.test", "R", "password123")
	if err != nil {
		t.Fatal(err)
	}
	srv, calls := mockLLM(t, func(_ int, _ map[string]any, w http.ResponseWriter) {
		respond(w)
	})
	if _, err := settings.Save(ctx, Update{Enabled: true, BaseURL: srv.URL + "/v1", ModelID: "m", APIKey: ptr("sk-secret-key")}); err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"First", "Second"} {
		if _, err := lib.CreateWork(ctx, user.ID, library.CreateWorkInput{Title: title, Description: "d"}); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := lib.ListPendingWorkTagIndexing(ctx, 2, true)
	if err != nil || len(jobs) != 2 {
		t.Fatalf("pending tag jobs = %d, err = %v", len(jobs), err)
	}
	if _, err := conn.ExecContext(ctx, `
		CREATE TRIGGER fail_tag_update BEFORE UPDATE OF index_tags_status ON works
		WHEN NEW.id = '`+jobs[0].WorkID+`'
		BEGIN
			SELECT RAISE(ABORT, 'injected tag index write failure');
		END`); err != nil {
		t.Fatal(err)
	}
	extSettings := settings
	if decrypt {
		extSettings, err = NewFamilyStore(conn, fixtureFamilyID, otherMasterKey(t))
		if err != nil {
			t.Fatal(err)
		}
	}

	NewExtractor(lib, extSettings).RunOnce(ctx)

	if got := len(*calls); got != wantLLM {
		t.Fatalf("llm calls = %d, want %d", got, wantLLM)
	}
	for _, job := range jobs {
		status, msg, attempts, nextAt := tagOutcomeState(t, conn, job.WorkID)
		if status != "pending" || msg != "" || attempts != 0 || nextAt != 0 {
			t.Fatalf("work %s tag state = status=%q error=%q attempts=%d next=%d, want untouched pending", job.WorkID, status, msg, attempts, nextAt)
		}
	}
}
