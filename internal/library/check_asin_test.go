package library

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type asinSpyResolver struct {
	isbnCalls   int
	asinCalls   int
	searchCalls int
	lastASIN    string
	lastSearch  string

	byASIN    map[string]*CandidateBook
	asinErr   error
	found     []CandidateBook
	searchErr error
}

func (r *asinSpyResolver) LookupISBN(context.Context, string) (*CandidateBook, error) {
	r.isbnCalls++
	return nil, nil
}

func (r *asinSpyResolver) LookupASIN(_ context.Context, asin string) (*CandidateBook, error) {
	r.asinCalls++
	r.lastASIN = asin
	if r.asinErr != nil {
		return nil, r.asinErr
	}
	if r.byASIN == nil {
		return nil, nil
	}
	return r.byASIN[asin], nil
}

func (r *asinSpyResolver) Search(_ context.Context, q string) ([]CandidateBook, error) {
	r.searchCalls++
	r.lastSearch = q
	return r.found, r.searchErr
}

func TestCheckBookShortLinkNoDBOrUpstream(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := NewStore(nil, "")
	spy := &asinSpyResolver{}

	res, err := store.CheckBook(ctx, "user-1", "https://a.co/d/abc123", spy)
	if err != nil {
		t.Fatalf("short link check: %v", err)
	}
	if res.InputKind != LookupKindShortLink || res.InputNotice != ShortLinkNotice {
		t.Fatalf("unexpected short-link metadata: %+v", res)
	}
	if res.Verdict != "not_in_library" || res.MatchedBy != "none" || res.Work != nil || res.ContentWarnings == nil || len(res.ContentWarnings) != 0 {
		t.Fatalf("unexpected short-link verdict: %+v", res.CheckVerdict)
	}
	if spy.isbnCalls != 0 || spy.asinCalls != 0 || spy.searchCalls != 0 {
		t.Fatalf("expected zero upstream calls, got isbn=%d asin=%d search=%d", spy.isbnCalls, spy.asinCalls, spy.searchCalls)
	}
}

