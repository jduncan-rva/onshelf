package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jduncan-rva/onshelf/internal/db"

	_ "modernc.org/sqlite"
)

const backupUsage = "usage: onshelf backup [--family <id>] [--output <dir>] [<dir>]"

var backupSQLiteURIEscaper = strings.NewReplacer(
	"%", "%25",
	"?", "%3F",
	"#", "%23",
)

type backupOptions struct {
	DestDir string
	Family  *string
}

type backupResult struct {
	DestDir     string
	FamilyCount int
}

func backupSQLiteDSN(path string) string {
	escaped := backupSQLiteURIEscaper.Replace(filepath.ToSlash(path))
	if strings.HasPrefix(escaped, "//") {
		escaped = "//" + escaped
	}
	return "file:" + escaped + "?mode=rw&_pragma=busy_timeout(5000)"
}

func quoteSQLiteString(s string) (string, error) {
	if strings.ContainsRune(s, 0) {
		return "", fmt.Errorf("path must not contain NUL byte")
	}
	return "'" + strings.ReplaceAll(s, "'", "''") + "'", nil
}

func validateBackupSource(srcPath string) error {
	info, err := os.Lstat(srcPath)
	if err != nil {
		return fmt.Errorf("stat source database %s: %w", srcPath, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("source database %s is not a regular file: %s", srcPath, info.Mode())
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if err := checkOptional(srcPath+suffix, false); err != nil {
			return fmt.Errorf("source database %s: %w", srcPath, err)
		}
	}
	return nil
}

func checkNewBackupDest(destPath string) (string, error) {
	if strings.TrimSpace(destPath) == "" {
		return "", errors.New("backup destination must not be empty")
	}
	destAbs, err := filepath.Abs(destPath)
	if err != nil {
		return "", fmt.Errorf("resolve backup destination %q: %w", destPath, err)
	}
	if _, err := os.Lstat(destAbs); err == nil {
		return "", fmt.Errorf("backup destination already exists: %s", destAbs)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("stat backup destination %s: %w", destAbs, err)
	}
	return destAbs, nil
}

func runBackupSQLite(ctx context.Context, srcPath, destPath string) error {
	if err := validateBackupSource(srcPath); err != nil {
		return err
	}
	srcAbs, err := filepath.Abs(srcPath)
	if err != nil {
		return fmt.Errorf("resolve source database %q: %w", srcPath, err)
	}
	destAbs, err := checkNewBackupDest(destPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(destAbs), 0o700); err != nil {
		return fmt.Errorf("create backup directory: %w", err)
	}
	quotedDest, err := quoteSQLiteString(destAbs)
	if err != nil {
		return fmt.Errorf("invalid backup destination: %w", err)
	}

	conn, err := sql.Open("sqlite", backupSQLiteDSN(srcAbs))
	if err != nil {
		return fmt.Errorf("open source database: %w", err)
	}
	conn.SetMaxOpenConns(1)
	defer func() { _ = conn.Close() }()

	if _, err := conn.ExecContext(ctx, "VACUUM INTO "+quotedDest); err != nil {
		_ = os.Remove(destAbs)
		return fmt.Errorf("vacuum database into %s: %w", destAbs, err)
	}
	if err := os.Chmod(destAbs, 0o600); err != nil {
		_ = os.Remove(destAbs)
		return fmt.Errorf("chmod backup %s: %w", destAbs, err)
	}
	return nil
}

func mkdirPrivate(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	return os.Chmod(path, 0o700)
}

func checkControlSource(dataDir string) error {
	if dataDir == "" {
		return nil
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil
	}
	base, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil
	}
	if err := validateBackupSource(filepath.Join(base, "control.db")); err != nil {
		return fmt.Errorf("control registry: %w", err)
	}
	return nil
}

func resolveBackupSources(ctx context.Context, dataDir string, family *string) (string, []offlineFamily, error) {
	if err := checkControlSource(dataDir); err != nil {
		return "", nil, err
	}
	if dataDir == "" {
		return "", nil, errors.New("data directory must not be empty")
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return "", nil, fmt.Errorf("locate data directory: %w", err)
	}
	base, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", nil, fmt.Errorf("resolve data directory: %w", err)
	}
	control, err := db.OpenExistingControl(filepath.Join(base, "control.db"))
	if err != nil {
		return "", nil, fmt.Errorf("control registry: %w", err)
	}
	families := &offlineFamilies{Control: control, root: filepath.Join(base, "families")}
	defer func() { _ = families.Close() }()

	controlPath := filepath.Join(filepath.Dir(families.root), "control.db")
	if family != nil {
		target, err := families.Select(ctx, family)
		if err != nil {
			return "", nil, err
		}
		return controlPath, []offlineFamily{target}, nil
	}
	list, err := families.List(ctx)
	if err != nil {
		return "", nil, err
	}
	targets := make([]offlineFamily, 0, len(list))
	for _, fam := range list {
		target, err := families.resolve(fam.ID)
		if err != nil {
			return "", nil, err
		}
		targets = append(targets, target)
	}
	return controlPath, targets, nil
}

