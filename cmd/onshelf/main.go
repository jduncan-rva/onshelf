package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
	"github.com/jduncan-rva/onshelf/internal/metadata"
	"github.com/jduncan-rva/onshelf/internal/openwarnings"
	"github.com/jduncan-rva/onshelf/internal/secretkey"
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
	libStore.SetLLMEnabledLookup(llm.EnabledTx)
	resolver = metadata.NewResolver(metadata.Config{
		GoogleBooksKey: os.Getenv("ONSHELF_GOOGLE_BOOKS_KEY"),
		HardcoverToken: os.Getenv("ONSHELF_HARDCOVER_TOKEN"),
		CoversDir:      coversDir,
		Disabled:       os.Getenv("ONSHELF_DISABLE_ENRICHMENT") == "1",
	})
	return dataDir, conn, authStore, libStore, resolver, func() { _ = conn.Close() }
}

// loadMasterKey validates the master key source from the environment. serve
// calls it before touching the data directory, the database, or the network.
func loadMasterKey(getenv func(string) string) (*secretkey.MasterKey, error) {
	dataDir := getenv("ONSHELF_DATA_DIR")
	if dataDir == "" {
		dataDir = "./data"
	}
	return secretkey.LoadMasterKey(getenv, dataDir)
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
