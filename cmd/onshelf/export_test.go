package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/library"
)

var errStdoutClosed = errors.New("stdout closed")

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errStdoutClosed }

func TestExportHandlerLookup(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"storygraph", "json"} {
		if exportHandler(kind) == nil {
			t.Fatalf("kind %q: expected handler", kind)
		}
	}
	for _, kind := range []string{"", "goodreads", "JSON"} {
		if exportHandler(kind) != nil {
			t.Fatalf("kind %q: expected no handler", kind)
		}
	}
}

func TestExportFile(t *testing.T) {
	t.Parallel()
	as, store, user := newCLITestStores(t)
	dir := t.TempDir()
	ctx := context.Background()

	csvPath := filepath.Join(dir, "library.csv")
	if err := exportFile(ctx, "storygraph", exportHandler("storygraph"), as, store, user.Email, csvPath, nil); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(csvPath); err != nil || len(b) == 0 {
		t.Fatalf("storygraph export: err=%v len=%d", err, len(b))
	}

	jsonPath := filepath.Join(dir, "backup.json")
	if err := exportFile(ctx, "json", exportHandler("json"), as, store, user.Email, jsonPath, nil); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(jsonPath)
	if err != nil || !json.Valid(b) {
		t.Fatalf("json export: err=%v body=%q", err, b)
	}

	var stdout bytes.Buffer
	if err := exportFile(ctx, "json", exportHandler("json"), as, store, user.Email, "", &stdout); err != nil {
		t.Fatal(err)
	}
	if !json.Valid(stdout.Bytes()) {
		t.Fatalf("json stdout export: %q", stdout.String())
	}

	missingPath := filepath.Join(dir, "missing.csv")
	if err := exportFile(ctx, "storygraph", exportHandler("storygraph"), as, store, "missing@example.test", missingPath, nil); err == nil {
		t.Fatal("expected error for missing user")
	}
	if _, err := os.Stat(missingPath); !os.IsNotExist(err) {
		t.Fatalf("output must not be created for missing user: %v", err)
	}
}

func TestExportFileFailureLeavesExistingOutputIntact(t *testing.T) {
	t.Parallel()
	as, store, user := newCLITestStores(t)
	dir := t.TempDir()
	ctx := context.Background()
	output := filepath.Join(dir, "library.csv")
	previous := []byte("previous export\n")
	if err := os.WriteFile(output, previous, 0o644); err != nil {
		t.Fatal(err)
	}

	errQuery := errors.New("query failed")
	partial := func(_ context.Context, _ *library.Store, _ auth.User, w io.Writer) error {
		if _, err := w.Write([]byte("partial")); err != nil {
			return err
		}
		return errQuery
	}
	err := exportFile(ctx, "storygraph", partial, as, store, user.Email, output, nil)
	if !errors.Is(err, errQuery) {
		t.Fatalf("want query error, got %v", err)
	}
	if got, err := os.ReadFile(output); err != nil || !bytes.Equal(got, previous) {
		t.Fatalf("existing output changed: err=%v body=%q", err, got)
	}
	assertOnlyFiles(t, dir, "library.csv")
}

func TestExportFileReplacesExistingOutput(t *testing.T) {
	t.Parallel()
	as, store, user := newCLITestStores(t)
	dir := t.TempDir()
	output := filepath.Join(dir, "backup.json")
	if err := os.WriteFile(output, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := exportFile(context.Background(), "json", exportHandler("json"), as, store, user.Email, output, nil); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(output)
	if err != nil || !json.Valid(b) {
		t.Fatalf("json export did not replace output: err=%v body=%q", err, b)
	}
	assertOnlyFiles(t, dir, "backup.json")
}

// setUmask changes the process umask, which is global state: callers must not run in parallel.
func setUmask(t *testing.T, mask int) {
	t.Helper()
	old := syscall.Umask(mask)
	t.Cleanup(func() { syscall.Umask(old) })
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%s mode = %o, want %o", filepath.Base(path), got, want)
	}
}

func TestPublishExportNewFileRespectsUmask(t *testing.T) {
	setUmask(t, 0o077)
	dir := t.TempDir()
	private := filepath.Join(dir, "private.json")
	if err := publishExport(private, func(w io.Writer) error { _, err := w.Write([]byte("{}")); return err }); err != nil {
		t.Fatal(err)
	}
	assertMode(t, private, 0o600)

	setUmask(t, 0o022)
	shared := filepath.Join(dir, "shared.json")
	if err := publishExport(shared, func(w io.Writer) error { _, err := w.Write([]byte("{}")); return err }); err != nil {
		t.Fatal(err)
	}
	assertMode(t, shared, 0o644)
}

func TestPublishExportOverwritePreservesMode(t *testing.T) {
	setUmask(t, 0o022)
	dir := t.TempDir()
	write := func(w io.Writer) error { _, err := w.Write([]byte("fresh")); return err }
	for _, tc := range []struct {
		name string
		mode os.FileMode
	}{{"private.json", 0o600}, {"group.json", 0o640}} {
		output := filepath.Join(dir, tc.name)
		if err := os.WriteFile(output, []byte("stale"), tc.mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(output, tc.mode); err != nil {
			t.Fatal(err)
		}
		if err := publishExport(output, write); err != nil {
			t.Fatal(err)
		}
		assertMode(t, output, tc.mode)
	}
}

func assertOnlyFiles(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if !slices.Equal(got, want) {
		t.Fatalf("dir entries = %v, want %v", got, want)
	}
}

func TestExportFileReturnsStdoutWriteFailure(t *testing.T) {
	t.Parallel()
	as, store, user := newCLITestStores(t)
	for _, kind := range []string{"storygraph", "json"} {
		err := exportFile(context.Background(), kind, exportHandler(kind), as, store, user.Email, "", failingWriter{})
		if !errors.Is(err, errStdoutClosed) || !strings.Contains(err.Error(), "export "+kind+":") {
			t.Fatalf("kind %q: want contextual stdout write error, got %v", kind, err)
		}
	}
}
