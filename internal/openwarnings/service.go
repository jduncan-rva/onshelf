// Package openwarnings syncs, verifies and serves the household's local read-only copy of the
// OpenWarnings release dataset and its canonical taxonomy.
package openwarnings

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jduncan-rva/onshelf/internal/openwarnings/taxonomy"
	_ "modernc.org/sqlite"
)

// DefaultBaseURL is the public OpenWarnings latest-release download location.
const DefaultBaseURL = "https://github.com/jduncan-rva/openwarnings/releases/latest/download/"

const (
	checkInterval = 7 * 24 * time.Hour
	retryInterval = 24 * time.Hour
	pollInterval  = time.Hour
	syncTimeout   = 15 * time.Minute
	dbTimeout     = 5 * time.Second
)

// requiredTables must exist in every installed OpenWarnings SQLite dataset.
var requiredTables = []string{"meta", "domains", "taxonomy", "works", "work_identifiers", "work_warnings", "work_assertions"}

var (
	// ErrEnrichmentDisabled reports that ONSHELF_DISABLE_ENRICHMENT=1 forbids outbound sync.
	ErrEnrichmentDisabled = errors.New("OpenWarnings sync is disabled by server configuration")
	// ErrSyncFailed wraps every failed check or install; the prior dataset stays active.
	ErrSyncFailed = errors.New("OpenWarnings sync failed")
	// ErrNotInstalled reports that no verified dataset is loaded.
	ErrNotInstalled = errors.New("OpenWarnings dataset is not installed")
	errClosed       = errors.New("OpenWarnings service is closed")
)

// Config configures the OpenWarnings service.
type Config struct {
	DB      *sql.DB
	DataDir string
	// BaseURL overrides DefaultBaseURL (ONSHELF_OPENWARNINGS_BASE_URL) for self-hosted mirrors.
	BaseURL string
	// ContributeURL overrides the manifest's contribute_url (ONSHELF_OPENWARNINGS_CONTRIBUTE_URL).
	ContributeURL string
	// ContributeToken is an optional Bearer token pinned strictly to an explicit ContributeURL
	// (ONSHELF_OPENWARNINGS_CONTRIBUTE_TOKEN). It is never logged, returned, or sent to a
	// manifest-discovered contribute_url.
	ContributeToken string
	// Disabled (ONSHELF_DISABLE_ENRICHMENT=1) suppresses every outbound request.
	Disabled bool
	// HTTPClient, when set, supplies the transport (tests); redirect and scheme policy still apply.
	HTTPClient *http.Client
}

// Status is the household dataset status shown in Settings -> Data.
type Status struct {
	Enabled             bool   `json:"enabled"`
	EnrichmentDisabled  bool   `json:"enrichment_disabled"`
	Installed           bool   `json:"installed"`
	Version             string `json:"version"`
	SchemaVersion       string `json:"schema_version"`
	TaxonomyVersion     string `json:"taxonomy_version"`
	TaxonomySource      string `json:"taxonomy_source"`
	GeneratedAt         string `json:"generated_at"`
	ContributeURL       string `json:"contribute_url,omitempty"`
	CustomContributeURL bool   `json:"custom_contribute_url"`
	Counts              Counts `json:"counts"`
	LastCheckedAt       string `json:"last_checked_at"`
	LastSyncedAt        string `json:"last_synced_at"`
	LastError           string `json:"last_error"`
	Syncing             bool   `json:"syncing"`
	Notice              string `json:"notice"`
	CustomBaseURL       bool   `json:"custom_base_url"`
}

// dataset is one verified, opened release directory.
type dataset struct {
	dir    string
	db     *sql.DB
	tax    *taxonomy.Taxonomy
	notice string
}

type syncCall struct {
	done chan struct{}
	err  error
}

// Service owns the active dataset, the sync state row and the weekly background check.
type Service struct {
	db         *sql.DB
	releases   string
	fetch      *fetcher
	disabled   bool
	custom     bool
	contribute contributeConfig

	mu     sync.RWMutex
	active *dataset

	syncMu   sync.Mutex
	inflight *syncCall
	closed   bool

	wake      chan struct{}
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	startOnce sync.Once
	stopOnce  sync.Once
}

