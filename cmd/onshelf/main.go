package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jduncan-rva/onshelf/internal/api"
	"github.com/jduncan-rva/onshelf/internal/audiobookshelf"
	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/discover"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
	"github.com/jduncan-rva/onshelf/internal/metadata"
	"github.com/jduncan-rva/onshelf/internal/openwarnings"
	"github.com/jduncan-rva/onshelf/internal/version"
)

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func resolveListenAddr(getenv func(string) string) string {
	if v := strings.TrimSpace(getenv("ONSHELF_ADDR")); v != "" {
		return v
	}
	if port := strings.TrimSpace(getenv("PORT")); port != "" {
		return ":" + port
	}
	return ":8085"
}

func main() {
	if len(os.Args) < 2 {
		runServe()
		return
	}
	switch os.Args[1] {
	case "serve":
		runServe()
	case "version":
		info := version.Current()
		fmt.Printf("onshelf %s (commit %s, built %s)\n", info.Version, info.Commit, info.BuildTime)
	case "healthcheck":
		runHealthcheck(os.Args[2:])
	case "backup":
		runBackup(os.Args[2:])
	case "check":
		runCheck(os.Args[2:])
	case "import":
		runImport(os.Args[2:])
	case "export":
		runExport(os.Args[2:])
	case "user":
		runUser(os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "usage: onshelf <serve|healthcheck|backup|check|import storygraph|goodreads|export storygraph|export json|user create|set-password|version>\n")
		os.Exit(1)
	}
}

func openStores() (dataDir string, conn *sql.DB, authStore *auth.Store, libStore *library.Store, resolver *metadata.Resolver, closeFn func()) {
	dataDir = envOr("ONSHELF_DATA_DIR", "./data")
	coversDir := filepath.Join(dataDir, "covers")
	var err error
	conn, err = db.Open(filepath.Join(dataDir, "onshelf.db"))
	if err != nil {
		log.Fatalf("open database: %v", err)
	}
	authStore = auth.NewStore(conn)
	libStore = library.NewStore(conn, coversDir)
	resolver = metadata.NewResolver(metadata.Config{
		GoogleBooksKey: os.Getenv("ONSHELF_GOOGLE_BOOKS_KEY"),
		HardcoverToken: os.Getenv("ONSHELF_HARDCOVER_TOKEN"),
		CoversDir:      coversDir,
		Disabled:       os.Getenv("ONSHELF_DISABLE_ENRICHMENT") == "1",
	})
	return dataDir, conn, authStore, libStore, resolver, func() { _ = conn.Close() }
}

