package importer

import (
	"bytes"
	"context"
	"encoding/csv"
	"io"
	"path/filepath"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

// limitCSV renders a minimal export for one format: header plus one record per
// (title, author) pair, with the format-specific shelf column filled in.
func limitCSV(t *testing.T, header []string, cols func(title, author string) []string, rows ...[2]string) string {
	t.Helper()
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	if err := w.Write(header); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if err := w.Write(cols(row[0], row[1])); err != nil {
			t.Fatal(err)
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func workLimitFixture(t *testing.T) (*library.Store, string) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	user, err := auth.NewStore(conn).SetupAdmin(context.Background(), "reader@example.test", "Reader", "password123")
	if err != nil {
		t.Fatal(err)
	}
	return library.NewStore(conn, dir), user.ID
}

func TestCSVImportFamilyWorkLimit(t *testing.T) {
	t.Parallel()
	formats := []struct {
		name   string
		run    func(context.Context, *library.Store, string, io.Reader) (*Summary, error)
		header []string
		cols   func(title, author string) []string
	}{
		{
			name:   "storygraph",
			run:    ImportStoryGraphCSV,
			header: []string{"Title", "Authors"},
			cols:   func(title, author string) []string { return []string{title, author} },
		},
		{
			name:   "goodreads",
			run:    ImportGoodreadsCSV,
			header: []string{"Title", "Author", "Exclusive Shelf"},
			cols:   func(title, author string) []string { return []string{title, author, "to-read"} },
		},
	}
	for _, format := range formats {
		t.Run(format.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()

			t.Run("mixed upload skips denied rows and updates matched works", func(t *testing.T) {
				t.Parallel()
				store, userID := workLimitFixture(t)
				if _, err := store.CreateWork(ctx, userID, library.CreateWorkInput{Title: "Kept", Authors: []string{"Writer"}}); err != nil {
					t.Fatal(err)
				}
				store.SetMaxWorks(1)
				// The denied row comes first so the matched row proves the import continues.
				data := limitCSV(t, format.header, format.cols, [2]string{"Denied Title", "Writer"}, [2]string{"Kept", "Writer"})
				sum, err := format.run(ctx, store, userID, bytes.NewReader([]byte(data)))
				if err != nil {
					t.Fatalf("import: %v", err)
				}
				if !sum.WorkLimitDenied {
					t.Fatalf("WorkLimitDenied = false, summary %+v", sum)
				}
				if sum.RowsProcessed != 2 || sum.Skipped != 1 || sum.WorksCreated != 0 || sum.WorksUpdated != 1 || len(sum.Errors) != 1 {
					t.Fatalf("summary = %+v", sum)
				}
				works, _, err := store.ListWorks(ctx, userID, library.ListFilter{Sort: "title"})
				if err != nil {
					t.Fatal(err)
				}
				if len(works) != 1 || works[0].Title != "Kept" {
					t.Fatalf("works after denial = %+v, want only Kept", works)
				}
			})

			t.Run("matched-only upload is not limited", func(t *testing.T) {
				t.Parallel()
				store, userID := workLimitFixture(t)
				if _, err := store.CreateWork(ctx, userID, library.CreateWorkInput{Title: "Kept", Authors: []string{"Writer"}}); err != nil {
					t.Fatal(err)
				}
				store.SetMaxWorks(1)
				data := limitCSV(t, format.header, format.cols, [2]string{"Kept", "Writer"})
				sum, err := format.run(ctx, store, userID, bytes.NewReader([]byte(data)))
				if err != nil {
					t.Fatalf("import: %v", err)
				}
				if sum.WorkLimitDenied || len(sum.Errors) != 0 || sum.Skipped != 0 || sum.WorksUpdated != 1 {
					t.Fatalf("summary = %+v", sum)
				}
			})
		})
	}
}
