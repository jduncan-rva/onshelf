package library

import (
	"context"
	"testing"
)

func TestNormalizeTextAndWorkNormalizedKey(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "ascii lower and punctuation", in: "  Hello---World!  ", want: "hello world"},
		{name: "ascii apostrophe", in: "Don't Stop!", want: "don t stop"},
		{name: "ascii digits", in: "Fahrenheit 451", want: "fahrenheit 451"},
		{name: "accented latin french", in: "Les Misérables", want: "les mis rables"},
		{name: "accented latin trailing", in: "Charlotte Brontë", want: "charlotte bront"},
		{name: "decomposed latin mark", in: "e\u0301clair", want: "e clair"},
		{name: "cjk title three body", in: "三体", want: "三体"},
		{name: "cjk author liu cixin", in: "刘慈欣", want: "刘慈欣"},
		{name: "cjk title white night", in: "白夜行", want: "白夜行"},
		{name: "cjk author higashino", in: "東野圭吾", want: "東野圭吾"},
		{name: "cyrillic mixed case", in: "Война и Мир", want: "война и мир"},
		{name: "cyrillic with punctuation", in: "Преступление и наказание!", want: "преступление и наказание"},
		{name: "devanagari with vowel mark", in: "किताब", want: "किताब"},
		{name: "arabic indic digits", in: "كتاب ١٢٣", want: "كتاب ١٢٣"},
		{name: "punctuation only", in: "!!! ... ---", want: ""},
		{name: "emoji only", in: "📚✨", want: ""},
		{name: "empty", in: "   ", want: ""},
	}
	for _, tc := range cases {
		if got := NormalizeText(tc.in); got != tc.want {
			t.Errorf("%s: NormalizeText(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}

	kThreeBody := WorkNormalizedKey("三体", "刘慈欣")
	kWhiteNight := WorkNormalizedKey("白夜行", "東野圭吾")
	kWarAndPeace := WorkNormalizedKey("Война и мир", "Лев Толстой")
	kCrime := WorkNormalizedKey("Преступление и наказание", "Фёдор Достоевский")

	if kThreeBody != "三体::刘慈欣" {
		t.Errorf("WorkNormalizedKey(三体, 刘慈欣) = %q, want %q", kThreeBody, "三体::刘慈欣")
	}
	if kWhiteNight != "白夜行::東野圭吾" {
		t.Errorf("WorkNormalizedKey(白夜行, 東野圭吾) = %q, want %q", kWhiteNight, "白夜行::東野圭吾")
	}
	if kThreeBody == kWhiteNight || kThreeBody == "" || kWhiteNight == "" {
		t.Errorf("CJK keys must be distinct and nonempty: %q vs %q", kThreeBody, kWhiteNight)
	}
	if kWarAndPeace == kCrime || kWarAndPeace == "" || kCrime == "" {
		t.Errorf("Cyrillic keys must be distinct and nonempty: %q vs %q", kWarAndPeace, kCrime)
	}

	if got := WorkNormalizedKey("Les Misérables", "Victor Hugo"); got != "les mis rables::victor hugo" {
		t.Errorf("Les Misérables key = %q, want %q", got, "les mis rables::victor hugo")
	}
	if got := WorkNormalizedKey("The Catcher in the Rye", "J. D. Salinger"); got != "catcher in the rye::j d salinger" {
		t.Errorf("The Catcher in the Rye key = %q, want %q", got, "catcher in the rye::j d salinger")
	}
	if got := WorkNormalizedKey("Charlotte Brontë", "Charlotte Brontë"); got != "charlotte bront::charlotte bront" {
		t.Errorf("Charlotte Brontë key = %q, want %q", got, "charlotte bront::charlotte bront")
	}
}

func TestUnicodeWorkMatching(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, userID := catalogFixture(t)

	first, err := store.CommitWork(ctx, userID, CreateWorkInput{
		Title:   "三体",
		Authors: []string{"刘慈欣"},
	})
	if err != nil {
		t.Fatalf("create 三体: %v", err)
	}
	if !first.Created {
		t.Fatalf("expected 三体 to be created")
	}

	second, err := store.CommitWork(ctx, userID, CreateWorkInput{
		Title:   "白夜行",
		Authors: []string{"東野圭吾"},
	})
	if err != nil {
		t.Fatalf("create 白夜行: %v", err)
	}
	if !second.Created || second.WorkID == first.WorkID {
		t.Fatalf("expected distinct created work for 白夜行: first=%+v second=%+v", first, second)
	}

	dup, err := store.CommitWork(ctx, userID, CreateWorkInput{
		Title:   "三体",
		Authors: []string{"刘慈欣"},
	})
	if err != nil {
		t.Fatalf("re-create 三体: %v", err)
	}
	if dup.Created || dup.WorkID != first.WorkID {
		t.Fatalf("expected duplicate 三体 to match %s, got %+v", first.WorkID, dup)
	}

	// Verify non-Latin author is persisted instead of dropped.
	detail, err := store.GetWork(ctx, userID, first.WorkID)
	if err != nil {
		t.Fatalf("get 三体: %v", err)
	}
	if len(detail.Authors) != 1 || detail.Authors[0].Name != "刘慈欣" {
		t.Fatalf("expected author 刘慈欣 persisted, got %#v", detail.Authors)
	}

	// Punctuation-only titles must not merge, with or without an author.
	p1, err := store.CommitWork(ctx, userID, CreateWorkInput{Title: "!!!"})
	if err != nil {
		t.Fatalf("create !!!: %v", err)
	}
	p2, err := store.CommitWork(ctx, userID, CreateWorkInput{Title: "???"})
	if err != nil {
		t.Fatalf("create ???: %v", err)
	}
	if !p1.Created || !p2.Created || p1.WorkID == p2.WorkID {
		t.Fatalf("punctuation-only titles merged: p1=%+v p2=%+v", p1, p2)
	}

	pAuth1, err := store.CommitWork(ctx, userID, CreateWorkInput{Title: "!!!", Authors: []string{"Same Author"}})
	if err != nil {
		t.Fatalf("create !!! with author: %v", err)
	}
	pAuth2, err := store.CommitWork(ctx, userID, CreateWorkInput{Title: "???", Authors: []string{"Same Author"}})
	if err != nil {
		t.Fatalf("create ??? with author: %v", err)
	}
	if !pAuth1.Created || !pAuth2.Created || pAuth1.WorkID == pAuth2.WorkID {
		t.Fatalf("punctuation-only titles with same author merged: %+v vs %+v", pAuth1, pAuth2)
	}
}
