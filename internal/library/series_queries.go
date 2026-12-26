package library

import (
	"context"
	"database/sql"
)

// ListSeries returns every series with at least one work visible to the caller.
func (s *Store) ListSeries(ctx context.Context, userID string) ([]SeriesDetail, error) {
	return s.visibleSeries(ctx, userID, "", nil)
}

func (s *Store) GetSeries(ctx context.Context, userID, seriesID string) (*SeriesDetail, error) {
	if seriesID == "" {
		return nil, ErrNotFound
	}
	out, err := s.visibleSeries(ctx, userID, seriesID, nil)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return &out[0], nil
}

// visibleSeries loads visible membership for one series (or the given IDs, or
// all when both are empty) in a single query, then hydrates distinct works together.
func (s *Store) visibleSeries(ctx context.Context, userID, seriesID string, seriesIDs []string) ([]SeriesDetail, error) {
	filter, args := "", []any{userID, userID, userID, userID}
	if seriesID != "" {
		filter, args = " AND se.id = ?", append(args, seriesID)
	} else if len(seriesIDs) > 0 {
		in, idArgs := idList(seriesIDs)
		filter, args = " AND se.id IN ("+in+")", append(args, idArgs...)
	}
	out := make([]SeriesDetail, 0)
	err := s.eachRow(ctx, `
		SELECT `+workSummaryColumns+`, ws.position, ws.position_label, se.id, se.name, se.bibliography_status
		FROM work_series ws
		JOIN series se ON se.id = ws.series_id
		JOIN works w ON w.id = ws.work_id
		WHERE `+visibleWork+filter+`
		ORDER BY se.name COLLATE NOCASE ASC, se.id ASC,
		         (CASE WHEN ws.position IS NULL THEN 1 ELSE 0 END), ws.position ASC, w.sort_title ASC, w.id ASC
	`, args, func(rows *sql.Rows) error {
		var id, name, bibStatus string
		var se SeriesEntry
		if err := scanWorkSummary(rows, &se.Work, &se.Position, &se.PositionLabel, &id, &name, &bibStatus); err != nil {
			return err
		}
		if se.PositionLabel == "" {
			se.PositionLabel = formatPositionLabel(se.Position)
		}
		if len(out) == 0 || out[len(out)-1].ID != id {
			out = append(out, SeriesDetail{ID: id, Name: name, BibliographyStatus: bibStatus, Entries: make([]SeriesEntry, 0)})
		}
		sd := &out[len(out)-1]
		sd.Entries = append(sd.Entries, se)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := s.finishSeriesDetails(ctx, userID, out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) finishSeriesDetails(ctx context.Context, userID string, out []SeriesDetail) error {
	var works []*WorkSummary
	for i := range out {
		for j := range out[i].Entries {
			works = append(works, &out[i].Entries[j].Work)
		}
	}
	if err := s.hydrateSummaries(ctx, userID, works); err != nil {
		return err
	}
	for i := range out {
		summarizeSeries(&out[i])
	}
	return s.attachMissingVolumes(ctx, out)
}
