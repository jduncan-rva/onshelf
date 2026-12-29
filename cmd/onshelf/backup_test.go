package main

import (
	"context"
	"database/sql"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/db"
	_ "modernc.org/sqlite"
)

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func openRawSQLite(t *testing.T, path string) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite", backupSQLiteDSN(path))
	mustOK(t, err)
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func assertNoTables(t *testing.T, label, path string, forbidden ...string) {
	t.Helper()
	rows, err := openRawSQLite(t, path).Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	mustOK(t, err)
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var name string
		mustOK(t, rows.Scan(&name))
		have[name] = true
	}
	for _, name := range forbidden {
		if have[name] {
			t.Fatalf("%s unexpectedly has table %q (all=%v)", label, name, have)
		}
	}
}

// holdReadTx keeps a WAL read snapshot open so subsequent commits stay in -wal.
func holdReadTx(t *testing.T, path, probeQuery string) {
	t.Helper()
	tx, err := openRawSQLite(t, path).Begin()
	mustOK(t, err)
	var n int
	if err := tx.QueryRow(probeQuery).Scan(&n); err != nil {
		_ = tx.Rollback()
		t.Fatalf("prime WAL reader tx on %s: %v", path, err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
}

func requireNonEmptyWAL(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path + "-wal")
	if err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty WAL for %s: info=%v err=%v", path, info, err)
	}
}

func walkTreeModes(t *testing.T, root string) map[string]os.FileMode {
	t.Helper()
	got := map[string]os.FileMode{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		got[filepath.ToSlash(rel)] = info.Mode().Perm()
		return nil
	})
	mustOK(t, err)
	return got
}

func assertNoDestOrStaging(t *testing.T, parentDir, dest string) {
	t.Helper()
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		t.Fatalf("destination %s must not exist after failure: %v", dest, err)
	}
	entries, err := os.ReadDir(parentDir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("readdir %s: %v", parentDir, err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".onshelf-backup-") {
			t.Fatalf("leftover staging dir in %s: %s", parentDir, e.Name())
		}
	}
}

func TestRunBackupSQLiteLiveWAL(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "onshelf.db")
	destPath := filepath.Join(dir, "backups", "onshelf-backup's.db")

	src, err := sql.Open("sqlite", "file:"+filepath.ToSlash(srcPath)+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	mustOK(t, err)
	src.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = src.Close() })

	_, err = src.Exec(`CREATE TABLE backup_probe (id INTEGER PRIMARY KEY, note TEXT NOT NULL)`)
	mustOK(t, err)
	holdReadTx(t, srcPath, `SELECT COUNT(*) FROM backup_probe`)
	_, err = src.Exec(`INSERT INTO backup_probe (id, note) VALUES (1, 'from-wal')`)
	mustOK(t, err)
	requireNonEmptyWAL(t, srcPath)

	mustOK(t, runBackupSQLite(context.Background(), srcPath, destPath))
	info, err := os.Stat(destPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("backup stat=%v err=%v, want mode 0600", info, err)
	}
	var note string
	if err := openRawSQLite(t, destPath).QueryRow(`SELECT note FROM backup_probe WHERE id = 1`).Scan(&note); err != nil || note != "from-wal" {
		t.Fatalf("query backup row: note=%q err=%v", note, err)
	}
	assertNoTables(t, "source", srcPath, "schema_migrations", "works")
	assertNoTables(t, "backup", destPath, "schema_migrations", "works")
}

func TestRunBackupSQLiteErrors(t *testing.T) {
	t.Parallel()
	t.Run("missing_source", testRunBackupSQLiteMissingSource)
	t.Run("symlink_source", testRunBackupSQLiteSymlinkSource)
	t.Run("existing_dest", testRunBackupSQLiteExistingDest)
}

