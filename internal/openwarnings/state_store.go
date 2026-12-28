package openwarnings

import "context"

// StateStore persists the household's OpenWarnings settings and release metadata.
type StateStore interface {
	Load(context.Context) (State, error)
	SetEnabled(context.Context, bool) error
	RecordChecked(context.Context, string) error
	RecordInstalled(context.Context, *Manifest, string) error
	ClearInstalled(ctx context.Context, expectedDir, lastError string) error
}

// State contains the persisted settings and installed release metadata.
type State struct {
	Enabled                                                       bool
	ActiveDir, Version, SchemaVersion, TaxonomyVersion            string
	GeneratedAt, ContributeURL, SQLiteSHA, TaxonomySHA, NoticeSHA string
	CountsJSON, LastError                                         string
	LastCheckedAt, LastSyncedAt                                   int64
}
