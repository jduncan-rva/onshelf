package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/db"
)

func TestNormalizeGenres(t *testing.T) {
	t.Parallel()
	if got := NormalizeGenres(nil); got == nil || len(got) != 0 {
		t.Fatalf("nil input: got %#v, want non-nil empty slice", got)
	}
	in := []string{
		"  Science   Fiction ",
		"",
		"   ",
		"science fiction",
		"Fantasy",
		"This genre label is definitely longer than forty characters",
		"1", "2", "3", "4", "5", "6", "7", "8", "9", "10",
	}
	want := []string{"Science Fiction", "Fantasy", "1", "2", "3", "4", "5", "6", "7", "8"}
	if got := NormalizeGenres(in); !reflect.DeepEqual(got, want) {
		t.Fatalf("NormalizeGenres = %#v, want %#v", got, want)
	}
	// 40-rune label with multi-byte characters is kept; 41-rune label is dropped.
	forty := "éééééééééééééééééééééééééééééééééééééééé"
	fortyOne := forty + "é"
	if got := NormalizeGenres([]string{forty, fortyOne}); !reflect.DeepEqual(got, []string{forty}) {
		t.Fatalf("rune length check = %#v, want [%q]", got, forty)
	}
}

func TestGenresFilterAndListVisibility(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, alice, bob := audiobookFixture(t)

	shared1, err := store.CreateWork(ctx, alice, CreateWorkInput{
		Title: "Dune", Owned: true, SeriesName: "Dune Chronicles",
	})
	if err != nil {
		t.Fatal(err)
	}
	shared2, err := store.CreateWork(ctx, alice, CreateWorkInput{Title: "Foundation", Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	privateWork, err := store.CreateWork(ctx, alice, CreateWorkInput{Title: "Hidden Gem", Status: "tbr"})
	if err != nil {
		t.Fatal(err)
	}
	plainWork, err := store.CreateWork(ctx, alice, CreateWorkInput{Title: "No Genres", Owned: true})
	if err != nil {
		t.Fatal(err)
	}

	g1 := []string{"Sci-Fi", "Space Opera"}
	g2 := []string{"sci-fi", "Adventure"}
	gPriv := []string{"Secret Genre", "Adventure"}
	for id, genres := range map[string]*[]string{
		shared1.ID:     &g1,
		shared2.ID:     &g2,
		privateWork.ID: &gPriv,
	} {
		if _, err := store.UpdateWork(ctx, alice, id, UpdateWorkInput{Genres: genres}); err != nil {
			t.Fatal(err)
		}
	}

	// Empty genres serialize as [] (never null) across list, detail, series, and check.
	plainDetail, err := store.GetWork(ctx, alice, plainWork.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(plainDetail.WorkSummary)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil || string(m["genres"]) != "[]" {
		t.Fatalf("expected genres:[], got %s (err=%v)", m["genres"], err)
	}
	if len(shared1.Series) == 1 {
		sd, err := store.GetSeries(ctx, bob, shared1.Series[0].ID)
		if err != nil || len(sd.Entries) != 1 || !reflect.DeepEqual(sd.Entries[0].Work.Genres, g1) {
			t.Fatalf("series entry genres = %+v (err=%v)", sd, err)
		}
	}
	chk, err := store.CheckBook(ctx, bob, "Dune", nil)
	if err != nil || chk.Work == nil || !reflect.DeepEqual(chk.Work.Genres, g1) {
		t.Fatalf("check genres = %+v (err=%v)", chk, err)
	}

	// Case-insensitive, trimmed exact match respects visibility.
	aliceList, total, err := store.ListWorks(ctx, alice, ListFilter{Genre: "  SCI-FI "})
	if err != nil || total != 2 || len(aliceList) != 2 {
		t.Fatalf("alice sci-fi filter: total=%d works=%+v err=%v", total, aliceList, err)
	}
	bobSecret, total, err := store.ListWorks(ctx, bob, ListFilter{Genre: "secret genre"})
	if err != nil || total != 0 || len(bobSecret) != 0 {
		t.Fatalf("bob saw alice's non-owned genre: total=%d works=%+v err=%v", total, bobSecret, err)
	}

	// ListGenres orders by count desc then label asc, scoped to visible works.
	aliceGenres, err := store.ListGenres(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	wantAlice := []LabelCount{
		{Label: "Adventure", Count: 2},
		{Label: "Sci-Fi", Count: 2},
		{Label: "Secret Genre", Count: 1},
		{Label: "Space Opera", Count: 1},
	}
	if !slices.Equal(aliceGenres, wantAlice) {
		t.Fatalf("alice ListGenres = %+v, want %+v", aliceGenres, wantAlice)
	}
	bobGenres, err := store.ListGenres(ctx, bob)
	if err != nil {
		t.Fatal(err)
	}
	wantBob := []LabelCount{
		{Label: "Sci-Fi", Count: 2},
		{Label: "Adventure", Count: 1},
		{Label: "Space Opera", Count: 1},
	}
	if !slices.Equal(bobGenres, wantBob) {
		t.Fatalf("bob ListGenres = %+v, want %+v", bobGenres, wantBob)
	}
}

func TestMigration005UpgradeExistingDB(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "pre005.db")
	rawConn, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open pre-005 sqlite: %v", err)
	}
	ctx := context.Background()
	if _, err := rawConn.ExecContext(ctx, `CREATE TABLE schema_migrations (name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		_ = rawConn.Close()
		t.Fatal(err)
	}
	for _, name := range []string{
		"001_initial.sql",
		"002_audiobookshelf.sql",
		"002_sso_identities.sql",
		"003_drop_copy_shelf_location.sql",
		"004_private_tag_search.sql",
	} {
		raw, err := os.ReadFile(filepath.Join("..", "db", "migrations", name))
		if err != nil {
			_ = rawConn.Close()
			t.Fatal(err)
		}
		if _, err := rawConn.ExecContext(ctx, string(raw)); err != nil {
			_ = rawConn.Close()
			t.Fatalf("apply %s: %v", name, err)
		}
		if _, err := rawConn.ExecContext(ctx, `INSERT INTO schema_migrations (name, applied_at) VALUES (?, 1000)`, name); err != nil {
			_ = rawConn.Close()
			t.Fatal(err)
		}
	}
	if _, err := rawConn.ExecContext(ctx, `
		INSERT INTO users (id, email, display_name, password_hash, role, created_at, updated_at)
			VALUES ('u1', 'reader@example.test', 'Reader', 'hash', 'admin', 1000, 1000);
		INSERT INTO works (id, title, sort_title, normalized_key, enrichment_status, created_at, updated_at)
			VALUES ('w1', 'Dune', 'dune', 'dune', 'complete', 1000, 1000);
		INSERT INTO copies (id, work_id, format, quantity, owner_user_id, created_at, updated_at)
			VALUES ('c1', 'w1', 'paperback', 1, 'u1', 1000, 1000);
	`); err != nil {
		_ = rawConn.Close()
		t.Fatal(err)
	}
	if err := rawConn.Close(); err != nil {
		t.Fatal(err)
	}

	conn, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("upgrade db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	store := NewStore(conn, filepath.Join(t.TempDir(), "covers"))
	w, err := store.GetWork(ctx, "u1", "w1")
	if err != nil {
		t.Fatal(err)
	}
	if w.EnrichmentStatus != "complete" || w.Genres == nil || len(w.Genres) != 0 {
		t.Fatalf("unexpected upgraded work: status=%q genres=%#v", w.EnrichmentStatus, w.Genres)
	}
}
