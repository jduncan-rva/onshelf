package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestOfflineSnapshotCookieSession(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	users := auth.NewStore(conn)
	ctx := t.Context()
	u, err := users.SetupAdmin(ctx, "admin@example.test", "Admin", "password123")
	if err != nil {
		t.Fatal(err)
	}
	token, expiry, err := users.CreateSession(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	other, err := users.CreateUser(ctx, "other@example.test", "Other", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := users.CreateAPIKey(ctx, other.ID, "CLI")
	if err != nil {
		t.Fatal(err)
	}
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	srv := newTestServer(Config{Auth: users, Library: lib})
	request := func(cookie, bearer string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/v1/offline-snapshot", nil)
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: cookie})
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != want || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("code=%d cache=%q body=%s", rec.Code, rec.Header().Get("Cache-Control"), rec.Body.String())
		}
		return rec
	}

	request("", "", http.StatusUnauthorized)
	request("", key, http.StatusUnauthorized)
	request("invalid", key, http.StatusUnauthorized)

	statusReq := httptest.NewRequest("GET", "/api/v1/auth/status", nil)
	statusReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	statusRec := httptest.NewRecorder()
	srv.ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("auth/status = %d: %s", statusRec.Code, statusRec.Body.String())
	}
	var status struct {
		Authenticated bool        `json:"authenticated"`
		User          userPayload `json:"user"`
	}
	if err := json.Unmarshal(statusRec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if !status.Authenticated || status.User.FamilyID != standaloneFamilyID || status.User.ID != u.ID {
		t.Fatalf("standalone auth/status user = %+v, want family_id=%q id=%q", status.User, standaloneFamilyID, u.ID)
	}

	before := time.Now().UnixMilli()
	rec := request(token, key, http.StatusOK)
	var snapshot offlineSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.FamilyID != status.User.FamilyID || snapshot.UserID != status.User.ID || snapshot.SessionExpiresAt != expiry.UnixMilli() || snapshot.SyncedAt < before || snapshot.SyncedAt > time.Now().UnixMilli() || snapshot.Works == nil || len(snapshot.Works) != 0 {
		t.Fatalf("snapshot: %+v", snapshot)
	}
	if strings.Contains(rec.Body.String(), u.Email) || strings.Contains(rec.Body.String(), token) {
		t.Fatalf("snapshot leaked credentials: %s", rec.Body.String())
	}

	book, err := lib.CreateWork(ctx, u.ID, library.CreateWorkInput{Title: "Mine", Status: "tbr"})
	if err != nil {
		t.Fatal(err)
	}
	rec = request(token, key, http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.FamilyID != status.User.FamilyID || snapshot.UserID != status.User.ID || len(snapshot.Works) != 1 || snapshot.Works[0].ID != book.ID || snapshot.Works[0].Verdict != "not_owned_tbr" {
		t.Fatalf("cookie snapshot with another user's bearer key: %+v", snapshot)
	}
	if snapshot.Works[0].OwnedFormats == nil || len(snapshot.Works[0].OwnedFormats) != 0 || snapshot.Works[0].AudiobookshelfURL != "" {
		t.Fatalf("unowned offline work ownership fields: %+v", snapshot.Works[0])
	}
	if strings.Contains(rec.Body.String(), `"audiobookshelf_url"`) || !strings.Contains(rec.Body.String(), `"owned_formats":[]`) || !strings.Contains(rec.Body.String(), `"asins":[]`) {
		t.Fatalf("raw unowned snapshot JSON must have empty owned_formats/asins arrays and omit audiobookshelf_url: %s", rec.Body.String())
	}

	// Add physical, audiobook-only (managed link), dual (print + managed link), and manual audiobook (no link) works.
	const absServer = "https://abs.example.test/books"
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO audiobookshelf_connections (user_id, server_url, encrypted_token, last_sync_at, last_error, created_at, updated_at)
		VALUES (?, ?, X'01', NULL, '', 1000, 1000)
	`, u.ID, absServer); err != nil {
		t.Fatal(err)
	}
	phys, err := lib.CreateWork(ctx, u.ID, library.CreateWorkInput{
		Title: "Paper Only", Authors: []string{"Auth A"}, ISBN: "9780441478125", Format: "paperback", Owned: true, Status: "tbr",
	})
	if err != nil {
		t.Fatal(err)
	}
	audioLinked, err := lib.CreateWork(ctx, u.ID, library.CreateWorkInput{
		Title: "Audio Linked", Authors: []string{"Auth B"}, ISBN: "9780807083697", Status: "reading",
	})
	if err != nil {
		t.Fatal(err)
	}
	dual, err := lib.CreateWork(ctx, u.ID, library.CreateWorkInput{
		Title: "Dual Format", Authors: []string{"Auth C"}, ISBN: "9780547773742", Format: "hardcover", Owned: true, Status: "read",
	})
	if err != nil {
		t.Fatal(err)
	}
	audioNoLink, err := lib.CreateWork(ctx, u.ID, library.CreateWorkInput{
		Title: "Audio Manual", Authors: []string{"Auth D"}, ISBN: "9780316769488", Format: "audiobook", Owned: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	kindleWork, err := lib.CreateWork(ctx, u.ID, library.CreateWorkInput{
		Title: "Kindle Book", Authors: []string{"Auth K"}, Format: "ebook", Provider: library.ProviderKindle, ASIN: "b00b7npry8", Owned: true, Status: "tbr",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Hidden work tracked only by other user must stay absent from u's snapshot.
	hidden, err := lib.CreateWork(ctx, other.ID, library.CreateWorkInput{
		Title: "Other Private", Authors: []string{"Auth E"}, Status: "tbr",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lib.ReconcileAudiobookInventory(ctx, u.ID, absServer, []library.AudiobookInventoryItem{
		{Title: "Audio Linked", Author: "Auth B", ISBN: "9780807083697", ItemURL: absServer + "/item/li_a"},
		{Title: "Dual Format", Author: "Auth C", ISBN: "9780547773742", ItemURL: absServer + "/item/li_b"},
	}); err != nil {
		t.Fatal(err)
	}

	rec = request(token, key, http.StatusOK)
	var rawSnap struct {
		Works []map[string]json.RawMessage `json:"works"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rawSnap); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	rawByID := map[string]map[string]json.RawMessage{}
	for _, rw := range rawSnap.Works {
		var id string
		_ = json.Unmarshal(rw["id"], &id)
		rawByID[id] = rw
	}
	byID := map[string]library.OfflineWork{}
	for _, w := range snapshot.Works {
		byID[w.ID] = w
	}
	if _, leaked := byID[hidden.ID]; leaked {
		t.Fatalf("snapshot leaked other user's unowned work %s", hidden.ID)
	}
	for _, tc := range []struct {
		id, verdict, headline, url string
		formats                    string
		wantURLKey                 bool
	}{
		{book.ID, "not_owned_tbr", "Not owned · On your TBR", "", `[]`, false},
		{phys.ID, "owned_unread", "Owned (print) · Unread (on your TBR)", "", `["paperback"]`, false},
		{audioLinked.ID, "owned_reading", "Owned (audiobook only) · Currently reading", absServer + "/item/li_a", `["audiobook"]`, true},
		{dual.ID, "owned_read", "Owned (print + audiobook) · Already read", absServer + "/item/li_b", `["audiobook","hardcover"]`, true},
		{audioNoLink.ID, "owned_unread", "Owned (audiobook only) · Unread", "", `["audiobook"]`, false},
		{kindleWork.ID, "owned_unread", "Owned (ebook) · Unread (on your TBR)", "", `["ebook"]`, false},
	} {
		w, ok := byID[tc.id]
		if !ok {
			t.Fatalf("missing work %s in snapshot", tc.id)
		}
		if w.Verdict != tc.verdict || w.Headline != tc.headline || w.AudiobookshelfURL != tc.url {
			t.Fatalf("work %s: got verdict=%q headline=%q url=%q, want %q %q %q", tc.id, w.Verdict, w.Headline, w.AudiobookshelfURL, tc.verdict, tc.headline, tc.url)
		}
		if string(rawByID[tc.id]["owned_formats"]) != tc.formats {
			t.Fatalf("work %s owned_formats = %s, want %s", tc.id, rawByID[tc.id]["owned_formats"], tc.formats)
		}
		wantASINs := `[]`
		if tc.id == kindleWork.ID {
			wantASINs = `["B00B7NPRY8"]`
		}
		if string(rawByID[tc.id]["asins"]) != wantASINs {
			t.Fatalf("work %s asins = %s, want %s", tc.id, rawByID[tc.id]["asins"], wantASINs)
		}
		_, hasURL := rawByID[tc.id]["audiobookshelf_url"]
		if hasURL != tc.wantURLKey {
			t.Fatalf("work %s audiobookshelf_url presence = %v, want %v (raw=%v)", tc.id, hasURL, tc.wantURLKey, rawByID[tc.id])
		}
	}

	if _, err := conn.ExecContext(ctx, "UPDATE sessions SET expires_at = ?", time.Now().Add(-time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	request(token, key, http.StatusUnauthorized)
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	request(token, "", http.StatusInternalServerError)
}

func TestOfflineSnapshotContentWarnings(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	users := auth.NewStore(conn)
	ctx := t.Context()
	u, err := users.SetupAdmin(ctx, "admin@example.test", "Admin", "password123")
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := users.CreateSession(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	lib.SetOpenWarningsLookup(newStubOWLookup(map[string]*library.OpenWarningsResult{
		"9780441478125": {
			WorkID:        "ow-warned",
			MatchedBy:     "isbn13",
			WarningStatus: library.ContentWarningStatusHasWarnings,
			Warnings: []library.OpenWarningsRolledUpWarning{
				{WarningID: "violence.gore", Label: "Gore", Domain: "Violence & Crime", Severity: "graphic", Spoiler: true},
				{WarningID: "violence.arson-fire", Label: "Arson / fire", Domain: "Violence & Crime", Severity: "moderate"},
			},
		},
		"9780547773742": {
			WorkID:        "ow-clean",
			MatchedBy:     "isbn13",
			WarningStatus: library.ContentWarningStatusVerifiedNone,
		},
	}))
	warned, err := lib.CreateWork(ctx, u.ID, library.CreateWorkInput{
		Title: "Warned", Authors: []string{"A"}, ISBN: "9780441478125", Owned: true, Status: "tbr",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lib.DismissContentWarning(ctx, u.ID, warned.ID, "violence.arson-fire", "Arson / fire"); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.AddContentWarning(ctx, u.ID, warned.ID, library.ContentWarningInput{Label: "Custom local", Severity: "minor"}); err != nil {
		t.Fatal(err)
	}
	clean, err := lib.CreateWork(ctx, u.ID, library.CreateWorkInput{
		Title: "Clean", Authors: []string{"B"}, ISBN: "9780547773742", Owned: true, Status: "tbr",
	})
	if err != nil {
		t.Fatal(err)
	}
	unmatched, err := lib.CreateWork(ctx, u.ID, library.CreateWorkInput{
		Title: "Unmatched", Authors: []string{"C"}, ISBN: "9780316769488", Owned: true, Status: "tbr",
	})
	if err != nil {
		t.Fatal(err)
	}

	srv := newTestServer(Config{Auth: users, Library: lib})
	req := httptest.NewRequest("GET", "/api/v1/offline-snapshot", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("offline-snapshot = %d: %s", rec.Code, rec.Body.String())
	}
	var snapshot offlineSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	byID := map[string]library.OfflineWork{}
	for _, w := range snapshot.Works {
		byID[w.ID] = w
	}
	gotWarned := byID[warned.ID]
	if gotWarned.ContentWarningStatus != library.ContentWarningStatusHasWarnings || len(gotWarned.ContentWarnings) != 2 {
		t.Fatalf("warned = %+v", gotWarned)
	}
	if gotWarned.ContentWarnings[0].Origin != library.ContentWarningOriginOpenWarnings || !gotWarned.ContentWarnings[0].Spoiler || gotWarned.ContentWarnings[0].WarningID != "violence.gore" {
		t.Fatalf("warned[0] = %+v", gotWarned.ContentWarnings[0])
	}
	if gotWarned.ContentWarnings[1].Origin != library.ContentWarningOriginLocal || gotWarned.ContentWarnings[1].Label != "Custom local" {
		t.Fatalf("warned[1] = %+v", gotWarned.ContentWarnings[1])
	}
	if gotClean := byID[clean.ID]; gotClean.ContentWarningStatus != library.ContentWarningStatusVerifiedNone || len(gotClean.ContentWarnings) != 0 {
		t.Fatalf("clean = %+v", gotClean)
	}
	if gotUnmatched := byID[unmatched.ID]; gotUnmatched.ContentWarningStatus != library.ContentWarningStatusUnreviewed || len(gotUnmatched.ContentWarnings) != 0 {
		t.Fatalf("unmatched = %+v", gotUnmatched)
	}
}

func TestOfflineSnapshotRoutedFamilies(t *testing.T) {
	t.Parallel()
	f := newRouterFixture(t, nil)

	alice := f.signIn("/api/v1/auth/setup", "alice@example.test", "password123", "Alice")
	famA := f.me(alice).FamilyID
	famB := f.addFamily("Bob Family", "bob@example.test", "password123")
	bob := f.signIn("/api/v1/auth/login", "bob@example.test", "password123", "")

	f.want(http.StatusCreated, "POST", "/api/v1/users", alice, map[string]string{
		"email": "carol@example.test", "display_name": "Carol", "password": "password123", "role": "member",
	})
	carol := f.signIn("/api/v1/auth/login", "carol@example.test", "password123", "")

	aliceKey := f.apiKey(alice)
	bobKey := f.apiKey(bob)
	carolKey := f.apiKey(carol)

	createWork := func(a reqAuth, title string) string {
		t.Helper()
		var out struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(f.want(http.StatusCreated, "POST", "/api/v1/works", a, map[string]any{
			"title": title, "status": "tbr",
		}), &out); err != nil {
			t.Fatal(err)
		}
		return out.ID
	}
	aliceWork := createWork(alice, "Alice Book")
	carolWork := createWork(carol, "Carol Book")
	bobWork := createWork(bob, "Bob Book")

	authStatusUser := func(a reqAuth) userJSON {
		t.Helper()
		var status struct {
			Authenticated bool      `json:"authenticated"`
			User          *userJSON `json:"user"`
		}
		if err := json.Unmarshal(f.want(http.StatusOK, "GET", "/api/v1/auth/status", a, nil), &status); err != nil {
			t.Fatal(err)
		}
		if !status.Authenticated || status.User == nil {
			t.Fatalf("auth/status = %+v, want authenticated user", status)
		}
		return *status.User
	}

	// Valid bearer keys without a valid session cookie must stay rejected.
	f.want(http.StatusUnauthorized, "GET", "/api/v1/offline-snapshot", reqAuth{bearer: bobKey}, nil)
	f.want(http.StatusUnauthorized, "GET", "/api/v1/offline-snapshot", reqAuth{
		cookie: &http.Cookie{Name: auth.SessionCookieName, Value: "f." + famA + "." + forgedSecret(32)},
		bearer: bobKey,
	}, nil)

	for _, tc := range []struct {
		name       string
		session    reqAuth
		conflict   string
		wantFamily string
		wantWork   string
	}{
		{"family A admin with family B bearer", alice, bobKey, famA, aliceWork},
		{"family A admin with same-family member bearer", alice, carolKey, famA, aliceWork},
		{"family A member with family A admin bearer", carol, aliceKey, famA, carolWork},
		{"family B admin with family A bearer", bob, aliceKey, famB, bobWork},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantUser := authStatusUser(tc.session)
			if wantUser.FamilyID != tc.wantFamily || wantUser.FamilyID == "" || wantUser.FamilyID == standaloneFamilyID {
				t.Fatalf("auth/status user = %+v, want routed family %q", wantUser, tc.wantFamily)
			}
			res, body := f.do("GET", "/api/v1/offline-snapshot", reqAuth{cookie: tc.session.cookie, bearer: tc.conflict}, nil)
			if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("code=%d cache=%q body=%s", res.StatusCode, res.Header.Get("Cache-Control"), body)
			}
			var snap offlineSnapshot
			if err := json.Unmarshal(body, &snap); err != nil {
				t.Fatal(err)
			}
			if snap.FamilyID != wantUser.FamilyID || snap.UserID != wantUser.ID {
				t.Fatalf("snapshot identity=(%q,%q), want auth/status (%q,%q)", snap.FamilyID, snap.UserID, wantUser.FamilyID, wantUser.ID)
			}
			if len(snap.Works) != 1 || snap.Works[0].ID != tc.wantWork {
				t.Fatalf("snapshot works = %+v, want only %q", snap.Works, tc.wantWork)
			}
		})
	}
}
