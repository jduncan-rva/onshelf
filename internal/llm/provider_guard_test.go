package llm

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/db"
)

func TestDisableProviders(t *testing.T) {
	t.Parallel()
	_, conn, _ := newTestStore(t)
	ctx := t.Context()
	if err := DisableProviders(ctx, conn); err != nil {
		t.Fatalf("empty tables: %v", err)
	}
	for _, q := range []string{
		`INSERT INTO household_llm_settings (id, enabled, base_url, model_id, encrypted_api_key, updated_at) VALUES (1, 1, 'https://a.example', 'm1', x'0102', 5)`,
		`INSERT INTO household_embedding_settings (id, enabled, base_url, model_id, encrypted_api_key, updated_at) VALUES (1, 1, 'https://b.example', 'm2', x'0304', 6)`,
		`INSERT INTO household_reranker_settings (id, enabled, base_url, model_id, encrypted_api_key, updated_at) VALUES (1, 1, 'https://c.example', 'm3', x'0506', 7)`,
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := DisableProviders(ctx, conn); err != nil {
		t.Fatal(err)
	}
	for table, want := range map[string]string{
		"household_llm_settings":       "https://a.example|m1|2",
		"household_embedding_settings": "https://b.example|m2|2",
		"household_reranker_settings":  "https://c.example|m3|2",
	} {
		var enabled int
		var got string
		if err := conn.QueryRowContext(ctx, `SELECT enabled, base_url||'|'||model_id||'|'||length(encrypted_api_key) FROM `+table).Scan(&enabled, &got); err != nil {
			t.Fatal(err)
		}
		if enabled != 0 || got != want {
			t.Fatalf("%s: enabled=%d row=%q", table, enabled, got)
		}
	}
}

func TestDisableProvidersCleanWhileWriterActive(t *testing.T) {
	t.Parallel()
	_, conn, dir := newTestStore(t)
	writer, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err := writer.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := writer.ExecContext(context.Background(), `ROLLBACK`); err != nil {
			t.Error(err)
		}
	}()
	if err := DisableProviders(ctx, conn); err != nil {
		t.Fatalf("clean providers with SQLite write lock held: %v", err)
	}
}

func TestStoreConfigProviderAuthority(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	llmStore, conn, _ := newTestStore(t)
	embStore, err := NewFamilyEmbeddingStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	rerankStore, err := NewFamilyRerankerStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := llmStore.Save(ctx, Update{
		Enabled: true, BaseURL: "https://llm.example/v1", ModelID: "chat-1", APIKey: ptr("sk-llm"),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := embStore.Save(ctx, EmbeddingUpdate{
		Enabled: true, BaseURL: "https://emb.example/v1", ModelID: "emb-1", APIKey: ptr("sk-emb"),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := rerankStore.Save(ctx, RerankerUpdate{
		Enabled: true, BaseURL: "https://rerank.example/v1", ModelID: "rerank-1", APIKey: ptr("sk-rerank"),
	}); err != nil {
		t.Fatal(err)
	}

	sentinel := errors.New("authority check failed")
	cases := []struct {
		name      string
		setAuth   func(func(context.Context) (bool, error))
		readCfg   func() (enabled bool, apiKey string, err error)
		readSaved func() (bool, error)
		wantKey   string
	}{
		{
			name:    "llm",
			setAuth: llmStore.SetProviderAuthority,
			readCfg: func() (bool, string, error) {
				cfg, err := llmStore.Config(ctx)
				return cfg.Enabled, cfg.apiKey, err
			},
			readSaved: func() (bool, error) {
				st, err := llmStore.Get(ctx)
				return st.Enabled, err
			},
			wantKey: "sk-llm",
		},
		{
			name:    "embedding",
			setAuth: embStore.SetProviderAuthority,
			readCfg: func() (bool, string, error) {
				cfg, err := embStore.Config(ctx)
				return cfg.Enabled, cfg.apiKey, err
			},
			readSaved: func() (bool, error) {
				st, err := embStore.Get(ctx)
				return st.Enabled, err
			},
			wantKey: "sk-emb",
		},
		{
			name:    "reranker",
			setAuth: rerankStore.SetProviderAuthority,
			readCfg: func() (bool, string, error) {
				cfg, err := rerankStore.Config(ctx)
				return cfg.Enabled, cfg.apiKey, err
			},
			readSaved: func() (bool, error) {
				st, err := rerankStore.Get(ctx)
				return st.Enabled, err
			},
			wantKey: "sk-rerank",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			enabled, key, err := tc.readCfg()
			if err != nil || !enabled || key != tc.wantKey {
				t.Fatalf("nil authority: enabled=%v key=%q err=%v", enabled, key, err)
			}

			tc.setAuth(func(context.Context) (bool, error) { return true, nil })
			enabled, key, err = tc.readCfg()
			if err != nil || !enabled || key != tc.wantKey {
				t.Fatalf("allowed authority: enabled=%v key=%q err=%v", enabled, key, err)
			}

			tc.setAuth(func(context.Context) (bool, error) { return false, nil })
			enabled, key, err = tc.readCfg()
			if err != nil || enabled || key != "" {
				t.Fatalf("denied authority: enabled=%v key=%q err=%v, want enabled=false key=\"\" err=nil", enabled, key, err)
			}
			stored, err := tc.readSaved()
			if err != nil || !stored {
				t.Fatalf("stored row should remain enabled=true for read-time guard test: stored=%v err=%v", stored, err)
			}

			tc.setAuth(func(context.Context) (bool, error) { return false, sentinel })
			if _, _, err := tc.readCfg(); !errors.Is(err, sentinel) {
				t.Fatalf("error authority: got %v, want %v", err, sentinel)
			}
		})
	}
}
