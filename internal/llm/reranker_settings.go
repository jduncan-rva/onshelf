package llm

import (
	"context"
	"database/sql"
	"errors"
)

// RerankerKeyFileName is the AES-256 key file (in the data dir) protecting the
// stored reranker API key, separate from the chat and embedding keys.
const RerankerKeyFileName = "reranker.key"

// ErrRerankerDecrypt reports a stored reranker API key that no longer decrypts.
var ErrRerankerDecrypt = errors.New("stored reranker api key could not be decrypted; save a new key")

var rerankerSpec = providerSpec{
	label:      "reranker",
	table:      "household_reranker_settings",
	keyFile:    RerankerKeyFileName,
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

// NewRerankerStore loads or creates <dataDir>/reranker.key. It fails explicitly
// when an encrypted API key is stored but the key file is missing or corrupt.
func NewRerankerStore(ctx context.Context, conn *sql.DB, dataDir string) (*RerankerStore, error) {
	return newProviderStore(ctx, conn, dataDir, rerankerSpec)
}
