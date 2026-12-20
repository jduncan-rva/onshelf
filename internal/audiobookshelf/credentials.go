package audiobookshelf

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	KeyFileName = "audiobookshelf.key"
	keySize     = 32
)

var (
	ErrNotLinked     = errors.New("audiobookshelf account is not linked")
	ErrInvalidInput  = errors.New("invalid audiobookshelf input")
	ErrDisallowedURL = errors.New("audiobookshelf server URL is not allowed")
	ErrUnavailable   = errors.New("audiobookshelf connector is disabled")
	ErrBusy          = errors.New("audiobookshelf sync already in progress")
	ErrDecrypt       = errors.New("stored audiobookshelf credentials could not be decrypted")
)

// SafeError wraps a sentinel error category with a redacted client-safe message.
type SafeError struct {
	Kind    error
	Message string
}

func (e *SafeError) Error() string { return e.Message }
func (e *SafeError) Unwrap() error { return e.Kind }

func newSafeError(kind error, msg string) error {
	return &SafeError{Kind: kind, Message: msg}
}

// Status is the redacted per-user connector state returned by the REST API.
// It deliberately omits any token or ciphertext fields.
type Status struct {
	Linked            bool     `json:"linked"`
	ServerURL         string   `json:"server_url"`
	AllowedServerURLs []string `json:"allowed_server_urls"`
	LastSyncAt        *string  `json:"last_sync_at"`
	LastError         string   `json:"last_error"`
}

type credentials struct {
	UserID     string
	ServerURL  string
	Token      string
	LastSyncAt *string
	LastError  string
}

// CredentialStore manages encrypted-at-rest per-user Audiobookshelf tokens.
type CredentialStore struct {
	db  *sql.DB
	gcm cipher.AEAD
	now func() time.Time
}

