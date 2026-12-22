package llm

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/db"
)

func newTestStore(t *testing.T) (*Store, *sql.DB, string) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	store, err := NewStore(context.Background(), conn, dir)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	return store, conn, dir
}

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
	// Reopen with the same key file decrypts; missing or corrupt key file fails loudly.
	if _, err := NewStore(ctx, conn, dir); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	keyPath := filepath.Join(dir, KeyFileName)
	orig, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(ctx, conn, dir); err == nil {
		t.Fatal("expected missing key error with stored api key")
	}
	if err := os.WriteFile(keyPath, []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(ctx, conn, dir); err == nil {
		t.Fatal("expected corrupt key error")
	}
	// A different (but valid) key cannot decrypt the stored ciphertext.
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	otherDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(otherDir, KeyFileName), bytes.Repeat([]byte{7}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	other, err := NewStore(ctx, conn, otherDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Config(ctx); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("foreign key decrypt: %v", err)
	}
	if err := os.WriteFile(keyPath, orig, 0o600); err != nil {
		t.Fatal(err)
	}

	// Clear: the key file is no longer required.
	if st, err = store.Save(ctx, Update{APIKey: ptr("")}); err != nil || st.APIKeySet {
		t.Fatalf("clear = %+v, %v", st, err)
	}
	if rawKey(t, conn) != nil {
		t.Fatal("clear left ciphertext behind")
	}
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(ctx, conn, dir); err != nil {
		t.Fatalf("reopen without stored key: %v", err)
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
	} {
		if _, err := store.Save(ctx, in); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if st, err := store.Get(ctx); err != nil || st != (Settings{}) {
		t.Fatalf("invalid saves must not persist: %+v, %v", st, err)
	}
}
