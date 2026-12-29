package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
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

func flagVisited(fs *flag.FlagSet, name string) bool {
	visited := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			visited = true
		}
	})
	return visited
}

type offlineFamilyHandle struct {
	Families *offlineFamilies
	Family   offlineFamily
	DB       *sql.DB
}

func (h *offlineFamilyHandle) Close() error {
	var err error
	if h.DB != nil {
		err = errors.Join(err, h.DB.Close())
	}
	if h.Families != nil {
		err = errors.Join(err, h.Families.Close())
	}
	return err
}

func openOfflineFamilyDB(ctx context.Context, dataDir string, selector *string) (*offlineFamilyHandle, error) {
	families, err := openOfflineFamilies(dataDir)
	if err != nil {
		return nil, err
	}
	family, err := families.Select(ctx, selector)
	if err != nil {
		return nil, errors.Join(err, families.Close())
	}
	conn, err := db.Open(family.DBPath)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open family %q database: %w", family.ID, err), families.Close())
	}
	return &offlineFamilyHandle{
		Families: families,
		Family:   family,
		DB:       conn,
	}, nil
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

type checkOptions struct {
	Family      *string
	UserEmail   string
	UserFlagSet bool
	Query       string
}

func parseCheckArgs(args []string, stderr io.Writer) (checkOptions, error) {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	family := familyFlag(fs)
	userEmail := fs.String("user", "", "user email for personal reading status")
	if err := fs.Parse(args); err != nil {
		return checkOptions{}, err
	}
	if fs.NArg() != 1 {
		return checkOptions{}, errors.New("usage: onshelf check [--family id] [--user email] <isbn-asin-url-or-title>")
	}
	return checkOptions{
		Family:      family(),
		UserEmail:   *userEmail,
		UserFlagSet: flagVisited(fs, "user"),
		Query:       fs.Arg(0),
	}, nil
}

func runCheck(args []string) {
	opts, err := parseCheckArgs(args, os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		log.Fatal(err)
	}
	res, err := executeCheck(context.Background(), envOr("ONSHELF_DATA_DIR", "./data"), opts)
	if err != nil {
		log.Fatal(err)
	}
	if err := writeCheckResult(os.Stdout, res); err != nil {
		log.Fatal(err)
	}
}

// writeJSONResult encodes v as indented JSON to w, returning any encode or write error.
func writeJSONResult(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func writeCheckResult(w io.Writer, res *library.CheckResult) error {
	if err := writeJSONResult(w, res); err != nil {
		return fmt.Errorf("write check result: %w", err)
	}
	return nil
}

// writeUserCreateResult reports a failed result write after the account already exists. The account
// is intentionally not rolled back, so the message says so.
func writeUserCreateResult(w io.Writer, u *auth.User) error {
	if err := writeJSONResult(w, u); err != nil {
		return fmt.Errorf("user %s was created, but writing the JSON result failed (account not rolled back): %w", u.Email, err)
	}
	return nil
}

func executeCheck(ctx context.Context, dataDir string, opts checkOptions) (*library.CheckResult, error) {
	h, err := openOfflineFamilyDB(ctx, dataDir, opts.Family)
	if err != nil {
		return nil, err
	}
	defer func() { _ = h.Close() }()

	authStore, err := auth.NewFamilyStore(h.DB, h.Family.ID)
	if err != nil {
		return nil, err
	}
	libStore := library.NewStore(h.DB, h.Family.CoversDir)
	resolver := metadata.NewResolver(metadata.Config{
		GoogleBooksKey: os.Getenv("ONSHELF_GOOGLE_BOOKS_KEY"),
		HardcoverToken: os.Getenv("ONSHELF_HARDCOVER_TOKEN"),
		CoversDir:      h.Family.CoversDir,
		Disabled:       os.Getenv("ONSHELF_DISABLE_ENRICHMENT") == "1",
	})

	owSvc, err := serveWarnings(ctx, h.Families.Control, dataDir, openwarnings.Config{
		Disabled: true,
	})
	if err != nil {
		return nil, fmt.Errorf("init openwarnings: %w", err)
	}
	defer func() { _ = owSvc.Close() }()
	libStore.SetTaxonomyProvider(owSvc.Taxonomy)
	libStore.SetOpenWarningsLookup(openWarningsLookupAdapter{svc: owSvc})

	userID, err := resolveCheckUserID(ctx, authStore, opts.UserEmail, opts.UserFlagSet)
	if err != nil {
		return nil, err
	}
	return libStore.CheckBook(ctx, userID, opts.Query, resolver)
}

func resolveCheckUserID(ctx context.Context, authStore *auth.Store, email string, flagSet bool) (string, error) {
	if flagSet {
		u, err := resolveUser(ctx, authStore, email)
		if err != nil {
			return "", err
		}
		return u.ID, nil
	}
	users, err := authStore.ListUsers(ctx)
	if err != nil {
		return "", err
	}
	if len(users) == 0 {
		return "", nil
	}
	return users[0].ID, nil
}

func runUser(args []string) {
	if len(args) == 0 {
		log.Fatal("usage: onshelf user <create|set-password>")
	}
	switch args[0] {
	case "create":
		runUserCreate(args[1:])
	case "set-password":
		runUserSetPassword(args[1:])
	default:
		log.Fatal("usage: onshelf user <create|set-password>")
	}
}

func runUserSetPassword(args []string) {
	opts, err := parseSetPasswordArgs(args, os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		log.Fatal(err)
	}
	if err := executeUserSetPassword(context.Background(), envOr("ONSHELF_DATA_DIR", "./data"), opts, os.Stdin, os.Stderr); err != nil {
		log.Fatal(err)
	}
}

func executeUserSetPassword(ctx context.Context, dataDir string, opts setPasswordOptions, stdin io.Reader, stderr io.Writer) error {
	h, err := openOfflineFamilyDB(ctx, dataDir, opts.Family)
	if err != nil {
		return err
	}
	defer func() { _ = h.Close() }()
	store, err := auth.NewFamilyStore(h.DB, h.Family.ID)
	if err != nil {
		return err
	}
	return setUserPassword(ctx, store, opts.Email, stdin, stderr)
}

func runUserCreate(args []string) {
	opts, err := parseCreateUserArgs(args, os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		log.Fatal(err)
	}
	u, err := executeUserCreate(context.Background(), envOr("ONSHELF_DATA_DIR", "./data"), opts, os.Stdin, os.Stderr)
	if err != nil {
		log.Fatal(err)
	}
	if err := writeUserCreateResult(os.Stdout, u); err != nil {
		log.Fatal(err)
	}
}

func executeUserCreate(ctx context.Context, dataDir string, opts createUserOptions, stdin io.Reader, stderr io.Writer) (*auth.User, error) {
	h, err := openOfflineFamilyDB(ctx, dataDir, opts.Family)
	if err != nil {
		return nil, err
	}
	defer func() { _ = h.Close() }()
	return createFamilyUser(ctx, h.Families.Control, h.DB, h.Family.ID, opts, stdin, stderr)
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
