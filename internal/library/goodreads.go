package library

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

type goodreadsExistingRun struct {
	id         string
	finishedAt string
	createdAt  int64
}

type goodreadsSnapshot struct {
	dated   *ReadRunInput
	undated []ReadRunInput
	count   int
}

type goodreadsUpdate struct {
	id         string
	finishedAt string
	sourceKey  string
}

type goodreadsPlan struct {
	update  *goodreadsUpdate
	inserts []ReadRunInput
}

// ReconcileGoodreadsRuns reconciles a user's keyed Goodreads finished read runs
// for workID against a normalized Goodreads snapshot in one transaction.
// It returns the number of newly inserted runs.
func (s *Store) ReconcileGoodreadsRuns(ctx context.Context, userID, workID string, requested []ReadRunInput) (int, error) {
	if len(requested) == 0 {
		return 0, nil
	}
	snap, err := parseGoodreadsSnapshot(requested)
	if err != nil {
		return 0, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	existing, occupied, editedDated, err := listGoodreadsKeyedRunsTx(ctx, tx, userID, workID)
	if err != nil {
		return 0, err
	}
	plan := planGoodreadsReconciliation(existing, occupied, editedDated, snap)
	if plan.update == nil && len(plan.inserts) == 0 {
		return 0, nil
	}
	if err := s.applyGoodreadsPlanTx(ctx, tx, userID, workID, plan); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(plan.inserts), nil
}

func parseGoodreadsSnapshot(requested []ReadRunInput) (goodreadsSnapshot, error) {
	snap := goodreadsSnapshot{count: len(requested)}
	for _, raw := range requested {
		status := strings.TrimSpace(raw.Status)
		if status == "" {
			status = "finished"
		}
		if status != "finished" {
			return goodreadsSnapshot{}, fmt.Errorf("%w: goodreads reconciliation requires finished runs", ErrInvalidInput)
		}
		key := strings.TrimSpace(raw.SourceKey)
		if key == "" {
			return goodreadsSnapshot{}, fmt.Errorf("%w: goodreads run source_key is required", ErrInvalidInput)
		}
		run := ReadRunInput{
			Format:     raw.Format,
			Status:     "finished",
			FinishedAt: strings.TrimSpace(raw.FinishedAt),
			Source:     "goodreads",
			SourceKey:  key,
		}
		if run.FinishedAt != "" {
			if snap.dated != nil {
				return goodreadsSnapshot{}, fmt.Errorf("%w: goodreads snapshot accepts at most one dated run", ErrInvalidInput)
			}
			r := run
			snap.dated = &r
		} else {
			snap.undated = append(snap.undated, run)
		}
	}
	return snap, nil
}

// listGoodreadsKeyedRunsTx returns the user's finished keyed Goodreads runs for
// workID (eligible for count reconciliation and in-place dating) plus every key
// occupied by a keyed Goodreads run for this user and work, and the number
// of dated runs the user has since edited to a non-finished status.
func listGoodreadsKeyedRunsTx(ctx context.Context, tx *sql.Tx, userID, workID string) ([]goodreadsExistingRun, map[string]bool, int, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT id, status, finished_at, source_key, created_at
		FROM read_runs
		WHERE user_id = ? AND work_id = ? AND source = 'goodreads' AND source_key != ''
		ORDER BY created_at ASC, id ASC
	`, userID, workID)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("list goodreads runs: %w", err)
	}

	var finished []goodreadsExistingRun
	editedDated := 0
	occupied := map[string]bool{}
	for rows.Next() {
		var r goodreadsExistingRun
		var status, sourceKey string
		if err := rows.Scan(&r.id, &status, &r.finishedAt, &sourceKey, &r.createdAt); err != nil {
			_ = rows.Close()
			return nil, nil, 0, fmt.Errorf("scan goodreads run: %w", err)
		}
		occupied[sourceKey] = true
		if status == "finished" {
			finished = append(finished, r)
		} else if r.finishedAt != "" {
			editedDated++
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, nil, 0, fmt.Errorf("iterate goodreads runs: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, nil, 0, fmt.Errorf("close goodreads runs: %w", err)
	}
	return finished, occupied, editedDated, nil
}

// planGoodreadsReconciliation uses finished runs for fresh snapshots and
// never overwrites an occupied key. occupied is mutated.
func planGoodreadsReconciliation(existing []goodreadsExistingRun, occupied map[string]bool, editedDated int, snap goodreadsSnapshot) goodreadsPlan {
	var plan goodreadsPlan
	deficit := snap.count - len(existing)
	if snap.dated != nil {
		if occupied[snap.dated.SourceKey] {
			// A known Date Read can be a replay. Older dated runs still
			// represent their imported reads after a status correction,
			// even though they have no ordinal keys to block replacements.
			deficit -= editedDated
		} else {
			deficit = planGoodreadsDatedRun(&plan, existing, occupied, *snap.dated, deficit)
		}
	}
	if deficit > 0 {
		plan.inserts = appendUnusedUndatedRuns(plan.inserts, snap.undated, occupied, deficit)
	}
	return plan
}

// planGoodreadsDatedRun inserts a new dated run while there is a deficit; at zero
// deficit the count is unchanged, so an existing run is updated in place instead.
// A zero deficit with a dated run implies existing is non-empty (count >= 1).
func planGoodreadsDatedRun(plan *goodreadsPlan, existing []goodreadsExistingRun, occupied map[string]bool, dated ReadRunInput, deficit int) int {
	if deficit > 0 {
		plan.inserts = append(plan.inserts, dated)
		occupied[dated.SourceKey] = true
		return deficit - 1
	}
	if deficit == 0 {
		plan.update = &goodreadsUpdate{id: selectGoodreadsUpdateTarget(existing).id, finishedAt: dated.FinishedAt, sourceKey: dated.SourceKey}
	}
	return deficit
}

func appendUnusedUndatedRuns(dst, undated []ReadRunInput, occupied map[string]bool, deficit int) []ReadRunInput {
	for _, u := range undated {
		if deficit == 0 {
			break
		}
		if occupied[u.SourceKey] {
			continue
		}
		dst = append(dst, u)
		occupied[u.SourceKey] = true
		deficit--
	}
	return dst
}

// selectGoodreadsUpdateTarget picks the run to update in place when count is unchanged
// and a new Date Read arrives: the most recent dated completion if any dated completion
// exists, otherwise an undated completion. existing must be non-empty.
func selectGoodreadsUpdateTarget(existing []goodreadsExistingRun) goodreadsExistingRun {
	hasDated := false
	var bestDated goodreadsExistingRun
	var bestUndated goodreadsExistingRun
	for _, r := range existing {
		if r.finishedAt != "" {
			if !hasDated || isMoreRecentGoodreadsRun(r, bestDated) {
				bestDated = r
				hasDated = true
			}
			continue
		}
		bestUndated = r
	}
	if hasDated {
		return bestDated
	}
	return bestUndated
}

func isMoreRecentGoodreadsRun(a, b goodreadsExistingRun) bool {
	if a.finishedAt != b.finishedAt {
		return a.finishedAt > b.finishedAt
	}
	if a.createdAt != b.createdAt {
		return a.createdAt > b.createdAt
	}
	return a.id > b.id
}

func (s *Store) applyGoodreadsPlanTx(ctx context.Context, tx *sql.Tx, userID, workID string, plan goodreadsPlan) error {
	if u := plan.update; u != nil {
		res, err := tx.ExecContext(ctx, `
			UPDATE read_runs SET finished_at = ?, source_key = ?
			WHERE id = ? AND user_id = ?
		`, u.finishedAt, u.sourceKey, u.id, userID)
		if err != nil {
			return fmt.Errorf("update goodreads run: %w", err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return fmt.Errorf("update goodreads run: expected 1 row, affected %d", n)
		}
	}
	for _, in := range plan.inserts {
		r, err := s.newReadRun(userID, workID, in)
		if err != nil {
			return err
		}
		if err := insertReadRunTx(ctx, tx, r); err != nil {
			return fmt.Errorf("insert goodreads run: %w", err)
		}
	}
	return nil
}
