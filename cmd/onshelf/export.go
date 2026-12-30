package main

import (
	"context"
	"crypto/rand"
	"errors"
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

const exportUsage = "usage: onshelf export <storygraph|json> --user <email> [--family <id>] [--output path]"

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
	family := familyFlag(fs)
	_ = fs.Parse(args[1:])
	if fs.NArg() != 0 {
		log.Fatal(exportUsage)
	}
	if *userEmail == "" {
		log.Fatal(exportUsage)
	}
	authStore, libStore, closeDB := mustOpenFamilyStores(family())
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

// openExportTemp creates an exclusively named sibling temp file using mode (filtered by the process umask).
// The temp name has a fixed length independent of path's basename so near-NAME_MAX destinations still fit.
func openExportTemp(path string, mode os.FileMode) (*os.File, error) {
	dir := filepath.Dir(path)
	var raw [8]byte
	for range 100 {
		if _, err := rand.Read(raw[:]); err != nil {
			return nil, err
		}
		tmpPath := filepath.Join(dir, fmt.Sprintf(".onshelf-export.%x.tmp", raw))
		f, err := os.OpenFile(tmpPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, mode)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		return f, err
	}
	return nil, fmt.Errorf("create temp file for %s: %w", path, os.ErrExist)
}

// publishExport writes through a uniquely named sibling temp file and renames it over path only after a
// complete write, so a failed export never truncates or replaces an existing file. A new file is created
// with 0600; an existing file is created with (and restored to) its existing
// permission bits so the temp file never exposes broader permissions while being written.
func publishExport(path string, write func(io.Writer) error) (err error) {
	info, statErr := os.Stat(path)
	if statErr != nil && !os.IsNotExist(statErr) {
		return statErr
	}
	createMode := os.FileMode(0o600)
	if info != nil {
		createMode = info.Mode().Perm()
	}
	f, err := openExportTemp(path, createMode)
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