func TestCheckBookASINLocalVisibilityAndPrivacy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)

	// Alice owns a Kindle ebook identified by ASIN.
	mine, err := s.CreateWork(ctx, alice, CreateWorkInput{
		Title:    "Piranesi",
		Authors:  []string{"Susanna Clarke"},
		ASIN:     "B08462462M",
		Format:   "ebook",
		Provider: "kindle",
		Owned:    true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Bob owns a different Kindle ebook (family-owned).
	bobOwned, err := s.CreateWork(ctx, bob, CreateWorkInput{
		Title:    "Circe",
		Authors:  []string{"Madeline Miller"},
		ASIN:     "B074M5TLLJ",
		Format:   "ebook",
		Provider: "kindle",
		Owned:    true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Bob has a private unowned wishlist entry with a local content warning.
	bobPrivate, err := s.CreateWork(ctx, bob, CreateWorkInput{
		Title:   "Secret Kindle Wish",
		Authors: []string{"Hidden Author"},
		ASIN:    "B09PRIVATE",
		Format:  "ebook",
		Status:  "tbr",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddContentWarning(ctx, bob, bobPrivate.ID, ContentWarningInput{
		Label:    "Bob Private Trigger",
		Severity: "graphic",
		Note:     "must never leak",
	}); err != nil {
		t.Fatal(err)
	}

	// Caller-visible bare ASIN and Kindle link match locally with zero upstream calls.
	for _, tc := range []struct {
		query string
		kind  string
	}{
		{"b08462462m", LookupKindASIN},
		{"https://www.amazon.com/Piranesi-Novel/dp/B08462462M", LookupKindKindleLink},
	} {
		spy := &asinSpyResolver{}
		res, err := s.CheckBook(ctx, alice, tc.query, spy)
		if err != nil {
			t.Fatalf("check %q: %v", tc.query, err)
		}
		if res.InputKind != tc.kind || res.ASIN != "B08462462M" || res.MatchedBy != "asin" || res.Verdict != "owned_unread" || res.Work == nil || res.Work.ID != mine.ID {
			t.Fatalf("check %q unexpected result: %+v", tc.query, res)
		}
		if spy.isbnCalls != 0 || spy.asinCalls != 0 || spy.searchCalls != 0 {
			t.Fatalf("check %q made upstream calls: %+v", tc.query, spy)
		}
	}

	// Family-owned ASIN matches via visibleCheckWork without exposing Bob's copies.
	spy := &asinSpyResolver{}
	res, err := s.CheckBook(ctx, alice, "B074M5TLLJ", spy)
	if err != nil {
		t.Fatalf("family ASIN check: %v", err)
	}
	if res.MatchedBy != "asin" || res.Work == nil || res.Work.ID != bobOwned.ID || res.Work.Owned || len(res.Work.Copies) != 0 || res.Verdict != "not_in_library" {
		t.Fatalf("family ASIN unexpected result: %+v", res)
	}
	if len(res.HouseholdActivity) != 1 || res.HouseholdActivity[0].UserID != bob || !reflect.DeepEqual(res.HouseholdActivity[0].OwnedFormats, []string{"ebook"}) {
		t.Fatalf("family ASIN household activity: %+v", res.HouseholdActivity)
	}
	if spy.asinCalls != 0 || spy.searchCalls != 0 {
		t.Fatalf("family ASIN hit made upstream calls: %+v", spy)
	}

	// Private non-owned work is a miss and never leaks local warnings (nil resolver, bare & link).
	for _, q := range []string{
		"B09PRIVATE",
		"https://www.amazon.com/Secret-Kindle-Wish/dp/B09PRIVATE",
	} {
		miss, err := s.CheckBook(ctx, alice, q, nil)
		if err != nil {
			t.Fatalf("private ASIN check %q: %v", q, err)
		}
		if miss.ASIN != "B09PRIVATE" || miss.Work != nil || miss.MatchedBy != "none" || miss.Verdict != "not_in_library" || len(miss.ContentWarnings) != 0 || miss.ContentWarningStatus != ContentWarningStatusUnreviewed {
			t.Fatalf("private ASIN leaked %q: %+v", q, miss)
		}
	}

	// Private non-owned work matched via upstream candidate still hides work and local warnings.
	spy = &asinSpyResolver{
		byASIN: map[string]*CandidateBook{
			"B09PRIVATE": {Title: bobPrivate.Title, Authors: []string{"Hidden Author"}},
		},
	}
	miss, err := s.CheckBook(ctx, alice, "B09PRIVATE", spy)
	if err != nil {
		t.Fatalf("private upstream cross-match: %v", err)
	}
	if spy.asinCalls != 1 || miss.Candidate == nil || miss.Candidate.ASIN != "B09PRIVATE" {
		t.Fatalf("expected upstream lookup with canonical ASIN, got calls=%d cand=%+v", spy.asinCalls, miss.Candidate)
	}
	if miss.Work != nil || miss.MatchedBy != "none" || miss.Verdict != "not_in_library" || len(miss.ContentWarnings) != 0 {
		t.Fatalf("private upstream cross-match leaked: %+v", miss)
	}
}

func TestCheckBookASINUpstreamCrossMatchAndFallback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, _ := audiobookFixture(t)

	// Alice owns Dune in hardcover (no ASIN stored yet).
	dune, err := s.CreateWork(ctx, alice, CreateWorkInput{
		Title:              "Dune",
		Authors:            []string{"Frank Herbert"},
		ISBN:               "9780441172719",
		OpenLibraryWorkKey: "/works/OL893415W",
		Format:             "hardcover",
		Owned:              true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Upstream ASIN lookup cross-matches owned hardcover via Open Library work key.
	spy := &asinSpyResolver{
		byASIN: map[string]*CandidateBook{
			"B00B7NPRY8": {
				Title:              "Dune",
				Authors:            []string{"Frank Herbert"},
				OpenLibraryWorkKey: "/works/OL893415W",
				Format:             "ebook",
			},
		},
	}
	res, err := s.CheckBook(ctx, alice, "b00b7npry8", spy)
	if err != nil {
		t.Fatalf("upstream ASIN check: %v", err)
	}
	if spy.asinCalls != 1 || spy.lastASIN != "B00B7NPRY8" || spy.searchCalls != 0 {
		t.Fatalf("unexpected spy calls: %+v", spy)
	}
	if res.ASIN != "B00B7NPRY8" || res.Candidate == nil || res.Candidate.ASIN != "B00B7NPRY8" {
		t.Fatalf("canonical ASIN missing: %+v", res)
	}
	if res.Work == nil || res.Work.ID != dune.ID || res.MatchedBy != "work_openlibrary_work_key" || res.Verdict != "owned_unread" {
		t.Fatalf("expected work_openlibrary_work_key cross-match, got %+v", res)
	}

	// 2. Upstream ASIN error surfaces LookupError honestly without silent search fallback.
	spy = &asinSpyResolver{asinErr: errors.New("upstream down")}
	res, err = s.CheckBook(ctx, alice, "https://www.amazon.com/Unknown-Book/dp/B09ERR0000", spy)
	if err != nil {
		t.Fatalf("upstream error check: %v", err)
	}
	if res.LookupError != "upstream down" || res.ASIN != "B09ERR0000" || spy.searchCalls != 0 || res.Candidate != nil {
		t.Fatalf("unexpected upstream error result: %+v (searchCalls=%d)", res, spy.searchCalls)
	}

	// 3. Kindle link miss with URL slug falls back to Search and attaches extracted ASIN onto every candidate.
	spy = &asinSpyResolver{
		found: []CandidateBook{
			{Title: "Project Hail Mary", Authors: []string{"Andy Weir"}},
			{Title: "The Martian", Authors: []string{"Andy Weir"}, ASIN: "B00OTHER00"},
		},
	}
	res, err = s.CheckBook(ctx, alice, "https://www.amazon.com/Project-Hail-Mary-Kindle-Edition/dp/B08FHBV4ZX", spy)
	if err != nil {
		t.Fatalf("slug fallback check: %v", err)
	}
	if spy.asinCalls != 1 || spy.searchCalls != 1 || spy.lastSearch != "Project Hail Mary" {
		t.Fatalf("unexpected fallback calls: asin=%d search=%d query=%q", spy.asinCalls, spy.searchCalls, spy.lastSearch)
	}
	if res.InputKind != LookupKindKindleLink || res.ASIN != "B08FHBV4ZX" || len(res.Candidates) != 2 {
		t.Fatalf("unexpected fallback candidates: %+v", res)
	}
	for i, cc := range res.Candidates {
		if cc.Candidate.ASIN != "B08FHBV4ZX" {
			t.Fatalf("candidate[%d].ASIN = %q, want B08FHBV4ZX", i, cc.Candidate.ASIN)
		}
	}
	if res.Candidate == nil || res.Candidate.ASIN != "B08FHBV4ZX" {
		t.Fatalf("top-level Candidate missing ASIN: %+v", res.Candidate)
	}

	// 4. Share text with a.co short link strips wrapper and resolves locally.
	spy = &asinSpyResolver{}
	res, err = s.CheckBook(ctx, alice, "Check out this book on Kindle: Dune https://a.co/d/xyz999", spy)
	if err != nil {
		t.Fatalf("share text check: %v", err)
	}
	if res.InputKind != LookupKindKindleShare || res.MatchedBy != "search" || res.Work == nil || res.Work.ID != dune.ID {
		t.Fatalf("unexpected share text result: %+v", res)
	}
	if spy.asinCalls != 0 || spy.searchCalls != 0 {
		t.Fatalf("share text local match made upstream calls: %+v", spy)
	}

	// 5. Bare ASIN miss preserves ASIN and does not trigger Search.
	spy = &asinSpyResolver{}
	res, err = s.CheckBook(ctx, alice, "B09MISSING", spy)
	if err != nil {
		t.Fatalf("bare ASIN miss: %v", err)
	}
	if spy.asinCalls != 1 || spy.searchCalls != 0 || res.ASIN != "B09MISSING" || res.Candidate != nil || res.Work != nil || res.Verdict != "not_in_library" || res.MatchedBy != "none" {
		t.Fatalf("unexpected bare ASIN miss: %+v (spy=%+v)", res, spy)
	}

	// 6. Disabled/nil resolver performs local-only slug matching with zero outbound calls.
	res, err = s.CheckBook(ctx, alice, "https://www.amazon.com/Dune-Kindle-Edition/dp/B00NILTEST", nil)
	if err != nil {
		t.Fatalf("nil resolver link check: %v", err)
	}
	if res.ASIN != "B00NILTEST" || res.MatchedBy != "search" || res.Work == nil || res.Work.ID != dune.ID {
		t.Fatalf("nil resolver link check unexpected result: %+v", res)
	}

	// 7. Disabled/nil resolver on bare ASIN miss preserves ASIN.
	res, err = s.CheckBook(ctx, alice, "B00NILMISS", nil)
	if err != nil {
		t.Fatalf("nil resolver bare ASIN: %v", err)
	}
	if res.ASIN != "B00NILMISS" || res.Work != nil || res.Verdict != "not_in_library" || res.MatchedBy != "none" {
		t.Fatalf("nil resolver bare ASIN unexpected result: %+v", res)
	}

	// 8. Text search candidate carrying an ASIN cross-matches via matchCandidate -> work_asin.
	matchedASIN, err := s.CreateWork(ctx, alice, CreateWorkInput{
		Title:    "Unique Edition Title",
		Authors:  []string{"Unique Author"},
		ASIN:     "B0MATCH123",
		Format:   "ebook",
		Provider: "kindle",
		Owned:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	spy = &asinSpyResolver{
		found: []CandidateBook{
			{Title: "Renamed Edition", Authors: []string{"Other"}, ASIN: "b0match123"},
		},
	}
	res, err = s.CheckBook(ctx, alice, "no local fts hit query", spy)
	if err != nil {
		t.Fatalf("candidate ASIN cross-match: %v", err)
	}
	if res.Work == nil || res.Work.ID != matchedASIN.ID || res.MatchedBy != "work_asin" || res.Verdict != "owned_unread" {
		t.Fatalf("expected work_asin cross-match, got %+v", res)
	}

	// 9. Amazon URL containing an ISBN routes to LookupKindISBN and matches locally with zero upstream calls.
	spy = &asinSpyResolver{}
	res, err = s.CheckBook(ctx, alice, "https://www.amazon.com/Dune-Frank-Herbert/dp/0441172717", spy)
	if err != nil {
		t.Fatalf("amazon ISBN link check: %v", err)
	}
	if res.InputKind != LookupKindISBN || res.MatchedBy != "isbn13" || res.Work == nil || res.Work.ID != dune.ID || spy.isbnCalls != 0 || spy.asinCalls != 0 {
		t.Fatalf("amazon ISBN link unexpected result: %+v (spy=%+v)", res, spy)
	}
}
