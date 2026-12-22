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
		case "/subpath/abs/api/items/li_1-special":
			_, _ = w.Write([]byte(`{"id":"li_1-special","mediaType":"book","media":{"metadata":{"title":"The Dispossessed","authorName":"Ursula K. Le Guin, Coauthor","isbn":"9780061054884","asin":"B000FC1HBY"},"duration":42123.7,"audioFiles":[{"ino":"1"}]}}`))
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

	item, err := client.FetchItem(ctx, upstream.URL+"/subpath/abs", validToken, "li_1-special")
	if err != nil || item.PrimaryAuthor() != "Ursula K. Le Guin" {
		t.Fatalf("FetchItem = %+v, err = %v", item, err)
	}
	if got, _ := lastEscaped.Load().(string); got != "/subpath/abs/api/items/li_1-special|" {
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
			<-r.Context().Done() // hold until the client timeout aborts the request
		}
	}))
	t.Cleanup(upstream.Close)

	client, err := NewClient([]string{upstream.URL}, &http.Client{Timeout: time.Second})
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

func TestCanonicalizeBasePathEscapingAndIdempotency(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ in, want string }{
		{"https://abs.example.com/my abs/", "https://abs.example.com/my%20abs"},
		{"https://abs.example.com/my%20abs", "https://abs.example.com/my%20abs"},
		{"https://abs.example.com/bücher", "https://abs.example.com/b%C3%BCcher"},
		{"https://abs.example.com/b%c3%bccher/", "https://abs.example.com/b%C3%BCcher"},
		{"https://abs.example.com/a%3Fb", "https://abs.example.com/a%3Fb"},
		{"https://abs.example.com/a%3fb", "https://abs.example.com/a%3Fb"},
		{"https://abs.example.com/a%23b", "https://abs.example.com/a%23b"},
		{"https://abs.example.com/a%25b", "https://abs.example.com/a%25b"},
		{"https://abs.example.com/my abs/caf%C3%A9/a%3Fb%23c%25d/", "https://abs.example.com/my%20abs/caf%C3%A9/a%3Fb%23c%25d"},
	} {
		got, err := CanonicalizeBaseURL(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("CanonicalizeBaseURL(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
		again, err := CanonicalizeBaseURL(got)
		if err != nil || again != got {
			t.Fatalf("CanonicalizeBaseURL not idempotent: %q -> %q (%v)", got, again, err)
		}
	}

	for _, raw := range []string{
		"https://abs.example.com/a%0Ab/secret_path",
		"https://abs.example.com/a%0Db/secret_path",
		"https://abs.example.com/a%00b/secret_path",
		"https://abs.example.com/a%7Fb/secret_path",
		"https://abs.example.com/a%2Gb/secret_path",
		"https://abs.example.com/a%/secret_path",
		"https://abs.example.com/a%2Fb/secret_path",
		"https://abs.example.com/a%5Cb/secret_path",
		"https://abs.example.com/a%252Fb/secret_path",
		"https://abs.example.com/a%255Cb/secret_path",
		"https://abs.example.com/%252e%252e/secret_path",
		"https://abs.example.com/a%250Ab/secret_path",
		"https://abs.example.com/a%25252Fb/secret_path",
		"https://abs.example.com/a%25b%252Fb/secret_path",
	} {
		_, err := CanonicalizeBaseURL(raw)
		if !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("CanonicalizeBaseURL(%q) err = %v; want ErrInvalidInput", raw, err)
		}
		if strings.Contains(err.Error(), "secret_path") || strings.Contains(err.Error(), raw) {
			t.Fatalf("CanonicalizeBaseURL(%q) leaked input in err: %v", raw, err)
		}
	}
}

func TestCanonicalizeRejectionsAndAllowlistPartialError(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{
		`https://abs.example.com\secret_val`,
		`https://abs.example.com/a\b/secret_val`,
		"https://abs.example.com/a\rb/secret_val",
		"https://abs.example.com/a\nb/secret_val",
		"https://abs.example.com/a\x00b/secret_val",
		"https://abs.example.com/a\x7fb/secret_val",
		"https://abs.example.com:0",
		"https://abs.example.com:65536",
		"https://abs.example.com:abc",
	} {
		_, err := CanonicalizeBaseURL(raw)
		if !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("CanonicalizeBaseURL(%q) err = %v; want ErrInvalidInput", raw, err)
		}
		if strings.Contains(err.Error(), raw) || strings.Contains(err.Error(), "secret_val") {
			t.Fatalf("CanonicalizeBaseURL(%q) leaked input in err: %v", raw, err)
		}
	}

	got, err := ParseAllowedURLs("https://abs.example.com/, https://bad.example.com:65536")
	if err == nil || len(got) != 0 {
		t.Fatalf("ParseAllowedURLs partial invalid = %v, %v; want empty slice and error", got, err)
	}
}

