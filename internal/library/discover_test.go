package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"modernc.org/sqlite"
)

func newDiscoverTestEnv(t *testing.T) (*Store, *auth.Store, string, string, *time.Time) {
	t.Helper()
	return newDiscoverTestEnvAt(t, filepath.Join(t.TempDir(), "onshelf.db"))
}

func newDiscoverTestEnvAt(t *testing.T, path string) (*Store, *auth.Store, string, string, *time.Time) {
	t.Helper()
	conn, err := db.Open(path)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	authStore := auth.NewStore(conn)
	ctx := context.Background()
	alice, err := authStore.SetupAdmin(ctx, "alice@example.test", "Alice", "password123")
	if err != nil {
		t.Fatalf("setup alice: %v", err)
	}
	bob, err := authStore.CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	store := NewStore(conn, t.TempDir())
	store.now = func() time.Time { return now }
	return store, authStore, alice.ID, bob.ID, &now
}

func ptrFloat(v float64) *float64 { return &v }
func ptrStr(v string) *string     { return &v }

func TestDiscoverRailSnapshot(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "onshelf.db")
	reader, _, userID, _, now := newDiscoverTestEnvAt(t, path)
	oldGen := now.UnixMilli()

	if err := reader.ReplaceDiscoverCandidates(ctx, userID, []DiscoverCandidate{
		{Title: "Old first"}, {Title: "Old second"},
	}, 5, DiscoverRequest{}); err != nil {
		t.Fatalf("seed old generation: %v", err)
	}
	if err := reader.SetDiscoverStatus(ctx, userID, DiscoverStatusUnavailable, "refresh failed", 5, DiscoverRequest{}); err != nil {
		t.Fatalf("mark old generation unavailable: %v", err)
	}

	writerDB, err := db.Open(path)
	if err != nil {
		t.Fatalf("open writer: %v", err)
	}
	t.Cleanup(func() { _ = writerDB.Close() })
	writer := NewStore(writerDB, t.TempDir())
	newTime := now.Add(time.Hour)
	writer.now = func() time.Time { return newTime }

	// SQLite calls the connection-local authorizer while preparing the candidate
	// read. Commit a replacement on the other connection before that read steps.
	var replaced bool
	var replaceErr error
	conn, err := reader.db.Conn(ctx)
	if err != nil {
		t.Fatalf("get reader connection: %v", err)
	}
	err = conn.Raw(func(driverConn any) error {
		return driverConn.(sqlite.AuthorizerRegisterer).RegisterAuthorizer(func(action sqlite.AuthorizerActionCode, table, _, _, _ string) sqlite.AuthorizerReturnCode {
			if action == sqlite.AuthRead && table == "discover_candidates" && !replaced {
				replaced = true
				replaceErr = writer.ReplaceDiscoverCandidates(ctx, userID, []DiscoverCandidate{{Title: "New pick"}}, 5, DiscoverRequest{})
			}
			return sqlite.AuthorizerOK
		})
	})
	_ = conn.Close() // Return the physical connection to the single-connection pool.
	if err != nil {
		t.Fatalf("install reader authorizer: %v", err)
	}

	assertRail := func(status string, generation int64, wantTitles ...string) {
		t.Helper()
		rail, err := reader.GetDiscoverRail(ctx, userID)
		if err != nil {
			t.Fatalf("get rail: %v", err)
		}
		if !replaced || replaceErr != nil {
			t.Fatalf("competing replacement called=%v, err=%v", replaced, replaceErr)
		}
		titles := make([]string, 0, len(rail.Candidates))
		for _, candidate := range rail.Candidates {
			titles = append(titles, candidate.Title)
		}
		if rail.Status != status || rail.GeneratedAt == nil || *rail.GeneratedAt != generation || !reflect.DeepEqual(titles, wantTitles) {
			t.Fatalf("rail = %+v, want status %q, generation %d, titles %v", rail, status, generation, wantTitles)
		}
	}

	assertRail(DiscoverStatusUnavailable, oldGen, "Old first", "Old second")
	assertRail(DiscoverStatusReady, newTime.UnixMilli(), "New pick")
}

func TestDiscoverTwoUserIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, aliceID, bobID, _ := newDiscoverTestEnv(t)

	// Alice owns and rated a book; Bob has no library activity.
	aliceWork, err := store.CreateWork(ctx, aliceID, CreateWorkInput{
		Title:              "Piranesi",
		Authors:            []string{"Susanna Clarke"},
		OpenLibraryWorkKey: "/works/OL20807447W",
		Owned:              true,
		Status:             "read",
		Rating:             ptrFloat(5.0),
	})
	if err != nil {
		t.Fatalf("create alice work: %v", err)
	}
	if aliceWork.ID == "" {
		t.Fatal("expected alice work id")
	}

	if err := store.ReplaceDiscoverCandidates(ctx, aliceID, []DiscoverCandidate{
		{
			Title:              "The Starless Sea",
			Authors:            []string{"Erin Morgenstern"},
			OpenLibraryWorkKey: "/works/OL20000001W",
			Reason:             "Matches your love of labyrinthine atmosphere.",
		},
		{
			Title:              "Jonathan Strange & Mr Norrell",
			Authors:            []string{"Susanna Clarke"},
			OpenLibraryWorkKey: "/works/OL20000002W",
			Reason:             "Same author as Piranesi.",
		},
	}, 1, DiscoverRequest{}); err != nil {
		t.Fatalf("replace alice candidates: %v", err)
	}
	aliceRail, err := store.GetDiscoverRail(ctx, aliceID)
	if err != nil {
		t.Fatalf("get alice rail: %v", err)
	}
	if len(aliceRail.Candidates) != 2 {
		t.Fatalf("expected 2 alice candidates, got %d", len(aliceRail.Candidates))
	}

	// Alice dismisses Jonathan Strange.
	if err := store.DismissDiscoverCandidate(ctx, aliceID, aliceRail.Candidates[1].ID); err != nil {
		t.Fatalf("alice dismiss: %v", err)
	}

	// Bob starts pending with no candidates.
	bobRail, err := store.GetDiscoverRail(ctx, bobID)
	if err != nil {
		t.Fatalf("get bob rail: %v", err)
	}
	if bobRail.Status != DiscoverStatusPending || bobRail.GeneratedAt != nil || len(bobRail.Candidates) != 0 {
		t.Fatalf("unexpected initial bob rail: %+v", bobRail)
	}

	// Bob cannot dismiss or wishlist Alice's candidate.
	if err := store.DismissDiscoverCandidate(ctx, bobID, aliceRail.Candidates[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob dismiss alice candidate: got %v, want ErrNotFound", err)
	}
	if _, err := store.WishlistDiscoverCandidate(ctx, bobID, aliceRail.Candidates[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob wishlist alice candidate: got %v, want ErrNotFound", err)
	}

	// Bob's rail does NOT exclude Alice's owned work or Alice's dismissed book.
	if err := store.ReplaceDiscoverCandidates(ctx, bobID, []DiscoverCandidate{
		{Title: "Piranesi", Authors: []string{"Susanna Clarke"}, OpenLibraryWorkKey: "/works/OL20807447W"},
		{Title: "Jonathan Strange & Mr Norrell", Authors: []string{"Susanna Clarke"}, OpenLibraryWorkKey: "/works/OL20000002W"},
	}, 0, DiscoverRequest{}); err != nil {
		t.Fatalf("replace bob candidates: %v", err)
	}
	bobRail, err = store.GetDiscoverRail(ctx, bobID)
	if err != nil {
		t.Fatalf("get bob rail after replace: %v", err)
	}
	if len(bobRail.Candidates) != 2 {
		t.Fatalf("expected Bob to keep both books (Alice isolation), got %d", len(bobRail.Candidates))
	}

	// Bob's profile contains none of Alice's books.
	bobProfile, err := store.GetDiscoverProfile(ctx, bobID)
	if err != nil {
		t.Fatalf("get bob profile: %v", err)
	}
	if bobProfile.HistoryCount != 0 || len(bobProfile.Books) != 0 {
		t.Fatalf("expected empty bob profile, got %+v", bobProfile)
	}

	// Deleting a user cascades Discover state, candidates, and dismissals.
	if _, err := store.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, aliceID); err != nil {
		t.Fatalf("delete alice: %v", err)
	}
	var leftover int
	if err := store.db.QueryRowContext(ctx, `
		SELECT (SELECT COUNT(*) FROM discover_state WHERE user_id = ?) +
		       (SELECT COUNT(*) FROM discover_candidates WHERE user_id = ?) +
		       (SELECT COUNT(*) FROM discover_dismissals WHERE user_id = ?)
	`, aliceID, aliceID, aliceID).Scan(&leftover); err != nil {
		t.Fatalf("check cascade: %v", err)
	}
	if leftover != 0 {
		t.Fatalf("expected 0 leftover discover rows for deleted user, got %d", leftover)
	}
	rows, err := store.db.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatalf("foreign_key_check: %v", err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Fatal("expected zero foreign key violations")
	}
}

