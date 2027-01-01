package llm

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/secretkey"
)

func newTestStore(t *testing.T) (*Store, *sql.DB, string) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	store, err := NewFamilyStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	return store, conn, dir
}

func masterKey(t *testing.T, seed byte) *secretkey.MasterKey {
	t.Helper()
	m, err := secretkey.NewMasterKey(bytes.Repeat([]byte{seed}, secretkey.Size))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// testMasterKey is the fixed key shared by this package's fixtures.
func testMasterKey(t *testing.T) *secretkey.MasterKey { return masterKey(t, 1) }

// otherMasterKey is a distinct valid key that cannot open testMasterKey blobs.
func otherMasterKey(t *testing.T) *secretkey.MasterKey { return masterKey(t, 9) }

func ptr(s string) *string { return &s }

func rawKey(t *testing.T, conn *sql.DB) []byte {
	t.Helper()
	var blob []byte
	if err := conn.QueryRow(`SELECT encrypted_api_key FROM household_llm_settings WHERE id = 1`).Scan(&blob); err != nil {
		t.Fatalf("query key: %v", err)
	}
	return blob
}

func TestStoreKeyEncryptKeepReplaceClear(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, conn, dir := newTestStore(t)

	if st, err := store.Get(ctx); err != nil || st != (Settings{}) {
		t.Fatalf("defaults = %+v, %v", st, err)
	}
	const secret = "sk-test-secret-do-not-echo"
	st, err := store.Save(ctx, Update{Enabled: true, BaseURL: " https://llm.example.test/v1/ ", ModelID: "m1", SuppressReasoning: true, APIKey: ptr(secret)})
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	want := Settings{Enabled: true, BaseURL: "https://llm.example.test/v1", ModelID: "m1", SuppressReasoning: true, APIKeySet: true}
	if st != want {
		t.Fatalf("saved = %+v", st)
	}
	if b, _ := json.Marshal(st); strings.Contains(string(b), secret) {
		t.Fatalf("settings JSON leaked key: %s", b)
	}
	blob := rawKey(t, conn)
	if len(blob) == 0 || bytes.Contains(blob, []byte(secret)) {
		t.Fatal("ciphertext missing or contains plaintext")
	}
	cfg, err := store.Config(ctx)
	if err != nil || cfg.apiKey != secret {
		t.Fatalf("config key = %q, %v", cfg.apiKey, err)
	}
	if b, _ := json.Marshal(cfg); strings.Contains(string(b), secret) {
		t.Fatalf("config JSON leaked key: %s", b)
	}

	// Keep: nil APIKey leaves ciphertext untouched.
	if st, err = store.Save(ctx, Update{BaseURL: "http://localhost:11434/v1", ModelID: "m2"}); err != nil || !st.APIKeySet || st.Enabled {
		t.Fatalf("keep = %+v, %v", st, err)
	}
	if !bytes.Equal(blob, rawKey(t, conn)) {
		t.Fatal("keep rewrote the ciphertext")
	}
	// Replace.
	if _, err = store.Save(ctx, Update{BaseURL: "http://localhost:11434/v1", ModelID: "m2", APIKey: ptr("sk-new")}); err != nil {
		t.Fatal(err)
	}
	if cfg, err = store.Config(ctx); err != nil || cfg.apiKey != "sk-new" {
		t.Fatalf("replaced key = %q, %v", cfg.apiKey, err)
	}
	// Reopen with the same master key decrypts. A different key (as with
	// ciphertext sealed under a legacy key file) does not gate construction,
	// fails on use, and can be re-saved.
	reopened, err := NewFamilyStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if cfg, err := reopened.Config(ctx); err != nil || cfg.apiKey != "sk-new" {
		t.Fatalf("reopened key = %q, %v", cfg.apiKey, err)
	}
	other, err := NewFamilyStore(conn, fixtureFamilyID, otherMasterKey(t))
	if err != nil {
		t.Fatalf("foreign ciphertext must not gate construction: %v", err)
	}
	if st, err := other.Get(ctx); err != nil || !st.APIKeySet {
		t.Fatalf("get with mismatched key = %+v, %v", st, err)
	}
	if _, err := other.Config(ctx); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("foreign key decrypt: %v", err)
	}
	if _, err := other.Save(ctx, Update{BaseURL: "http://localhost:11434/v1", ModelID: "m2", APIKey: ptr("sk-resaved")}); err != nil {
		t.Fatal(err)
	}
	if cfg, err := other.Config(ctx); err != nil || cfg.apiKey != "sk-resaved" {
		t.Fatalf("re-saved key = %q, %v", cfg.apiKey, err)
	}

	// Clear.
	if st, err = other.Save(ctx, Update{APIKey: ptr("")}); err != nil || st.APIKeySet {
		t.Fatalf("clear = %+v, %v", st, err)
	}
	if rawKey(t, conn) != nil {
		t.Fatal("clear left ciphertext behind")
	}
	if keys, err := filepath.Glob(filepath.Join(dir, "*.key")); err != nil || len(keys) != 0 {
		t.Fatalf("no key files may be created in the data dir: %v, %v", keys, err)
	}
}

func TestStoreValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, _ := newTestStore(t)
	for name, in := range map[string]Update{
		"enabled without url":   {Enabled: true, ModelID: "m"},
		"enabled without model": {Enabled: true, BaseURL: "https://x.test/v1"},
		"ftp scheme":            {BaseURL: "ftp://x.test"},
		"relative":              {BaseURL: "/v1"},
		"userinfo":              {BaseURL: "https://u:p@x.test/v1"},
		"query":                 {BaseURL: "https://x.test/v1?key=1"},
		"model control char":    {ModelID: "m\n1"},
		"key whitespace":        {APIKey: ptr("sk one")},
		"backslash in host":     {BaseURL: `http://169.254.169.254\@example.test/v1`},
		"backslash in path":     {BaseURL: `http://example.test\v1`},
		"trailing backslash":    {BaseURL: `http://example.test/\`},
		"empty host with port":  {BaseURL: "http://:8080/v1"},
		"malformed host dots":   {BaseURL: "http://bad..host/v1"},
		"leading dot host":      {BaseURL: "http://.example.test/v1"},
		"leading hyphen host":   {BaseURL: "http://-bad.example.test/v1"},
		"underscore host":       {BaseURL: "http://bad_host/v1"},
		"dot only host":         {BaseURL: "http://./v1"},
		"empty brackets":        {BaseURL: "http://[]/v1"},
		"trailing colon port":   {BaseURL: "http://localhost:/v1"},
		"port zero":             {BaseURL: "http://localhost:0/v1"},
		"port overflow":         {BaseURL: "http://localhost:65536/v1"},
		"link-local ipv4":       {BaseURL: "http://169.254.169.254/latest/meta-data"},
		"link-local ipv4 range": {BaseURL: "http://169.254.170.2:80/v1"},
		"link-local ipv6":       {BaseURL: "http://[fe80::1]/v1"},
		"link-local ipv6 zone":  {BaseURL: "http://[fe80::1%25eth0]/v1"},
		"link-local mapped v4":  {BaseURL: "http://[::ffff:169.254.169.254]/v1"},
		"link-local mapped hex": {BaseURL: "http://[::FFFF:a9fe:a9fe]/v1"},
	} {
		if _, err := store.Save(ctx, in); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if st, err := store.Get(ctx); err != nil || st != (Settings{}) {
		t.Fatalf("invalid saves must not persist: %+v, %v", st, err)
	}
	for _, allowed := range []string{
		"http://localhost:11434/v1",
		"http://127.0.0.1:8080/v1",
		"http://[::1]:8080/v1",
		"http://192.168.1.50:11434/v1",
		"http://10.0.0.5:8000/v1",
		"http://[fd00::1]:8080/v1",
		"http://ollama:11434/v1",
		"https://vllm.home.arpa./v1",
	} {
		if _, err := store.Save(ctx, Update{Enabled: true, BaseURL: allowed, ModelID: "m"}); err != nil {
			t.Errorf("expected %s to be accepted, got err = %v", allowed, err)
		}
	}
}

func TestEnabledTx(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, conn, _ := newTestStore(t)
	check := func(want bool) {
		t.Helper()
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if got, err := EnabledTx(ctx, tx); err != nil || got != want {
			t.Fatalf("EnabledTx = %v, %v; want %v", got, err, want)
		}
	}
	check(false) // missing settings
	if _, err := store.Save(ctx, Update{Enabled: true, BaseURL: "http://127.0.0.1:1", ModelID: "m"}); err != nil {
		t.Fatal(err)
	}
	check(true)
	if _, err := store.Save(ctx, Update{Enabled: false, BaseURL: "http://127.0.0.1:1", ModelID: "m"}); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestStoreFamilyIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, conn, _ := newTestStore(t)
	const famA, famB = "0123456789abcdef0123456789abcdef", "fedcba9876543210fedcba9876543210"
	a, err := NewFamilyStore(conn, famA, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	k := "sk-fam"
	if _, err := a.Save(ctx, Update{BaseURL: "http://localhost:11434/v1", ModelID: "m", APIKey: &k}); err != nil {
		t.Fatal(err)
	}
	same, _ := NewFamilyStore(conn, famA, testMasterKey(t))
	if cfg, err := same.Config(ctx); err != nil || cfg.apiKey != k {
		t.Fatalf("same family = %q, %v", cfg.apiKey, err)
	}
	other, _ := NewFamilyStore(conn, famB, testMasterKey(t))
	if _, err := other.Config(ctx); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("other family: %v", err)
	}
}
