package library

import (
	"context"
	"errors"
	"testing"
)

const kindleASIN = "B00KINDLE1"

func TestKindleCopyCreateBindsEbookEditionAndDefaultsTBR(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, s, _, alice, bob := openExportTestDB(t)

	w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Kindle Book", Owned: true, Provider: " Kindle ", ASIN: " b00kindle1 "})
	if err != nil {
		t.Fatalf("create kindle work: %v", err)
	}
	if len(w.Copies) != 1 || w.Copies[0].Provider != ProviderKindle || w.Copies[0].Format != "ebook" || w.Copies[0].KindleASIN != kindleASIN {
		t.Fatalf("copies = %#v, want one kindle ebook copy with ASIN", w.Copies)
	}
	if len(w.Editions) != 1 || w.Editions[0].Format != "ebook" || w.Editions[0].ASIN != kindleASIN || w.Copies[0].EditionID != w.Editions[0].ID {
		t.Fatalf("editions = %#v, want the copy bound to one ebook edition", w.Editions)
	}
	if w.UserStatus != "tbr" || w.KindleURL != "https://read.amazon.com/?asin="+kindleASIN {
		t.Fatalf("status=%q kindle_url=%q, want tbr and kindle link", w.UserStatus, w.KindleURL)
	}
	list, _, err := s.ListWorks(ctx, alice, ListFilter{})
	if err != nil || len(list) != 1 || list[0].KindleURL != w.KindleURL {
		t.Fatalf("ListWorks = %#v, %v; want summary kindle_url", list, err)
	}
	check, err := s.CheckBook(ctx, alice, "Kindle Book", nil)
	if err != nil || check.Work == nil || check.Work.KindleURL != w.KindleURL {
		t.Fatalf("CheckBook kindle_url = %#v, %v", check, err)
	}

	// Re-adding the same ASIN reuses the edition; active and explicit statuses are preserved.
	mustUpsert(t, s, alice, w.ID, UserStateInput{Status: valPtr("reading")})
	c, err := s.AddCopy(ctx, alice, w.ID, CopyInput{Provider: "kindle", KindleASIN: kindleASIN})
	if err != nil || c.EditionID != w.Editions[0].ID || c.KindleASIN != kindleASIN {
		t.Fatalf("re-add kindle copy = %#v, %v; want reused edition", c, err)
	}
	if got, _ := s.GetWork(ctx, alice, w.ID); got.UserStatus != "reading" || len(got.Editions) != 1 {
		t.Fatalf("after re-add status=%q editions=%d, want reading and one edition", got.UserStatus, len(got.Editions))
	}
	explicit, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Already Read", Owned: true, Provider: "kindle", Status: "read"})
	if err != nil || explicit.UserStatus != "read" || explicit.Copies[0].Provider != ProviderKindle || explicit.KindleURL != "" {
		t.Fatalf("explicit status kindle create = %#v, %v; want read, ASIN-less kindle copy", explicit, err)
	}

	// Bob's Kindle copies never give Alice a Kindle link.
	if _, err := s.AddCopy(ctx, bob, explicit.ID, CopyInput{Provider: "kindle", KindleASIN: "B00BOBKIN1"}); err != nil {
		t.Fatalf("bob kindle copy: %v", err)
	}
	if got, _ := s.GetWork(ctx, alice, explicit.ID); got.KindleURL != "" {
		t.Fatalf("alice kindle_url = %q from bob's copy", got.KindleURL)
	}
}

