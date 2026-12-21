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
	srv := NewServer(Config{Auth: users, Library: lib})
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
