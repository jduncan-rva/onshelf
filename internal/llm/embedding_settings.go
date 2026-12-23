package llm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/jduncan-rva/onshelf/internal/secretkey"
)

// EmbeddingKeyFileName is the AES-256 key file (in the data dir) protecting the
// stored embedding API key, separate from the chat LLM key.
const EmbeddingKeyFileName = "embeddings.key"

// embeddingAPIKeyAAD binds the ciphertext to its single storage slot.
var embeddingAPIKeyAAD = []byte("onshelf:household_embedding_settings:api_key")

// ErrEmbeddingDecrypt reports a stored embedding API key that no longer decrypts.
var ErrEmbeddingDecrypt = errors.New("stored embedding api key could not be decrypted; save a new key")

// EmbeddingSettings is the redacted household embedding provider configuration;
// it exposes only whether an API key is set.
type EmbeddingSettings struct {
	Enabled   bool   `json:"enabled"`
	BaseURL   string `json:"base_url"`
	ModelID   string `json:"model_id"`
	APIKeySet bool   `json:"api_key_set"`
}

// EmbeddingUpdate replaces the settings. APIKey nil keeps the stored key, ""
// clears it, and any other value replaces it.
type EmbeddingUpdate struct {
	Enabled bool
	BaseURL string
	ModelID string
	APIKey  *string
}

// EmbeddingConfig is the decrypted configuration for an EmbeddingClient. The API
// key is unexported so it cannot be marshaled into responses or exports.
type EmbeddingConfig struct {
	Enabled bool
	BaseURL string
	ModelID string
	apiKey  string
}

// EmbeddingStore persists household embedding settings with the API key encrypted at rest.
type EmbeddingStore struct {
	db  *sql.DB
	box *secretkey.Box
	now func() time.Time
}

// NewEmbeddingStore loads or creates <dataDir>/embeddings.key. It fails
// explicitly when an encrypted API key is stored but the key file is missing or corrupt.
func NewEmbeddingStore(ctx context.Context, conn *sql.DB, dataDir string) (*EmbeddingStore, error) {
	if conn == nil {
		return nil, fmt.Errorf("embedding settings store: nil database")
	}
	if strings.TrimSpace(dataDir) == "" {
		return nil, fmt.Errorf("embedding settings store: data directory is required")
	}
	var stored int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(1) FROM household_embedding_settings WHERE encrypted_api_key IS NOT NULL`).Scan(&stored); err != nil {
		return nil, fmt.Errorf("count stored embedding api keys: %w", err)
	}
	box, err := secretkey.Load(filepath.Join(dataDir, EmbeddingKeyFileName), stored > 0)
	if err != nil {
		return nil, fmt.Errorf("embedding settings: %w", err)
	}
	return &EmbeddingStore{db: conn, box: box, now: time.Now}, nil
}

func (s *EmbeddingStore) read(ctx context.Context) (EmbeddingSettings, []byte, error) {
	var st EmbeddingSettings
	var blob []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT enabled, base_url, model_id, encrypted_api_key
		FROM household_embedding_settings WHERE id = 1
	`).Scan(&st.Enabled, &st.BaseURL, &st.ModelID, &blob)
	if errors.Is(err, sql.ErrNoRows) {
		return EmbeddingSettings{}, nil, nil
	}
	if err != nil {
		return EmbeddingSettings{}, nil, fmt.Errorf("read embedding settings: %w", err)
	}
	st.APIKeySet = blob != nil
	return st, blob, nil
}

// Get returns the redacted settings (defaults when never saved).
func (s *EmbeddingStore) Get(ctx context.Context) (EmbeddingSettings, error) {
	st, _, err := s.read(ctx)
	return st, err
}

// Config returns the decrypted configuration for building an EmbeddingClient.
func (s *EmbeddingStore) Config(ctx context.Context) (EmbeddingConfig, error) {
	st, blob, err := s.read(ctx)
	if err != nil {
		return EmbeddingConfig{}, err
	}
	cfg := EmbeddingConfig{Enabled: st.Enabled, BaseURL: st.BaseURL, ModelID: st.ModelID}
	if blob != nil {
		plain, err := s.box.Open(blob, embeddingAPIKeyAAD)
		if err != nil || len(plain) == 0 {
			return EmbeddingConfig{}, ErrEmbeddingDecrypt
		}
		cfg.apiKey = string(plain)
	}
	return cfg, nil
}

// Save validates and replaces the settings, keeping, replacing, or clearing the API key.
func (s *EmbeddingStore) Save(ctx context.Context, in EmbeddingUpdate) (EmbeddingSettings, error) {
	baseURL, err := normalizeBaseURL(in.BaseURL)
	if err != nil {
		return EmbeddingSettings{}, err
	}
	modelID := strings.TrimSpace(in.ModelID)
	if len(modelID) > maxModelIDLen || strings.IndexFunc(modelID, unicode.IsControl) >= 0 {
		return EmbeddingSettings{}, invalid("model_id must be at most %d printable characters", maxModelIDLen)
	}
	if in.Enabled && (baseURL == "" || modelID == "") {
		return EmbeddingSettings{}, invalid("base_url and model_id are required when enabled")
	}
	keyClause := "encrypted_api_key = encrypted_api_key"
	var insertBlob any // nil binds SQL NULL (no key)
	if in.APIKey != nil {
		blob, err := sealAPIKey(s.box, *in.APIKey, embeddingAPIKeyAAD)
		if err != nil {
			return EmbeddingSettings{}, err
		}
		keyClause = "encrypted_api_key = excluded.encrypted_api_key"
		if blob != nil {
			insertBlob = blob
		}
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO household_embedding_settings (id, enabled, base_url, model_id, encrypted_api_key, updated_at)
		VALUES (1, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			enabled = excluded.enabled,
			base_url = excluded.base_url,
			model_id = excluded.model_id,
			`+keyClause+`,
			updated_at = excluded.updated_at
	`, in.Enabled, baseURL, modelID, insertBlob, s.now().UTC().UnixMilli()); err != nil {
		return EmbeddingSettings{}, fmt.Errorf("save embedding settings: %w", err)
	}
	return s.Get(ctx)
}

// sealAPIKey returns nil for a cleared key and the ciphertext otherwise.
func sealAPIKey(box *secretkey.Box, raw string, aad []byte) ([]byte, error) {
	key := strings.TrimSpace(raw)
	if key == "" {
		return nil, nil
	}
	if len(key) > maxAPIKeyLen || strings.IndexFunc(key, unicode.IsSpace) >= 0 || strings.IndexFunc(key, unicode.IsControl) >= 0 {
		return nil, invalid("api_key must be at most %d characters without whitespace", maxAPIKeyLen)
	}
	return box.Seal([]byte(key), aad)
}