func testRunBackupSQLiteMissingSource(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	srcPath, destPath := filepath.Join(dir, "missing.db"), filepath.Join(dir, "out.db")
	err := runBackupSQLite(context.Background(), srcPath, destPath)
	if err == nil || !strings.Contains(err.Error(), "stat source database") {
		t.Fatalf("expected missing source error, got %v", err)
	}
	for _, p := range []string{srcPath, destPath} {
		if _, statErr := os.Stat(p); !os.IsNotExist(statErr) {
			t.Fatalf("%s must not be created: %v", p, statErr)
		}
	}
}

func testRunBackupSQLiteSymlinkSource(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	realPath, srcPath, destPath := filepath.Join(dir, "real.db"), filepath.Join(dir, "link.db"), filepath.Join(dir, "out.db")
	conn, err := db.Open(realPath)
	mustOK(t, err)
	_ = conn.Close()
	mustOK(t, os.Symlink(realPath, srcPath))
	if err := runBackupSQLite(context.Background(), srcPath, destPath); err == nil {
		t.Fatal("expected symlink source error")
	}
	if _, statErr := os.Stat(destPath); !os.IsNotExist(statErr) {
		t.Fatalf("destination must not be created: %v", statErr)
	}
}

func testRunBackupSQLiteExistingDest(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	srcPath, destPath := filepath.Join(dir, "onshelf.db"), filepath.Join(dir, "existing.db")
	src, err := db.Open(srcPath)
	mustOK(t, err)
	t.Cleanup(func() { _ = src.Close() })
	mustOK(t, os.WriteFile(destPath, []byte("keep"), 0o600))
	if err := runBackupSQLite(context.Background(), srcPath, destPath); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected destination exists error, got %v", err)
	}
	if got, err := os.ReadFile(destPath); err != nil || string(got) != "keep" {
		t.Fatalf("existing destination modified: %q err=%v", got, err)
	}
}