// NewCredentialStore loads or initializes the 32-byte AES-256-GCM key in dataDir.
// It fails explicitly if saved credentials exist when the key file is missing or corrupt.
func NewCredentialStore(ctx context.Context, conn *sql.DB, dataDir string) (*CredentialStore, error) {
	if conn == nil {
		return nil, fmt.Errorf("audiobookshelf credential store: nil database")
	}
	if strings.TrimSpace(dataDir) == "" {
		return nil, fmt.Errorf("audiobookshelf credential store: data directory is required")
	}
	var savedCount int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(1) FROM audiobookshelf_connections`).Scan(&savedCount); err != nil {
		return nil, fmt.Errorf("count audiobookshelf connections: %w", err)
	}
	keyPath := filepath.Join(dataDir, KeyFileName)
	key, err := loadOrCreateKey(keyPath, savedCount > 0)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("init aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("init aes-gcm: %w", err)
	}
	return &CredentialStore{
		db:  conn,
		gcm: gcm,
		now: time.Now,
	}, nil
}

func loadOrCreateKey(keyPath string, hasSavedRows bool) ([]byte, error) {
	info, err := os.Stat(keyPath)
	if err == nil {
		return readExistingKey(keyPath, info)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("stat audiobookshelf key file: %w", err)
	}
	if hasSavedRows {
		return nil, fmt.Errorf("audiobookshelf key file %s is missing while saved credentials exist; restore the key file or delete orphaned credentials", KeyFileName)
	}
	return createNewKeyFile(keyPath)
}

func readExistingKey(keyPath string, info os.FileInfo) ([]byte, error) {
	if info.IsDir() {
		return nil, fmt.Errorf("corrupt audiobookshelf key file: path is a directory")
	}
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("read audiobookshelf key file: %w", err)
	}
	if len(raw) != keySize {
		return nil, fmt.Errorf("corrupt audiobookshelf key file: expected %d bytes, got %d", keySize, len(raw))
	}
	return raw, nil
}

// keyWriter fills the temp key file; it is a seam so tests can inject write/sync failures.
type keyWriter func(f *os.File, key []byte) error

func createNewKeyFile(keyPath string) ([]byte, error) {
	return createNewKeyFileWith(keyPath, writeAndSyncKey)
}

// createNewKeyFileWith writes the key to a temp file beside keyPath and publishes it with
// os.Link, which fails if keyPath already exists. A failed attempt never leaves a partial keyPath.
func createNewKeyFileWith(keyPath string, write keyWriter) ([]byte, error) {
	dir := filepath.Dir(keyPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create audiobookshelf key dir: %w", err)
	}
	key := make([]byte, keySize)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate audiobookshelf key: %w", err)
	}
	tmp, err := os.CreateTemp(dir, KeyFileName+".tmp-*")
	if err != nil {
		return nil, fmt.Errorf("create audiobookshelf key temp file: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := write(tmp, key); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("close audiobookshelf key temp file: %w", err)
	}
	if err := os.Link(tmpPath, keyPath); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("audiobookshelf key file %s was created concurrently: %w", KeyFileName, err)
		}
		return nil, fmt.Errorf("publish audiobookshelf key file: %w", err)
	}
	return key, nil
}

func writeAndSyncKey(f *os.File, key []byte) error {
	if err := f.Chmod(0o600); err != nil {
		return fmt.Errorf("chmod audiobookshelf key file: %w", err)
	}
	if _, err := f.Write(key); err != nil {
		return fmt.Errorf("write audiobookshelf key file: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync audiobookshelf key file: %w", err)
	}
	return nil
}

func (s *CredentialStore) encryptToken(userID, token string) ([]byte, error) {
	if userID == "" {
		return nil, newSafeError(ErrInvalidInput, "user ID is required")
	}
	if token == "" {
		return nil, newSafeError(ErrInvalidInput, "audiobookshelf token is required")
	}
	nonce := make([]byte, s.gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("generate aes-gcm nonce: %w", err)
	}
	return s.gcm.Seal(nonce, nonce, []byte(token), []byte(userID)), nil
}

func (s *CredentialStore) decryptToken(userID string, blob []byte) (string, error) {
	if userID == "" || len(blob) < s.gcm.NonceSize()+s.gcm.Overhead() {
		return "", ErrDecrypt
	}
	nonce := blob[:s.gcm.NonceSize()]
	ciphertext := blob[s.gcm.NonceSize():]
	plain, err := s.gcm.Open(nil, nonce, ciphertext, []byte(userID))
	if err != nil || len(plain) == 0 {
		return "", ErrDecrypt
	}
	return string(plain), nil
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

// GetStatus returns the redacted connector status for userID.
func (s *CredentialStore) GetStatus(ctx context.Context, userID string, allowedURLs []string) (Status, error) {
	st := Status{
		AllowedServerURLs: cloneStrings(allowedURLs),
	}
	var lastSync sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT server_url, last_sync_at, last_error
		FROM audiobookshelf_connections
		WHERE user_id = ?
	`, userID).Scan(&st.ServerURL, &lastSync, &st.LastError)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return Status{}, fmt.Errorf("query audiobookshelf status: %w", err)
	}
	st.Linked = true
	if lastSync.Valid && lastSync.String != "" {
		v := lastSync.String
		st.LastSyncAt = &v
	}
	return st, nil
}