func TestDiscoverOwnLibraryAndDismissalExclusion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, aliceID, bobID, _ := newDiscoverTestEnv(t)

	// Owned copy (OL key match).
	if _, err := store.CreateWork(ctx, aliceID, CreateWorkInput{
		Title: "Dune", Authors: []string{"Frank Herbert"}, OpenLibraryWorkKey: "/works/OL1W", Owned: true, Status: "none",
	}); err != nil {
		t.Fatalf("create owned: %v", err)
	}
	// Non-none user_book without copy (ISBN-13 stored, candidate uses ISBN-10).
	if _, err := store.CreateWork(ctx, aliceID, CreateWorkInput{
		Title: "Neuromancer", Authors: []string{"William Gibson"}, ISBN: "9780441569595", Status: "tbr",
	}); err != nil {
		t.Fatalf("create tbr: %v", err)
	}
	// Read book matched only by normalized title/first author.
	if _, err := store.CreateWork(ctx, aliceID, CreateWorkInput{
		Title: "The Hobbit", Authors: []string{"J.R.R. Tolkien"}, Status: "read",
	}); err != nil {
		t.Fatalf("create read: %v", err)
	}
	// Up Next work (status=none, no copy, only queued in Up Next).
	upNextWork, err := store.CreateWork(ctx, aliceID, CreateWorkInput{
		Title: "Solaris", Authors: []string{"Stanislaw Lem"}, OpenLibraryWorkKey: "/works/OL4W", Status: "none",
	})
	if err != nil {
		t.Fatalf("create up next work: %v", err)
	}
	// Add temporary copy to make it visible so AddToUpNext accepts it, then remove copy.
	if _, err := store.AddCopy(ctx, aliceID, upNextWork.ID, CopyInput{Format: "paperback", Quantity: 1}); err != nil {
		t.Fatalf("add temp copy: %v", err)
	}
	if err := store.AddToUpNext(ctx, aliceID, upNextWork.ID, nil); err != nil {
		t.Fatalf("add up next: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `DELETE FROM copies WHERE work_id = ?`, upNextWork.ID); err != nil {
		t.Fatalf("delete temp copy: %v", err)
	}
	// Adding the temp print copy defaulted Alice's status to tbr; reset it so only Up Next remains.
	if _, err := store.db.ExecContext(ctx, `UPDATE user_books SET status = 'none' WHERE user_id = ? AND work_id = ?`, aliceID, upNextWork.ID); err != nil {
		t.Fatalf("reset temp copy tbr: %v", err)
	}
	// Solaris must qualify solely through Alice's Up Next slot: no copy, no non-none user_book, no read run.
	var queued, altSignals int
	if err := store.db.QueryRowContext(ctx, `
		SELECT (SELECT COUNT(*) FROM user_up_next WHERE user_id = ? AND work_id = ?),
		       (SELECT COUNT(*) FROM copies WHERE work_id = ?) +
		       (SELECT COUNT(*) FROM user_books WHERE user_id = ? AND work_id = ? AND status != 'none') +
		       (SELECT COUNT(*) FROM read_runs WHERE user_id = ? AND work_id = ?)
	`, aliceID, upNextWork.ID, upNextWork.ID, aliceID, upNextWork.ID, aliceID, upNextWork.ID).Scan(&queued, &altSignals); err != nil {
		t.Fatalf("check up next fixture: %v", err)
	}
	if queued != 1 || altSignals != 0 {
		t.Fatalf("solaris fixture: up_next rows = %d (want 1), alternate signals = %d (want 0)", queued, altSignals)
	}
	// Unset user_book (status='none', no copy/run/up_next) must NOT be excluded.
	if _, err := store.CreateWork(ctx, aliceID, CreateWorkInput{
		Title: "Cleared Entry", Authors: []string{"Pat Test"}, OpenLibraryWorkKey: "/works/OL5W", Status: "none",
	}); err != nil {
		t.Fatalf("create none work: %v", err)
	}
	// Another user's owned copy must NOT be excluded.
	if _, err := store.CreateWork(ctx, bobID, CreateWorkInput{
		Title: "Bob Only Book", Authors: []string{"Bob Author"}, OpenLibraryWorkKey: "/works/OL6W", Owned: true, Status: "read",
	}); err != nil {
		t.Fatalf("create bob work: %v", err)
	}
	// Ownerless legacy copy must NOT be excluded.
	ownerless, err := store.CommitWork(ctx, "", CreateWorkInput{
		Title: "Legacy Copy Book", Authors: []string{"Legacy Author"}, OpenLibraryWorkKey: "/works/OL7W",
	})
	if err != nil {
		t.Fatalf("create ownerless work: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO copies (id, work_id, format, quantity, owner_user_id, created_at, updated_at) VALUES (?, ?, 'paperback', 1, NULL, 1, 1)`, db.NewID(), ownerless.WorkID); err != nil {
		t.Fatalf("insert ownerless copy: %v", err)
	}

	batch := []DiscoverCandidate{
		{Title: "Dune", Authors: []string{"Frank Herbert"}, OpenLibraryWorkKey: "/works/OL1W"},
		{Title: "Something Else", Authors: []string{"Other"}, ISBN10: "0441569595"}, // matches Neuromancer ISBN-13
		{Title: "Hobbit", Authors: []string{"J. R. R. Tolkien"}},
		{Title: "Solaris", Authors: []string{"Stanislaw Lem"}, OpenLibraryWorkKey: "/works/OL4W"},
		{Title: "Cleared Entry", Authors: []string{"Pat Test"}, OpenLibraryWorkKey: "/works/OL5W"},
		{Title: "Bob Only Book", Authors: []string{"Bob Author"}, OpenLibraryWorkKey: "/works/OL6W"},
		{Title: "Legacy Copy Book", Authors: []string{"Legacy Author"}, OpenLibraryWorkKey: "/works/OL7W"},
		{Title: "Keep 1", Authors: []string{"A"}, OpenLibraryWorkKey: "/works/OL101W"},
		{Title: "Keep 1 Duplicate", Authors: []string{"A"}, OpenLibraryWorkKey: "/works/OL101W"},
	}
	for i := 2; i <= 10; i++ {
		batch = append(batch, DiscoverCandidate{
			Title:              fmt.Sprintf("Keep %d", i),
			Authors:            []string{"A"},
			OpenLibraryWorkKey: fmt.Sprintf("/works/OL%dW", 100+i),
		})
	}

	if err := store.ReplaceDiscoverCandidates(ctx, aliceID, batch, 1, DiscoverRequest{}); err != nil {
		t.Fatalf("replace candidates: %v", err)
	}
	rail, err := store.GetDiscoverRail(ctx, aliceID)
	if err != nil {
		t.Fatalf("get rail: %v", err)
	}
	kept := rail.Candidates
	// Up Next alone puts Solaris in Alice's profile; Bob's profile never contains it.
	aliceProfile, err := store.GetDiscoverProfile(ctx, aliceID)
	if err != nil {
		t.Fatalf("get alice profile: %v", err)
	}
	bobProfile, err := store.GetDiscoverProfile(ctx, bobID)
	if err != nil {
		t.Fatalf("get bob profile: %v", err)
	}
	inProfile := func(p *DiscoverProfile, title string) bool {
		for _, b := range p.Books {
			if b.Title == title {
				return true
			}
		}
		return false
	}
	if !inProfile(aliceProfile, "Solaris") {
		t.Fatalf("expected Up Next-only Solaris in alice profile, got %+v", aliceProfile.Books)
	}
	if inProfile(bobProfile, "Solaris") {
		t.Fatalf("alice Up Next work leaked into bob profile: %+v", bobProfile.Books)
	}
	if len(kept) != DiscoverMaxCandidates {
		t.Fatalf("expected cap %d, got %d: %+v", DiscoverMaxCandidates, len(kept), kept)
	}
	gotTitles := make([]string, len(kept))
	for i, c := range kept {
		gotTitles[i] = c.Title
	}
	wantTitles := []string{"Cleared Entry", "Bob Only Book", "Legacy Copy Book", "Keep 1", "Keep 2", "Keep 3", "Keep 4", "Keep 5"}
	if !reflect.DeepEqual(gotTitles, wantTitles) {
		t.Fatalf("kept titles = %v, want %v", gotTitles, wantTitles)
	}
	if err := store.ReplaceDiscoverCandidates(ctx, bobID, []DiscoverCandidate{
		{Title: "Solaris", Authors: []string{"Stanislaw Lem"}, OpenLibraryWorkKey: "/works/OL4W"},
	}, 0, DiscoverRequest{}); err != nil {
		t.Fatalf("replace bob solaris candidate: %v", err)
	}
	bobRail, err := store.GetDiscoverRail(ctx, bobID)
	if err != nil {
		t.Fatalf("get bob rail: %v", err)
	}
	if len(bobRail.Candidates) != 1 || bobRail.Candidates[0].Title != "Solaris" {
		t.Fatalf("alice up next must not exclude solaris for bob, got %+v", bobRail.Candidates)
	}

	// Dismiss "Keep 1" and confirm dismissal survives future replaces by both OL key and normalized title/author.
	if err := store.DismissDiscoverCandidate(ctx, aliceID, kept[3].ID); err != nil {
		t.Fatalf("dismiss keep 1: %v", err)
	}
	if err := store.ReplaceDiscoverCandidates(ctx, aliceID, []DiscoverCandidate{
		{Title: "Keep 1 Renamed Edition", Authors: []string{"Someone"}, OpenLibraryWorkKey: "/works/OL101W"},
		{Title: "The Keep 1", Authors: []string{"a."}, OpenLibraryWorkKey: "/works/OL999W"},
		{Title: "Fresh Pick", Authors: []string{"New Author"}, OpenLibraryWorkKey: "/works/OL888W"},
	}, 1, DiscoverRequest{}); err != nil {
		t.Fatalf("replace after dismiss: %v", err)
	}
	rail, err = store.GetDiscoverRail(ctx, aliceID)
	if err != nil {
		t.Fatalf("get rail after dismiss: %v", err)
	}
	if len(rail.Candidates) != 1 || rail.Candidates[0].Title != "Fresh Pick" {
		t.Fatalf("expected only Fresh Pick after dismissal, got %+v", rail.Candidates)
	}
}

func TestDiscoverWishlistBehavior(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, aliceID, bobID, _ := newDiscoverTestEnv(t)

	// Existing work Alice already read, and another Alice DNF'd.
	readWork, err := store.CreateWork(ctx, aliceID, CreateWorkInput{
		Title: "Already Read", Authors: []string{"Author R"}, OpenLibraryWorkKey: "/works/OLR1W", Status: "read",
	})
	if err != nil {
		t.Fatalf("create read work: %v", err)
	}
	dnfWork, err := store.CreateWork(ctx, aliceID, CreateWorkInput{
		Title: "Already DNF", Authors: []string{"Author D"}, OpenLibraryWorkKey: "/works/OLD1W", Status: "dnf",
	})
	if err != nil {
		t.Fatalf("create dnf work: %v", err)
	}
	// Existing work owned only by Bob.
	bobWork, err := store.CreateWork(ctx, bobID, CreateWorkInput{
		Title: "Bob Owned", Authors: []string{"Author B"}, OpenLibraryWorkKey: "/works/OLB1W", Owned: true, Status: "read",
	})
	if err != nil {
		t.Fatalf("create bob work: %v", err)
	}

	// Seed candidates directly so we can exercise wishlisting even for works matching existing read/dnf status.
	now := store.now().UnixMilli()
	seed := []struct {
		id, title, author, olKey, isbn13, cover string
	}{
		{"cand-new", "Brand New Book", "New Author", "/works/OLNEW1W", "9780441172719", "https://covers.openlibrary.org/b/id/123-L.jpg?default=false"},
		{"cand-read", "Already Read", "Author R", "/works/OLR1W", "", ""},
		{"cand-dnf", "Already DNF", "Author D", "/works/OLD1W", "", ""},
		{"cand-bob", "Bob Owned", "Author B", "/works/OLB1W", "", ""},
	}
	for i, s := range seed {
		if _, err := store.db.ExecContext(ctx, `
			INSERT INTO discover_candidates (id, user_id, position, title, authors_json, openlibrary_work_key, isbn13, cover_url, first_published_year, reason, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1999, 'Great match', ?)
		`, s.id, aliceID, i, s.title, encodeStringSlice([]string{s.author}), s.olKey, s.isbn13, s.cover, now); err != nil {
			t.Fatalf("seed candidate %s: %v", s.id, err)
		}
	}

	// 1. Brand new book -> unowned TBR with OL key, ISBN, and cover_source_url.
	wNew, err := store.WishlistDiscoverCandidate(ctx, aliceID, "cand-new")
	if err != nil {
		t.Fatalf("wishlist new: %v", err)
	}
	if wNew.Owned || wNew.UserStatus != "tbr" || wNew.OpenLibraryWorkKey != "/works/OLNEW1W" || wNew.PrimaryISBN != "9780441172719" {
		t.Fatalf("unexpected wishlisted new work: %+v", wNew)
	}
	var coverSource string
	if err := store.db.QueryRowContext(ctx, `SELECT cover_source_url FROM works WHERE id = ?`, wNew.ID).Scan(&coverSource); err != nil {
		t.Fatalf("load cover_source_url: %v", err)
	}
	if coverSource != "https://covers.openlibrary.org/b/id/123-L.jpg?default=false" {
		t.Fatalf("cover_source_url = %q", coverSource)
	}

	// 2. Existing read work -> status preserved as read, unowned.
	wRead, err := store.WishlistDiscoverCandidate(ctx, aliceID, "cand-read")
	if err != nil {
		t.Fatalf("wishlist read: %v", err)
	}
	if wRead.ID != readWork.ID || wRead.UserStatus != "read" || wRead.Owned {
		t.Fatalf("expected preserved read status on %s, got %+v", readWork.ID, wRead)
	}

	// 3. Existing dnf work -> status preserved as dnf, unowned.
	wDNF, err := store.WishlistDiscoverCandidate(ctx, aliceID, "cand-dnf")
	if err != nil {
		t.Fatalf("wishlist dnf: %v", err)
	}
	if wDNF.ID != dnfWork.ID || wDNF.UserStatus != "dnf" || wDNF.Owned {
		t.Fatalf("expected preserved dnf status on %s, got %+v", dnfWork.ID, wDNF)
	}

	// 4. Work owned only by Bob -> unowned TBR for Alice; Bob's copy/status untouched.
	wBob, err := store.WishlistDiscoverCandidate(ctx, aliceID, "cand-bob")
	if err != nil {
		t.Fatalf("wishlist bob work: %v", err)
	}
	if wBob.ID != bobWork.ID || wBob.UserStatus != "tbr" || wBob.Owned {
		t.Fatalf("expected unowned tbr for alice on bob work, got %+v", wBob)
	}
	bobView, err := store.GetWork(ctx, bobID, bobWork.ID)
	if err != nil {
		t.Fatalf("bob view: %v", err)
	}
	if !bobView.Owned || bobView.UserStatus != "read" {
		t.Fatalf("bob ownership/status altered: %+v", bobView)
	}

	// All four candidates were deleted from Discover.
	rail, err := store.GetDiscoverRail(ctx, aliceID)
	if err != nil {
		t.Fatalf("get rail: %v", err)
	}
	if len(rail.Candidates) != 0 {
		t.Fatalf("expected empty candidates after wishlisting all, got %+v", rail.Candidates)
	}
}

func TestDiscoverProfileExcludesReflectionAndSummary(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, aliceID, bobID, _ := newDiscoverTestEnv(t)

	w1, err := store.CreateWork(ctx, aliceID, CreateWorkInput{
		Title: "The Dispossessed", Authors: []string{"Ursula K. Le Guin"}, Status: "read", Rating: ptrFloat(4.75),
	})
	if err != nil {
		t.Fatalf("create w1: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE works SET genres_json = ? WHERE id = ?`, `["science fiction","philosophical"]`, w1.ID); err != nil {
		t.Fatalf("set genres: %v", err)
	}
	const (
		secretReflection = "SECRET_REFLECTION_DO_NOT_LEAK"
		secretSummary    = "SECRET_SUMMARY_DO_NOT_LEAK"
	)
	if _, err := store.UpsertUserState(ctx, aliceID, w1.ID, UserStateInput{
		Reflection: ptrStr(secretReflection),
		Impression: &Impression{
			Summary: secretSummary,
			Moods:   []string{"reflective", "challenging"},
			Pace:    ptrStr("medium"),
			Worked:  []string{"ideas", "characters"},
			Dragged: []string{"pacing"},
			Keep:    ptrStr("reread"),
		},
	}); err != nil {
		t.Fatalf("upsert state w1: %v", err)
	}
	if _, err := store.AddReadRun(ctx, aliceID, w1.ID, ReadRunInput{
		Status: "finished", FinishedAt: "2026-03-14", Source: "manual",
	}); err != nil {
		t.Fatalf("add read run: %v", err)
	}

	w2, err := store.CreateWork(ctx, aliceID, CreateWorkInput{
		Title: "Stopped Book", Authors: []string{"Other Author"}, Status: "dnf",
	})
	if err != nil {
		t.Fatalf("create w2: %v", err)
	}
	if _, err := store.UpsertUserState(ctx, aliceID, w2.ID, UserStateInput{
		Impression: &Impression{
			Moods:     []string{"dark"},
			DNFReason: ptrStr("pacing"),
			Keep:      ptrStr("unhaul"),
		},
	}); err != nil {
		t.Fatalf("upsert state w2: %v", err)
	}

	// Bob's book must never appear in Alice's profile.
	if _, err := store.CreateWork(ctx, bobID, CreateWorkInput{
		Title: "Bob Secret Read", Authors: []string{"Bob Author"}, Status: "read", Rating: ptrFloat(5.0),
	}); err != nil {
		t.Fatalf("create bob book: %v", err)
	}

	profile, err := store.GetDiscoverProfile(ctx, aliceID)
	if err != nil {
		t.Fatalf("get profile: %v", err)
	}
	if profile.HistoryCount != 1 || len(profile.Books) != 2 {
		t.Fatalf("unexpected profile counts: %+v", profile)
	}
	raw, err := json.Marshal(profile)
	if err != nil {
		t.Fatalf("marshal profile: %v", err)
	}
	js := string(raw)
	for _, forbidden := range []string{secretReflection, secretSummary, `"reflection"`, `"summary"`, "Bob Secret Read"} {
		if strings.Contains(js, forbidden) {
			t.Fatalf("profile JSON leaked %q: %s", forbidden, js)
		}
	}
	first := profile.Books[0]
	if first.Title != "The Dispossessed" || first.ReadCount != 1 || first.FinishedAt != "2026-03-14" ||
		first.Pace != "medium" || first.Keep != "reread" ||
		!reflect.DeepEqual(first.Moods, []string{"reflective", "challenging"}) ||
		!reflect.DeepEqual(first.Worked, []string{"ideas", "characters"}) ||
		!reflect.DeepEqual(first.Dragged, []string{"pacing"}) ||
		!reflect.DeepEqual(first.Genres, []string{"science fiction", "philosophical"}) {
		t.Fatalf("unexpected first profile book: %+v", first)
	}
	if profile.Books[1].DNFReason != "pacing" || profile.Books[1].Keep != "unhaul" {
		t.Fatalf("unexpected dnf profile book: %+v", profile.Books[1])
	}
}

func TestDiscoverDueUserRulesAndStatusPreservation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, aliceID, bobID, now := newDiscoverTestEnv(t)

	// Mark Bob evaluated so we only check Alice cleanly.
	if err := store.SetDiscoverStatus(ctx, bobID, DiscoverStatusInsufficientHistory, "", 0, DiscoverRequest{}); err != nil {
		t.Fatalf("set bob status: %v", err)
	}
	isDue := func(userID string) bool {
		t.Helper()
		due, err := store.ListDueDiscoverUsers(ctx)
		if err != nil {
			t.Fatalf("list due: %v", err)
		}
		for _, u := range due {
			if u.UserID == userID {
				return true
			}
		}
		return false
	}

	// Never evaluated -> due immediately.
	if !isDue(aliceID) {
		t.Fatal("expected never-evaluated user to be due")
	}

	// Mark insufficient_history with current count 0 -> NOT due even 30 days later.
	if err := store.SetDiscoverStatus(ctx, aliceID, DiscoverStatusInsufficientHistory, "", 0, DiscoverRequest{}); err != nil {
		t.Fatalf("set insufficient_history: %v", err)
	}
	if isDue(aliceID) {
		t.Fatal("expected insufficient_history with unchanged count not to be due")
	}
	*now = now.Add(30 * 24 * time.Hour)
	if isDue(aliceID) {
		t.Fatal("expected insufficient_history to stay quiet after 30 days without count change")
	}

	// Adding a finished/rated book changes count -> now due.
	if _, err := store.CreateWork(ctx, aliceID, CreateWorkInput{
		Title: "Finished One", Authors: []string{"Auth"}, Status: "read",
	}); err != nil {
		t.Fatalf("create finished work: %v", err)
	}
	if !isDue(aliceID) {
		t.Fatal("expected insufficient_history user to be due after count change")
	}

	// Update count to 1 -> quiet again until manual refresh.
	if err := store.SetDiscoverStatus(ctx, aliceID, DiscoverStatusInsufficientHistory, "", 1, DiscoverRequest{}); err != nil {
		t.Fatalf("set insufficient_history count 1: %v", err)
	}
	if isDue(aliceID) {
		t.Fatal("expected quiet after updating insufficient_history count")
	}
	if err := store.RequestDiscoverRefresh(ctx, aliceID); err != nil {
		t.Fatalf("request refresh: %v", err)
	}
	if !isDue(aliceID) {
		t.Fatal("expected user to be due after manual refresh")
	}
	profile, err := store.GetDiscoverProfile(ctx, aliceID)
	if err != nil {
		t.Fatalf("get profile after refresh: %v", err)
	}

	// Replace candidates -> ready, generated_at set, not due until > 7 days.
	genTime := now.UnixMilli()
	if err := store.ReplaceDiscoverCandidates(ctx, aliceID, []DiscoverCandidate{
		{Title: "Cached Pick", Authors: []string{"Cached Author"}, OpenLibraryWorkKey: "/works/OLC1W", Reason: "Cached."},
	}, 1, profile.Request); err != nil {
		t.Fatalf("replace candidates: %v", err)
	}
	if isDue(aliceID) {
		t.Fatal("expected fresh ready user not to be due")
	}
	*now = now.Add(6 * 24 * time.Hour)
	if isDue(aliceID) {
		t.Fatal("expected ready user at 6d not to be due")
	}
	*now = now.Add(24*time.Hour + time.Minute)
	if !isDue(aliceID) {
		t.Fatal("expected ready user past 7d to be due")
	}

	// Mark unavailable -> keeps cached candidates and original generated_at; retry after > 6h.
	if err := store.SetDiscoverStatus(ctx, aliceID, DiscoverStatusUnavailable, "provider timeout", 1, DiscoverRequest{}); err != nil {
		t.Fatalf("set unavailable: %v", err)
	}
	rail, err := store.GetDiscoverRail(ctx, aliceID)
	if err != nil {
		t.Fatalf("get rail unavailable: %v", err)
	}
	if rail.Status != DiscoverStatusUnavailable || rail.GeneratedAt == nil || *rail.GeneratedAt != genTime || len(rail.Candidates) != 1 {
		t.Fatalf("expected cached candidate and generated_at preserved on unavailable, got %+v", rail)
	}
	*now = now.Add(5 * time.Hour)
	if isDue(aliceID) {
		t.Fatal("expected unavailable user at 5h not to be due")
	}
	*now = now.Add(time.Hour + time.Minute)
	if !isDue(aliceID) {
		t.Fatal("expected unavailable user past 6h to be due")
	}

	// Manual refresh keeps cached candidates and generated_at visible while pending.
	if err := store.RequestDiscoverRefresh(ctx, aliceID); err != nil {
		t.Fatalf("request refresh with cache: %v", err)
	}
	rail, err = store.GetDiscoverRail(ctx, aliceID)
	if err != nil {
		t.Fatalf("get rail pending: %v", err)
	}
	if rail.Status != DiscoverStatusPending || rail.GeneratedAt == nil || *rail.GeneratedAt != genTime || len(rail.Candidates) != 1 {
		t.Fatalf("expected cached candidate and generated_at preserved on pending, got %+v", rail)
	}

	// SetDiscoverStatus rejects ready.
	if err := store.SetDiscoverStatus(ctx, aliceID, DiscoverStatusReady, "", 1, DiscoverRequest{}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for ready in SetDiscoverStatus, got %v", err)
	}
}

func TestDiscoverProfileCapPrioritizesSignalAndKeepsExclusions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, aliceID, _, _ := newDiscoverTestEnv(t)

	create := func(title, key, status string) *WorkDetail {
		t.Helper()
		w, err := store.CreateWork(ctx, aliceID, CreateWorkInput{
			Title: title, Authors: []string{"Author"}, OpenLibraryWorkKey: key, Status: status,
		})
		if err != nil {
			t.Fatalf("create %s: %v", title, err)
		}
		return w
	}
	for i := 0; i < 50; i++ {
		create(fmt.Sprintf("Read %02d", i), fmt.Sprintf("/works/OLR%dW", i), "read")
	}
	rich := create("Zed Rich", "/works/OLZ1W", "read")
	if _, err := store.UpsertUserState(ctx, aliceID, rich.ID, UserStateInput{
		Impression: &Impression{Moods: []string{"reflective"}, Worked: []string{}, Dragged: []string{}},
	}); err != nil {
		t.Fatalf("impression: %v", err)
	}
	create("Zed DNF", "/works/OLZ2W", "dnf")
	for i := 0; i < 15; i++ {
		create(fmt.Sprintf("TBR %02d", i), fmt.Sprintf("/works/OLT%dW", i), "tbr")
	}

	profile, err := store.GetDiscoverProfile(ctx, aliceID)
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	if len(profile.Books) != DiscoverProfileMaxBooks {
		t.Fatalf("books = %d, want %d", len(profile.Books), DiscoverProfileMaxBooks)
	}
	if profile.HistoryCount != 51 {
		t.Fatalf("history count = %d, want uncapped 51", profile.HistoryCount)
	}
	tbr := 0
	seen := map[string]bool{}
	for _, b := range profile.Books {
		seen[b.Title] = true
		if strings.HasPrefix(b.Title, "TBR") {
			tbr++
		}
	}
	if !seen["Zed Rich"] || !seen["Zed DNF"] || !seen["Read 49"] {
		t.Fatalf("high-signal books missing: rich=%v dnf=%v", seen["Zed Rich"], seen["Zed DNF"])
	}
	if tbr != DiscoverProfileMaxBooks-52 || seen["TBR 14"] {
		t.Fatalf("tbr in profile = %d (TBR 14 present=%v)", tbr, seen["TBR 14"])
	}
	if profile.Books[0].Title != "Zed Rich" {
		t.Fatalf("impression-rich book should lead, got %q", profile.Books[0].Title)
	}

	if err := store.ReplaceDiscoverCandidates(ctx, aliceID, []DiscoverCandidate{
		{Title: "TBR 14", Authors: []string{"Author"}, OpenLibraryWorkKey: "/works/OLT14W"},
		{Title: "Fresh", Authors: []string{"New"}, OpenLibraryWorkKey: "/works/OLF1W"},
	}, profile.HistoryCount, profile.Request); err != nil {
		t.Fatalf("replace: %v", err)
	}
	rail, err := store.GetDiscoverRail(ctx, aliceID)
	if err != nil {
		t.Fatalf("get rail: %v", err)
	}
	if len(rail.Candidates) != 1 || rail.Candidates[0].Title != "Fresh" {
		t.Fatalf("omitted library book must stay excluded, got %+v", rail.Candidates)
	}
}

