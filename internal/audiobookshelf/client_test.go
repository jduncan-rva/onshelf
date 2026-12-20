package audiobookshelf

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCanonicalizeAndAllowlist(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ in, want string }{
		{"https://ABS.Example.com/", "https://abs.example.com"},
		{"http://192.168.1.50:13378", "http://192.168.1.50:13378"},
		{" https://media.example.com/proxy/abs/ ", "https://media.example.com/proxy/abs"},
	} {
		got, err := CanonicalizeBaseURL(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("CanonicalizeBaseURL(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}

	for _, raw := range []string{
		"",
		"ftp://abs.example.com",
		"https://",
		"https://user:super_secret_pw@abs.example.com",
		"https://abs.example.com?token=super_secret_pw",
		"https://abs.example.com?",
		"https://abs.example.com#super_secret_pw",
		"https://abs.example.com#",
		"https://abs.example.com/abs/../admin",
		"https://abs.example.com/abs/%2e%2e/admin",
		"https://abs.example.com/abs//v1",
	} {
		_, err := CanonicalizeBaseURL(raw)
		if !errors.Is(err, ErrInvalidInput) || strings.Contains(err.Error(), "super_secret_pw") {
			t.Fatalf("CanonicalizeBaseURL(%q) err = %v", raw, err)
		}
	}

	empty, err := ParseAllowedURLs("   ")
	if err != nil || len(empty) != 0 {
		t.Fatalf("ParseAllowedURLs empty = %v, %v", empty, err)
	}
	parsed, err := ParseAllowedURLs("https://abs.example.com/, http://192.168.1.10:13378/abs/, https://abs.example.com")
	if err != nil || len(parsed) != 2 || parsed[0] != "https://abs.example.com" || parsed[1] != "http://192.168.1.10:13378/abs" {
		t.Fatalf("ParseAllowedURLs = %v, %v", parsed, err)
	}
}

func TestClientBasePathBearerAndItemEscaping(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const validToken = "abs_bearer_secret_token_777"

	var unapprovedHits atomic.Int32
	unapproved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		unapprovedHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(unapproved.Close)

	var lastEscaped atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastEscaped.Store(r.URL.EscapedPath() + "|" + r.URL.RawQuery)
		if r.Header.Get("Authorization") != "Bearer "+validToken {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.EscapedPath() {
		case "/subpath/abs/api/me":
			_, _ = w.Write([]byte(`{"id":"usr_42","username":"reader","mediaProgress":[{"id":"li_1","libraryItemId":"li_1","duration":3600.4,"progress":0.5,"currentTime":1800.2,"isFinished":false,"hideFromContinueListening":true,"startedAt":1735689600000,"finishedAt":null}]}`))
		case "/subpath/abs/api/items/li_1%2F..%2Fspecial%20id%23f%3Fq=1":
			_, _ = w.Write([]byte(`{"id":"li_1/../special id#f?q=1","mediaType":"book","media":{"metadata":{"title":"The Dispossessed","authorName":"Ursula K. Le Guin, Coauthor","isbn":"9780061054884","asin":"B000FC1HBY"},"duration":42123.7,"audioFiles":[{"ino":"1"}]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)

	allowedBase := upstream.URL + "/subpath/abs/"
	client, err := NewClient([]string{allowedBase}, nil)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	assertDisallowedBasesBlocked(t, client, unapproved.URL, upstream.URL, validToken, &unapprovedHits)

	me, err := client.FetchMe(ctx, allowedBase, validToken)
	if err != nil || me.ID != "usr_42" || formatUnixMilliUTC(me.MediaProgress[0].StartedAt) != "2025-01-01T00:00:00Z" {
		t.Fatalf("FetchMe = %+v, err = %v", me, err)
	}

	item, err := client.FetchItem(ctx, upstream.URL+"/subpath/abs", validToken, "li_1/../special id#f?q=1")
	if err != nil || item.PrimaryAuthor() != "Ursula K. Le Guin" {
		t.Fatalf("FetchItem = %+v, err = %v", item, err)
	}
	if got, _ := lastEscaped.Load().(string); got != "/subpath/abs/api/items/li_1%2F..%2Fspecial%20id%23f%3Fq=1|" {
		t.Fatalf("unexpected escaped request path: %q", got)
	}
	if _, err := client.FetchItem(ctx, allowedBase, validToken, ".."); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected dot-segment item ID rejection, got %v", err)
	}
}

func assertDisallowedBasesBlocked(t *testing.T, client *Client, unapprovedURL, missingPrefixURL, token string, hits *atomic.Int32) {
	t.Helper()
	ctx := context.Background()
	if _, err := client.FetchMe(ctx, unapprovedURL, token); !errors.Is(err, ErrDisallowedURL) || hits.Load() != 0 {
		t.Fatalf("disallowed host was not blocked: err=%v hits=%d", err, hits.Load())
	}
	if _, err := client.FetchMe(ctx, missingPrefixURL, token); !errors.Is(err, ErrDisallowedURL) {
		t.Fatalf("missing reverse-proxy prefix must fail allowlist check, got %v", err)
	}
}

func TestClientRedirectRefusalAndErrorSanitization(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const token = "abs_bearer_secret_token_888"
	const upstreamLeak = "UPSTREAM_RAW_SECRET_TRACE_999"

	var redirectHits atomic.Int32
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirectHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(redirectTarget.Close)

	var mode atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 1:
			http.Redirect(w, r, redirectTarget.URL+"/api/me", http.StatusFound)
		case 2:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(upstreamLeak))
		case 3:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(upstreamLeak))
		case 4:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("{malformed " + upstreamLeak))
		case 5:
			time.Sleep(140 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(upstream.Close)

	client, err := NewClient([]string{upstream.URL}, &http.Client{Timeout: 45 * time.Millisecond})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	mode.Store(1)
	_, redirErr := client.FetchMe(ctx, upstream.URL, token)
	if redirErr == nil || !strings.Contains(redirErr.Error(), "redirect refused") || redirectHits.Load() != 0 {
		t.Fatalf("redirect not refused: err=%v redirectHits=%d", redirErr, redirectHits.Load())
	}
	assertSanitizedClientFailures(t, client, &mode, upstream.URL, token, upstreamLeak)
}

func assertSanitizedClientFailures(t *testing.T, client *Client, mode *atomic.Int32, baseURL, token, leak string) {
	t.Helper()
	ctx := context.Background()
	for _, tc := range []struct {
		m    int32
		want string
	}{
		{2, "HTTP 401"},
		{3, "HTTP 500"},
		{4, "invalid JSON"},
		{5, "timed out"},
	} {
		mode.Store(tc.m)
		_, err := client.FetchMe(ctx, baseURL, token)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("mode %d: expected %q, got %v", tc.m, tc.want, err)
		}
		if strings.Contains(err.Error(), leak) || strings.Contains(err.Error(), token) {
			t.Fatalf("mode %d leaked secret: %v", tc.m, err)
		}
	}
}