// NewService validates the configuration and loads any installed dataset read-only. It makes no
// network calls; a dataset that fails to load is logged, cleared and replaced by the embedded taxonomy.
func NewService(ctx context.Context, cfg Config) (*Service, error) {
	if cfg.DB == nil || cfg.DataDir == "" {
		return nil, errors.New("openwarnings: DB and DataDir are required")
	}
	custom := cfg.BaseURL != "" && cfg.BaseURL != DefaultBaseURL
	raw := DefaultBaseURL
	if custom {
		raw = cfg.BaseURL
	}
	base, err := parseBaseURL(raw, custom)
	if err != nil {
		return nil, fmt.Errorf("openwarnings: %w", err)
	}
	var override http.RoundTripper
	if cfg.HTTPClient != nil {
		override = cfg.HTTPClient.Transport
		if override == nil {
			override = http.DefaultTransport
		}
	}
	contribute, err := newContributeConfig(cfg.ContributeURL, cfg.ContributeToken, override)
	if err != nil {
		return nil, err
	}
	releases := filepath.Join(cfg.DataDir, "openwarnings", "releases")
	if err := os.MkdirAll(releases, 0o700); err != nil {
		return nil, fmt.Errorf("openwarnings: create releases dir: %w", err)
	}
	svcCtx, cancel := context.WithCancel(context.Background())
	s := &Service{
		db: cfg.DB, releases: releases, disabled: cfg.Disabled, custom: custom, contribute: contribute,
		fetch: &fetcher{base: base, client: newHTTPClient(base, custom, override)},
		wake:  make(chan struct{}, 1), ctx: svcCtx, cancel: cancel,
	}
	if err := s.loadInstalled(ctx); err != nil {
		cancel()
		return nil, err
	}
	return s, nil
}

func (s *Service) loadInstalled(ctx context.Context) error {
	r, err := s.loadRow(ctx)
	if err != nil {
		return err
	}
	if r.activeDir == "" {
		return nil
	}
	ds, err := s.openRelease(r.activeDir, r.version, r.taxonomyVersion)
	if err != nil {
		log.Printf("openwarnings: installed dataset %s unusable, using embedded taxonomy: %v", r.activeDir, err)
		return s.clearInstalled(ctx, "installed dataset failed to load: "+err.Error())
	}
	s.active = ds
	return nil
}

// Start launches the quiet weekly background check; it is a no-op when enrichment is disabled.
func (s *Service) Start() {
	if s.disabled {
		return
	}
	s.startOnce.Do(func() {
		s.wg.Add(1)
		go s.loop()
	})
}

// Stop cancels background work and waits for any in-flight sync to exit.
func (s *Service) Stop() {
	s.stopOnce.Do(func() {
		s.syncMu.Lock()
		s.closed = true
		s.syncMu.Unlock()
		s.cancel()
	})
	s.wg.Wait()
}

// Close stops background work and closes the active read-only dataset.
func (s *Service) Close() error {
	s.Stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil {
		return nil
	}
	err := s.active.db.Close()
	s.active = nil
	return err
}

func (s *Service) loop() {
	defer s.wg.Done()
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		s.maybeSync()
		select {
		case <-s.ctx.Done():
			return
		case <-s.wake:
		case <-ticker.C:
		}
	}
}

// maybeSync runs a background check when sync is enabled and the last check is stale.
func (s *Service) maybeSync() {
	ctx, cancel := context.WithTimeout(s.ctx, dbTimeout)
	r, err := s.loadRow(ctx)
	cancel()
	if err != nil {
		log.Printf("openwarnings: load sync state: %v", err)
		return
	}
	wait := checkInterval
	if r.lastError != "" {
		wait = retryInterval
	}
	if !r.enabled || (r.lastCheckedAt > 0 && time.Since(time.UnixMilli(r.lastCheckedAt)) < wait) {
		return
	}
	<-s.startSync().done
}

// SyncNow checks for and installs a newer release, deduplicating concurrent callers. It runs even
// when periodic sync is paused (explicit admin refresh) but never when enrichment is disabled.
func (s *Service) SyncNow(ctx context.Context) error {
	if s.disabled {
		return ErrEnrichmentDisabled
	}
	call := s.startSync()
	select {
	case <-call.done:
		return call.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) startSync() *syncCall {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	if s.inflight != nil {
		return s.inflight
	}
	call := &syncCall{done: make(chan struct{})}
	if s.closed {
		call.err = errClosed
		close(call.done)
		return call
	}
	s.inflight = call
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		call.err = s.runSync()
		s.syncMu.Lock()
		s.inflight = nil
		s.syncMu.Unlock()
		close(call.done)
	}()
	return call
}

