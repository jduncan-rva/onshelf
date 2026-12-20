package importer

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestStoryGraphImportIdempotent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	authStore := auth.NewStore(conn)
	user, err := authStore.SetupAdmin(context.Background(), "reader@example.test", "Reader", "password123")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	store := library.NewStore(conn, filepath.Join(dir, "covers"))

	// Includes UTF-8 BOM, multi-range Dates Read, quarter-star rating, blank ISBN, and Owned? = Yes.
	csvData := "\xEF\xBB\xBFTitle,Authors,Contributors,ISBN/UID,Format,Read Status,Date Added,Last Date Read,Dates Read,Read Count,Moods,Pace,Character- or Plot-Driven?,Strong Character Development?,Loveable Characters?,Diverse Characters?,Flawed Characters?,Star Rating,Review,Content Warnings,Content Warning Description,Tags,Owned?\n" +
		"Dune,Frank Herbert,,9780441172719,hardcover,read,2024/01/02,2025/02/10,\"2024/01/05-2024/01/28, 2025/01/15-2025/02/10\",2,\"adventurous, reflective\",medium,,,,,,4.75,Masterpiece,,,sci-fi,Yes\n" +
		"Piranesi,Susanna Clarke,,,paperback,to-read,2026/03/01,,,,\"mysterious\",slow,,,,,,,,,,\"favorites, fantasy\",Yes\n"

	first, err := ImportStoryGraphCSV(context.Background(), store, user.ID, strings.NewReader(csvData))
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	if first.WorksCreated != 2 || first.CopiesAdded != 2 || first.ReadRunsAdded != 2 {
		t.Fatalf("unexpected first import summary: %+v", first)
	}

	// Re-import exact same file — must not duplicate works, copies, or read runs.
	second, err := ImportStoryGraphCSV(context.Background(), store, user.ID, strings.NewReader(csvData))
	if err != nil {
		t.Fatalf("second import: %v", err)
	}
	if second.WorksCreated != 0 || second.CopiesAdded != 0 || second.ReadRunsAdded != 0 {
		t.Fatalf("re-import duplicated records: %+v", second)
	}

	works, total, err := store.ListWorks(context.Background(), user.ID, library.ListFilter{})
	if err != nil || total != 2 || len(works) != 2 {
		t.Fatalf("expected 2 works, got %d (err=%v)", total, err)
	}
	for _, w := range works {
		if w.Title == "Dune" {
			if w.UserRating == nil || *w.UserRating != 4.75 || w.ReadCount != 2 || !w.Owned {
				t.Fatalf("unexpected Dune state: %+v", w)
			}
		}
		if w.Title == "Piranesi" {
			if w.UserStatus != "tbr" || !w.Owned {
				t.Fatalf("unexpected Piranesi state: %+v", w)
			}
		}
	}
}

func TestStoryGraphImportReadsAuthorsHeader(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	user, err := auth.NewStore(conn).SetupAdmin(context.Background(), "r@example.test", "R", "password123")
	if err != nil {
		t.Fatal(err)
	}
	store := library.NewStore(conn, filepath.Join(dir, "covers"))

	csvData := "Title,Authors,Read Status\nDune,\"Frank Herbert, Brian Herbert\",to-read\nLegacy,Old Author,to-read\n"
	if _, err := ImportStoryGraphCSV(context.Background(), store, user.ID, strings.NewReader(csvData)); err != nil {
		t.Fatal(err)
	}
	works, _, err := store.ListWorks(context.Background(), user.ID, library.ListFilter{Sort: "title"})
	if err != nil || len(works) != 2 {
		t.Fatalf("works=%d err=%v", len(works), err)
	}
	if len(works[0].Authors) != 2 || works[0].Authors[0].Name != "Frank Herbert" {
		t.Fatalf("Dune authors: %+v", works[0].Authors)
	}
}
