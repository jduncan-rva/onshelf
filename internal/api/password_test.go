package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

func TestPasswordRoutes(t *testing.T) {
	t.Parallel()
	conn, err := db.Open(filepath.Join(t.TempDir(), "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx := context.Background()
	store := auth.NewStore(conn)
	admin, err := store.SetupAdmin(ctx, "admin@example.test", "Admin", "admin password")
	if err != nil {
		t.Fatal(err)
	}
	identity := auth.SSOIdentity{Provider: "idp", Subject: "reader", Email: "reader@example.test", DisplayName: "Reader"}
	member, err := store.ResolveSSOIdentity(ctx, identity, auth.SSOPolicy{AllowProvisioning: true})
	if err != nil {
		t.Fatal(err)
	}
	session := func(id string) string {
		t.Helper()
		token, _, err := store.CreateSession(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	adminSession, caller, other := session(admin.ID), session(member.ID), session(member.ID)
	_, key, err := store.CreateAPIKey(ctx, member.ID, "test")
	if err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(Config{Auth: store})
	request := func(method, path, body, cookie, authorization string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: cookie})
		}
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s status=%d want=%d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		return rec.Body.String()
	}
	me := func(cookie, authorization string, hasPassword bool) {
		t.Helper()
		body := request("GET", "auth/me", "", cookie, authorization, 200)
		var user auth.User
		if err := json.Unmarshal([]byte(body), &user); err != nil || user.HasPassword != hasPassword || !strings.Contains(body, "has_password") {
			t.Fatalf("me: %s err=%v", body, err)
		}
	}
	me(caller, "", false)
	// API keys cannot set an initial password on an SSO-only account or change an existing one.
	request("PUT", "auth/password", `{"new_password":"api key password"}`, "", "Bearer "+key, 403)
	request("PUT", "auth/password", `{"new_password":"api key password"}`, caller, "Bearer "+key, 403)
	me(caller, "", false)
	request("PUT", "auth/password", `{"new_password":"short"}`, caller, "", 400)
	request("PUT", "auth/password", `{"new_password":"`+strings.Repeat("a", 73)+`"}`, caller, "", 400)
	request("PUT", "auth/password", `{"new_password":"first password"}`, caller, "", 200)
	me(caller, "", true)
	request("GET", "auth/me", "", other, "", 401)
	request("PUT", "auth/password", `{"new_password":"second password"}`, caller, "", 403)
	me(caller, "", true)
	if _, _, _, err := store.LoginPassword(ctx, member.Email, "first password"); err != nil {
		t.Fatal(err)
	}

	other = session(member.ID)
	request("PUT", "auth/password", `{"current_password":"first password","new_password":"second password"}`, caller, "  \t  ", 200)
	me(caller, "", true)
	request("GET", "auth/me", "", other, "", 401)

	request("PUT", "auth/password", `{"current_password":"second password","new_password":"third password"}`, caller, "Bearer "+key, 403)
	me(caller, "", true)
	me("", "Bearer "+key, true)

	reset := "users/" + member.ID + "/password"
	target := session(member.ID)
	request("PUT", reset, `{"password":"reset password"}`, target, "", 403)
	request("PUT", "users/missing/password", `{"password":"reset password"}`, adminSession, "", 404)
	request("PUT", "users/"+admin.ID+"/password", `{"password":"reset password"}`, adminSession, "", 400)
	request("PUT", reset, `{"password":"reset password"}`, adminSession, "", 200)
	request("GET", "auth/me", "", target, "", 401)
	me(adminSession, "", true)
	me("", "Bearer "+key, true)
	u, err := store.ResolveSSOIdentity(ctx, identity, auth.SSOPolicy{})
	if err != nil || u.ID != member.ID || u.Role != "member" || !u.HasPassword {
		t.Fatalf("SSO link: %v %v", u, err)
	}
	request("POST", "auth/login", `{"email":"reader@example.test","password":"second password"}`, "", "", 401)
	req := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"email":"reader@example.test","password":"reset password"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 || len(rec.Result().Cookies()) != 1 || !strings.Contains(rec.Body.String(), member.ID) {
		t.Fatalf("login status=%d cookies=%v body=%s", rec.Code, rec.Result().Cookies(), rec.Body.String())
	}
	me(rec.Result().Cookies()[0].Value, "", true)
}

func TestPasswordRoutesErrorMapping(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err    error
		status int
	}{
		{auth.ErrPasswordChanged, http.StatusConflict},
		{auth.ErrNotFound, http.StatusNotFound},
	} {
		rec := httptest.NewRecorder()
		mapErr(rec, tc.err)
		if rec.Code != tc.status {
			t.Errorf("mapErr(%v) status=%d want=%d: %s", tc.err, rec.Code, tc.status, rec.Body.String())
		}
	}
}
