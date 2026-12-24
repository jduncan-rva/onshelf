package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jduncan-rva/onshelf/internal/db"
)

func quoteSQLiteString(s string) (string, error) {
	if strings.ContainsRune(s, 0) {
		return "", fmt.Errorf("path must not contain NUL byte")
	}
	return "'" + strings.ReplaceAll(s, "'", "''") + "'", nil
}

func runBackupSQLite(ctx context.Context, srcPath, destPath string) error {
	if _, err := os.Stat(srcPath); err != nil {
		return fmt.Errorf("stat source database %s: %w", srcPath, err)
	}
	destAbs, err := filepath.Abs(destPath)
	if err != nil {
		return fmt.Errorf("resolve backup destination %q: %w", destPath, err)
	}
	if _, err := os.Stat(destAbs); err == nil {
		return fmt.Errorf("backup destination already exists: %s", destAbs)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat backup destination %s: %w", destAbs, err)
	}
	if err := os.MkdirAll(filepath.Dir(destAbs), 0o700); err != nil {
		return fmt.Errorf("create backup directory: %w", err)
	}
	quotedDest, err := quoteSQLiteString(destAbs)
	if err != nil {
		return fmt.Errorf("invalid backup destination: %w", err)
	}

	conn, err := db.Open(srcPath)
	if err != nil {
		return fmt.Errorf("open source database: %w", err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.ExecContext(ctx, "VACUUM INTO "+quotedDest); err != nil {
		_ = os.Remove(destAbs)
		return fmt.Errorf("vacuum database into %s: %w", destAbs, err)
	}
	if err := os.Chmod(destAbs, 0o600); err != nil {
		return fmt.Errorf("chmod backup %s: %w", destAbs, err)
	}
	return nil
}

func parseBackupArgs(args []string, stderr io.Writer) (string, error) {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	output := fs.String("output", "", "destination SQLite backup file path")
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	dest := strings.TrimSpace(*output)
	if fs.NArg() > 1 {
		return "", fmt.Errorf("usage: onshelf backup [--output <path>] [<path>]")
	}
	if fs.NArg() == 1 {
		if dest != "" {
			return "", fmt.Errorf("specify either --output or a positional destination path, not both")
		}
		dest = strings.TrimSpace(fs.Arg(0))
	}
	if dest == "" {
		return "", fmt.Errorf("usage: onshelf backup [--output <path>] [<path>]")
	}
	return dest, nil
}

func runBackup(args []string) {
	dest, err := parseBackupArgs(args, os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "backup: %v\n", err)
		os.Exit(2)
	}

	dataDir := envOr("ONSHELF_DATA_DIR", "./data")
	srcPath := filepath.Join(dataDir, "onshelf.db")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := runBackupSQLite(ctx, srcPath, dest); err != nil {
		fmt.Fprintf(os.Stderr, "backup: %v\n", err)
		os.Exit(1)
	}
	destAbs, err := filepath.Abs(dest)
	if err != nil {
		destAbs = dest
	}
	fmt.Fprintf(os.Stdout, "backed up %s to %s\n", srcPath, destAbs)
}
