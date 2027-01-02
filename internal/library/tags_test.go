package library

import (
	"errors"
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
		got, err := s.ListTags(ctx, id, FacetScope{})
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

func TestListTagsUnicodeCaseGrouping(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, alice, _ := audiobookFixture(t)

	// Index tags are lowercased on write; personal tags keep their spelling.
	both, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Both", Owned: true, Tags: []string{"Épopée"}})
	if err != nil {
		t.Fatal(err)
	}
	idxBoth := []string{"épopée"}
	if _, err := s.UpdateWork(ctx, alice, both.ID, UpdateWorkInput{IndexTags: &idxBoth}); err != nil {
		t.Fatal(err)
	}
	idxOnly := []string{"épopée"}
	indexed, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Indexed", Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateWork(ctx, alice, indexed.ID, UpdateWorkInput{IndexTags: &idxOnly}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Personal", Tags: []string{"épopée", "banane"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Banana", Tags: []string{"banane", "Zèbre"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Fruit", Tags: []string{"apple"}}); err != nil {
		t.Fatal(err)
	}

	got, err := s.ListTags(ctx, alice, FacetScope{})
	if err != nil {
		t.Fatal(err)
	}
	// Count-1 ties sort case-insensitively ("apple" before "Zèbre"); raw bytes
	// would put "Zèbre" first.
	want := []LabelCount{
		{Label: "Épopée", Count: 3},
		{Label: "banane", Count: 2},
		{Label: "apple", Count: 1},
		{Label: "Zèbre", Count: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ListTags = %+v, want %+v", got, want)
	}
}

func TestListTagsScoped(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, alice, bob := audiobookFixture(t)

	ownedTBR, err := s.CreateWork(ctx, alice, CreateWorkInput{
		Title: "Owned TBR", Owned: true, Status: "tbr", Tags: []string{"owned-tbr", "cozy"},
	})
	if err != nil {
		t.Fatal(err)
	}
	wish, err := s.CreateWork(ctx, alice, CreateWorkInput{
		Title: "Wishlist", Status: "tbr", Tags: []string{"wish-tag", "Cozy"},
	})
	if err != nil {
		t.Fatal(err)
	}
	readBook, err := s.CreateWork(ctx, alice, CreateWorkInput{
		Title: "Read Book", Owned: true, Status: "read", Tags: []string{"already-read", "cozy"},
	})
	if err != nil {
		t.Fatal(err)
	}
	idxOwned, idxWish, idxRead := []string{"cozy", "idx-owned"}, []string{"idx-wish"}, []string{"idx-read"}
	for id, tags := range map[string]*[]string{
		ownedTBR.ID: &idxOwned,
		wish.ID:     &idxWish,
		readBook.ID: &idxRead,
	} {
		if _, err := s.UpdateWork(ctx, alice, id, UpdateWorkInput{IndexTags: tags}); err != nil {
			t.Fatal(err)
		}
	}
	// Bob's personal tags on a shared/TBR work must never leak to Alice.
	tbr := "tbr"
	revealTo(t, s, bob, wish.ID)
	if _, err := s.UpsertUserState(ctx, bob, wish.ID, UserStateInput{Status: &tbr, Tags: []string{"bob-secret", "wish-tag"}}); err != nil {
		t.Fatal(err)
	}

	assertTags := func(name string, scope FacetScope, want []LabelCount) {
		t.Helper()
		got, err := s.ListTags(ctx, alice, scope)
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", name, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s = %+v, want %+v", name, got, want)
		}
	}

	assertTags("omitted", FacetScope{}, []LabelCount{
		{Label: "Cozy", Count: 3},
		{Label: "already-read", Count: 1},
		{Label: "idx-owned", Count: 1},
		{Label: "idx-read", Count: 1},
		{Label: "idx-wish", Count: 1},
		{Label: "owned-tbr", Count: 1},
		{Label: "wish-tag", Count: 1},
	})
	assertTags("tbr", FacetScope{ReadingState: "tbr"}, []LabelCount{
		{Label: "Cozy", Count: 2},
		{Label: "idx-owned", Count: 1},
		{Label: "idx-wish", Count: 1},
		{Label: "owned-tbr", Count: 1},
		{Label: "wish-tag", Count: 1},
	})
	assertTags("wishlist", FacetScope{Ownership: "not_owned", ReadingState: "tbr"}, []LabelCount{
		{Label: "Cozy", Count: 1},
		{Label: "idx-wish", Count: 1},
		{Label: "wish-tag", Count: 1},
	})
	assertTags("owned tbr", FacetScope{Ownership: "owned", ReadingState: "tbr"}, []LabelCount{
		{Label: "cozy", Count: 1},
		{Label: "idx-owned", Count: 1},
		{Label: "owned-tbr", Count: 1},
	})
	assertTags("read", FacetScope{ReadingState: "read"}, []LabelCount{
		{Label: "already-read", Count: 1},
		{Label: "cozy", Count: 1},
		{Label: "idx-read", Count: 1},
	})
	assertTags("empty slice", FacetScope{ReadingState: "dnf"}, []LabelCount{})

	for _, bad := range []FacetScope{
		{Ownership: "invalid"},
		{ReadingState: "invalid"},
	} {
		if _, err := s.ListTags(ctx, alice, bad); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("scope %+v: err = %v, want ErrInvalidInput", bad, err)
		}
	}
}