func TestDiscoverImpressionFieldsRankAheadWithinGroup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, aliceID, _, _ := newDiscoverTestEnv(t)

	ptr := func(v string) *string { return &v }
	create := func(title, status string, imp *Impression) {
		t.Helper()
		w, err := store.CreateWork(ctx, aliceID, CreateWorkInput{
			Title: title, Authors: []string{"Author"}, OpenLibraryWorkKey: "/works/" + title, Status: status,
		})
		if err != nil {
			t.Fatalf("create %s: %v", title, err)
		}
		if imp != nil {
			if _, err := store.UpsertUserState(ctx, aliceID, w.ID, UserStateInput{Impression: imp}); err != nil {
				t.Fatalf("impression %s: %v", title, err)
			}
		}
	}
	empty := func() *Impression {
		return &Impression{Moods: []string{}, Worked: []string{}, Dragged: []string{}}
	}
	// Titles sort after "Aa Plain", so only the impression signal can lift them.
	withMoods := empty()
	withMoods.Moods = []string{"reflective"}
	withPace := empty()
	withPace.Pace = ptr("slow")
	withWorked := empty()
	withWorked.Worked = []string{"plot"}
	withDragged := empty()
	withDragged.Dragged = []string{"pacing"}
	withKeep := empty()
	withKeep.Keep = ptr("reread")
	withDNF := empty()
	withDNF.DNFReason = ptr("pacing")

	create("Aa Plain", "read", nil)
	create("Zz Moods", "read", withMoods)
	create("Zz Pace", "read", withPace)
	create("Zz Worked", "read", withWorked)
	create("Zz Dragged", "read", withDragged)
	create("Zz Keep", "read", withKeep)
	create("Zz DNF", "dnf", withDNF)

	profile, err := store.GetDiscoverProfile(ctx, aliceID)
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	pos := map[string]int{}
	for i, b := range profile.Books {
		pos[b.Title] = i
	}
	plain, ok := pos["Aa Plain"]
	if !ok {
		t.Fatalf("plain book missing from profile")
	}
	for _, title := range []string{"Zz Moods", "Zz Pace", "Zz Worked", "Zz Dragged", "Zz Keep", "Zz DNF"} {
		i, ok := pos[title]
		if !ok {
			t.Fatalf("%s missing from profile", title)
		}
		if i > plain {
			t.Fatalf("%s at %d should rank ahead of plain read book at %d", title, i, plain)
		}
	}
}

