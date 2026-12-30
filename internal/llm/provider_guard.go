package llm

import (
	"context"
	"database/sql"
	"fmt"
)

// DisableProviders turns off the household LLM, embedding and reranker
// providers while keeping URL, model and key ciphertext. Families without an
// instance admin must not run stored provider endpoints.
func DisableProviders(ctx context.Context, conn *sql.DB) error {
	for _, table := range []string{"household_llm_settings", "household_embedding_settings", "household_reranker_settings"} {
		// Even an UPDATE that matches no rows needs SQLite's write lock.
		var enabled bool
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM `+table+` WHERE enabled != 0)`).Scan(&enabled); err != nil {
			return fmt.Errorf("check enabled %s: %w", table, err)
		}
		if !enabled {
			continue
		}
		if _, err := conn.ExecContext(ctx, `UPDATE `+table+` SET enabled = 0 WHERE enabled != 0`); err != nil {
			return fmt.Errorf("disable %s: %w", table, err)
		}
	}
	return nil
}
