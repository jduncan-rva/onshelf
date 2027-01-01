package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/db"
)

type CreateWorkInput struct {
	Title              string   `json:"title"`
	Authors            []string `json:"authors"`
	Description        string   `json:"description"`
	FirstPublishedYear *int     `json:"first_published_year"`
	OpenLibraryWorkKey string   `json:"openlibrary_work_key"`
	HardcoverBookID    *int     `json:"hardcover_book_id"`
	SeriesName         string   `json:"series_name"`
	SeriesPosition     *float64 `json:"series_position"`
	ISBN               string   `json:"isbn"`
	ASIN               string   `json:"asin"`
	Format             string   `json:"format"`
	Publisher          string   `json:"publisher"`
	PageCount          *int     `json:"page_count"`
	Language           string   `json:"language"`
	CoverSourceURL     string   `json:"cover_source_url"`
	Owned              bool     `json:"owned"`
	Provider           string   `json:"provider"` // "" or "kindle": the owned copy is a Kindle ebook bound to ASIN
	Status             string   `json:"status"`
	StatusIfUnset      bool     `json:"status_if_unset"`
	Rating             *float64 `json:"rating"`
	Tags               []string `json:"tags"`
	EnrichmentStatus   string   `json:"enrichment_status"`
	// Importer-only knobs, not part of the REST create contract.
	EditionPublishedYear *int `json:"-"` // edition year when distinct from the work's first year
	FillMissing          bool `json:"-"` // seed empty, unlocked catalog fields on a matched work
}

type UpdateWorkInput struct {
	Title              *string   `json:"title"`
	Authors            []string  `json:"authors"`
	SetAuthors         bool      `json:"set_authors"`
	Description        *string   `json:"description"`
	FirstPublishedYear *int      `json:"first_published_year"`
	SeriesName         *string   `json:"series_name"`
	SeriesPosition     *float64  `json:"series_position"`
	ClearSeries        bool      `json:"clear_series"`
	PageCount          *int      `json:"page_count"`
	ISBN               *string   `json:"isbn"`
	Format             *string   `json:"format"`
	Genres             *[]string `json:"genres"`
	IndexTags          *[]string `json:"index_tags"`
}

func (s *Store) FindWorkByISBN(ctx context.Context, isbn10, isbn13 string) (workID string, matchedBy string, err error) {
	match, err := findWorkByMatch(ctx, s.db, isbn10, isbn13, "", "", "", "")
	return match.workID, match.by, err
}

func (s *Store) upsertAuthorTx(ctx context.Context, tx *sql.Tx, name string) (string, error) {
	name = strings.TrimSpace(name)
	norm := NormalizeText(name)
	if norm == "" {
		return "", nil
	}
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM authors WHERE normalized_name = ?`, norm).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	id = db.NewID()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO authors (id, name, normalized_name, created_at)
		VALUES (?, ?, ?, ?)
	`, id, name, norm, s.now().UnixMilli())
	if err != nil {
		return "", err
	}
	return id, nil
}

func (s *Store) upsertSeriesTx(ctx context.Context, tx *sql.Tx, name string) (string, error) {
	name = strings.TrimSpace(name)
	norm := NormalizeText(name)
	if norm == "" {
		return "", nil
	}
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM series WHERE normalized_name = ?`, norm).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	id = db.NewID()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO series (id, name, normalized_name, created_at)
		VALUES (?, ?, ?, ?)
	`, id, name, norm, s.now().UnixMilli())
	if err != nil {
		return "", err
	}
	return id, nil
}