func (s *Service) runSync() error {
	ctx, cancel := context.WithTimeout(s.ctx, syncTimeout)
	defer cancel()
	err := s.sync(ctx)
	if err == nil {
		return nil
	}
	msg := err.Error()
	log.Printf("openwarnings: sync failed: %s", msg)
	if rerr := s.recordChecked(msg); rerr != nil {
		log.Printf("openwarnings: record sync failure: %v", rerr)
	}
	return fmt.Errorf("%w: %s", ErrSyncFailed, msg)
}

func (s *Service) sync(ctx context.Context) error {
	raw, err := s.fetch.fetchManifest(ctx)
	if err != nil {
		return err
	}
	m, err := parseManifest(raw)
	if err != nil {
		return err
	}
	r, err := s.loadRow(ctx)
	if err != nil {
		return err
	}
	if s.isCurrent(r, m) {
		return s.recordChecked("")
	}
	ds, err := s.install(ctx, m, raw)
	if err != nil {
		return err
	}
	if err := s.recordInstalled(ctx, m, ds.dir); err != nil {
		return errors.Join(err, ds.db.Close(), os.RemoveAll(filepath.Join(s.releases, ds.dir)))
	}
	s.swap(ds)
	return nil
}

func (s *Service) isCurrent(r row, m *Manifest) bool {
	s.mu.RLock()
	loaded := s.active != nil && s.active.dir == r.activeDir
	s.mu.RUnlock()
	gz, _ := m.artifact(artifactSQLiteGz)
	tax, _ := m.artifact(artifactTaxonomy)
	notice, _ := m.artifact(artifactNotice)
	return loaded && r.version == m.Version && r.sqliteSHA == gz.SHA256 &&
		r.taxonomySHA == tax.SHA256 && r.noticeSHA == notice.SHA256
}

// install downloads and verifies every artifact into a staging directory, then renames it into
// place. The active dataset is untouched until swap, so any failure leaves it intact.
func (s *Service) install(ctx context.Context, m *Manifest, manifestRaw []byte) (*dataset, error) {
	stage, err := os.MkdirTemp(s.releases, ".staging-")
	if err != nil {
		return nil, fmt.Errorf("create staging dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(stage) }()
	for _, name := range []string{artifactManifest, artifactTaxonomy, artifactNotice, artifactSQLiteGz} {
		if name == artifactManifest {
			err = os.WriteFile(filepath.Join(stage, name), manifestRaw, 0o600)
		} else {
			a, _ := m.artifact(name)
			err = s.fetch.download(ctx, a, filepath.Join(stage, name))
		}
		if err != nil {
			return nil, err
		}
	}
	var want *Artifact
	if a, ok := m.artifact(artifactSQLite); ok {
		want = &a
	}
	gz := filepath.Join(stage, artifactSQLiteGz)
	if err := decompress(gz, filepath.Join(stage, artifactSQLite), want); err != nil {
		return nil, err
	}
	if err := os.Remove(gz); err != nil {
		return nil, err
	}
	probe, err := loadDataset(stage, m.Version, m.TaxonomyVersion)
	if err != nil {
		return nil, err
	}
	if err := probe.db.Close(); err != nil {
		return nil, err
	}
	return s.promote(stage, releaseName(m), m)
}

// releaseName combines the version with a digest of every artifact checksum.
func releaseName(m *Manifest) string {
	h := sha256.New()
	for _, name := range []string{artifactSQLiteGz, artifactTaxonomy, artifactNotice} {
		a, _ := m.artifact(name)
		_, _ = io.WriteString(h, a.SHA256)
	}
	return m.Version + "-" + hex.EncodeToString(h.Sum(nil))[:releaseHashPrefix]
}

func (s *Service) promote(stage, name string, m *Manifest) (*dataset, error) {
	s.mu.RLock()
	activeDir := ""
	if s.active != nil {
		activeDir = s.active.dir
	}
	s.mu.RUnlock()
	if name == activeDir {
		return nil, fmt.Errorf("release %s is already active", name)
	}
	final := filepath.Join(s.releases, name)
	if err := os.RemoveAll(final); err != nil {
		return nil, err
	}
	if err := os.Rename(stage, final); err != nil {
		return nil, fmt.Errorf("activate release: %w", err)
	}
	ds, err := s.openRelease(name, m.Version, m.TaxonomyVersion)
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(final))
	}
	return ds, nil
}

