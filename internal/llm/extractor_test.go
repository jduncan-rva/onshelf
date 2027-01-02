package llm

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestExtractorAppliesValidatedImpression(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	settings, conn, dir := newTestStore(t)
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	lib.SetLLMEnabledLookup(EnabledTx)
	user, err := auth.NewStore(conn).SetupAdmin(ctx, "r@example.test", "R", "password123")
	if err != nil {
		t.Fatal(err)
	}
	replies := []string{
		`{"summary":"Slow but lovely","moods":["reflective"],"pace":"slow","worked":["writing"],"dragged":["pacing"],"dnf_reason":null,"keep":"reread"}`,
		`{"summary":"x","moods":["not-a-mood"],"pace":null,"worked":[],"dragged":[],"dnf_reason":null,"keep":null}`,
	}
	impCount := 0
	srv, calls := mockLLM(t, func(_ int, body map[string]any, w http.ResponseWriter) {
		rf, _ := body["response_format"].(map[string]any)
		js, _ := rf["json_schema"].(map[string]any)
		if js["name"] == "work_index_tags" {
			reply(w, `{"tags":["literary fiction","slow burn"]}`)
			return
		}
		reply(w, replies[impCount])
		impCount++
	})
	if _, err := settings.Save(ctx, Update{Enabled: true, BaseURL: srv.URL + "/v1", ModelID: "m", APIKey: ptr("sk-secret-key")}); err != nil {
		t.Fatal(err)
	}
	reflection := "Gorgeous prose, glacial middle; I'd read it again."
	var ids []string
	for _, title := range []string{"Hidden Title One", "Hidden Title Two"} {
		w, err := lib.CreateWork(ctx, user.ID, library.CreateWorkInput{Title: title, Description: "Hidden blurb", Status: "read"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := lib.UpsertUserState(ctx, user.ID, w.ID, library.UserStateInput{Reflection: &reflection}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, w.ID)
	}

	x := NewExtractor(lib, settings)
	x.RunOnce(ctx)
	if impCount != 2 {
		t.Fatalf("impression calls = %d, want 2", impCount)
	}
	for _, c := range *calls {
		rf, _ := c.body["response_format"].(map[string]any)
		js, _ := rf["json_schema"].(map[string]any)
		if js["name"] == "work_index_tags" {
			continue
		}
		msgs := c.body["messages"].([]any)
		user := msgs[1].(map[string]any)["content"].(string)
		if !strings.Contains(user, `"disposition":"read"`) || !strings.Contains(user, "glacial middle") || strings.Contains(user, "Hidden") {
			t.Fatalf("user prompt %q", user)
		}
		if formatOf(c) != FormatJSONSchema {
			t.Fatalf("format %q", formatOf(c))
		}
	}

	byID := map[string]*library.UserBook{}
	for _, id := range ids {
		d, err := lib.GetWork(ctx, user.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		byID[id] = &d.UserBook
	}
	good, bad := byID[ids[0]], byID[ids[1]]
	if good.Impression == nil || good.Impression.Summary != "Slow but lovely" || good.ImpressionLocked || good.ImpressionExtraction.Status != library.ExtractionSucceeded {
		t.Fatalf("applied %+v %+v", good.Impression, good.ImpressionExtraction)
	}
	if bad.Impression != nil || bad.ImpressionExtraction.Status != library.ExtractionFailed || !strings.Contains(bad.ImpressionExtraction.Error, "invalid impression") {
		t.Fatalf("invalid %+v %+v", bad.Impression, bad.ImpressionExtraction)
	}
}

func TestExtractorRecordsRedactedFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	settings, conn, dir := newTestStore(t)
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	lib.SetLLMEnabledLookup(EnabledTx)
	user, err := auth.NewStore(conn).SetupAdmin(ctx, "r@example.test", "R", "password123")
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := mockLLM(t, func(_ int, _ map[string]any, w http.ResponseWriter) {
		http.Error(w, `{"error":"bad key sk-secret-key"}`, http.StatusUnauthorized)
	})
	if _, err := settings.Save(ctx, Update{Enabled: true, BaseURL: srv.URL + "/v1", ModelID: "m", APIKey: ptr("sk-secret-key")}); err != nil {
		t.Fatal(err)
	}
	w, err := lib.CreateWork(ctx, user.ID, library.CreateWorkInput{Title: "T"})
	if err != nil {
		t.Fatal(err)
	}
	reflection := "meh"
	if _, err := lib.UpsertUserState(ctx, user.ID, w.ID, library.UserStateInput{Reflection: &reflection}); err != nil {
		t.Fatal(err)
	}
	status := func() *library.ImpressionExtraction {
		t.Helper()
		d, err := lib.GetWork(ctx, user.ID, w.ID)
		if err != nil {
			t.Fatal(err)
		}
		return d.UserBook.ImpressionExtraction
	}
	x := NewExtractor(lib, settings)
	x.RunOnce(ctx)
	if e := status(); e.Status != library.ExtractionFailed || !strings.Contains(e.Error, "rejected the API key") || strings.Contains(e.Error, "sk-secret") {
		t.Fatalf("auth failure %+v", e)
	}

	// Disabled after enqueue: the job is recorded as failed, not left pending.
	if _, err := lib.RequestImpressionExtraction(ctx, user.ID, w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := settings.Save(ctx, Update{Enabled: false, BaseURL: srv.URL + "/v1", ModelID: "m"}); err != nil {
		t.Fatal(err)
	}
	x.RunOnce(ctx)
	if e := status(); e.Status != library.ExtractionFailed || !strings.Contains(e.Error, "disabled") {
		t.Fatalf("disabled %+v", e)
	}
}

// seedCancelFixture creates one work with a reflection (pending impression and
// tag jobs) and an LLM whose first call cancels the returned caller context.
func seedCancelFixture(t *testing.T) (*library.Store, *Extractor, context.Context, string, string, *[]recorded) {
	t.Helper()
	bg := context.Background()
	settings, conn, dir := newTestStore(t)
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	lib.SetLLMEnabledLookup(EnabledTx)
	user, err := auth.NewStore(conn).SetupAdmin(bg, "r@example.test", "R", "password123")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(bg)
	t.Cleanup(cancel)
	srv, calls := mockLLM(t, func(_ int, _ map[string]any, w http.ResponseWriter) {
		cancel()
		reply(w, `{"tags":["a tag"]}`)
	})
	if _, err := settings.Save(bg, Update{Enabled: true, BaseURL: srv.URL + "/v1", ModelID: "m"}); err != nil {
		t.Fatal(err)
	}
	w, err := lib.CreateWork(bg, user.ID, library.CreateWorkInput{Title: "T"})
	if err != nil {
		t.Fatal(err)
	}
	return lib, NewExtractor(lib, settings), ctx, user.ID, w.ID, calls
}

func TestExtractorRunOnceCancelAbortsExtraction(t *testing.T) {
	t.Parallel()
	lib, x, ctx, userID, workID, calls := seedCancelFixture(t)
	reflection := "loved it"
	if _, err := lib.UpsertUserState(context.Background(), userID, workID, library.UserStateInput{Reflection: &reflection}); err != nil {
		t.Fatal(err)
	}
	x.RunOnce(ctx)
	if len(*calls) != 1 {
		t.Fatalf("llm calls = %d, want 1 (tag phase skipped after cancel)", len(*calls))
	}
	d, err := lib.GetWork(context.Background(), userID, workID)
	if err != nil {
		t.Fatal(err)
	}
	if st := d.UserBook.ImpressionExtraction; st == nil || st.Status != library.ExtractionPending {
		t.Fatalf("extraction %+v, want still pending", st)
	}
	if d.IndexTagsStatus != "pending" {
		t.Fatalf("index tags status %q, want pending", d.IndexTagsStatus)
	}
}

func TestExtractorRunOnceCancelAbortsTagIndexing(t *testing.T) {
	t.Parallel()
	lib, x, ctx, userID, workID, calls := seedCancelFixture(t)
	x.RunOnce(ctx)
	if len(*calls) != 1 {
		t.Fatalf("llm calls = %d, want 1", len(*calls))
	}
	d, err := lib.GetWork(context.Background(), userID, workID)
	if err != nil {
		t.Fatal(err)
	}
	if d.IndexTagsStatus != "pending" {
		t.Fatalf("index tags status %q, want pending (no failure/commit recorded)", d.IndexTagsStatus)
	}
	// Without cancellation the same extractor drains the job.
	x.RunOnce(context.Background())
	d, err = lib.GetWork(context.Background(), userID, workID)
	if err != nil {
		t.Fatal(err)
	}
	if d.IndexTagsStatus == "pending" {
		t.Fatalf("index tags still pending after uncanceled RunOnce")
	}
}

func TestExtractorRunOnceAbortsOnPersistenceError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		disabled bool
		reply    func(w http.ResponseWriter)
		wantLLM  int
	}{
		{
			name: "apply",
			reply: func(w http.ResponseWriter) {
				reply(w, `{"summary":"Great","moods":["reflective"],"pace":"slow","worked":["writing"],"dragged":[],"dnf_reason":null,"keep":null}`)
			},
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
			name:     "disabled",
			disabled: true,
			wantLLM:  0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runExtractionPersistenceAbortCase(t, tc.disabled, tc.reply, tc.wantLLM)
		})
	}
}