func stageBackupSet(ctx context.Context, stageDir, controlPath string, targets []offlineFamily) (int, error) {
	if err := runBackupSQLite(ctx, controlPath, filepath.Join(stageDir, "control.db")); err != nil {
		return 0, fmt.Errorf("backup control registry: %w", err)
	}
	if len(targets) == 0 {
		return 0, nil
	}
	familiesDir := filepath.Join(stageDir, "families")
	if err := mkdirPrivate(familiesDir); err != nil {
		return 0, fmt.Errorf("create staged families directory: %w", err)
	}
	for _, target := range targets {
		famDir := filepath.Join(familiesDir, target.ID)
		if err := mkdirPrivate(famDir); err != nil {
			return 0, fmt.Errorf("create staged family directory %s: %w", target.ID, err)
		}
		if err := runBackupSQLite(ctx, target.DBPath, filepath.Join(famDir, "onshelf.db")); err != nil {
			return 0, fmt.Errorf("backup family %s: %w", target.ID, err)
		}
	}
	return len(targets), nil
}

func runOfflineBackup(ctx context.Context, dataDir string, opts backupOptions) (backupResult, error) {
	destAbs, err := checkNewBackupDest(opts.DestDir)
	if err != nil {
		return backupResult{}, err
	}
	controlPath, targets, err := resolveBackupSources(ctx, dataDir, opts.Family)
	if err != nil {
		return backupResult{}, err
	}
	parentDir := filepath.Dir(destAbs)
	if err := os.MkdirAll(parentDir, 0o700); err != nil {
		return backupResult{}, fmt.Errorf("create backup parent directory: %w", err)
	}
	stageDir, err := os.MkdirTemp(parentDir, ".onshelf-backup-*")
	if err != nil {
		return backupResult{}, fmt.Errorf("create backup staging directory: %w", err)
	}
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(stageDir)
		}
	}()
	if err := os.Chmod(stageDir, 0o700); err != nil {
		return backupResult{}, fmt.Errorf("chmod backup staging directory: %w", err)
	}

	familyCount, err := stageBackupSet(ctx, stageDir, controlPath, targets)
	if err != nil {
		return backupResult{}, err
	}
	if _, err := checkNewBackupDest(destAbs); err != nil {
		return backupResult{}, err
	}
	if err := os.Rename(stageDir, destAbs); err != nil {
		return backupResult{}, fmt.Errorf("publish backup directory %s: %w", destAbs, err)
	}
	published = true
	return backupResult{DestDir: destAbs, FamilyCount: familyCount}, nil
}

func parseBackupArgs(args []string, stderr io.Writer) (backupOptions, error) {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	output := fs.String("output", "", "destination backup directory path")
	family := fs.String("family", "", "back up control.db plus only this family ID")
	if err := fs.Parse(args); err != nil {
		return backupOptions{}, err
	}

	var outputSet bool
	var familySelector *string
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "output":
			outputSet = true
		case "family":
			v := *family
			familySelector = &v
		}
	})

	if fs.NArg() > 1 {
		return backupOptions{}, errors.New(backupUsage)
	}
	dest := strings.TrimSpace(*output)
	if fs.NArg() == 1 {
		if outputSet {
			return backupOptions{}, errors.New("specify either --output or a positional destination path, not both")
		}
		dest = strings.TrimSpace(fs.Arg(0))
	}
	if dest == "" {
		return backupOptions{}, errors.New(backupUsage)
	}
	return backupOptions{DestDir: dest, Family: familySelector}, nil
}

func runBackup(args []string) {
	opts, err := parseBackupArgs(args, os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "backup: %v\n", err)
		os.Exit(2)
	}

	dataDir := envOr("ONSHELF_DATA_DIR", "./data")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	res, err := runOfflineBackup(ctx, dataDir, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "backup: %v\n", err)
		os.Exit(1)
	}
	label := "families"
	if res.FamilyCount == 1 {
		label = "family"
	}
	fmt.Fprintf(os.Stdout, "backed up control.db and %d %s to %s\n", res.FamilyCount, label, res.DestDir)
}
