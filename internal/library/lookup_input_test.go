package library

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type lookupInputCorpus struct {
	ShortLinkNotice string            `json:"short_link_notice"`
	Cases           []lookupInputCase `json:"cases"`
}

type lookupInputCase struct {
	Name   string `json:"name"`
	Input  string `json:"input"`
	Kind   string `json:"kind"`
	ISBN13 string `json:"isbn13"`
	ASIN   string `json:"asin"`
	Text   string `json:"text"`
}

func TestParseLookupInput(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile(filepath.Join("testdata", "lookup_input_cases.json"))
	if err != nil {
		t.Fatalf("read lookup input corpus: %v", err)
	}
	var corpus lookupInputCorpus
	if err := json.Unmarshal(data, &corpus); err != nil {
		t.Fatalf("decode lookup input corpus: %v", err)
	}
	if corpus.ShortLinkNotice == "" {
		t.Fatal("corpus short_link_notice must not be empty")
	}
	if ShortLinkNotice != corpus.ShortLinkNotice {
		t.Fatalf("ShortLinkNotice = %q, want corpus %q", ShortLinkNotice, corpus.ShortLinkNotice)
	}
	if len(corpus.Cases) == 0 {
		t.Fatal("corpus cases must not be empty")
	}

	for _, tc := range corpus.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			wantNotice := ""
			if tc.Kind == LookupKindShortLink {
				wantNotice = corpus.ShortLinkNotice
			}
			got := ParseLookupInput(tc.Input)
			if got.Raw != strings.TrimSpace(tc.Input) ||
				got.Kind != tc.Kind ||
				got.ISBN13 != tc.ISBN13 ||
				got.ASIN != tc.ASIN ||
				got.Text != tc.Text ||
				got.Notice != wantNotice {
				t.Fatalf(
					"ParseLookupInput(%q) =\n%+v\nwant Raw=%q Kind=%q ISBN13=%q ASIN=%q Text=%q Notice=%q",
					tc.Input, got,
					strings.TrimSpace(tc.Input), tc.Kind, tc.ISBN13, tc.ASIN, tc.Text, wantNotice,
				)
			}
		})
	}
}

func TestParseLookupInputISBN10(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		raw    string
		isbn10 string
		isbn13 string
	}{
		{"0-441-17271-7", "0441172717", "9780441172719"},
		{"080442957x", "080442957X", "9780804429573"},
		{"978-0-441-17271-9", "0441172717", "9780441172719"},
	} {
		got := ParseLookupInput(tc.raw)
		if got.Kind != LookupKindISBN || got.ISBN10 != tc.isbn10 || got.ISBN13 != tc.isbn13 {
			t.Fatalf("ParseLookupInput(%q) = %+v, want ISBN10=%q ISBN13=%q", tc.raw, got, tc.isbn10, tc.isbn13)
		}
	}
}

func TestLookupContractJSONFields(t *testing.T) {
	t.Parallel()

	candBytes, err := json.Marshal(CandidateBook{Title: "Dune", Authors: []string{"Frank Herbert"}, ASIN: "B00B7NPRY8"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(candBytes), `"asin":"B00B7NPRY8"`) {
		t.Fatalf("CandidateBook missing asin field: %s", candBytes)
	}

	checkBytes, err := json.Marshal(CheckResult{
		Query:       "https://a.co/d/abc",
		ASIN:        "B00B7NPRY8",
		InputKind:   LookupKindShortLink,
		InputNotice: ShortLinkNotice,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"asin":"B00B7NPRY8"`, `"input_kind":"short_link"`, `"input_notice":`} {
		if !strings.Contains(string(checkBytes), want) {
			t.Fatalf("CheckResult missing %s: %s", want, checkBytes)
		}
	}
}
