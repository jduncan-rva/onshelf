package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/db"
	"golang.org/x/crypto/bcrypt"
)

func TestSetupAuthSessionsAndAPIKeys(t *testing.T) {
	t.Parallel()
	conn, err := db.Open(filepath.Join(t.TempDir(), "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	store := NewStore(conn)
	now := time.Unix(1700000000, 0)
	store.now = func() time.Time { return now }
	ctx := context.Background()

	n, err := store.UserCount(ctx)
	if err != nil || n != 0 {
		t.Fatalf("expected 0 users, got %d (err=%v)", n, err)
	}

	admin, err := store.SetupAdmin(ctx, "Jamie@Example.com", "Jamie", "correct horse battery")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	if admin.Role != "admin" || admin.Email != "jamie@example.com" {
		t.Fatalf("unexpected admin: %+v", admin)
	}
	if _, err := store.SetupAdmin(ctx, "other@example.com", "Other", "another password"); !errors.Is(err, ErrAlreadySetUp) {
		t.Fatalf("expected ErrAlreadySetUp, got %v", err)
	}

	if _, err := store.AuthenticatePassword(ctx, "jamie@example.com", "wrong"); !errors.Is(err, ErrInvalidCreds) {
		t.Fatalf("expected ErrInvalidCreds, got %v", err)
	}
	u, err := store.AuthenticatePassword(ctx, "JAMIE@EXAMPLE.COM", "correct horse battery")
	if err != nil || u.ID != admin.ID {
		t.Fatalf("auth password failed: user=%v err=%v", u, err)
	}

	tok, expiry, err := store.CreateSession(ctx, admin.ID)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	su, err := store.AuthenticateSession(ctx, tok)
	if err != nil || su.ID != admin.ID {
		t.Fatalf("auth session failed: user=%v err=%v", su, err)
	}
	su, exp, err := store.AuthenticateSessionWithExpiry(ctx, tok)
	if err != nil || su.ID != admin.ID || exp != expiry.UnixMilli() {
		t.Fatalf("auth session expiry failed: user=%v expiry=%d err=%v", su, exp, err)
	}
	now = now.Add(31 * 24 * time.Hour)
	if _, err := store.AuthenticateSession(ctx, tok); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected expired session ErrUnauthorized, got %v", err)
	}

	key, raw, err := store.CreateAPIKey(ctx, admin.ID, "Sadie")
	if err != nil {
		t.Fatalf("create api key: %v", err)
	}
	ku, err := store.AuthenticateAPIKey(ctx, raw)
	if err != nil || ku.ID != admin.ID {
		t.Fatalf("auth api key failed: user=%v err=%v", ku, err)
	}
	keys, err := store.ListAPIKeys(ctx, admin.ID)
	if err != nil || len(keys) != 1 || keys[0].LastUsedAt == nil {
		t.Fatalf("expected 1 api key with last_used_at, got %+v err=%v", keys, err)
	}
	if err := store.DeleteAPIKey(ctx, admin.ID, key.ID); err != nil {
		t.Fatalf("delete api key: %v", err)
	}
	if _, err := store.AuthenticateAPIKey(ctx, raw); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected revoked key ErrUnauthorized, got %v", err)
	}
}

