package secretkey

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLoadCreatesReusesAndSeals(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "nested", "test.key")
	box, err := Load(path, false)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 || info.Size() != Size {
		t.Fatalf("unexpected key file: info=%v err=%v", info, err)
	}
	blob, err := box.Seal([]byte("secret"), []byte("aad"))
	if err != nil {
		t.Fatal(err)
	}
	again, err := Load(path, true)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if plain, err := again.Open(blob, []byte("aad")); err != nil || string(plain) != "secret" {
		t.Fatalf("open after reload = %q, %v", plain, err)
	}
	if _, err := again.Open(blob, []byte("other")); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("AAD mismatch: %v", err)
	}
	if _, err := again.Open(blob[:4], []byte("aad")); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("short blob: %v", err)
	}
}

func TestLoadRequiredMissingAndCorrupt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.key")
	if _, err := Load(path, true); err == nil {
		t.Fatal("expected missing required key error")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("required key must not be regenerated: %v", err)
	}
	if err := os.WriteFile(path, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, false); err == nil {
		t.Fatal("expected corrupt key error")
	}
	if err := os.Mkdir(filepath.Join(dir, "d.key"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(filepath.Join(dir, "d.key"), false); err == nil {
		t.Fatal("expected directory key error")
	}
}

func TestCreateWithPartialWriteLeavesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.key")
	errInjected := errors.New("injected sync failure")
	partialWrite := func(f *os.File, key []byte) error {
		_, _ = f.Write(key[:8])
		return errInjected
	}
	if _, err := createWith(path, partialWrite, syncDir); !errors.Is(err, errInjected) {
		t.Fatalf("expected injected failure, got %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("key file must not exist after failed creation: %v", err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, "test.key.tmp-*")); len(leftovers) != 0 {
		t.Fatalf("temp key files left behind: %v", leftovers)
	}
	if err := os.WriteFile(path+".tmp-stray", []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, false); err != nil {
		t.Fatalf("retry after failed creation: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) != Size || bytes.Equal(raw, make([]byte, Size)) {
		t.Fatalf("expected full random key after retry: len=%d err=%v", len(raw), err)
	}
	// A second creation never overwrites the published key.
	if _, err := createWith(path, writeAndSync, syncDir); err == nil {
		t.Fatal("expected concurrent-create error when key exists")
	}
}

func TestLoadWarnsOnLooseKeyMode(t *testing.T) {
	// Not parallel: swaps the global log writer.
	path := filepath.Join(t.TempDir(), "loose.key")
	if err := os.WriteFile(path, bytes.Repeat([]byte{1}, Size), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	if _, err := Load(path, true); err != nil {
		t.Fatalf("load: %v", err)
	}
	if out := buf.String(); !strings.Contains(out, "loose.key") || !strings.Contains(out, "chmod 600") {
		t.Fatalf("warning = %q", out)
	}
}

func TestLoadCreatesPrivateDir(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "new")
	if _, err := Load(filepath.Join(dir, "k.key"), false); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("dir mode: %v %v", info, err)
	}
}

func recordSyncs(t *testing.T, path string, fail map[string]error) (dirSyncer, *[]string) {
	t.Helper()
	var synced []string
	return func(dir string) error {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("dir %s synced before key publication: %v", dir, err)
		}
		synced = append(synced, dir)
		return fail[dir]
	}, &synced
}

func TestCreateSyncsCreatedDirsLeafToBoundary(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	errAbove := errors.New("must not touch pre-existing ancestors")
	path := filepath.Join(root, "a", "b", "test.key")
	sync, synced := recordSyncs(t, path, map[string]error{filepath.Dir(root): errAbove})
	if _, err := createWith(path, writeAndSync, sync); err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(root, "a", "b"), filepath.Join(root, "a"), root}
	if !slices.Equal(*synced, want) {
		t.Fatalf("synced %v, want %v", *synced, want)
	}

	// Key directory already exists: only it is synced.
	other := filepath.Join(root, "a", "other.key")
	sync, synced = recordSyncs(t, other, map[string]error{root: errAbove})
	if _, err := createWith(other, writeAndSync, sync); err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(root, "a")}; !slices.Equal(*synced, want) {
		t.Fatalf("synced %v, want %v", *synced, want)
	}
}

func TestCreateReportsCreatedDirParentSyncFailure(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "a", "test.key")
	errSync := errors.New("injected parent sync failure")
	sync, synced := recordSyncs(t, path, map[string]error{root: errSync})
	key, syncErr := loadOrCreate(path, false, sync)
	if !errors.Is(syncErr, errSync) || key != nil {
		t.Fatalf("expected parent sync failure and no key, got key=%v err=%v", key != nil, syncErr)
	}
	if want := []string{filepath.Join(root, "a"), root}; !slices.Equal(*synced, want) {
		t.Fatalf("synced %v, want %v", *synced, want)
	}
	published, err := os.ReadFile(path)
	if err != nil || len(published) != Size {
		t.Fatalf("published key: len=%d err=%v", len(published), err)
	}
	if strings.Contains(syncErr.Error(), string(published)) {
		t.Fatal("error exposes key material")
	}
}

func TestExistingKeySyncsOnlyKeyDirAndRetryReusesKey(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "a", "b", "test.key")
	if _, err := createWith(path, writeAndSync, syncDir); err != nil {
		t.Fatal(err)
	}
	published, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	keyDir := filepath.Dir(path)
	errAncestor := errors.New("inaccessible ancestor")
	errKeyDir := errors.New("injected key dir sync failure")
	ancestorsFail := map[string]error{filepath.Join(root, "a"): errAncestor, root: errAncestor}

	// A failing key-dir sync keeps the key unreturned, even in required mode.
	fail := map[string]error{keyDir: errKeyDir}
	for k, v := range ancestorsFail {
		fail[k] = v
	}
	sync, synced := recordSyncs(t, path, fail)
	if key, err := loadOrCreate(path, true, sync); !errors.Is(err, errKeyDir) || key != nil {
		t.Fatalf("expected key dir failure and no key, got key=%v err=%v", key != nil, err)
	}
	if want := []string{keyDir}; !slices.Equal(*synced, want) {
		t.Fatalf("synced %v, want %v", *synced, want)
	}

	// Retry with a healthy key dir succeeds with the same bytes; ancestors stay untouched.
	sync, synced = recordSyncs(t, path, ancestorsFail)
	key, err := loadOrCreate(path, true, sync)
	if err != nil || !bytes.Equal(key, published) {
		t.Fatalf("retry: same=%v err=%v", bytes.Equal(key, published), err)
	}
	if want := []string{keyDir}; !slices.Equal(*synced, want) {
		t.Fatalf("synced %v, want %v", *synced, want)
	}
}
