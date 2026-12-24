package library

import (
	"strings"

	"github.com/jduncan-rva/onshelf/internal/db"
)

// textSearchClauses builds one WHERE clause per sanitized FTS prefix term so
// every term must match either the shared catalog index (title, authors,
// series, identifiers) or the requesting user's own tags. Other users' tags
// are never consulted.
func textSearchClauses(userID, raw string) ([]string, []any) {
	terms := firstN(strings.Fields(db.FTSQuery(raw)), maxQueryTerms)
	where := make([]string, 0, len(terms))
	args := make([]any, 0, 3*len(terms))
	for _, term := range terms {
		where = append(where, `(w.id IN (SELECT work_id FROM works_fts WHERE works_fts MATCH ?)
			OR w.id IN (SELECT work_id FROM user_tags_fts WHERE user_tags_fts MATCH ? AND user_id = ?))`)
		args = append(args, term, term, userID)
	}
	return where, args
}
