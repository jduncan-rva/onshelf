package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/export"
	"github.com/jduncan-rva/onshelf/internal/library"
)

const exportUsage = "usage: onshelf export <storygraph|json> --user <email> [--output path]"

func runExport(args []string) {
	if len(args) < 1 || (args[0] != "storygraph" && args[0] != "json") {
		log.Fatal(exportUsage)
	}
	kind := args[0]
	fs := flag.NewFlagSet("export "+kind, flag.ExitOnError)
	userEmail := fs.String("user", "", "user email to export")
	output := fs.String("output", "", "output file (default stdout)")
	_ = fs.Parse(args[1:])
	if *userEmail == "" {
		log.Fatal(exportUsage)
	}
	_, _, authStore, libStore, _, closeDB := openStores()
	defer closeDB()

	ctx := context.Background()
	user, err := resolveUser(ctx, authStore, *userEmail)
	if err != nil {
		log.Fatal(err)
	}
	var out io.Writer = os.Stdout
	var f *os.File
	if *output != "" {
		if f, err = os.Create(*output); err != nil {
			log.Fatal(err)
		}
		out = f
	}
	err = writeExport(ctx, kind, libStore, user, out)
	if f != nil {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		log.Fatalf("export %s: %v", kind, err)
	}
}

func writeExport(ctx context.Context, kind string, store *library.Store, user auth.User, w io.Writer) error {
	switch kind {
	case "storygraph":
		return export.StoryGraphCSV(ctx, store, user.ID, w)
	case "json":
		return export.JSONBackup(ctx, store, user, w)
	}
	return fmt.Errorf("unknown export kind %q", kind)
}
