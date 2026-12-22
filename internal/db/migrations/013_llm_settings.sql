-- Household-wide OpenAI-compatible LLM settings (single row, admin-managed).
-- encrypted_api_key is AES-256-GCM (nonce || ciphertext) under <data_dir>/llm.key.
CREATE TABLE household_llm_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    enabled INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
    base_url TEXT NOT NULL DEFAULT '',
    model_id TEXT NOT NULL DEFAULT '',
    suppress_reasoning INTEGER NOT NULL DEFAULT 0 CHECK (suppress_reasoning IN (0, 1)),
    encrypted_api_key BLOB,
    updated_at INTEGER NOT NULL
);
