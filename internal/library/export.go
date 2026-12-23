package library

import "context"

// ExportWorks returns full details for every work visible to userID (caller-owned
// copy, caller user_books, read_runs or Up Next entry), ordered by sort title. Personal
// state is loaded for the caller only.
func (s *Store) ExportWorks(ctx context.Context, userID string) ([]WorkDetail, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT w.id FROM works w WHERE `+visibleWork+` ORDER BY w.sort_title, w.id`, userID, userID, userID, userID)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]WorkDetail, 0, len(ids))
	for _, id := range ids {
		d, err := s.GetWork(ctx, userID, id)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, nil
}
