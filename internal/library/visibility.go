package library

import (
	"context"
	"database/sql"
	"errors"
)

// copyOwners uses copies alias c. A managed copy belongs only to
// observing accounts; manual copies belong only to their named owner.
const copyOwners = `(SELECT c.owner_user_id WHERE c.audiobookshelf_url = ''
    UNION ALL SELECT o.user_id FROM audiobookshelf_copy_observations o WHERE o.copy_id = c.id AND c.audiobookshelf_url != '')`
const ownedCopy = `? IN ` + copyOwners
const ownedWork = `EXISTS (SELECT 1 FROM copies c WHERE c.work_id = w.id AND ` + ownedCopy + `)`

// visibleWork is the caller's library boundary. Bind the caller ID four times.
// Catalog matching for creation/import deliberately does not use this predicate.
const visibleWork = `(` + ownedWork + `
    OR EXISTS (SELECT 1 FROM user_books ub WHERE ub.work_id = w.id AND ub.user_id = ?)
    OR EXISTS (SELECT 1 FROM read_runs rr WHERE rr.work_id = w.id AND rr.user_id = ?)
    OR EXISTS (SELECT 1 FROM user_up_next uun WHERE uun.work_id = w.id AND uun.user_id = ?))`

const familyOwnedWork = `EXISTS (SELECT 1 FROM copies c JOIN users u ON u.id IN ` + copyOwners + ` WHERE c.work_id = w.id)`

func checkVisibility(family bool) string {
	if family {
		return "(" + visibleWork + " OR " + familyOwnedWork + ")"
	}
	return visibleWork
}

func (s *Store) visibleCatalogTotals(ctx context.Context, userID string, summary *StatsSummary) error {
	return s.db.QueryRowContext(ctx, `
		WITH visible AS (SELECT w.id FROM works w WHERE `+visibleWork+`)
		SELECT (SELECT COUNT(*) FROM visible),
		       (SELECT COUNT(DISTINCT author_id) FROM work_authors WHERE work_id IN (SELECT id FROM visible)),
		       (SELECT COUNT(DISTINCT series_id) FROM work_series WHERE work_id IN (SELECT id FROM visible))
	`, userID, userID, userID, userID).Scan(&summary.TotalWorks, &summary.TotalAuthors, &summary.TotalSeries)
}

// visibleCheckWork loads the work as the caller sees it. An empty workID or a
// work neither visible to the caller nor owned by someone else yields (nil, nil).
func (s *Store) visibleCheckWork(ctx context.Context, userID, workID string) (*WorkDetail, error) {
	if workID == "" {
		return nil, nil
	}
	detail, err := s.getWork(ctx, userID, workID, true)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return detail, err
}

// fillVerdict sets v from the visible match detail (nil for no or an
// invisible match). No personal information about other members is attached
// except the actual other owners’ minimal summaries. For unowned misses,
// OpenWarnings dataset rows are overlaid using cand and fallback without
// exposing any hidden work's local rows.
func (s *Store) fillVerdict(ctx context.Context, userID string, detail *WorkDetail, by string, cand *CandidateBook, fallback OpenWarningsQuery, v *CheckVerdict) error {
	*v = CheckVerdict{
		MatchedBy:            "none",
		Verdict:              "not_in_library",
		Headline:             "Not in your library",
		ContentWarnings:      []ContentWarning{},
		ContentWarningStatus: ContentWarningStatusUnreviewed,
	}
	var err error
	if v.SeriesContext, err = s.checkSeriesContext(ctx, userID, detail, cand); err != nil {
		return err
	}
	if detail == nil {
		q := openWarningsQueryForCandidate(cand, fallback)
		if q.ISBN13 == "" && q.ISBN10 == "" && q.OpenLibraryWorkID == "" && q.Title == "" {
			return nil
		}
		ow, err := s.lookupOpenWarnings(ctx, q)
		if err != nil {
			return err
		}
		v.ContentWarnings, v.ContentWarningStatus = mergeContentWarnings("", nil, nil, ow, s.activeTaxonomy())
		return nil
	}
	v.Work = detail
	v.MatchedBy = by
	v.Verdict, v.Headline = verdictForOwnership(detail.Owned, detail.OwnedFormats, detail.UserStatus)
	v.ContentWarnings = detail.ContentWarnings
	if v.ContentWarnings == nil {
		v.ContentWarnings = []ContentWarning{}
	}
	v.ContentWarningStatus = detail.ContentWarningStatus
	if v.ContentWarningStatus == "" {
		v.ContentWarningStatus = deriveContentWarningStatus(v.ContentWarnings, nil)
	}
	v.HouseholdActivity, err = s.householdReadSummaries(ctx, userID, detail.ID)
	return err
}

