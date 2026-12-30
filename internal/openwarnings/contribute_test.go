package openwarnings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/version"
)

func validContributionPayload() ContributionPayload {
	return ContributionPayload{
		MediaType:           "book",
		Title:               "Example Novel",
		Creators:            []ContributionCreator{{Name: "A. Author", Role: "author"}},
		ReleaseYear:         2024,
		Identifiers:         ContributionIdentifiers{ISBN13: []string{"9780143127741"}, ISBN10: []string{"0143127748"}, OpenLibraryWork: []string{"OL123W"}},
		Warnings:            []ContributionWarning{{ID: "violence.graphic", Severity: "moderate", Spoiler: true, Scope: "chapter 3", Note: "Brief fight scene"}},
		CC0Confirmed:        true,
		OriginalObservation: true,
	}
}

func seedManifestContributeURL(t *testing.T, f *fixture, rawURL string) {
	t.Helper()
	if err := f.control.RecordOpenWarningsInstalled(context.Background(), db.ControlOpenWarnings{
		ContributeURL: rawURL,
		CountsJSON:    "{}",
	}); err != nil {
		t.Fatalf("seed manifest contribute_url: %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestContributeStartupValidation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	for _, token := range []string{"secret-token", "  secret-token  "} {
		_, err := NewService(context.Background(), Config{
			StateStore: f.state, DataDir: f.dataDir, ContributeToken: token,
		})
		if err == nil || strings.Contains(err.Error(), "secret-token") {
			t.Fatalf("ContributeToken without ContributeURL err = %v", err)
		}
		_, err = NewService(context.Background(), Config{
			StateStore: f.state, DataDir: f.dataDir, ContributeURL: "   ", ContributeToken: token,
		})
		if err == nil || strings.Contains(err.Error(), "secret-token") {
			t.Fatalf("ContributeToken with blank ContributeURL err = %v", err)
		}
	}

	badURLs := []string{
		"http://169.254.169.254/latest",
		"http://[fe80::1]/intake",
		"http://0.0.0.0/intake",
		"http://224.0.0.1/intake",
		"ftp://intake.example.org/",
		"https://intake.example.org/?key=hiddenval",
		"https://intake.example.org/?",
		"https://intake.example.org/#fragval",
		"https://intake.example.org/#",
		"https://user:passsecret@intake.example.org/",
		"https://exa mple.org/%zz",
	}
	for _, raw := range badURLs {
		_, err := NewService(context.Background(), Config{
			StateStore: f.state, DataDir: f.dataDir, ContributeURL: raw,
		})
		if err == nil {
			t.Errorf("NewService accepted invalid ContributeURL %q", raw)
			continue
		}
		if strings.Contains(err.Error(), "hiddenval") || strings.Contains(err.Error(), "fragval") || strings.Contains(err.Error(), "passsecret") {
			t.Errorf("NewService leaked sensitive URL part for %q: %v", raw, err)
		}
	}
}

func TestContributeEndpointPrecedenceAndTokenPinning(t *testing.T) {
	t.Parallel()
	const token = "ow-secret-bearer-token"

	t.Run("operator override wins and sends Bearer token", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		seedManifestContributeURL(t, f, "https://manifest.example.org/intake/")

		var gotPath, gotAuth, gotClient, gotUA string
		var gotRawBody []byte
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			gotUA = r.Header.Get("User-Agent")
			gotRawBody, _ = io.ReadAll(r.Body)
			var body ContributionPayload
			if err := json.Unmarshal(gotRawBody, &body); err != nil {
				t.Errorf("decode body: %v", err)
			}
			gotClient = body.Client
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(ContributionResult{
				Status:   "pr_opened",
				PRNumber: 42,
				PRURL:    "https://github.com/jduncan-rva/openwarnings/pull/42",
				WorkID:   "w_abc",
				FilePath: "contributions/books/example.yaml",
			})
		}))
		t.Cleanup(srv.Close)

		s := f.service(t, Config{
			ContributeURL:   srv.URL + "/api/",
			ContributeToken: "  " + token + "  ",
		})
		endpoint, custom, err := s.ContributionEndpoint(context.Background())
		if err != nil || !custom || endpoint != srv.URL+"/api" {
			t.Fatalf("endpoint=(%q,%v,%v), want (%q,true,nil)", endpoint, custom, err, srv.URL+"/api")
		}
		if avail, err := s.ContributionAvailable(context.Background()); err != nil || !avail {
			t.Fatalf("ContributionAvailable=(%v,%v), want (true,nil)", avail, err)
		}
		st := status(t, s)
		if !st.CustomContributeURL || st.ContributeURL != srv.URL+"/api" {
			t.Fatalf("status = %+v", st)
		}
		if strings.Contains(st.ContributeURL, token) || strings.Contains(endpoint, token) {
			t.Fatal("token leaked into status or endpoint")
		}

		payload := validContributionPayload()
		payload.Identifiers = ContributionIdentifiers{
			ISBN13:          []string{" 9780143127741 ", "9780143127741", "", "9780441172719"},
			ISBN10:          []string{"0143127748", "0143127748"},
			OpenLibraryWork: []string{" /works/OL123W ", "OL123W"},
		}
		res, err := s.SubmitContribution(context.Background(), payload)
		if err != nil {
			t.Fatalf("SubmitContribution: %v", err)
		}
		if gotPath != "/api/v1/contributions" {
			t.Fatalf("path = %q, want /api/v1/contributions", gotPath)
		}
		if gotAuth != "Bearer "+token {
			t.Fatalf("Authorization = %q, want Bearer token", gotAuth)
		}
		wantClient := "onshelf/" + version.Version
		if gotClient != wantClient || gotUA != wantClient {
			t.Fatalf("client=%q ua=%q, want %q", gotClient, gotUA, wantClient)
		}
		if res.PRNumber != 42 || res.PRURL != "https://github.com/jduncan-rva/openwarnings/pull/42" {
			t.Fatalf("result = %+v", res)
		}
		var raw map[string]any
		if err := json.Unmarshal(gotRawBody, &raw); err != nil {
			t.Fatalf("unmarshal raw outgoing body: %v", err)
		}
		ids, ok := raw["identifiers"].(map[string]any)
		if !ok {
			t.Fatalf("outgoing identifiers missing or not object: %s", gotRawBody)
		}
		wantIDs := map[string]any{
			"isbn13":           []any{"9780143127741", "9780441172719"},
			"isbn10":           []any{"0143127748"},
			"openlibrary_work": []any{"OL123W"},
		}
		if !reflect.DeepEqual(ids, wantIDs) {
			t.Fatalf("outgoing identifiers = %#v, want %#v", ids, wantIDs)
		}
	})

	t.Run("manifest URL sends no Authorization header", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		seedManifestContributeURL(t, f, "https://intake.example.org/")

		var gotURL, gotAuth string
		var gotRawBody []byte
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotURL = r.URL.String()
			gotAuth = r.Header.Get("Authorization")
			gotRawBody, _ = io.ReadAll(r.Body)
			body := `{"status":"issue_opened","issue_number":9,"issue_url":"https://github.com/jduncan-rva/openwarnings/issues/9","work_id":"w_unmapped"}`
			return &http.Response{
				StatusCode: http.StatusCreated,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		})
		s := f.service(t, Config{HTTPClient: &http.Client{Transport: rt}})

		endpoint, custom, err := s.ContributionEndpoint(context.Background())
		if err != nil || custom || endpoint != "https://intake.example.org" {
			t.Fatalf("endpoint=(%q,%v,%v), want (https://intake.example.org,false,nil)", endpoint, custom, err)
		}
		if avail, err := s.ContributionAvailable(context.Background()); err != nil || !avail {
			t.Fatalf("ContributionAvailable=(%v,%v), want (true,nil)", avail, err)
		}
		st := status(t, s)
		if st.CustomContributeURL || st.ContributeURL != "https://intake.example.org" {
			t.Fatalf("status = %+v", st)
		}

		payload := validContributionPayload()
		payload.Identifiers = ContributionIdentifiers{ISBN13: []string{" ", ""}, ISBN10: []string{}}
		payload.Warnings = nil
		payload.UnmappedLabels = []string{"time loop anxiety"}
		res, err := s.SubmitContribution(context.Background(), payload)
		if err != nil {
			t.Fatalf("SubmitContribution: %v", err)
		}
		if gotURL != "https://intake.example.org/v1/contributions" {
			t.Fatalf("url = %q", gotURL)
		}
		if gotAuth != "" {
			t.Fatalf("manifest contribute_url unexpectedly received Authorization: %q", gotAuth)
		}
		if strings.Contains(string(gotRawBody), `"identifiers"`) {
			t.Fatalf("expected empty identifiers to be omitted from outgoing body: %s", gotRawBody)
		}
		if res.IssueNumber != 9 || res.IssueURL != "https://github.com/jduncan-rva/openwarnings/issues/9" {
			t.Fatalf("result = %+v", res)
		}
	})
}

