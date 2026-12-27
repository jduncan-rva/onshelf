package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/db"
)

// AudiobookInventoryItem represents one validated audio-bearing book item
// observed on a user's linked Audiobookshelf server.
type AudiobookInventoryItem struct {
	Title   string
	Author  string
	ISBN    string
	ASIN    string
	ItemURL string
	Series  []AudiobookSeriesInput
}

// ReconcileAudiobookInventory reconciles a complete validated snapshot of
// userID's visible audio-bearing book items on canonicalServerURL into shared
// household managed audiobook copies. It returns true when the committed
// transaction created or pruned at least one managed copy (including any new
// works or editions created for those copies) or backfilled series metadata on
// an observed work. If some items require new works and exceed the family
// limit, it commits the other changes and returns an error wrapping ErrWorkLimit.
func (s *Store) ReconcileAudiobookInventory(
	ctx context.Context,
	userID, canonicalServerURL string,
	items []AudiobookInventoryItem,
) (bool, error) {
	deduped, err := prepareInventorySnapshot(userID, canonicalServerURL, items)
	if err != nil {
		return false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := verifyAudiobookshelfConnectionTx(ctx, tx, userID, canonicalServerURL); err != nil {
		return false, err
	}
	existingByURL, err := loadUserAudiobookObservationsTx(ctx, tx, userID)
	if err != nil {
		return false, err
	}
	keepCopyIDs, added, skipped, err := s.reconcileObservedItemsTx(ctx, tx, userID, deduped, existingByURL, s.now().UTC().UnixMilli())
	if err != nil {
		return false, err
	}
	pruned, err := retireStaleObservationsTx(ctx, tx, userID, existingByURL, keepCopyIDs)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	if skipped > 0 {
		return added || pruned, fmt.Errorf("skipped %d audiobook inventory items: %w", skipped, ErrWorkLimit)
	}
	return added || pruned, nil
}

func prepareInventorySnapshot(userID, canonicalServerURL string, items []AudiobookInventoryItem) ([]AudiobookInventoryItem, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, fmt.Errorf("%w: user ID is required", ErrInvalidInput)
	}
	if err := validateCanonicalServerURL(canonicalServerURL); err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(items))
	deduped := make([]AudiobookInventoryItem, 0, len(items))
	for _, item := range items {
		if strings.TrimSpace(item.Title) == "" {
			return nil, fmt.Errorf("%w: audiobook inventory item title is required", ErrInvalidInput)
		}
		if err := validateInventoryItemURL(canonicalServerURL, item.ItemURL); err != nil {
			return nil, err
		}
		if _, dup := seen[item.ItemURL]; dup {
			continue
		}
		seen[item.ItemURL] = struct{}{}
		deduped = append(deduped, item)
	}
	return deduped, nil
}

func validateCanonicalServerURL(raw string) error {
	if raw == "" || strings.TrimSpace(raw) != raw || strings.HasSuffix(raw, "/") {
		return fmt.Errorf("%w: canonical server URL is invalid", ErrInvalidInput)
	}
	if hasUnsafeURLChars(raw) || strings.ContainsAny(raw, "?#") {
		return fmt.Errorf("%w: canonical server URL is invalid", ErrInvalidInput)
	}
	u, err := url.Parse(raw)
	if err != nil || !isValidServerOrigin(u) {
		return fmt.Errorf("%w: canonical server URL is invalid", ErrInvalidInput)
	}
	return validateBasePath(u)
}

func isValidServerOrigin(u *url.URL) bool {
	return (u.Scheme == "http" || u.Scheme == "https") && u.User == nil && u.Host != "" && u.Hostname() != ""
}

func validateBasePath(u *url.URL) error {
	escaped := u.EscapedPath()
	if escaped == "" {
		return nil
	}
	if hasEncodedSeparatorOrDot(escaped) {
		return fmt.Errorf("%w: canonical server URL has invalid path", ErrInvalidInput)
	}
	for _, part := range strings.Split(strings.TrimPrefix(escaped, "/"), "/") {
		if !isSafePathSegment(part) {
			return fmt.Errorf("%w: canonical server URL has invalid path", ErrInvalidInput)
		}
	}
	return nil
}

func validateInventoryItemURL(canonicalServerURL, raw string) error {
	prefix := canonicalServerURL + "/item/"
	if !strings.HasPrefix(raw, prefix) {
		return fmt.Errorf("%w: item URL must belong to canonical server", ErrInvalidInput)
	}
	if hasUnsafeURLChars(raw) || strings.ContainsAny(raw, "?#") {
		return fmt.Errorf("%w: item URL contains invalid characters", ErrInvalidInput)
	}
	seg := raw[len(prefix):]
	if strings.Contains(seg, "/") || !isSafePathSegment(seg) {
		return fmt.Errorf("%w: item URL has unsafe item ID", ErrInvalidInput)
	}
	return nil
}

func isSafePathSegment(seg string) bool {
	if seg == "" || hasEncodedSeparatorOrDot(seg) {
		return false
	}
	decoded, err := url.PathUnescape(seg)
	if err != nil || strings.TrimSpace(decoded) == "" || decoded == "." || decoded == ".." {
		return false
	}
	return !strings.ContainsAny(decoded, "/\\") && !hasControlChar(decoded)
}

func hasEncodedSeparatorOrDot(s string) bool {
	lower := strings.ToLower(s)
	return strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%2e")
}

