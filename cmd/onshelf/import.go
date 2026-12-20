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
	"github.com/jduncan-rva/onshelf/internal/importer"
	"github.com/jduncan-rva/onshelf/internal/library"
)

const importUsage = "usage: onshelf import <storygraph|goodreads> --user <email> <file.csv>"

func runImport(args []string) {
	if len(args) == 0 || (args[0] != "storygraph" && args[0] != "goodreads") {
		log.Fatal(importUsage)
	}
	kind := args[0]
	fs := flag.NewFlagSet("import "+kind, flag.ExitOnError)
	userEmail := fs.String("user", "", "target user email")
	_ = fs.Parse(args[1:])
	if *userEmail == "" || fs.NArg() != 1 {
		log.Fatal(importUsage)
	}
	_, _, authStore, libStore, _, closeDB := openStores()
	defer closeDB()
	if err := importFile(context.Background(), kind, authStore, libStore, *userEmail, fs.Arg(0), os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func importFile(ctx context.Context, kind string, authStore *auth.Store, store *library.Store, email, path string, out io.Writer) error {
	var fn func(context.Context, *library.Store, string, io.Reader) (*importer.Summary, error)
	switch kind {
	case "storygraph":
		fn = importer.ImportStoryGraphCSV
	case "goodreads":
		fn = importer.ImportGoodreadsCSV
	default:
		return fmt.Errorf("unknown import kind %q", kind)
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
	sum, err := fn(ctx, store, user.ID, f)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(sum)
}