func TestContributeDisabledAndUnconfiguredRefuseOutbound(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)

	f := newFixture(t)
	disabled := f.service(t, Config{ContributeURL: srv.URL, Disabled: true})
	if avail, err := disabled.ContributionAvailable(context.Background()); err != nil || avail {
		t.Fatalf("disabled ContributionAvailable = (%v,%v), want (false,nil)", avail, err)
	}
	if _, err := disabled.SubmitContribution(context.Background(), validContributionPayload()); !errors.Is(err, ErrEnrichmentDisabled) {
		t.Fatalf("disabled err = %v, want ErrEnrichmentDisabled", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("disabled service made %d outbound requests", hits.Load())
	}

	unconfigured := f.service(t, Config{})
	if avail, err := unconfigured.ContributionAvailable(context.Background()); err != nil || avail {
		t.Fatalf("unconfigured ContributionAvailable = (%v,%v), want (false,nil)", avail, err)
	}
	if endpoint, custom, err := unconfigured.ContributionEndpoint(context.Background()); err != nil || custom || endpoint != "" {
		t.Fatalf("unconfigured endpoint = (%q,%v,%v)", endpoint, custom, err)
	}
	if _, err := unconfigured.SubmitContribution(context.Background(), validContributionPayload()); !errors.Is(err, ErrContributeNotConfigured) {
		t.Fatalf("unconfigured err = %v, want ErrContributeNotConfigured", err)
	}

	// Unexpected store error propagates loudly.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if avail, err := unconfigured.ContributionAvailable(canceled); err == nil || avail {
		t.Fatalf("canceled ContributionAvailable = (%v,%v), want (false,err)", avail, err)
	}
}

