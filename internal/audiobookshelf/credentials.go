package audiobookshelf

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jduncan-rva/onshelf/internal/secretkey"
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
	ServerURL string
	Token     string
}

// CredentialStore manages encrypted-at-rest per-user Audiobookshelf tokens.
type CredentialStore struct {
	db  *sql.DB
	box *secretkey.Box
	now func() time.Time
}

// NewCredentialStore derives the Audiobookshelf token key from the master key.
// Stored tokens are only decrypted on use, so tokens sealed under a different
// key fail per user with ErrDecrypt until the user saves a new token.
func NewCredentialStore(conn *sql.DB, masterKey *secretkey.MasterKey) (*CredentialStore, error) {
	return NewFamilyCredentialStore(conn, FixtureFamilyID, masterKey)
}

// FixtureFamilyID is the stable family namespace used by NewCredentialStore for
// isolated single-database fixtures. The serve path passes real family IDs.
const FixtureFamilyID = "00000000000000000000000000000001"

// NewFamilyCredentialStore derives the Audiobookshelf token key for one family.
func NewFamilyCredentialStore(conn *sql.DB, familyID string, masterKey *secretkey.MasterKey) (*CredentialStore, error) {
	if conn == nil {
		return nil, fmt.Errorf("audiobookshelf credential store: nil database")
	}
	box, err := masterKey.FamilyBox(familyID, secretkey.PurposeAudiobookshelf)
	if err != nil {
		return nil, fmt.Errorf("audiobookshelf credentials: %w", err)
	}
	return &CredentialStore{
		db:  conn,
		box: box,
		now: time.Now,
	}, nil
}

func (s *CredentialStore) encryptToken(userID, token string) ([]byte, error) {
	if userID == "" {
		return nil, newSafeError(ErrInvalidInput, "user ID is required")
	}
	if token == "" {
		return nil, newSafeError(ErrInvalidInput, "audiobookshelf token is required")
	}
	return s.box.Seal([]byte(token), []byte(userID))
}

func (s *CredentialStore) decryptToken(userID string, blob []byte) (string, error) {
	if userID == "" {
		return "", ErrDecrypt
	}
	plain, err := s.box.Open(blob, []byte(userID))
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
	var blob []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT server_url, encrypted_token
		FROM audiobookshelf_connections
		WHERE user_id = ?
	`, userID).Scan(&c.ServerURL, &blob)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotLinked
	}
	if err != nil {
		return nil, fmt.Errorf("load audiobookshelf credentials: %w", err)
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
