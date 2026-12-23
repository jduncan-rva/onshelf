package library

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

func TestListTags(t *testing.T) {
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
	s := NewStore(conn, filepath.Join(dir, "covers"))
	check := func(id string, want []LabelCount) {
		t.Helper()
		got, err := s.ListTags(ctx, id)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("ListTags = %v, %v; want %v", got, err, want)
		}
	}
	check(a.ID, []LabelCount{})
	shared, err := s.CreateWork(ctx, a.ID, CreateWorkInput{Title: "Shared", Owned: true, Tags: []string{" Comfort ", "comfort", "Zebra", " "}})
	if err != nil {
		t.Fatal(err)
	}
	private, err := s.CreateWork(ctx, a.ID, CreateWorkInput{Title: "Private", Tags: []string{"comfort", "Apple"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertUserState(ctx, b.ID, shared.ID, UserStateInput{Tags: []string{"Secret"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateWork(ctx, b.ID, CreateWorkInput{Title: "Other", Tags: []string{"Hidden"}}); err != nil {
		t.Fatal(err)
	}
	check(a.ID, []LabelCount{{Label: "Comfort", Count: 2}, {Label: "Apple", Count: 1}, {Label: "Zebra", Count: 1}})
	check(b.ID, []LabelCount{{Label: "Hidden", Count: 1}, {Label: "Secret", Count: 1}})
	works, total, err := s.ListWorks(ctx, a.ID, ListFilter{Tags: []string{" COMFORT "}})
	if err != nil || total != 2 || len(works) != 2 {
		t.Fatalf("filter: %d %v %v", total, works, err)
	}
	if _, err := s.UpsertUserState(ctx, a.ID, shared.ID, UserStateInput{Tags: []string{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertUserState(ctx, a.ID, private.ID, UserStateInput{Tags: []string{"New"}}); err != nil {
		t.Fatal(err)
	}
	check(a.ID, []LabelCount{{Label: "New", Count: 1}})
}
