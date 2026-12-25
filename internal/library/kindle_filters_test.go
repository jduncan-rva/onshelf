package library

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestKindleAndEbookFilters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, s, conn, alice, bob := openExportTestDB(t)

	// Helper to create a work and optionally attach page_count / duration_seconds on its first edition.
	create := func(owner string, in CreateWorkInput, pages, duration int) *WorkDetail {
		t.Helper()
		w, err := s.CreateWork(ctx, owner, in)
		if err != nil {
			t.Fatalf("create %q: %v", in.Title, err)
		}
		if pages > 0 || duration > 0 {
			var edID string
			if len(w.Editions) > 0 {
				edID = w.Editions[0].ID
			} else {
				edID = "ed-" + w.ID
				format := in.Format
				if format == "" {
					format = "ebook"
				}
				if _, err := conn.ExecContext(ctx, `INSERT INTO editions (id, work_id, format, created_at) VALUES (?, ?, ?, 1)`, edID, w.ID, format); err != nil {
					t.Fatalf("insert edition for %q: %v", in.Title, err)
				}
			}
			if _, err := conn.ExecContext(ctx, `UPDATE editions SET page_count = ?, duration_seconds = ? WHERE id = ?`, pages, duration, edID); err != nil {
				t.Fatalf("update edition lengths for %q: %v", in.Title, err)
			}
		}
		return w
	}

	// Alice owns:
	// - PrintOnly (paperback, 200p, tbr)
	// - PlainEbook (ebook, no provider, 220p + 20h duration on edition, read)
	// - DesertShort (ebook, kindle, B00KNDL001, 180p + 20h duration, tbr)
	// - OceanLong (ebook, kindle, B00KNDL002, 600p, reading)
	// - AudioOnly (audiobook, B00AUDL001, 20h, tbr)
	// - SharedWork (Alice owns paperback, Bob owns kindle copy B00BOBK001)
	// - UnownedTBR (Alice has unowned TBR, Bob owns kindle copy B00BOBK002)
	// Bob only:
	// - BobOnly (kindle, invisible to Alice)
	create(alice, CreateWorkInput{Title: "PrintOnly", Format: "paperback", Owned: true}, 200, 0)
	create(alice, CreateWorkInput{Title: "PlainEbook", Format: "ebook", Owned: true, Status: "read"}, 220, 20*3600)
	create(alice, CreateWorkInput{Title: "DesertShort", Provider: "kindle", ASIN: "B00KNDL001", Owned: true}, 180, 20*3600)
	create(alice, CreateWorkInput{Title: "OceanLong", Provider: "kindle", ASIN: "B00KNDL002", Owned: true, Status: "reading"}, 600, 0)
	create(alice, CreateWorkInput{Title: "AudioOnly", Format: "audiobook", ASIN: "B00AUDL001", Owned: true}, 0, 20*3600)
	shared := create(alice, CreateWorkInput{Title: "SharedWork", Format: "paperback", Owned: true}, 350, 0)
	if _, err := s.AddCopy(ctx, bob, shared.ID, CopyInput{Provider: "kindle", KindleASIN: "B00BOBK001"}); err != nil {
		t.Fatalf("bob kindle on shared: %v", err)
	}
	unowned := create(bob, CreateWorkInput{Title: "UnownedTBR", Provider: "kindle", ASIN: "B00BOBK002", Owned: true}, 0, 0)
	mustUpsert(t, s, alice, unowned.ID, UserStateInput{Status: valPtr("tbr")})
	create(bob, CreateWorkInput{Title: "BobOnly", Provider: "kindle", ASIN: "B00BOBK003", Owned: true}, 250, 0)

	titles := func(user string, f ListFilter) []string {
		t.Helper()
		works, total, err := s.ListWorks(ctx, user, f)
		if err != nil {
			t.Fatalf("ListWorks(%+v): %v", f, err)
		}
		if total != len(works) {
			t.Fatalf("ListWorks(%+v): total=%d len=%d", f, total, len(works))
		}
		out := make([]string, len(works))
		for i, w := range works {
			out[i] = w.Title
		}
		slices.Sort(out)
		return out
	}

	for name, tc := range map[string]struct {
		user string
		f    ListFilter
		want []string
	}{
		"format ebook":                   {alice, ListFilter{Format: " EBOOK "}, []string{"DesertShort", "OceanLong", "PlainEbook"}},
		"provider kindle":                {alice, ListFilter{Provider: " KINDLE "}, []string{"DesertShort", "OceanLong"}},
		"provider all matches default":   {alice, ListFilter{Provider: "all", Format: "ebook"}, []string{"DesertShort", "OceanLong", "PlainEbook"}},
		"ebook + not_owned is empty":     {alice, ListFilter{Format: "ebook", Ownership: "not_owned"}, []string{}},
		"kindle + not_owned is empty":    {alice, ListFilter{Provider: "kindle", Ownership: "not_owned"}, []string{}},
		"kindle + owned":                 {alice, ListFilter{Provider: "kindle", Ownership: "owned"}, []string{"DesertShort", "OceanLong"}},
		"ebook + reading_state tbr":      {alice, ListFilter{Format: "ebook", ReadingState: "tbr"}, []string{"DesertShort"}},
		"ebook + reading_state read":     {alice, ListFilter{Format: "ebook", ReadingState: "read"}, []string{"PlainEbook"}},
		"kindle + reading_state reading": {alice, ListFilter{Provider: "kindle", ReadingState: "reading"}, []string{"OceanLong"}},
		"ebook + physical is empty":      {alice, ListFilter{Format: "physical", Provider: "kindle"}, []string{}},
		// Length with format=ebook uses page count, NOT duration (20h editions are short by pages, never long).
		"ebook short uses pages":  {alice, ListFilter{Format: "ebook", Length: "short"}, []string{"DesertShort", "PlainEbook"}},
		"ebook long uses pages":   {alice, ListFilter{Format: "ebook", Length: "long"}, []string{"OceanLong"}},
		"kindle short uses pages": {alice, ListFilter{Format: "ebook", Provider: "kindle", Length: "short"}, []string{"DesertShort"}},
		"kindle long uses pages":  {alice, ListFilter{Format: "ebook", Provider: "kindle", Length: "long"}, []string{"OceanLong"}},
		// Cross-user isolation: Bob sees only his own Kindle copies.
		"bob provider kindle": {bob, ListFilter{Provider: "kindle"}, []string{"BobOnly", "SharedWork", "UnownedTBR"}},
		"bob format ebook":    {bob, ListFilter{Format: "ebook"}, []string{"BobOnly", "SharedWork", "UnownedTBR"}},
		// Provider never enters works_fts.
		"free text kindle matches none": {alice, ListFilter{Query: "kindle"}, []string{}},
	} {
		if got := titles(tc.user, tc.f); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}

	// Verify provider does not appear in works_fts even directly.
	var ftsHits int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(1) FROM works_fts WHERE works_fts MATCH 'kindle'`).Scan(&ftsHits); err != nil {
		t.Fatalf("query works_fts: %v", err)
	}
	if ftsHits != 0 {
		t.Fatalf("works_fts matched 'kindle' %d times; want 0", ftsHits)
	}

	// Invalid filter values are rejected with ErrInvalidInput.
	for name, f := range map[string]ListFilter{
		"bad format":   {Format: "kobo"},
		"bad provider": {Provider: "kobo"},
	} {
		if _, _, err := s.ListWorks(ctx, alice, f); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: err = %v, want ErrInvalidInput", name, err)
		}
	}
}

func TestSearchWorksASINExactAndSkipsProviders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, s, _, alice, bob := openExportTestDB(t)

	w1, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "First Kindle", Provider: "kindle", ASIN: "B00KNDL001", Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	w2, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Audio Match", Format: "audiobook", ASIN: "B00AUDL001", Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateWork(ctx, bob, CreateWorkInput{Title: "Bob Secret", Provider: "kindle", ASIN: "B00BOBK999", Owned: true}); err != nil {
		t.Fatal(err)
	}

	emb := &fakeQueryEmbedder{vec: []float32{1, 0, 0}}
	rr := &fakeReranker{weights: map[string]float64{"First": 1}}
	providers := SearchProviders{Embedder: emb, Reranker: rr}

	for name, tc := range map[string]struct {
		query string
		want  []string
	}{
		"kindle lowercase trimmed": {query: " b00kndl001 ", want: []string{w1.ID}},
		"audiobook exact asin":     {query: "B00AUDL001", want: []string{w2.ID}},
		"invisible bob asin":       {query: "B00BOBK999", want: []string{}},
		"missing valid asin":       {query: "B00MISS999", want: []string{}},
	} {
		res, err := s.SearchWorks(ctx, alice, ListFilter{Query: tc.query}, providers)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := make([]string, len(res.Works))
		for i, w := range res.Works {
			got[i] = w.ID
		}
		if res.SearchMode != SearchModeLexical || res.SearchWarning != "" || res.Reranked {
			t.Fatalf("%s: mode=%q warning=%q reranked=%v, want lexical", name, res.SearchMode, res.SearchWarning, res.Reranked)
		}
		if res.Total != len(tc.want) || !slices.Equal(got, tc.want) {
			t.Fatalf("%s: got %v total=%d, want %v", name, got, res.Total, tc.want)
		}
	}
	if emb.calls != 0 || rr.calls != 0 {
		t.Fatalf("ASIN queries called embedder=%d reranker=%d, want 0/0", emb.calls, rr.calls)
	}
}
