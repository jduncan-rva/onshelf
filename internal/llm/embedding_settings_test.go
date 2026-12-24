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

func newTestEmbeddingStore(t *testing.T) (*EmbeddingStore, *sql.DB, string) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	store, err := NewEmbeddingStore(context.Background(), conn, dir)
	if err != nil {
		t.Fatalf("new embedding store: %v", err)
	}
	return store, conn, dir
}

func rawEmbeddingKey(t *testing.T, conn *sql.DB) []byte {
	t.Helper()
	var blob []byte
	if err := conn.QueryRow(`SELECT encrypted_api_key FROM household_embedding_settings WHERE id = 1`).Scan(&blob); err != nil {
		t.Fatalf("query key: %v", err)
	}
	return blob
}

func TestEmbeddingStoreKeyEncryptKeepReplaceClear(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, conn, dir := newTestEmbeddingStore(t)

	if st, err := store.Get(ctx); err != nil || st != (EmbeddingSettings{}) {
		t.Fatalf("defaults = %+v, %v", st, err)
	}
	const secret = "sk-embed-secret-do-not-echo"
	st, err := store.Save(ctx, EmbeddingUpdate{Enabled: true, BaseURL: " https://embed.example.test/v1/ ", ModelID: "text-embedding-3-small", APIKey: ptr(secret)})
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if want := (EmbeddingSettings{Enabled: true, BaseURL: "https://embed.example.test/v1", ModelID: "text-embedding-3-small", APIKeySet: true}); st != want {
		t.Fatalf("saved = %+v", st)
	}
	if b, _ := json.Marshal(st); strings.Contains(string(b), secret) {
		t.Fatalf("settings JSON leaked key: %s", b)
	}
	blob := rawEmbeddingKey(t, conn)
	if len(blob) == 0 || bytes.Contains(blob, []byte(secret)) {
		t.Fatal("ciphertext missing or contains plaintext")
	}
	if cfg, err := store.Config(ctx); err != nil || cfg.apiKey != secret {
		t.Fatalf("config key = %q, %v", cfg.apiKey, err)
	}
	// The chat LLM settings are a separate slot and key file.
	chat, err := NewStore(ctx, conn, dir)
	if err != nil {
		t.Fatal(err)
	}
	if chatSt, err := chat.Get(ctx); err != nil || chatSt.APIKeySet || chatSt.ModelID != "" {
		t.Fatalf("chat settings changed: %+v, %v", chatSt, err)
	}

	// Keep: nil APIKey leaves ciphertext untouched.
	if st, err = store.Save(ctx, EmbeddingUpdate{BaseURL: "http://localhost:11434/v1", ModelID: "nomic"}); err != nil || !st.APIKeySet || st.Enabled {
		t.Fatalf("keep = %+v, %v", st, err)
	}
	if !bytes.Equal(blob, rawEmbeddingKey(t, conn)) {
		t.Fatal("keep rewrote the ciphertext")
	}
	// Replace.
	if _, err = store.Save(ctx, EmbeddingUpdate{BaseURL: "http://localhost:11434/v1", ModelID: "nomic", APIKey: ptr("sk-new")}); err != nil {
		t.Fatal(err)
	}
	if cfg, err := store.Config(ctx); err != nil || cfg.apiKey != "sk-new" {
		t.Fatalf("replaced key = %q, %v", cfg.apiKey, err)
	}

	// A missing key file with a stored key fails loudly; a foreign key cannot decrypt.
	keyPath := filepath.Join(dir, EmbeddingKeyFileName)
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if _, err := NewEmbeddingStore(ctx, conn, dir); err == nil {
		t.Fatal("expected missing key error with stored api key")
	}
	otherDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(otherDir, EmbeddingKeyFileName), bytes.Repeat([]byte{7}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	other, err := NewEmbeddingStore(ctx, conn, otherDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Config(ctx); !errors.Is(err, ErrEmbeddingDecrypt) {
		t.Fatalf("foreign key decrypt: %v", err)
	}

	// Clear: the key file is no longer required.
	if st, err = other.Save(ctx, EmbeddingUpdate{APIKey: ptr("")}); err != nil || st.APIKeySet {
		t.Fatalf("clear = %+v, %v", st, err)
	}
	if rawEmbeddingKey(t, conn) != nil {
		t.Fatal("clear left ciphertext behind")
	}
	if _, err := NewEmbeddingStore(ctx, conn, dir); err != nil {
		t.Fatalf("reopen without stored key: %v", err)
	}
}

func TestEmbeddingStoreValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, _ := newTestEmbeddingStore(t)
	for name, in := range map[string]EmbeddingUpdate{
		"enabled without url":   {Enabled: true, ModelID: "m"},
		"enabled without model": {Enabled: true, BaseURL: "https://x.test/v1"},
		"userinfo":              {BaseURL: "https://u:p@x.test/v1"},
		"key whitespace":        {APIKey: ptr("sk one")},
		"backslash":             {BaseURL: `http://x.test\@evil.test/v1`},
		"malformed host":        {BaseURL: "http://bad..host/v1"},
		"invalid port":          {BaseURL: "http://localhost:70000/v1"},
		"link-local ipv4":       {BaseURL: "http://169.254.169.254/v1"},
		"link-local ipv6":       {BaseURL: "http://[fe80::1]/v1"},
		"link-local mapped v4":  {BaseURL: "http://[::ffff:169.254.169.254]/v1"},
	} {
		if _, err := store.Save(ctx, in); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if st, err := store.Get(ctx); err != nil || st != (EmbeddingSettings{}) {
		t.Fatalf("invalid saves must not persist: %+v, %v", st, err)
	}
	for _, allowed := range []string{"http://localhost:11434/v1", "http://192.168.1.20:8080/v1"} {
		if _, err := store.Save(ctx, EmbeddingUpdate{Enabled: true, BaseURL: allowed, ModelID: "m"}); err != nil {
			t.Errorf("expected %s to be accepted, got %v", allowed, err)
		}
	}
}