func TestDiscoverReplaceIfAnyPreservesStateWhenAllExcluded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, aliceID, _, now := newDiscoverTestEnv(t)

	if _, err := store.CreateWork(ctx, aliceID, CreateWorkInput{
		Title: "Owned Book", Authors: []string{"Owner Author"}, OpenLibraryWorkKey: "/works/OLOWN1W", Owned: true, Status: "read",
	}); err != nil {
		t.Fatalf("create owned work: %v", err)
	}
	if err := store.ReplaceDiscoverCandidates(ctx, aliceID, []DiscoverCandidate{
		{Title: "Dismissed Book", Authors: []string{"Skip Author"}, OpenLibraryWorkKey: "/works/OLDISM1W", Reason: "skip"},
	}, 1, DiscoverRequest{}); err != nil {
		t.Fatalf("seed dismiss candidate: %v", err)
	}
	seeded, err := store.GetDiscoverRail(ctx, aliceID)
	if err != nil {
		t.Fatalf("get seeded rail: %v", err)
	}
	if err := store.DismissDiscoverCandidate(ctx, aliceID, seeded.Candidates[0].ID); err != nil {
		t.Fatalf("dismiss candidate: %v", err)
	}

	origGen := now.UnixMilli()
	if err := store.ReplaceDiscoverCandidates(ctx, aliceID, []DiscoverCandidate{
		{Title: "Cached Pick", Authors: []string{"Cached Author"}, OpenLibraryWorkKey: "/works/OLCACHE1W", Reason: "keep"},
	}, 1, DiscoverRequest{}); err != nil {
		t.Fatalf("seed cached candidate: %v", err)
	}
	*now = now.Add(time.Hour)

	for _, tc := range []struct {
		name       string
		candidates []DiscoverCandidate
	}{
		{"nil slice", nil},
		{"only owned and dismissed", []DiscoverCandidate{
			{Title: "Owned Book", Authors: []string{"Owner Author"}, OpenLibraryWorkKey: "/works/OLOWN1W"},
			{Title: "Dismissed Book", Authors: []string{"Skip Author"}, OpenLibraryWorkKey: "/works/OLDISM1W"},
		}},
	} {
		replaced, err := store.ReplaceDiscoverCandidatesIfAny(ctx, aliceID, tc.candidates, 2, DiscoverRequest{})
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", tc.name, err)
		}
		if replaced {
			t.Fatalf("%s: expected replaced=false", tc.name)
		}
		rail, err := store.GetDiscoverRail(ctx, aliceID)
		if err != nil {
			t.Fatalf("%s: get rail: %v", tc.name, err)
		}
		if rail.Status != DiscoverStatusReady || rail.GeneratedAt == nil || *rail.GeneratedAt != origGen ||
			len(rail.Candidates) != 1 || rail.Candidates[0].Title != "Cached Pick" {
			t.Fatalf("%s: cached rail altered: %+v", tc.name, rail)
		}
	}

	newGen := now.UnixMilli()
	replaced, err := store.ReplaceDiscoverCandidatesIfAny(ctx, aliceID, []DiscoverCandidate{
		{Title: "Owned Book", Authors: []string{"Owner Author"}, OpenLibraryWorkKey: "/works/OLOWN1W"},
		{Title: "Fresh Pick", Authors: []string{"Fresh Author"}, OpenLibraryWorkKey: "/works/OLFRESH1W", Reason: "new"},
	}, 1, DiscoverRequest{})
	if err != nil {
		t.Fatalf("replace with survivor: %v", err)
	}
	if !replaced {
		t.Fatal("expected replaced=true when a candidate survives")
	}
	rail, err := store.GetDiscoverRail(ctx, aliceID)
	if err != nil {
		t.Fatalf("get rail after survivor replace: %v", err)
	}
	if rail.Status != DiscoverStatusReady || rail.GeneratedAt == nil || *rail.GeneratedAt != newGen ||
		len(rail.Candidates) != 1 || rail.Candidates[0].Title != "Fresh Pick" {
		t.Fatalf("unexpected rail after survivor replace: %+v", rail)
	}
}

