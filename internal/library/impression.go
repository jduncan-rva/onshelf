package library

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

type Impression struct {
	Summary   string   `json:"summary" jsonschema:"short personal summary (at most 140 characters)"`
	Moods     []string `json:"moods" jsonschema:"up to 3 unique StoryGraph moods: adventurous, challenging, dark, emotional, funny, hopeful, informative, inspiring, lighthearted, mysterious, reflective, relaxing, sad, tense"`
	Pace      *string  `json:"pace" jsonschema:"slow, medium, fast, or null"`
	Worked    []string `json:"worked" jsonschema:"up to 3 unique facets: writing, characters, plot, pacing, atmosphere, ending, ideas, narration; must not overlap dragged"`
	Dragged   []string `json:"dragged" jsonschema:"up to 3 unique facets: writing, characters, plot, pacing, atmosphere, ending, ideas, narration; must not overlap worked"`
	DNFReason *string  `json:"dnf_reason" jsonschema:"wrong_time, pacing, writing, characters, narration, lost_interest, content, or null; non-null only for dnf"`
	Keep      *string  `json:"keep" jsonschema:"reread, one_and_done, unhaul, or null; reread invalid for dnf"`
}

type ImpressionOverflow struct {
	Moods []string `json:"moods"`
	Pace  *string  `json:"pace"`
}

var canonicalMoods = strings.Fields("adventurous emotional dark funny hopeful informative inspiring lighthearted mysterious reflective relaxing sad tense challenging")
var canonicalFacets = strings.Fields("writing characters plot pacing atmosphere ending ideas narration")

var canonicalPaces = strings.Fields("slow medium fast")
var canonicalDNFReasons = strings.Fields("wrong_time pacing writing characters narration lost_interest content")
var canonicalKeeps = strings.Fields("reread one_and_done unhaul")

func validateChoices(name string, values, allowed []string) error {
	if len(values) > 3 {
		return fmt.Errorf("%w: impression %s allows at most 3 values", ErrInvalidInput, name)
	}
	for i, v := range values {
		if !slices.Contains(allowed, v) || slices.Contains(values[:i], v) {
			return fmt.Errorf("%w: invalid or duplicate impression %s value %q", ErrInvalidInput, name, v)
		}
	}
	return nil
}

func ValidateImpression(i *Impression, status string) error {
	if i == nil {
		return nil
	}
	if utf8.RuneCountInString(i.Summary) > 140 {
		return fmt.Errorf("%w: impression summary exceeds 140 characters", ErrInvalidInput)
	}
	for _, field := range []struct {
		name            string
		values, allowed []string
	}{
		{"moods", i.Moods, canonicalMoods}, {"worked", i.Worked, canonicalFacets}, {"dragged", i.Dragged, canonicalFacets},
	} {
		if err := validateChoices(field.name, field.values, field.allowed); err != nil {
			return err
		}
	}
	for _, v := range i.Worked {
		if slices.Contains(i.Dragged, v) {
			return fmt.Errorf("%w: impression worked and dragged must be disjoint", ErrInvalidInput)
		}
	}
	return validateImpressionDisposition(i, status)
}

func validateImpressionDisposition(i *Impression, status string) error {
	if i.Pace != nil && !slices.Contains(canonicalPaces, *i.Pace) {
		return fmt.Errorf("%w: invalid impression pace", ErrInvalidInput)
	}
	if i.DNFReason != nil && (status != "dnf" || !slices.Contains(canonicalDNFReasons, *i.DNFReason)) {
		return fmt.Errorf("%w: invalid impression dnf_reason for status %s", ErrInvalidInput, status)
	}
	if i.Keep != nil && (!slices.Contains(canonicalKeeps, *i.Keep) || status == "dnf" && *i.Keep == "reread") {
		return fmt.Errorf("%w: invalid impression keep for status %s", ErrInvalidInput, status)
	}
	return nil
}

func MergeReflection(review, notes string) string {
	if review == "" {
		return notes
	}
	if notes == "" || notes == review {
		return review
	}
	return review + "\n\n" + notes
}

// LegacyImpression retains non-canonical and excess values for CSV export.
func LegacyImpression(moods []string, pace string) (*Impression, *ImpressionOverflow) {
	i := &Impression{Moods: []string{}, Worked: []string{}, Dragged: []string{}}
	o := &ImpressionOverflow{Moods: []string{}}
	seen := map[string]bool{}
	for _, raw := range moods {
		raw = strings.TrimSpace(raw)
		v := strings.ToLower(raw)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		if len(i.Moods) < 3 && slices.Contains(canonicalMoods, v) {
			i.Moods = append(i.Moods, v)
		} else {
			o.Moods = append(o.Moods, raw)
		}
	}
	pace = strings.TrimSpace(pace)
	if v := strings.ToLower(pace); slices.Contains(canonicalPaces, v) {
		i.Pace = &v
	} else if pace != "" {
		o.Pace = &pace
	}
	if len(o.Moods) == 0 && o.Pace == nil {
		o = nil
	}
	if len(i.Moods) == 0 && i.Pace == nil && o == nil {
		return nil, nil
	}
	return i, o
}

func (b UserBook) LegacyMoodPace() ([]string, string) {
	var moods []string
	var pace string
	if b.Impression != nil {
		moods = append(moods, b.Impression.Moods...)
		if b.Impression.Pace != nil {
			pace = *b.Impression.Pace
		}
	}
	if b.ImpressionOverflow != nil {
		moods = append(moods, b.ImpressionOverflow.Moods...)
		if b.ImpressionOverflow.Pace != nil {
			if pace != "" {
				pace += ", "
			}
			pace += *b.ImpressionOverflow.Pace
		}
	}
	return moods, pace
}

func decodeImpression(b *UserBook, impression, overflow sql.NullString) error {
	if impression.Valid {
		if err := json.Unmarshal([]byte(impression.String), &b.Impression); err != nil {
			return fmt.Errorf("decode impression: %w", err)
		}
	}
	if overflow.Valid {
		if err := json.Unmarshal([]byte(overflow.String), &b.ImpressionOverflow); err != nil {
			return fmt.Errorf("decode impression overflow: %w", err)
		}
	}
	return nil
}

func encodeImpression(b UserBook) (i, o sql.NullString, err error) {
	if b.Impression != nil {
		// Canonicalize omitted arrays to empty arrays for every client.
		if b.Impression.Moods == nil {
			b.Impression.Moods = []string{}
		}
		if b.Impression.Worked == nil {
			b.Impression.Worked = []string{}
		}
		if b.Impression.Dragged == nil {
			b.Impression.Dragged = []string{}
		}
		raw, e := json.Marshal(b.Impression)
		if e != nil {
			return i, o, e
		}
		i = sql.NullString{String: string(raw), Valid: true}
	}
	if b.ImpressionOverflow != nil {
		raw, e := json.Marshal(b.ImpressionOverflow)
		if e != nil {
			return i, o, e
		}
		o = sql.NullString{String: string(raw), Valid: true}
	}
	return i, o, nil
}