func runExtractionPersistenceAbortCase(t *testing.T, disabled bool, respond func(http.ResponseWriter), wantLLM int) {
	t.Helper()
	ctx := context.Background()
	settings, conn, dir := newTestStore(t)
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	lib.SetLLMEnabledLookup(EnabledTx)
	user, err := auth.NewStore(conn).SetupAdmin(ctx, "r@example.test", "R", "password123")
	if err != nil {
		t.Fatal(err)
	}
	impCalls := 0
	tagCalls := 0
	srv, _ := mockLLM(t, func(_ int, body map[string]any, w http.ResponseWriter) {
		rf, _ := body["response_format"].(map[string]any)
		js, _ := rf["json_schema"].(map[string]any)
		if js["name"] == "work_index_tags" {
			tagCalls++
			reply(w, `{"tags":["literary fiction"]}`)
			return
		}
		impCalls++
		respond(w)
	})
	authorityCalls := 0
	settings.SetProviderAuthority(func(context.Context) (bool, error) {
		authorityCalls++
		return true, nil
	})
	if _, err := settings.Save(ctx, Update{Enabled: true, BaseURL: srv.URL + "/v1", ModelID: "m"}); err != nil {
		t.Fatal(err)
	}
	reflection := "memorable ending"
	for _, title := range []string{"First", "Second"} {
		w, err := lib.CreateWork(ctx, user.ID, library.CreateWorkInput{Title: title, Status: "read"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := lib.UpsertUserState(ctx, user.ID, w.ID, library.UserStateInput{Reflection: &reflection}); err != nil {
			t.Fatal(err)
		}
	}
	if disabled {
		if _, err := settings.Save(ctx, Update{Enabled: false, BaseURL: srv.URL + "/v1", ModelID: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := lib.ListPendingExtractions(ctx, 2)
	if err != nil || len(jobs) != 2 {
		t.Fatalf("pending extractions = %d, err = %v", len(jobs), err)
	}
	wantTagStatus := "pending"
	if disabled {
		wantTagStatus = "failed"
	}
	for _, job := range jobs {
		var status string
		if err := conn.QueryRowContext(ctx, `SELECT index_tags_status FROM works WHERE id = ?`, job.WorkID).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status != "pending" {
			t.Fatalf("work %s seeded index_tags_status = %q, want pending", job.WorkID, status)
		}
	}
	if _, err := conn.ExecContext(ctx, `
		CREATE TRIGGER fail_extraction_update BEFORE UPDATE ON impression_extractions
		WHEN NEW.work_id = '`+jobs[0].WorkID+`'
		BEGIN
			SELECT RAISE(ABORT, 'injected extraction write failure');
		END`); err != nil {
		t.Fatal(err)
	}

	NewExtractor(lib, settings).RunOnce(ctx)

	if impCalls != wantLLM {
		t.Fatalf("impression llm calls = %d, want %d", impCalls, wantLLM)
	}
	if tagCalls != 0 {
		t.Fatalf("tag llm calls = %d, want 0", tagCalls)
	}
	if authorityCalls != 1 {
		t.Fatalf("authority calls = %d, want 1 (tag indexing skipped after extraction abort)", authorityCalls)
	}
	for _, job := range jobs {
		d, err := lib.GetWork(ctx, user.ID, job.WorkID)
		if err != nil {
			t.Fatal(err)
		}
		if st := d.UserBook.ImpressionExtraction; st == nil || st.Status != library.ExtractionPending {
			t.Fatalf("work %s extraction = %+v, want pending", job.WorkID, st)
		}
		if d.UserBook.Impression != nil {
			t.Fatalf("work %s impression = %+v, want nil", job.WorkID, d.UserBook.Impression)
		}
		if d.IndexTagsStatus != wantTagStatus {
			t.Fatalf("work %s index tags status = %q, want %q", job.WorkID, d.IndexTagsStatus, wantTagStatus)
		}
	}
}

const validImpressionReply = `{"summary":"Great","moods":["reflective"],"pace":"slow","worked":["writing"],"dragged":[],"dnf_reason":null,"keep":null}`

type extractionFixture struct {
	settings *Store
	lib      *library.Store
	userID   string
	workID   string
	calls    *[]recorded
}

// newExtractionFixture saves an enabled LLM (tag indexing always succeeds, the
// impression call gets respond) and one read book with a pending impression job.
func newExtractionFixture(t *testing.T, respond func(w http.ResponseWriter)) extractionFixture {
	t.Helper()
	ctx := context.Background()
	settings, conn, dir := newTestStore(t)
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	lib.SetLLMEnabledLookup(EnabledTx)
	user, err := auth.NewStore(conn).SetupAdmin(ctx, "r@example.test", "R", "password123")
	if err != nil {
		t.Fatal(err)
	}
	srv, calls := mockLLM(t, func(_ int, body map[string]any, w http.ResponseWriter) {
		rf, _ := body["response_format"].(map[string]any)
		js, _ := rf["json_schema"].(map[string]any)
		if js["name"] == "work_index_tags" {
			reply(w, `{"tags":["a tag"]}`)
			return
		}
		respond(w)
	})
	if _, err := settings.Save(ctx, Update{Enabled: true, BaseURL: srv.URL + "/v1", ModelID: "m", APIKey: ptr("sk-secret-key")}); err != nil {
		t.Fatal(err)
	}
	w, err := lib.CreateWork(ctx, user.ID, library.CreateWorkInput{Title: "T", Status: "read"})
	if err != nil {
		t.Fatal(err)
	}
	reflection := "memorable ending"
	if _, err := lib.UpsertUserState(ctx, user.ID, w.ID, library.UserStateInput{Reflection: &reflection}); err != nil {
		t.Fatal(err)
	}
	return extractionFixture{settings: settings, lib: lib, userID: user.ID, workID: w.ID, calls: calls}
}

func (f extractionFixture) detail(t *testing.T) *library.WorkDetail {
	t.Helper()
	d, err := f.lib.GetWork(context.Background(), f.userID, f.workID)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestExtractorAbortsOnProviderAuthorityError(t *testing.T) {
	t.Parallel()
	f := newExtractionFixture(t, func(w http.ResponseWriter) { reply(w, validImpressionReply) })
	authorityCalls := 0
	f.settings.SetProviderAuthority(func(context.Context) (bool, error) {
		authorityCalls++
		return false, errors.New("authority down")
	})

	NewExtractor(f.lib, f.settings).RunOnce(context.Background())

	if authorityCalls != 1 {
		t.Fatalf("authority calls = %d, want 1 (tag indexing skipped after authority error)", authorityCalls)
	}
	if n := len(*f.calls); n != 0 {
		t.Fatalf("llm calls = %d, want 0", n)
	}
	d := f.detail(t)
	if st := d.UserBook.ImpressionExtraction; st == nil || st.Status != library.ExtractionPending || st.Error != "" {
		t.Fatalf("extraction %+v, want pending without failure", st)
	}
	if d.IndexTagsStatus != "pending" {
		t.Fatalf("index tags status %q, want pending", d.IndexTagsStatus)
	}
}

func TestExtractorAbortsOnListPendingError(t *testing.T) {
	t.Parallel()
	settings, conn, dir := newTestStore(t)
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	authorityCalls := 0
	settings.SetProviderAuthority(func(context.Context) (bool, error) {
		authorityCalls++
		return true, nil
	})
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	NewExtractor(lib, settings).RunOnce(context.Background())

	if authorityCalls != 0 {
		t.Fatalf("authority calls = %d, want 0 (tag indexing skipped after list pending error)", authorityCalls)
	}
}

func TestExtractorDeniedAuthorityRecordsDisabledWithStoredEnabled(t *testing.T) {
	t.Parallel()
	f := newExtractionFixture(t, func(w http.ResponseWriter) { reply(w, validImpressionReply) })
	f.settings.SetProviderAuthority(func(context.Context) (bool, error) { return false, nil })
	if cfg, err := f.settings.Get(context.Background()); err != nil || !cfg.Enabled {
		t.Fatalf("stored settings enabled = %v, err = %v; want enabled", cfg.Enabled, err)
	}

	NewExtractor(f.lib, f.settings).RunOnce(context.Background())

	if n := len(*f.calls); n != 0 {
		t.Fatalf("llm calls = %d, want 0", n)
	}
	if st := f.detail(t).UserBook.ImpressionExtraction; st == nil || st.Status != library.ExtractionFailed || st.Error != library.ExtractionDisabledError {
		t.Fatalf("extraction %+v, want disabled failure", st)
	}
}

func TestExtractorRejectsMalformedImpressionWithoutApplying(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		reply string
	}{
		{
			name:  "unknown field",
			reply: `{"summary":"Great","moods":["reflective"],"pace":"slow","worked":["writing"],"dragged":[],"dnf_reason":null,"keep":null,"upstream-echo":"x"}`,
		},
		{
			// Fields before "pace" decode into the struct before the type error;
			// none of that partial impression may be applied.
			name:  "wrong field type",
			reply: `{"summary":"Great","moods":["reflective"],"pace":{"note":"upstream-echo"},"worked":["writing"],"dragged":[],"dnf_reason":null,"keep":null}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newExtractionFixture(t, func(w http.ResponseWriter) { reply(w, tc.reply) })

			NewExtractor(f.lib, f.settings).RunOnce(context.Background())

			d := f.detail(t)
			st := d.UserBook.ImpressionExtraction
			if st == nil || st.Status != library.ExtractionFailed || st.Error == "" {
				t.Fatalf("extraction %+v, want failure", st)
			}
			if strings.Contains(st.Error, "upstream-echo") {
				t.Fatalf("failure leaked upstream content: %q", st.Error)
			}
			if d.UserBook.Impression != nil {
				t.Fatalf("impression applied from malformed reply: %+v", d.UserBook.Impression)
			}
		})
	}
}
