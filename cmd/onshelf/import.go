package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/importer"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
)

const (
	importUsage     = "usage: onshelf import <storygraph|goodreads|isbns> --user <email> [--family <id>] [--format paperback|hardcover] <file>"
	isbnImportUsage = "usage: onshelf import isbns --user <email> [--family <id>] [--format paperback|hardcover] <file>"
)

// familyFlag registers --family on fs. The returned func reports the selector after
// parsing: nil when the flag was omitted, otherwise a pointer (possibly to "").
func familyFlag(fs *flag.FlagSet) func() *string {
	value := fs.String("family", "", "family ID (required when more than one family is registered)")
	return func() *string {
		var selector *string
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "family" {
				selector = value
			}
		})
		return selector
	}
}

// openFamilyStores opens the selected existing family's database with the shared offline
// seam. It never creates storage, falls back to the legacy root database, or loads a master key.
func openFamilyStores(selector *string) (*auth.Store, *library.Store, func(), error) {
	families, err := openOfflineFamilies(envOr("ONSHELF_DATA_DIR", "./data"))
	if err != nil {
		return nil, nil, nil, err
	}
	defer families.Close()
	family, err := families.Select(context.Background(), selector)
	if err != nil {
		return nil, nil, nil, err
	}
	conn, err := db.Open(family.DBPath)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("open family %q database: %w", family.ID, err)
	}
	store := library.NewStore(conn, family.CoversDir)
	store.SetLLMEnabledLookup(llm.EnabledTx)
	return auth.NewStore(conn), store, func() { _ = conn.Close() }, nil
}

// mustOpenFamilyStores is the CLI wrapper that fails loudly.
func mustOpenFamilyStores(selector *string) (*auth.Store, *library.Store, func()) {
	authStore, store, closeDB, err := openFamilyStores(selector)
	if err != nil {
		log.Fatal(err)
	}
	return authStore, store, closeDB
}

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
	family := familyFlag(fs)
	_ = fs.Parse(args[1:])
	if *userEmail == "" || fs.NArg() != 1 {
		log.Fatal(importUsage)
	}
	authStore, libStore, closeDB := mustOpenFamilyStores(family())
	defer closeDB()
	if err := importFile(context.Background(), fn, authStore, libStore, *userEmail, fs.Arg(0), os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func runImportISBNs(args []string) {
	fs := flag.NewFlagSet("import isbns", flag.ExitOnError)
	userEmail := fs.String("user", "", "target user email")
	format := fs.String("format", "paperback", "default copy format (paperback or hardcover)")
	family := familyFlag(fs)
	_ = fs.Parse(args)
	if *userEmail == "" || fs.NArg() != 1 {
		log.Fatal(isbnImportUsage)
	}
	normalizedFormat, err := importer.NormalizeISBNImportFormat(*format)
	if err != nil {
		log.Fatal(err)
	}
	authStore, libStore, closeDB := mustOpenFamilyStores(family())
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
