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

	admin, err := store.SetupAdmin(ctx, "Alex@Example.com", "Alex Reader", "correct horse battery")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	if admin.Role != "admin" || admin.Email != "alex@example.com" {
		t.Fatalf("unexpected admin: %+v", admin)
	}
	if _, err := store.SetupAdmin(ctx, "other@example.com", "Other", "another password"); !errors.Is(err, ErrAlreadySetUp) {
		t.Fatalf("expected ErrAlreadySetUp, got %v", err)
	}

	if _, _, _, err := store.LoginPasswordForUser(ctx, admin.ID, "alex@example.com", "wrong"); !errors.Is(err, ErrInvalidCreds) {
		t.Fatalf("expected ErrInvalidCreds, got %v", err)
	}
	for _, id := range []string{"", "wrong-user"} {
		if u, token, _, err := store.LoginPasswordForUser(ctx, id, admin.Email, "correct horse battery"); !errors.Is(err, ErrInvalidCreds) || u != nil || token != "" {
			t.Fatalf("route %q: user=%v token=%q err=%v", id, u, token, err)
		}
	}
	u, _, _, err := store.LoginPasswordForUser(ctx, admin.ID, "ALEX@EXAMPLE.COM", "correct horse battery")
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

	key, raw, err := store.CreateAPIKey(ctx, admin.ID, "agent")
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
		authHdrs  []string
		cookieVal string
		wantID    string
		wantErr   error
	}{
		{name: "bearer_overrides_cookie", authHdrs: []string{"Bearer " + memberKey}, cookieVal: adminTok, wantID: member.ID},
		{name: "lowercase_bearer_overrides_cookie", authHdrs: []string{"bearer " + memberKey}, cookieVal: adminTok, wantID: member.ID},
		{name: "uppercase_bearer_overrides_cookie", authHdrs: []string{"BEARER " + memberKey}, cookieVal: adminTok, wantID: member.ID},
		{name: "mixed_case_bearer_overrides_cookie", authHdrs: []string{"BeArEr " + memberKey}, cookieVal: adminTok, wantID: member.ID},
		{name: "invalid_bearer_fails_closed", authHdrs: []string{"Bearer onshelf_invalid"}, cookieVal: adminTok, wantErr: ErrUnauthorized},
		{name: "revoked_bearer_fails_closed", authHdrs: []string{"Bearer " + revokedKey}, cookieVal: adminTok, wantErr: ErrUnauthorized},
		{name: "empty_bearer_fails_closed", authHdrs: []string{"Bearer   "}, cookieVal: adminTok, wantErr: ErrUnauthorized},
		{name: "basic_scheme_fails_closed", authHdrs: []string{"Basic dXNlcjpwYXNz"}, cookieVal: adminTok, wantErr: ErrUnauthorized},
		{name: "bare_key_fails_closed", authHdrs: []string{memberKey}, cookieVal: adminTok, wantErr: ErrUnauthorized},
		{name: "multiple_blank_and_valid_bearer_fails_closed", authHdrs: []string{"", "Bearer " + memberKey}, cookieVal: adminTok, wantErr: ErrUnauthorized},
		{name: "multiple_valid_bearer_and_blank_fails_closed", authHdrs: []string{"Bearer " + memberKey, ""}, cookieVal: adminTok, wantErr: ErrUnauthorized},
		{name: "multiple_conflicting_bearer_fails_closed", authHdrs: []string{"Bearer " + memberKey, "Bearer onshelf_other"}, cookieVal: adminTok, wantErr: ErrUnauthorized},
		{name: "multiple_blank_headers_fail_closed", authHdrs: []string{"", "   "}, cookieVal: adminTok, wantErr: ErrUnauthorized},
		{name: "whitespace_auth_falls_back_to_cookie", authHdrs: []string{"   \t  "}, cookieVal: adminTok, wantID: admin.ID},
		{name: "missing_credentials", wantErr: ErrUnauthorized},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
			for _, h := range tc.authHdrs {
				req.Header.Add("Authorization", h)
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
	if _, _, _, err := store.LoginPasswordForUser(ctx, admin.ID, admin.Email, "password123"); err != nil {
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
	if u, _, _, err := store.LoginPasswordForUser(ctx, admin.ID, admin.Email, "new password"); err != nil || !u.HasPassword {
		t.Fatalf("new login user=%v err=%v", u, err)
	}
	if _, _, _, err := store.LoginPasswordForUser(ctx, admin.ID, admin.Email, "password123"); !errors.Is(err, ErrInvalidCreds) {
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
	store.comparePassword = bcrypt.CompareHashAndPassword
	if _, _, _, err := store.LoginPasswordForUser(ctx, admin.ID, admin.Email, "reset password"); err != nil {
		t.Fatalf("newer password lost: %v", err)
	}
	if _, err := store.AuthenticateSession(ctx, newerSession); err != nil {
		t.Fatalf("newer session revoked by failed change: %v", err)
	}
	if err := store.ChangePassword(ctx, "missing", "password123", "stale password", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("change missing: got %v, want %v", err, ErrNotFound)
	}
}

type passwordUpdate struct {
	name    string
	newPass string
	// run updates admin's password; keep is the caller session for self-service changes.
	run func(store *Store, adminID, keep string) error
	// keepSurvives reports whether the calling session survives (the self-service exception).
	keepSurvives bool
}

var passwordUpdates = []passwordUpdate{
	{name: "reset", newPass: "reset password", run: func(store *Store, adminID, _ string) error {
		return store.SetPassword(context.Background(), adminID, "reset password")
	}},
	{name: "change", newPass: "changed password", keepSurvives: true, run: func(store *Store, adminID, keep string) error {
		return store.ChangePassword(context.Background(), adminID, "password123", "changed password", keep)
	}},
}

func checkSessions(t *testing.T, store *Store, want map[string]error) {
	t.Helper()
	for token, wantErr := range want {
		if _, err := store.AuthenticateSession(context.Background(), token); !errors.Is(err, wantErr) {
			t.Fatalf("session %s…: err=%v want=%v", token[:6], err, wantErr)
		}
	}
}

func newSessions(t *testing.T, store *Store, ids ...string) []string {
	t.Helper()
	out := make([]string, len(ids))
	for i, id := range ids {
		tok, _, err := store.CreateSession(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = tok
	}
	return out
}

// A login verified against a superseded hash must not leave a surviving session.
func TestLoginPasswordRacesPasswordUpdate(t *testing.T) {
	t.Parallel()
	for _, op := range passwordUpdates {
		t.Run(op.name, func(t *testing.T) {
			t.Parallel()
			store, conn, admin, member := newSSOHousehold(t)
			ctx := context.Background()
			s := newSessions(t, store, admin.ID, admin.ID, member.ID)
			keep, before, memberTok := s[0], s[1], s[2]
			fired := false
			store.comparePassword = func(hash, password []byte) error {
				if !fired {
					fired = true
					if got := conn.Stats().InUse; got != 0 {
						t.Fatalf("connections held during password comparison: %d", got)
					}
					// The update commits after the stale hash was read and before it is verified.
					if err := op.run(store, admin.ID, keep); err != nil {
						t.Fatal(err)
					}
				}
				return bcrypt.CompareHashAndPassword(hash, password)
			}
			if u, tok, _, err := store.LoginPasswordForUser(ctx, admin.ID, admin.Email, "password123"); !errors.Is(err, ErrInvalidCreds) || u != nil || tok != "" {
				t.Fatalf("stale login: user=%v token=%q err=%v, want ErrInvalidCreds", u, tok, err)
			}
			if !fired {
				t.Fatal("password update was not interleaved")
			}
			var adminSessions int
			if err := conn.QueryRow(`SELECT COUNT(1) FROM sessions WHERE user_id = ?`, admin.ID).Scan(&adminSessions); err != nil {
				t.Fatal(err)
			}
			wantKeep, wantAdminSessions := error(ErrUnauthorized), 0
			if op.keepSurvives {
				wantKeep, wantAdminSessions = nil, 1
			}
			if adminSessions != wantAdminSessions {
				t.Fatalf("admin sessions=%d want=%d", adminSessions, wantAdminSessions)
			}
			checkSessions(t, store, map[string]error{keep: wantKeep, before: ErrUnauthorized, memberTok: nil})

			u, tok, _, err := store.LoginPasswordForUser(ctx, admin.ID, admin.Email, op.newPass)
			if err != nil || u.ID != admin.ID || !u.HasPassword {
				t.Fatalf("new login: user=%v err=%v", u, err)
			}
			checkSessions(t, store, map[string]error{tok: nil})
			if _, _, _, err := store.LoginPasswordForUser(ctx, admin.ID, admin.Email, "password123"); !errors.Is(err, ErrInvalidCreds) {
				t.Fatalf("old login after update: %v", err)
			}
		})
	}
}

// A failed session revocation must roll back the credential write; a retry applies both.
func TestPasswordUpdateRollsBackWhenRevocationFails(t *testing.T) {
	t.Parallel()
	for _, op := range passwordUpdates {
		t.Run(op.name, func(t *testing.T) {
			t.Parallel()
			store, conn, admin, member := newSSOHousehold(t)
			ctx := context.Background()
			s := newSessions(t, store, admin.ID, admin.ID, member.ID)
			keep, other, memberTok := s[0], s[1], s[2]
			if _, err := conn.Exec(`CREATE TRIGGER fail_revoke BEFORE DELETE ON sessions BEGIN SELECT RAISE(ABORT, 'injected revoke failure'); END`); err != nil {
				t.Fatal(err)
			}
			if err := op.run(store, admin.ID, keep); err == nil || !strings.Contains(err.Error(), "injected revoke failure") {
				t.Fatalf("update with failing revocation: %v", err)
			}
			if _, _, _, err := store.LoginPasswordForUser(ctx, admin.ID, admin.Email, "password123"); err != nil {
				t.Fatalf("old password lost after failed update: %v", err)
			}
			if _, _, _, err := store.LoginPasswordForUser(ctx, admin.ID, admin.Email, op.newPass); !errors.Is(err, ErrInvalidCreds) {
				t.Fatalf("new password applied despite failure: %v", err)
			}
			checkSessions(t, store, map[string]error{keep: nil, other: nil, memberTok: nil})

			if _, err := conn.Exec(`DROP TRIGGER fail_revoke`); err != nil {
				t.Fatal(err)
			}
			if err := op.run(store, admin.ID, keep); err != nil {
				t.Fatalf("retry: %v", err)
			}
			if _, _, _, err := store.LoginPasswordForUser(ctx, admin.ID, admin.Email, op.newPass); err != nil {
				t.Fatalf("new password after retry: %v", err)
			}
			if _, _, _, err := store.LoginPasswordForUser(ctx, admin.ID, admin.Email, "password123"); !errors.Is(err, ErrInvalidCreds) {
				t.Fatalf("old password after retry: %v", err)
			}
			wantKeep := error(ErrUnauthorized)
			if op.keepSurvives {
				wantKeep = nil
			}
			checkSessions(t, store, map[string]error{keep: wantKeep, other: ErrUnauthorized, memberTok: nil})
		})
	}
}

func TestCreateSessionMissingUser(t *testing.T) {
	t.Parallel()
	store, _ := newSSOTestStore(t)
	if _, _, err := store.CreateSession(context.Background(), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("create session for missing user: %v", err)
	}
}

// Unknown emails and accounts without a local password must still run a bcrypt comparison.
func TestLoginPasswordComparesWhenNoLocalHash(t *testing.T) {
	t.Parallel()
	store, conn, _, member := newSSOHousehold(t)
	ctx := context.Background()
	if _, err := conn.Exec(`UPDATE users SET password_hash = '' WHERE id = ?`, member.ID); err != nil {
		t.Fatalf("clear password hash: %v", err)
	}
	var compared [][]byte
	store.comparePassword = func(hash, password []byte) error {
		compared = append(compared, hash)
		return bcrypt.CompareHashAndPassword(hash, password)
	}
	for _, email := range []string{"nobody@example.test", member.Email} {
		before := len(compared)
		if _, _, _, err := store.LoginPasswordForUser(ctx, member.ID, email, "password123"); !errors.Is(err, ErrInvalidCreds) {
			t.Fatalf("%s: err=%v, want ErrInvalidCreds", email, err)
		}
		if len(compared) != before+1 || string(compared[before]) != dummyHash() {
			t.Fatalf("%s: comparisons=%d, want one against the dummy hash", email, len(compared)-before)
		}
	}
}

func TestAuthStoreWriteErrors(t *testing.T) {
	t.Parallel()
	store, conn, admin, _ := newSSOHousehold(t)
	ctx := context.Background()
	var logs []string
	store.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	key, raw, err := store.CreateAPIKey(ctx, admin.ID, "k")
	if err != nil {
		t.Fatal(err)
	}
	sess, _, err := store.CreateSession(ctx, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TRIGGER fail_touch BEFORE UPDATE ON api_keys BEGIN SELECT RAISE(ABORT, 'injected touch failure'); END`,
		`CREATE TRIGGER fail_del_session BEFORE DELETE ON sessions BEGIN SELECT RAISE(ABORT, 'injected session failure'); END`,
		`CREATE TRIGGER fail_del_key BEFORE DELETE ON api_keys BEGIN SELECT RAISE(ABORT, 'injected key failure'); END`,
	} {
		if _, err := conn.Exec(q); err != nil {
			t.Fatal(err)
		}
	}

	if u, err := store.AuthenticateAPIKey(ctx, raw); err != nil || u.ID != admin.ID {
		t.Fatalf("api key auth must succeed despite bookkeeping failure: %v", err)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "last_used_at") || !strings.Contains(logs[0], "injected touch failure") || strings.Contains(logs[0], raw) {
		t.Fatalf("last_used log: %q", logs)
	}

	store.now = func() time.Time { return time.Now().Add(2 * sessionTTL) }
	if _, err := store.AuthenticateSession(ctx, sess); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expired session: %v", err)
	}
	if len(logs) != 2 || !strings.Contains(logs[1], "expired session") || !strings.Contains(logs[1], "injected session failure") || strings.Contains(logs[1], sess) {
		t.Fatalf("expired session log: %q", logs)
	}

	if err := store.DeleteAPIKey(ctx, admin.ID, key.ID); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("delete failure must not be ErrNotFound: %v", err)
	}
	if _, err := conn.Exec(`DROP TRIGGER fail_del_key`); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteAPIKey(ctx, admin.ID, key.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := store.DeleteAPIKey(ctx, admin.ID, key.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing key: %v", err)
	}
}
