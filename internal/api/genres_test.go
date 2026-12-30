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

func TestAPIGenresScoped(t *testing.T) {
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

	ownedTBR, err := lib.CreateWork(ctx, alice.ID, library.CreateWorkInput{Title: "Owned TBR", Owned: true, Status: "tbr"})
	if err != nil {
		t.Fatal(err)
	}
	wish, err := lib.CreateWork(ctx, alice.ID, library.CreateWorkInput{Title: "Wish", Status: "tbr"})
	if err != nil {
		t.Fatal(err)
	}
	readBook, err := lib.CreateWork(ctx, alice.ID, library.CreateWorkInput{Title: "Read", Owned: true, Status: "read"})
	if err != nil {
		t.Fatal(err)
	}
	bobOnly, err := lib.CreateWork(ctx, bob.ID, library.CreateWorkInput{Title: "Bob Only", Owned: true, Status: "tbr"})
	if err != nil {
		t.Fatal(err)
	}
	for id, genres := range map[string][]string{
		ownedTBR.ID: {"Sci-Fi", "Owned Genre"},
		wish.ID:     {"sci-fi", "Fantasy"},
		readBook.ID: {"Memoir"},
	} {
		g := genres
		if _, err := lib.UpdateWork(ctx, alice.ID, id, library.UpdateWorkInput{Genres: &g}); err != nil {
			t.Fatal(err)
		}
	}
	bobGenres := []string{"Hidden"}
	if _, err := lib.UpdateWork(ctx, bob.ID, bobOnly.ID, library.UpdateWorkInput{Genres: &bobGenres}); err != nil {
		t.Fatal(err)
	}

	req := func(bearer, target string, wantStatus int, want []library.LabelCount) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, target, nil)
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, r)
		if rec.Code != wantStatus || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: status=%d cache-control=%q body=%s", target, rec.Code, rec.Header().Get("Cache-Control"), rec.Body.String())
		}
		if wantStatus != http.StatusOK {
			return
		}
		var body struct {
			Genres []library.LabelCount `json:"genres"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || !reflect.DeepEqual(body.Genres, want) {
			t.Fatalf("%s: body=%s err=%v want=%+v", target, rec.Body.String(), err, want)
		}
	}

	req("", "/api/v1/genres", http.StatusUnauthorized, nil)
	req(aliceKey, "/api/v1/genres", http.StatusOK, []library.LabelCount{
		{Label: "Sci-Fi", Count: 2},
		{Label: "Fantasy", Count: 1},
		{Label: "Memoir", Count: 1},
		{Label: "Owned Genre", Count: 1},
	})
	req(aliceKey, "/api/v1/genres?reading_state=tbr", http.StatusOK, []library.LabelCount{
		{Label: "Sci-Fi", Count: 2},
		{Label: "Fantasy", Count: 1},
		{Label: "Owned Genre", Count: 1},
	})
	req(aliceKey, "/api/v1/genres?ownership=not_owned&reading_state=tbr", http.StatusOK, []library.LabelCount{
		{Label: "Fantasy", Count: 1},
		{Label: "sci-fi", Count: 1},
	})
	req(aliceKey, "/api/v1/genres?reading_state=dnf", http.StatusOK, []library.LabelCount{})
	req(aliceKey, "/api/v1/genres?ownership=borrowed", http.StatusBadRequest, nil)
	req(aliceKey, "/api/v1/genres?reading_state=someday", http.StatusBadRequest, nil)
}