func TestManifestContributeURLContract(t *testing.T) {
	t.Parallel()
	badURLs := []struct {
		name   string
		raw    string
		secret string
	}{
		{"query", "https://intake.example.org/?key=hiddenval", "hiddenval"},
		{"bare query", "https://intake.example.org/?", ""},
		{"fragment", "https://intake.example.org/#fragval", "fragval"},
		{"bare hash", "https://intake.example.org/#", ""},
	}
	for _, tc := range badURLs {
		t.Run("manifest/"+tc.name, func(t *testing.T) {
			t.Parallel()
			rel := newRelease(t, "1.0.0")
			rel.manifest.ContributeURL = tc.raw
			raw, err := json.Marshal(rel.manifest)
			if err != nil {
				t.Fatalf("marshal manifest: %v", err)
			}
			if _, err := parseManifest(raw); err == nil {
				t.Fatalf("parseManifest accepted contribute_url %q", tc.raw)
			} else if tc.secret != "" && strings.Contains(err.Error(), tc.secret) {
				t.Fatalf("parseManifest leaked %q in %v", tc.secret, err)
			}
		})
	}

	for _, tc := range badURLs {
		t.Run("persisted/"+tc.name, func(t *testing.T) {
			t.Parallel()
			var hits atomic.Int32
			rt := roundTripFunc(func(*http.Request) (*http.Response, error) {
				hits.Add(1)
				return nil, errors.New("unexpected outbound request")
			})
			f := newFixture(t)
			seedManifestContributeURL(t, f, tc.raw)
			s := f.service(t, Config{HTTPClient: &http.Client{Transport: rt}})
			if _, _, err := s.ContributionEndpoint(context.Background()); !errors.Is(err, ErrContributeNotConfigured) {
				t.Fatalf("ContributionEndpoint(%q) err = %v, want ErrContributeNotConfigured", tc.raw, err)
			}
			if avail, err := s.ContributionAvailable(context.Background()); err != nil || avail {
				t.Fatalf("ContributionAvailable(%q) = (%v,%v), want (false,nil)", tc.raw, avail, err)
			}
			if _, err := s.SubmitContribution(context.Background(), validContributionPayload()); !errors.Is(err, ErrContributeNotConfigured) {
				t.Fatalf("SubmitContribution(%q) err = %v, want ErrContributeNotConfigured", tc.raw, err)
			}
			disabled := f.service(t, Config{Disabled: true, HTTPClient: &http.Client{Transport: rt}})
			if _, _, err := disabled.ContributionEndpoint(context.Background()); !errors.Is(err, ErrContributeNotConfigured) {
				t.Fatalf("disabled ContributionEndpoint(%q) err = %v, want ErrContributeNotConfigured", tc.raw, err)
			}
			if avail, err := disabled.ContributionAvailable(context.Background()); err != nil || avail {
				t.Fatalf("disabled ContributionAvailable(%q) = (%v,%v), want (false,nil)", tc.raw, avail, err)
			}
			if _, err := disabled.SubmitContribution(context.Background(), validContributionPayload()); !errors.Is(err, ErrEnrichmentDisabled) {
				t.Fatalf("disabled SubmitContribution(%q) err = %v, want ErrEnrichmentDisabled", tc.raw, err)
			}
			if hits.Load() != 0 {
				t.Fatalf("invalid persisted contribute_url %q made %d outbound requests", tc.raw, hits.Load())
			}
		})
	}
}

