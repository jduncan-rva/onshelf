package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"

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
	run := func(w io.Writer) error { return write(ctx, store, user, w) }
	if output == "" {
		err = run(stdout)
	} else {
		err = publishExport(output, run)
	}
	if err != nil {
		return fmt.Errorf("export %s: %w", kind, err)
	}
	return nil
}

// publishExport writes through a sibling temp file and renames it over path only after a complete write,
// so a failed export never truncates or replaces an existing file. A new file is created with 0666 so the
// process umask applies; an existing file keeps its permission bits rather than being widened.
func publishExport(path string, write func(io.Writer) error) (err error) {
	info, statErr := os.Stat(path)
	if statErr != nil && !os.IsNotExist(statErr) {
		return statErr
	}
	tmpPath := filepath.Join(filepath.Dir(path), fmt.Sprintf(".%s.%d.tmp", filepath.Base(path), os.Getpid()))
	f, err := os.OpenFile(tmpPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(f.Name())
		}
	}()
	if err = write(f); err != nil {
		return err
	}
	if info != nil {
		if err = f.Chmod(info.Mode().Perm()); err != nil {
			return err
		}
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
