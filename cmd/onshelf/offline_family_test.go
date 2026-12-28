package main

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/db"
)

// newOfflineFixture writes route-less family rows, so offline tests see no
// control routes or grants unless they add them.
func newOfflineFixture(t *testing.T, families int) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	controlPath := filepath.Join(dir, "control.db")
	c, err := db.OpenControl(controlPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	control, err := sql.Open("sqlite", controlPath)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()
	var ids []string
	for i := 0; i < families; i++ {
		id := db.NewID()
		if _, err := control.Exec(`INSERT INTO families (id, name, status, created_at, updated_at) VALUES (?, 'fam', 'active', 1, 1)`, id); err != nil {
			t.Fatal(err)
		}
		fdir := filepath.Join(dir, "families", id)
		if err := os.MkdirAll(filepath.Join(fdir, "covers"), 0o700); err != nil {
			t.Fatal(err)
		}
		conn, err := db.Open(filepath.Join(fdir, "onshelf.db"))
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
		ids = append(ids, id)
	}
	return dir, ids
}

func TestOfflineFamilyLayout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	str := func(s string) *string { return &s }

	open := func(t *testing.T, dir string) *offlineFamilies {
		t.Helper()
		o, err := openOfflineFamilies(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = o.Close() })
		return o
	}

	t.Run("single family default and explicit", func(t *testing.T) {
		t.Parallel()
		dir, ids := newOfflineFixture(t, 1)
		o := open(t, dir)
		for _, sel := range []*string{nil, str(ids[0])} {
			f, err := o.Select(ctx, sel)
			if err != nil {
				t.Fatal(err)
			}
			if f.ID != ids[0] || filepath.Base(f.DBPath) != "onshelf.db" || filepath.Base(f.CoversDir) != "covers" ||
				filepath.Base(filepath.Dir(f.DBPath)) != ids[0] {
				t.Fatalf("unexpected family %+v", f)
			}
		}
	})

	t.Run("zero and multiple families need no default", func(t *testing.T) {
		t.Parallel()
		dir, _ := newOfflineFixture(t, 0)
		if _, err := open(t, dir).Select(ctx, nil); err == nil {
			t.Fatal("zero families: want error")
		}
		dir, ids := newOfflineFixture(t, 2)
		o := open(t, dir)
		_, err := o.Select(ctx, nil)
		if err == nil || !strings.Contains(err.Error(), ids[0]) || !strings.Contains(err.Error(), ids[1]) {
			t.Fatalf("multiple families: err=%v", err)
		}
		if _, err := o.Select(ctx, str(ids[1])); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("empty invalid and unknown ids", func(t *testing.T) {
		t.Parallel()
		dir, _ := newOfflineFixture(t, 1)
		o := open(t, dir)
		for _, id := range []string{"", "../x", "ABCDEF", strings.Repeat("a", 32)} {
			if _, err := o.Select(ctx, &id); err == nil {
				t.Errorf("Select(%q): want error", id)
			}
		}
	})

	t.Run("missing and aliased storage", func(t *testing.T) {
		t.Parallel()
		dir, ids := newOfflineFixture(t, 2)
		o := open(t, dir)
		missing := filepath.Join(dir, "families", ids[0], "onshelf.db")
		if err := os.Remove(missing); err != nil {
			t.Fatal(err)
		}
		if _, err := o.Select(ctx, &ids[0]); err == nil {
			t.Fatal("missing database: want error")
		}
		if _, err := os.Lstat(missing); !os.IsNotExist(err) {
			t.Fatalf("database was created: %v", err)
		}
		covers := filepath.Join(dir, "families", ids[1], "covers")
		if err := os.RemoveAll(covers); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(t.TempDir(), covers); err != nil {
			t.Fatal(err)
		}
		if _, err := o.Select(ctx, &ids[1]); err == nil {
			t.Fatal("aliased covers: want error")
		}
	})

	t.Run("missing control creates nothing", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if _, err := openOfflineFamilies(dir); err == nil {
			t.Fatal("want error")
		}
		entries, _ := os.ReadDir(dir)
		if len(entries) != 0 {
			t.Fatalf("created %v", entries)
		}
	})
}