func TestContributePayloadValidation(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":"pr_opened","pr_url":"https://github.com/jduncan-rva/openwarnings/pull/1"}`))
	}))
	t.Cleanup(srv.Close)

	f := newFixture(t)
	s := f.service(t, Config{ContributeURL: srv.URL})

	cases := map[string]func(*ContributionPayload){
		"wrong media_type":             func(p *ContributionPayload) { p.MediaType = "movie" },
		"blank title":                  func(p *ContributionPayload) { p.Title = "   " },
		"missing cc0_confirmed":        func(p *ContributionPayload) { p.CC0Confirmed = false },
		"missing original_observation": func(p *ContributionPayload) { p.OriginalObservation = false },
		"no warnings or unmapped":      func(p *ContributionPayload) { p.Warnings = nil; p.UnmappedLabels = nil },
		"blank warning id":             func(p *ContributionPayload) { p.Warnings[0].ID = " " },
		"bad severity":                 func(p *ContributionPayload) { p.Warnings[0].Severity = "extreme" },
		"blank unmapped label":         func(p *ContributionPayload) { p.Warnings = nil; p.UnmappedLabels = []string{" "} },
		"note > 240 ascii bytes":       func(p *ContributionPayload) { p.Warnings[0].Note = strings.Repeat("a", 241) },
		"note > 240 utf8 bytes":        func(p *ContributionPayload) { p.Warnings[0].Note = strings.Repeat("é", 121) }, // 242 bytes, 121 runes
		"note invalid utf8":            func(p *ContributionPayload) { p.Warnings[0].Note = string([]byte{0xff, 0xfe}) },
		"scope > 64 ascii units":       func(p *ContributionPayload) { p.Warnings[0].Scope = strings.Repeat("s", 65) },
		"scope > 64 utf16 units emoji": func(p *ContributionPayload) { p.Warnings[0].Scope = strings.Repeat("📖", 33) }, // 33 runes, 66 UTF-16 units
		"scope invalid utf8":           func(p *ContributionPayload) { p.Warnings[0].Scope = string([]byte{0xff, 0xfe}) },
	}
	for name, mutate := range cases {
		p := validContributionPayload()
		mutate(&p)
		_, err := s.SubmitContribution(context.Background(), p)
		var ce *ContributeError
		if !errors.As(err, &ce) || ce.Kind != ContributeErrValidation {
			t.Errorf("%s: err = %v, want ContributeErrValidation", name, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("validation failures made %d outbound requests", hits.Load())
	}

	// Exactly 240 UTF-8 bytes (120 two-byte runes) note and 64 UTF-16 code unit scopes
	// (including multi-byte BMP and surrogate-pair emoji) must be accepted.
	for name, scope := range map[string]string{
		"64 ascii":        strings.Repeat("s", 64),
		"64 bmp 2-byte":   strings.Repeat("é", 64), // 128 UTF-8 bytes, 64 UTF-16 units
		"32 emoji 4-byte": strings.Repeat("📖", 32), // 128 UTF-8 bytes, 64 UTF-16 units
	} {
		ok := validContributionPayload()
		ok.Warnings[0].Note = strings.Repeat("é", 120)
		ok.Warnings[0].Scope = scope
		if _, err := s.SubmitContribution(context.Background(), ok); err != nil {
			t.Fatalf("%s scope rejected: %v", name, err)
		}
	}
}

func TestContributeNoRedirectAndErrorMapping(t *testing.T) {
	t.Parallel()
	const token = "super-secret-intake-token"

	t.Run("redirect refused without following or forwarding token", func(t *testing.T) {
		t.Parallel()
		var targetHits atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			targetHits.Add(1)
			w.WriteHeader(http.StatusCreated)
		}))
		t.Cleanup(target.Close)

		redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/v1/contributions", http.StatusTemporaryRedirect)
		}))
		t.Cleanup(redir.Close)

		f := newFixture(t)
		s := f.service(t, Config{ContributeURL: redir.URL, ContributeToken: token})
		_, err := s.SubmitContribution(context.Background(), validContributionPayload())
		var ce *ContributeError
		if !errors.As(err, &ce) || ce.Kind != ContributeErrUpstream || ce.StatusCode != http.StatusTemporaryRedirect {
			t.Fatalf("redirect err = %v", err)
		}
		if targetHits.Load() != 0 {
			t.Fatalf("redirect target received %d hits", targetHits.Load())
		}
		if strings.Contains(err.Error(), token) {
			t.Fatal("token leaked on redirect error")
		}
	})

	t.Run("status codes and redaction", func(t *testing.T) {
		t.Parallel()
		httpDate := time.Now().Add(45 * time.Second).UTC().Format(http.TimeFormat)
		cases := []struct {
			name       string
			status     int
			retryAfter string
			body       string
			wantKind   ContributeErrorKind
			wantRetry  int
			minRetry   int
		}{
			{"400 validation", http.StatusBadRequest, "", `{"error":"invalid scope ` + token + `"}`, ContributeErrValidation, 0, 0},
			{"401 auth", http.StatusUnauthorized, "", `bad token ` + token, ContributeErrAuth, 0, 0},
			{"403 forbidden", http.StatusForbidden, "", `forbidden ` + token, ContributeErrAuth, 0, 0},
			{"413 too large", http.StatusRequestEntityTooLarge, "", `too big ` + token, ContributeErrValidation, 0, 0},
			{"415 media type", http.StatusUnsupportedMediaType, "", `wrong type ` + token, ContributeErrValidation, 0, 0},
			{"429 retry seconds", http.StatusTooManyRequests, "30", `slow down ` + token, ContributeErrRateLimited, 30, 0},
			{"429 retry http date", http.StatusTooManyRequests, httpDate, `slow down`, ContributeErrRateLimited, 0, 1},
			{"502 bad gateway", http.StatusBadGateway, "", `upstream trace ` + token, ContributeErrUpstream, 0, 0},
			{"503 unavailable", http.StatusServiceUnavailable, "", `queue full ` + token, ContributeErrUnavailable, 0, 0},
			{"201 bad pr_url http", http.StatusCreated, "", `{"status":"pr_opened","pr_url":"http://github.com/jduncan-rva/openwarnings/pull/1"}`, ContributeErrUpstream, 0, 0},
			{"201 bad issue_url js", http.StatusCreated, "", `{"status":"issue_opened","issue_url":"javascript:alert(1)"}`, ContributeErrUpstream, 0, 0},
			{"201 bad pr_url userinfo", http.StatusCreated, "", `{"status":"pr_opened","pr_url":"https://u:p@github.com/x"}`, ContributeErrUpstream, 0, 0},
			{"201 invalid json", http.StatusCreated, "", `{not json ` + token, ContributeErrUpstream, 0, 0},
			{"201 null body", http.StatusCreated, "", `null`, ContributeErrUpstream, 0, 0},
			{"201 empty object", http.StatusCreated, "", `{}`, ContributeErrUpstream, 0, 0},
			{"201 blank status", http.StatusCreated, "", `{"status":"  "}`, ContributeErrUpstream, 0, 0},
			{"201 oversize body", http.StatusCreated, "", strings.Repeat("x", maxContributionResponseBytes+10), ContributeErrUpstream, 0, 0},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if tc.retryAfter != "" {
						w.Header().Set("Retry-After", tc.retryAfter)
					}
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}))
				t.Cleanup(srv.Close)

				f := newFixture(t)
				s := f.service(t, Config{ContributeURL: srv.URL, ContributeToken: token})
				_, err := s.SubmitContribution(context.Background(), validContributionPayload())
				var ce *ContributeError
				if !errors.As(err, &ce) {
					t.Fatalf("err = %v, want *ContributeError", err)
				}
				if ce.Kind != tc.wantKind || ce.StatusCode != tc.status {
					t.Fatalf("got (%s,%d), want (%s,%d): %s", ce.Kind, ce.StatusCode, tc.wantKind, tc.status, ce.Message)
				}
				if tc.wantRetry > 0 && ce.RetryAfterSeconds != tc.wantRetry {
					t.Fatalf("RetryAfterSeconds = %d, want %d", ce.RetryAfterSeconds, tc.wantRetry)
				}
				if tc.minRetry > 0 && ce.RetryAfterSeconds < tc.minRetry {
					t.Fatalf("RetryAfterSeconds = %d, want >= %d", ce.RetryAfterSeconds, tc.minRetry)
				}
				if strings.Contains(ce.Message, token) || strings.Contains(ce.Message, "upstream trace") || strings.Contains(ce.Message, "queue full") {
					t.Fatalf("error message leaked sensitive/raw body: %q", ce.Message)
				}
			})
		}
	})

	t.Run("network error redacted", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		rt := roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("dial failed using " + token)
		})
		s := f.service(t, Config{
			ContributeURL:   "https://intake.example.org",
			ContributeToken: token,
			HTTPClient:      &http.Client{Transport: rt},
		})
		_, err := s.SubmitContribution(context.Background(), validContributionPayload())
		var ce *ContributeError
		if !errors.As(err, &ce) || ce.Kind != ContributeErrUpstream {
			t.Fatalf("err = %v, want ContributeErrUpstream", err)
		}
		if strings.Contains(ce.Message, token) {
			t.Fatalf("network error leaked token: %q", ce.Message)
		}
	})

	t.Run("guarded transport blocks loopback for public manifest URL and link-local for custom URL", func(t *testing.T) {
		t.Parallel()
		pub := newContributeHTTPClient(false, nil)
		if _, err := pub.Get("https://127.0.0.1:1/v1/contributions"); err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Fatalf("public contribute client allowed loopback: %v", err)
		}
		custom := newContributeHTTPClient(true, nil)
		if _, err := custom.Get("http://169.254.169.254/v1/contributions"); err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Fatalf("custom contribute client allowed link-local: %v", err)
		}
	})
}

