-- Household-wide cross-encoder reranker provider (single row, admin-managed),
-- separate from the chat LLM and embedding settings. encrypted_api_key is
-- AES-256-GCM (nonce || ciphertext) under <data_dir>/reranker.key with its own AAD.
CREATE TABLE household_reranker_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    enabled INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
    base_url TEXT NOT NULL DEFAULT '',
    model_id TEXT NOT NULL DEFAULT '',
    encrypted_api_key BLOB,
    updated_at INTEGER NOT NULL
);
