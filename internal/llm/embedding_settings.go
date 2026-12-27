package llm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jduncan-rva/onshelf/internal/secretkey"
)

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

// providerSpec names one provider's storage slot: table, key purpose, AAD and label.
type providerSpec struct {
	label      string // "embedding" or "reranker", used in errors
	table      string
	purpose    secretkey.Purpose
	aad        []byte
	decryptErr error
}

var embeddingSpec = providerSpec{
	label:      "embedding",
	table:      "household_embedding_settings",
	purpose:    secretkey.PurposeEmbedding,
	aad:        embeddingAPIKeyAAD,
	decryptErr: ErrEmbeddingDecrypt,
}

// ProviderStore persists one household provider's settings with the API key encrypted at rest.
type ProviderStore struct {
	spec        providerSpec
	db          *sql.DB
	box         *secretkey.Box
	now         func() time.Time
	authorityMu sync.RWMutex
	authority   func(context.Context) (bool, error)
}

// SetProviderAuthority installs an optional read-time authority check for
// Config. When set and returning false, Config returns a disabled zero
// ProviderConfig; any error from the check is returned directly.
func (s *ProviderStore) SetProviderAuthority(check func(context.Context) (bool, error)) {
	s.authorityMu.Lock()
	s.authority = check
	s.authorityMu.Unlock()
}

func (s *ProviderStore) checkAuthority(ctx context.Context) (bool, error) {
	s.authorityMu.RLock()
	check := s.authority
	s.authorityMu.RUnlock()
	if check == nil {
		return true, nil
	}
	return check(ctx)
}

// NewEmbeddingStore derives the embedding API key encryption key from the master key.
func NewEmbeddingStore(conn *sql.DB, masterKey *secretkey.MasterKey) (*EmbeddingStore, error) {
	return NewFamilyEmbeddingStore(conn, FixtureFamilyID, masterKey)
}

// NewFamilyEmbeddingStore derives the embedding API key encryption key for one family.
func NewFamilyEmbeddingStore(conn *sql.DB, familyID string, masterKey *secretkey.MasterKey) (*EmbeddingStore, error) {
	return newProviderStore(conn, familyID, masterKey, embeddingSpec)
}

func newProviderStore(conn *sql.DB, familyID string, masterKey *secretkey.MasterKey, spec providerSpec) (*ProviderStore, error) {
	if conn == nil {
		return nil, fmt.Errorf("%s settings store: nil database", spec.label)
	}
	box, err := masterKey.FamilyBox(familyID, spec.purpose)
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
	allowed, err := s.checkAuthority(ctx)
	if err != nil {
		return ProviderConfig{}, err
	}
	if !allowed {
		return ProviderConfig{}, nil
	}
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
