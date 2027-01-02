package library

import "context"

// ListTags returns distinct visible work counts across the union of shared
// catalog index tags and the caller's own personal tags (optionally scoped by
// ownership and reading_state). Other members' personal tags are never read.
func (s *Store) ListTags(ctx context.Context, userID string, scope FacetScope) ([]LabelCount, error) {
	where, args, err := scopedVisibleWorkClauses(userID, scope)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		WITH scoped AS (
			SELECT w.id, w.index_tags_json
			FROM works w
			WHERE `+where+`
		)
		SELECT MIN(label) AS label, COUNT(DISTINCT work_id) AS count
		FROM (
			SELECT w.id AS work_id, trim(t.value) AS label
			FROM scoped w, json_each(w.index_tags_json) t
			WHERE trim(t.value) != ''
			UNION ALL
			SELECT ub.work_id AS work_id, trim(tag.value) AS label
			FROM user_books ub
			JOIN scoped w ON w.id = ub.work_id, json_each(ub.tags_json) tag
			WHERE ub.user_id = ? AND trim(tag.value) != ''
		)
		GROUP BY onshelf_lower(label)
		ORDER BY count DESC, onshelf_lower(MIN(label)) ASC
	`, append(args, userID)...)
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
