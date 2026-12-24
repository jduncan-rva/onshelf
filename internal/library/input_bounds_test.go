package library

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

func TestInputBounds(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx := context.Background()
	u, err := auth.NewStore(conn).SetupAdmin(ctx, "a@example.test", "A", "password123")
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn, filepath.Join(dir, "covers"))
	w, err := store.CreateWork(ctx, u.ID, CreateWorkInput{Title: "Dune", Authors: []string{"Frank Herbert"}, Owned: true})
	if err != nil {
		t.Fatal(err)
	}

	for name, q := range map[string]string{
		"long":  strings.Repeat("a", 10000),
		"terms": strings.TrimSpace(strings.Repeat("dune ", 1000)),
		"typo":  "dnue " + strings.Repeat("x ", 1000),
	} {
		if _, _, err := store.ListWorks(ctx, u.ID, ListFilter{Query: q}); err != nil {
			t.Errorf("%s query: %v", name, err)
		}
	}

	many := make([]string, 21)
	for i := range many {
		many[i] = fmt.Sprintf("v%d", i)
	}
	for name, f := range map[string]ListFilter{"genres": {Genres: many}, "tags": {Tags: many}} {
		if _, _, err := store.ListWorks(ctx, u.ID, f); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: got %v, want ErrInvalidInput", name, err)
		}
	}
	if _, _, err := store.ListWorks(ctx, u.ID, ListFilter{Genres: many[:20], Tags: many[:20]}); err != nil {
		t.Errorf("20 filters: %v", err)
	}

	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		v := v
		if _, err := store.UpsertUserState(ctx, u.ID, w.ID, UserStateInput{Rating: &v}); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("rating %v: got %v", v, err)
		}
		if _, _, err := store.ListWorks(ctx, u.ID, ListFilter{MinRating: &v}); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("min_rating %v: got %v", v, err)
		}
	}
}
