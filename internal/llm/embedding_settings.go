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

// ProviderSettings is the redacted household provider configuration (embedding
// or reranker); it exposes only whether an API key is set.
type ProviderSettings struct {
	Enabled   bool   `json:"enabled"`
	BaseURL   string `json:"base_url"`
	ModelID   string `json:"model_id"`
	APIKeySet bool   `json:"api_key_set"`
}

// ProviderUpdate replaces the settings. APIKey nil keeps the stored key, ""
// clears it, and any other value replaces it.
type ProviderUpdate struct {
	Enabled bool
	BaseURL string
	ModelID string
	APIKey  *string
}

// ProviderConfig is the decrypted configuration for a provider client. The API
// key is unexported so it cannot be marshaled into responses or exports.
type ProviderConfig struct {
	Enabled bool
	BaseURL string
	ModelID string
	apiKey  string
}

type (
	// EmbeddingSettings, EmbeddingUpdate and EmbeddingConfig are the embedding provider's views.
	EmbeddingSettings = ProviderSettings
	EmbeddingUpdate   = ProviderUpdate
	EmbeddingConfig   = ProviderConfig
	// EmbeddingStore persists household embedding settings with the API key encrypted at rest.
	EmbeddingStore = ProviderStore
)

// providerSpec names one provider's storage slot: table, key file, AAD and label.
type providerSpec struct {
	label      string // "embedding" or "reranker", used in errors
	table      string
	keyFile    string
	aad        []byte
	decryptErr error
}

var embeddingSpec = providerSpec{
	label:      "embedding",
	table:      "household_embedding_settings",
	keyFile:    EmbeddingKeyFileName,
	aad:        embeddingAPIKeyAAD,
	decryptErr: ErrEmbeddingDecrypt,
}

// ProviderStore persists one household provider's settings with the API key encrypted at rest.
type ProviderStore struct {
	spec providerSpec
	db   *sql.DB
	box  *secretkey.Box
	now  func() time.Time
}

// NewEmbeddingStore loads or creates <dataDir>/embeddings.key. It fails
// explicitly when an encrypted API key is stored but the key file is missing or corrupt.
func NewEmbeddingStore(ctx context.Context, conn *sql.DB, dataDir string) (*EmbeddingStore, error) {
	return newProviderStore(ctx, conn, dataDir, embeddingSpec)
}

func newProviderStore(ctx context.Context, conn *sql.DB, dataDir string, spec providerSpec) (*ProviderStore, error) {
	if conn == nil {
		return nil, fmt.Errorf("%s settings store: nil database", spec.label)
	}
	if strings.TrimSpace(dataDir) == "" {
		return nil, fmt.Errorf("%s settings store: data directory is required", spec.label)
	}
	var stored int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(1) FROM `+spec.table+` WHERE encrypted_api_key IS NOT NULL`).Scan(&stored); err != nil {
		return nil, fmt.Errorf("count stored %s api keys: %w", spec.label, err)
	}
	box, err := secretkey.Load(filepath.Join(dataDir, spec.keyFile), stored > 0)
	if err != nil {
		return nil, fmt.Errorf("%s settings: %w", spec.label, err)
	}
	return &ProviderStore{spec: spec, db: conn, box: box, now: time.Now}, nil
}

func (s *ProviderStore) read(ctx context.Context) (ProviderSettings, []byte, error) {
	var st ProviderSettings
	var blob []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT enabled, base_url, model_id, encrypted_api_key
		FROM `+s.spec.table+` WHERE id = 1`).Scan(&st.Enabled, &st.BaseURL, &st.ModelID, &blob)
	if errors.Is(err, sql.ErrNoRows) {
		return ProviderSettings{}, nil, nil
	}
	if err != nil {
		return ProviderSettings{}, nil, fmt.Errorf("read %s settings: %w", s.spec.label, err)
	}
	st.APIKeySet = blob != nil
	return st, blob, nil
}

// Get returns the redacted settings (defaults when never saved).
func (s *ProviderStore) Get(ctx context.Context) (ProviderSettings, error) {
	st, _, err := s.read(ctx)
	return st, err
}

// Config returns the decrypted configuration for building a provider client.
func (s *ProviderStore) Config(ctx context.Context) (ProviderConfig, error) {
	st, blob, err := s.read(ctx)
	if err != nil {
		return ProviderConfig{}, err
	}
	cfg := ProviderConfig{Enabled: st.Enabled, BaseURL: st.BaseURL, ModelID: st.ModelID}
	if blob != nil {
		plain, err := s.box.Open(blob, s.spec.aad)
		if err != nil || len(plain) == 0 {
			return ProviderConfig{}, s.spec.decryptErr
		}
		cfg.apiKey = string(plain)
	}
	return cfg, nil
}

// Save validates and replaces the settings, keeping, replacing, or clearing the API key.
func (s *ProviderStore) Save(ctx context.Context, in ProviderUpdate) (ProviderSettings, error) {
	baseURL, err := normalizeBaseURL(in.BaseURL)
	if err != nil {
		return ProviderSettings{}, err
	}
	modelID := strings.TrimSpace(in.ModelID)
	if len(modelID) > maxModelIDLen || strings.IndexFunc(modelID, unicode.IsControl) >= 0 {
		return ProviderSettings{}, invalid("model_id must be at most %d printable characters", maxModelIDLen)
	}
	if in.Enabled && (baseURL == "" || modelID == "") {
		return ProviderSettings{}, invalid("base_url and model_id are required when enabled")
	}
	keyClause := "encrypted_api_key = encrypted_api_key"
	var insertBlob any // nil binds SQL NULL (no key)
	if in.APIKey != nil {
		blob, err := sealAPIKey(s.box, *in.APIKey, s.spec.aad)
		if err != nil {
			return ProviderSettings{}, err
		}
		keyClause = "encrypted_api_key = excluded.encrypted_api_key"
		if blob != nil {
			insertBlob = blob
		}
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO `+s.spec.table+` (id, enabled, base_url, model_id, encrypted_api_key, updated_at)
		VALUES (1, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			enabled = excluded.enabled,
			base_url = excluded.base_url,
			model_id = excluded.model_id,
			`+keyClause+`,
			updated_at = excluded.updated_at
	`, in.Enabled, baseURL, modelID, insertBlob, s.now().UTC().UnixMilli()); err != nil {
		return ProviderSettings{}, fmt.Errorf("save %s settings: %w", s.spec.label, err)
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
