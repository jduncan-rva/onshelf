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

type exportFunc func(ctx context.Context, store *library.Store, user auth.User, w io.Writer) error

// exportHandler is the single authoritative export kind lookup. It returns nil for unsupported kinds.
func exportHandler(kind string) exportFunc {
	switch kind {
	case "storygraph":
		return func(ctx context.Context, store *library.Store, user auth.User, w io.Writer) error {
			return export.StoryGraphCSV(ctx, store, user.ID, w)
		}
	case "json":
		return export.JSONBackup
	}
	return nil
}

func runExport(args []string) {
	if len(args) < 1 {
		log.Fatal(exportUsage)
	}
	kind := args[0]
	write := exportHandler(kind)
	if write == nil {
		log.Fatal(exportUsage)
	}
	fs := flag.NewFlagSet("export "+kind, flag.ExitOnError)
	userEmail := fs.String("user", "", "user email to export")
	output := fs.String("output", "", "output file (default stdout)")
	_ = fs.Parse(args[1:])
	if *userEmail == "" {
		log.Fatal(exportUsage)
	}
	_, _, authStore, libStore, _, closeDB := openStores()
	defer closeDB()
	if err := exportFile(context.Background(), kind, write, authStore, libStore, *userEmail, *output, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func exportFile(ctx context.Context, kind string, write exportFunc, authStore *auth.Store, store *library.Store, email, output string, stdout io.Writer) error {
	user, err := resolveUser(ctx, authStore, email)
	if err != nil {
		return err
	}
	out := stdout
	var f *os.File
	if output != "" {
		if f, err = os.Create(output); err != nil {
			return err
		}
		out = f
	}
	err = write(ctx, store, user, out)
	if f != nil {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		return fmt.Errorf("export %s: %w", kind, err)
	}
	return nil
}