// rebuildFTSTx refreshes the shared catalog index for a work. Personal tags are
// indexed per user in user_tags_fts by user_books triggers (migration 004).
func (s *Store) rebuildFTSTx(ctx context.Context, tx *sql.Tx, workID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM works_fts WHERE work_id = ?`, workID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO works_fts (work_id, title, authors, series, isbns, genres, index_tags, description)
		SELECT w.id, w.title,
			COALESCE((SELECT group_concat(name, ' ') FROM (
				SELECT a.name FROM work_authors wa JOIN authors a ON a.id = wa.author_id
				WHERE wa.work_id = w.id ORDER BY wa.position
			)), ''),
			COALESCE((SELECT group_concat(se.name, ' ') FROM work_series ws
				JOIN series se ON se.id = ws.series_id WHERE ws.work_id = w.id), ''),
			COALESCE((SELECT group_concat(trim(isbn10 || ' ' || isbn13 || ' ' || asin), ' ')
				FROM editions WHERE work_id = w.id), ''),
			COALESCE((SELECT group_concat(g.value, ' ') FROM json_each(w.genres_json) g
				WHERE trim(g.value) != ''), ''),
			COALESCE((SELECT group_concat(t.value, ' ') FROM json_each(w.index_tags_json) t
				WHERE trim(t.value) != ''), ''),
			COALESCE(w.description, '')
		FROM works w WHERE w.id = ?
	`, workID)
	return err
}

type CommitResult struct {
	WorkID    string
	EditionID string
	Created   bool
	// EnrichmentPending reports that the work is queued for enrichment now, so
	// callers should wake the enricher.
	EnrichmentPending bool
}

func (s *Store) CreateWork(ctx context.Context, userID string, in CreateWorkInput) (*WorkDetail, error) {
	res, err := s.CommitWork(ctx, userID, in)
	if err != nil {
		return nil, err
	}
	return s.GetWork(ctx, userID, res.WorkID)
}

// CommitWork returns the matched work ID, resolved edition ID, and whether the
// work was created, only after the transaction commits. Callers needing details
// can load them separately.
func (s *Store) CommitWork(ctx context.Context, userID string, in CreateWorkInput) (CommitResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CommitResult{}, err
	}
	defer tx.Rollback()
	res, err := s.commitWorkTx(ctx, tx, userID, in)
	if err != nil {
		return CommitResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return CommitResult{}, err
	}
	return res, nil
}

func (s *Store) commitWorkTx(ctx context.Context, tx *sql.Tx, userID string, in CreateWorkInput) (CommitResult, error) {
	status, enrichStatus, err := validateCreateWork(in)
	if err != nil {
		return CommitResult{}, err
	}
	if err := normalizeCreateProvider(userID, &in); err != nil {
		return CommitResult{}, err
	}

	now := s.now().UnixMilli()
	workID, editionID, created, err := s.matchOrCreateWorkTx(ctx, tx, in, enrichStatus, now)
	if err != nil {
		return CommitResult{}, err
	}
	queueStatus, err := conditionalCreateStatus(ctx, tx, userID, workID, &status, in.StatusIfUnset)
	if err != nil {
		return CommitResult{}, err
	}
	if err := s.upsertInitialUserBookTx(ctx, tx, userID, workID, status, in, now); err != nil {
		return CommitResult{}, err
	}

	if err := syncUserStateQueue(ctx, tx, userID, workID, queueStatus); err != nil {
		return CommitResult{}, fmt.Errorf("sync work state: %w", err)
	}
	// Acquire after the explicit state lands so print defaults only an unset status.
	if in.Owned {
		if _, err := s.insertCopyTx(ctx, tx, userID, workID, createCopyInput(in, editionID), now); err != nil {
			return CommitResult{}, err
		}
	}
	if created {
		if err := s.maybeQueueWorkTagIndexingTx(ctx, tx, workID, false); err != nil {
			return CommitResult{}, err
		}
	}
	var pending bool
	if err := tx.QueryRowContext(ctx, `SELECT enrichment_status = 'pending' FROM works WHERE id = ?`, workID).Scan(&pending); err != nil {
		return CommitResult{}, fmt.Errorf("load enrichment status: %w", err)
	}
	return CommitResult{WorkID: workID, EditionID: editionID, Created: created, EnrichmentPending: pending}, nil
}

// createCopyInput is the owned copy CommitWork adds. A Kindle copy binds by
// ASIN alone because the matched edition may be another format.
func createCopyInput(in CreateWorkInput, editionID string) CopyInput {
	if in.Provider == ProviderKindle {
		return CopyInput{Format: in.Format, Quantity: 1, Source: "manual", Provider: in.Provider, KindleASIN: in.ASIN}
	}
	return CopyInput{EditionID: editionID, Format: in.Format, Quantity: 1, Source: "manual"}
}