func assertDiscoverDue(t *testing.T, store *Store, userID string, want bool) {
	t.Helper()
	due, err := store.ListDueDiscoverUsers(context.Background())
	if err != nil {
		t.Fatalf("list due: %v", err)
	}
	got := false
	for _, u := range due {
		if u.UserID == userID {
			got = true
			break
		}
	}
	if got != want {
		t.Fatalf("user %s due = %v, want %v", userID, got, want)
	}
}

func assertDiscoverPendingState(t *testing.T, store *Store, userID, wantTitle string, wantGenAt int64) {
	t.Helper()
	rail, err := store.GetDiscoverRail(context.Background(), userID)
	if err != nil {
		t.Fatalf("get rail: %v", err)
	}
	if rail.Status != DiscoverStatusPending {
		t.Fatalf("status = %q, want %q", rail.Status, DiscoverStatusPending)
	}
	if wantTitle != "" && (len(rail.Candidates) != 1 || rail.Candidates[0].Title != wantTitle) {
		t.Fatalf("candidates = %+v, want [%s]", rail.Candidates, wantTitle)
	}
	if wantGenAt > 0 && (rail.GeneratedAt == nil || *rail.GeneratedAt != wantGenAt) {
		t.Fatalf("generated_at = %v, want %d", rail.GeneratedAt, wantGenAt)
	}
	var lastErr string
	if err := store.db.QueryRow(`SELECT last_error FROM discover_state WHERE user_id = ?`, userID).Scan(&lastErr); err != nil {
		t.Fatalf("load last_error: %v", err)
	}
	if lastErr != "" {
		t.Fatalf("pending row last_error = %q, want empty", lastErr)
	}
	assertDiscoverDue(t, store, userID, true)
}

