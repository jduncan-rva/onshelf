package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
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

func writeCheckingTempMode(t *testing.T, payload string, wantTempMode os.FileMode) func(io.Writer) error {
	t.Helper()
	return func(w io.Writer) error {
		f, ok := w.(*os.File)
		if !ok {
			t.Fatalf("expected *os.File writer, got %T", w)
		}
		info, err := os.Stat(f.Name())
		if err != nil {
			return err
		}
		if got := info.Mode().Perm(); got != wantTempMode {
			return fmt.Errorf("temp %s mode during write = %o, want %o", filepath.Base(f.Name()), got, wantTempMode)
		}
		_, err = io.WriteString(w, payload)
		return err
	}
}

func TestPublishExportNewFileIsPrivate(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name string
		mask int
		want os.FileMode
	}{
		{"private.json", 0o077, 0o600},
		{"shared.json", 0o022, 0o600},
	} {
		setUmask(t, tc.mask)
		output := filepath.Join(dir, tc.name)
		if err := publishExport(output, writeCheckingTempMode(t, "{}", tc.want)); err != nil {
			t.Fatal(err)
		}
		assertMode(t, output, tc.want)
	}
	assertOnlyFiles(t, dir, "private.json", "shared.json")
}

func TestPublishExportOverwritePreservesMode(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name     string
		mask     int
		mode     os.FileMode
		wantTemp os.FileMode
	}{
		{"private.json", 0o022, 0o600, 0o600},
		{"group.json", 0o022, 0o640, 0o640},
		{"group-write.json", 0o022, 0o660, 0o640},
		{"readonly.json", 0o022, 0o400, 0o400},
		{"shared-strict-umask.json", 0o077, 0o644, 0o600},
	} {
		setUmask(t, tc.mask)
		output := filepath.Join(dir, tc.name)
		if err := os.WriteFile(output, []byte("stale"), tc.mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(output, tc.mode); err != nil {
			t.Fatal(err)
		}
		if err := publishExport(output, writeCheckingTempMode(t, "fresh", tc.wantTemp)); err != nil {
			t.Fatal(err)
		}
		assertMode(t, output, tc.mode)
	}
}

func TestPublishExportNearNameMaxBasename(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	base := strings.Repeat("a", 250) + ".json" // 255 bytes, the filesystem NAME_MAX on Linux
	output := filepath.Join(dir, base)
	if err := publishExport(output, writeCheckingTempMode(t, "fresh", 0o600)); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(output); err != nil || string(got) != "fresh" {
		t.Fatalf("output = %q, err = %v; want %q", got, err, "fresh")
	}
	assertOnlyFiles(t, dir, base)
}

func TestPublishExportIgnoresStalePIDTempFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	output := filepath.Join(dir, "backup.json")
	staleTempName := fmt.Sprintf(".%s.%d.tmp", filepath.Base(output), os.Getpid())
	staleTempPath := filepath.Join(dir, staleTempName)
	staleBody := []byte("stale pid temp")
	if err := os.WriteFile(staleTempPath, staleBody, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(output, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(output, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishExport(output, writeCheckingTempMode(t, "fresh", 0o600)); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(output); err != nil || string(got) != "fresh" {
		t.Fatalf("output = %q, err = %v; want %q", got, err, "fresh")
	}
	assertMode(t, output, 0o600)
	if got, err := os.ReadFile(staleTempPath); err != nil || !bytes.Equal(got, staleBody) {
		t.Fatalf("stale PID temp changed: body=%q err=%v", got, err)
	}
	assertOnlyFiles(t, dir, staleTempName, "backup.json")
}

func TestPublishExportConcurrentSameDestination(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	output := filepath.Join(dir, "backup.json")
	if err := os.WriteFile(output, []byte("initial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(output, 0o600); err != nil {
		t.Fatal(err)
	}

	entered := make(chan string, 2)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	t.Cleanup(func() {
		unblock()
		wg.Wait()
	})

	payloads := []string{"export-0", "export-1"}
	for _, payload := range payloads {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- publishExport(output, func(w io.Writer) error {
				f, ok := w.(*os.File)
				if !ok {
					return fmt.Errorf("expected *os.File writer, got %T", w)
				}
				entered <- f.Name()
				<-release
				info, err := os.Stat(f.Name())
				if err != nil {
					return err
				}
				if got := info.Mode().Perm(); got != 0o600 {
					return fmt.Errorf("temp %s mode during write = %o, want 600", filepath.Base(f.Name()), got)
				}
				_, err = io.WriteString(w, payload)
				return err
			})
		}()
	}

	var names [2]string
	for i := range 2 {
		select {
		case names[i] = <-entered:
		case err := <-errs:
			t.Fatalf("concurrent publishExport failed before overlap: %v", err)
		}
	}
	if names[0] == names[1] {
		t.Fatalf("concurrent publishExport reused temp path %q", names[0])
	}
	unblock()
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent publishExport failed: %v", err)
		}
	}
	got, err := os.ReadFile(output)
	if err != nil || !slices.Contains(payloads, string(got)) {
		t.Fatalf("output = %q, err = %v; want one of %v", got, err, payloads)
	}
	assertMode(t, output, 0o600)
	assertOnlyFiles(t, dir, "backup.json")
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

// TestOfflineImportExport drives the real binary for every import/export variant: one-family
// default, ambiguous default rejection, and explicit family isolation in both directions, with
// no master key in the environment.
func TestOfflineImportExport(t *testing.T) {
	t.Parallel()
	bin := onshelfBinary(t)
	dir, ids := newOfflineFixture(t, 2)
	ctx := context.Background()
	for _, id := range ids {
		conn, err := db.Open(filepath.Join(dir, "families", id, "onshelf.db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := auth.NewStore(conn).CreateUser(ctx, "reader@example.test", "Reader", "password123", "admin"); err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
	}
	files := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(files, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	sg := write("sg.csv", "Title,Authors\nStoryGraph Only,Writer\n")
	gr := write("gr.csv", "Title,Author,Exclusive Shelf\nGoodreads Only,Writer,read\n")
	isbns := write("isbns.txt", "9780441172719\n")
	run := func(args ...string) (string, error) { return runOnshelf(bin, dir, args...) }
	imports := [][]string{
		{"import", "storygraph", "--user", "reader@example.test", sg},
		{"import", "goodreads", "--user", "reader@example.test", gr},
		{"import", "isbns", "--user", "reader@example.test", "--format", "hardcover", isbns},
	}
	// Two registered families: omitted --family is ambiguous for every variant.
	for _, args := range imports {
		if out, err := run(args...); err == nil || !strings.Contains(out, "multiple families") {
			t.Fatalf("%v: want ambiguity error, got %v\n%s", args, err, out)
		}
	}
	if out, err := run("export", "json", "--user", "reader@example.test"); err == nil || !strings.Contains(out, "multiple families") {
		t.Fatalf("export ambiguity: %v\n%s", err, out)
	}
	if out, err := run("export", "json", "--family", "", "--user", "reader@example.test"); err == nil || !strings.Contains(out, "invalid") {
		t.Fatalf("empty family must be rejected: %v\n%s", err, out)
	}
	// Explicit family A receives every import; family B stays untouched.
	for _, args := range imports {
		withFamily := append([]string{args[0], args[1], "--family", ids[0]}, args[2:]...)
		if out, err := run(withFamily...); err != nil {
			t.Fatalf("%v: %v\n%s", withFamily, err, out)
		}
	}
	exportJSON := func(id string) string {
		out, err := run("export", "json", "--family", id, "--user", "reader@example.test")
		if err != nil {
			t.Fatalf("export %s: %v\n%s", id, err, out)
		}
		return out
	}
	if out, err := run("import", "goodreads", "--family", ids[1], "--user", "reader@example.test", write("gr-b.csv", "Title,Author,Exclusive Shelf\nFamily B Only,Writer,read\n")); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	a, b := exportJSON(ids[0]), exportJSON(ids[1])
	for _, title := range []string{"StoryGraph Only", "Goodreads Only"} {
		if !strings.Contains(a, title) || strings.Contains(b, title) {
			t.Fatalf("isolation broken for %q:\nA=%s\nB=%s", title, a, b)
		}
	}
	if !strings.Contains(b, "Family B Only") || strings.Contains(a, "Family B Only") {
		t.Fatalf("reverse isolation broken:\nA=%s\nB=%s", a, b)
	}
	// StoryGraph export honors --family and --output.
	csvPath := filepath.Join(files, "out.csv")
	if out, err := run("export", "storygraph", "--family", ids[0], "--user", "reader@example.test", "--output", csvPath); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if body, err := os.ReadFile(csvPath); err != nil || !strings.Contains(string(body), "StoryGraph Only") {
		t.Fatalf("storygraph export: %v %s", err, body)
	}
}

func runOnshelf(bin, dataDir string, args ...string) (string, error) {
	cmd := exec.Command(bin, args...)
	cmd.Env = cliEnv("ONSHELF_DATA_DIR=" + dataDir)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TestOfflineImportExportSingleFamilyDefault verifies the binary targets the only registered
// family when --family is omitted.
func TestOfflineImportExportSingleFamilyDefault(t *testing.T) {
	t.Parallel()
	bin := onshelfBinary(t)
	dir, ids := newOfflineFixture(t, 1)
	conn, err := db.Open(filepath.Join(dir, "families", ids[0], "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auth.NewStore(conn).CreateUser(context.Background(), "reader@example.test", "Reader", "password123", "admin"); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	csv := filepath.Join(t.TempDir(), "gr.csv")
	if err := os.WriteFile(csv, []byte("Title,Author,Exclusive Shelf\nDefault Family Book,Writer,read\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := runOnshelf(bin, dir, "import", "goodreads", "--user", "reader@example.test", csv); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := runOnshelf(bin, dir, "export", "json", "--user", "reader@example.test"); err != nil || !strings.Contains(out, "Default Family Book") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// TestExportRejectsStrayPositional guards against a positional before --output: flag parsing stops at
// the stray argument, so without the guard --output would be ignored and the export written to stdout.
func TestExportRejectsStrayPositional(t *testing.T) {
	t.Parallel()
	bin := onshelfBinary(t)
	dir, ids := newOfflineFixture(t, 1)
	conn, err := db.Open(filepath.Join(dir, "families", ids[0], "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auth.NewStore(conn).CreateUser(context.Background(), "reader@example.test", "Reader", "password123", "admin"); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()

	out := filepath.Join(dir, "export.json")
	cmd := exec.Command(bin, "export", "json", "--user", "reader@example.test", "stray", "--output", out)
	cmd.Env = cliEnv("ONSHELF_DATA_DIR=" + dir)
	stdout, err := cmd.Output()
	if err == nil {
		t.Fatal("want usage failure for stray positional")
	}
	if len(stdout) != 0 {
		t.Fatalf("stdout should be empty, got %q", stdout)
	}
	if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
		t.Fatalf("output file should not exist, stat err=%v", statErr)
	}
}
