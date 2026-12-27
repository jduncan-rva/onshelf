package auth

import (
	"database/sql"
	"encoding/base64"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/tenant"
)

const (
	sessionPrefix      = "f."
	sessionSecretBytes = 32
	apiKeySecretBytes  = 24
)

// NewFamilyStore binds native sessions and API keys to a canonical family ID.
func NewFamilyStore(conn *sql.DB, familyID string) (*Store, error) {
	if !tenant.ValidFamilyID(familyID) {
		return nil, tenant.ErrInvalidFamily
	}
	s := NewStore(conn)
	s.familyID = familyID
	return s, nil
}

// SessionFamilyID extracts the routing ID from a well-formed native session.
// The token still needs to be authenticated against the family store.
func SessionFamilyID(raw string) (string, bool) {
	return tokenFamilyID(raw, sessionPrefix, ".", sessionSecretBytes)
}

// APIKeyFamilyID extracts the routing ID from a well-formed native API key.
// The token still needs to be authenticated against the family store.
func APIKeyFamilyID(raw string) (string, bool) {
	return tokenFamilyID(raw, apiKeyPrefix, "_", apiKeySecretBytes)
}

func tokenFamilyID(raw, prefix, separator string, secretBytes int) (string, bool) {
	rest, ok := strings.CutPrefix(raw, prefix)
	if !ok {
		return "", false
	}
	id, secret, ok := strings.Cut(rest, separator)
	encoding := base64.RawURLEncoding
	if !ok || !tenant.ValidFamilyID(id) || len(secret) != encoding.EncodedLen(secretBytes) {
		return "", false
	}
	decoded, err := encoding.DecodeString(secret)
	if err != nil || encoding.EncodeToString(decoded) != secret {
		return "", false
	}
	return id, true
}

func (s *Store) acceptsSession(raw string) bool {
	if s.familyID == "" {
		return raw != ""
	}
	id, ok := SessionFamilyID(raw)
	return ok && id == s.familyID
}

func (s *Store) acceptsAPIKey(raw string) bool {
	if s.familyID == "" {
		return strings.HasPrefix(raw, apiKeyPrefix)
	}
	id, ok := APIKeyFamilyID(raw)
	return ok && id == s.familyID
}