func TestDiscoverEqualClockRefreshPreservation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, aliceID, bobID, now := newDiscoverTestEnv(t)

	// Keep Bob out of due lists.
	if err := store.SetDiscoverStatus(ctx, bobID, DiscoverStatusInsufficientHistory, "", 0, DiscoverRequest{}); err != nil {
		t.Fatalf("set bob: %v", err)
	}
	if _, err := store.CreateWork(ctx, aliceID, CreateWorkInput{
		Title: "Owned One", Authors: []string{"Auth"}, OpenLibraryWorkKey: "/works/OLOWNW", Status: "read",
	}); err != nil {
		t.Fatalf("create work: %v", err)
	}

	// Clock stays frozen at *now across all calls below.
	if err := store.RequestDiscoverRefresh(ctx, aliceID); err != nil {
		t.Fatalf("request 1: %v", err)
	}
	p1, err := store.GetDiscoverProfile(ctx, aliceID)
	if err != nil {
		t.Fatalf("profile 1: %v", err)
	}
	// Profile JSON payload must stay unchanged even when Request is set.
	var payload map[string]any
	raw, err := json.Marshal(p1)
	if err != nil {
		t.Fatalf("marshal profile: %v", err)
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal profile: %v", err)
	}
	if len(payload) != 2 || payload["history_count"] == nil || payload["books"] == nil {
		t.Fatalf("unexpected profile JSON keys: %s", raw)
	}

	// Second refresh in the exact same millisecond gets a distinct identity.
	if err := store.RequestDiscoverRefresh(ctx, aliceID); err != nil {
		t.Fatalf("request 2: %v", err)
	}
	p2, err := store.GetDiscoverProfile(ctx, aliceID)
	if err != nil {
		t.Fatalf("profile 2: %v", err)
	}
	if p1.Request == p2.Request {
		t.Fatalf("equal-clock refresh reused request identity: %+v", p1.Request)
	}

	// Every terminal write acknowledging only p1.Request must preserve p2.Request as pending and due.
	genAt := now.UnixMilli()
	if err := store.ReplaceDiscoverCandidates(ctx, aliceID, []DiscoverCandidate{
		{Title: "Run One Pick", Authors: []string{"A"}, OpenLibraryWorkKey: "/works/OL1W", Reason: "r1"},
	}, 1, p1.Request); err != nil {
		t.Fatalf("replace with stale request: %v", err)
	}
	assertDiscoverPendingState(t, store, aliceID, "Run One Pick", genAt)

	replaced, err := store.ReplaceDiscoverCandidatesIfAny(ctx, aliceID, []DiscoverCandidate{
		{Title: "Owned One", Authors: []string{"Auth"}, OpenLibraryWorkKey: "/works/OLOWNW"},
	}, 1, p1.Request)
	if err != nil || replaced {
		t.Fatalf("replace-if-any excluded: replaced=%v err=%v", replaced, err)
	}
	assertDiscoverPendingState(t, store, aliceID, "Run One Pick", genAt)

	if err := store.SetDiscoverStatus(ctx, aliceID, DiscoverStatusUnavailable, "stale failure", 1, p1.Request); err != nil {
		t.Fatalf("unavailable with stale request: %v", err)
	}
	assertDiscoverPendingState(t, store, aliceID, "Run One Pick", genAt)

	if err := store.SetDiscoverStatus(ctx, aliceID, DiscoverStatusInsufficientHistory, "", 1, p1.Request); err != nil {
		t.Fatalf("insufficient_history with stale request: %v", err)
	}
	assertDiscoverPendingState(t, store, aliceID, "Run One Pick", genAt)

	replaced, err = store.ReplaceDiscoverCandidatesIfAny(ctx, aliceID, []DiscoverCandidate{
		{Title: "Run One Survivor", Authors: []string{"A"}, OpenLibraryWorkKey: "/works/OL2W", Reason: "r1s"},
	}, 1, p1.Request)
	if err != nil || !replaced {
		t.Fatalf("replace-if-any survivor: replaced=%v err=%v", replaced, err)
	}
	assertDiscoverPendingState(t, store, aliceID, "Run One Survivor", genAt)

	// Acknowledging p2.Request clears pending and marks Alice not due.
	if err := store.ReplaceDiscoverCandidates(ctx, aliceID, []DiscoverCandidate{
		{Title: "Run Two Pick", Authors: []string{"B"}, OpenLibraryWorkKey: "/works/OL3W", Reason: "r2"},
	}, 1, p2.Request); err != nil {
		t.Fatalf("replace with current request: %v", err)
	}
	rail, err := store.GetDiscoverRail(ctx, aliceID)
	if err != nil {
		t.Fatalf("get final rail: %v", err)
	}
	if rail.Status != DiscoverStatusReady || len(rail.Candidates) != 1 || rail.Candidates[0].Title != "Run Two Pick" {
		t.Fatalf("final rail = %+v", rail)
	}
	assertDiscoverDue(t, store, aliceID, false)

	// Another equal-clock refresh right after completion still gets a fresh identity and stays pending across a stale write.
	if err := store.RequestDiscoverRefresh(ctx, aliceID); err != nil {
		t.Fatalf("request 3 after completion: %v", err)
	}
	p3, err := store.GetDiscoverProfile(ctx, aliceID)
	if err != nil {
		t.Fatalf("profile 3: %v", err)
	}
	if err := store.SetDiscoverStatus(ctx, aliceID, DiscoverStatusUnavailable, "replayed old", 1, p1.Request); err != nil {
		t.Fatalf("replayed stale write: %v", err)
	}
	assertDiscoverPendingState(t, store, aliceID, "Run Two Pick", genAt)
	if err := store.SetDiscoverStatus(ctx, aliceID, DiscoverStatusUnavailable, "real failure", 1, p3.Request); err != nil {
		t.Fatalf("ack request 3: %v", err)
	}
	rail, err = store.GetDiscoverRail(ctx, aliceID)
	if err != nil {
		t.Fatalf("get rail after ack 3: %v", err)
	}
	if rail.Status != DiscoverStatusUnavailable {
		t.Fatalf("status after ack 3 = %q, want unavailable", rail.Status)
	}
	assertDiscoverDue(t, store, aliceID, false)
}