func TestContributeBadRequestDetailsAndLogging(t *testing.T) {
	// Not parallel: swaps global standard log output.
	const token = "super-secret-400-token"
	origOut := log.Writer()
	var logBuf bytes.Buffer
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(origOut) })

	cases := []struct {
		name        string
		contentType string
		body        string
		wantExact   string
		wantContain []string
		wantAbsent  []string
		wantLog     []string
		maxDetail   int
	}{
		{
			name:        "json error redacted",
			contentType: "application/json",
			body:        `{"error":"identifiers.isbn13 must be an array (tok ` + token + `)"}`,
			wantContain: []string{contributionBadRequestMessage + ": ", "identifiers.isbn13 must be an array", "[redacted]"},
			wantAbsent:  []string{token},
			wantLog:     []string{"HTTP 400", "identifiers.isbn13", "[redacted]"},
		},
		{
			name:        "json message and errors array deduplicated",
			contentType: "application/json",
			body:        `{"error":"bad payload","message":"bad payload","errors":["scope too long",{"message":"missing title"},"scope too long"]}`,
			wantExact:   contributionBadRequestMessage + ": bad payload; scope too long; missing title",
			wantLog:     []string{"HTTP 400", "scope too long", "missing title"},
		},
		{
			name:        "json control characters stripped",
			contentType: "application/json",
			body:        `{"error":"line1\r\nforged\u0000\u001b[31m"}`,
			wantExact:   contributionBadRequestMessage + ": line1 forged[31m",
			wantAbsent:  []string{"\r", "\n", "\x00", "\x1b"},
			wantLog:     []string{"HTTP 400", "line1"},
		},
		{
			name:        "json error capped near 200 chars",
			contentType: "application/json",
			body:        `{"error":"` + strings.Repeat("x", 320) + `"}`,
			wantContain: []string{contributionBadRequestMessage + ": ", "..."},
			maxDetail:   maxBadRequestDetailRunes,
			wantLog:     []string{"HTTP 400"},
		},
		{
			name:        "html proxy body emits static message only",
			contentType: "text/html",
			body:        "<html><body><h1>400 Bad Request</h1><p>proxy detail " + token + "</p></body></html>",
			wantExact:   contributionBadRequestMessage,
			wantAbsent:  []string{"<html", "proxy detail", token},
			wantLog:     []string{"HTTP 400", "proxy detail", "[redacted]"},
		},
		{
			name:        "plain text body emits static message only",
			contentType: "text/plain",
			body:        "Bad Request\r\nforged\x00 from upstream " + token,
			wantExact:   contributionBadRequestMessage,
			wantAbsent:  []string{"from upstream", token},
			wantLog:     []string{"HTTP 400", "Bad Request forged from upstream", "[redacted]"},
		},
		{
			name:        "oversized body yields validation static message and truncated log",
			contentType: "application/json",
			body:        `{"error":"` + token + strings.Repeat("z", maxContributionResponseBytes+100) + `"}`,
			wantExact:   contributionBadRequestMessage,
			wantAbsent:  []string{token, "zzz"},
			wantLog:     []string{"HTTP 400", "truncated", "[redacted]"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logBuf.Reset()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(srv.Close)

			f := newFixture(t)
			s := f.service(t, Config{ContributeURL: srv.URL, ContributeToken: token})
			_, err := s.SubmitContribution(context.Background(), validContributionPayload())
			var ce *ContributeError
			if !errors.As(err, &ce) || ce.Kind != ContributeErrValidation || ce.StatusCode != http.StatusBadRequest {
				t.Fatalf("err = %v, want ContributeErrValidation (400)", err)
			}
			if tc.wantExact != "" && ce.Message != tc.wantExact {
				t.Fatalf("message = %q, want %q", ce.Message, tc.wantExact)
			}
			for _, sub := range tc.wantContain {
				if !strings.Contains(ce.Message, sub) {
					t.Errorf("message %q missing %q", ce.Message, sub)
				}
			}
			for _, sub := range tc.wantAbsent {
				if strings.Contains(ce.Message, sub) {
					t.Errorf("message %q must not contain %q", ce.Message, sub)
				}
			}
			if tc.maxDetail > 0 {
				detail := strings.TrimPrefix(ce.Message, contributionBadRequestMessage+": ")
				if n := utf8.RuneCountInString(detail); n > tc.maxDetail {
					t.Errorf("detail rune count = %d, want <= %d (%q)", n, tc.maxDetail, detail)
				}
			}
			logged := logBuf.String()
			if strings.Contains(logged, token) {
				t.Errorf("log leaked token: %q", logged)
			}
			if strings.ContainsAny(strings.TrimRight(logged, "\n"), "\r\n\x00\x1b") {
				t.Errorf("log contained unstripped control chars: %q", logged)
			}
			for _, sub := range tc.wantLog {
				if !strings.Contains(logged, sub) {
					t.Errorf("log %q missing %q", logged, sub)
				}
			}
		})
	}
}

