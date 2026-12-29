package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestCheckCLIJSONOwnershipAndPrivacy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bin := onshelfBinary(t)

	dataDir := filepath.Join(dir, "data")
	control, err := db.OpenControl(filepath.Join(dataDir, "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	fam, err := publishTestFamily(ctx, control, "Household")
	if err != nil {
		t.Fatal(err)
	}
	famDir := filepath.Join(dataDir, "families", fam.ID)
	coversDir := filepath.Join(famDir, "covers")
	if err := os.MkdirAll(coversDir, 0o700); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Open(filepath.Join(famDir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	users, err := auth.NewFamilyStore(conn, fam.ID)
	if err != nil {
		t.Fatal(err)
	}
	alice, err := users.SetupAdmin(ctx, "alice@example.test", "Alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := users.CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	if err := control.RegisterEmail(ctx, alice.Email, fam.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	if err := control.RegisterEmail(ctx, bob.Email, fam.ID, bob.ID); err != nil {
		t.Fatal(err)
	}
	if err := control.Close(); err != nil {
		t.Fatal(err)
	}
	lib := library.NewStore(conn, coversDir)

	const absServer = "https://abs.example.test/books"
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO audiobookshelf_connections (user_id, server_url, encrypted_token, last_sync_at, last_error, created_at, updated_at)
		VALUES (?, ?, X'01', NULL, '', 1000, 1000)
	`, alice.ID, absServer); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.CreateWork(ctx, alice.ID, library.CreateWorkInput{
		Title: "Paper Book", Authors: []string{"Writer A"}, ISBN: "9780441478125", Format: "paperback", Owned: true, Status: "tbr",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.CreateWork(ctx, alice.ID, library.CreateWorkInput{
		Title: "Audio Linked", Authors: []string{"Writer B"}, ISBN: "9780807083697", Status: "reading",
	}); err != nil {
		t.Fatal(err)
	}
	dual, err := lib.CreateWork(ctx, alice.ID, library.CreateWorkInput{
		Title: "Dual Book", Authors: []string{"Writer C"}, ISBN: "9780547773742", Format: "hardcover", Owned: true, Status: "read",
	})
	if err != nil {
		t.Fatal(err)
	}
	secret := "alice-secret"
	if _, err := lib.UpsertUserState(ctx, alice.ID, dual.ID, library.UserStateInput{Reflection: &secret}); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.CreateWork(ctx, alice.ID, library.CreateWorkInput{
		Title: "Audio Manual", Authors: []string{"Writer D"}, ISBN: "9780316769488", Format: "audiobook", Owned: true,
	}); err != nil {
		t.Fatal(err)
	}
	kindleWork, err := lib.CreateWork(ctx, alice.ID, library.CreateWorkInput{
		Title: "Kindle Book", Authors: []string{"Writer K"}, Format: "ebook", Provider: library.ProviderKindle, ASIN: "B00B7NPRY8", Owned: true, Status: "tbr",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lib.ReconcileAudiobookInventory(ctx, alice.ID, absServer, []library.AudiobookInventoryItem{
		{Title: "Audio Linked", Author: "Writer B", ISBN: "9780807083697", ItemURL: absServer + "/item/li_audio"},
		{Title: "Dual Book", Author: "Writer C", ISBN: "9780547773742", ItemURL: absServer + "/item/li_dual"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	runCheck := func(email, query string) ([]byte, library.CheckResult) {
		t.Helper()
		cmd := exec.Command(bin, "check", "--user", email, query)
		cmd.Env = append(os.Environ(), "ONSHELF_DATA_DIR="+dataDir, "ONSHELF_DISABLE_ENRICHMENT=1")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("onshelf check --user %s %s failed: %v\nstderr: %s", email, query, err, stderr.String())
		}
		var chk library.CheckResult
		if err := json.Unmarshal(out, &chk); err != nil {
			t.Fatalf("invalid JSON from CLI: %v\n%s", err, out)
		}
		return out, chk
	}

	for _, tc := range []struct {
		name     string
		email    string
		isbn     string
		verdict  string
		headline string
		formats  []string
		url      string
	}{
		{"physical_no_link", alice.Email, "9780441478125", "owned_unread", "Owned (print) · Unread (on your TBR)", []string{"paperback"}, ""},
		{"audio_linked", alice.Email, "9780807083697", "owned_reading", "Owned (audiobook only) · Currently reading", []string{"audiobook"}, absServer + "/item/li_audio"},
		{"audio_manual_no_link", alice.Email, "9780316769488", "owned_unread", "Owned (audiobook only) · Unread", []string{"audiobook"}, ""},
		{"dual_member_privacy", bob.Email, "9780547773742", "not_in_library", "Not owned · Not on your shelf", []string{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, chk := runCheck(tc.email, tc.isbn)
			if chk.Verdict != tc.verdict || chk.Headline != tc.headline || chk.Work == nil {
				t.Fatalf("got verdict=%q headline=%q work=%v", chk.Verdict, chk.Headline, chk.Work)
			}
			if !slices.Equal(chk.Work.OwnedFormats, tc.formats) || chk.Work.AudiobookshelfURL != tc.url {
				t.Fatalf("ownership mismatch: formats=%v url=%q, want %v %q", chk.Work.OwnedFormats, chk.Work.AudiobookshelfURL, tc.formats, tc.url)
			}
			var doc struct {
				Work map[string]json.RawMessage `json:"work"`
			}
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatal(err)
			}
			if _, hasURL := doc.Work["audiobookshelf_url"]; hasURL != (tc.url != "") {
				t.Fatalf("work.audiobookshelf_url presence=%v want=%v (%s)", hasURL, tc.url != "", raw)
			}
			if tc.email == bob.Email {
				if chk.Work.ID != dual.ID || bytes.Contains(raw, []byte("alice-secret")) {
					t.Fatalf("CLI leaked alice private notes: %s", raw)
				}
				if len(chk.HouseholdActivity) != 1 || chk.HouseholdActivity[0].Status != "read" {
					t.Fatalf("CLI missing compact read summary: %+v", chk.HouseholdActivity)
				}
			}
		})
	}

	t.Run("kindle_asin_url_and_short_link", func(t *testing.T) {
		_, asinChk := runCheck(alice.Email, "b00b7npry8")
		if asinChk.InputKind != library.LookupKindASIN || asinChk.ASIN != "B00B7NPRY8" || asinChk.MatchedBy != "asin" || asinChk.Work == nil || asinChk.Work.ID != kindleWork.ID {
			t.Fatalf("CLI bare ASIN hit = %+v", asinChk)
		}
		_, urlChk := runCheck(alice.Email, "https://www.amazon.com/Kindle-Book/dp/B00B7NPRY8")
		if urlChk.InputKind != library.LookupKindKindleLink || urlChk.ASIN != "B00B7NPRY8" || urlChk.MatchedBy != "asin" || urlChk.Work == nil || urlChk.Work.ID != kindleWork.ID {
			t.Fatalf("CLI Amazon URL hit = %+v", urlChk)
		}
		_, missChk := runCheck(alice.Email, "B09MISS999")
		if missChk.InputKind != library.LookupKindASIN || missChk.ASIN != "B09MISS999" || missChk.MatchedBy != "none" || missChk.Verdict != "not_in_library" {
			t.Fatalf("CLI bare ASIN miss = %+v", missChk)
		}
		_, shortChk := runCheck(alice.Email, "https://a.co/d/abc123")
		if shortChk.InputKind != library.LookupKindShortLink || shortChk.InputNotice != library.ShortLinkNotice || shortChk.Verdict != "not_in_library" {
			t.Fatalf("CLI short link = %+v", shortChk)
		}
	})
}

func TestParseCheckArgsRequiresExactlyOneQuery(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	opts, err := parseCheckArgs([]string{"--user", "alice@example.test", "9780441478125"}, &stderr)
	if err != nil || opts.Query != "9780441478125" {
		t.Fatalf("single query: opts=%+v err=%v", opts, err)
	}
	for _, args := range [][]string{{}, {"9780441478125", "9780807083697"}} {
		if _, err := parseCheckArgs(args, &stderr); err == nil {
			t.Fatalf("args %q: want usage error", args)
		}
	}
}

func TestWriteCheckResultReportsWriteFailure(t *testing.T) {
	t.Parallel()
	err := writeCheckResult(failingWriter{}, &library.CheckResult{})
	if !errors.Is(err, errStdoutClosed) {
		t.Fatalf("want stdout write error, got %v", err)
	}
}
