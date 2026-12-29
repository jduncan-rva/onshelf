package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestHouseholdSearchLinksAPI(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	srv := newTestServer(Config{
		Auth:    auth.NewStore(conn),
		Library: library.NewStore(conn, filepath.Join(dir, "covers")),
	})

	do := func(method, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/v1/household/search-links", bytes.NewBufferString(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// Setup admin account.
	setupReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", strings.NewReader(`{"email":"admin@example.test","display_name":"Admin","password":"password123"}`))
	setupReq.Header.Set("Content-Type", "application/json")
	setupRec := httptest.NewRecorder()
	srv.ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusCreated {
		t.Fatalf("setup admin: %d %s", setupRec.Code, setupRec.Body.String())
	}
	adminCookie := setupRec.Result().Cookies()[0]

	// Create and log in member account.
	createMember := httptest.NewRequest(http.MethodPost, "/api/v1/users", strings.NewReader(`{"email":"member@example.test","display_name":"Member","password":"password123","role":"member"}`))
	createMember.Header.Set("Content-Type", "application/json")
	createMember.AddCookie(adminCookie)
	memberRec := httptest.NewRecorder()
	srv.ServeHTTP(memberRec, createMember)
	if memberRec.Code != http.StatusCreated {
		t.Fatalf("create member: %d %s", memberRec.Code, memberRec.Body.String())
	}
	loginReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"email":"member@example.test","password":"password123"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	srv.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login member: %d %s", loginRec.Code, loginRec.Body.String())
	}
	memberCookie := loginRec.Result().Cookies()[0]

	// Unauthenticated GET and PUT return 401.
	if r := do(http.MethodGet, "", nil); r.Code != http.StatusUnauthorized {
		t.Fatalf("unauth GET: %d %s", r.Code, r.Body.String())
	}
	if r := do(http.MethodPut, `{"links":[]}`, nil); r.Code != http.StatusUnauthorized {
		t.Fatalf("unauth PUT: %d %s", r.Code, r.Body.String())
	}

	// Empty default returns {"links":[]}.
	r := do(http.MethodGet, "", memberCookie)
	if r.Code != http.StatusOK {
		t.Fatalf("member initial GET: %d %s", r.Code, r.Body.String())
	}
	if strings.TrimSpace(r.Body.String()) != `{"links":[]}` {
		t.Fatalf("expected empty links JSON, got %q", r.Body.String())
	}

	// Member PUT returns 403.
	if r := do(http.MethodPut, `{"links":[{"label":"Wake","url_template":"https://catalog.wake.gov/?q={query}"}]}`, memberCookie); r.Code != http.StatusForbidden {
		t.Fatalf("member PUT: expected 403, got %d %s", r.Code, r.Body.String())
	}

	// Admin validation failures return 400.
	badBodies := []struct {
		name string
		body string
	}{
		{"invalid json", `{`},
		{"missing links", `{}`},
		{"null links", `{"links":null}`},
		{"unknown field", `{"links":[],"extra":true}`},
		{"unknown link field", `{"links":[{"label":"A","url_template":"https://example.com?q={query}","extra":1}]}`},
		{"empty label", `{"links":[{"label":"  ","url_template":"https://example.com?q={query}"}]}`},
		{"javascript scheme", `{"links":[{"label":"XSS","url_template":"javascript:alert(1)"}]}`},
		{"data scheme", `{"links":[{"label":"Data","url_template":"data:text/html,hi"}]}`},
		{"relative url", `{"links":[{"label":"Rel","url_template":"/search?q={query}"}]}`},
		{"malformed url", `{"links":[{"label":"Bad","url_template":"https://example.com/%ZZ"}]}`},
		{"six links", `{"links":[
			{"label":"1","url_template":"https://example.com/1?q={query}"},
			{"label":"2","url_template":"https://example.com/2?q={query}"},
			{"label":"3","url_template":"https://example.com/3?q={query}"},
			{"label":"4","url_template":"https://example.com/4?q={query}"},
			{"label":"5","url_template":"https://example.com/5?q={query}"},
			{"label":"6","url_template":"https://example.com/6?q={query}"}
		]}`},
	}
	for _, tc := range badBodies {
		if r := do(http.MethodPut, tc.body, adminCookie); r.Code != http.StatusBadRequest {
			t.Fatalf("%s: expected 400, got %d %s", tc.name, r.Code, r.Body.String())
		}
	}

	// Admin PUT saves ordered list and returns saved trimmed links.
	putBody := `{"links":[
		{"label":" Wake County ","url_template":" https://catalog.wake.gov/Search/Results?lookfor0%5B%5D={query} ","copy_isbn":true},
		{"label":"Libby","url_template":"https://libbyapp.com/search?q={title}%20{author}","owned_only":true}
	]}`
	r = do(http.MethodPut, putBody, adminCookie)
	if r.Code != http.StatusOK {
		t.Fatalf("admin PUT: %d %s", r.Code, r.Body.String())
	}
	want := householdSearchLinksPayload{
		Links: []library.HouseholdSearchLink{
			{Label: "Wake County", URLTemplate: "https://catalog.wake.gov/Search/Results?lookfor0%5B%5D={query}", CopyISBN: true},
			{Label: "Libby", URLTemplate: "https://libbyapp.com/search?q={title}%20{author}", OwnedOnly: true},
		},
	}
	var gotPut householdSearchLinksPayload
	if err := json.Unmarshal(r.Body.Bytes(), &gotPut); err != nil {
		t.Fatalf("decode PUT response: %v", err)
	}
	if !reflect.DeepEqual(gotPut, want) {
		t.Fatalf("PUT response mismatch:\ngot:  %#v\nwant: %#v", gotPut, want)
	}

	// Member GET sees the admin-saved links in exact order.
	r = do(http.MethodGet, "", memberCookie)
	if r.Code != http.StatusOK {
		t.Fatalf("member GET: %d %s", r.Code, r.Body.String())
	}
	var gotGet householdSearchLinksPayload
	if err := json.Unmarshal(r.Body.Bytes(), &gotGet); err != nil {
		t.Fatalf("decode GET response: %v", err)
	}
	if !reflect.DeepEqual(gotGet, want) {
		t.Fatalf("member GET mismatch:\ngot:  %#v\nwant: %#v", gotGet, want)
	}
	if !strings.Contains(r.Body.String(), `"copy_isbn":false`) || !strings.Contains(r.Body.String(), `"owned_only":false`) {
		t.Fatalf("GET must always include both option booleans, got %q", r.Body.String())
	}

	// Admin PUT empty array clears the list.
	r = do(http.MethodPut, `{"links":[]}`, adminCookie)
	if r.Code != http.StatusOK || strings.TrimSpace(r.Body.String()) != `{"links":[]}` {
		t.Fatalf("clear PUT: %d %q", r.Code, r.Body.String())
	}
}