func TestParseBackupArgs(t *testing.T) {
	t.Parallel()
	str := func(s string) *string { return &s }
	famID := strings.Repeat("a", 32)
	cases := []struct {
		name    string
		args    []string
		want    backupOptions
		wantErr bool
	}{
		{name: "positional", args: []string{"/tmp/a"}, want: backupOptions{DestDir: "/tmp/a"}},
		{name: "output_flag", args: []string{"--output", "/tmp/b"}, want: backupOptions{DestDir: "/tmp/b"}},
		{name: "family_positional", args: []string{"--family", famID, "/tmp/c"}, want: backupOptions{DestDir: "/tmp/c", Family: str(famID)}},
		{name: "family_output", args: []string{"--family", famID, "--output", "/tmp/d"}, want: backupOptions{DestDir: "/tmp/d", Family: str(famID)}},
		{name: "explicit_empty_family", args: []string{"--family", "", "/tmp/e"}, want: backupOptions{DestDir: "/tmp/e", Family: str("")}},
		{name: "missing", args: nil, wantErr: true},
		{name: "family_only", args: []string{"--family", famID}, wantErr: true},
		{name: "both", args: []string{"--output", "/tmp/a", "/tmp/b"}, wantErr: true},
		{name: "empty_output_and_pos", args: []string{"--output", "", "/tmp/b"}, wantErr: true},
		{name: "extra_positional", args: []string{"/tmp/a", "/tmp/b"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseBackupArgs(tc.args, &strings.Builder{})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				return
			}
			mustOK(t, err)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

type backupFixture struct {
	dataDir, fam1, fam2 string
}

// newLiveBackupFixture builds a multi-family data dir with committed WAL rows
// held in -wal on control.db and both family DBs, an unmigrated family 2 DB,
// plus keys, covers, legacy DB, and unregistered files that must be omitted.
func newLiveBackupFixture(t *testing.T) backupFixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	controlPath := filepath.Join(dir, "control.db")

	ctrl, err := db.OpenControl(controlPath)
	mustOK(t, err)
	t.Cleanup(func() { _ = ctrl.Close() })

	f1, err := publishTestFamily(ctx, ctrl, "Alpha")
	mustOK(t, err)
	f2, err := publishTestFamily(ctx, ctrl, "Beta")
	mustOK(t, err)
	holdReadTx(t, controlPath, `SELECT COUNT(*) FROM email_routes`)
	mustOK(t, ctrl.RegisterEmail(ctx, "wal-route@example.test", f1.ID, "user-1"))
	requireNonEmptyWAL(t, controlPath)

	// Family 1: migrated household DB with WAL-held work row.
	f1Dir := filepath.Join(dir, "families", f1.ID)
	f1DB := filepath.Join(f1Dir, "onshelf.db")
	f1Conn, err := db.Open(f1DB)
	mustOK(t, err)
	t.Cleanup(func() { _ = f1Conn.Close() })
	holdReadTx(t, f1DB, `SELECT COUNT(*) FROM works`)
	_, err = f1Conn.Exec(`INSERT INTO works (id, title, sort_title, normalized_key, created_at, updated_at) VALUES ('w1', 'WAL Dune', 'wal dune', 'wal dune', 1, 1)`)
	mustOK(t, err)
	requireNonEmptyWAL(t, f1DB)

	// Family 2: unmigrated WAL DB (no schema_migrations) to prove sources are not migrated.
	f2Dir := filepath.Join(dir, "families", f2.ID)
	mustOK(t, os.MkdirAll(f2Dir, 0o700))
	f2DB := filepath.Join(f2Dir, "onshelf.db")
	f2Conn, err := sql.Open("sqlite", "file:"+filepath.ToSlash(f2DB)+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	mustOK(t, err)
	f2Conn.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = f2Conn.Close() })
	_, err = f2Conn.Exec(`CREATE TABLE minimal_notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)`)
	mustOK(t, err)
	holdReadTx(t, f2DB, `SELECT COUNT(*) FROM minimal_notes`)
	_, err = f2Conn.Exec(`INSERT INTO minimal_notes (id, body) VALUES (1, 'beta-wal')`)
	mustOK(t, err)
	requireNonEmptyWAL(t, f2DB)

	unregDir := filepath.Join(dir, "families", strings.Repeat("f", 32))
	for _, p := range []string{
		filepath.Join(dir, "master.key"),
		filepath.Join(dir, "llm.key"),
		filepath.Join(dir, "audiobookshelf.key"),
		filepath.Join(dir, "onshelf.db"),
		filepath.Join(dir, "notes.txt"),
		filepath.Join(f1Dir, "covers", "c1.jpg"),
		filepath.Join(f1Dir, "secret.key"),
		filepath.Join(f2Dir, "covers", "c2.jpg"),
		filepath.Join(unregDir, "onshelf.db"),
	} {
		mustOK(t, os.MkdirAll(filepath.Dir(p), 0o700))
		mustOK(t, os.WriteFile(p, []byte("do-not-copy"), 0o600))
	}
	return backupFixture{dataDir: dir, fam1: f1.ID, fam2: f2.ID}
}

func TestOfflineBackupFullAndTargeted(t *testing.T) {
	t.Parallel()
	t.Run("full_backup", testOfflineBackupFull)
	t.Run("targeted_family", testOfflineBackupTargeted)
	t.Run("zero_families", testOfflineBackupZeroFamilies)
}

func testOfflineBackupFull(t *testing.T) {
	t.Parallel()
	fx := newLiveBackupFixture(t)
	dest := filepath.Join(t.TempDir(), "nested", "full-backup")

	res, err := runOfflineBackup(context.Background(), fx.dataDir, backupOptions{DestDir: dest})
	mustOK(t, err)
	if res.FamilyCount != 2 {
		t.Fatalf("FamilyCount=%d, want 2", res.FamilyCount)
	}
	wantTree := map[string]os.FileMode{
		".":                                   0o700,
		"control.db":                          0o600,
		"families":                            0o700,
		"families/" + fx.fam1:                 0o700,
		"families/" + fx.fam1 + "/onshelf.db": 0o600,
		"families/" + fx.fam2:                 0o700,
		"families/" + fx.fam2 + "/onshelf.db": 0o600,
	}
	if got := walkTreeModes(t, dest); !reflect.DeepEqual(got, wantTree) {
		t.Fatalf("layout/modes mismatch:\ngot  %v\nwant %v", got, wantTree)
	}

	assertNoTables(t, "source control.db", filepath.Join(fx.dataDir, "control.db"), "schema_migrations", "works", "users")
	assertNoTables(t, "backup control.db", filepath.Join(dest, "control.db"), "schema_migrations", "works", "users")
	var routeFam, routeUser string
	err = openRawSQLite(t, filepath.Join(dest, "control.db")).QueryRow(
		`SELECT family_id, user_id FROM email_routes WHERE email = 'wal-route@example.test'`,
	).Scan(&routeFam, &routeUser)
	if err != nil || routeFam != fx.fam1 || routeUser != "user-1" {
		t.Fatalf("backup control.db WAL route: fam=%q user=%q err=%v", routeFam, routeUser, err)
	}

	var title, body string
	err = openRawSQLite(t, filepath.Join(dest, "families", fx.fam1, "onshelf.db")).QueryRow(`SELECT title FROM works WHERE id = 'w1'`).Scan(&title)
	if err != nil || title != "WAL Dune" {
		t.Fatalf("backup fam1 WAL row: title=%q err=%v", title, err)
	}
	err = openRawSQLite(t, filepath.Join(dest, "families", fx.fam2, "onshelf.db")).QueryRow(`SELECT body FROM minimal_notes WHERE id = 1`).Scan(&body)
	if err != nil || body != "beta-wal" {
		t.Fatalf("backup fam2 WAL row: body=%q err=%v", body, err)
	}
	assertNoTables(t, "source fam2", filepath.Join(fx.dataDir, "families", fx.fam2, "onshelf.db"), "schema_migrations", "works")
	assertNoTables(t, "backup fam2", filepath.Join(dest, "families", fx.fam2, "onshelf.db"), "schema_migrations", "works")
}

func testOfflineBackupTargeted(t *testing.T) {
	t.Parallel()
	fx := newLiveBackupFixture(t)
	dest := filepath.Join(t.TempDir(), "targeted-backup")

	res, err := runOfflineBackup(context.Background(), fx.dataDir, backupOptions{DestDir: dest, Family: &fx.fam1})
	mustOK(t, err)
	if res.FamilyCount != 1 {
		t.Fatalf("FamilyCount=%d, want 1", res.FamilyCount)
	}
	wantTree := map[string]os.FileMode{
		".":                                   0o700,
		"control.db":                          0o600,
		"families":                            0o700,
		"families/" + fx.fam1:                 0o700,
		"families/" + fx.fam1 + "/onshelf.db": 0o600,
	}
	if got := walkTreeModes(t, dest); !reflect.DeepEqual(got, wantTree) {
		t.Fatalf("targeted layout/modes mismatch:\ngot  %v\nwant %v", got, wantTree)
	}
}

func testOfflineBackupZeroFamilies(t *testing.T) {
	t.Parallel()
	dir, _ := newOfflineFixture(t, 0)
	dest := filepath.Join(t.TempDir(), "zero-families")

	res, err := runOfflineBackup(context.Background(), dir, backupOptions{DestDir: dest})
	if err != nil || res.FamilyCount != 0 {
		t.Fatalf("zero families backup: res=%+v err=%v", res, err)
	}
	wantTree := map[string]os.FileMode{".": 0o700, "control.db": 0o600}
	if got := walkTreeModes(t, dest); !reflect.DeepEqual(got, wantTree) {
		t.Fatalf("zero-family layout mismatch: got=%v want=%v", got, wantTree)
	}
}

func TestOfflineBackupFailuresDoNotPublishPartial(t *testing.T) {
	t.Parallel()
	t.Run("missing_control", testOfflineBackupMissingControl)
	t.Run("invalid_family_selectors", testOfflineBackupBadFamilySelectors)
	t.Run("missing_family_db", testOfflineBackupMissingFamilyDB)
	t.Run("mid_backup_corrupt_db", testOfflineBackupCorruptFamilyDB)
	t.Run("existing_destinations", testOfflineBackupExistingDestinations)
	t.Run("symlinked_control_wal", testOfflineBackupSymlinkedControlWAL)
}

func testOfflineBackupMissingControl(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	legacy, err := db.Open(filepath.Join(dir, "onshelf.db"))
	mustOK(t, err)
	_ = legacy.Close()

	parent := t.TempDir()
	dest := filepath.Join(parent, "backup")
	if _, err := runOfflineBackup(context.Background(), dir, backupOptions{DestDir: dest}); err == nil {
		t.Fatal("expected error when control.db is missing")
	}
	if _, err := os.Lstat(filepath.Join(dir, "control.db")); !os.IsNotExist(err) {
		t.Fatalf("missing control.db must not be created: %v", err)
	}
	assertNoDestOrStaging(t, parent, dest)
}

func testOfflineBackupBadFamilySelectors(t *testing.T) {
	t.Parallel()
	dir, _ := newOfflineFixture(t, 1)
	for _, bad := range []string{"", "../escape", "ABCDEF", strings.Repeat("e", 32)} {
		parent := t.TempDir()
		dest := filepath.Join(parent, "backup")
		sel := bad
		if _, err := runOfflineBackup(context.Background(), dir, backupOptions{DestDir: dest, Family: &sel}); err == nil {
			t.Errorf("family %q: want error", bad)
		}
		assertNoDestOrStaging(t, parent, dest)
	}
}

func testOfflineBackupMissingFamilyDB(t *testing.T) {
	t.Parallel()
	dir, ids := newOfflineFixture(t, 2)
	missingDB := filepath.Join(dir, "families", ids[1], "onshelf.db")
	mustOK(t, os.Remove(missingDB))
	for _, sel := range []*string{nil, &ids[1]} {
		parent := t.TempDir()
		dest := filepath.Join(parent, "backup")
		if _, err := runOfflineBackup(context.Background(), dir, backupOptions{DestDir: dest, Family: sel}); err == nil {
			t.Fatalf("selector=%v: want error on missing family db", sel)
		}
		if _, err := os.Lstat(missingDB); !os.IsNotExist(err) {
			t.Fatalf("missing family db must not be recreated: %v", err)
		}
		assertNoDestOrStaging(t, parent, dest)
	}
}

func testOfflineBackupCorruptFamilyDB(t *testing.T) {
	t.Parallel()
	dir, ids := newOfflineFixture(t, 2)
	mustOK(t, os.WriteFile(filepath.Join(dir, "families", ids[1], "onshelf.db"), []byte("not-sqlite"), 0o600))
	parent := t.TempDir()
	dest := filepath.Join(parent, "backup")
	if _, err := runOfflineBackup(context.Background(), dir, backupOptions{DestDir: dest}); err == nil {
		t.Fatal("expected error on corrupt family db")
	}
	assertNoDestOrStaging(t, parent, dest)
}

func testOfflineBackupExistingDestinations(t *testing.T) {
	t.Parallel()
	dir, _ := newOfflineFixture(t, 1)

	existingFile := filepath.Join(t.TempDir(), "file")
	mustOK(t, os.WriteFile(existingFile, []byte("keep"), 0o600))
	existingEmpty := filepath.Join(t.TempDir(), "empty")
	mustOK(t, os.Mkdir(existingEmpty, 0o700))
	existingFull := filepath.Join(t.TempDir(), "full")
	mustOK(t, os.Mkdir(existingFull, 0o700))
	mustOK(t, os.WriteFile(filepath.Join(existingFull, "keep.txt"), []byte("keep"), 0o600))

	for _, dest := range []string{existingFile, existingEmpty, existingFull} {
		if _, err := runOfflineBackup(context.Background(), dir, backupOptions{DestDir: dest}); err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("dest %s: want already exists error, got %v", dest, err)
		}
	}
	if got, err := os.ReadFile(existingFile); err != nil || string(got) != "keep" {
		t.Fatalf("existing file modified: %q err=%v", got, err)
	}
	if entries, err := os.ReadDir(existingEmpty); err != nil || len(entries) != 0 {
		t.Fatalf("existing empty dir modified: %v %v", entries, err)
	}
	if got, err := os.ReadFile(filepath.Join(existingFull, "keep.txt")); err != nil || string(got) != "keep" {
		t.Fatalf("existing non-empty dir modified: %q err=%v", got, err)
	}
}