func TestClientEncodedSubpathWirePreservation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const token = "abs_bearer_wire_token"

	var lastReq atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastReq.Store(r.RequestURI + "|" + r.URL.RawQuery)
		switch r.RequestURI {
		case "/my%20abs/api/me", "/a%3Fb/api/me":
			_, _ = w.Write([]byte(`{"id":"usr_1","username":"reader"}`))
		case "/my%20abs/api/items/li_other":
			_, _ = w.Write([]byte(`{"id":"li_other","mediaType":"book","media":{"metadata":{"title":"Other"}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)

	spaceBase := upstream.URL + "/my abs"
	queryCharBase := upstream.URL + "/a%3Fb"
	client, err := NewClient([]string{spaceBase, queryCharBase}, nil)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	if _, err := client.FetchMe(ctx, spaceBase, token); err != nil {
		t.Fatalf("FetchMe space base: %v", err)
	}
	if got, _ := lastReq.Load().(string); got != "/my%20abs/api/me|" {
		t.Fatalf("FetchMe space RequestURI|RawQuery = %q; want %q", got, "/my%20abs/api/me|")
	}

	if _, err := client.FetchItem(ctx, spaceBase, token, "li_other"); err != nil {
		t.Fatalf("FetchItem space base: %v", err)
	}
	if got, _ := lastReq.Load().(string); got != "/my%20abs/api/items/li_other|" {
		t.Fatalf("FetchItem space RequestURI|RawQuery = %q; want %q", got, "/my%20abs/api/items/li_other|")
	}

	if _, err := client.FetchMe(ctx, queryCharBase, token); err != nil {
		t.Fatalf("FetchMe %%3F base: %v", err)
	}
	if got, _ := lastReq.Load().(string); got != "/a%3Fb/api/me|" {
		t.Fatalf("FetchMe %%3F RequestURI|RawQuery = %q; want %q", got, "/a%3Fb/api/me|")
	}
}

func TestClientMaxBodyBytesLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const token = "abs_secret_cap_token_555"
	const upstreamSecret = "SECRET99"
	const validJSON = `{"id":"usr_ok"}`
	limit := int64(len(validJSON) + len(upstreamSecret) - 1)

	var body atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body.Load().(string)))
	}))
	t.Cleanup(upstream.Close)

	client, err := NewClient([]string{upstream.URL}, nil)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	client.maxBodyBytes = limit

	body.Store(validJSON + upstreamSecret)

	dst := MeResponse{ID: "sentinel_id"}
	err = client.getJSON(ctx, upstream.URL, "/api/me", token, &dst)
	var upErr *UpstreamError
	if !errors.As(err, &upErr) || !strings.Contains(upErr.Message, "size limit") {
		t.Fatalf("expected *UpstreamError with size limit message, got %T %v", err, err)
	}
	if dst.ID != "sentinel_id" || len(dst.MediaProgress) != 0 {
		t.Fatalf("dst mutated on oversized response: %+v", dst)
	}
	if strings.Contains(err.Error(), upstreamSecret) || strings.Contains(err.Error(), token) {
		t.Fatalf("oversized error leaked upstream body or token: %v", err)
	}

	atLimit := validJSON + strings.Repeat(" ", int(limit)-len(validJSON))
	body.Store(atLimit)
	var okResp MeResponse
	if err := client.getJSON(ctx, upstream.URL, "/api/me", token, &okResp); err != nil {
		t.Fatalf("exact-limit JSON failed: %v", err)
	}
	if okResp.ID != "usr_ok" {
		t.Fatalf("exact-limit decoded = %+v", okResp)
	}
}

func TestClientTokenControlCharsRejected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)

	client, err := NewClient([]string{upstream.URL}, nil)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	for _, tok := range []string{
		"tok\rsecret_ctrl",
		"tok\nsecret_ctrl",
		"tok\x00secret_ctrl",
		"tok\x7fsecret_ctrl",
	} {
		_, err := client.FetchMe(ctx, upstream.URL, tok)
		if !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("FetchMe(%q) err = %v; want ErrInvalidInput", tok, err)
		}
		if strings.Contains(err.Error(), "secret_ctrl") || strings.Contains(err.Error(), tok) {
			t.Fatalf("FetchMe(%q) leaked token in err: %v", tok, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 requests reaching upstream, got %d", hits.Load())
	}
}

func TestClientFetchItemRejectsIndeterminateResponses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const token = "abs_secret_item_token_999"
	const payloadLeak = "UPSTREAM_ITEM_PAYLOAD_SECRET"

	var body atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body.Load().(string)))
	}))
	t.Cleanup(upstream.Close)

	client, err := NewClient([]string{upstream.URL}, nil)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	for _, tc := range []struct {
		name string
		raw  string
	}{
		{name: "null", raw: `null`},
		{name: "empty_object", raw: `{}`},
		{name: "missing_media_type", raw: `{"id":"li_bad","media":{"metadata":{"title":"Untitled"}},"extra":"` + payloadLeak + `"}`},
		{name: "blank_media_type", raw: `{"id":"li_bad","mediaType":"   ","extra":"` + payloadLeak + `"}`},
		{name: "null_media_type", raw: `{"id":"li_bad","mediaType":null,"extra":"` + payloadLeak + `"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body.Store(tc.raw)
			item, err := client.FetchItem(ctx, upstream.URL, token, "li_bad")
			if item != nil {
				t.Fatalf("expected nil item, got %+v", item)
			}
			var upErr *UpstreamError
			if !errors.As(err, &upErr) || upErr.Message != "audiobookshelf returned invalid item response" {
				t.Fatalf("FetchItem(%s) err = %T %v; want *UpstreamError invalid item response", tc.name, err, err)
			}
			if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), payloadLeak) {
				t.Fatalf("FetchItem(%s) leaked secret: %v", tc.name, err)
			}
		})
	}

	body.Store(`{"id":"li_pod","mediaType":"podcast","media":{"metadata":{"title":"Show"}}}`)
	pod, err := client.FetchItem(ctx, upstream.URL, token, "li_pod")
	if err != nil || pod == nil || pod.MediaType != "podcast" {
		t.Fatalf("FetchItem(podcast) = %+v, %v", pod, err)
	}
}
