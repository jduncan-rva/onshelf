package library

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateImpression(t *testing.T) {
	t.Parallel()
	str := func(s string) *string { return &s }
	for _, tc := range []struct {
		name, status string
		i            Impression
	}{
		{"summary", "read", Impression{Summary: strings.Repeat("é", 141)}},
		{"mood enum", "read", Impression{Moods: []string{"custom"}}},
		{"mood count", "read", Impression{Moods: []string{"sad", "dark", "hopeful", "funny"}}},
		{"mood duplicate", "read", Impression{Moods: []string{"sad", "sad"}}},
		{"pace", "read", Impression{Pace: str("quick")}},
		{"worked enum", "read", Impression{Worked: []string{"custom"}}},
		{"dragged enum", "read", Impression{Dragged: []string{"custom"}}},
		{"worked count", "read", Impression{Worked: []string{"plot", "writing", "pacing", "ending"}}},
		{"dragged count", "read", Impression{Dragged: []string{"plot", "writing", "pacing", "ending"}}},
		{"disjoint", "read", Impression{Worked: []string{"plot"}, Dragged: []string{"plot"}}},
		{"reason status", "read", Impression{DNFReason: str("wrong_time")}},
		{"reason enum", "dnf", Impression{DNFReason: str("other")}},
		{"keep enum", "read", Impression{Keep: str("other")}},
		{"keep dnf", "dnf", Impression{Keep: str("reread")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateImpression(&tc.i, tc.status); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("got %v", err)
			}
		})
	}
	if err := ValidateImpression(&Impression{Summary: strings.Repeat("é", 140), Moods: []string{"sad", "dark", "hopeful"}, Worked: []string{"plot"}, Dragged: []string{"ending"}, Pace: str("fast"), DNFReason: str("narration"), Keep: str("unhaul")}, "dnf"); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyImpressionRetainsOverflowAfterManualEdit(t *testing.T) {
	t.Parallel()
	i, o := LegacyImpression([]string{" SAD ", "dark", "sad", "hopeful", "Funny", "Custom"}, "Custom Pace")
	if i == nil || o == nil || strings.Join(i.Moods, ",") != "sad,dark,hopeful" || strings.Join(o.Moods, ",") != "Funny,Custom" || i.Pace != nil || o.Pace == nil || *o.Pace != "Custom Pace" {
		t.Fatalf("impression %+v overflow %+v", i, o)
	}
	pace := "fast"
	b := UserBook{Impression: &Impression{Moods: []string{"sad"}, Pace: &pace}, ImpressionOverflow: o}
	moods, exportedPace := b.LegacyMoodPace()
	if strings.Join(moods, ",") != "sad,Funny,Custom" || exportedPace != "fast, Custom Pace" {
		t.Fatalf("exported %v %q", moods, exportedPace)
	}
}
