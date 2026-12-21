package library

import "context"

// ListTags returns the caller's current personal tags, counted by distinct work.
func (s *Store) ListTags(ctx context.Context, userID string) ([]LabelCount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT MIN(trim(tag.value)) AS label, COUNT(DISTINCT ub.work_id) AS count
 FROM user_books ub, json_each(ub.tags_json) tag
 WHERE ub.user_id = ? AND trim(tag.value) != ''
 GROUP BY lower(trim(tag.value))
 ORDER BY count DESC, label ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LabelCount, 0)
	for rows.Next() {
		var item LabelCount
		if err := rows.Scan(&item.Label, &item.Count); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
