package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"log"
	"os"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/importer"
	"github.com/jduncan-rva/onshelf/internal/library"
)

const (
	importUsage     = "usage: onshelf import <storygraph|goodreads|isbns> --user <email> [--format paperback|hardcover] <file>"
	isbnImportUsage = "usage: onshelf import isbns --user <email> [--format paperback|hardcover] <file>"
)

type importFunc func(context.Context, *library.Store, string, io.Reader) (*importer.Summary, error)

// importHandler is the single authoritative import kind lookup. It returns nil for unsupported kinds.
func importHandler(kind string) importFunc {
	switch kind {
	case "storygraph":
		return importer.ImportStoryGraphCSV
	case "goodreads":
		return importer.ImportGoodreadsCSV
	}
	return nil
}

func runImport(args []string) {
	if len(args) == 0 {
		log.Fatal(importUsage)
	}
	kind := args[0]
	if kind == "isbns" {
		runImportISBNs(args[1:])
		return
	}
	fn := importHandler(kind)
	if fn == nil {
		log.Fatal(importUsage)
	}
	fs := flag.NewFlagSet("import "+kind, flag.ExitOnError)
	userEmail := fs.String("user", "", "target user email")
	_ = fs.Parse(args[1:])
	if *userEmail == "" || fs.NArg() != 1 {
		log.Fatal(importUsage)
	}
	_, _, authStore, libStore, _, closeDB := openStores()
	defer closeDB()
	if err := importFile(context.Background(), fn, authStore, libStore, *userEmail, fs.Arg(0), os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func runImportISBNs(args []string) {
	fs := flag.NewFlagSet("import isbns", flag.ExitOnError)
	userEmail := fs.String("user", "", "target user email")
	format := fs.String("format", "paperback", "default copy format (paperback or hardcover)")
	_ = fs.Parse(args)
	if *userEmail == "" || fs.NArg() != 1 {
		log.Fatal(isbnImportUsage)
	}
	normalizedFormat, err := importer.NormalizeISBNImportFormat(*format)
	if err != nil {
		log.Fatal(err)
	}
	_, _, authStore, libStore, _, closeDB := openStores()
	defer closeDB()
	if err := importISBNFile(context.Background(), authStore, libStore, *userEmail, normalizedFormat, fs.Arg(0), os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func importFile(ctx context.Context, fn importFunc, authStore *auth.Store, store *library.Store, email, path string, out io.Writer) error {
	user, err := resolveUser(ctx, authStore, email)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sum, err := fn(ctx, store, user.ID, f)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(sum)
}

func importISBNFile(ctx context.Context, authStore *auth.Store, store *library.Store, email, format, path string, out io.Writer) error {
	normalizedFormat, err := importer.NormalizeISBNImportFormat(format)
	if err != nil {
		return err
	}
	user, err := resolveUser(ctx, authStore, email)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sum, err := importer.ImportISBNs(ctx, store, user.ID, normalizedFormat, f)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(sum)
}
