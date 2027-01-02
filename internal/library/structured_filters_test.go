package library

import (
	"context"
	"errors"
	"math"
	"reflect"
	"slices"
	"testing"
)

type structuredFixture struct {
	s          *Store
	alice, bob string
	ids        map[string]string // title -> work ID
}

// newStructuredFixture seeds alice's library with print-only, audio-only,
// mixed print-primary+audiobook and unknown-length works at the bucket edges.
func newStructuredFixture(t *testing.T) structuredFixture {
	t.Helper()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	f := structuredFixture{s: s, alice: alice, bob: bob, ids: map[string]string{}}
	rating := func(v float64) *float64 { return &v }
	for _, in := range []struct {
		title, author, format, series string
		pages                         int
		seconds                       []int // extra audiobook editions
		genres, indexTags, tags       []string
		rating                        *float64
		owned                         bool
	}{
		{title: "P299", author: "Ursula Le Guin", format: "paperback", pages: 299, genres: []string{"Fantasy"}, indexTags: []string{"space"}, tags: []string{"Comfort"}, rating: rating(2), owned: true},
		{title: "P300", author: "Iain Banks", format: "hardcover", pages: 300, genres: []string{"Sci-Fi"}, indexTags: []string{"space"}, rating: rating(4.5), owned: true},
		{title: "P500", author: "Iain Banks", format: "paperback", series: "Culture", pages: 500, genres: []string{"Horror"}, tags: []string{"comfort"}, rating: rating(5), owned: true},
		{title: "A8h", author: "Martha Wells", format: "audiobook", seconds: []int{8 * 3600}, owned: true},
		{title: "A15h", author: "Martha Wells", format: "audiobook", seconds: []int{15 * 3600}, owned: true},
		{title: "Mixed", author: "Ann Leckie", format: "hardcover", series: "Culture", pages: 250, seconds: []int{15 * 3600}, tags: []string{"comfort"}, owned: true},
		{title: "Été", author: "Émile", format: "paperback", genres: []string{"Épopée"}, indexTags: []string{"Café"}, tags: []string{"Étagère"}, owned: true},
		{title: "Unknown", author: "Nobody", format: "paperback", seconds: []int{0}},
	} {
		status := ""
		if !in.owned {
			status = "tbr"
		}
		var pages *int
		if in.pages > 0 {
			pages = &in.pages
		}
		w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: in.title, Authors: []string{in.author}, Format: in.format, PageCount: pages,
			SeriesName: in.series, Owned: in.owned, Status: status, Rating: in.rating, Tags: in.tags})
		if err != nil {
			t.Fatalf("create %s: %v", in.title, err)
		}
		f.ids[in.title] = w.ID
		if in.genres != nil || in.indexTags != nil {
			if _, err := s.UpdateWork(ctx, alice, w.ID, UpdateWorkInput{Genres: &in.genres, IndexTags: &in.indexTags}); err != nil {
				t.Fatalf("update %s: %v", in.title, err)
			}
		}
		for i, sec := range in.seconds {
			if _, err := s.db.ExecContext(ctx, `INSERT INTO editions (id, work_id, format, duration_seconds, created_at) VALUES (?, ?, 'audiobook', ?, ?)`,
				w.ID+"-audio", w.ID, sec, 10+i); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The mixed work also has a caller-owned audiobook copy, and an unknown
	// print edition with zero pages never counts as a length.
	if _, err := s.AddCopy(ctx, alice, f.ids["Mixed"], CopyInput{Format: "audiobook"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO editions (id, work_id, format, page_count, created_at) VALUES ('unknown-zero', ?, 'paperback', 0, 1)`, f.ids["Unknown"]); err != nil {
		t.Fatal(err)
	}
	// Bob's personal tag and rating on a work alice sees must not leak into her filters.
	if _, err := s.UpsertUserState(ctx, bob, f.ids["P300"], UserStateInput{Tags: []string{"comfort", "Sérénité"}, Rating: rating(1)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertUserState(ctx, bob, f.ids["A8h"], UserStateInput{Rating: rating(5)}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f structuredFixture) titles(t *testing.T, userID string, lf ListFilter) []string {
	t.Helper()
	if lf.Sort == "" {
		lf.Sort = "title"
	}
	works, total, err := f.s.ListWorks(context.Background(), userID, lf)
	if err != nil {
		t.Fatalf("ListWorks(%+v): %v", lf, err)
	}
	out := []string{}
	for _, w := range works {
		out = append(out, w.Title)
	}
	if total != len(out) {
		t.Fatalf("ListWorks(%+v): total %d != %d results", lf, total, len(out))
	}
	return out
}

func intp(v int) *int { return &v }

func TestStructuredLengthFilters(t *testing.T) {
	t.Parallel()
	f := newStructuredFixture(t)
	for name, tc := range map[string]struct {
		f    ListFilter
		want []string
	}{
		"short pages or duration":     {ListFilter{Length: "short"}, []string{"Mixed", "P299"}},
		"medium includes 300p and 8h": {ListFilter{Length: " Medium "}, []string{"A8h", "P300"}},
		"long includes 500p and 15h":  {ListFilter{Length: "long"}, []string{"A15h", "Mixed", "P500"}},
		"physical selects pages":      {ListFilter{Length: "long", Format: "physical"}, []string{"P500"}},
		"physical short pages":        {ListFilter{Length: "short", Format: "physical"}, []string{"Mixed", "P299"}},
		"audiobook selects duration":  {ListFilter{Length: "long", Format: "audiobook"}, []string{"A15h", "Mixed"}},
		"audiobook short none":        {ListFilter{Length: "short", Format: "audiobook"}, []string{}},
		"inclusive page bounds":       {ListFilter{MinPages: intp(300), MaxPages: intp(500)}, []string{"P300", "P500"}},
		"inclusive minute bounds":     {ListFilter{MinDurationMinutes: intp(480), MaxDurationMinutes: intp(900)}, []string{"A15h", "A8h", "Mixed"}},
		"bucket intersects bounds":    {ListFilter{Length: "long", MinPages: intp(400)}, []string{"P500"}},
		"bucket intersects minutes":   {ListFilter{Length: "medium", MinDurationMinutes: intp(480)}, []string{"A8h"}},
		"zero max excludes unknown":   {ListFilter{MaxPages: intp(0)}, []string{}},
	} {
		if got := f.titles(t, f.alice, tc.f); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}

	works, _, err := f.s.ListWorks(context.Background(), f.alice, ListFilter{Query: "Leckie"})
	if err != nil || len(works) != 1 {
		t.Fatalf("mixed lookup: %v %v", works, err)
	}
	mixed := works[0]
	if mixed.PageCount == nil || *mixed.PageCount != 250 || mixed.DurationSeconds == nil || *mixed.DurationSeconds != 54000 {
		t.Fatalf("mixed summary lengths = %v / %v, want 250 / 54000", mixed.PageCount, mixed.DurationSeconds)
	}
	unknown, err := f.s.GetWork(context.Background(), f.alice, f.ids["Unknown"])
	if err != nil || unknown.PageCount != nil || unknown.DurationSeconds != nil {
		t.Fatalf("unknown lengths = %v / %v (%v), want nil", unknown.PageCount, unknown.DurationSeconds, err)
	}
}

func TestStructuredTextGenreTagAndRatingFilters(t *testing.T) {
	t.Parallel()
	f := newStructuredFixture(t)
	yes, no := true, false
	r := func(v float64) *float64 { return &v }
	for name, tc := range map[string]struct {
		user string
		f    ListFilter
		want []string
	}{
		"genres OR":                {"", ListFilter{Genres: []string{"fantasy", " SCI-FI ", ""}}, []string{"P299", "P300"}},
		"tags AND index+personal":  {"", ListFilter{Tags: []string{"SPACE", " comfort "}}, []string{"P299"}},
		"personal tag caller only": {"", ListFilter{Tags: []string{"comfort"}}, []string{"Mixed", "P299", "P500"}},
		"bob own tag only":         {"bob", ListFilter{Tags: []string{"space", "comfort"}}, []string{"P300"}},
		"title substring":          {"", ListFilter{Title: "p5"}, []string{"P500"}},
		"author substring":         {"", ListFilter{Author: "LE"}, []string{"Mixed", "P299", "Été"}},
		"min rating":               {"", ListFilter{MinRating: r(4.5)}, []string{"P300", "P500"}},
		"rating range":             {"", ListFilter{MinRating: r(2), MaxRating: r(4.5), Rated: &yes}, []string{"P299", "P300"}},
		"rated":                    {"", ListFilter{Rated: &yes}, []string{"P299", "P300", "P500"}},
		"unrated ignores bob":      {"", ListFilter{Rated: &no}, []string{"A15h", "A8h", "Mixed", "Unknown", "Été"}},
		"unicode title":            {"", ListFilter{Title: "été"}, []string{"Été"}},
		"unicode author":           {"", ListFilter{Author: "émile"}, []string{"Été"}},
		"unicode genre":            {"", ListFilter{Genres: []string{"épopée"}}, []string{"Été"}},
		"unicode index tag":        {"", ListFilter{Tags: []string{"CAFÉ"}}, []string{"Été"}},
		"unicode personal tag":     {"", ListFilter{Tags: []string{"étagère"}}, []string{"Été"}},
		"unicode tags AND":         {"", ListFilter{Tags: []string{"café", "ÉTAGÈRE"}}, []string{"Été"}},
		"unicode bob tag hidden":   {"", ListFilter{Tags: []string{"sérénité"}}, []string{}},
		"unicode bob own tag":      {"bob", ListFilter{Tags: []string{"SÉRÉNITÉ"}}, []string{"P300"}},
		"bob ratings":              {"bob", ListFilter{MinRating: r(5)}, []string{"A8h"}},
	} {
		user := f.alice
		if tc.user == "bob" {
			user = f.bob
		}
		if got := f.titles(t, user, tc.f); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

func TestStructuredFiltersComposeWithExistingFilters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newStructuredFixture(t)
	fast := "fast"
	if _, err := f.s.UpsertUserState(ctx, f.alice, f.ids["Mixed"], UserStateInput{Impression: &Impression{Pace: &fast}}); err != nil {
		t.Fatal(err)
	}
	mixed, err := f.s.GetWork(ctx, f.alice, f.ids["Mixed"])
	if err != nil {
		t.Fatal(err)
	}
	culture, leckie := mixed.Series[0].ID, mixed.Authors[0].ID
	for name, tc := range map[string]struct {
		f    ListFilter
		want []string
	}{
		"q":                {ListFilter{Query: "Banks", Length: "long"}, []string{"P500"}},
		"not owned":        {ListFilter{Ownership: "not_owned", Length: "short"}, []string{}},
		"reading state":    {ListFilter{ReadingState: "tbr", Tags: []string{"comfort"}}, []string{"Mixed", "P299", "P500"}},
		"author_id+author": {ListFilter{AuthorID: leckie, Author: "ann", Length: "short"}, []string{"Mixed"}},
		"series_id":        {ListFilter{SeriesID: culture, Length: "short"}, []string{"Mixed"}},
		"impression":       {ListFilter{Pace: "fast", Length: "long", Format: "audiobook"}, []string{"Mixed"}},
	} {
		if got := f.titles(t, f.alice, tc.f); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}

	var got []string
	for offset := 0; offset < 3; offset += 2 {
		page, total, err := f.s.ListWorks(ctx, f.alice, ListFilter{Length: "long", Sort: "title", Limit: 2, Offset: offset})
		if err != nil || total != 3 {
			t.Fatalf("page %d: total=%d err=%v", offset, total, err)
		}
		for _, w := range page {
			got = append(got, w.Title)
		}
	}
	if want := []string{"A15h", "Mixed", "P500"}; !slices.Equal(got, want) {
		t.Fatalf("paginated long = %v, want %v", got, want)
	}
}

func TestStructuredFiltersRejectInvalidInput(t *testing.T) {
	t.Parallel()
	f := newStructuredFixture(t)
	no := false
	r := func(v float64) *float64 { return &v }
	for name, lf := range map[string]ListFilter{
		"bad bucket":           {Length: "epic"},
		"negative pages":       {MinPages: intp(-1)},
		"negative minutes":     {MaxDurationMinutes: intp(-5)},
		"overflow max minutes": {MaxDurationMinutes: intp(math.MaxInt/60 + 1)},
		"overflow min minutes": {MinDurationMinutes: intp(math.MaxInt/60 + 1)},
		"pages min>max":        {MinPages: intp(500), MaxPages: intp(300)},
		"minutes min>max":      {MinDurationMinutes: intp(900), MaxDurationMinutes: intp(480)},
		"off-scale rating":     {MinRating: r(0)},
		"over-scale rating":    {MaxRating: r(5.25)},
		"non-quarter rating":   {MinRating: r(3.1)},
		"rating min>max":       {MinRating: r(4), MaxRating: r(3)},
		"unrated with bound":   {Rated: &no, MinRating: r(3)},
	} {
		if _, _, err := f.s.ListWorks(context.Background(), f.alice, lf); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: err = %v, want ErrInvalidInput", name, err)
		}
	}
}
