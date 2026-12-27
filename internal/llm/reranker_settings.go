package llm

import (
	"database/sql"
	"errors"

	"github.com/jduncan-rva/onshelf/internal/secretkey"
)

// ErrRerankerDecrypt reports a stored reranker API key that no longer decrypts.
var ErrRerankerDecrypt = errors.New("stored reranker api key could not be decrypted; save a new key")

var rerankerSpec = providerSpec{
	label:      "reranker",
	table:      "household_reranker_settings",
	purpose:    secretkey.PurposeReranker,
	aad:        []byte("onshelf:household_reranker_settings:api_key"),
	decryptErr: ErrRerankerDecrypt,
}

type (
	// RerankerSettings, RerankerUpdate and RerankerConfig are the reranker provider's views.
	RerankerSettings = ProviderSettings
	RerankerUpdate   = ProviderUpdate
	RerankerConfig   = ProviderConfig
	// RerankerStore persists household reranker settings with the API key encrypted at rest.
	RerankerStore = ProviderStore
)

// NewRerankerStore derives the reranker API key encryption key from the master key.
func NewRerankerStore(conn *sql.DB, masterKey *secretkey.MasterKey) (*RerankerStore, error) {
	return NewFamilyRerankerStore(conn, FixtureFamilyID, masterKey)
}

// NewFamilyRerankerStore derives the reranker API key encryption key for one family.
func NewFamilyRerankerStore(conn *sql.DB, familyID string, masterKey *secretkey.MasterKey) (*RerankerStore, error) {
	return newProviderStore(conn, familyID, masterKey, rerankerSpec)
}
