package library

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestOwnershipMetadataAndLinksAcrossViews(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	const serverA = "https://abs-a.example"
	const serverB = "https://abs-b.example"
	linkABSConnection(t, s, alice, serverA, []byte("tokA"))
	linkABSConnection(t, s, bob, serverB, []byte("tokB"))

	pos1 := 1.0
	rating := 4.5
	mixed, err := s.CreateWork(ctx, alice, CreateWorkInput{
		Title:          "Mixed Book",
		Authors:        []string{"Author One"},
		ISBN:           "9780441172719",
		SeriesName:     "Ownership Saga",
		SeriesPosition: &pos1,
		Format:         "hardcover",
		Owned:          true,
		Status:         "reading",
		Rating:         &rating,
		Tags:           []string{"alice-secret"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Duplicate format and quantity > 1 to verify distinct sorted owned_formats and full owned_copies total.
	if _, err := s.AddCopy(ctx, alice, mixed.ID, CopyInput{Format: "hardcover", Quantity: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddCopy(ctx, alice, mixed.ID, CopyInput{Format: "ebook", Quantity: 1}); err != nil {
		t.Fatal(err)
	}
	// Manual audiobook copy claiming source="audiobookshelf" must not produce a link.
	if _, err := s.AddCopy(ctx, alice, mixed.ID, CopyInput{Format: "audiobook", Source: "audiobookshelf", Quantity: 1}); err != nil {
		t.Fatal(err)
	}
	// Two managed audiobook copies synced by different users: lexicographically first URL wins deterministically.
	laterURL := serverB + "/item/li_zzz"
	earlierURL := serverA + "/item/li_aaa"
	if _, err := s.ReconcileAudiobookInventory(ctx, bob, serverB, []AudiobookInventoryItem{
		{Title: "Mixed Book", Author: "Author One", ISBN: "9780441172719", ItemURL: laterURL},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReconcileAudiobookInventory(ctx, alice, serverA, []AudiobookInventoryItem{
		{Title: "Mixed Book", Author: "Author One", ISBN: "9780441172719", ItemURL: earlierURL},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddToUpNext(ctx, bob, mixed.ID, nil); err != nil {
		t.Fatal(err)
	}

	// Non-audiobook or malformed URL rows directly in DB must never surface as audiobookshelf_url.
	badURLWork, err := s.CreateWork(ctx, alice, CreateWorkInput{
		Title: "Bad Link Book", Authors: []string{"Author Two"}, Format: "audiobook",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO copies (id, work_id, format, quantity, owner_user_id, source, audiobookshelf_url, created_at, updated_at)
		VALUES
			('c_bad_fmt', ?, 'hardcover', 1, ?, 'audiobookshelf', 'https://abs-a.example/item/li_wrongfmt', 1, 1),
			('c_bad_url', ?, 'audiobook', 1, ?, 'audiobookshelf', 'https://abs-a.example/item/li_bad?token=secret', 2, 2),
			('c_js_url',  ?, 'audiobook', 1, ?, 'audiobookshelf', 'javascript:alert(1)/item/x', 3, 3)
	`, badURLWork.ID, alice, badURLWork.ID, alice, badURLWork.ID, alice); err != nil {
		t.Fatal(err)
	}

	// Unowned work with audiobook edition and audiobook read run must still have empty owned_formats and no link.
	unowned, err := s.CreateWork(ctx, alice, CreateWorkInput{
		Title: "Unowned Audio Edition", Authors: []string{"Author Three"}, Format: "audiobook", Status: "tbr",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddReadRun(ctx, alice, unowned.ID, ReadRunInput{Format: "audiobook", Status: "finished", FinishedAt: "2026-01-01"}); err != nil {
		t.Fatal(err)
	}

	wantMixedFormats := []string{"audiobook", "ebook", "hardcover"}
	wantCopies, wantURL := 6, earlierURL
	assertMixed := func(label string, ws WorkSummary) {
		t.Helper()
		if !ws.Owned || ws.OwnedCopies != wantCopies || !reflect.DeepEqual(ws.OwnedFormats, wantMixedFormats) || ws.AudiobookshelfURL != wantURL {
			t.Fatalf("%s: got owned=%v copies=%d formats=%v url=%q", label, ws.Owned, ws.OwnedCopies, ws.OwnedFormats, ws.AudiobookshelfURL)
		}
	}

	for _, userID := range []string{alice, bob} {
		if userID == bob {
			wantCopies, wantURL, wantMixedFormats = 1, laterURL, []string{"audiobook"}
		}
		// ListWorks
		list, total, err := s.ListWorks(ctx, userID, ListFilter{Query: "Mixed Book"})
		if err != nil || total != 1 || len(list) != 1 {
			t.Fatalf("user %s ListWorks: total=%d len=%d err=%v", userID, total, len(list), err)
		}
		assertMixed("ListWorks/"+userID, list[0])

		// GetWork
		detail, err := s.GetWork(ctx, userID, mixed.ID)
		if err != nil {
			t.Fatal(err)
		}
		assertMixed("GetWork/"+userID, detail.WorkSummary)
		if userID == bob && (detail.UserStatus != "none" || detail.UserRating != nil || len(detail.Tags) != 0) {
			t.Fatalf("bob leaked alice personal state: %+v", detail)
		}

		// GetSeries
		series, err := s.GetSeries(ctx, userID, mixed.Series[0].ID)
		if err != nil || len(series.Entries) != 1 {
			t.Fatalf("user %s GetSeries: err=%v entries=%+v", userID, err, series)
		}
		assertMixed("GetSeries/"+userID, series.Entries[0].Work)

		// CheckBook (both Work and text Matches)
		chk, err := s.CheckBook(ctx, userID, "Mixed Book", nil)
		if err != nil || chk.Work == nil || len(chk.Matches) != 1 {
			t.Fatalf("user %s CheckBook: chk=%+v err=%v", userID, chk, err)
		}
		assertMixed("CheckBook.Work/"+userID, chk.Work.WorkSummary)
		assertMixed("CheckBook.Matches/"+userID, chk.Matches[0])

		// OfflineWorks
		offline, err := s.OfflineWorks(ctx, userID)
		if err != nil {
			t.Fatal(err)
		}
		var offMixed OfflineWork
		for _, ow := range offline {
			if ow.ID == mixed.ID {
				offMixed = ow
			}
		}
		if offMixed.OwnedCopies != wantCopies || !reflect.DeepEqual(offMixed.OwnedFormats, wantMixedFormats) ||
			offMixed.AudiobookshelfURL != wantURL || offMixed.Verdict != chk.Verdict || offMixed.Headline != chk.Headline {
			t.Fatalf("user %s OfflineWorks mixed mismatch: off=%+v chk=%+v", userID, offMixed, chk)
		}
	}

	// Up Next for bob carries ownership metadata.
	queue, qTotal, err := s.GetUpNext(ctx, bob)
	if err != nil || qTotal != 1 || len(queue) != 1 {
		t.Fatalf("GetUpNext bob: total=%d queue=%+v err=%v", qTotal, queue, err)
	}
	assertMixed("GetUpNext/bob", queue[0])

	// Bad link work must omit audiobookshelf_url and keep its raw formats.
	badDetail, err := s.GetWork(ctx, alice, badURLWork.ID)
	if err != nil {
		t.Fatal(err)
	}
	if badDetail.AudiobookshelfURL != "" || len(badDetail.OwnedFormats) != 0 || badDetail.OwnedCopies != 0 {
		t.Fatalf("badURLWork leaked link or miscounted: %+v", badDetail.WorkSummary)
	}
	badJSON, err := json.Marshal(badDetail.WorkSummary)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(badJSON), "audiobookshelf_url") {
		t.Fatalf("badURLWork JSON exposed audiobookshelf_url: %s", badJSON)
	}

	// Unowned work emits non-null empty owned_formats [] and omits audiobookshelf_url.
	unownedDetail, err := s.GetWork(ctx, alice, unowned.ID)
	if err != nil {
		t.Fatal(err)
	}
	if unownedDetail.Owned || unownedDetail.OwnedCopies != 0 || unownedDetail.OwnedFormats == nil || len(unownedDetail.OwnedFormats) != 0 || unownedDetail.AudiobookshelfURL != "" {
		t.Fatalf("unowned detail unexpected ownership: %+v", unownedDetail.WorkSummary)
	}
	unownedJSON, err := json.Marshal(unownedDetail.WorkSummary)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unownedJSON), `"owned_formats":[]`) || strings.Contains(string(unownedJSON), "audiobookshelf_url") {
		t.Fatalf("unowned summary JSON = %s", unownedJSON)
	}
}

func TestListWorksFormatFilterCompositionAndValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)

	add := func(user, title string, genres, tags []string, status string, copyFormats ...string) string {
		t.Helper()
		w, err := s.CreateWork(ctx, user, CreateWorkInput{
			Title: title, Authors: []string{"Writer"}, Tags: tags, Status: status,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(genres) > 0 {
			if _, err := s.UpdateWork(ctx, user, w.ID, UpdateWorkInput{Genres: &genres}); err != nil {
				t.Fatal(err)
			}
		}
		for _, f := range copyFormats {
			if _, err := s.AddCopy(ctx, user, w.ID, CopyInput{Format: f}); err != nil {
				t.Fatal(err)
			}
		}
		return w.ID
	}

	add(alice, "Hardcover", []string{"Sci-Fi"}, []string{"shelf"}, "tbr", "hardcover")
	add(alice, "Paperback", []string{"Sci-Fi"}, []string{"shelf"}, "read", "paperback")
	add(alice, "Audio", []string{"Sci-Fi"}, []string{"shelf"}, "tbr", "audiobook")
	add(alice, "Mixed", []string{"Sci-Fi"}, []string{"shelf"}, "tbr", "hardcover", "audiobook")
	add(alice, "Ebook", []string{"Sci-Fi"}, []string{"shelf"}, "tbr", "ebook")
	add(alice, "Vinyl", []string{"Sci-Fi"}, []string{"shelf"}, "tbr", "vinyl")
	add(alice, "Unowned", []string{"Sci-Fi"}, []string{"shelf"}, "tbr")
	// Bob's private unowned work must remain invisible under all format filters.
	add(bob, "BobPrivate", []string{"Sci-Fi"}, []string{"shelf"}, "tbr")
	// Bob's owned audiobook is invisible to Alice's library.
	add(bob, "BobAudio", []string{"Fantasy"}, nil, "tbr", "audiobook")

	// Direct DB unknown format copy must not be treated as physical.
	unk, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "UnknownFmt", Authors: []string{"Writer"}, Tags: []string{"shelf"}, Status: "tbr"})
	if err != nil {
		t.Fatal(err)
	}
	scifi := []string{"Sci-Fi"}
	if _, err := s.UpdateWork(ctx, alice, unk.ID, UpdateWorkInput{Genres: &scifi}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO copies (id, work_id, format, quantity, owner_user_id, created_at, updated_at) VALUES ('c_unk', ?, 'unknown', 1, ?, 1, 1)`, unk.ID, alice); err != nil {
		t.Fatal(err)
	}

	titlesOf := func(f ListFilter) ([]string, int) {
		t.Helper()
		f.Sort = "title"
		rows, total, err := s.ListWorks(ctx, alice, f)
		if err != nil {
			t.Fatalf("ListWorks(%+v): %v", f, err)
		}
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = r.Title
		}
		return out, total
	}

	for _, tc := range []struct {
		name   string
		filter ListFilter
		want   []string
	}{
		{"omitted", ListFilter{}, []string{"Audio", "Ebook", "Hardcover", "Mixed", "Paperback", "UnknownFmt", "Unowned", "Vinyl"}},
		{"all", ListFilter{Format: "all"}, []string{"Audio", "Ebook", "Hardcover", "Mixed", "Paperback", "UnknownFmt", "Unowned", "Vinyl"}},
		{"ALL trimmed", ListFilter{Format: " ALL "}, []string{"Audio", "Ebook", "Hardcover", "Mixed", "Paperback", "UnknownFmt", "Unowned", "Vinyl"}},
		{"physical", ListFilter{Format: "physical"}, []string{"Hardcover", "Mixed", "Paperback"}},
		{"ebook", ListFilter{Format: "ebook"}, []string{"Ebook"}},
		{"audiobook", ListFilter{Format: "audiobook"}, []string{"Audio", "Mixed"}},
		{"physical+status+genre+tag", ListFilter{Format: "physical", Filter: "tbr", Genres: []string{"Sci-Fi"}, Tags: []string{"shelf"}}, []string{"Hardcover", "Mixed"}},
		{"audiobook+search+genre+tag", ListFilter{Format: "audiobook", Query: "Writer", Genres: []string{"Sci-Fi"}, Tags: []string{"shelf"}}, []string{"Audio", "Mixed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, total := titlesOf(tc.filter)
			if total != len(tc.want) || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got titles=%v total=%d, want %v", got, total, tc.want)
			}
		})
	}

	// Pagination total matches filtered set.
	page1, total1, err := s.ListWorks(ctx, alice, ListFilter{Format: "physical", Sort: "title", Limit: 2, Offset: 0})
	if err != nil || total1 != 3 || len(page1) != 2 || page1[0].Title != "Hardcover" || page1[1].Title != "Mixed" {
		t.Fatalf("page1=%+v total=%d err=%v", page1, total1, err)
	}
	page2, total2, err := s.ListWorks(ctx, alice, ListFilter{Format: "physical", Sort: "title", Limit: 2, Offset: 2})
	if err != nil || total2 != 3 || len(page2) != 1 || page2[0].Title != "Paperback" {
		t.Fatalf("page2=%+v total=%d err=%v", page2, total2, err)
	}

	// Invalid nonempty format values fail with ErrInvalidInput.
	for _, bad := range []string{"hardcover", "paperback", "print", "audio", "   ", "bogus"} {
		if rows, total, err := s.ListWorks(ctx, alice, ListFilter{Format: bad}); !errors.Is(err, ErrInvalidInput) || rows != nil || total != 0 {
			t.Fatalf("Format=%q: got rows=%v total=%d err=%v, want ErrInvalidInput", bad, rows, total, err)
		}
	}
}

func TestVerdictHeadlinesOnlineAndOfflineParity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, _ := audiobookFixture(t)

	cases := []struct {
		name         string
		formats      []string
		status       string
		wantVerdict  string
		wantHeadline string
	}{
		{"unowned_none", nil, "none", "not_in_library", "Not owned · Not on your shelf"},
		{"unowned_tbr", nil, "tbr", "not_owned_tbr", "Not owned · On your TBR"},
		{"unowned_reading", nil, "reading", "not_owned_tbr", "Not owned · Currently reading"},
		{"unowned_read", nil, "read", "not_owned_read", "Not owned · Already read"},
		{"unowned_dnf", nil, "dnf", "not_owned_read", "Not owned · Marked DNF"},
		{"print_tbr", []string{"hardcover"}, "tbr", "owned_unread", "Owned (print) · Unread (on your TBR)"},
		{"print_reading", []string{"paperback"}, "reading", "owned_reading", "Owned (print) · Currently reading"},
		{"print_read", []string{"hardcover"}, "read", "owned_read", "Owned (print) · Already read"},
		{"print_dnf", []string{"paperback"}, "dnf", "owned_unread", "Owned (print) · Marked DNF"},
		{"print_none", []string{"hardcover"}, "none", "owned_unread", "Owned (print) · Unread"},
		{"audio_only_tbr", []string{"audiobook"}, "tbr", "owned_unread", "Owned (audiobook only) · Unread (on your TBR)"},
		{"audio_only_reading", []string{"audiobook"}, "reading", "owned_reading", "Owned (audiobook only) · Currently reading"},
		{"audio_only_read", []string{"audiobook"}, "read", "owned_read", "Owned (audiobook only) · Already read"},
		{"audio_only_dnf", []string{"audiobook"}, "dnf", "owned_unread", "Owned (audiobook only) · Marked DNF"},
		{"audio_only_none", []string{"audiobook"}, "none", "owned_unread", "Owned (audiobook only) · Unread"},
		{"mixed_print_audio", []string{"hardcover", "audiobook"}, "tbr", "owned_unread", "Owned (print + audiobook) · Unread (on your TBR)"},
		{"ebook_only", []string{"ebook"}, "read", "owned_read", "Owned (ebook) · Already read"},
		{"print_ebook", []string{"paperback", "ebook"}, "none", "owned_unread", "Owned (print + ebook) · Unread"},
		{"audio_ebook", []string{"audiobook", "ebook"}, "reading", "owned_reading", "Owned (audiobook + ebook) · Currently reading"},
		{"all_three", []string{"hardcover", "audiobook", "ebook"}, "read", "owned_read", "Owned (print, audiobook + ebook) · Already read"},
		{"unknown_only", []string{"unknown"}, "tbr", "owned_unread", "Owned · Unread (on your TBR)"},
		{"custom_other_only", []string{"vinyl"}, "none", "owned_unread", "Owned · Unread"},
		{"audio_plus_other", []string{"audiobook", "vinyl"}, "tbr", "owned_unread", "Owned (audiobook + other) · Unread (on your TBR)"},
		{"print_plus_other", []string{"hardcover", "unknown"}, "read", "owned_read", "Owned (print + other) · Already read"},
	}

	workIDByName := make(map[string]string, len(cases))
	for _, tc := range cases {
		w, err := s.CreateWork(ctx, alice, CreateWorkInput{
			Title: "Case " + tc.name, Authors: []string{"Verifier"}, Status: tc.status,
		})
		if err != nil {
			t.Fatal(err)
		}
		for i, f := range tc.formats {
			if _, err := s.db.ExecContext(ctx, `
				INSERT INTO copies (id, work_id, format, quantity, owner_user_id, created_at, updated_at)
				VALUES (?, ?, ?, 1, ?, ?, ?)
			`, tc.name+"-"+string(rune('a'+i)), w.ID, f, alice, i+1, i+1); err != nil {
				t.Fatal(err)
			}
		}
		workIDByName[tc.name] = w.ID
	}

	offline, err := s.OfflineWorks(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	offlineByID := make(map[string]OfflineWork, len(offline))
	for _, ow := range offline {
		offlineByID[ow.ID] = ow
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			chk, err := s.CheckBook(ctx, alice, "Case "+tc.name, nil)
			if err != nil {
				t.Fatal(err)
			}
			if chk.Verdict != tc.wantVerdict || chk.Headline != tc.wantHeadline {
				t.Fatalf("online CheckBook: got (%q, %q), want (%q, %q)", chk.Verdict, chk.Headline, tc.wantVerdict, tc.wantHeadline)
			}
			if strings.Contains(chk.Headline, " · ·") || strings.HasPrefix(chk.Headline, " ·") || strings.HasSuffix(chk.Headline, "· ") {
				t.Fatalf("malformed headline separator: %q", chk.Headline)
			}
			ow, ok := offlineByID[workIDByName[tc.name]]
			if !ok {
				t.Fatalf("missing offline work for %s", tc.name)
			}
			if ow.Verdict != chk.Verdict || ow.Headline != chk.Headline {
				t.Fatalf("offline mismatch: got (%q, %q), want (%q, %q)", ow.Verdict, ow.Headline, chk.Verdict, chk.Headline)
			}
			wantFormats := slices.Clone(tc.formats)
			if wantFormats == nil {
				wantFormats = []string{}
			}
			slices.Sort(wantFormats)
			if !reflect.DeepEqual(ow.OwnedFormats, wantFormats) {
				t.Fatalf("offline formats = %v, want %v", ow.OwnedFormats, wantFormats)
			}
		})
	}
}
