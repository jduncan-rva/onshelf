package library

import (
	"context"
	"database/sql"
	"errors"
	"math"
)

// checkSeriesContext describes the caller's other owned volumes in the
// series of the matched work, or else of an unmatched candidate whose series
// name exactly names a catalog series. It returns nil when no other volume is
// owned.
func (s *Store) checkSeriesContext(ctx context.Context, userID string, work *WorkDetail, cand *CandidateBook) (*SeriesContext, error) {
	var (
		refs      []SeriesRef
		selfID    string
		selfOwned bool
	)
	switch {
	case work != nil:
		refs, selfID, selfOwned = work.Series, work.ID, work.Owned
	case cand != nil && NormalizeText(cand.SeriesName) != "":
		ref := SeriesRef{Position: cand.SeriesPosition}
		err := s.db.QueryRowContext(ctx, `SELECT id, name FROM series WHERE normalized_name = ?`, NormalizeText(cand.SeriesName)).Scan(&ref.ID, &ref.Name)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		refs = []SeriesRef{ref}
	}
	for _, ref := range refs {
		sc, err := s.seriesContext(ctx, userID, ref, selfID, selfOwned)
		if err != nil || sc != nil {
			return sc, err
		}
	}
	return nil, nil
}

func (s *Store) seriesContext(ctx context.Context, userID string, ref SeriesRef, selfID string, selfOwned bool) (*SeriesContext, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT ws.position FROM work_series ws
		WHERE ws.series_id = ? AND ws.work_id != ? AND EXISTS (SELECT 1 FROM copies c WHERE c.work_id = ws.work_id AND `+ownedCopy+`)
	`, ref.ID, selfID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sc := &SeriesContext{SeriesID: ref.ID, Name: ref.Name, Position: ref.Position, PositionLabel: ref.PositionLabel}
	if sc.PositionLabel == "" {
		sc.PositionLabel = formatPositionLabel(ref.Position)
	}
	ownedSlots := make(map[int]bool)
	maxOwned := 0
	for rows.Next() {
		var pos *float64
		if err := rows.Scan(&pos); err != nil {
			return nil, err
		}
		sc.OwnedVolumes++
		if slot, ok := integerSlot(pos); ok {
			ownedSlots[slot] = true
			maxOwned = max(maxOwned, slot)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if sc.OwnedVolumes == 0 {
		return nil, nil
	}
	if slot, ok := integerSlot(ref.Position); ok && !selfOwned {
		sc.FillsGap = slot < maxOwned && !ownedSlots[slot]
	}
	return sc, nil
}

// integerSlot reports a whole-number series position within 1..maxGapPosition.
func integerSlot(pos *float64) (int, bool) {
	if pos == nil || *pos < 1 || *pos > maxGapPosition || math.Floor(*pos) != *pos {
		return 0, false
	}
	return int(*pos), true
}