func TestDiscoverRefreshAfterRunWithNoRequestSurvives(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, aliceID, bobID, _ := newDiscoverTestEnv(t)

	if err := store.SetDiscoverStatus(ctx, bobID, DiscoverStatusInsufficientHistory, "", 0, DiscoverRequest{}); err != nil {
		t.Fatalf("set bob: %v", err)
	}

	// Never-evaluated user: profile snapshot captures zero DiscoverRequest.
	p0, err := store.GetDiscoverProfile(ctx, aliceID)
	if err != nil {
		t.Fatalf("profile 0: %v", err)
	}
	if p0.Request != (DiscoverRequest{}) {
		t.Fatalf("expected zero request before any refresh, got %+v", p0.Request)
	}

	// Refresh arrives mid-run (same clock).
	if err := store.RequestDiscoverRefresh(ctx, aliceID); err != nil {
		t.Fatalf("request refresh: %v", err)
	}

	// Both candidate replacement and status-only writes from the no-request run preserve pending + due.
	if err := store.ReplaceDiscoverCandidates(ctx, aliceID, []DiscoverCandidate{
		{Title: "Initial Pick", Authors: []string{"A"}, OpenLibraryWorkKey: "/works/OL1W", Reason: "init"},
	}, 0, p0.Request); err != nil {
		t.Fatalf("replace with zero request: %v", err)
	}
	assertDiscoverPendingState(t, store, aliceID, "Initial Pick", 0)

	if err := store.SetDiscoverStatus(ctx, aliceID, DiscoverStatusInsufficientHistory, "", 0, p0.Request); err != nil {
		t.Fatalf("status with zero request: %v", err)
	}
	assertDiscoverPendingState(t, store, aliceID, "Initial Pick", 0)

	// Next run captures the pending request and acknowledges it cleanly.
	p1, err := store.GetDiscoverProfile(ctx, aliceID)
	if err != nil {
		t.Fatalf("profile 1: %v", err)
	}
	if err := store.SetDiscoverStatus(ctx, aliceID, DiscoverStatusInsufficientHistory, "", 0, p1.Request); err != nil {
		t.Fatalf("ack status: %v", err)
	}
	rail, err := store.GetDiscoverRail(ctx, aliceID)
	if err != nil {
		t.Fatalf("get rail: %v", err)
	}
	if rail.Status != DiscoverStatusInsufficientHistory {
		t.Fatalf("status = %q, want insufficient_history", rail.Status)
	}
	assertDiscoverDue(t, store, aliceID, false)
}

func TestDiscoverHistoryCountParity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, aliceID, bobID, _ := newDiscoverTestEnv(t)

	create := func(userID, title, status string, rating *float64) string {
		t.Helper()
		w, err := store.CreateWork(ctx, userID, CreateWorkInput{
			Title: title, Authors: []string{"Author"}, Status: status, Rating: rating,
		})
		if err != nil {
			t.Fatalf("create %s: %v", title, err)
		}
		return w.ID
	}
	addRun := func(userID, workID, status, finishedAt string) {
		t.Helper()
		if _, err := store.AddReadRun(ctx, userID, workID, ReadRunInput{
			Status: status, FinishedAt: finishedAt, Source: "manual",
		}); err != nil {
			t.Fatalf("add run (%s, %s): %v", status, finishedAt, err)
		}
	}

	// Alice: 4 distinct eligible works across user_books only, read_runs only, and overlapping.
	ubReadOnly := create(aliceID, "UB Read Only", "read", nil) // 1: user_books status='read'
	create(aliceID, "UB Rated Only", "dnf", ptrFloat(3.5))     // 2: user_books rating IS NOT NULL
	runOnly := create(aliceID, "Run Only", "tbr", nil)         // 3: read_runs finished only (tbr reset below)
	addRun(aliceID, runOnly, "finished", "2026-01-10")
	// AddReadRun promotes user_books.status to 'read'; reset so it qualifies strictly via read_runs.
	if _, err := store.db.ExecContext(ctx, `UPDATE user_books SET status = 'none', rating = NULL WHERE user_id = ? AND work_id = ?`, aliceID, runOnly); err != nil {
		t.Fatalf("reset run-only user_books: %v", err)
	}
	overlap := create(aliceID, "Overlap", "read", ptrFloat(4.5)) // 4: qualifies in both tables
	addRun(aliceID, overlap, "finished", "2026-02-01")
	addRun(aliceID, overlap, "finished", "2026-03-01")

	// Alice ineligible rows must not count.
	ineligible := create(aliceID, "Ineligible TBR", "tbr", nil)
	addRun(aliceID, ineligible, "dnf", "")
	create(aliceID, "Ineligible DNF", "dnf", nil)
	create(aliceID, "Ineligible Reading", "reading", nil)

	// Bob: 2 distinct eligible works (multi-user isolation).
	bobOnly := create(bobID, "Bob Finished", "read", ptrFloat(5.0))
	addRun(bobID, bobOnly, "finished", "2026-04-01")
	bobRunOnly := create(bobID, "Bob Run Only", "tbr", nil)
	addRun(bobID, bobRunOnly, "finished", "2026-04-02")
	if _, err := store.db.ExecContext(ctx, `UPDATE user_books SET status = 'none', rating = NULL WHERE user_id = ? AND work_id = ?`, bobID, bobRunOnly); err != nil {
		t.Fatalf("reset bob run-only user_books: %v", err)
	}

	checkParity := func(userID string, wantCount int) {
		t.Helper()
		profile, err := store.GetDiscoverProfile(ctx, userID)
		if err != nil {
			t.Fatalf("get profile %s: %v", userID, err)
		}
		if profile.HistoryCount != wantCount {
			t.Fatalf("user %s HistoryCount = %d, want %d", userID, profile.HistoryCount, wantCount)
		}
		if err := store.SetDiscoverStatus(ctx, userID, DiscoverStatusInsufficientHistory, "", wantCount, DiscoverRequest{}); err != nil {
			t.Fatalf("set status %s=%d: %v", userID, wantCount, err)
		}
		assertDiscoverDue(t, store, userID, false)

		if err := store.SetDiscoverStatus(ctx, userID, DiscoverStatusInsufficientHistory, "", wantCount-1, DiscoverRequest{}); err != nil {
			t.Fatalf("set status %s=%d: %v", userID, wantCount-1, err)
		}
		assertDiscoverDue(t, store, userID, true)

		if err := store.SetDiscoverStatus(ctx, userID, DiscoverStatusInsufficientHistory, "", wantCount+1, DiscoverRequest{}); err != nil {
			t.Fatalf("set status %s=%d: %v", userID, wantCount+1, err)
		}
		assertDiscoverDue(t, store, userID, true)

		if err := store.SetDiscoverStatus(ctx, userID, DiscoverStatusInsufficientHistory, "", wantCount, DiscoverRequest{}); err != nil {
			t.Fatalf("restore status %s=%d: %v", userID, wantCount, err)
		}
	}

	checkParity(aliceID, 4)
	checkParity(bobID, 2)

	// Adding a finished read_run to a work already qualifying via user_books does not change count or due state.
	addRun(aliceID, ubReadOnly, "finished", "2026-05-01")
	p, err := store.GetDiscoverProfile(ctx, aliceID)
	if err != nil {
		t.Fatalf("get profile after overlapping run: %v", err)
	}
	if p.HistoryCount != 4 {
		t.Fatalf("overlapping run changed HistoryCount to %d, want 4", p.HistoryCount)
	}
	assertDiscoverDue(t, store, aliceID, false)

	// Adding a finished read_run on a previously ineligible work increments both count and due state.
	addRun(aliceID, ineligible, "finished", "2026-05-02")
	p, err = store.GetDiscoverProfile(ctx, aliceID)
	if err != nil {
		t.Fatalf("get profile after new run: %v", err)
	}
	if p.HistoryCount != 5 {
		t.Fatalf("new run HistoryCount = %d, want 5", p.HistoryCount)
	}
	assertDiscoverDue(t, store, aliceID, true)
	assertDiscoverDue(t, store, bobID, false)
}

