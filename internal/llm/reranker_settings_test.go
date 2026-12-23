package llm

import (
	"context"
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
}
