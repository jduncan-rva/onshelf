package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jduncan-rva/onshelf/internal/api"
	"github.com/jduncan-rva/onshelf/internal/audiobookshelf"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/discover"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
	"github.com/jduncan-rva/onshelf/internal/metadata"
	"github.com/jduncan-rva/onshelf/internal/openwarnings"
	"github.com/jduncan-rva/onshelf/internal/secretkey"
	"github.com/jduncan-rva/onshelf/internal/tenant"
	"github.com/jduncan-rva/onshelf/internal/version"
)

func runServe() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := serve(ctx); err != nil {
		log.Fatal(err)
	}
}

func serve(ctx context.Context) (err error) {
	masterKey, err := loadMasterKey(os.Getenv)
	if err != nil {
		return fmt.Errorf("load master key: %w", err)
	}
	cfg, err := tenantServeConfig()
	if err != nil {
		return err
	}
	dataDir := envOr("ONSHELF_DATA_DIR", "./data")
	app, err := newTenantServe(ctx, dataDir, masterKey, cfg)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, app.Close()) }()

	srv := &http.Server{
		Addr:              resolveListenAddr(os.Getenv),
		Handler:           app,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		// Must exceed the 90s LLM client timeout; long routes extend it per request.
		WriteTimeout: 120 * time.Second,
		IdleTimeout:  120 * time.Second,
	}
	log.Printf("onshelf %s listening on %s (data: %s, enrichment: %v, sso: %v, sso access tokens: %v)", version.Version, srv.Addr, dataDir, !cfg.metadata.Disabled, cfg.router.SSO != nil, cfg.router.SSO.AccessTokensEnabled())
	return serveHTTP(ctx, srv)
}

func serveHTTP(ctx context.Context, srv *http.Server) error {
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe() }()
	select {
	case err := <-done:
		return fmt.Errorf("listen on %s: %w", srv.Addr, err)
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := srv.Shutdown(shutdownCtx)
		if err != nil {
			// Closing connections cancels request contexts. app.Close then waits
			// for handlers to unwind before closing any leased resources.
			err = errors.Join(err, srv.Close())
		}
		if listenErr := <-done; !errors.Is(listenErr, http.ErrServerClosed) {
			err = errors.Join(err, listenErr)
		}
		return err
	}
}

const (
	defaultFamilyMaxMembers   = 50
	defaultFamilyMaxWorks     = 100000
	defaultFamilyMaxCoverMiB  = 4096
	defaultTenantPoolCapacity = 8
)

type serveConfig struct {
	router         api.TenantRouterConfig
	familyMaxWorks int
	poolCapacity   int
	metadata       metadata.Config
	openWarnings   openwarnings.Config
	abs            audiobookshelf.Config
}

// familyCapFromEnv reads a per-family cap where 0 means unlimited. An empty
// value selects def; negative or non-integer values fail startup.
func familyCapFromEnv(getenv func(string) string, name string, def int64) (int64, error) {
	raw := strings.TrimSpace(getenv(name))
	if raw == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s must be a non-negative integer (0 = unlimited), got %q", name, raw)
	}
	return n, nil
}

// strictBoolFromEnv reads a boolean env where unset or "0" means false and "1"
// means true; any other value fails startup.
func strictBoolFromEnv(getenv func(string) string, name string) (bool, error) {
	raw := strings.TrimSpace(getenv(name))
	switch raw {
	case "", "0":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, fmt.Errorf("%s must be 0 or 1, got %q", name, raw)
	}
}

// poolCapacity returns the configured pool capacity, defaulting zero-valued
// direct struct literals to the default.
func poolCapacity(cfg serveConfig) int {
	if cfg.poolCapacity == 0 {
		return defaultTenantPoolCapacity
	}
	return cfg.poolCapacity
}

// poolCapacityFromEnv reads ONSHELF_TENANT_POOL_CAPACITY: a strictly positive
// integer, defaulting when blank.
func poolCapacityFromEnv(getenv func(string) string) (int, error) {
	const name = "ONSHELF_TENANT_POOL_CAPACITY"
	raw := strings.TrimSpace(getenv(name))
	if raw == "" {
		return defaultTenantPoolCapacity, nil
	}
	n, err := strconv.ParseInt(raw, 10, strconv.IntSize)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%s must be a positive integer, got %q", name, raw)
	}
	return int(n), nil
}

