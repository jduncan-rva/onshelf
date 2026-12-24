package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/db"
)

func TestRunBackupSQLiteLiveWAL(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "onshelf.db")
	destPath := filepath.Join(dir, "backups", "onshelf-backup's.db")

	src, err := db.Open(srcPath)
	if err != nil {
		t.Fatalf("open source db: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })

	if _, err := src.Exec(`CREATE TABLE backup_probe (id INTEGER PRIMARY KEY, note TEXT NOT NULL)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	if _, err := src.Exec(`INSERT INTO backup_probe (id, note) VALUES (1, 'from-wal')`); err != nil {
		t.Fatalf("insert row: %v", err)
	}

	// Keep source open in WAL mode while taking a consistent backup.
	if err := runBackupSQLite(context.Background(), srcPath, destPath); err != nil {
		t.Fatalf("runBackupSQLite: %v", err)
	}

	info, err := os.Stat(destPath)
	if err != nil {
		t.Fatalf("stat backup: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode = %04o, want 0600", info.Mode().Perm())
	}

	dst, err := db.Open(destPath)
	if err != nil {
		t.Fatalf("open backup db: %v", err)
	}
	t.Cleanup(func() { _ = dst.Close() })

	var note string
	if err := dst.QueryRow(`SELECT note FROM backup_probe WHERE id = 1`).Scan(&note); err != nil {
		t.Fatalf("query backup row: %v", err)
	}
	if note != "from-wal" {
		t.Fatalf("got note=%q, want %q", note, "from-wal")
	}
}

func TestRunBackupSQLiteErrors(t *testing.T) {
	t.Parallel()

	t.Run("missing_source_does_not_create_db", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		srcPath := filepath.Join(dir, "missing.db")
		destPath := filepath.Join(dir, "out.db")

		err := runBackupSQLite(context.Background(), srcPath, destPath)
		if err == nil || !strings.Contains(err.Error(), "stat source database") {
			t.Fatalf("expected missing source error, got %v", err)
		}
		if _, statErr := os.Stat(srcPath); !os.IsNotExist(statErr) {
			t.Fatalf("missing source DB must not be created, stat err=%v", statErr)
		}
		if _, statErr := os.Stat(destPath); !os.IsNotExist(statErr) {
			t.Fatalf("backup destination must not be created, stat err=%v", statErr)
		}
	})

	t.Run("existing_destination_rejected", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		srcPath := filepath.Join(dir, "onshelf.db")
		destPath := filepath.Join(dir, "existing.db")

		src, err := db.Open(srcPath)
		if err != nil {
			t.Fatalf("open source db: %v", err)
		}
		t.Cleanup(func() { _ = src.Close() })

		if err := os.WriteFile(destPath, []byte("keep"), 0o600); err != nil {
			t.Fatalf("write existing dest: %v", err)
		}
		err = runBackupSQLite(context.Background(), srcPath, destPath)
		if err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("expected destination exists error, got %v", err)
		}
		got, err := os.ReadFile(destPath)
		if err != nil || string(got) != "keep" {
			t.Fatalf("existing destination modified: %q err=%v", got, err)
		}
	})
}

func TestParseBackupArgs(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		args    []string
		want    string
		wantErr bool
	}{
		{name: "positional", args: []string{"/tmp/a.db"}, want: "/tmp/a.db"},
		{name: "flag", args: []string{"--output", "/tmp/b.db"}, want: "/tmp/b.db"},
		{name: "missing", args: nil, wantErr: true},
		{name: "both", args: []string{"--output", "/tmp/a.db", "/tmp/b.db"}, wantErr: true},
		{name: "extra_positional", args: []string{"/tmp/a.db", "/tmp/b.db"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseBackupArgs(tc.args, &strings.Builder{})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("parseBackupArgs()=%q, want %q", got, tc.want)
			}
		})
	}
}
