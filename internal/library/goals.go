package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

type ReadingGoal struct {
	Year           string `json:"year"`
	Books          *int   `json:"books,omitempty"`
	Pages          *int   `json:"pages,omitempty"`
	ListeningHours *int   `json:"listening_hours,omitempty"`
}
type ReadingGoalInput struct {
	Books          *int `json:"books,omitempty"`
	Pages          *int `json:"pages,omitempty"`
	ListeningHours *int `json:"listening_hours,omitempty"`
}

func validGoalYear(year string) bool {
	if len(year) != 4 {
		return false
	}
	for _, c := range year {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
func (s *Store) SetReadingGoal(ctx context.Context, userID, year string, in ReadingGoalInput) (*ReadingGoal, error) {
	if !validGoalYear(year) {
		return nil, fmt.Errorf("%w: year must be four digits", ErrInvalidInput)
	}
	if in.Books == nil && in.Pages == nil && in.ListeningHours == nil {
		return nil, fmt.Errorf("%w: at least one target is required", ErrInvalidInput)
	}
	for _, target := range []*int{in.Books, in.Pages, in.ListeningHours} {
		if target != nil && *target <= 0 {
			return nil, fmt.Errorf("%w: targets must be positive", ErrInvalidInput)
		}
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO reading_goals (user_id, year, books, pages, listening_hours, updated_at) VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(user_id, year) DO UPDATE SET books=excluded.books, pages=excluded.pages, listening_hours=excluded.listening_hours, updated_at=excluded.updated_at`, userID, year, in.Books, in.Pages, in.ListeningHours, s.now().Unix())
	if err != nil {
		return nil, fmt.Errorf("set reading goal: %w", err)
	}
	return &ReadingGoal{Year: year, Books: in.Books, Pages: in.Pages, ListeningHours: in.ListeningHours}, nil
}
func (s *Store) DeleteReadingGoal(ctx context.Context, userID, year string) error {
	if !validGoalYear(year) {
		return fmt.Errorf("%w: year must be four digits", ErrInvalidInput)
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM reading_goals WHERE user_id = ? AND year = ?`, userID, year)
	if err != nil {
		return fmt.Errorf("delete reading goal: %w", err)
	}
	return nil
}
func (s *Store) readingGoal(ctx context.Context, userID, year string) (*ReadingGoal, error) {
	goal := &ReadingGoal{Year: year}
	err := s.db.QueryRowContext(ctx, `SELECT books, pages, listening_hours FROM reading_goals WHERE user_id = ? AND year = ?`, userID, year).Scan(&goal.Books, &goal.Pages, &goal.ListeningHours)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read reading goal: %w", err)
	}
	return goal, nil
}
