package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"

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

	settings, err := NewStore(ctx, conn, dir)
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
	ext.ProcessPending()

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

	// Simulate a legacy unindexed work created before LLM was enabled: ProcessPending auto-backfills it.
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
	ext.ProcessPending()
	gotLegacy, err := lib.GetWork(ctx, admin.ID, legacy.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotLegacy.IndexTagsStatus != "complete" || !reflect.DeepEqual(gotLegacy.IndexTags, []string{"cold war", "espionage"}) {
		t.Fatalf("auto-backfilled legacy work = status=%q tags=%v err=%q", gotLegacy.IndexTagsStatus, gotLegacy.IndexTags, gotLegacy.IndexTagsError)
	}
}