// normalizeCreateProvider validates a Kindle create: it must add a caller-owned
// ebook copy (format defaults to ebook) and any ASIN must be a Kindle ASIN.
func normalizeCreateProvider(userID string, in *CreateWorkInput) error {
	provider, err := normalizeCopyProvider(in.Provider)
	if err != nil || provider == "" {
		in.Provider = provider
		return err
	}
	if !in.Owned {
		return fmt.Errorf("%w: provider kindle requires owned", ErrInvalidInput)
	}
	if NormalizeFormat(in.Format) == "unknown" {
		in.Format = "ebook"
	}
	if err := validateCopyProvider(userID, provider, NormalizeFormat(in.Format), ""); err != nil {
		return err
	}
	if strings.TrimSpace(in.ASIN) != "" {
		asin, ok := NormalizeASIN(in.ASIN)
		if !ok {
			return fmt.Errorf("%w: invalid kindle ASIN %q", ErrInvalidInput, in.ASIN)
		}
		in.ASIN = asin
	}
	in.Provider = provider
	return nil
}

func conditionalCreateStatus(ctx context.Context, tx *sql.Tx, userID, workID string, status *string, conditional bool) (*string, error) {
	if userID == "" || !conditional {
		return status, nil
	}
	var current string
	err := tx.QueryRowContext(ctx, `SELECT status FROM user_books WHERE user_id = ? AND work_id = ?`, userID, workID).Scan(&current)
	if err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("load caller status: %w", err)
	}
	if err == nil && current != "none" {
		*status = "none"
		return nil, nil
	}
	return status, nil
}

func validateCreateWork(in CreateWorkInput) (string, string, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return "", "", fmt.Errorf("%w: title is required", ErrInvalidInput)
	}
	if err := validateRating(in.Rating); err != nil {
		return "", "", err
	}
	status := strings.TrimSpace(in.Status)
	if status == "" {
		status = "none"
	}
	if in.StatusIfUnset && status != "tbr" {
		return "", "", fmt.Errorf("%w: status_if_unset requires status tbr", ErrInvalidInput)
	}
	if !validateStatus(status) {
		return "", "", fmt.Errorf("%w: invalid status %q", ErrInvalidInput, status)
	}
	if raw := strings.TrimSpace(in.CoverSourceURL); raw != "" {
		if _, err := CheckCoverURL(raw, PublicCoverAddr); err != nil {
			return "", "", fmt.Errorf("%w: cover_source_url: %v", ErrInvalidInput, err)
		}
	}
	enrichStatus := strings.TrimSpace(in.EnrichmentStatus)
	if enrichStatus == "" {
		enrichStatus = "pending"
	}
	if enrichStatus != "pending" && enrichStatus != "complete" && enrichStatus != "failed" && enrichStatus != "manual" {
		enrichStatus = "pending"
	}

	return status, enrichStatus, nil
}

// blockedCoverPrefixes are non-public ranges not covered by netip.Addr predicates.
var blockedCoverPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),      // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),  // CGNAT shared address space
	netip.MustParsePrefix("192.0.0.0/24"),   // IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"),  // benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),    // reserved + broadcast
	netip.MustParsePrefix("64:ff9b::/96"),   // NAT64 can embed private IPv4
	netip.MustParsePrefix("64:ff9b:1::/48"), // local-use NAT64
	netip.MustParsePrefix("2002::/16"),      // 6to4 can embed private IPv4
}

// PublicCoverAddr reports whether a cover fetch may connect to addr: it rejects loopback,
// private, link-local, unspecified, multicast, CGNAT and reserved targets, including IPv4-mapped IPv6.
func PublicCoverAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsLoopback() || addr.IsPrivate() || addr.IsUnspecified() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsInterfaceLocalMulticast() || addr.IsMulticast() {
		return false
	}
	for _, p := range blockedCoverPrefixes {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}

// CheckCoverURL statically validates a cover URL: http(s) only, no credentials, a host that is not
// localhost, and literal IPs accepted by allowed. Hostnames must still be checked at dial time.
func CheckCoverURL(raw string, allowed func(netip.Addr) bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid cover URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("cover URL scheme %q not allowed", u.Scheme)
	}
	if u.User != nil {
		return nil, errors.New("cover URL must not contain credentials")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return nil, errors.New("cover URL host is required")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return nil, fmt.Errorf("cover URL host %q not allowed", host)
	}
	if addr, err := netip.ParseAddr(host); err == nil && !allowed(addr) {
		return nil, fmt.Errorf("cover URL address %s not allowed", addr)
	}
	return u, nil
}