// Save encrypts and persists credentials for userID. Sync status is reset when credentials change.
func (s *CredentialStore) Save(ctx context.Context, userID, canonicalServerURL, token string, allowedURLs []string) (Status, error) {
	var existingURL string
	var existingBlob []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT server_url, encrypted_token
		FROM audiobookshelf_connections
		WHERE user_id = ?
	`, userID).Scan(&existingURL, &existingBlob)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Status{}, fmt.Errorf("query existing audiobookshelf credentials: %w", err)
	}

	unchanged := false
	if err == nil {
		if existingToken, decErr := s.decryptToken(userID, existingBlob); decErr == nil {
			urlSame := existingURL == canonicalServerURL
			tokSame := subtle.ConstantTimeCompare([]byte(existingToken), []byte(token)) == 1
			unchanged = urlSame && tokSame
		}
	}

	blob, err := s.encryptToken(userID, token)
	if err != nil {
		return Status{}, err
	}
	now := s.now().UTC().UnixMilli()
	if unchanged {
		if _, err := s.db.ExecContext(ctx, `
			UPDATE audiobookshelf_connections
			SET encrypted_token = ?, updated_at = ?
			WHERE user_id = ?
		`, blob, now, userID); err != nil {
			return Status{}, fmt.Errorf("update audiobookshelf credentials: %w", err)
		}
		return s.GetStatus(ctx, userID, allowedURLs)
	}

	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO audiobookshelf_connections (user_id, server_url, encrypted_token, last_sync_at, last_error, created_at, updated_at)
		VALUES (?, ?, ?, NULL, '', ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET
			server_url = excluded.server_url,
			encrypted_token = excluded.encrypted_token,
			last_sync_at = NULL,
			last_error = '',
			updated_at = excluded.updated_at
	`, userID, canonicalServerURL, blob, now, now); err != nil {
		return Status{}, fmt.Errorf("save audiobookshelf credentials: %w", err)
	}
	return s.GetStatus(ctx, userID, allowedURLs)
}

func (s *CredentialStore) load(ctx context.Context, userID string) (*credentials, error) {
	var c credentials
	c.UserID = userID
	var blob []byte
	var lastSync sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT server_url, encrypted_token, last_sync_at, last_error
		FROM audiobookshelf_connections
		WHERE user_id = ?
	`, userID).Scan(&c.ServerURL, &blob, &lastSync, &c.LastError)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotLinked
	}
	if err != nil {
		return nil, fmt.Errorf("load audiobookshelf credentials: %w", err)
	}
	if lastSync.Valid && lastSync.String != "" {
		v := lastSync.String
		c.LastSyncAt = &v
	}
	tok, err := s.decryptToken(userID, blob)
	if err != nil {
		return nil, err
	}
	c.Token = tok
	return &c, nil
}

// Delete removes stored credentials for userID without touching imported works or read_runs.
func (s *CredentialStore) Delete(ctx context.Context, userID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM audiobookshelf_connections WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("delete audiobookshelf credentials: %w", err)
	}
	return nil
}

// RecordSyncSuccess updates last_sync_at (RFC3339 UTC) and clears last_error.
func (s *CredentialStore) RecordSyncSuccess(ctx context.Context, userID, syncedAtRFC3339 string) error {
	now := s.now().UTC().UnixMilli()
	if _, err := s.db.ExecContext(ctx, `
		UPDATE audiobookshelf_connections
		SET last_sync_at = ?, last_error = '', updated_at = ?
		WHERE user_id = ?
	`, syncedAtRFC3339, now, userID); err != nil {
		return fmt.Errorf("record audiobookshelf sync success: %w", err)
	}
	return nil
}

// RecordSyncError updates last_error with a sanitized message while retaining last_sync_at.
func (s *CredentialStore) RecordSyncError(ctx context.Context, userID, safeMessage string) error {
	now := s.now().UTC().UnixMilli()
	if _, err := s.db.ExecContext(ctx, `
		UPDATE audiobookshelf_connections
		SET last_error = ?, updated_at = ?
		WHERE user_id = ?
	`, safeMessage, now, userID); err != nil {
		return fmt.Errorf("record audiobookshelf sync error: %w", err)
	}
	return nil
}

// ListLinkedUserIDs collects all linked user IDs and closes SQL rows before returning.
func (s *CredentialStore) ListLinkedUserIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT user_id FROM audiobookshelf_connections ORDER BY user_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list audiobookshelf linked users: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan audiobookshelf linked user: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate audiobookshelf linked users: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close audiobookshelf linked users rows: %w", err)
	}
	return ids, nil
}