func runServe() {
	addr := resolveListenAddr(os.Getenv)
	cookieSecure := os.Getenv("ONSHELF_COOKIE_SECURE") == "1"
	sso, err := ssoProviderFromEnv(os.Getenv)
	if err != nil {
		log.Fatalf("configure sso: %v", err)
	}
	if warning := cookieSecureWarning(cookieSecure, os.Getenv("ONSHELF_SSO_REDIRECT_URL")); warning != "" {
		log.Print(warning)
	}

	dataDir, conn, authStore, libStore, resolver, closeDB := openStores()
	defer closeDB()

	owSvc, err := openwarnings.NewService(context.Background(), openwarnings.Config{
		DB:              conn,
		DataDir:         dataDir,
		BaseURL:         os.Getenv("ONSHELF_OPENWARNINGS_BASE_URL"),
		ContributeURL:   os.Getenv("ONSHELF_OPENWARNINGS_CONTRIBUTE_URL"),
		ContributeToken: os.Getenv("ONSHELF_OPENWARNINGS_CONTRIBUTE_TOKEN"),
		Disabled:        os.Getenv("ONSHELF_DISABLE_ENRICHMENT") == "1",
	})
	if err != nil {
		closeDB()
		log.Fatalf("init openwarnings: %v", err)
	}
	libStore.SetTaxonomyProvider(owSvc.Taxonomy)
	libStore.SetOpenWarningsLookup(openWarningsLookupAdapter{svc: owSvc})
	libStore.SetOpenWarningsContributionAvailable(owSvc.ContributionAvailable)
	owSvc.Start()
	defer func() { _ = owSvc.Close() }()

	enricher := metadata.NewEnricher(libStore, resolver)
	absSvc, err := audiobookshelf.NewService(audiobookshelf.Config{
		DB:             conn,
		Library:        libStore,
		DataDir:        dataDir,
		AllowedURLsEnv: os.Getenv("ONSHELF_AUDIOBOOKSHELF_URLS"),
		OnWorksSynced:  enricher.Notify,
	})
	if err != nil {
		closeDB()
		log.Fatalf("init audiobookshelf connector: %v", err)
	}

	llmStore, err := llm.NewStore(context.Background(), conn, dataDir)
	if err != nil {
		closeDB()
		log.Fatalf("init llm settings: %v", err)
	}

	embeddingStore, err := llm.NewEmbeddingStore(context.Background(), conn, dataDir)
	if err != nil {
		closeDB()
		log.Fatalf("init embedding settings: %v", err)
	}
	rerankerStore, err := llm.NewRerankerStore(context.Background(), conn, dataDir)
	if err != nil {
		log.Fatalf("init reranker settings: %v", err)
	}
	embeddingIndexer := llm.NewEmbeddingIndexer(libStore, embeddingStore)
	discoverWorker := discover.NewWorker(libStore, llmStore, resolver)

	extractor := llm.NewExtractor(libStore, llmStore)
	extractor.OnTagsIndexed = embeddingIndexer.Notify
	enricher.OnCatalogEnriched = func() {
		extractor.Notify()
		embeddingIndexer.Notify()
	}

	enricher.SeriesSettings = llmStore
	enricher.Start()
	defer enricher.Stop()

	extractor.Start()
	defer extractor.Stop()

	embeddingIndexer.Start()
	defer embeddingIndexer.Stop()

	discoverWorker.Start()
	defer discoverWorker.Stop()

	absSvc.Start()
	defer absSvc.Stop()

	handler := api.NewServer(api.Config{
		Auth:             authStore,
		Library:          libStore,
		Resolver:         resolver,
		Enricher:         enricher,
		Audiobookshelf:   absSvc,
		OpenWarnings:     owSvc,
		LLM:              llmStore,
		Extractor:        extractor,
		Embeddings:       embeddingStore,
		Reranker:         rerankerStore,
		EmbeddingIndexer: embeddingIndexer,
		CookieSecure:     cookieSecure,
		SSO:              sso,
		DiscoverNotify:   discoverWorker.Notify,
		ReleaseChecker:   version.NewReleaseChecker(),
	})
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		// Must exceed the 90s LLM client timeout; long routes extend it per request.
		WriteTimeout: 120 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		log.Printf("onshelf %s listening on %s (data: %s, enrichment: %v, sso: %v, sso access tokens: %v)", version.Version, addr, dataDir, resolver.Enabled(), sso != nil, sso.AccessTokensEnabled())
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("listen: %v", err)
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
}

func runCheck(args []string) {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	userEmail := fs.String("user", "", "user email for personal reading status")
	_ = fs.Parse(args)
	if fs.NArg() == 0 {
		log.Fatal("usage: onshelf check [--user email] <isbn-asin-url-or-title>")
	}
	userFlagSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "user" {
			userFlagSet = true
		}
	})
	dataDir, conn, authStore, libStore, resolver, closeDB := openStores()
	defer closeDB()

	ctx := context.Background()
	owSvc, err := openwarnings.NewService(ctx, openwarnings.Config{
		DB:       conn,
		DataDir:  dataDir,
		Disabled: true,
	})
	if err != nil {
		closeDB()
		log.Fatalf("init openwarnings: %v", err)
	}
	defer func() { _ = owSvc.Close() }()
	libStore.SetTaxonomyProvider(owSvc.Taxonomy)
	libStore.SetOpenWarningsLookup(openWarningsLookupAdapter{svc: owSvc})

	userID := ""
	if userFlagSet {
		u, err := resolveUser(ctx, authStore, *userEmail)
		if err != nil {
			log.Fatal(err)
		}
		userID = u.ID
	} else {
		users, err := authStore.ListUsers(ctx)
		if err != nil {
			log.Fatal(err)
		}
		if len(users) > 0 {
			userID = users[0].ID
		}
	}
	res, err := libStore.CheckBook(ctx, userID, fs.Arg(0), resolver)
	if err != nil {
		log.Fatal(err)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(res)
}

