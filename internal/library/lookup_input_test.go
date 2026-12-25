package library

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseLookupInput(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		raw  string
		want LookupInput
	}{
		{
			name: "empty",
			raw:  "   \n\t  ",
			want: LookupInput{Kind: LookupKindText},
		},
		{
			name: "plain title",
			raw:  "The Left Hand of Darkness",
			want: LookupInput{Raw: "The Left Hand of Darkness", Kind: LookupKindText, Text: "The Left Hand of Darkness"},
		},
		{
			name: "ten-letter word starting with B is text not ASIN",
			raw:  "BOOKKEEPER",
			want: LookupInput{Raw: "BOOKKEEPER", Kind: LookupKindText, Text: "BOOKKEEPER"},
		},
		{
			name: "near-ASIN lengths and chars stay text",
			raw:  "B00ABC-234",
			want: LookupInput{Raw: "B00ABC-234", Kind: LookupKindText, Text: "B00ABC-234"},
		},
		{
			name: "bare 11-char B-string stays text",
			raw:  "B0123456789",
			want: LookupInput{Raw: "B0123456789", Kind: LookupKindText, Text: "B0123456789"},
		},
		{
			name: "non-amazon url stays text",
			raw:  "https://example.com/books/dune",
			want: LookupInput{Raw: "https://example.com/books/dune", Kind: LookupKindText, Text: "https://example.com/books/dune"},
		},
		{
			name: "spoofed amazon domain stays text",
			raw:  "https://amazon.evil.com/dp/B08GB58KD5",
			want: LookupInput{Raw: "https://amazon.evil.com/dp/B08GB58KD5", Kind: LookupKindText, Text: "https://amazon.evil.com/dp/B08GB58KD5"},
		},
		{
			name: "notamazon domain stays text",
			raw:  "https://notamazon.com/dp/B08GB58KD5",
			want: LookupInput{Raw: "https://notamazon.com/dp/B08GB58KD5", Kind: LookupKindText, Text: "https://notamazon.com/dp/B08GB58KD5"},
		},
		{
			name: "three-label spoofed suffix stays text",
			raw:  "https://amazon.com.evil.org/dp/B08GB58KD5",
			want: LookupInput{Raw: "https://amazon.com.evil.org/dp/B08GB58KD5", Kind: LookupKindText, Text: "https://amazon.com.evil.org/dp/B08GB58KD5"},
		},
		{
			name: "bare ISBN-10",
			raw:  "0-441-17271-7",
			want: LookupInput{Raw: "0-441-17271-7", Kind: LookupKindISBN, ISBN10: "0441172717", ISBN13: "9780441172719"},
		},
		{
			name: "bare ISBN-10 with X check digit",
			raw:  "080442957X",
			want: LookupInput{Raw: "080442957X", Kind: LookupKindISBN, ISBN10: "080442957X", ISBN13: "9780804429573"},
		},
		{
			name: "bare ISBN-13",
			raw:  "978-0-441-17271-9",
			want: LookupInput{Raw: "978-0-441-17271-9", Kind: LookupKindISBN, ISBN10: "0441172717", ISBN13: "9780441172719"},
		},
		{
			name: "bare kindle ASIN trimmed and uppercased",
			raw:  "  b08gb58kd5  ",
			want: LookupInput{Raw: "b08gb58kd5", Kind: LookupKindASIN, ASIN: "B08GB58KD5"},
		},
		{
			name: "amazon dp URL with ISBN-10 and slug",
			raw:  "https://www.amazon.com/Dune-Frank-Herbert/dp/0441172717/ref=tmm_pap_swatch_0",
			want: LookupInput{
				Raw:    "https://www.amazon.com/Dune-Frank-Herbert/dp/0441172717/ref=tmm_pap_swatch_0",
				Kind:   LookupKindISBN,
				ISBN10: "0441172717",
				ISBN13: "9780441172719",
				Text:   "Dune Frank Herbert",
			},
		},
		{
			name: "amazon gp product URL with ISBN-10",
			raw:  "https://www.amazon.com/gp/product/0441172717",
			want: LookupInput{
				Raw:    "https://www.amazon.com/gp/product/0441172717",
				Kind:   LookupKindISBN,
				ISBN10: "0441172717",
				ISBN13: "9780441172719",
			},
		},
		{
			name: "amazon dp URL with ASIN and ebook slug",
			raw:  "https://www.amazon.com/Project-Hail-Mary-Andy-Weir-ebook/dp/B08GB58KD5/ref=sr_1_1?crid=123",
			want: LookupInput{
				Raw:  "https://www.amazon.com/Project-Hail-Mary-Andy-Weir-ebook/dp/B08GB58KD5/ref=sr_1_1?crid=123",
				Kind: LookupKindKindleLink,
				ASIN: "B08GB58KD5",
				Text: "Project Hail Mary Andy Weir",
			},
		},
		{
			name: "amazon dp URL with localized prefix and percent-encoded slug",
			raw:  "https://www.amazon.de/-/en/The-Way-of-Kings%3A-Book-One-ebook/dp/B003P2WO5E",
			want: LookupInput{
				Raw:  "https://www.amazon.de/-/en/The-Way-of-Kings%3A-Book-One-ebook/dp/B003P2WO5E",
				Kind: LookupKindKindleLink,
				ASIN: "B003P2WO5E",
				Text: "The Way of Kings: Book One",
			},
		},
		{
			name: "amazon uk gp product URL",
			raw:  "https://www.amazon.co.uk/gp/product/b08gb58kd5/ref=ppx_yo_dt_b_d_asin",
			want: LookupInput{
				Raw:  "https://www.amazon.co.uk/gp/product/b08gb58kd5/ref=ppx_yo_dt_b_d_asin",
				Kind: LookupKindKindleLink,
				ASIN: "B08GB58KD5",
			},
		},
		{
			name: "amazon mobile gp aw d URL",
			raw:  "https://m.amazon.com/gp/aw/d/B08GB58KD5?psc=1",
			want: LookupInput{
				Raw:  "https://m.amazon.com/gp/aw/d/B08GB58KD5?psc=1",
				Kind: LookupKindKindleLink,
				ASIN: "B08GB58KD5",
			},
		},
		{
			name: "amazon jp URL with smile subdomain",
			raw:  "https://smile.amazon.co.jp/dp/B08GB58KD5",
			want: LookupInput{
				Raw:  "https://smile.amazon.co.jp/dp/B08GB58KD5",
				Kind: LookupKindKindleLink,
				ASIN: "B08GB58KD5",
			},
		},
		{
			name: "schemeless amazon URL",
			raw:  "www.amazon.com.au/dp/B08GB58KD5",
			want: LookupInput{
				Raw:  "www.amazon.com.au/dp/B08GB58KD5",
				Kind: LookupKindKindleLink,
				ASIN: "B08GB58KD5",
			},
		},
		{
			name: "read.amazon.com asin query param",
			raw:  "https://read.amazon.com/?asin=B08GB58KD5",
			want: LookupInput{
				Raw:  "https://read.amazon.com/?asin=B08GB58KD5",
				Kind: LookupKindKindleLink,
				ASIN: "B08GB58KD5",
			},
		},
		{
			name: "read.amazon.co.uk kshare with uppercase ASIN param",
			raw:  "https://read.amazon.co.uk/kp/kshare?ref=foo&ASIN=b08gb58kd5&id=xyz",
			want: LookupInput{
				Raw:  "https://read.amazon.co.uk/kp/kshare?ref=foo&ASIN=b08gb58kd5&id=xyz",
				Kind: LookupKindKindleLink,
				ASIN: "B08GB58KD5",
			},
		},
		{
			name: "kindle URI scheme",
			raw:  "kindle://book?action=open&asin=B00B7NPRY8",
			want: LookupInput{
				Raw:  "kindle://book?action=open&asin=B00B7NPRY8",
				Kind: LookupKindKindleLink,
				ASIN: "B00B7NPRY8",
			},
		},
		{
			name: "multiline kindle share with a.co short link",
			raw:  "Check out this book: \"Project Hail Mary\" by Andy Weir\nhttps://a.co/d/0abc1234",
			want: LookupInput{
				Raw:  "Check out this book: \"Project Hail Mary\" by Andy Weir\nhttps://a.co/d/0abc1234",
				Kind: LookupKindKindleShare,
				Text: "Project Hail Mary by Andy Weir",
			},
		},
		{
			name: "multiline kindle share with boilerplate before and after",
			raw:  "I think you might like this book – \"The Hobbit\" by J. R. R. Tolkien.\n\nStart reading it for free: https://amzn.eu/d/xyz123",
			want: LookupInput{
				Raw:  "I think you might like this book – \"The Hobbit\" by J. R. R. Tolkien.\n\nStart reading it for free: https://amzn.eu/d/xyz123",
				Kind: LookupKindKindleShare,
				Text: "The Hobbit by J. R. R. Tolkien",
			},
		},
		{
			name: "multiline kindle share with amazon ASIN URL prefers share text over slug",
			raw:  "I'm reading \"Project Hail Mary\" by Andy Weir. Check it out on Amazon!\nhttps://www.amazon.com/Hail-Mary-Novel-ebook/dp/B08GB58KD5/ref=cm_sw_r_kb_dp_123",
			want: LookupInput{
				Raw:  "I'm reading \"Project Hail Mary\" by Andy Weir. Check it out on Amazon!\nhttps://www.amazon.com/Hail-Mary-Novel-ebook/dp/B08GB58KD5/ref=cm_sw_r_kb_dp_123",
				Kind: LookupKindKindleLink,
				ASIN: "B08GB58KD5",
				Text: "Project Hail Mary by Andy Weir",
			},
		},
		{
			name: "kindle share with browser-stripped newline before https",
			raw:  "Check out this book: \"Project Hail Mary\" by Andy Weirhttps://a.co/d/0abc1234",
			want: LookupInput{
				Raw:  "Check out this book: \"Project Hail Mary\" by Andy Weirhttps://a.co/d/0abc1234",
				Kind: LookupKindKindleShare,
				Text: "Project Hail Mary by Andy Weir",
			},
		},
		{
			name: "kindle share with browser-stripped newline before kindle URI",
			raw:  "\"Dune\" by Frank Herbertkindle://book?action=open&asin=B00B7NPRY8",
			want: LookupInput{
				Raw:  "\"Dune\" by Frank Herbertkindle://book?action=open&asin=B00B7NPRY8",
				Kind: LookupKindKindleLink,
				ASIN: "B00B7NPRY8",
				Text: "Dune by Frank Herbert",
			},
		},
		{
			name: "bare a.co short link",
			raw:  "https://a.co/d/0AbC1234",
			want: LookupInput{
				Raw:    "https://a.co/d/0AbC1234",
				Kind:   LookupKindShortLink,
				Notice: ShortLinkNotice,
			},
		},
		{
			name: "schemeless a.co short link",
			raw:  "a.co/d/0AbC1234",
			want: LookupInput{
				Raw:    "a.co/d/0AbC1234",
				Kind:   LookupKindShortLink,
				Notice: ShortLinkNotice,
			},
		},
		{
			name: "amzn.to short link",
			raw:  "https://amzn.to/3abc123",
			want: LookupInput{
				Raw:    "https://amzn.to/3abc123",
				Kind:   LookupKindShortLink,
				Notice: ShortLinkNotice,
			},
		},
		{
			name: "boilerplate-only share with a.co becomes short_link",
			raw:  "Start reading this book for free:\nhttps://a.co/d/0abc1234",
			want: LookupInput{
				Raw:    "Start reading this book for free:\nhttps://a.co/d/0abc1234",
				Kind:   LookupKindShortLink,
				Notice: ShortLinkNotice,
			},
		},
		{
			name: "amazon URL without ASIN or slug becomes short_link notice",
			raw:  "https://www.amazon.com/s?k=dune",
			want: LookupInput{
				Raw:    "https://www.amazon.com/s?k=dune",
				Kind:   LookupKindShortLink,
				Notice: ShortLinkNotice,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseLookupInput(tc.raw)
			if got != tc.want {
				t.Fatalf("ParseLookupInput(%q) =\n%+v\nwant\n%+v", tc.raw, got, tc.want)
			}
		})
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
