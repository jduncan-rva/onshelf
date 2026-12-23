package library

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

func TestPrivateTagSearchIsolation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx := context.Background()
	authStore := auth.NewStore(conn)
	alice, err := authStore.SetupAdmin(ctx, "alice@example.test", "Alice", "password123")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	bob, err := authStore.CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	store := NewStore(conn, filepath.Join(dir, "covers"))

	dune, err := store.CreateWork(ctx, alice.ID, CreateWorkInput{Title: "Dune", Authors: []string{"Frank Herbert"}, ISBN: "9780441172719", Owned: true, Tags: []string{"sci-fi", "comfortread"}})
	if err != nil {
		t.Fatalf("create dune: %v", err)
	}
	emma, err := store.CreateWork(ctx, bob.ID, CreateWorkInput{Title: "Emma", Authors: []string{"Jane Austen"}, Owned: true, Tags: []string{"bobsecret"}})
	if err != nil {
		t.Fatalf("create emma: %v", err)
	}

	search := func(userID, q string) []string {
		t.Helper()
		works, total, err := store.ListWorks(ctx, userID, ListFilter{Query: q})
		if err != nil {
			t.Fatalf("ListWorks(%q): %v", q, err)
		}
		if total != len(works) {
			t.Fatalf("ListWorks(%q) total=%d len=%d", q, total, len(works))
		}
		ids := make([]string, 0, len(works))
		for _, w := range works {
			ids = append(ids, w.ID)
		}
		return ids
	}
	expect := func(userID, q string, want ...string) {
		t.Helper()
		got := search(userID, q)
		if len(got) != len(want) {
			t.Fatalf("user %s search %q = %v, want %v", userID, q, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("user %s search %q = %v, want %v", userID, q, got, want)
			}
		}
	}
	checkVerdict := func(userID, q, wantMatchedBy, wantWork string) {
		t.Helper()
		res, err := store.CheckBook(ctx, userID, q, nil)
		if err != nil {
			t.Fatalf("CheckBook(%q): %v", q, err)
		}
		if res.MatchedBy != wantMatchedBy {
			t.Fatalf("CheckBook(%q) matched_by=%q, want %q", q, res.MatchedBy, wantMatchedBy)
		}
		if wantWork == "" {
			if res.Work != nil || len(res.Matches) != 0 {
				t.Fatalf("CheckBook(%q) leaked match %+v", q, res.Matches)
			}
			return
		}
		if res.Work == nil || res.Work.ID != wantWork {
			t.Fatalf("CheckBook(%q) work=%+v, want %s", q, res.Work, wantWork)
		}
	}

	// Own tags, prefix tags, tokenized tags, and mixed catalog/tag terms.
	expect(alice.ID, "comfortread", dune.ID)
	expect(alice.ID, "comfort", dune.ID)
	expect(alice.ID, "fi", dune.ID)
	expect(alice.ID, "herbert comfort", dune.ID)
	expect(alice.ID, "emma comfort")
	expect(bob.ID, "bobsec", emma.ID)
	expect(bob.ID, "austen bobsecret", emma.ID)
	// Other users' tags never match; shared catalog terms always do.
	expect(bob.ID, "comfortread")
	expect(bob.ID, "dune comfortread")
	expect(alice.ID, "bobsecret")
	expect(bob.ID, "Dune")
	expect(bob.ID, "herb")
	checkVerdict(alice.ID, "comfortread", "search", dune.ID)
	checkVerdict(bob.ID, "comfortread", "none", "")
	checkVerdict(bob.ID, "9780441172719", "isbn13", dune.ID)

	// User-scoped tag filter.
	works, _, err := store.ListWorks(ctx, bob.ID, ListFilter{Tags: []string{"comfortread"}})
	if err != nil || len(works) != 0 {
		t.Fatalf("bob tag filter = %v, %v", works, err)
	}
	works, _, err = store.ListWorks(ctx, alice.ID, ListFilter{Tags: []string{"comfortread"}})
	if err != nil || len(works) != 1 || works[0].ID != dune.ID {
		t.Fatalf("alice tag filter = %v, %v", works, err)
	}

	var sharedRowID int64
	if err := conn.QueryRowContext(ctx, `SELECT rowid FROM works_fts WHERE work_id = ?`, dune.ID).Scan(&sharedRowID); err != nil {
		t.Fatal(err)
	}
	// Bob tags Dune with the same word: only Bob's own row makes it searchable for him.
	if _, err := store.UpsertUserState(ctx, bob.ID, dune.ID, UserStateInput{Tags: []string{"comfortread"}}); err != nil {
		t.Fatalf("bob tag dune: %v", err)
	}
	expect(bob.ID, "comfortread", dune.ID)
	// Alice replaces her tags; old ones stop matching, new ones match, Bob's stay his.
	if _, err := store.UpsertUserState(ctx, alice.ID, dune.ID, UserStateInput{Tags: []string{"desertplanet"}}); err != nil {
		t.Fatalf("alice retag: %v", err)
	}
	expect(alice.ID, "comfortread")
	expect(alice.ID, "desert", dune.ID)
	expect(bob.ID, "desertplanet")
	expect(bob.ID, "comfortread", dune.ID)
	checkVerdict(alice.ID, "desertplanet", "search", dune.ID)
	checkVerdict(bob.ID, "desertplanet", "none", "")
	// Non-tag user-state updates leave tags indexed.
	status := "read"
	if _, err := store.UpsertUserState(ctx, alice.ID, dune.ID, UserStateInput{Status: &status}); err != nil {
		t.Fatalf("alice status: %v", err)
	}
	expect(alice.ID, "desertplanet", dune.ID)
	// Removing tags removes them from search.
	if _, err := store.UpsertUserState(ctx, alice.ID, dune.ID, UserStateInput{Tags: []string{}}); err != nil {
		t.Fatalf("alice clear tags: %v", err)
	}
	expect(alice.ID, "desertplanet")
	checkVerdict(alice.ID, "desertplanet", "none", "")
	expect(bob.ID, "comfortread", dune.ID)

	var afterRowID int64
	if err := conn.QueryRowContext(ctx, `SELECT rowid FROM works_fts WHERE work_id = ?`, dune.ID).Scan(&afterRowID); err != nil || afterRowID != sharedRowID {
		t.Fatalf("private updates changed shared index rowid: before=%d after=%d err=%v", sharedRowID, afterRowID, err)
	}

	// Catalog edits still rebuild the shared index.
	newTitle := "Dune Messiah"
	if _, err := store.UpdateWork(ctx, alice.ID, dune.ID, UpdateWorkInput{Title: &newTitle}); err != nil {
		t.Fatalf("update work: %v", err)
	}
	expect(bob.ID, "messiah", dune.ID)

	// Deleting a work cascades user_books and drops its private tag rows.
	if err := store.DeleteWork(ctx, bob.ID, emma.ID); err != nil {
		t.Fatalf("delete work: %v", err)
	}
	var leftover int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(1) FROM user_tags_fts WHERE work_id = ?`, emma.ID).Scan(&leftover); err != nil || leftover != 0 {
		t.Fatalf("leftover tag rows = %d, %v", leftover, err)
	}
}