func tenantServeConfig() (serveConfig, error) {
	proxies, err := api.ParseTrustedProxies(os.Getenv("ONSHELF_TRUSTED_PROXIES"))
	if err != nil {
		return serveConfig{}, fmt.Errorf("configure ONSHELF_TRUSTED_PROXIES: %w", err)
	}
	sso, err := ssoProviderFromEnv(os.Getenv)
	if err != nil {
		return serveConfig{}, fmt.Errorf("configure sso: %w", err)
	}
	capacity, err := poolCapacityFromEnv(os.Getenv)
	if err != nil {
		return serveConfig{}, err
	}
	members, err := familyCapFromEnv(os.Getenv, "ONSHELF_FAMILY_MAX_MEMBERS", defaultFamilyMaxMembers)
	if err != nil {
		return serveConfig{}, err
	}
	works, err := familyCapFromEnv(os.Getenv, "ONSHELF_FAMILY_MAX_WORKS", defaultFamilyMaxWorks)
	if err != nil {
		return serveConfig{}, err
	}
	coverMiB, err := familyCapFromEnv(os.Getenv, "ONSHELF_FAMILY_MAX_COVER_MIB", defaultFamilyMaxCoverMiB)
	if err != nil {
		return serveConfig{}, err
	}
	if coverMiB > math.MaxInt64>>20 {
		return serveConfig{}, fmt.Errorf("ONSHELF_FAMILY_MAX_COVER_MIB is too large: %d", coverMiB)
	}
	allowInstanceAdminRoles, err := strictBoolFromEnv(os.Getenv, "ONSHELF_ALLOW_INSTANCE_ADMIN_ROLES")
	if err != nil {
		return serveConfig{}, err
	}
	secure := os.Getenv("ONSHELF_COOKIE_SECURE") == "1"
	if warning := cookieSecureWarning(secure, os.Getenv("ONSHELF_SSO_REDIRECT_URL")); warning != "" {
		log.Print(warning)
	}
	disabled := os.Getenv("ONSHELF_DISABLE_ENRICHMENT") == "1"
	return serveConfig{
		router: api.TenantRouterConfig{
			CookieSecure: secure, TrustedProxies: proxies, SSO: sso, ReleaseChecker: version.NewReleaseChecker(),
			MaxFamilyMembers:        int(members),
			AllowInstanceAdminRoles: allowInstanceAdminRoles,
		},
		familyMaxWorks: int(works),
		poolCapacity:   capacity,
		metadata: metadata.Config{
			GoogleBooksKey: os.Getenv("ONSHELF_GOOGLE_BOOKS_KEY"),
			HardcoverToken: os.Getenv("ONSHELF_HARDCOVER_TOKEN"),
			MaxCoverBytes:  coverMiB << 20,
			Disabled:       disabled,
		},
		openWarnings: openwarnings.Config{
			BaseURL:         os.Getenv("ONSHELF_OPENWARNINGS_BASE_URL"),
			ContributeURL:   os.Getenv("ONSHELF_OPENWARNINGS_CONTRIBUTE_URL"),
			ContributeToken: os.Getenv("ONSHELF_OPENWARNINGS_CONTRIBUTE_TOKEN"),
			Disabled:        disabled,
		},
		abs: audiobookshelf.Config{AllowedURLsEnv: os.Getenv("ONSHELF_AUDIOBOOKSHELF_URLS")},
	}, nil
}

type tenantServe struct {
	control     *db.Control
	pool        *tenant.Pool
	warnings    *openwarnings.Service
	coordinator *tenant.Coordinator
	router      *api.TenantRouter

	requests sync.RWMutex
	closed   bool
}

