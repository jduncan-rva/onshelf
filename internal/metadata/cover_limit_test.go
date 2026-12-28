package metadata

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestDownloadCoverFamilyBudget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	res, _ := olServer(t, nil)
	res.cfg.MaxCoverBytes = int64(len(testPNG) + 1)
	url := res.cfg.OpenLibraryBase + "/cover.png"

	for _, workID := range []string{"existing", "existing"} {
		// The second download must credit the file it will replace.
		if name, err := res.DownloadCover(ctx, workID, url); err != nil || name != "existing.png" {
			t.Fatalf("download cover %q: name=%q err=%v", workID, name, err)
		}
	}
	if name, err := res.DownloadCover(ctx, "new", url); name != "" || !errors.Is(err, ErrCoverLimit) {
		t.Fatalf("download beyond budget: name=%q err=%v", name, err)
	}
	if _, err := os.Stat(filepath.Join(res.cfg.CoversDir, "new.png")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("denied cover should not exist: %v", err)
	}

	res.cfg.MaxCoverBytes = int64(len(testPNG) - 1)
	if _, err := res.DownloadCover(ctx, "existing", url); !errors.Is(err, ErrCoverLimit) {
		t.Fatalf("replacement above tightened cap: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(res.cfg.CoversDir, "existing.png"))
	if err != nil || !bytes.Equal(got, testPNG) {
		t.Fatalf("tightened cap changed existing cover: size=%d err=%v", len(got), err)
	}
}

func TestDownloadCoverFamilyBudgetConcurrentResolvers(t *testing.T) {
	t.Parallel()
	first, _ := olServer(t, nil)
	first.cfg.MaxCoverBytes = int64(len(testPNG))
	second := NewResolver(first.cfg)
	allowLoopbackCovers(second)
	url := first.cfg.OpenLibraryBase + "/cover.png"

	results := make(chan error, 2)
	for i, res := range []*Resolver{first, second} {
		go func() {
			_, err := res.DownloadCover(context.Background(), []string{"first", "second"}[i], url)
			results <- err
		}()
	}
	a, b := <-results, <-results
	if !(a == nil && errors.Is(b, ErrCoverLimit) || b == nil && errors.Is(a, ErrCoverLimit)) {
		t.Fatalf("expected one admission and one denial: %v, %v", a, b)
	}
	entries, err := os.ReadDir(first.cfg.CoversDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected exactly one cached file: %v err=%v", entries, err)
	}
}

func TestEnrichCoverFamilyBudget(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	ctx := context.Background()
	e, store, user, _ := enricherFixture(t, map[string]string{
		"/isbn/9780441172719.json": `{"title":"Private title","works":[{"key":"/works/OL1W"}],"covers":[7]}`,
		"/works/OL1W.json":         `{"description":"Enriched description"}`,
	})
	e.auditLogger = slog.New(slog.NewJSONHandler(&logs, nil))
	e.resolver.cfg.MaxCoverBytes = int64(len(testPNG))
	e.resolver.cfg.FamilyID = "family-test"
	coverURL := e.resolver.cfg.OpenLibraryBase + "/cover.png"
	if _, err := e.resolver.DownloadCover(ctx, "existing", coverURL); err != nil {
		t.Fatal(err)
	}
	w, err := store.CreateWork(ctx, user, library.CreateWorkInput{
		Title: "Private title", ISBN: "9780441172719",
	})
	if err != nil {
		t.Fatal(err)
	}
	e.RunOnce(ctx)
	got, err := store.GetWork(ctx, user, w.ID)
	if err != nil || got.EnrichmentStatus != "complete" || got.HasCover || got.Description != "Enriched description" {
		t.Fatalf("expected persisted enrichment without cover: %+v err=%v", got, err)
	}

	var audit map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(logs.Bytes()), &audit); err != nil {
		t.Fatalf("expected one structured audit record: %v, logs=%s", err, &logs)
	}
	for key, want := range map[string]any{
		"msg": "audit", "event": "family_limit", "outcome": "denied", "limit": "cover_bytes",
		"max": float64(len(testPNG)), "family_id": "family-test", "work_id": w.ID,
	} {
		if audit[key] != want {
			t.Errorf("audit %s = %v, want %v", key, audit[key], want)
		}
	}
	for _, secret := range []string{"http", "Private title", "9780441172719"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("audit leaked %q: %s", secret, &logs)
		}
	}
}

func TestCoverPartialWriteCleansUp(t *testing.T) {
	t.Parallel()
	res, _ := olServer(t, nil)
	res.cfg.MaxCoverBytes = int64(len(testPNG))
	dir := res.cfg.CoversDir
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeErr := errors.New("disk full")
	err := writeCover(dir, "failed.png", testPNG, func(f *os.File, data []byte) (int, error) {
		n, err := f.Write(data[:len(data)/2])
		if err != nil {
			return n, err
		}
		return n, writeErr
	})
	if !errors.Is(err, writeErr) {
		t.Fatalf("partial write: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("partial write left cache files: %v, err=%v", entries, err)
	}
	if _, err := res.DownloadCover(context.Background(), "success", res.cfg.OpenLibraryBase+"/cover.png"); err != nil {
		t.Fatalf("download after failed write: %v", err)
	}
}

func TestCoverBudgetCountsTemporaryFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, coverTempPrefix+"abandoned"), testPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkCoverBudget(dir, "cover.png", 0); !errors.Is(err, ErrCoverLimit) {
		t.Fatalf("temporary file should count toward budget: %v", err)
	}
}

func TestCoverRemovesStaleTemps(t *testing.T) {
	t.Parallel()
	for _, limit := range []int64{0, int64(len(testPNG))} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			res, _ := olServer(t, nil)
			res.cfg.MaxCoverBytes = limit
			dir := res.cfg.CoversDir
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			stale := filepath.Join(dir, coverTempPrefix+"abandoned")
			if err := os.WriteFile(stale, testPNG, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := res.DownloadCover(context.Background(), "new", res.cfg.OpenLibraryBase+"/cover.png"); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("stale file remains: %v", err)
			}
		})
	}
}
