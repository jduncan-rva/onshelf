package library

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestSeriesMissingVolumesInteriorTrailingAndPrivacy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := setupAuthorTestStore(t)

	p1, p3, p15 := 1.0, 3.0, 1.5
	w1 := mustCreateWork(t, ctx, s, alice, CreateWorkInput{
		Title: "Book One", Authors: []string{"Ada"}, SeriesName: "Chronicle", SeriesPosition: &p1, Owned: true,
	})
	mustCreateWork(t, ctx, s, alice, CreateWorkInput{
		Title: "Book Three", Authors: []string{"Ada"}, SeriesName: "Chronicle", SeriesPosition: &p3, Owned: true,
	})
	seriesID := w1.Series[0].ID
	authorID := w1.Authors[0].ID

	// Series with only a fractional visible entry: max integer position is 0.
	frac := mustCreateWork(t, ctx, s, alice, CreateWorkInput{
		Title: "Interlude", Authors: []string{"Ada"}, SeriesName: "Shorts", SeriesPosition: &p15,
	})
	shortsID := frac.Series[0].ID

	// Series with no enriched volumes yields an empty non-nil slice.
	emptyWork := mustCreateWork(t, ctx, s, alice, CreateWorkInput{
		Title: "Lonely", Authors: []string{"Ada"}, SeriesName: "Unenriched", SeriesPosition: &p1,
	})
	emptySeriesID := emptyWork.Series[0].ID

	y2020 := 2020
	applyVolumes := func(id, name string, vols []SeriesVolume) {
		t.Helper()
		p := pendingSeriesByName(t, s, name)
		if ok, err := s.ApplySeriesEnrichment(ctx, p, vols, nil); err != nil || !ok {
			t.Fatalf("ApplySeriesEnrichment(%s) = %v, %v", name, ok, err)
		}
	}
	applyVolumes(seriesID, "Chronicle", []SeriesVolume{
		{Position: 1, Title: "Book One", Authors: []string{"Ada"}},
		{Position: 2, Title: "Book Two", Authors: []string{"Ada"}, ISBN10: "0316229261", ISBN13: "9780316229265", CoverURL: "https://covers.example.com/2.jpg", FirstPublishedYear: &y2020},
		{Position: 3, Title: "Book Three", Authors: []string{"Ada"}},
		{Position: 4, Title: "Book Four", Authors: []string{"Ada"}, ISBN10: "031622927X"},
		{Position: 5, Title: "Book Five", Authors: []string{"Ada"}},
		{Position: 6, Title: "Book Six", Authors: []string{"Ada"}},
		{Position: 7, Title: "Book Seven", Authors: []string{"Ada"}},
	})
	applyVolumes(shortsID, "Shorts", []SeriesVolume{
		{Position: 1, Title: "Short 1"},
		{Position: 2, Title: "Short 2"},
		{Position: 3, Title: "Short 3"},
		{Position: 4, Title: "Short 4"},
	})

	wantChronicle := []MissingSeriesVolume{
		{Position: 2, Title: "Book Two", Authors: []string{"Ada"}, ISBN: "9780316229265", FirstPublishedYear: &y2020, Trailing: false},
		{Position: 4, Title: "Book Four", Authors: []string{"Ada"}, ISBN: "031622927X", Trailing: true},
		{Position: 5, Title: "Book Five", Authors: []string{"Ada"}, Trailing: true},
		{Position: 6, Title: "Book Six", Authors: []string{"Ada"}, Trailing: true},
	}

	assertView := func(label string, sd *SeriesDetail) {
		t.Helper()
		if sd.TotalBooks != 2 || !reflect.DeepEqual(sd.MissingPositions, []int{2}) {
			t.Fatalf("%s: TotalBooks=%d MissingPositions=%v", label, sd.TotalBooks, sd.MissingPositions)
		}
		if !reflect.DeepEqual(sd.MissingVolumes, wantChronicle) {
			t.Fatalf("%s: MissingVolumes = %+v, want %+v", label, sd.MissingVolumes, wantChronicle)
		}
	}

	got, err := s.GetSeries(ctx, alice, seriesID)
	if err != nil {
		t.Fatal(err)
	}
	assertView("GetSeries(before)", got)

	// JSON omits optional empty fields and never exposes internal bibliography fields (bibliography_status is public).
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(strings.ReplaceAll(text, `"bibliography_status":`, ""), "bibliography_") || strings.Contains(text, `"source"`) {
		t.Fatalf("internal enrichment state leaked in JSON: %s", text)
	}
	if !strings.Contains(text, `"isbn":""`) || strings.Contains(text, `"cover_url"`) || strings.Contains(text, "covers.example.com") {
		t.Fatalf("unexpected optional JSON encoding: %s", text)
	}
	var decoded struct {
		MissingVolumes []map[string]any `json:"missing_volumes"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, mv := range decoded.MissingVolumes {
		if _, ok := mv["cover_url"]; ok {
			t.Fatalf("missing volume JSON leaked cover_url: %+v", mv)
		}
	}

	// ListSeries and AuthorDetail.Series return identical missing_volumes.
	list, err := s.ListSeries(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	var listedChronicle, listedShorts, listedEmpty *SeriesDetail
	for i := range list {
		switch list[i].ID {
		case seriesID:
			listedChronicle = &list[i]
		case shortsID:
			listedShorts = &list[i]
		case emptySeriesID:
			listedEmpty = &list[i]
		}
	}
	assertView("ListSeries", listedChronicle)
	if listedShorts == nil || len(listedShorts.MissingPositions) != 0 || len(listedShorts.MissingVolumes) != 3 ||
		listedShorts.MissingVolumes[0].Position != 1 || !listedShorts.MissingVolumes[0].Trailing ||
		listedShorts.MissingVolumes[2].Position != 3 || !listedShorts.MissingVolumes[2].Trailing {
		t.Fatalf("Shorts = %+v", listedShorts)
	}
	if listedEmpty == nil || listedEmpty.MissingVolumes == nil || len(listedEmpty.MissingVolumes) != 0 {
		t.Fatalf("Unenriched = %+v", listedEmpty)
	}

	author, err := s.GetAuthor(ctx, alice, authorID)
	if err != nil {
		t.Fatal(err)
	}
	var authorChronicle *SeriesDetail
	for i := range author.Series {
		if author.Series[i].ID == seriesID {
			authorChronicle = &author.Series[i]
		}
	}
	assertView("AuthorDetail.Series", authorChronicle)

	// CheckBook FillsGap stays interior-only: position 2 fills a gap, position 4 does not.
	p2, p4 := 2.0, 4.0
	gapCheck, err := s.CheckBook(ctx, alice, "Book Two", &recordingResolver{
		found: []CandidateBook{{Title: "Book Two", Authors: []string{"Ada"}, SeriesName: "Chronicle", SeriesPosition: &p2}},
	})
	if err != nil || gapCheck.SeriesContext == nil || !gapCheck.SeriesContext.FillsGap {
		t.Fatalf("interior gap check = %+v, err=%v", gapCheck, err)
	}
	trailCheck, err := s.CheckBook(ctx, alice, "Book Four", &recordingResolver{
		found: []CandidateBook{{Title: "Book Four", Authors: []string{"Ada"}, SeriesName: "Chronicle", SeriesPosition: &p4}},
	})
	if err != nil || trailCheck.SeriesContext == nil || trailCheck.SeriesContext.FillsGap {
		t.Fatalf("trailing check should not fill gap = %+v, err=%v", trailCheck, err)
	}

	// Bob adds private works at interior position 2 and trailing position 4:
	// Alice's view must remain identical.
	mustCreateWork(t, ctx, s, bob, CreateWorkInput{
		Title: "Book Two", Authors: []string{"Ada"}, SeriesName: "Chronicle", SeriesPosition: &p2, Status: "reading",
	})
	mustCreateWork(t, ctx, s, bob, CreateWorkInput{
		Title: "Book Four", Authors: []string{"Ada"}, SeriesName: "Chronicle", SeriesPosition: &p4, Owned: true,
	})
	after, err := s.GetSeries(ctx, alice, seriesID)
	if err != nil {
		t.Fatal(err)
	}
	assertView("GetSeries(after bob private works)", after)
}

func TestWishlistSeriesVolume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := setupAuthorTestStore(t)

	p1 := 1.0
	w1 := mustCreateWork(t, ctx, s, alice, CreateWorkInput{
		Title: "Vol One", Authors: []string{"Ursula"}, SeriesName: "Earthsea", SeriesPosition: &p1, Owned: true,
	})
	seriesID := w1.Series[0].ID

	bobOnly := mustCreateWork(t, ctx, s, bob, CreateWorkInput{
		Title: "Secret One", Authors: []string{"Bob"}, SeriesName: "Secret Saga", SeriesPosition: &p1,
	})
	bobSeriesID := bobOnly.Series[0].ID

	y1970 := 1970
	p := pendingSeriesByName(t, s, "Earthsea")
	if ok, err := s.ApplySeriesEnrichment(ctx, p, []SeriesVolume{
		{Position: 2, Title: "The Tombs of Atuan", Authors: []string{"Ursula"}, ISBN13: "9780547722023", CoverURL: "https://covers.example.com/2.jpg", FirstPublishedYear: &y1970, HardcoverBookID: "42", OpenLibraryWorkKey: "/works/OL2W"},
		{Position: 3, Title: "The Farthest Shore", Authors: []string{"Ursula"}, ISBN13: "9780547722030"},
		{Position: 4, Title: "Tehanu", Authors: []string{"Ursula"}, ISBN13: "9780547722047"},
	}, nil); err != nil || !ok {
		t.Fatalf("apply Earthsea = %v, %v", ok, err)
	}
	pb := pendingSeriesByName(t, s, "Secret Saga")
	if ok, err := s.ApplySeriesEnrichment(ctx, pb, []SeriesVolume{
		{Position: 2, Title: "Secret Two"},
	}, nil); err != nil || !ok {
		t.Fatalf("apply Secret Saga = %v, %v", ok, err)
	}

	// Guard errors.
	if _, err := s.WishlistSeriesVolume(ctx, "", seriesID, 2); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("empty user err = %v", err)
	}
	for _, tc := range []struct {
		name, sid string
		pos       int
	}{
		{"unknown series", "missing", 2},
		{"invisible series", bobSeriesID, 2},
		{"unknown position", seriesID, 9},
		{"zero position", seriesID, 0},
		{"negative position", seriesID, -1},
	} {
		if _, err := s.WishlistSeriesVolume(ctx, alice, tc.sid, tc.pos); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s err = %v, want ErrNotFound", tc.name, err)
		}
	}

	// 1. Fresh volume commits as unowned TBR in the series with ISBN and cover source.
	w2, err := s.WishlistSeriesVolume(ctx, alice, seriesID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if w2.Owned || len(w2.Copies) != 0 || w2.UserStatus != "tbr" || w2.PrimaryISBN != "9780547722023" {
		t.Fatalf("wishlisted vol 2 = %+v", w2)
	}
	if len(w2.Series) != 1 || w2.Series[0].ID != seriesID || w2.Series[0].Position == nil || *w2.Series[0].Position != 2 {
		t.Fatalf("wishlisted vol 2 series = %+v", w2.Series)
	}
	var coverSrc string
	if err := s.db.QueryRow(`SELECT cover_source_url FROM works WHERE id = ?`, w2.ID).Scan(&coverSrc); err != nil || coverSrc != "https://covers.example.com/2.jpg" {
		t.Fatalf("cover_source_url = %q, err=%v", coverSrc, err)
	}
	if w2.HardcoverBookID == nil || *w2.HardcoverBookID != 42 || w2.OpenLibraryWorkKey != "/works/OL2W" {
		t.Fatalf("provider keys = hc:%v ol:%q", w2.HardcoverBookID, w2.OpenLibraryWorkKey)
	}

	// 2. Matched work with existing status keeps status (StatusIfUnset) and respects locked series.
	locked := mustCreateWork(t, ctx, s, alice, CreateWorkInput{
		Title: "The Farthest Shore", Authors: []string{"Ursula"}, ISBN: "9780547722030", Status: "read",
	})
	mustExec(t, s, `UPDATE works SET metadata_overrides_json = '["series"]' WHERE id = ?`, locked.ID)
	w3, err := s.WishlistSeriesVolume(ctx, alice, seriesID, 3)
	if err != nil {
		t.Fatal(err)
	}
	if w3.ID != locked.ID || w3.UserStatus != "read" || w3.Owned || len(w3.Series) != 0 {
		t.Fatalf("wishlisted locked vol 3 = %+v", w3)
	}

	// 3. Matched unlocked work without a series gets the series seeded.
	unlocked := mustCreateWork(t, ctx, s, alice, CreateWorkInput{
		Title: "Tehanu", Authors: []string{"Ursula"}, ISBN: "9780547722047",
	})
	w4, err := s.WishlistSeriesVolume(ctx, alice, seriesID, 4)
	if err != nil {
		t.Fatal(err)
	}
	if w4.ID != unlocked.ID || w4.UserStatus != "tbr" || w4.Owned || len(w4.Series) != 1 || w4.Series[0].ID != seriesID || *w4.Series[0].Position != 4 {
		t.Fatalf("wishlisted unlocked vol 4 = %+v", w4)
	}
}

func TestSeriesMissingVolumesEmptyArray(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, _ := setupAuthorTestStore(t)

	p1 := 1.0
	w := mustCreateWork(t, ctx, s, alice, CreateWorkInput{
		Title: "Lonely", Authors: []string{"Ada"}, SeriesName: "Unenriched", SeriesPosition: &p1, Owned: true,
	})
	seriesID := w.Series[0].ID

	got, err := s.GetSeries(ctx, alice, seriesID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"missing_volumes":[]`) {
		t.Fatalf("GetSeries JSON = %s, want missing_volumes:[]", raw)
	}

	list, err := s.ListSeries(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"missing_volumes":null`) || !strings.Contains(string(raw), `"missing_volumes":[]`) {
		t.Fatalf("ListSeries JSON = %s, want missing_volumes:[] and no null", raw)
	}
}

func TestSeriesMissingVolumesBeyondGapCap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, _ := setupAuthorTestStore(t)

	p1001 := float64(maxGapPosition + 1)
	w := mustCreateWork(t, ctx, s, alice, CreateWorkInput{
		Title: "Volume 1001", Authors: []string{"Long Author"}, SeriesName: "Long Run", SeriesPosition: &p1001, Owned: true,
	})
	seriesID := w.Series[0].ID

	p := pendingSeriesByName(t, s, "Long Run")
	if ok, err := s.ApplySeriesEnrichment(ctx, p, []SeriesVolume{
		{Position: float64(maxGapPosition), Title: "Volume 1000"},
		{Position: float64(maxGapPosition + 1), Title: "Volume 1001"},
		{Position: float64(maxGapPosition + 2), Title: "Volume 1002"},
	}, nil); err != nil || !ok {
		t.Fatalf("ApplySeriesEnrichment = %v, %v", ok, err)
	}

	got, err := s.GetSeries(ctx, alice, seriesID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.MissingPositions) != 0 {
		t.Fatalf("MissingPositions = %v, want empty (legacy gap cap unchanged)", got.MissingPositions)
	}
	want := []MissingSeriesVolume{
		{Position: maxGapPosition + 2, Title: "Volume 1002", Authors: []string{}, Trailing: true},
	}
	if !reflect.DeepEqual(got.MissingVolumes, want) {
		t.Fatalf("MissingVolumes = %+v, want %+v", got.MissingVolumes, want)
	}
}
