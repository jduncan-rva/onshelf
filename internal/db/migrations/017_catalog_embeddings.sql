-- Household-wide OpenAI-compatible embedding provider (single row, admin-managed),
-- separate from the chat LLM settings. encrypted_api_key is AES-256-GCM
-- (nonce || ciphertext) under <data_dir>/embeddings.key with its own AAD.
CREATE TABLE household_embedding_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    enabled INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
    base_url TEXT NOT NULL DEFAULT '',
    model_id TEXT NOT NULL DEFAULT '',
    encrypted_api_key BLOB,
    updated_at INTEGER NOT NULL
);

-- One catalog-only embedding per work. vector is little-endian float32,
-- L2-normalized, dims entries long; it is NULL while the latest attempt for
-- (model_id, content_hash) failed. content_hash is SHA-256 of the embedded
-- catalog text, so unchanged works are skipped and changed text or a new model
-- re-embeds. attempts/next_at mirror the tag indexer's bounded retry backoff.
CREATE TABLE work_embeddings (
    work_id TEXT PRIMARY KEY REFERENCES works(id) ON DELETE CASCADE,
    model_id TEXT NOT NULL,
    content_hash TEXT NOT NULL,
    dims INTEGER NOT NULL DEFAULT 0,
    vector BLOB,
    error TEXT NOT NULL DEFAULT '',
    attempts INTEGER NOT NULL DEFAULT 0,
    next_at INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL,
    CHECK ((vector IS NULL AND dims = 0) OR (vector IS NOT NULL AND dims > 0 AND length(vector) = dims * 4))
);
CREATE INDEX idx_work_embeddings_model ON work_embeddings(model_id) WHERE vector IS NOT NULL;
