package llm

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/db"
)

func TestRerankerStoreKeyKeepClearAndMissingKeyFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	store, err := NewRerankerStore(ctx, conn, dir)
	if err != nil {
		t.Fatal(err)
	}
	const secret = "sk-rerank-secret"
	st, err := store.Save(ctx, RerankerUpdate{Enabled: true, BaseURL: "https://rr.example.test/v1/", ModelID: "qwen3-reranker", APIKey: ptr(secret)})
	if err != nil || !st.APIKeySet || st.BaseURL != "https://rr.example.test/v1" {
		t.Fatalf("save = %+v, %v", st, err)
	}
	if st, err = store.Save(ctx, RerankerUpdate{Enabled: true, BaseURL: "https://rr.example.test/v1", ModelID: "m2"}); err != nil || !st.APIKeySet {
		t.Fatalf("keep = %+v, %v", st, err)
	}
	if cfg, err := store.Config(ctx); err != nil || cfg.apiKey != secret {
		t.Fatalf("config key = %q, %v", cfg.apiKey, err)
	}
	if st, err = store.Save(ctx, RerankerUpdate{ModelID: "m2", APIKey: ptr("")}); err != nil || st.APIKeySet {
		t.Fatalf("clear = %+v, %v", st, err)
	}
	if _, err := store.Save(ctx, RerankerUpdate{Enabled: true, APIKey: ptr(secret)}); err == nil {
		t.Fatal("enabled without base_url/model_id must fail")
	}
	if _, err := store.Save(ctx, RerankerUpdate{BaseURL: "https://rr.example.test", ModelID: "m", APIKey: ptr(secret)}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewRerankerStore(ctx, conn, t.TempDir()); err == nil || !strings.Contains(err.Error(), "reranker settings") {
		t.Fatalf("missing key file must fail store init, got %v", err)
	}
	for name, badURL := range map[string]string{
		"backslash":       `http://rr.example.test\v1`,
		"malformed host":  "http://bad..host/v1",
		"link-local ipv4": "http://169.254.169.254/v1",
		"link-local ipv6": "http://[fe80::1]/v1",
	} {
		if _, err := store.Save(ctx, RerankerUpdate{Enabled: true, BaseURL: badURL, ModelID: "m"}); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: err = %v, want ErrInvalidInput", name, err)
		}
	}
	for _, allowed := range []string{"http://localhost:8081/v1", "http://192.168.1.30:8081/v1"} {
		if _, err := store.Save(ctx, RerankerUpdate{Enabled: true, BaseURL: allowed, ModelID: "m"}); err != nil {
			t.Errorf("expected %s to be accepted, got %v", allowed, err)
		}
	}
}

func TestRerankerStoreDecryptMismatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	store, err := NewRerankerStore(ctx, conn, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Save(ctx, RerankerUpdate{Enabled: true, BaseURL: "https://rr.example.test/v1", ModelID: "qwen3-reranker", APIKey: ptr("sk-rerank-old")}); err != nil {
		t.Fatal(err)
	}

	otherDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(otherDir, RerankerKeyFileName), bytes.Repeat([]byte{9}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	foreign, err := NewRerankerStore(ctx, conn, otherDir)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := foreign.Get(ctx); err != nil || !st.APIKeySet {
		t.Fatalf("get with mismatched key = %+v, %v", st, err)
	}
	if _, err := foreign.Config(ctx); !errors.Is(err, ErrRerankerDecrypt) {
		t.Fatalf("config with mismatched key err = %v, want ErrRerankerDecrypt", err)
	}

	const newSecret = "sk-rerank-new"
	if _, err := foreign.Save(ctx, RerankerUpdate{Enabled: true, BaseURL: "https://rr.example.test/v1", ModelID: "qwen3-reranker", APIKey: ptr(newSecret)}); err != nil {
		t.Fatal(err)
	}
	if cfg, err := foreign.Config(ctx); err != nil || cfg.apiKey != newSecret {
		t.Fatalf("config after key replacement = %q, %v", cfg.apiKey, err)
	}
}
