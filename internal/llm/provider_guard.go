package llm

import (
	"context"
	"database/sql"
	"fmt"
)

// DisableProviders turns off the household LLM, embedding and reranker
// providers while keeping URL, model and key ciphertext. Families without an
// instance admin must not run stored provider endpoints.
func DisableProviders(ctx context.Context, conn execer) error {
	for _, table := range []string{"household_llm_settings", "household_embedding_settings", "household_reranker_settings"} {
		if _, err := conn.ExecContext(ctx, `UPDATE `+table+` SET enabled = 0 WHERE enabled != 0`); err != nil {
			return fmt.Errorf("disable %s: %w", table, err)
		}
	}
	return nil
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}