func testOfflineBackupSymlinkedControlWAL(t *testing.T) {
	t.Parallel()
	dir, _ := newOfflineFixture(t, 1)
	decoy := filepath.Join(t.TempDir(), "decoy")
	mustOK(t, os.WriteFile(decoy, []byte("x"), 0o600))
	mustOK(t, os.Symlink(decoy, filepath.Join(dir, "control.db-wal")))
	parent := t.TempDir()
	dest := filepath.Join(parent, "backup")
	if _, err := runOfflineBackup(context.Background(), dir, backupOptions{DestDir: dest}); err == nil {
		t.Fatal("expected error for symlinked control.db-wal")
	}
	assertNoDestOrStaging(t, parent, dest)
}

func TestOfflineBackupCLIWithoutMasterKey(t *testing.T) {
	t.Parallel()
	bin := onshelfBinary(t)
	fx := newLiveBackupFixture(t)

	run := func(args ...string) ([]byte, error) {
		cmd := exec.Command(bin, args...)
		cmd.Env = cliEnv("ONSHELF_DATA_DIR=" + fx.dataDir)
		return cmd.CombinedOutput()
	}

	fullDest := filepath.Join(t.TempDir(), "full")
	if out, err := run("backup", fullDest); err != nil {
		t.Fatalf("onshelf backup full: %v\n%s", err, out)
	}
	wantFull := []string{".", "control.db", "families", "families/" + fx.fam1, "families/" + fx.fam1 + "/onshelf.db", "families/" + fx.fam2, "families/" + fx.fam2 + "/onshelf.db"}
	sort.Strings(wantFull)
	if got := sortedKeys(walkTreeModes(t, fullDest)); !reflect.DeepEqual(got, wantFull) {
		t.Fatalf("CLI full files=%v, want %v", got, wantFull)
	}

	targetedDest := filepath.Join(t.TempDir(), "targeted")
	if out, err := run("backup", "--family", fx.fam2, "--output", targetedDest); err != nil {
		t.Fatalf("onshelf backup targeted: %v\n%s", err, out)
	}
	wantTargeted := []string{".", "control.db", "families", "families/" + fx.fam2, "families/" + fx.fam2 + "/onshelf.db"}
	sort.Strings(wantTargeted)
	if got := sortedKeys(walkTreeModes(t, targetedDest)); !reflect.DeepEqual(got, wantTargeted) {
		t.Fatalf("CLI targeted files=%v, want %v", got, wantTargeted)
	}

	if out, err := run("backup", fullDest); err == nil || !strings.Contains(string(out), "already exists") {
		t.Fatalf("expected existing destination failure, err=%v out=%s", err, out)
	}
}

func sortedKeys(m map[string]os.FileMode) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func TestOfflineBackupUninitializedControl(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "control.db")
	mustOK(t, os.WriteFile(path, nil, 0600))
	dest := filepath.Join(t.TempDir(), "backup")
	_, err := runOfflineBackup(context.Background(), dir, backupOptions{DestDir: dest})
	if err == nil || !strings.Contains(err.Error(), "uninitialized") {
		t.Fatalf("expected uninitialized registry error, got %v", err)
	}
	data, err := os.ReadFile(path)
	mustOK(t, err)
	if len(data) != 0 {
		t.Fatalf("source changed: %d bytes", len(data))
	}
	assertNoDestOrStaging(t, filepath.Dir(dest), dest)
}