func runConcurrentSetupAdmin(t *testing.T, sameEmail bool) {
	t.Helper()
	conn, err := db.Open(filepath.Join(t.TempDir(), "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	store := NewStore(conn)

	const workers = 8
	type result struct {
		user *User
		err  error
	}
	results := make([]result, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range workers {
		email := fmt.Sprintf("admin%d@example.test", i)
		if sameEmail {
			email = "admin@example.test"
		}
		wg.Add(1)
		go func(idx int, addr string) {
			defer wg.Done()
			<-start
			u, err := store.SetupAdmin(context.Background(), addr, "Admin", "password123")
			results[idx] = result{user: u, err: err}
		}(i, email)
	}
	close(start)
	wg.Wait()

	var winner *User
	var conflicts int
	for _, res := range results {
		switch {
		case res.err == nil:
			if winner != nil {
				t.Fatalf("multiple admins created: %+v and %+v", winner, res.user)
			}
			winner = res.user
		case errors.Is(res.err, ErrAlreadySetUp):
			conflicts++
		default:
			t.Fatalf("unexpected error: %v", res.err)
		}
	}
	if winner == nil || winner.Role != "admin" || conflicts != workers-1 {
		t.Fatalf("winner=%+v conflicts=%d, want 1 admin and %d ErrAlreadySetUp", winner, conflicts, workers-1)
	}
	users, err := store.ListUsers(context.Background())
	if err != nil || len(users) != 1 || users[0].ID != winner.ID {
		t.Fatalf("stored users=%+v err=%v, want only %s", users, err, winner.ID)
	}
}

func TestSetupAdminConcurrent(t *testing.T) {
	t.Parallel()
	t.Run("distinct_emails", func(t *testing.T) {
		t.Parallel()
		runConcurrentSetupAdmin(t, false)
	})
	t.Run("identical_emails", func(t *testing.T) {
		t.Parallel()
		runConcurrentSetupAdmin(t, true)
	})
}

func TestResolveRequestUserPrecedence(t *testing.T) {
	t.Parallel()
	conn, err := db.Open(filepath.Join(t.TempDir(), "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	store := NewStore(conn)
	ctx := context.Background()

	admin, err := store.SetupAdmin(ctx, "admin@example.test", "Admin", "password123")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	member, err := store.CreateUser(ctx, "member@example.test", "Member", "password123", "member")
	if err != nil {
		t.Fatalf("create member: %v", err)
	}
	adminTok, _, err := store.CreateSession(ctx, admin.ID)
	if err != nil {
		t.Fatalf("create admin session: %v", err)
	}
	_, memberKey, err := store.CreateAPIKey(ctx, member.ID, "member-key")
	if err != nil {
		t.Fatalf("create member key: %v", err)
	}
	revokedMeta, revokedKey, err := store.CreateAPIKey(ctx, member.ID, "revoked")
	if err != nil {
		t.Fatalf("create revoked key: %v", err)
	}
	if err := store.DeleteAPIKey(ctx, member.ID, revokedMeta.ID); err != nil {
		t.Fatalf("revoke key: %v", err)
	}

	tests := []struct {
		name      string
		authHdr   string
		cookieVal string
		wantID    string
		wantErr   error
	}{
		{name: "bearer_overrides_cookie", authHdr: "Bearer " + memberKey, cookieVal: adminTok, wantID: member.ID},
		{name: "lowercase_bearer_overrides_cookie", authHdr: "bearer " + memberKey, cookieVal: adminTok, wantID: member.ID},
		{name: "invalid_bearer_fails_closed", authHdr: "Bearer onshelf_invalid", cookieVal: adminTok, wantErr: ErrUnauthorized},
		{name: "revoked_bearer_fails_closed", authHdr: "Bearer " + revokedKey, cookieVal: adminTok, wantErr: ErrUnauthorized},
		{name: "empty_bearer_fails_closed", authHdr: "Bearer   ", cookieVal: adminTok, wantErr: ErrUnauthorized},
		{name: "basic_scheme_fails_closed", authHdr: "Basic dXNlcjpwYXNz", cookieVal: adminTok, wantErr: ErrUnauthorized},
		{name: "bare_key_fails_closed", authHdr: memberKey, cookieVal: adminTok, wantErr: ErrUnauthorized},
		{name: "whitespace_auth_falls_back_to_cookie", authHdr: "   \t  ", cookieVal: adminTok, wantID: admin.ID},
		{name: "missing_credentials", wantErr: ErrUnauthorized},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
			if tc.authHdr != "" {
				req.Header.Set("Authorization", tc.authHdr)
			}
			if tc.cookieVal != "" {
				req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: tc.cookieVal})
			}
			u, err := store.ResolveRequestUser(req)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err=%v user=%+v, want %v", err, u, tc.wantErr)
				}
				return
			}
			if err != nil || u.ID != tc.wantID {
				t.Fatalf("user=%+v err=%v, want id %s", u, err, tc.wantID)
			}
		})
	}
}

