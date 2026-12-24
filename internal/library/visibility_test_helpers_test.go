package library

import "testing"

// revealTo makes an unowned work visible to userID (an empty personal entry),
// the precondition for attaching personal state or runs to it.
func revealTo(t testing.TB, s *Store, userID, workID string) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO user_books (user_id, work_id, status, date_added, updated_at) VALUES (?, ?, 'none', '2025-01-01', 0)`, userID, workID); err != nil {
		t.Fatal(err)
	}
}