// swap atomically replaces the active dataset and removes every other release directory.
func (s *Service) swap(ds *dataset) {
	s.mu.Lock()
	old := s.active
	s.active = ds
	s.mu.Unlock()
	if old != nil {
		if err := old.db.Close(); err != nil {
			log.Printf("openwarnings: close previous dataset: %v", err)
		}
	}
	entries, err := os.ReadDir(s.releases)
	if err != nil {
		log.Printf("openwarnings: list releases: %v", err)
		return
	}
	for _, e := range entries {
		if e.Name() == ds.dir || strings.HasPrefix(e.Name(), ".staging-") {
			continue
		}
		if err := os.RemoveAll(filepath.Join(s.releases, e.Name())); err != nil {
			log.Printf("openwarnings: remove old release %s: %v", e.Name(), err)
		}
	}
}

func (s *Service) openRelease(name, version, taxonomyVersion string) (*dataset, error) {
	if name != filepath.Base(name) || name == "." || name == ".." || strings.HasPrefix(name, ".") {
		return nil, fmt.Errorf("invalid release directory %q", name)
	}
	ds, err := loadDataset(filepath.Join(s.releases, name), version, taxonomyVersion)
	if err != nil {
		return nil, err
	}
	ds.dir = name
	return ds, nil
}

// loadDataset parses taxonomy.json and NOTICE.md and opens the SQLite database strictly read-only,
// verifying the required tables and that meta.version matches the manifest.
func loadDataset(dir, version, taxonomyVersion string) (*dataset, error) {
	taxRaw, err := readCapped(filepath.Join(dir, artifactTaxonomy), maxTaxonomyBytes)
	if err != nil {
		return nil, err
	}
	tax, err := taxonomy.Parse(taxRaw)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", artifactTaxonomy, err)
	}
	if tax.Version != taxonomyVersion {
		return nil, fmt.Errorf("%s version %q does not match manifest %q", artifactTaxonomy, tax.Version, taxonomyVersion)
	}
	notice, err := readCapped(filepath.Join(dir, artifactNotice), maxNoticeBytes)
	if err != nil {
		return nil, err
	}
	conn, err := openReadOnly(filepath.Join(dir, artifactSQLite), version)
	if err != nil {
		return nil, err
	}
	return &dataset{db: conn, tax: tax, notice: string(notice)}, nil
}

func readCapped(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", filepath.Base(path), limit)
	}
	return data, nil
}

var sqlitePathEscaper = strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23")

func openReadOnly(path, version string) (*sql.DB, error) {
	dsn := "file:" + sqlitePathEscaper.Replace(filepath.ToSlash(path)) + "?mode=ro&_pragma=query_only(ON)"
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", artifactSQLite, err)
	}
	if err := verifyDataset(conn, version); err != nil {
		return nil, errors.Join(fmt.Errorf("verify %s: %w", artifactSQLite, err), conn.Close())
	}
	return conn, nil
}

func verifyDataset(conn *sql.DB, version string) error {
	ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
	defer cancel()
	for _, table := range requiredTables {
		var n int
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&n); err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("missing table %s", table)
		}
	}
	var got string
	if err := conn.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'version'`).Scan(&got); err != nil {
		return fmt.Errorf("read meta version: %w", err)
	}
	if got != version {
		return fmt.Errorf("meta version %q does not match manifest %q", got, version)
	}
	return nil
}

// Taxonomy returns the installed dataset's canonical taxonomy, or the embedded snapshot.
func (s *Service) Taxonomy() *taxonomy.Taxonomy {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.active != nil {
		return s.active.tax
	}
	return taxonomy.Embedded()
}

// WithReadDB runs fn against the active read-only dataset; the dataset cannot be swapped out
// while fn runs. It returns ErrNotInstalled when no dataset is loaded.
func (s *Service) WithReadDB(ctx context.Context, fn func(*sql.DB) error) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.active == nil {
		return ErrNotInstalled
	}
	return fn(s.active.db)
}

// SetEnabled toggles the periodic background check; enabling wakes the worker.
func (s *Service) SetEnabled(ctx context.Context, enabled bool) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE household_openwarnings_settings SET enabled = ?, updated_at = ? WHERE id = 1`,
		boolInt(enabled), time.Now().UnixMilli()); err != nil {
		return fmt.Errorf("update OpenWarnings settings: %w", err)
	}
	if enabled {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
	return nil
}