func TestDiscoverDismissalIdentityIgnoresMessyFieldsAcrossRefresh(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, aliceID, bobID, _ := newDiscoverTestEnv(t)

	if err := store.ReplaceDiscoverCandidates(ctx, aliceID, []DiscoverCandidate{
		{Title: "  THE   Messy Title  ", Authors: []string{"  PAT   Author "}, OpenLibraryWorkKey: "  /works/OLMESSY  ", Reason: "seed"},
	}, 0, DiscoverRequest{}); err != nil {
		t.Fatalf("seed messy candidate: %v", err)
	}
	seeded, err := store.GetDiscoverRail(ctx, aliceID)
	if err != nil {
		t.Fatalf("get seeded rail: %v", err)
	}
	if len(seeded.Candidates) != 1 {
		t.Fatalf("seeded candidates = %+v, want 1", seeded.Candidates)
	}
	if err := store.DismissDiscoverCandidate(ctx, aliceID, seeded.Candidates[0].ID); err != nil {
		t.Fatalf("dismiss messy candidate: %v", err)
	}

	// Refresh with the same recommendation in clean, differently-cased form plus a fresh pick.
	refresh := []DiscoverCandidate{
		{Title: "messy title", Authors: []string{"pat author"}, OpenLibraryWorkKey: "/works/OLMESSY"},
		{Title: "Fresh Pick", Authors: []string{"New Author"}, OpenLibraryWorkKey: "/works/OLFRESH"},
	}
	if err := store.ReplaceDiscoverCandidates(ctx, aliceID, refresh, 0, DiscoverRequest{}); err != nil {
		t.Fatalf("alice refresh: %v", err)
	}
	aliceRail, err := store.GetDiscoverRail(ctx, aliceID)
	if err != nil {
		t.Fatalf("get alice rail: %v", err)
	}
	if len(aliceRail.Candidates) != 1 || aliceRail.Candidates[0].Title != "Fresh Pick" {
		t.Fatalf("alice rail after refresh = %+v, want only Fresh Pick", aliceRail.Candidates)
	}

	if err := store.ReplaceDiscoverCandidates(ctx, bobID, refresh, 0, DiscoverRequest{}); err != nil {
		t.Fatalf("bob refresh: %v", err)
	}
	bobRail, err := store.GetDiscoverRail(ctx, bobID)
	if err != nil {
		t.Fatalf("get bob rail: %v", err)
	}
	if len(bobRail.Candidates) != 2 {
		t.Fatalf("bob rail after refresh = %+v, want both candidates", bobRail.Candidates)
	}
}

func TestDiscoverRatingOnlyStatusNoneBookIsLibrary(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, aliceID, bobID, _ := newDiscoverTestEnv(t)

	// A status-none book with only a rating: no copy, read run, or Up Next.
	if _, err := store.CreateWork(ctx, aliceID, CreateWorkInput{
		Title: "Rated Only", Authors: []string{"Rae Ting"}, OpenLibraryWorkKey: "/works/OL77W", Status: "none", Rating: ptrFloat(4),
	}); err != nil {
		t.Fatalf("create alice rated: %v", err)
	}
	if _, err := store.CreateWork(ctx, bobID, CreateWorkInput{
		Title: "Bob Rated Only", Authors: []string{"Bo Rater"}, OpenLibraryWorkKey: "/works/OL78W", Status: "none", Rating: ptrFloat(5),
	}); err != nil {
		t.Fatalf("create bob rated: %v", err)
	}

	profile, err := store.GetDiscoverProfile(ctx, aliceID)
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	if profile.HistoryCount != 1 {
		t.Fatalf("HistoryCount = %d, want 1", profile.HistoryCount)
	}
	if len(profile.Books) != 1 || profile.Books[0].Title != "Rated Only" || profile.Books[0].Rating == nil || *profile.Books[0].Rating != 4 {
		t.Fatalf("profile books = %+v, want only rated Rated Only with rating 4", profile.Books)
	}

	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	ex, err := loadDiscoverExclusionsTx(ctx, tx, aliceID)
	if err != nil {
		t.Fatalf("exclusions: %v", err)
	}
	if !ex.olKeys["/works/OL77W"] {
		t.Fatalf("own rating-only work not excluded: %+v", ex.olKeys)
	}
	if ex.olKeys["/works/OL78W"] {
		t.Fatalf("other user's rating-only work excluded: %+v", ex.olKeys)
	}
}

func TestDiscoverWishlistConsumesCandidateAtomically(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, aliceID, _, _ := newDiscoverTestEnv(t)

	if err := store.ReplaceDiscoverCandidates(ctx, aliceID, []DiscoverCandidate{
		{Title: "Dismissed Pick", Authors: []string{"Author A"}, OpenLibraryWorkKey: "/works/OLDIS1W"},
		{Title: "Replaced Pick", Authors: []string{"Author B"}, OpenLibraryWorkKey: "/works/OLREP1W"},
	}, 5, DiscoverRequest{}); err != nil {
		t.Fatalf("seed candidates: %v", err)
	}
	rail, err := store.GetDiscoverRail(ctx, aliceID)
	if err != nil || len(rail.Candidates) != 2 {
		t.Fatalf("seed rail = %+v, %v", rail, err)
	}
	dismissedID, replacedID := rail.Candidates[0].ID, rail.Candidates[1].ID

	if err := store.DismissDiscoverCandidate(ctx, aliceID, dismissedID); err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	if err := store.ReplaceDiscoverCandidates(ctx, aliceID, []DiscoverCandidate{
		{Title: "Fresh Pick", Authors: []string{"Author C"}, OpenLibraryWorkKey: "/works/OLFRESH1W"},
	}, 5, DiscoverRequest{}); err != nil {
		t.Fatalf("replace candidates: %v", err)
	}
	for _, id := range []string{dismissedID, replacedID} {
		if _, err := store.WishlistDiscoverCandidate(ctx, aliceID, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("wishlist stale candidate %s err = %v, want ErrNotFound", id, err)
		}
	}
	var works, userBooks int
	if err := store.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM works),
		(SELECT COUNT(*) FROM user_books WHERE user_id = ?)`, aliceID).Scan(&works, &userBooks); err != nil {
		t.Fatalf("count library rows: %v", err)
	}
	if works != 0 || userBooks != 0 {
		t.Fatalf("stale wishlist changed library: works=%d user_books=%d", works, userBooks)
	}

	// A commit failure rolls back the consume, leaving the candidate in place.
	if _, err := store.db.ExecContext(ctx, `UPDATE discover_candidates SET title = ' ' WHERE user_id = ?`, aliceID); err != nil {
		t.Fatalf("blank candidate title: %v", err)
	}
	rail, err = store.GetDiscoverRail(ctx, aliceID)
	if err != nil || len(rail.Candidates) != 1 {
		t.Fatalf("fresh rail = %+v, %v", rail, err)
	}
	freshID := rail.Candidates[0].ID
	if _, err := store.WishlistDiscoverCandidate(ctx, aliceID, freshID); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("wishlist invalid candidate err = %v, want ErrInvalidInput", err)
	}
	if rail, err = store.GetDiscoverRail(ctx, aliceID); err != nil || len(rail.Candidates) != 1 {
		t.Fatalf("candidate lost after failed wishlist: %+v, %v", rail, err)
	}

	// Success removes the candidate and adds TBR together.
	if _, err := store.db.ExecContext(ctx, `UPDATE discover_candidates SET title = 'Fresh Pick' WHERE id = ?`, freshID); err != nil {
		t.Fatalf("restore candidate title: %v", err)
	}

	// A failed consume must not leave a committed TBR side effect.
	if _, err := store.db.ExecContext(ctx, `CREATE TRIGGER block_discover_consume BEFORE DELETE ON discover_candidates
		BEGIN SELECT RAISE(ABORT, 'consume blocked'); END`); err != nil {
		t.Fatalf("create consume-blocking trigger: %v", err)
	}
	if _, err := store.WishlistDiscoverCandidate(ctx, aliceID, freshID); err == nil {
		t.Fatal("wishlist with blocked consume succeeded, want error")
	}
	if err := store.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM works),
		(SELECT COUNT(*) FROM user_books WHERE user_id = ?)`, aliceID).Scan(&works, &userBooks); err != nil {
		t.Fatalf("count library rows after blocked consume: %v", err)
	}
	if works != 0 || userBooks != 0 {
		t.Fatalf("blocked consume changed library: works=%d user_books=%d", works, userBooks)
	}
	if rail, err = store.GetDiscoverRail(ctx, aliceID); err != nil || len(rail.Candidates) != 1 {
		t.Fatalf("candidate lost after blocked consume: %+v, %v", rail, err)
	}
	if _, err := store.db.ExecContext(ctx, `DROP TRIGGER block_discover_consume`); err != nil {
		t.Fatalf("drop consume-blocking trigger: %v", err)
	}

	work, err := store.WishlistDiscoverCandidate(ctx, aliceID, freshID)
	if err != nil {
		t.Fatalf("wishlist fresh: %v", err)
	}
	if work.UserStatus != "tbr" || work.Owned {
		t.Fatalf("wishlisted work = %+v, want unowned tbr", work)
	}
	if rail, err = store.GetDiscoverRail(ctx, aliceID); err != nil || len(rail.Candidates) != 0 {
		t.Fatalf("candidate remains after wishlist: %+v, %v", rail, err)
	}
	if _, err := store.WishlistDiscoverCandidate(ctx, aliceID, freshID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("repeat wishlist err = %v, want ErrNotFound", err)
	}
}