func newTenantServe(ctx context.Context, dataDir string, key *secretkey.MasterKey, cfg serveConfig) (_ *tenantServe, err error) {
	if _, err := audiobookshelf.ParseAllowedURLs(cfg.abs.AllowedURLsEnv); err != nil {
		return nil, fmt.Errorf("init audiobookshelf connector: %w", err)
	}
	app := &tenantServe{}
	defer func() {
		if err != nil {
			err = errors.Join(err, app.Close())
		}
	}()
	if app.control, err = db.OpenControl(filepath.Join(dataDir, "control.db")); err != nil {
		return nil, err
	}
	if app.pool, err = tenant.NewPool(dataDir, poolCapacity(cfg)); err != nil {
		return nil, err
	}
	if app.warnings, err = serveWarnings(ctx, app.control, dataDir, cfg.openWarnings); err != nil {
		return nil, fmt.Errorf("init openwarnings: %w", err)
	}

	families := &serveFamilies{capacity: poolCapacity(cfg), control: app.control, key: key, maxWorks: cfg.familyMaxWorks, metadata: cfg.metadata, abs: cfg.abs, warnings: app.warnings}
	app.pool.SetOnEvict(families.evict)
	app.coordinator, err = tenant.StartCoordinator(ctx, tenant.CoordinatorConfig{
		Pool: app.pool, Registry: app.control, Families: app.activeFamilies, Pass: families.runOnce,
		Workers: 1, Interval: 30 * time.Second, Logger: slog.Default(),
	})
	if err != nil {
		return nil, err
	}
	families.wake = app.coordinator.Wake

	cfg.router.Control, cfg.router.Pool = app.control, app.pool
	cfg.router.Resolver, cfg.router.OpenWarnings = metadata.NewResolver(cfg.metadata), app.warnings
	cfg.router.Family, cfg.router.Wake = families.requestConfig, app.coordinator.Wake
	if app.router, err = api.NewTenantRouter(cfg.router); err != nil {
		return nil, err
	}
	app.warnings.Start()
	return app, nil
}

func serveWarnings(ctx context.Context, control *db.Control, dataDir string, cfg openwarnings.Config) (*openwarnings.Service, error) {
	store, err := openwarnings.NewControlStateStore(control)
	if err != nil {
		return nil, err
	}
	cfg.StateStore, cfg.DataDir = store, dataDir
	return openwarnings.NewService(ctx, cfg)
}

func (a *tenantServe) activeFamilies(ctx context.Context) ([]string, error) {
	families, err := a.control.ListFamilies(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(families))
	for _, family := range families {
		if family.Status == "active" {
			ids = append(ids, family.ID)
		}
	}
	return ids, nil
}

func (a *tenantServe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.requests.RLock()
	defer a.requests.RUnlock()
	if a.closed {
		http.Error(w, "server shutting down", http.StatusServiceUnavailable)
		return
	}
	a.router.ServeHTTP(w, r)
}

func (a *tenantServe) Close() error {
	a.requests.Lock()
	defer a.requests.Unlock()
	if a.closed {
		return nil
	}
	a.closed = true
	if a.coordinator != nil {
		a.coordinator.Stop()
	}
	var err error
	if a.warnings != nil {
		err = errors.Join(err, a.warnings.Close())
	}
	if a.pool != nil {
		err = errors.Join(err, a.pool.Close())
	}
	if a.control != nil {
		err = errors.Join(err, a.control.Close())
	}
	return err
}

// Cache per-family dependencies for live pool handles to share ABS user locks
// across concurrent requests and the pass. Entries are dropped when the pool
// removes the handle (evict) and bounded by capacity (0 = unbounded). Callers
// must hold their own lease.
type serveFamilies struct {
	capacity int
	control  *db.Control
	key      *secretkey.MasterKey
	maxWorks int
	metadata metadata.Config
	abs      audiobookshelf.Config
	warnings *openwarnings.Service
	wake     func(string)

	mu      sync.Mutex
	entries map[string]serveFamilyEntry
}

type serveFamilyEntry struct {
	conn   *sql.DB
	family *serveFamily
}

// evict drops the cached family for a removed handle. It ignores a conn that
// no longer matches so a delayed callback cannot remove a reopened handle.
func (f *serveFamilies) evict(id string, conn *sql.DB) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e, ok := f.entries[id]; ok && e.conn == conn {
		delete(f.entries, id)
	}
}

type serveFamily struct {
	api.Config
	resolver *metadata.Resolver
	polling  atomic.Bool
}

func (f *serveFamilies) requestConfig(id string, lease *tenant.Lease) (api.Config, error) {
	family, err := f.forLease(id, lease)
	if err != nil {
		return api.Config{}, err
	}
	return family.Config, nil
}

func (f *serveFamilies) enforceProviderAuthority(ctx context.Context, id string, conn *sql.DB) error {
	admin, err := f.control.FamilyHasInstanceAdmin(ctx, id)
	if err != nil {
		return err
	}
	if !admin {
		if err := llm.DisableProviders(ctx, conn); err != nil {
			return fmt.Errorf("disable providers for family without instance admin: %w", err)
		}
	}
	return nil
}