func TestPasswordBounds(t *testing.T) {
	t.Parallel()
	store, _ := newSSOTestStore(t)
	for _, pw := range []string{"1234567", strings.Repeat("é", 37), strings.Repeat("x", 73)} {
		if _, err := hashPassword(pw); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("hash password length %d: %v", len(pw), err)
		}
		if _, err := store.CreateUser(context.Background(), "reader@example.com", "Reader", pw, "member"); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("create password length %d: %v", len(pw), err)
		}
	}
	if _, err := hashPassword(strings.Repeat("x", 72)); err != nil {
		t.Fatal(err)
	}
}

func TestChangePassword(t *testing.T) {
	t.Parallel()
	store, _, admin, _ := newSSOHousehold(t)
	ctx := context.Background()
	keep, _, err := store.CreateSession(ctx, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := store.CreateSession(ctx, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := store.CreateAPIKey(ctx, admin.ID, "test")
	if err != nil {
		t.Fatal(err)
	}
	checkSession := func(token string, want error) {
		t.Helper()
		u, err := store.AuthenticateSession(ctx, token)
		if !errors.Is(err, want) || (want == nil && !u.HasPassword) {
			t.Fatalf("session user=%v err=%v want=%v", u, err, want)
		}
	}
	if err := store.ChangePassword(ctx, admin.ID, "wrong", "new password", keep); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("wrong password: %v", err)
	}
	checkSession(keep, nil)
	checkSession(other, nil)
	if _, err := store.AuthenticatePassword(ctx, admin.Email, "password123"); err != nil {
		t.Fatal(err)
	}
	if err := store.ChangePassword(ctx, admin.ID, "password123", "new password", keep); err != nil {
		t.Fatal(err)
	}
	checkSession(keep, nil)
	checkSession(other, ErrUnauthorized)
	if u, err := store.AuthenticateAPIKey(ctx, key); err != nil || !u.HasPassword {
		t.Fatalf("key user=%v err=%v", u, err)
	}
	if u, err := store.AuthenticatePassword(ctx, admin.Email, "new password"); err != nil || !u.HasPassword {
		t.Fatalf("new login user=%v err=%v", u, err)
	}
	if _, err := store.AuthenticatePassword(ctx, admin.Email, "password123"); !errors.Is(err, ErrInvalidCreds) {
		t.Fatalf("old login: %v", err)
	}
	if err := store.SetPassword(ctx, "missing", "new password"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reset missing: %v", err)
	}
}

// Exercise the race at the comparison boundary without relying on bcrypt timing.
func TestChangePasswordConcurrentReset(t *testing.T) {
	t.Parallel()
	store, conn, admin, _ := newSSOHousehold(t)
	ctx := context.Background()
	var newerSession string
	store.comparePassword = func(hash, password []byte) error {
		if got := conn.Stats().InUse; got != 0 {
			t.Fatalf("connections held during password comparison: %d", got)
		}
		// A reset can commit after the old hash was read and before it is verified.
		if err := store.SetPassword(ctx, admin.ID, "reset password"); err != nil {
			t.Fatal(err)
		}
		var err error
		newerSession, _, err = store.CreateSession(ctx, admin.ID)
		if err != nil {
			t.Fatal(err)
		}
		return bcrypt.CompareHashAndPassword(hash, password)
	}
	if err := store.ChangePassword(ctx, admin.ID, "password123", "stale password", ""); !errors.Is(err, ErrPasswordChanged) {
		t.Fatalf("concurrent reset: got %v, want %v", err, ErrPasswordChanged)
	}
	if _, err := store.AuthenticatePassword(ctx, admin.Email, "reset password"); err != nil {
		t.Fatalf("newer password lost: %v", err)
	}
	if _, err := store.AuthenticateSession(ctx, newerSession); err != nil {
		t.Fatalf("newer session revoked by failed change: %v", err)
	}
	if err := store.ChangePassword(ctx, "missing", "password123", "stale password", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("change missing: got %v, want %v", err, ErrNotFound)
	}
}
