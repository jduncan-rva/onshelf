package library

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func linkABSConnection(t *testing.T, s *Store, userID, serverURL string, token []byte) {
	t.Helper()
	if _, err := s.db.ExecContext(context.Background(), `
		INSERT INTO audiobookshelf_connections (user_id, server_url, encrypted_token, last_sync_at, last_error, created_at, updated_at)
		VALUES (?, ?, ?, NULL, '', 1000, 1000)
		ON CONFLICT(user_id) DO UPDATE SET
			server_url = excluded.server_url,
			encrypted_token = excluded.encrypted_token,
			last_sync_at = NULL,
			last_error = '',
			updated_at = updated_at + 1
	`, userID, serverURL, token); err != nil {
		t.Fatalf("link abs connection(%s, %s): %v", userID, serverURL, err)
	}
}

func countQuery(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestAudiobookInventoryMatchingReuseAndRetries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, _ := audiobookFixture(t)
	const server = "https://abs.example:8443/books"
	linkABSConnection(t, s, alice, server, []byte("tok1"))

	// Seed existing works: physical ISBN hardcover, ASIN work, and title/author work with physical edition.
	isbnWork, err := s.CreateWork(ctx, alice, CreateWorkInput{
		Title: "Dune", Authors: []string{"Frank Herbert"}, ISBN: "9780441172719", Format: "hardcover", Owned: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	asinWork, err := s.CreateWork(ctx, alice, CreateWorkInput{
		Title: "Project Hail Mary", Authors: []string{"Andy Weir"}, ASIN: "B08GB58KD5", Format: "audiobook",
	})
	if err != nil {
		t.Fatal(err)
	}
	titleWork, err := s.CreateWork(ctx, alice, CreateWorkInput{
		Title: "The Hobbit", Authors: []string{"J. R. R. Tolkien"}, ISBN: "9780547928227", Format: "paperback", Owned: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	items := []AudiobookInventoryItem{
		// Matches isbnWork via ISBN-10 equivalent; must reuse physical edition without rewriting format.
		{Title: "Dune (Unabridged)", Author: "F. Herbert", ISBN: "0-441-17271-7", ItemURL: server + "/item/li_isbn"},
		// Duplicate ItemURL in same snapshot must be deduplicated cleanly.
		{Title: "Dune (Duplicate)", Author: "F. Herbert", ISBN: "0-441-17271-7", ItemURL: server + "/item/li_isbn"},
		// Matches asinWork via case-insensitive ASIN.
		{Title: "Hail Mary", Author: "Weir", ASIN: " b08gb58kd5 ", ItemURL: server + "/item/li_asin"},
		// Matches titleWork via normalized title/author with no identifier: must NOT invent identifierless edition.
		{Title: "Hobbit!", Author: "j r r tolkien", ItemURL: server + "/item/li_title"},
		// Brand new work with no identifier: pending enrichment, no identifierless edition.
		{Title: "Piranesi", Author: "Susanna Clarke", ItemURL: server + "/item/li_new"},
	}

	changed, err := s.ReconcileAudiobookInventory(ctx, alice, server, items)
	if err != nil || !changed {
		t.Fatalf("initial reconcile: changed=%v err=%v", changed, err)
	}

	// Verify ISBN work: 1 physical edition untouched (still hardcover), 2 copies (manual hardcover + managed audiobook).
	gotISBN, err := s.GetWork(ctx, alice, isbnWork.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotISBN.Editions) != 1 || gotISBN.Editions[0].Format != "hardcover" || gotISBN.Editions[0].ID != isbnWork.Editions[0].ID {
		t.Fatalf("physical edition mutated or duplicated: %+v", gotISBN.Editions)
	}
	if len(gotISBN.Copies) != 2 {
		t.Fatalf("isbn work copies = %+v, want 2", gotISBN.Copies)
	}
	managedISBN := gotISBN.Copies[1]
	if managedISBN.Format != "audiobook" || managedISBN.Source != "audiobookshelf" ||
		managedISBN.AudiobookshelfURL != server+"/item/li_isbn" || managedISBN.OwnerUserID != "" {
		t.Fatalf("unexpected managed ISBN copy: %+v", managedISBN)
	}

	// Verify ASIN work reused existing edition without duplicating.
	gotASIN, err := s.GetWork(ctx, alice, asinWork.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotASIN.Editions) != 1 || len(gotASIN.Copies) != 1 || gotASIN.Copies[0].EditionID != asinWork.Editions[0].ID {
		t.Fatalf("ASIN work edition/copy mismatch: editions=%+v copies=%+v", gotASIN.Editions, gotASIN.Copies)
	}

	// Verify title/author match did not invent an identifierless duplicate edition or rewrite paperback edition.
	gotTitle, err := s.GetWork(ctx, alice, titleWork.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotTitle.Editions) != 1 || gotTitle.Editions[0].Format != "paperback" {
		t.Fatalf("title work editions altered: %+v", gotTitle.Editions)
	}
	if len(gotTitle.Copies) != 2 || gotTitle.Copies[1].EditionID != "" || gotTitle.Copies[1].AudiobookshelfURL != server+"/item/li_title" {
		t.Fatalf("title work copies = %+v", gotTitle.Copies)
	}

	// Verify new work created with pending enrichment, FTS indexed, no identifierless edition, safe proxy URL round-trip.
	found, total, err := s.ListWorks(ctx, alice, ListFilter{Query: "Piranesi"})
	if err != nil || total != 1 || len(found) != 1 {
		t.Fatalf("new work search: total=%d found=%+v err=%v", total, found, err)
	}
	gotNew, err := s.GetWork(ctx, alice, found[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	// Managed audiobook acquisition never defaults the reader onto TBR.
	if gotNew.EnrichmentStatus != "pending" || len(gotNew.Editions) != 0 || len(gotNew.Copies) != 1 || gotNew.UserBook.Status != "none" {
		t.Fatalf("new work state: %+v", gotNew)
	}
	if gotNew.Copies[0].AudiobookshelfURL != server+"/item/li_new" {
		t.Fatalf("new copy URL = %q, want %q", gotNew.Copies[0].AudiobookshelfURL, server+"/item/li_new")
	}
	rawJSON, err := json.Marshal(gotNew)
	if err != nil || !strings.Contains(string(rawJSON), `"audiobookshelf_url":"`+server+`/item/li_new"`) {
		t.Fatalf("detail JSON round-trip failed: %s (err=%v)", rawJSON, err)
	}

	// Retry with same URLs (even with changed metadata) is a no-op and retains copy IDs.
	retryItems := append([]AudiobookInventoryItem(nil), items...)
	retryItems[0].Title = "Changed Title On Retry"
	changed, err = s.ReconcileAudiobookInventory(ctx, alice, server, retryItems)
	if err != nil || changed {
		t.Fatalf("retry reconcile: changed=%v err=%v, want (false, nil)", changed, err)
	}
	afterISBN, err := s.GetWork(ctx, alice, isbnWork.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(afterISBN.Copies, gotISBN.Copies) {
		t.Fatalf("retry mutated copies: got %+v, want %+v", afterISBN.Copies, gotISBN.Copies)
	}
	if got := countQuery(t, s, `SELECT COUNT(*) FROM works`); got != 4 {
		t.Fatalf("work count after retry = %d, want 4", got)
	}
	if got := countQuery(t, s, `SELECT COUNT(*) FROM copies`); got != 6 {
		t.Fatalf("copy count after retry = %d, want 6", got)
	}
}

func TestAudiobookInventoryHouseholdVisibilityWithoutPersonalRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	const server = "https://abs.example"
	linkABSConnection(t, s, alice, server, []byte("tok"))

	changed, err := s.ReconcileAudiobookInventory(ctx, alice, server, []AudiobookInventoryItem{
		{Title: "Spinning Silver", Author: "Naomi Novik", ASIN: "B07B89Z6F8", ItemURL: server + "/item/li_silver"},
	})
	if err != nil || !changed {
		t.Fatalf("reconcile: changed=%v err=%v", changed, err)
	}

	// Zero personal rows created for either user.
	if got := countQuery(t, s, `SELECT COUNT(*) FROM user_books`); got != 0 {
		t.Fatalf("user_books rows = %d, want 0", got)
	}
	if got := countQuery(t, s, `SELECT COUNT(*) FROM read_runs`); got != 0 {
		t.Fatalf("read_runs rows = %d, want 0", got)
	}
	if got := countQuery(t, s, `SELECT COUNT(*) FROM user_up_next`); got != 0 {
		t.Fatalf("user_up_next rows = %d, want 0", got)
	}

	// Bob can see the family alert but not Alice's inventory or link.
	works, total, err := s.ListWorks(ctx, bob, ListFilter{Filter: "owned"})
	if err != nil || total != 0 || len(works) != 0 {
		t.Fatalf("bob owned list: total=%d works=%+v err=%v", total, works, err)
	}
	verdict, err := s.CheckBook(ctx, bob, "Spinning Silver", nil)
	if err != nil || verdict.Verdict != "not_in_library" || verdict.Work == nil ||
		verdict.Work.Owned || len(verdict.Work.Copies) != 0 || verdict.Work.AudiobookshelfURL != "" ||
		len(verdict.HouseholdActivity) != 1 || verdict.HouseholdActivity[0].UserID != alice ||
		!reflect.DeepEqual(verdict.HouseholdActivity[0].OwnedFormats, []string{"audiobook"}) {
		t.Fatalf("bob check book: %+v (err=%v)", verdict, err)
	}
}

func TestAudiobookInventoryOverlappingNarrowAndStaleSnapshots(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	const server = "https://abs.example"
	linkABSConnection(t, s, alice, server, []byte("tokA"))
	linkABSConnection(t, s, bob, server, []byte("tokB"))

	sharedItem := AudiobookInventoryItem{Title: "Shared Audio", Author: "Author S", ItemURL: server + "/item/li_shared"}
	aliceItem := AudiobookInventoryItem{Title: "Alice Only Audio", Author: "Author A", ItemURL: server + "/item/li_alice"}

	changed, err := s.ReconcileAudiobookInventory(ctx, alice, server, []AudiobookInventoryItem{sharedItem, aliceItem})
	if err != nil || !changed {
		t.Fatalf("alice initial reconcile: changed=%v err=%v", changed, err)
	}
	sharedWorks, _, err := s.ListWorks(ctx, alice, ListFilter{Query: "Shared Audio"})
	if err != nil || len(sharedWorks) != 1 {
		t.Fatalf("find shared work: %+v (%v)", sharedWorks, err)
	}
	sharedWorkID := sharedWorks[0].ID
	sharedBefore, err := s.GetWork(ctx, alice, sharedWorkID)
	if err != nil || len(sharedBefore.Copies) != 1 {
		t.Fatalf("shared before: %+v (%v)", sharedBefore, err)
	}
	sharedCopyID := sharedBefore.Copies[0].ID

	// Add a manual copy with source="audiobookshelf" and a personal read_run on the shared work.
	manualABS, err := s.AddCopy(ctx, alice, sharedWorkID, CopyInput{Format: "audiobook", Source: "audiobookshelf", Notes: "CD rip"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertAudiobookRun(ctx, alice, AudiobookRunInput{
		Title: "Shared Audio", Author: "Author S", SourceKey: "sk_shared", Status: "finished", FinishedAt: "2026-01-01",
	}); err != nil {
		t.Fatal(err)
	}

	// Bob has narrower visibility (only sharedItem): shares the exact managed copy without pruning Alice's copy.
	changed, err = s.ReconcileAudiobookInventory(ctx, bob, server, []AudiobookInventoryItem{sharedItem})
	if err != nil || changed {
		t.Fatalf("bob overlapping reconcile: changed=%v err=%v, want (false, nil)", changed, err)
	}
	if got := countQuery(t, s, `SELECT COUNT(*) FROM copies WHERE audiobookshelf_url != ''`); got != 2 {
		t.Fatalf("managed copies after bob narrow sync = %d, want 2", got)
	}
	if got := countQuery(t, s, `SELECT COUNT(*) FROM audiobookshelf_copy_observations WHERE copy_id = ?`, sharedCopyID); got != 2 {
		t.Fatalf("observations on shared copy = %d, want 2", got)
	}

	// Alice drops sharedItem: Bob's claim preserves sharedCopyID.
	changed, err = s.ReconcileAudiobookInventory(ctx, alice, server, []AudiobookInventoryItem{aliceItem})
	if err != nil || changed {
		t.Fatalf("alice drop shared: changed=%v err=%v, want (false, nil)", changed, err)
	}
	if got := countQuery(t, s, `SELECT COUNT(*) FROM copies WHERE id = ?`, sharedCopyID); got != 1 {
		t.Fatalf("shared copy was pruned while bob still observed it")
	}

	// Bob submits empty snapshot: last claim dropped, managed shared copy pruned; manual copy, work, and run remain.
	changed, err = s.ReconcileAudiobookInventory(ctx, bob, server, nil)
	if err != nil || !changed {
		t.Fatalf("bob empty reconcile: changed=%v err=%v, want (true, nil)", changed, err)
	}
	if got := countQuery(t, s, `SELECT COUNT(*) FROM copies WHERE id = ?`, sharedCopyID); got != 0 {
		t.Fatalf("shared copy survived last claim removal")
	}
	// Repeat empty snapshot is a no-op.
	changed, err = s.ReconcileAudiobookInventory(ctx, bob, server, []AudiobookInventoryItem{})
	if err != nil || changed {
		t.Fatalf("bob second empty reconcile: changed=%v err=%v, want (false, nil)", changed, err)
	}
	afterShared, err := s.GetWork(ctx, alice, sharedWorkID)
	if err != nil {
		t.Fatalf("shared work should remain intact: %v", err)
	}
	if len(afterShared.Copies) != 1 || afterShared.Copies[0].ID != manualABS.ID || len(afterShared.ReadRuns) != 1 {
		t.Fatalf("manual copy or read_run damaged: copies=%+v runs=%+v", afterShared.Copies, afterShared.ReadRuns)
	}
	// Alice's other copy is still present.
	if got := countQuery(t, s, `SELECT COUNT(*) FROM copies WHERE audiobookshelf_url = ?`, aliceItem.ItemURL); got != 1 {
		t.Fatalf("alice copy missing after bob empty snapshot")
	}
}

func TestAudiobookInventoryConnectionLifecycleAndStaleServer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	const server1 = "https://abs1.example"
	const server2 = "https://abs2.example"
	linkABSConnection(t, s, alice, server1, []byte("tokA1"))
	linkABSConnection(t, s, bob, server1, []byte("tokB1"))

	shared := AudiobookInventoryItem{Title: "Shared Book", Author: "Auth 1", ItemURL: server1 + "/item/li_1"}
	aliceOnly := AudiobookInventoryItem{Title: "Alice Book", Author: "Auth 2", ItemURL: server1 + "/item/li_2"}
	if _, err := s.ReconcileAudiobookInventory(ctx, alice, server1, []AudiobookInventoryItem{shared, aliceOnly}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReconcileAudiobookInventory(ctx, bob, server1, []AudiobookInventoryItem{shared}); err != nil {
		t.Fatal(err)
	}

	// Same-server token rotation preserves Alice's claims pending refresh.
	linkABSConnection(t, s, alice, server1, []byte("tokA2"))
	if got := countQuery(t, s, `SELECT COUNT(*) FROM copies WHERE audiobookshelf_url != ''`); got != 2 {
		t.Fatalf("managed copies after same-server token rotation = %d, want 2", got)
	}

	// Server switch for Alice retires only Alice's claims (aliceOnly pruned, shared kept for Bob).
	linkABSConnection(t, s, alice, server2, []byte("tokA3"))
	if got := countQuery(t, s, `SELECT COUNT(*) FROM copies WHERE audiobookshelf_url = ?`, aliceOnly.ItemURL); got != 0 {
		t.Fatalf("alice-only copy survived server switch")
	}
	if got := countQuery(t, s, `SELECT COUNT(*) FROM copies WHERE audiobookshelf_url = ?`, shared.ItemURL); got != 1 {
		t.Fatalf("shared copy was pruned on alice server switch while bob still observes it")
	}

	// Stale snapshot for old server1 is rejected with ErrConflict without writing claims.
	if changed, err := s.ReconcileAudiobookInventory(ctx, alice, server1, []AudiobookInventoryItem{aliceOnly}); !errors.Is(err, ErrConflict) || changed {
		t.Fatalf("stale server reconcile = (%v, %v), want (false, ErrConflict)", changed, err)
	}
	if got := countQuery(t, s, `SELECT COUNT(*) FROM copies WHERE audiobookshelf_url = ?`, aliceOnly.ItemURL); got != 0 {
		t.Fatalf("stale server reconcile leaked copy")
	}

	// Disconnecting Bob prunes shared copy (last claim), and subsequent stale snapshot returns ErrNotFound.
	if _, err := s.db.ExecContext(ctx, `DELETE FROM audiobookshelf_connections WHERE user_id = ?`, bob); err != nil {
		t.Fatal(err)
	}
	if got := countQuery(t, s, `SELECT COUNT(*) FROM copies WHERE audiobookshelf_url = ?`, shared.ItemURL); got != 0 {
		t.Fatalf("shared copy survived bob disconnect")
	}
	if changed, err := s.ReconcileAudiobookInventory(ctx, bob, server1, []AudiobookInventoryItem{shared}); !errors.Is(err, ErrNotFound) || changed {
		t.Fatalf("disconnected reconcile = (%v, %v), want (false, ErrNotFound)", changed, err)
	}
}

func TestAudiobookInventoryValidationAndRollbackOnFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, _ := audiobookFixture(t)
	const server = "https://abs.example/sub"
	linkABSConnection(t, s, alice, server, []byte("tok"))

	seed := AudiobookInventoryItem{Title: "Seed Book", Author: "Seed Author", ItemURL: server + "/item/li_seed"}
	if changed, err := s.ReconcileAudiobookInventory(ctx, alice, server, []AudiobookInventoryItem{seed}); err != nil || !changed {
		t.Fatalf("seed reconcile: changed=%v err=%v", changed, err)
	}

	// Validation rejects unsafe URLs, traversal, encoded separators, queries, fragments, wrong host, and empty titles.
	badInputs := []struct {
		name   string
		server string
		item   AudiobookInventoryItem
	}{
		{"empty title", server, AudiobookInventoryItem{Title: "  ", ItemURL: server + "/item/li_1"}},
		{"javascript scheme", server, AudiobookInventoryItem{Title: "X", ItemURL: "javascript:alert(1)"}},
		{"other host", server, AudiobookInventoryItem{Title: "X", ItemURL: "https://evil.example/sub/item/li_1"}},
		{"traversal dotdot", server, AudiobookInventoryItem{Title: "X", ItemURL: server + "/item/.."}},
		{"nested path", server, AudiobookInventoryItem{Title: "X", ItemURL: server + "/item/a/b"}},
		{"encoded slash", server, AudiobookInventoryItem{Title: "X", ItemURL: server + "/item/a%2Fb"}},
		{"encoded dot", server, AudiobookInventoryItem{Title: "X", ItemURL: server + "/item/%2e%2e"}},
		{"query string", server, AudiobookInventoryItem{Title: "X", ItemURL: server + "/item/li_1?token=secret"}},
		{"fragment", server, AudiobookInventoryItem{Title: "X", ItemURL: server + "/item/li_1#frag"}},
		{"control char", server, AudiobookInventoryItem{Title: "X", ItemURL: server + "/item/li_1\n"}},
		{"encoded control char", server, AudiobookInventoryItem{Title: "X", ItemURL: server + "/item/li_1%0a"}},
		{"trailing slash server", server + "/", AudiobookInventoryItem{Title: "X", ItemURL: server + "/item/li_1"}},
	}
	for _, tc := range badInputs {
		if changed, err := s.ReconcileAudiobookInventory(ctx, alice, tc.server, []AudiobookInventoryItem{tc.item}); !errors.Is(err, ErrInvalidInput) || changed {
			t.Fatalf("%s: got (%v, %v), want (false, ErrInvalidInput)", tc.name, changed, err)
		}
	}
	// Seed state untouched after invalid snapshots.
	if got := countQuery(t, s, `SELECT COUNT(*) FROM copies WHERE audiobookshelf_url = ?`, seed.ItemURL); got != 1 {
		t.Fatalf("seed copy lost after validation failure")
	}

	// Simulate mid-transaction failure while retiring stale seed observation after inserting a new item.
	if _, err := s.db.ExecContext(ctx, `
		CREATE TRIGGER reject_obs_delete BEFORE DELETE ON audiobookshelf_copy_observations
		BEGIN SELECT RAISE(ABORT, 'simulated delete failure'); END
	`); err != nil {
		t.Fatal(err)
	}
	replacement := AudiobookInventoryItem{Title: "Rollback Book", Author: "R. Author", ItemURL: server + "/item/li_new"}
	if changed, err := s.ReconcileAudiobookInventory(ctx, alice, server, []AudiobookInventoryItem{replacement}); err == nil || changed {
		t.Fatalf("expected rollback error, got changed=%v err=%v", changed, err)
	}

	// Entire transaction rolled back: replacement work/copy absent, seed copy and observation preserved.
	if got := countQuery(t, s, `SELECT COUNT(*) FROM works WHERE title = 'Rollback Book'`); got != 0 {
		t.Fatalf("rollback work survived failure")
	}
	if got := countQuery(t, s, `SELECT COUNT(*) FROM copies WHERE audiobookshelf_url = ?`, replacement.ItemURL); got != 0 {
		t.Fatalf("rollback copy survived failure")
	}
	if got := countQuery(t, s, `SELECT COUNT(*) FROM copies WHERE audiobookshelf_url = ?`, seed.ItemURL); got != 1 {
		t.Fatalf("seed copy missing after rollback")
	}
	if got := countQuery(t, s, `SELECT COUNT(*) FROM audiobookshelf_copy_observations WHERE user_id = ?`, alice); got != 1 {
		t.Fatalf("seed observation missing after rollback")
	}
}

func TestAudiobookManagedCopyLookupUsesURLIndex(t *testing.T) {
	t.Parallel()
	s, _, _ := audiobookFixture(t)
	plan := explainAudiobookPlan(t, s, managedAudiobookCopyLookupSQL, "https://abs.example.test/item/1")
	if !strings.Contains(plan, "USING INDEX idx_copies_audiobookshelf_url") {
		t.Fatalf("copy lookup plan does not use idx_copies_audiobookshelf_url: %s", plan)
	}
}

func TestDeleteReaderWorkRetiresOnlyTheirAudiobookClaim(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, alice, bob := audiobookFixture(t)
	const server = "https://abs.example"
	item := AudiobookInventoryItem{Title: "Shared Audio", Author: "Author", ItemURL: server + "/item/shared"}
	for _, uid := range []string{alice, bob} {
		linkABSConnection(t, s, uid, server, []byte("token"))
		if _, err := s.ReconcileAudiobookInventory(ctx, uid, server, []AudiobookInventoryItem{item}); err != nil {
			t.Fatal(err)
		}
	}
	works, total, err := s.ListWorks(ctx, alice, ListFilter{Ownership: "owned"})
	if err != nil || total != 1 || len(works) != 1 || works[0].OwnedCopies != 1 {
		t.Fatalf("alice inventory %+v %d %v", works, total, err)
	}
	workID := works[0].ID
	bobDetail, err := s.GetWork(ctx, bob, workID)
	if err != nil || len(bobDetail.Copies) != 1 || bobDetail.OwnedCopies != 1 {
		t.Fatalf("bob inventory %+v %v", bobDetail, err)
	}
	copyID := bobDetail.Copies[0].ID
	if err := s.DeleteWork(ctx, alice, workID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetWork(ctx, alice, workID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("alice still sees shared work %v", err)
	}
	bobDetail, err = s.GetWork(ctx, bob, workID)
	if err != nil || len(bobDetail.Copies) != 1 || bobDetail.Copies[0].ID != copyID {
		t.Fatalf("bob claim affected %+v %v", bobDetail, err)
	}
	if err := s.DeleteWork(ctx, bob, workID); err != nil {
		t.Fatal(err)
	}
	if n := countQuery(t, s, "SELECT COUNT(*) FROM works WHERE id=?", workID); n != 0 {
		t.Fatalf("last claim did not retire work: %d", n)
	}
	if _, err := s.ReconcileAudiobookInventory(ctx, alice, server, []AudiobookInventoryItem{item}); err != nil {
		t.Fatal(err)
	}
	works, total, err = s.ListWorks(ctx, alice, ListFilter{Ownership: "owned"})
	if err != nil || total != 1 || len(works) != 1 || works[0].OwnedCopies != 1 {
		t.Fatalf("resynced inventory %+v %d %v", works, total, err)
	}
}
