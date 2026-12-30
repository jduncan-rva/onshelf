package api

import (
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

func TestAPIPersonalTags(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx := t.Context()
	users := auth.NewStore(conn)
	a, err := users.SetupAdmin(ctx, "a@test.test", "A", "password123")
	if err != nil {
		t.Fatal(err)
	}
	b, err := users.CreateUser(ctx, "b@test.test", "B", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := users.CreateSession(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := users.CreateAPIKey(ctx, b.ID, "test")
	if err != nil {
		t.Fatal(err)
	}
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	srv := newTestServer(t, Config{Auth: users, Library: lib})
	work, err := lib.CreateWork(ctx, a.ID, library.CreateWorkInput{Title: "Shared", Owned: true, Tags: []string{"Alice"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lib.UpsertUserState(ctx, b.ID, work.ID, library.UserStateInput{Tags: []string{"Bob"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.CreateWork(ctx, b.ID, library.CreateWorkInput{Title: "Unowned", Tags: []string{"Private"}}); err != nil {
		t.Fatal(err)
	}
	request := func(cookie, bearer string, status int, want []library.LabelCount) {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/v1/tags?user_id="+a.ID+"&limit=1", nil)
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: cookie})
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != status || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status %d headers %v body %s", rec.Code, rec.Header(), rec.Body.String())
		}
		if status == 200 {
			var body struct {
				Tags []library.LabelCount `json:"tags"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || !reflect.DeepEqual(body.Tags, want) {
				t.Fatalf("body %s err %v want %v", rec.Body.String(), err, want)
			}
		}
	}
	request("", "", 401, nil)
	request(token, "", 200, []library.LabelCount{{Label: "Alice", Count: 1}})
	request("", key, 200, []library.LabelCount{{Label: "Bob", Count: 1}, {Label: "Private", Count: 1}})
	if _, err := lib.UpsertUserState(ctx, a.ID, work.ID, library.UserStateInput{Tags: []string{}}); err != nil {
		t.Fatal(err)
	}
	request(token, "", 200, []library.LabelCount{})
}

func TestAPITagsScoped(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx := t.Context()
	users := auth.NewStore(conn)
	alice, err := users.SetupAdmin(ctx, "alice@test.test", "Alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := users.CreateUser(ctx, "bob@test.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	_, aliceKey, err := users.CreateAPIKey(ctx, alice.ID, "test")
	if err != nil {
		t.Fatal(err)
	}
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	srv := newTestServer(t, Config{Auth: users, Library: lib})

	ownedTBR, err := lib.CreateWork(ctx, alice.ID, library.CreateWorkInput{
		Title: "Owned TBR", Owned: true, Status: "tbr", Tags: []string{"owned-tbr", "shared-tag"},
	})
	if err != nil {
		t.Fatal(err)
	}
	wish, err := lib.CreateWork(ctx, alice.ID, library.CreateWorkInput{
		Title: "Wish", Status: "tbr", Tags: []string{"wish-tag", "shared-tag"},
	})
	if err != nil {
		t.Fatal(err)
	}
	readBook, err := lib.CreateWork(ctx, alice.ID, library.CreateWorkInput{
		Title: "Read", Owned: true, Status: "read", Tags: []string{"read-only"},
	})
	if err != nil {
		t.Fatal(err)
	}
	idxWish, idxRead := []string{"idx-wish"}, []string{"idx-read"}
	if _, err := lib.UpdateWork(ctx, alice.ID, wish.ID, library.UpdateWorkInput{IndexTags: &idxWish}); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.UpdateWork(ctx, alice.ID, readBook.ID, library.UpdateWorkInput{IndexTags: &idxRead}); err != nil {
		t.Fatal(err)
	}
	tbr := "tbr"
	revealWorkTo(t, conn, bob.ID, wish.ID)
	if _, err := lib.UpsertUserState(ctx, bob.ID, ownedTBR.ID, library.UserStateInput{Status: &tbr, Tags: []string{"bob-private"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.UpsertUserState(ctx, bob.ID, wish.ID, library.UserStateInput{Status: &tbr, Tags: []string{"bob-wish-private"}}); err != nil {
		t.Fatal(err)
	}

	req := func(target string, wantStatus int, want []library.LabelCount) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, target, nil)
		r.Header.Set("Authorization", "Bearer "+aliceKey)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, r)
		if rec.Code != wantStatus || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: status=%d cache-control=%q body=%s", target, rec.Code, rec.Header().Get("Cache-Control"), rec.Body.String())
		}
		if wantStatus != http.StatusOK {
			return
		}
		var body struct {
			Tags []library.LabelCount `json:"tags"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || !reflect.DeepEqual(body.Tags, want) {
			t.Fatalf("%s: body=%s err=%v want=%+v", target, rec.Body.String(), err, want)
		}
	}

	req("/api/v1/tags", http.StatusOK, []library.LabelCount{
		{Label: "shared-tag", Count: 2},
		{Label: "idx-read", Count: 1},
		{Label: "idx-wish", Count: 1},
		{Label: "owned-tbr", Count: 1},
		{Label: "read-only", Count: 1},
		{Label: "wish-tag", Count: 1},
	})
	req("/api/v1/tags?reading_state=tbr", http.StatusOK, []library.LabelCount{
		{Label: "shared-tag", Count: 2},
		{Label: "idx-wish", Count: 1},
		{Label: "owned-tbr", Count: 1},
		{Label: "wish-tag", Count: 1},
	})
	req("/api/v1/tags?ownership=not_owned&reading_state=tbr", http.StatusOK, []library.LabelCount{
		{Label: "idx-wish", Count: 1},
		{Label: "shared-tag", Count: 1},
		{Label: "wish-tag", Count: 1},
	})
	req("/api/v1/tags?reading_state=dnf", http.StatusOK, []library.LabelCount{})
	req("/api/v1/tags?ownership=borrowed", http.StatusBadRequest, nil)
	req("/api/v1/tags?reading_state=someday", http.StatusBadRequest, nil)
}