func (f *serveFamilies) forLease(id string, lease *tenant.Lease) (*serveFamily, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e, ok := f.entries[id]; ok && e.conn == lease.DB {
		if err := f.enforceProviderAuthority(context.Background(), id, lease.DB); err != nil {
			return nil, err
		}
		return e.family, nil
	}
	family, err := f.build(id, lease)
	if err != nil {
		return nil, err
	}
	if f.entries == nil {
		f.entries = make(map[string]serveFamilyEntry)
	}
	if _, replacing := f.entries[id]; !replacing && f.capacity > 0 && len(f.entries) >= f.capacity {
		for victim := range f.entries {
			delete(f.entries, victim)
			break
		}
	}
	f.entries[id] = serveFamilyEntry{conn: lease.DB, family: family}
	return family, nil
}

func (f *serveFamilies) build(id string, lease *tenant.Lease) (*serveFamily, error) {
	lib := library.NewStore(lease.DB, lease.CoversDir)
	lib.SetMaxWorks(f.maxWorks)
	lib.SetLLMEnabledLookup(llm.EnabledTx)
	lib.SetTaxonomyProvider(f.warnings.Taxonomy)
	lib.SetOpenWarningsLookup(openWarningsLookupAdapter{svc: f.warnings})
	lib.SetOpenWarningsContributionAvailable(f.warnings.ContributionAvailable)

	if err := f.enforceProviderAuthority(context.Background(), id, lease.DB); err != nil {
		return nil, err
	}

	authority := func(ctx context.Context) (bool, error) {
		return f.control.FamilyHasInstanceAdmin(ctx, id)
	}
	settings, err := llm.NewFamilyStore(lease.DB, id, f.key)
	if err != nil {
		return nil, fmt.Errorf("init llm settings: %w", err)
	}
	settings.SetProviderAuthority(authority)
	embeddings, err := llm.NewFamilyEmbeddingStore(lease.DB, id, f.key)
	if err != nil {
		return nil, fmt.Errorf("init embedding settings: %w", err)
	}
	embeddings.SetProviderAuthority(authority)
	reranker, err := llm.NewFamilyRerankerStore(lease.DB, id, f.key)
	if err != nil {
		return nil, fmt.Errorf("init reranker settings: %w", err)
	}
	reranker.SetProviderAuthority(authority)
	metadataCfg := f.metadata
	metadataCfg.CoversDir, metadataCfg.FamilyID = lease.CoversDir, id
	family := &serveFamily{
		Config:   api.Config{Library: lib, LLM: settings, Embeddings: embeddings, Reranker: reranker},
		resolver: metadata.NewResolver(metadataCfg),
	}
	absCfg := f.abs
	absCfg.DB, absCfg.Library, absCfg.MasterKey, absCfg.FamilyID = lease.DB, lib, f.key, id
	absCfg.OnWorksSynced = func() {
		// The same pass enriches after a poll. Waking on each poll would
		// immediately poll again even when the remote snapshot hasn't changed.
		if !family.polling.Load() {
			f.wake(id)
		}
	}
	family.Audiobookshelf, err = audiobookshelf.NewService(absCfg)
	if err != nil {
		return nil, fmt.Errorf("init audiobookshelf connector: %w", err)
	}
	return family, nil
}

func (f *serveFamilies) runOnce(ctx context.Context, id string, lease *tenant.Lease) error {
	family, err := f.forLease(id, lease)
	if err != nil {
		return err
	}
	family.polling.Store(true)
	family.Audiobookshelf.RunOnce(ctx)
	family.polling.Store(false)

	enricher := metadata.NewEnricher(family.Library, family.resolver)
	enricher.SeriesSettings = family.LLM
	defer enricher.Stop()
	extractor := llm.NewExtractor(family.Library, family.LLM)
	defer extractor.Stop()
	embeddings := llm.NewEmbeddingIndexer(family.Library, family.Embeddings)
	defer embeddings.Stop()
	discoverer := discover.NewWorker(family.Library, family.LLM, family.resolver)
	defer discoverer.Stop()

	enricher.RunOnce(ctx)
	extractor.RunOnce(ctx)
	embeddings.RunOnce(ctx)
	discoverer.RunOnce(ctx)
	return ctx.Err()
}
