package audiobookshelf

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/library"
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

func TestCanonicalizeScopedIPv6BaseURL(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in   string
		want string
	}{
		{"http://[fe80::1%25eth0]:13378", "http://[fe80::1%25eth0]:13378"},
		{"HTTP://[FE80::1%25Eth0]:13378/", "http://[fe80::1%25Eth0]:13378"},
		{"https://[FE80::AB:1%25WiFi_0]/abs/", "https://[fe80::ab:1%25WiFi_0]/abs"},
		{"http://[FE80::1%25Local%20Area]:13378", "http://[fe80::1%25Local%20Area]:13378"},
		{"http://[FE80::1%25Zone%25A]:13378", "http://[fe80::1%25Zone%25A]:13378"},
		{"http://[2001:DB8::1]:8080", "http://[2001:db8::1]:8080"},
	}

	for _, tc := range cases {
		got, err := CanonicalizeBaseURL(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("CanonicalizeBaseURL(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
		again, err := CanonicalizeBaseURL(got)
		if err != nil || again != got {
			t.Fatalf("CanonicalizeBaseURL not idempotent: %q -> %q (%v)", got, again, err)
		}
		allowed, err := ParseAllowedURLs(tc.in)
		if err != nil || !reflect.DeepEqual(allowed, []string{tc.want}) {
			t.Fatalf("ParseAllowedURLs(%q) = %v, %v; want [%q]", tc.in, allowed, err, tc.want)
		}
		client, err := NewClient(allowed, nil)
		if err != nil {
			t.Fatalf("NewClient(%v) err = %v", allowed, err)
		}
		if gotAllowed := client.AllowedURLs(); !reflect.DeepEqual(gotAllowed, []string{tc.want}) {
			t.Fatalf("client.AllowedURLs() = %v; want [%q]", gotAllowed, tc.want)
		}
		if validated, err := client.ValidateBaseURL(tc.in); err != nil || validated != tc.want {
			t.Fatalf("ValidateBaseURL(%q) = %q, %v; want %q", tc.in, validated, err, tc.want)
		}
		if validated, err := client.ValidateBaseURL(got); err != nil || validated != tc.want {
			t.Fatalf("ValidateBaseURL(%q) = %q, %v; want %q", got, validated, err, tc.want)
		}
	}

	client, err := NewClient([]string{"http://[FE80::1%25Eth0]:13378"}, nil)
	if err != nil {
		t.Fatalf("NewClient mixed-case zone err = %v", err)
	}
	if _, err := client.ValidateBaseURL("http://[fe80::1%25eth0]:13378"); !errors.Is(err, ErrDisallowedURL) {
		t.Fatalf("expected zone case mismatch to be disallowed, got %v", err)
	}

	for _, raw := range []string{
		"http://[fe80::1%Eth0]:13378/secret_zone",
		"http://[fe80::1%25]:13378/secret_zone",
	} {
		_, err := CanonicalizeBaseURL(raw)
		if !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("CanonicalizeBaseURL(%q) err = %v; want ErrInvalidInput", raw, err)
		}
		if strings.Contains(err.Error(), "secret_zone") || strings.Contains(err.Error(), raw) {
			t.Fatalf("CanonicalizeBaseURL(%q) leaked input in err: %v", raw, err)
		}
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

func testFloatPtr(v float64) *float64 { return &v }

func TestClientItemSeriesParsingAndValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const token = "abs_series_token_secret"
	const leak = "UPSTREAM_SERIES_LEAK_TOKEN"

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

	validCases := []struct {
		name string
		meta string
		want []library.AudiobookSeriesInput
	}{
		{
			name: "structured_array_mixed_sequences",
			meta: `{"title":"Book","series":[
				{"name":" Alpha ","sequence":"2.50"},
				{"name":"Beta","sequence":1},
				{"name":"Zero","sequence":0},
				{"name":"Trimmed","sequence":" 3.0 "},
				{"name":"Missing","sequence":null},
				{"name":"Omitted"},
				{"name":"Blank","sequence":"   "},
				{"name":"Label","sequence":"Book 1"},
				{"name":"Prologue","sequence":"Prologue"},
				{"name":"Range","sequence":"1-3"},
				{"name":"Negative","sequence":-1},
				{"name":"NegativeStr","sequence":"-0"},
				{"name":"Sci","sequence":1e2},
				{"name":"Plus","sequence":"+1"},
				{"name":"TrailDot","sequence":"1."},
				{"name":"LeadDot","sequence":".5"},
				{"name":"Overflow","sequence":"` + strings.Repeat("9", 400) + `"}
			],"seriesName":"Ignored #9"}`,
			want: []library.AudiobookSeriesInput{
				{Name: "Alpha", Position: testFloatPtr(2.5), PositionLabel: "2.5"},
				{Name: "Beta", Position: testFloatPtr(1), PositionLabel: "1"},
				{Name: "Zero", Position: testFloatPtr(0), PositionLabel: "0"},
				{Name: "Trimmed", Position: testFloatPtr(3), PositionLabel: "3"},
				{Name: "Missing"},
				{Name: "Omitted"},
				{Name: "Blank"},
				{Name: "Label", PositionLabel: "Book 1"},
				{Name: "Prologue", PositionLabel: "Prologue"},
				{Name: "Range", PositionLabel: "1-3"},
				{Name: "Negative", PositionLabel: "-1"},
				{Name: "NegativeStr", PositionLabel: "-0"},
				{Name: "Sci", PositionLabel: "1e2"},
				{Name: "Plus", PositionLabel: "+1"},
				{Name: "TrailDot", PositionLabel: "1."},
				{Name: "LeadDot", PositionLabel: ".5"},
				{Name: "Overflow", PositionLabel: strings.Repeat("9", 400)},
			},
		},
		{
			name: "structured_single_object_numeric",
			meta: `{"title":"Book","series":{"name":"Saga","sequence":2.5}}`,
			want: []library.AudiobookSeriesInput{{Name: "Saga", Position: testFloatPtr(2.5), PositionLabel: "2.5"}},
		},
		{
			name: "structured_single_object_string",
			meta: `{"title":"Book","series":{"name":"Saga","sequence":"Book 2"}}`,
			want: []library.AudiobookSeriesInput{{Name: "Saga", PositionLabel: "Book 2"}},
		},
		{
			name: "structured_single_object_null_sequence",
			meta: `{"title":"Book","series":{"name":"Saga","sequence":null}}`,
			want: []library.AudiobookSeriesInput{{Name: "Saga"}},
		},
		{
			name: "fallback_when_series_empty_or_unnamed",
			meta: `{"title":"Book","series":[{"name":"  "},{"name":"---"},{"name":null,"sequence":"1"}],"seriesName":"The Stormlight Archive #3, The Cosmere #6.5, Standalone, , Cycle #1-3, C# Programming, Series #1 #2, Trailing #"}`,
			want: []library.AudiobookSeriesInput{
				{Name: "The Stormlight Archive", Position: testFloatPtr(3), PositionLabel: "3"},
				{Name: "The Cosmere", Position: testFloatPtr(6.5), PositionLabel: "6.5"},
				{Name: "Standalone"},
				{Name: "Cycle", PositionLabel: "1-3"},
				{Name: "C# Programming"},
				{Name: "Series #1", Position: testFloatPtr(2), PositionLabel: "2"},
				{Name: "Trailing"},
			},
		},
		{
			name: "fallback_when_series_null",
			meta: `{"title":"Book","series":null,"seriesName":"Dune #1.0"}`,
			want: []library.AudiobookSeriesInput{{Name: "Dune", Position: testFloatPtr(1), PositionLabel: "1"}},
		},
		{
			name: "no_series_data",
			meta: `{"title":"Book","series":[],"seriesName":"   "}`,
			want: nil,
		},
	}

	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			body.Store(`{"id":"li_s","mediaType":"book","media":{"metadata":` + tc.meta + `,"numAudioFiles":1}}`)
			item, err := client.FetchItem(ctx, upstream.URL, token, "li_s")
			if err != nil {
				t.Fatalf("FetchItem(%s) unexpected err: %v", tc.name, err)
			}
			got := item.Series()
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Series() = %#v\nwant: %#v", got, tc.want)
			}
		})
	}

	invalidCases := []struct {
		name string
		meta string
	}{
		{name: "series_string", meta: `{"title":"Book","series":"Dune ` + leak + `"}`},
		{name: "series_number", meta: `{"title":"Book","series":123}`},
		{name: "series_bool", meta: `{"title":"Book","series":true}`},
		{name: "series_array_null_entry", meta: `{"title":"Book","series":[null]}`},
		{name: "series_array_string_entry", meta: `{"title":"Book","series":["Dune ` + leak + `"]}`},
		{name: "series_array_number_entry", meta: `{"title":"Book","series":[42]}`},
		{name: "series_array_bool_entry", meta: `{"title":"Book","series":[false]}`},
		{name: "series_name_number", meta: `{"title":"Book","series":[{"name":123,"sequence":"1"}]}`},
		{name: "series_name_bool", meta: `{"title":"Book","series":{"name":true}}`},
		{name: "series_name_array", meta: `{"title":"Book","series":{"name":["Dune"]}}`},
		{name: "series_sequence_bool_true", meta: `{"title":"Book","series":[{"name":"Dune","sequence":true}]}`},
		{name: "series_sequence_bool_false", meta: `{"title":"Book","series":{"name":"Dune","sequence":false}}`},
		{name: "series_sequence_array", meta: `{"title":"Book","series":[{"name":"Dune","sequence":[1]}]}`},
		{name: "series_sequence_object", meta: `{"title":"Book","series":[{"name":"Dune","sequence":{"n":1}}]}`},
		{name: "series_name_field_number", meta: `{"title":"Book","seriesName":123}`},
		{name: "series_name_field_array", meta: `{"title":"Book","seriesName":["Dune ` + leak + `"]}`},
	}

	for _, tc := range invalidCases {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			body.Store(`{"id":"li_bad","mediaType":"book","media":{"metadata":` + tc.meta + `,"numAudioFiles":1}}`)
			item, err := client.FetchItem(ctx, upstream.URL, token, "li_bad")
			if item != nil {
				t.Fatalf("expected nil item for %s, got %+v", tc.name, item)
			}
			var upErr *UpstreamError
			if !errors.As(err, &upErr) {
				t.Fatalf("expected *UpstreamError for %s, got %T %v", tc.name, err, err)
			}
			if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), leak) {
				t.Fatalf("error leaked secret for %s: %v", tc.name, err)
			}
		})
	}
}
