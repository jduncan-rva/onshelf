package openwarnings

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jduncan-rva/onshelf/internal/db"
)

type controlStateStore struct {
	control *db.Control
}

var _ StateStore = (*controlStateStore)(nil)

// NewControlStateStore returns a StateStore backed by the serve-wide control registry.
func NewControlStateStore(control *db.Control) (StateStore, error) {
	if control == nil {
		return nil, errors.New("openwarnings: control registry is required")
	}
	return &controlStateStore{control: control}, nil
}

func (s *controlStateStore) Load(ctx context.Context) (State, error) {
	r, err := s.control.OpenWarnings(ctx)
	if err != nil {
		return State{}, err
	}
	return State{
		Enabled:         r.Enabled,
		ActiveDir:       r.ActiveDir,
		Version:         r.InstalledVersion,
		SchemaVersion:   r.SchemaVersion,
		TaxonomyVersion: r.TaxonomyVersion,
		GeneratedAt:     r.GeneratedAt,
		ContributeURL:   r.ContributeURL,
		SQLiteSHA:       r.SQLiteSHA256,
		TaxonomySHA:     r.TaxonomySHA256,
		NoticeSHA:       r.NoticeSHA256,
		CountsJSON:      r.CountsJSON,
		LastError:       r.LastError,
		LastCheckedAt:   r.LastCheckedAt,
		LastSyncedAt:    r.LastSyncedAt,
	}, nil
}

func (s *controlStateStore) SetEnabled(ctx context.Context, enabled bool) error {
	return s.control.SetOpenWarningsEnabled(ctx, enabled)
}

func (s *controlStateStore) RecordChecked(ctx context.Context, lastError string) error {
	return s.control.RecordOpenWarningsChecked(ctx, lastError)
}

func (s *controlStateStore) RecordInstalled(ctx context.Context, m *Manifest, dir string) error {
	if m == nil {
		return errors.New("openwarnings: manifest is required")
	}
	counts, err := json.Marshal(m.Counts)
	if err != nil {
		return err
	}
	gz, _ := m.artifact(artifactSQLiteGz)
	tax, _ := m.artifact(artifactTaxonomy)
	notice, _ := m.artifact(artifactNotice)
	return s.control.RecordOpenWarningsInstalled(ctx, db.ControlOpenWarnings{
		ActiveDir:        dir,
		InstalledVersion: m.Version,
		SchemaVersion:    m.SchemaVersion,
		TaxonomyVersion:  m.TaxonomyVersion,
		GeneratedAt:      m.GeneratedAt,
		ContributeURL:    m.ContributeURL,
		SQLiteSHA256:     gz.SHA256,
		TaxonomySHA256:   tax.SHA256,
		NoticeSHA256:     notice.SHA256,
		CountsJSON:       string(counts),
	})
}

func (s *controlStateStore) ClearInstalled(ctx context.Context, expectedDir, lastError string) error {
	return s.control.ClearOpenWarningsInstalled(ctx, expectedDir, lastError)
}
