// Package llm stores the household OpenAI-compatible LLM settings and provides
// a bounded chat-completions client for structured JSON output.
package llm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jduncan-rva/onshelf/internal/secretkey"
)

// KeyFileName is the AES-256 key file (in the data dir) protecting the stored API key.
const KeyFileName = "llm.key"

const (
	maxBaseURLLen = 2048
	maxModelIDLen = 200
	maxAPIKeyLen  = 4096
)

// apiKeyAAD binds the ciphertext to its single storage slot.
var apiKeyAAD = []byte("onshelf:household_llm_settings:api_key")

var (
	ErrInvalidInput = errors.New("invalid llm settings")
	ErrDecrypt      = errors.New("stored llm api key could not be decrypted; save a new key")
)

// Settings is the redacted household LLM configuration returned by the API.
// It deliberately exposes only whether an API key is set.
type Settings struct {
	Enabled           bool   `json:"enabled"`
	BaseURL           string `json:"base_url"`
	ModelID           string `json:"model_id"`
	SuppressReasoning bool   `json:"suppress_reasoning"`
	APIKeySet         bool   `json:"api_key_set"`
}

// Update replaces the settings. APIKey nil keeps the stored key, "" clears it,
// and any other value replaces it.
type Update struct {
	Enabled           bool
	BaseURL           string
	ModelID           string
	SuppressReasoning bool
	APIKey            *string
}

// Config is the decrypted configuration used to build a Client. The API key is
// unexported so it cannot be marshaled into responses or exports.
type Config struct {
	Enabled           bool
	BaseURL           string
	ModelID           string
	SuppressReasoning bool
	apiKey            string
}

// Store persists household LLM settings with the API key encrypted at rest.
type Store struct {
	db  *sql.DB
	box *secretkey.Box
	now func() time.Time
}

// NewStore loads or creates <dataDir>/llm.key. It fails explicitly when an
// encrypted API key is stored but the key file is missing or corrupt.
func NewStore(ctx context.Context, conn *sql.DB, dataDir string) (*Store, error) {
	if conn == nil {
		return nil, fmt.Errorf("llm settings store: nil database")
	}
	if strings.TrimSpace(dataDir) == "" {
		return nil, fmt.Errorf("llm settings store: data directory is required")
	}
	var stored int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(1) FROM household_llm_settings WHERE encrypted_api_key IS NOT NULL`).Scan(&stored); err != nil {
		return nil, fmt.Errorf("count stored llm api keys: %w", err)
	}
	box, err := secretkey.Load(filepath.Join(dataDir, KeyFileName), stored > 0)
	if err != nil {
		return nil, fmt.Errorf("llm settings: %w", err)
	}
	return &Store{db: conn, box: box, now: time.Now}, nil
}

func (s *Store) read(ctx context.Context) (Settings, []byte, error) {
	var st Settings
	var blob []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT enabled, base_url, model_id, suppress_reasoning, encrypted_api_key
		FROM household_llm_settings WHERE id = 1
	`).Scan(&st.Enabled, &st.BaseURL, &st.ModelID, &st.SuppressReasoning, &blob)
	if errors.Is(err, sql.ErrNoRows) {
		return Settings{}, nil, nil
	}
	if err != nil {
		return Settings{}, nil, fmt.Errorf("read llm settings: %w", err)
	}
	st.APIKeySet = blob != nil
	return st, blob, nil
}

// Get returns the redacted settings (defaults when never saved).
func (s *Store) Get(ctx context.Context) (Settings, error) {
	st, _, err := s.read(ctx)
	return st, err
}

// Config returns the decrypted configuration for building a Client.
func (s *Store) Config(ctx context.Context) (Config, error) {
	st, blob, err := s.read(ctx)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{Enabled: st.Enabled, BaseURL: st.BaseURL, ModelID: st.ModelID, SuppressReasoning: st.SuppressReasoning}
	if blob != nil {
		plain, err := s.box.Open(blob, apiKeyAAD)
		if err != nil || len(plain) == 0 {
			return Config{}, ErrDecrypt
		}
		cfg.apiKey = string(plain)
	}
	return cfg, nil
}

// Save validates and replaces the settings, keeping, replacing, or clearing the API key.
func (s *Store) Save(ctx context.Context, in Update) (Settings, error) {
	baseURL, err := normalizeBaseURL(in.BaseURL)
	if err != nil {
		return Settings{}, err
	}
	modelID := strings.TrimSpace(in.ModelID)
	if len(modelID) > maxModelIDLen || strings.IndexFunc(modelID, unicode.IsControl) >= 0 {
		return Settings{}, invalid("model_id must be at most %d printable characters", maxModelIDLen)
	}
	if in.Enabled && (baseURL == "" || modelID == "") {
		return Settings{}, invalid("base_url and model_id are required when enabled")
	}
	keyClause := "encrypted_api_key = encrypted_api_key"
	var insertBlob any // nil binds SQL NULL (no key)
	if in.APIKey != nil {
		blob, err := sealAPIKey(s.box, *in.APIKey, apiKeyAAD)
		if err != nil {
			return Settings{}, err
		}
		keyClause = "encrypted_api_key = excluded.encrypted_api_key"
		if blob != nil {
			insertBlob = blob
		}
	}
	now := s.now().UTC().UnixMilli()
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO household_llm_settings (id, enabled, base_url, model_id, suppress_reasoning, encrypted_api_key, updated_at)
		VALUES (1, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			enabled = excluded.enabled,
			base_url = excluded.base_url,
			model_id = excluded.model_id,
			suppress_reasoning = excluded.suppress_reasoning,
			`+keyClause+`,
			updated_at = excluded.updated_at
	`, in.Enabled, baseURL, modelID, in.SuppressReasoning, insertBlob, now); err != nil {
		return Settings{}, fmt.Errorf("save llm settings: %w", err)
	}
	return s.Get(ctx)
}

func normalizeBaseURL(raw string) (string, error) {
	v := strings.TrimRight(strings.TrimSpace(raw), "/")
	if v == "" {
		return "", nil
	}
	if strings.Contains(v, "\\") {
		return "", invalid("base_url must not contain backslashes")
	}
	u, err := url.Parse(v)
	if err != nil || len(v) > maxBaseURLLen || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(v, "?") || strings.HasSuffix(v, "#") {
		return "", invalid("base_url must be an absolute http(s) URL without credentials, query, or fragment")
	}
	if err := validateProviderHostPort(u); err != nil {
		return "", err
	}
	return v, nil
}

func validateProviderHostPort(u *url.URL) error {
	host := u.Hostname()
	if host == "" {
		return invalid("base_url must include a valid host")
	}
	if strings.HasSuffix(u.Host, ":") {
		return invalid("base_url has an invalid port")
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return invalid("base_url has an invalid port")
		}
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if isBlockedProviderAddr(addr) {
			return invalid("base_url must not use a link-local address")
		}
		return nil
	}
	if strings.HasPrefix(u.Host, "[") || !isValidHostname(host) {
		return invalid("base_url must include a valid host")
	}
	return nil
}

func isValidHostname(host string) bool {
	h := strings.TrimSuffix(host, ".")
	if h == "" || len(h) > 253 {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if !isValidDNSLabel(label) {
			return false
		}
	}
	return true
}

func isValidDNSLabel(label string) bool {
	if len(label) == 0 || len(label) > 63 {
		return false
	}
	for i := 0; i < len(label); i++ {
		c := label[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		if c == '-' && i > 0 && i < len(label)-1 {
			continue
		}
		return false
	}
	return true
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalidInput}, args...)...)
}
