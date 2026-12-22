package llm

import (
	"context"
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
	x.ProcessPending()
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
	x.ProcessPending()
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
	x.ProcessPending()
	if e := status(); e.Status != library.ExtractionFailed || !strings.Contains(e.Error, "disabled") {
		t.Fatalf("disabled %+v", e)
	}
}
