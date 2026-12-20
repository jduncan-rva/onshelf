package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