func hasUnsafeURLChars(s string) bool {
	for _, r := range s {
		if r <= 0x20 || r == 0x7f || r == '\\' {
			return true
		}
	}
	return false
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func verifyAudiobookshelfConnectionTx(ctx context.Context, tx *sql.Tx, userID, canonicalServerURL string) error {
	var connServerURL string
	err := tx.QueryRowContext(ctx, `
		SELECT server_url FROM audiobookshelf_connections WHERE user_id = ?
	`, userID).Scan(&connServerURL)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("audiobookshelf connection for user %q: %w", userID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("load audiobookshelf connection: %w", err)
	}
	if connServerURL != canonicalServerURL {
		return conflictError("audiobookshelf connection server URL changed; snapshot is stale")
	}
	return nil
}

type audiobookObservation struct {
	copyID string
	workID string
}

func loadUserAudiobookObservationsTx(ctx context.Context, tx *sql.Tx, userID string) (map[string]audiobookObservation, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT o.copy_id, c.work_id, c.audiobookshelf_url
		FROM audiobookshelf_copy_observations o
		JOIN copies c ON c.id = o.copy_id
		WHERE o.user_id = ?
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("list audiobook copy observations: %w", err)
	}
	out := make(map[string]audiobookObservation)
	for rows.Next() {
		var obs audiobookObservation
		var itemURL string
		if err := rows.Scan(&obs.copyID, &obs.workID, &itemURL); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan audiobook copy observation: %w", err)
		}
		out[itemURL] = obs
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate audiobook copy observations: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close audiobook copy observations: %w", err)
	}
	return out, nil
}

func (s *Store) reconcileObservedItemsTx(
	ctx context.Context,
	tx *sql.Tx,
	userID string,
	items []AudiobookInventoryItem,
	existingByURL map[string]audiobookObservation,
	now int64,
) (map[string]struct{}, bool, int, error) {
	keep := make(map[string]struct{}, len(items))
	changed := false
	skipped := 0
	for _, item := range items {
		obs, ok := existingByURL[item.ItemURL]
		copyID, workID, created := obs.copyID, obs.workID, false
		if !ok {
			var err error
			copyID, workID, created, err = s.ensureManagedAudiobookCopyTx(ctx, tx, item, now)
			if errors.Is(err, ErrWorkLimit) {
				skipped++
				continue
			}
			if err != nil {
				return nil, false, 0, err
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO audiobookshelf_copy_observations (user_id, copy_id)
				VALUES (?, ?)
				ON CONFLICT(user_id, copy_id) DO NOTHING
			`, userID, copyID); err != nil {
				return nil, false, 0, fmt.Errorf("insert audiobook copy observation: %w", err)
			}
		}
		backfilled, err := s.backfillWorkSeriesTx(ctx, tx, workID, item.Series, now)
		if err != nil {
			return nil, false, 0, err
		}
		keep[copyID] = struct{}{}
		changed = changed || created || backfilled
	}
	return keep, changed, skipped, nil
}

// managedAudiobookCopyLookupSQL repeats the idx_copies_audiobookshelf_url predicate so SQLite can use the partial unique index.
const managedAudiobookCopyLookupSQL = `SELECT id, work_id FROM copies WHERE audiobookshelf_url = ? AND audiobookshelf_url != ''`

func (s *Store) ensureManagedAudiobookCopyTx(
	ctx context.Context,
	tx *sql.Tx,
	item AudiobookInventoryItem,
	now int64,
) (string, string, bool, error) {
	var copyID, workID string
	err := tx.QueryRowContext(ctx, managedAudiobookCopyLookupSQL, item.ItemURL).Scan(&copyID, &workID)
	if err == nil {
		return copyID, workID, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", "", false, fmt.Errorf("lookup managed audiobook copy: %w", err)
	}
	var authors []string
	if author := strings.TrimSpace(item.Author); author != "" {
		authors = []string{author}
	}
	workID, editionID, _, err := s.matchOrCreateWorkTx(ctx, tx, CreateWorkInput{
		Title:   item.Title,
		Authors: authors,
		ISBN:    item.ISBN,
		ASIN:    item.ASIN,
		Format:  "audiobook",
	}, "pending", now)
	if err != nil {
		return "", "", false, fmt.Errorf("match audiobook inventory work: %w", err)
	}
	var edNull sql.NullString
	if editionID != "" {
		edNull = sql.NullString{String: editionID, Valid: true}
	}
	copyID = db.NewID()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO copies (id, work_id, edition_id, format, quantity, owner_user_id, lent_to, notes, acquired_at, source, audiobookshelf_url, created_at, updated_at)
		VALUES (?, ?, ?, 'audiobook', 1, NULL, '', '', '', 'audiobookshelf', ?, ?, ?)
	`, copyID, workID, edNull, item.ItemURL, now, now)
	if err != nil {
		return "", "", false, fmt.Errorf("insert managed audiobook copy: %w", err)
	}
	return copyID, workID, true, nil
}

func retireStaleObservationsTx(
	ctx context.Context,
	tx *sql.Tx,
	userID string,
	existingByURL map[string]audiobookObservation,
	keepCopyIDs map[string]struct{},
) (bool, error) {
	pruned := false
	for _, obs := range existingByURL {
		copyID := obs.copyID
		if _, keep := keepCopyIDs[copyID]; keep {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM audiobookshelf_copy_observations WHERE user_id = ? AND copy_id = ?
		`, userID, copyID); err != nil {
			return false, fmt.Errorf("delete stale audiobook observation: %w", err)
		}
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM copies WHERE id = ?`, copyID).Scan(&exists); err != nil {
			return false, fmt.Errorf("check pruned audiobook copy: %w", err)
		}
		if exists == 0 {
			pruned = true
		}
	}
	return pruned, nil
}