func (s *Store) UpdateWork(ctx context.Context, userID, workID string, in UpdateWorkInput) (*WorkDetail, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if err := requireVisibleWork(ctx, tx, userID, workID); err != nil {
		return nil, err
	}
	work, err := loadCatalogTx(ctx, tx, workID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := s.editWorkFieldsTx(ctx, tx, workID, &work, in); err != nil {
		return nil, err
	}
	if err := s.editRelationshipsTx(ctx, tx, workID, work.overrides, in); err != nil {
		return nil, err
	}
	isbnEditionID, err := s.editEditionTx(ctx, tx, workID, work, in)
	if err != nil {
		return nil, err
	}
	if err := s.saveOverridesTx(ctx, tx, workID, work.overrides); err != nil {
		return nil, err
	}
	if isbnEditionID != "" {
		if err := s.requeueEnrichmentTx(ctx, tx, workID, isbnEditionID); err != nil {
			return nil, err
		}
	}
	if err := s.rebuildFTSTx(ctx, tx, workID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetWork(ctx, userID, workID)
}

func (s *Store) DeleteWork(ctx context.Context, userID, workID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := requireVisibleWork(ctx, tx, userID, workID); err != nil {
		return err
	}
	if err := deleteReaderWork(ctx, tx, userID, workID); err != nil {
		return err
	}
	var coverPath string
	err = tx.QueryRowContext(ctx, `DELETE FROM works WHERE id = ?
        AND NOT EXISTS (SELECT 1 FROM copies WHERE work_id = works.id)
        AND NOT EXISTS (SELECT 1 FROM user_books WHERE work_id = works.id)
        AND NOT EXISTS (SELECT 1 FROM read_runs WHERE work_id = works.id)
        AND NOT EXISTS (SELECT 1 FROM user_up_next WHERE work_id = works.id)
        RETURNING cover_path`, workID).Scan(&coverPath)
	if errors.Is(err, sql.ErrNoRows) {
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM works_fts WHERE work_id = ?`, workID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if coverPath != "" && s.coversDir != "" {
		_ = os.Remove(filepath.Join(s.coversDir, filepath.Base(coverPath)))
	}
	return nil
}

type workMatch struct {
	workID, editionID, by string
}

func findWorkByMatch(ctx context.Context, q rowQuerier, isbn10, isbn13, asin, olWorkKey, title, primaryAuthor string) (workMatch, error) {
	titleAuthorKey := ""
	if SortTitle(NormalizeText(title)) != "" {
		titleAuthorKey = WorkNormalizedKey(title, primaryAuthor)
	}
	for _, match := range []struct{ query, value, by string }{
		{"SELECT work_id, id FROM editions WHERE isbn13 = ?", isbn13, "isbn13"},
		{"SELECT work_id, id FROM editions WHERE isbn10 = ?", isbn10, "isbn10"},
		{"SELECT work_id, id FROM editions WHERE asin = ?", asin, "asin"},
		{"SELECT id, '' FROM works WHERE openlibrary_work_key = ? LIMIT 1", olWorkKey, "openlibrary_work_key"},
		{"SELECT id, '' FROM works WHERE normalized_key = ? LIMIT 1", titleAuthorKey, "title_author"},
	} {
		if match.value == "" {
			continue
		}
		var result workMatch
		err := q.QueryRowContext(ctx, match.query, match.value).Scan(&result.workID, &result.editionID)
		if err == nil {
			result.by = match.by
			return result, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return workMatch{}, err
		}
	}
	return workMatch{}, nil
}

// matchOrCreateWorkTx serializes catalog matching and insertion with other writers.
func (s *Store) matchOrCreateWorkTx(ctx context.Context, tx *sql.Tx, in CreateWorkInput, enrichStatus string, now int64) (string, string, bool, error) {
	title := strings.TrimSpace(in.Title)
	i10, i13, _ := NormalizeISBN(in.ISBN)
	primaryAuthor := ""
	if len(in.Authors) > 0 {
		primaryAuthor = in.Authors[0]
	}
	asin := strings.ToUpper(strings.TrimSpace(in.ASIN))
	match, err := findWorkByMatch(ctx, tx, i10, i13, asin, in.OpenLibraryWorkKey, title, primaryAuthor)
	if err != nil {
		return "", "", false, err
	}
	workID := match.workID
	catalogChanged := workID == ""
	if workID == "" {
		workID = db.NewID()
		if err := s.insertWorkTx(ctx, tx, workID, title, primaryAuthor, in, enrichStatus, now); err != nil {
			return "", "", false, err
		}
	}

	seriesChanged, err := s.attachCreateSeriesTx(ctx, tx, workID, match.workID != "", in.FillMissing, in.SeriesName, in.SeriesPosition)
	if err != nil {
		return "", "", false, err
	}
	catalogChanged = catalogChanged || seriesChanged

	editionID, editionAdded, seriesAdded, err := s.resolveEditionTx(ctx, tx, workID, match, in, editionIdentity{i10, i13, asin}, title, now)
	if err != nil {
		return "", "", false, err
	}
	catalogChanged = catalogChanged || editionAdded || seriesAdded
	if err := s.requeueForNewISBNTx(ctx, tx, match.workID, editionID, editionAdded, i10, i13); err != nil {
		return "", "", false, err
	}

	if catalogChanged {
		if err := s.rebuildFTSTx(ctx, tx, workID); err != nil {
			return "", "", false, fmt.Errorf("rebuild catalog fts: %w", err)
		}
	}
	return workID, editionID, match.workID == "", nil
}

func (s *Store) attachCreateSeriesTx(ctx context.Context, tx *sql.Tx, workID string, matched, fillMissing bool, name string, pos *float64) (bool, error) {
	if matched {
		if fillMissing {
			return false, nil
		}
		work, err := loadCatalogTx(ctx, tx, workID)
		if err != nil {
			return false, fmt.Errorf("load matched work overrides: %w", err)
		}
		if work.overrides["series"] {
			return false, nil
		}
	}
	if err := s.attachSeriesTx(ctx, tx, workID, name, pos); err != nil {
		return false, err
	}
	return NormalizeText(name) != "", nil
}

// requeueForNewISBNTx requeues enrichment when a new ISBN edition was attached
// to an existing (matched) work, targeting that edition's ISBN for the lookup.
func (s *Store) requeueForNewISBNTx(ctx context.Context, tx *sql.Tx, matchedWorkID, editionID string, editionAdded bool, i10, i13 string) error {
	if matchedWorkID == "" || !editionAdded || (i10 == "" && i13 == "") {
		return nil
	}
	return s.requeueEnrichmentTx(ctx, tx, matchedWorkID, editionID)
}

func (s *Store) insertWorkTx(ctx context.Context, tx *sql.Tx, workID, title, primaryAuthor string, in CreateWorkInput, enrichStatus string, now int64) error {
	// The family DB serializes transactions, so another writer cannot insert
	// between this count and the insert.
	if max := s.maxWorks.Load(); max > 0 {
		var count int64
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM works`).Scan(&count); err != nil {
			return fmt.Errorf("count family works: %w", err)
		}
		if count >= max {
			return ErrWorkLimit
		}
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO works (
			id, title, sort_title, normalized_key, description, first_published_year,
			openlibrary_work_key, hardcover_book_id, cover_source_url, enrichment_status, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, workID, title, SortTitle(title), WorkNormalizedKey(title, primaryAuthor),
		strings.TrimSpace(in.Description), in.FirstPublishedYear,
		strings.TrimSpace(in.OpenLibraryWorkKey), in.HardcoverBookID, strings.TrimSpace(in.CoverSourceURL),
		enrichStatus, now, now)
	if err != nil {
		return fmt.Errorf("insert work: %w", err)
	}

	return s.replaceAuthorsTx(ctx, tx, workID, in.Authors)
}

// AudiobookRunInput represents the current listening snapshot for a stable source key.
// Dates are UTC ISO dates or timestamps, or empty when unknown.