type countingStateStore struct {
	StateStore
	loads atomic.Int32
}

func (c *countingStateStore) Load(ctx context.Context) (State, error) {
	c.loads.Add(1)
	return c.StateStore.Load(ctx)
}

func TestContributeIntakeStateLoadCountAndCorruptCounts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		manifestURL   string
		contributeURL string
		disabled      bool
		wantEndpoint  string
		wantCustom    bool
		wantDisabled  bool
		wantLoads     int32
		wantErr       error
	}{
		{
			name:         "manifest url loads once and ignores corrupt counts",
			manifestURL:  "https://intake.example.org/",
			wantEndpoint: "https://intake.example.org",
			wantLoads:    1,
		},
		{
			name:          "operator override performs zero loads",
			manifestURL:   "https://intake.example.org/",
			contributeURL: "https://override.example.org/",
			wantEndpoint:  "https://override.example.org",
			wantCustom:    true,
			wantLoads:     0,
		},
		{
			name:         "disabled manifest url reports disabled and loads once",
			manifestURL:  "https://intake.example.org/",
			disabled:     true,
			wantEndpoint: "https://intake.example.org",
			wantDisabled: true,
			wantLoads:    1,
		},
		{
			name:        "invalid manifest url loads once and returns ErrContributeNotConfigured",
			manifestURL: "https://intake.example.org/?key=secret",
			wantLoads:   1,
			wantErr:     ErrContributeNotConfigured,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			if err := f.control.RecordOpenWarningsInstalled(context.Background(), db.ControlOpenWarnings{
				ContributeURL: tc.manifestURL,
				CountsJSON:    "{not-json",
			}); err != nil {
				t.Fatalf("seed corrupt state: %v", err)
			}
			counting := &countingStateStore{StateStore: f.state}
			s, err := NewService(context.Background(), Config{
				StateStore:    counting,
				DataDir:       f.dataDir,
				ContributeURL: tc.contributeURL,
				Disabled:      tc.disabled,
			})
			if err != nil {
				t.Fatalf("NewService: %v", err)
			}
			t.Cleanup(func() { _ = s.Close() })

			// Confirm Status rejects the corrupt counts while intake lookup succeeds.
			if _, err := s.Status(context.Background()); err == nil {
				t.Fatal("expected Status to fail on corrupt counts")
			}

			counting.loads.Store(0)
			if got := s.EnrichmentDisabled(); got != tc.wantDisabled {
				t.Fatalf("EnrichmentDisabled = %v, want %v", got, tc.wantDisabled)
			}
			endpoint, custom, err := s.ContributionEndpoint(context.Background())
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("ContributionEndpoint err = %v, want %v", err, tc.wantErr)
			}
			if endpoint != tc.wantEndpoint || custom != tc.wantCustom {
				t.Fatalf("ContributionEndpoint = (%q, %v), want (%q, %v)", endpoint, custom, tc.wantEndpoint, tc.wantCustom)
			}
			if loads := counting.loads.Load(); loads != tc.wantLoads {
				t.Fatalf("StateStore.Load calls = %d, want %d", loads, tc.wantLoads)
			}
		})
	}
}