func TestKindleCopyRejectsInvalidInputWithoutMutation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, s, conn, alice, _ := openExportTestDB(t)

	audio, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Audio Book", ISBN: "9780441172719", ASIN: "B00AUDIBL1", Format: "audiobook", Owned: true})
	if err != nil {
		t.Fatalf("create audio work: %v", err)
	}
	other, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Other", Owned: true, Provider: "kindle", ASIN: kindleASIN})
	if err != nil {
		t.Fatalf("create other kindle work: %v", err)
	}
	counts := func() (n [3]int) {
		for i, table := range []string{"copies", "editions", "works"} {
			if err := conn.QueryRowContext(ctx, `SELECT COUNT(1) FROM `+table).Scan(&n[i]); err != nil {
				t.Fatalf("count %s: %v", table, err)
			}
		}
		return n
	}
	before := counts()
	for name, in := range map[string]CopyInput{
		"unknown provider":       {Format: "ebook", Provider: "kobo"},
		"kindle on audiobook":    {Format: "audiobook", Provider: "kindle"},
		"kindle on paperback":    {Format: "paperback", Provider: "kindle"},
		"asin without kindle":    {Format: "ebook", KindleASIN: "B00NEWASN1"},
		"invalid asin":           {Provider: "kindle", KindleASIN: "0441172717"},
		"audiobook edition asin": {Provider: "kindle", KindleASIN: "B00AUDIBL1"},
		"other work asin":        {Provider: "kindle", KindleASIN: kindleASIN},
		"audiobook edition id":   {Provider: "kindle", EditionID: audio.Editions[0].ID},
	} {
		if _, err := s.AddCopy(ctx, alice, audio.ID, in); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: AddCopy err = %v, want ErrInvalidInput", name, err)
		}
	}
	for name, in := range map[string]CreateWorkInput{
		"not owned":             {Title: "X", Provider: "kindle"},
		"print format":          {Title: "X", Owned: true, Provider: "kindle", Format: "hardcover"},
		"audiobook asin":        {Title: "Audio Book", Owned: true, Provider: "kindle", ASIN: "B00AUDIBL1"},
		"isbn work, other asin": {Title: "Audio Book", ISBN: "9780441172719", Owned: true, Provider: "kindle", ASIN: kindleASIN},
	} {
		if _, err := s.CreateWork(ctx, alice, in); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: CreateWork err = %v, want ErrInvalidInput", name, err)
		}
	}
	kc := other.Copies[0]
	for name, in := range map[string]CopyUpdate{
		"unknown provider":    {Provider: valPtr("kobo")},
		"format off ebook":    {Format: "paperback"},
		"other work asin":     {KindleASIN: valPtr("B00AUDIBL1")},
		"asin on non-kindle":  {Provider: valPtr(""), KindleASIN: valPtr("B00NEWASN1")},
		"kindle on audiobook": {Provider: valPtr("kindle"), Format: "audiobook"},
	} {
		if _, err := s.UpdateCopy(ctx, alice, kc.ID, in); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: UpdateCopy err = %v, want ErrInvalidInput", name, err)
		}
	}
	if after := counts(); after != before {
		t.Fatalf("row counts changed %v -> %v", before, after)
	}
	if got, _ := s.GetWork(ctx, alice, other.ID); got.Copies[0] != kc || len(got.Editions) != 1 {
		t.Fatalf("kindle copy mutated: %#v -> %#v", kc, got.Copies[0])
	}
	if _, err := s.UpdateCopy(ctx, alice, audio.Copies[0].ID, CopyUpdate{Provider: valPtr("kindle")}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("kindle on audiobook copy err = %v, want ErrInvalidInput", err)
	}
}

func TestKindleCopyUpdateAndAudibleCoexistence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, s, _, alice, _ := openExportTestDB(t)

	w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Both", ASIN: "B00AUDIBL1", Format: "audiobook", Owned: true})
	if err != nil {
		t.Fatalf("create audio work: %v", err)
	}
	ebook, err := s.AddCopy(ctx, alice, w.ID, CopyInput{Format: "ebook"})
	if err != nil {
		t.Fatalf("add plain ebook: %v", err)
	}
	got, err := s.UpdateCopy(ctx, alice, ebook.ID, CopyUpdate{Provider: valPtr("kindle"), KindleASIN: valPtr(kindleASIN)})
	if err != nil || got.Provider != ProviderKindle || got.KindleASIN != kindleASIN || got.EditionID == "" {
		t.Fatalf("update to kindle = %#v, %v", got, err)
	}
	d, err := s.GetWork(ctx, alice, w.ID)
	if err != nil {
		t.Fatalf("get work: %v", err)
	}
	if len(d.Editions) != 2 || d.KindleURL != KindleURL(kindleASIN) || d.AudiobookshelfURL != "" {
		t.Fatalf("editions=%#v kindle_url=%q, want audible + kindle editions and ebook-only link", d.Editions, d.KindleURL)
	}
	for _, c := range d.Copies {
		if c.Format == "audiobook" && (c.Provider != "" || c.KindleASIN != "") {
			t.Fatalf("audiobook copy gained kindle fields: %#v", c)
		}
	}

	// A lower audiobook ASIN never wins; the lexicographically first Kindle ASIN does.
	if _, err := s.AddCopy(ctx, alice, w.ID, CopyInput{Provider: "kindle", KindleASIN: "B00KINDLE0"}); err != nil {
		t.Fatalf("add second kindle copy: %v", err)
	}
	if d, _ = s.GetWork(ctx, alice, w.ID); d.KindleURL != KindleURL("B00KINDLE0") {
		t.Fatalf("kindle_url = %q, want first kindle ASIN", d.KindleURL)
	}

	// Clearing the ASIN unbinds; clearing provider keeps an ordinary ebook copy.
	got, err = s.UpdateCopy(ctx, alice, ebook.ID, CopyUpdate{KindleASIN: valPtr("")})
	if err != nil || got.EditionID != "" || got.KindleASIN != "" || got.Provider != ProviderKindle {
		t.Fatalf("clear asin = %#v, %v", got, err)
	}
	got, err = s.UpdateCopy(ctx, alice, ebook.ID, CopyUpdate{Provider: valPtr(""), Format: "paperback"})
	if err != nil || got.Provider != "" || got.Format != "paperback" {
		t.Fatalf("clear provider = %#v, %v", got, err)
	}
}