func (s *Store) householdReadSummaries(ctx context.Context, userID, workID string) ([]MemberSummary, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT u.id, u.display_name,
		       CASE WHEN EXISTS (SELECT 1 FROM user_books ub WHERE ub.work_id = ? AND ub.user_id = u.id AND ub.status = 'read')
		              OR EXISTS (SELECT 1 FROM read_runs rr WHERE rr.work_id = ? AND rr.user_id = u.id AND rr.status = 'finished')
		            THEN 'read' ELSE 'unread' END,
               c.format
        FROM users u JOIN copies c ON c.work_id = ? AND u.id IN `+copyOwners+`
        WHERE u.id != ?
        GROUP BY u.id, c.format
		ORDER BY u.display_name ASC, u.id ASC, c.format ASC
	`, workID, workID, workID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]MemberSummary, 0)
	for rows.Next() {
		var member MemberSummary
		var format string
		if err := rows.Scan(&member.UserID, &member.DisplayName, &member.Status, &format); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].UserID != member.UserID {
			out = append(out, member)
		}
		out[len(out)-1].OwnedFormats = append(out[len(out)-1].OwnedFormats, format)
	}
	return out, rows.Err()
}

// summarizeSeries derives counts and gap positions from the hydrated,
// visibility-filtered entries rather than from the shared series catalog.
func summarizeSeries(sd *SeriesDetail) {
	for _, entry := range sd.Entries {
		if entry.Work.Owned {
			sd.OwnedBooks++
		}
		if entry.Work.UserStatus == "read" {
			sd.ReadBooks++
		}
	}
	sd.TotalBooks = len(sd.Entries)
	sd.MissingPositions = missingSeriesPositions(sd.Entries)
}

const maxGapPosition = 1000

func missingSeriesPositions(entries []SeriesEntry) []int {
	present := make(map[int]bool)
	maxPosition := 0
	for _, entry := range entries {
		if slot, ok := integerSlot(entry.Position); ok {
			present[slot] = true
			maxPosition = max(maxPosition, slot)
		}
	}
	missing := make([]int, 0)
	for n := 1; n <= maxPosition; n++ {
		if !present[n] {
			missing = append(missing, n)
		}
	}
	return missing
}

func requireVisibleWork(ctx context.Context, q rowQuerier, userID, workID string) error {
	var id string
	err := q.QueryRowContext(ctx, `SELECT w.id FROM works w WHERE w.id = ? AND `+visibleWork, workID, userID, userID, userID, userID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// requireAttachableWork returns ErrNotFound unless the work exists and is
// either visible to the caller or owned by a household member, so works found
// via CheckBook stay attachable while other users' private works do not.
func requireAttachableWork(ctx context.Context, q rowQuerier, userID, workID string) error {
	var id string
	err := q.QueryRowContext(ctx, `SELECT w.id FROM works w WHERE w.id = ? AND `+checkVisibility(true), workID, userID, userID, userID, userID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func deleteReaderWork(ctx context.Context, tx *sql.Tx, userID, workID string) error {
	for _, stmt := range []string{
		`DELETE FROM copies WHERE owner_user_id = ? AND work_id = ? AND audiobookshelf_url = ''`,
		`DELETE FROM audiobookshelf_copy_observations WHERE user_id = ? AND copy_id IN (SELECT id FROM copies WHERE work_id = ?)`,
		`DELETE FROM user_books WHERE user_id = ? AND work_id = ?`,
		`DELETE FROM read_runs WHERE user_id = ? AND work_id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, stmt, userID, workID); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM user_up_next WHERE user_id = ? AND work_id = ?`, userID, workID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	return compactQueue(ctx, tx, userID)
}