func runUser(args []string) {
	if len(args) == 0 {
		log.Fatal("usage: onshelf user <create|set-password>")
	}
	switch args[0] {
	case "create":
		runUserCreate(args[1:])
	case "set-password":
		email, err := parseSetPasswordArgs(args[1:], os.Stderr)
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		if err != nil {
			log.Fatal(err)
		}
		_, _, store, _, _, closeDB := openStores()
		defer closeDB()
		if err := setUserPassword(context.Background(), store, email, os.Stdin, os.Stderr); err != nil {
			log.Fatal(err)
		}
	default:
		log.Fatal("usage: onshelf user <create|set-password>")
	}
}

func runUserCreate(args []string) {
	fs := flag.NewFlagSet("user create", flag.ExitOnError)
	email := fs.String("email", "", "user email")
	name := fs.String("name", "", "display name")
	password := fs.String("password", "", "DEPRECATED: password visible in argv; omit to be prompted or pipe via stdin")
	role := fs.String("role", "member", "admin or member")
	_ = fs.Parse(args)
	_, _, authStore, _, _, closeDB := openStores()
	defer closeDB()

	passwordSet := false
	fs.Visit(func(f *flag.Flag) { passwordSet = passwordSet || f.Name == "password" })
	u, err := createUser(context.Background(), authStore, *email, *name, *password, passwordSet, *role, os.Stdin, os.Stderr)
	if err != nil {
		log.Fatal(err)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(u)
}

type openWarningsLookupAdapter struct {
	svc *openwarnings.Service
}

func (a openWarningsLookupAdapter) LookupBook(ctx context.Context, q library.OpenWarningsQuery) (*library.OpenWarningsResult, error) {
	res, err := a.svc.LookupBook(ctx, openwarnings.LookupQuery{
		ISBN13:            q.ISBN13,
		ISBN10:            q.ISBN10,
		OpenLibraryWorkID: q.OpenLibraryWorkID,
		Title:             q.Title,
		Author:            q.Author,
	})
	return convertOpenWarningsResult(res), err
}

func (a openWarningsLookupAdapter) LookupBooksBatch(ctx context.Context, queries []library.OpenWarningsQuery) ([]*library.OpenWarningsResult, error) {
	in := make([]openwarnings.LookupQuery, len(queries))
	for i, q := range queries {
		in[i] = openwarnings.LookupQuery{
			ISBN13:            q.ISBN13,
			ISBN10:            q.ISBN10,
			OpenLibraryWorkID: q.OpenLibraryWorkID,
			Title:             q.Title,
			Author:            q.Author,
		}
	}
	res, err := a.svc.LookupBooksBatch(ctx, in)
	if err != nil {
		return nil, err
	}
	out := make([]*library.OpenWarningsResult, len(res))
	for i, r := range res {
		out[i] = convertOpenWarningsResult(r)
	}
	return out, nil
}

func convertOpenWarningsResult(res *openwarnings.LookupResult) *library.OpenWarningsResult {
	if res == nil {
		return nil
	}
	warnings := make([]library.OpenWarningsRolledUpWarning, len(res.Warnings))
	for i, w := range res.Warnings {
		assertions := make([]library.ContentWarningAssertion, len(w.Assertions))
		for j, as := range w.Assertions {
			assertions[j] = library.ContentWarningAssertion{
				SourceID:        as.SourceID,
				SourceLabel:     as.SourceLabel,
				Severity:        as.Severity,
				Spoiler:         as.Spoiler,
				Scope:           as.Scope,
				SourceURL:       as.SourceURL,
				SourceRev:       as.SourceRev,
				SourceUpdatedAt: as.SourceUpdatedAt,
				IngestedAt:      as.IngestedAt,
				Note:            as.Note,
			}
		}
		warnings[i] = library.OpenWarningsRolledUpWarning{
			WarningID:     w.WarningID,
			Label:         w.Label,
			Domain:        w.Domain,
			Severity:      w.Severity,
			Spoiler:       w.Spoiler,
			Sources:       w.Sources,
			SourceLabel:   w.SourceLabel,
			SourceURL:     w.SourceURL,
			Note:          w.Note,
			LastUpdatedAt: w.LastUpdatedAt,
			Assertions:    assertions,
		}
	}
	return &library.OpenWarningsResult{
		WorkID:        res.WorkID,
		MatchedBy:     res.MatchedBy,
		WarningStatus: res.WarningStatus,
		Warnings:      warnings,
	}
}
