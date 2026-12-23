package library

import (
	"context"
	"testing"
)

func TestCheckSeriesContext(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	pos := func(v float64) *float64 { return &v }
	create := func(user, title, series string, position *float64, owned bool) {
		t.Helper()
		if _, err := s.CreateWork(ctx, user, CreateWorkInput{Title: title, SeriesName: series, SeriesPosition: position, Owned: owned, Status: "tbr"}); err != nil {
			t.Fatal(err)
		}
	}
	// Household-owned volumes 1, 3, 4.5 and 6; Bob's copies count for everyone.
	create(alice, "Alpha One", "Foundation", pos(1), true)
	create(bob, "Gamma Three", "Foundation", pos(3), true)
	create(alice, "Fractional Volume", "Foundation", pos(4.5), true)
	create(alice, "Zeta Six", "Foundation", pos(6), true)
	create(alice, "Beta Two", "Foundation", pos(2), false)
	create(alice, "Duplicate Three", "Foundation", pos(3), false)
	create(alice, "Eta Seven", "Foundation", pos(7), false)
	create(alice, "Half Five", "Foundation", pos(5.5), false)
	create(alice, "Unknown Volume", "Foundation", nil, false)
	create(alice, "Lonely Start", "Solo", pos(1), false)

	for _, tc := range []struct {
		q      string
		owned  int
		gap    bool
		absent bool
	}{
		{q: "Beta Two", owned: 3, gap: true},
		{q: "Gamma Three", owned: 3, gap: true},     // the checked volume itself is owned
		{q: "Duplicate Three", owned: 3, gap: true}, // slot already owned by another volume
		{q: "Eta Seven", owned: 3},                  // beyond the owned range
		{q: "Half Five", owned: 3},                  // fractional position
		{q: "Unknown Volume", owned: 3},             // unknown position
		{q: "Lonely Start", absent: true},
	} {
		c, err := s.CheckBook(ctx, alice, tc.q, nil)
		if err != nil || c.Work == nil {
			t.Fatalf("%s: %+v %v", tc.q, c, err)
		}
		sc := c.SeriesContext
		if tc.absent {
			if sc != nil {
				t.Fatalf("%s: unexpected series context %+v", tc.q, sc)
			}
			continue
		}
		if sc == nil || sc.Name != "Foundation" || sc.OwnedVolumes != tc.owned || sc.FillsGap != tc.gap {
			t.Fatalf("%s: series context %+v", tc.q, sc)
		}
		if c.Headline != "Not owned · On your TBR" && tc.q != "Gamma Three" {
			t.Fatalf("%s: headline changed: %q", tc.q, c.Headline)
		}
	}

	// An unmatched upstream candidate uses its reported series identity.
	r := &recordingResolver{found: []CandidateBook{
		{Title: "Epsilon Quintet", SeriesName: "foundation", SeriesPosition: pos(5)},
		{Title: "Other Saga Book", SeriesName: "Unknown Saga", SeriesPosition: pos(2)},
	}}
	c, err := s.CheckBook(ctx, alice, "epsilon quintet", r)
	if err != nil || len(c.Candidates) != 2 {
		t.Fatalf("candidates: %+v %v", c, err)
	}
	if sc := c.Candidates[0].SeriesContext; sc == nil || sc.OwnedVolumes != 3 || !sc.FillsGap || sc.PositionLabel != "5" || c.SeriesContext == nil {
		t.Fatalf("candidate series context: %+v", sc)
	}
	if c.Candidates[1].SeriesContext != nil {
		t.Fatalf("unknown series context: %+v", c.Candidates[1].SeriesContext)
	}
}
