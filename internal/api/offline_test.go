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
	srv := NewServer(Config{Auth: users, Library: lib})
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
	before := time.Now().UnixMilli()
	rec := request(token, key, http.StatusOK)
	var snapshot offlineSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.UserID != u.ID || snapshot.SessionExpiresAt != expiry.UnixMilli() || snapshot.SyncedAt < before || snapshot.SyncedAt > time.Now().UnixMilli() || snapshot.Works == nil || len(snapshot.Works) != 0 {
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
	if snapshot.UserID != u.ID || len(snapshot.Works) != 1 || snapshot.Works[0].ID != book.ID || snapshot.Works[0].Verdict != "not_owned_tbr" {
		t.Fatalf("cookie snapshot with another user's bearer key: %+v", snapshot)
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
