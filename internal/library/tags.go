package library

import "context"

// ListTags returns distinct visible work counts across the union of shared
// catalog index tags and the caller's own personal tags. Other members'
// personal tags are never read.
func (s *Store) ListTags(ctx context.Context, userID string) ([]LabelCount, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT MIN(label) AS label, COUNT(DISTINCT work_id) AS count
		FROM (
			SELECT w.id AS work_id, trim(t.value) AS label
			FROM works w, json_each(w.index_tags_json) t
			WHERE `+visibleWork+` AND trim(t.value) != ''
			UNION ALL
			SELECT ub.work_id AS work_id, trim(tag.value) AS label
			FROM user_books ub, json_each(ub.tags_json) tag
			WHERE ub.user_id = ? AND trim(tag.value) != ''
		)
		GROUP BY lower(label)
		ORDER BY count DESC, label ASC
	`, userID, userID, userID, userID, userID)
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
