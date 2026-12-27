package llm

import (
	"testing"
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