func TestLeaveTBRRetainsKindleCopies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, s, _, alice, _ := openExportTestDB(t)

	w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Mixed", Format: "paperback", Owned: true})
	if err != nil {
		t.Fatalf("create work: %v", err)
	}
	k, err := s.AddCopy(ctx, alice, w.ID, CopyInput{Provider: "kindle", KindleASIN: kindleASIN})
	if err != nil {
		t.Fatalf("add kindle copy: %v", err)
	}
	print := w.Copies[0]
	if _, err := s.LeaveTBR(ctx, alice, w.ID, []ConfirmedCopy{{ID: print.ID, Format: print.Format, Quantity: print.Quantity}}); err != nil {
		t.Fatalf("leave tbr: %v", err)
	}
	d, err := s.GetWork(ctx, alice, w.ID)
	if err != nil {
		t.Fatalf("get work: %v", err)
	}
	if len(d.Copies) != 1 || d.Copies[0].ID != k.ID || d.UserStatus != "none" || d.KindleURL != KindleURL(kindleASIN) {
		t.Fatalf("after leave-tbr copies=%#v status=%q, want only the kindle copy", d.Copies, d.UserStatus)
	}
}

func TestKindleUpdateUnbindsPrintEditionAndAddDefaultsTBR(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, s, _, alice, _ := openExportTestDB(t)

	w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Print First", ISBN: "9780441172719", Format: "paperback", Owned: true, Status: "reading"})
	if err != nil {
		t.Fatalf("create print work: %v", err)
	}
	print := w.Copies[0]
	if print.EditionID == "" {
		t.Fatal("expected print copy bound to its ISBN edition")
	}
	got, err := s.UpdateCopy(ctx, alice, print.ID, CopyUpdate{Format: "ebook", Provider: valPtr("kindle")})
	if err != nil || got.Provider != ProviderKindle || got.Format != "ebook" || got.EditionID != "" || got.KindleASIN != "" {
		t.Fatalf("print copy to kindle = %#v, %v; want unbound kindle ebook", got, err)
	}
	if _, err := s.AddCopy(ctx, alice, w.ID, CopyInput{Provider: "kindle", EditionID: w.Editions[0].ID}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("AddCopy with print edition err = %v, want ErrInvalidInput", err)
	}

	fresh, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Unset Status"})
	if err != nil || fresh.UserStatus != "none" {
		t.Fatalf("create unowned work = %#v, %v", fresh, err)
	}
	if _, err := s.AddCopy(ctx, alice, fresh.ID, CopyInput{Provider: "kindle", KindleASIN: kindleASIN}); err != nil {
		t.Fatalf("add kindle copy: %v", err)
	}
	if d, _ := s.GetWork(ctx, alice, fresh.ID); d.UserStatus != "tbr" || d.KindleURL != KindleURL(kindleASIN) {
		t.Fatalf("after kindle add status=%q kindle_url=%q, want tbr with link", d.UserStatus, d.KindleURL)
	}
}