// Status reports the persisted sync state merged with the in-memory active dataset.
func (s *Service) Status(ctx context.Context) (Status, error) {
	r, err := s.loadRow(ctx)
	if err != nil {
		return Status{}, err
	}
	s.syncMu.Lock()
	syncing := s.inflight != nil
	s.syncMu.Unlock()
	st := Status{
		Enabled: r.enabled, EnrichmentDisabled: s.disabled, Syncing: syncing, CustomBaseURL: s.custom,
		Version: r.version, SchemaVersion: r.schemaVersion, GeneratedAt: r.generatedAt,
		LastCheckedAt: formatMillis(r.lastCheckedAt), LastSyncedAt: formatMillis(r.lastSyncedAt), LastError: r.lastError,
		TaxonomySource: "embedded",
	}
	st.ContributeURL, st.CustomContributeURL = s.contribute.status(r.contributeURL)
	if err := json.Unmarshal([]byte(r.countsJSON), &st.Counts); err != nil {
		return Status{}, fmt.Errorf("decode OpenWarnings counts: %w", err)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	st.TaxonomyVersion = taxonomy.Embedded().Version
	if s.active != nil {
		st.Installed, st.TaxonomySource, st.TaxonomyVersion, st.Notice = true, "dataset", s.active.tax.Version, s.active.notice
	}
	return st, nil
}

func formatMillis(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// row mirrors household_openwarnings_settings.
type row struct {
	enabled                                                       bool
	activeDir, version, schemaVersion, taxonomyVersion            string
	generatedAt, contributeURL, sqliteSHA, taxonomySHA, noticeSHA string
	countsJSON, lastError                                         string
	lastCheckedAt, lastSyncedAt                                   int64
}

func (s *Service) loadRow(ctx context.Context) (row, error) {
	var r row
	err := s.db.QueryRowContext(ctx, `SELECT enabled, active_dir, installed_version, schema_version, taxonomy_version,
 generated_at, contribute_url, sqlite_sha256, taxonomy_sha256, notice_sha256, counts_json, last_error, last_checked_at, last_synced_at
 FROM household_openwarnings_settings WHERE id = 1`).Scan(&r.enabled, &r.activeDir, &r.version, &r.schemaVersion, &r.taxonomyVersion,
		&r.generatedAt, &r.contributeURL, &r.sqliteSHA, &r.taxonomySHA, &r.noticeSHA, &r.countsJSON, &r.lastError, &r.lastCheckedAt, &r.lastSyncedAt)
	if err != nil {
		return row{}, fmt.Errorf("load OpenWarnings settings: %w", err)
	}
	return r, nil
}

// recordChecked stamps last_checked_at and stores lastError ("" on success). It uses its own
// timeout so failures are recorded even after the sync context was cancelled.
func (s *Service) recordChecked(lastError string) error {
	ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
	defer cancel()
	now := time.Now().UnixMilli()
	_, err := s.db.ExecContext(ctx, `UPDATE household_openwarnings_settings SET last_checked_at = ?, last_error = ?, updated_at = ? WHERE id = 1`,
		now, lastError, now)
	return err
}

func (s *Service) recordInstalled(ctx context.Context, m *Manifest, dir string) error {
	counts, err := json.Marshal(m.Counts)
	if err != nil {
		return err
	}
	gz, _ := m.artifact(artifactSQLiteGz)
	tax, _ := m.artifact(artifactTaxonomy)
	notice, _ := m.artifact(artifactNotice)
	now := time.Now().UnixMilli()
	_, err = s.db.ExecContext(ctx, `UPDATE household_openwarnings_settings SET active_dir = ?, installed_version = ?, schema_version = ?,
 taxonomy_version = ?, generated_at = ?, contribute_url = ?, sqlite_sha256 = ?, taxonomy_sha256 = ?, notice_sha256 = ?, counts_json = ?,
 last_checked_at = ?, last_synced_at = ?, last_error = '', updated_at = ? WHERE id = 1`,
		dir, m.Version, m.SchemaVersion, m.TaxonomyVersion, m.GeneratedAt, m.ContributeURL, gz.SHA256, tax.SHA256, notice.SHA256,
		string(counts), now, now, now)
	if err != nil {
		return fmt.Errorf("record installed release: %w", err)
	}
	return nil
}

func (s *Service) clearInstalled(ctx context.Context, lastError string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE household_openwarnings_settings SET active_dir = '', installed_version = '', schema_version = '',
 taxonomy_version = '', generated_at = '', contribute_url = '', sqlite_sha256 = '', taxonomy_sha256 = '', notice_sha256 = '',
 counts_json = '{}', last_error = ?, updated_at = ? WHERE id = 1`, lastError, time.Now().UnixMilli())
	if err != nil {
		return fmt.Errorf("clear OpenWarnings install: %w", err)
	}
	return nil
}
