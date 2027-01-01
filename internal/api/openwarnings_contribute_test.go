package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
	"github.com/jduncan-rva/onshelf/internal/openwarnings"
	"github.com/jduncan-rva/onshelf/internal/tenant"
)

type mockIntakeRequest struct {
	method  string
	path    string
	auth    string
	rawBody []byte
	body    openwarnings.ContributionPayload
}

type mockIntake struct {
	mu          sync.Mutex
	reqs        []mockIntakeRequest
	status      int
	contentType string
	headers     map[string]string
	resp        []byte
}

func (m *mockIntake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rawBody, _ := io.ReadAll(r.Body)
	var payload openwarnings.ContributionPayload
	_ = json.Unmarshal(rawBody, &payload)
	m.mu.Lock()
	m.reqs = append(m.reqs, mockIntakeRequest{
		method:  r.Method,
		path:    r.URL.Path,
		auth:    r.Header.Get("Authorization"),
		rawBody: rawBody,
		body:    payload,
	})
	status := m.status
	if status == 0 {
		status = http.StatusCreated
	}
	ct := m.contentType
	if ct == "" {
		ct = "application/json"
	}
	headers := m.headers
	resp := m.resp
	m.mu.Unlock()
	for k, v := range headers {
		w.Header().Set(k, v)
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(status)
	_, _ = w.Write(resp)
}

func (m *mockIntake) setResponse(status int, headers map[string]string, body any) {
	var raw []byte
	ct := "application/json"
	if s, ok := body.(string); ok {
		raw = []byte(s)
		ct = "text/html"
	} else {
		raw, _ = json.Marshal(body)
	}
	m.mu.Lock()
	m.status = status
	m.contentType = ct
	m.headers = headers
	m.resp = raw
	m.mu.Unlock()
}

func (m *mockIntake) requests() []mockIntakeRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]mockIntakeRequest, len(m.reqs))
	copy(cp, m.reqs)
	return cp
}

type countingOWStateStore struct {
	openwarnings.StateStore
	loads atomic.Int32
}

func (c *countingOWStateStore) Load(ctx context.Context) (openwarnings.State, error) {
	c.loads.Add(1)
	return c.StateStore.Load(ctx)
}

type owContributeFixture struct {
	t         *testing.T
	url       string
	conn      *sql.DB
	lib       *library.Store
	svc       *openwarnings.Service
	owState   *countingOWStateStore
	intake    *mockIntake
	intakeURL string
	adminID   string
	adminKey  string
	memberKey string
	oidcRead  string
	oidcWrite string
	workID    string
}

type owContributeOpts struct {
	withService     bool
	disabled        bool
	manifestURL     string
	countsJSON      string
	contributeURL   string
	contributeToken string
}

func newOWContributeFixture(t *testing.T, opts owContributeOpts) *owContributeFixture {
	t.Helper()
	intake := &mockIntake{}
	intake.setResponse(http.StatusCreated, nil, openwarnings.ContributionResult{
		Status:   "pr_opened",
		PRNumber: 42,
		PRURL:    "https://github.com/jduncan-rva/openwarnings/pull/42",
		WorkID:   "ow-book-1",
		FilePath: "data/books/dune.yaml",
	})
	intakeSrv := httptest.NewServer(intake)
	t.Cleanup(intakeSrv.Close)

	idp := newBearerIdP(t)
	provider, err := auth.NewSSOProvider(auth.SSOConfig{
		ClientID: mockClientID, ClientSecret: mockClientSecret, RedirectURL: mockRedirectURL,
		IssuerURL: idp.srv.URL, ResourceURI: bearerResourceURI, Transport: idp.srv.Client().Transport,
	})
	if err != nil {
		t.Fatalf("new sso provider: %v", err)
	}
	rf := newRouterFixture(t, provider)
	rf.router.cfg.Resolver = metadata.NewResolver(metadata.Config{Disabled: opts.disabled})

	rawOWState, err := openwarnings.NewControlStateStore(rf.control)
	if err != nil {
		t.Fatalf("new openwarnings state store: %v", err)
	}
	owState := &countingOWStateStore{StateStore: rawOWState}
	if opts.manifestURL != "" || opts.countsJSON != "" {
		counts := opts.countsJSON
		if counts == "" {
			counts = "{}"
		}
		if err := rf.control.RecordOpenWarningsInstalled(t.Context(), db.ControlOpenWarnings{
			ContributeURL: opts.manifestURL,
			CountsJSON:    counts,
		}); err != nil {
			t.Fatalf("seed manifest contribute_url: %v", err)
		}
	}

	var svc *openwarnings.Service
	if opts.withService {
		cURL := opts.contributeURL
		if cURL == "INTAKE" {
			cURL = intakeSrv.URL
		}
		svc, err = openwarnings.NewService(t.Context(), openwarnings.Config{
			StateStore:      owState,
			DataDir:         rf.dataDir,
			ContributeURL:   cURL,
			ContributeToken: opts.contributeToken,
			Disabled:        opts.disabled,
			HTTPClient:      intakeSrv.Client(),
		})
		if err != nil {
			t.Fatalf("new openwarnings service: %v", err)
		}
		t.Cleanup(func() { _ = svc.Close() })
	}
	admin := rf.signIn("/api/v1/auth/setup", "alex@example.test", "password123", "Alex Reader")
	adminUser := rf.me(admin)
	rf.want(http.StatusCreated, "POST", "/api/v1/users", admin, map[string]string{
		"email": "sam@example.test", "display_name": "Sam", "password": "password123", "role": "member",
	})
	member := rf.signIn("/api/v1/auth/login", "sam@example.test", "password123", "")
	rf.linkSSO(adminUser.FamilyID, adminUser, idp.srv.URL, "alex-sub")

	conn := rf.familyDB(admin.cookie)
	libStore := library.NewStore(conn, filepath.Join(rf.dataDir, "covers"))
	if svc != nil {
		libStore.SetTaxonomyProvider(svc.Taxonomy)
		libStore.SetOpenWarningsContributionAvailable(svc.ContributionAvailable)
		rf.router.cfg.OpenWarnings = svc
	}
	// Share libStore with dispatched requests so tests can swap OpenWarnings lookups directly.
	rf.router.cfg.Family = func(_ context.Context, _ string, _ *tenant.Lease) (Config, error) {
		return Config{Library: libStore}, nil
	}
	work, err := libStore.CreateWork(t.Context(), adminUser.ID, library.CreateWorkInput{
		Title:              "Dune",
		Authors:            []string{"Frank Herbert"},
		ISBN:               "9780441172719",
		OpenLibraryWorkKey: "/works/OL893415W",
	})
	if err != nil {
		t.Fatalf("create work: %v", err)
	}
	if _, err := conn.Exec(`
		UPDATE user_books SET status = 'read', rating = 4.5, reflection = 'SUPER-SECRET-REFLECTION'
		WHERE user_id = ? AND work_id = ?
	`, adminUser.ID, work.ID); err != nil {
		t.Fatalf("seed user_book: %v", err)
	}

	return &owContributeFixture{
		t:         t,
		url:       rf.url,
		conn:      conn,
		lib:       libStore,
		svc:       svc,
		owState:   owState,
		intake:    intake,
		intakeURL: intakeSrv.URL,
		adminID:   adminUser.ID,
		adminKey:  rf.apiKey(admin),
		memberKey: rf.apiKey(member),
		oidcRead:  idp.mint(t, "alex-sub", "openid onshelf:read", nil),
		oidcWrite: idp.mint(t, "alex-sub", "openid onshelf:read onshelf:write", nil),
		workID:    work.ID,
	}
}

func (f *owContributeFixture) seedRawCW(workID, owID, label, domain, severity, note, source string) string {
	f.t.Helper()
	id := db.NewID()
	norm := strings.ToLower(strings.Join(strings.Fields(label), " "))
	if _, err := f.conn.Exec(`
		INSERT INTO work_content_warnings (id, work_id, openwarnings_id, label, normalized_label, domain, severity, note, source, source_url, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '', 1, 1)
	`, id, workID, owID, label, norm, domain, severity, note, source); err != nil {
		f.t.Fatalf("seed raw content warning: %v", err)
	}
	return id
}

func (f *owContributeFixture) call(method, path, bearer, contentType string, body any) (*http.Response, []byte) {
	f.t.Helper()
	var payload []byte
	if body != nil {
		if raw, ok := body.(string); ok {
			payload = []byte(raw)
		} else {
			payload, _ = json.Marshal(body)
		}
	}
	req, err := http.NewRequest(method, f.url+path, bytes.NewReader(payload))
	if err != nil {
		f.t.Fatalf("new request: %v", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	} else if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(res.Body)
	return res, buf.Bytes()
}

func TestOpenWarningsContributionFirewallAndPayloadSplit(t *testing.T) {
	t.Parallel()
	const token = "ow-secret-intake-token"
	f := newOWContributeFixture(t, owContributeOpts{
		withService:     true,
		manifestURL:     "https://manifest.example.org/intake/",
		contributeURL:   "INTAKE",
		contributeToken: token,
	})

	// Seed a second valid edition to verify array identifiers in preview and outbound payload.
	if _, err := f.conn.Exec(`
		INSERT INTO editions(id, work_id, isbn13, isbn10, format, published_year, created_at)
		VALUES (?, ?, '9780441013593', '0441013597', 'paperback', 2005, 9999999999999)
	`, db.NewID(), f.workID); err != nil {
		t.Fatalf("seed second edition: %v", err)
	}

	// Seed closed-source (StoryGraph), dataset, identical manual, eligible canonical, and unmapped warnings.
	sgID := f.seedRawCW(f.workID, "", "Graphic torture", "Violence", "graphic", "From StoryGraph", "storygraph")
	f.seedRawCW(f.workID, "violence.gore", "Gore", "Violence", "graphic", "Heavy battle scenes", library.ContentWarningOriginOpenWarnings)
	f.lib.SetOpenWarningsLookup(newStubOWLookup(map[string]*library.OpenWarningsResult{
		"9780441172719": {
			WarningStatus: "has_warnings",
			Warnings: []library.OpenWarningsRolledUpWarning{
				{WarningID: "animals.testing", Label: "Animal testing", Domain: "Animals", Severity: "moderate", Note: "Brief lab scene"},
				{WarningID: "mental.grief", Label: "Grief", Domain: "Mental health", Severity: "moderate", Note: "Loss of mentor"},
			},
		},
	}))
	f.seedRawCW(f.workID, "animals.testing", "Animal testing", "Animals", "moderate", "Brief lab scene", "manual")
	canonID := f.seedRawCW(f.workID, "death.parent", "Death of a parent", "Death", "minor", "Off-page mention", "manual")
	unmappedID := f.seedRawCW(f.workID, "", "Unusual Custom Theme", "LegacyDomain", "minor", "Not in taxonomy", "manual")

	// Status reports custom_contribute_url=true and override URL without leaking token.
	res, body := f.call("GET", "/api/v1/household/openwarnings", f.adminKey, "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET status = %d: %s", res.StatusCode, body)
	}
	var st openwarnings.Status
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !st.CustomContributeURL || st.ContributeURL != f.intakeURL || strings.Contains(string(body), token) {
		t.Fatalf("status = %+v, raw = %s", st, body)
	}

	// Unauth -> 401; invisible work -> 404.
	path := "/api/v1/works/" + f.workID + "/content-warnings/contribution"
	if res, _ := f.call("GET", path, "", "", nil); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth GET = %d, want 401", res.StatusCode)
	}
	if res, _ := f.call("POST", path, "", "", map[string]any{}); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth POST = %d, want 401", res.StatusCode)
	}
	if res, _ := f.call("GET", path, f.memberKey, "", nil); res.StatusCode != http.StatusNotFound {
		t.Fatalf("member invisible GET = %d, want 404", res.StatusCode)
	}
	if res, _ := f.call("POST", path, f.memberKey, "", map[string]any{
		"warnings":             []map[string]any{{"local_id": canonID}},
		"cc0_confirmed":        true,
		"original_observation": true,
	}); res.StatusCode != http.StatusNotFound {
		t.Fatalf("member invisible POST = %d, want 404", res.StatusCode)
	}

	// GET returns public metadata only, exact exclusion counts, and "" canonical/domain fields for unmapped entries.
	res, body = f.call("GET", path, f.adminKey, "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET draft = %d: %s", res.StatusCode, body)
	}
	if strings.Contains(string(body), "SUPER-SECRET-REFLECTION") || strings.Contains(string(body), token) {
		t.Fatalf("GET leaked private data or token: %s", body)
	}
	var rawDraft struct {
		Work                      library.OpenWarningsContributionWork `json:"work"`
		EligibleWarnings          []map[string]any                     `json:"eligible_warnings"`
		ExcludedClosedSourceCount int                                  `json:"excluded_closed_source_count"`
		ExcludedDatasetCount      int                                  `json:"excluded_dataset_count"`
		ExcludedIdenticalCount    int                                  `json:"excluded_identical_count"`
		IntakeAvailable           bool                                 `json:"intake_available"`
		EnrichmentDisabled        bool                                 `json:"enrichment_disabled"`
		IntakeURL                 string                               `json:"intake_url"`
	}
	if err := json.Unmarshal(body, &rawDraft); err != nil {
		t.Fatalf("decode draft: %v", err)
	}
	if rawDraft.Work.MediaType != "book" || rawDraft.Work.Title != "Dune" || rawDraft.Work.Identifiers.OpenLibraryWork != "OL893415W" {
		t.Fatalf("draft work = %+v", rawDraft.Work)
	}
	wantPreviewISBN13 := []string{"9780441172719", "9780441013593"}
	wantPreviewISBN10 := []string{"0441172717", "0441013597"}
	if !reflect.DeepEqual(rawDraft.Work.Identifiers.ISBN13, wantPreviewISBN13) || !reflect.DeepEqual(rawDraft.Work.Identifiers.ISBN10, wantPreviewISBN10) {
		t.Fatalf("draft identifiers = %+v, want isbn13=%v isbn10=%v", rawDraft.Work.Identifiers, wantPreviewISBN13, wantPreviewISBN10)
	}
	if !rawDraft.IntakeAvailable || rawDraft.EnrichmentDisabled || rawDraft.IntakeURL != f.intakeURL {
		t.Fatalf("draft intake state = avail:%v disabled:%v url:%q want %q", rawDraft.IntakeAvailable, rawDraft.EnrichmentDisabled, rawDraft.IntakeURL, f.intakeURL)
	}
	if rawDraft.ExcludedClosedSourceCount != 1 || rawDraft.ExcludedDatasetCount != 2 || rawDraft.ExcludedIdenticalCount != 1 {
		t.Fatalf("exclusions = closed:%d dataset:%d identical:%d, want 1/2/1",
			rawDraft.ExcludedClosedSourceCount, rawDraft.ExcludedDatasetCount, rawDraft.ExcludedIdenticalCount)
	}
	if len(rawDraft.EligibleWarnings) != 2 {
		t.Fatalf("eligible warnings = %+v, want 2", rawDraft.EligibleWarnings)
	}
	var foundUnmapped bool
	for _, w := range rawDraft.EligibleWarnings {
		if w["local_id"] == unmappedID {
			foundUnmapped = true
			for _, key := range []string{"canonical_id", "canonical_label", "domain"} {
				v, present := w[key]
				if !present || v != "" {
					t.Fatalf("unmapped warning %q = %#v (present=%v), want empty string", key, v, present)
				}
			}
		}
	}
	if !foundUnmapped {
		t.Fatalf("unmapped warning %s missing from eligible list", unmappedID)
	}

	// Non-JSON rejected with 415.
	if res, _ := f.call("POST", path, f.adminKey, "text/plain", `{"warnings":[]}`); res.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("POST text/plain = %d, want 415", res.StatusCode)
	}

	// Validation & firewall rejections (zero outbound calls).
	note241 := strings.Repeat("é", 120) + "a" // 241 UTF-8 bytes
	for name, payload := range map[string]any{
		"missing cc0":       map[string]any{"warnings": []map[string]any{{"local_id": canonID}}, "cc0_confirmed": false, "original_observation": true},
		"missing original":  map[string]any{"warnings": []map[string]any{{"local_id": canonID}}, "cc0_confirmed": true, "original_observation": false},
		"storygraph id":     map[string]any{"warnings": []map[string]any{{"local_id": sgID}}, "cc0_confirmed": true, "original_observation": true},
		"scope over 64":     map[string]any{"warnings": []map[string]any{{"local_id": canonID, "scope": strings.Repeat("s", 65)}}, "cc0_confirmed": true, "original_observation": true},
		"scope >64 utf16":   map[string]any{"warnings": []map[string]any{{"local_id": canonID, "scope": strings.Repeat("📖", 33)}}, "cc0_confirmed": true, "original_observation": true},
		"note over 240B":    map[string]any{"warnings": []map[string]any{{"local_id": canonID, "note": note241}}, "cc0_confirmed": true, "original_observation": true},
		"client work spoof": map[string]any{"work": map[string]any{"title": "Spoofed"}, "warnings": []map[string]any{{"local_id": canonID}}, "cc0_confirmed": true, "original_observation": true},
		"unmapped field":    map[string]any{"unmapped_labels": []string{"Sneaky"}, "warnings": []map[string]any{{"local_id": canonID}}, "cc0_confirmed": true, "original_observation": true},
	} {
		res, body := f.call("POST", path, f.adminKey, "", payload)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: POST = %d, want 400: %s", name, res.StatusCode, body)
		}
	}
	if got := len(f.intake.requests()); got != 0 {
		t.Fatalf("rejected requests sent %d outbound calls, want 0", got)
	}

	// Valid POST with exact 240-byte UTF-8 note splits canonical warning and unmapped_labels, hits override URL with Bearer token.
	note240 := strings.Repeat("é", 120) // 240 UTF-8 bytes
	res, body = f.call("POST", path, f.adminKey, "", map[string]any{
		"warnings": []map[string]any{
			{"local_id": canonID, "severity": "moderate", "spoiler": true, "scope": "chapter 2", "note": note240},
			{"local_id": unmappedID, "severity": "graphic", "spoiler": true, "scope": "ignored", "note": "ignored"},
		},
		"cc0_confirmed":        true,
		"original_observation": true,
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("POST valid PR = %d: %s", res.StatusCode, body)
	}
	var prRes openwarnings.ContributionResult
	if err := json.Unmarshal(body, &prRes); err != nil {
		t.Fatalf("decode 201 PR: %v", err)
	}
	if prRes.PRNumber != 42 || prRes.PRURL != "https://github.com/jduncan-rva/openwarnings/pull/42" {
		t.Fatalf("prRes = %+v", prRes)
	}
	reqs := f.intake.requests()
	if len(reqs) != 1 {
		t.Fatalf("intake request count = %d, want 1", len(reqs))
	}
	got := reqs[0]
	if got.method != http.MethodPost || got.path != "/v1/contributions" || got.auth != "Bearer "+token {
		t.Fatalf("intake req = %s %s auth=%q", got.method, got.path, got.auth)
	}
	if got.body.Title != "Dune" || got.body.VerifiedNone || !got.body.CC0Confirmed || !got.body.OriginalObservation {
		t.Fatalf("outbound payload = %+v", got.body)
	}
	var rawOutbound map[string]any
	if err := json.Unmarshal(got.rawBody, &rawOutbound); err != nil {
		t.Fatalf("decode raw outbound payload: %v", err)
	}
	wantOutboundIDs := map[string]any{
		"isbn13":           []any{"9780441172719", "9780441013593"},
		"isbn10":           []any{"0441172717", "0441013597"},
		"openlibrary_work": []any{"OL893415W"},
	}
	if !reflect.DeepEqual(rawOutbound["identifiers"], wantOutboundIDs) {
		t.Fatalf("raw outbound identifiers = %#v, want %#v (body: %s)", rawOutbound["identifiers"], wantOutboundIDs, got.rawBody)
	}
	if len(got.body.Warnings) != 1 || got.body.Warnings[0].ID != "death.parent" || got.body.Warnings[0].Severity != "moderate" || !got.body.Warnings[0].Spoiler || got.body.Warnings[0].Scope != "chapter 2" || got.body.Warnings[0].Note != note240 {
		t.Fatalf("outbound canonical warnings = %+v", got.body.Warnings)
	}
	if len(got.body.UnmappedLabels) != 1 || got.body.UnmappedLabels[0] != "Unusual Custom Theme" {
		t.Fatalf("outbound unmapped_labels = %+v", got.body.UnmappedLabels)
	}
}

func TestOpenWarningsContributionIntakeStatusesAndRedaction(t *testing.T) {
	t.Parallel()
	const token = "super-secret-ow-token"
	f := newOWContributeFixture(t, owContributeOpts{
		withService:     true,
		contributeURL:   "INTAKE",
		contributeToken: token,
	})
	cwID := f.seedRawCW(f.workID, "death.parent", "Death of a parent", "Death", "minor", "Off-page", "manual")
	path := "/api/v1/works/" + f.workID + "/content-warnings/contribution"
	valid := map[string]any{
		"warnings":             []map[string]any{{"local_id": cwID, "severity": "minor", "note": "Off-page"}},
		"cc0_confirmed":        true,
		"original_observation": true,
	}

	// 201 issue link.
	f.intake.setResponse(http.StatusCreated, nil, openwarnings.ContributionResult{
		Status:      "issue_opened",
		IssueNumber: 99,
		IssueURL:    "https://github.com/jduncan-rva/openwarnings/issues/99",
	})
	res, body := f.call("POST", path, f.adminKey, "", valid)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("201 issue = %d: %s", res.StatusCode, body)
	}
	var issueRes openwarnings.ContributionResult
	if err := json.Unmarshal(body, &issueRes); err != nil || issueRes.IssueNumber != 99 || issueRes.IssueURL == "" {
		t.Fatalf("issue result = %+v (err=%v)", issueRes, err)
	}

	// 400 JSON -> 400 with sanitized redacted detail.
	f.intake.setResponse(http.StatusBadRequest, nil, map[string]string{"error": "bad payload " + token})
	if res, body := f.call("POST", path, f.adminKey, "", valid); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("intake 400 = %d, want 400: %s", res.StatusCode, body)
	} else if !strings.Contains(string(body), "bad payload") || strings.Contains(string(body), token) {
		t.Fatalf("intake 400 body = %s, want redacted validation detail", body)
	}

	// 400 HTML -> 400 with static message only.
	f.intake.setResponse(http.StatusBadRequest, nil, "<html><body>proxy reject "+token+"</body></html>")
	if res, body := f.call("POST", path, f.adminKey, "", valid); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("intake 400 HTML = %d, want 400: %s", res.StatusCode, body)
	} else if strings.Contains(string(body), "proxy reject") || strings.Contains(string(body), token) || strings.Contains(string(body), "<html") {
		t.Fatalf("intake 400 HTML leaked body: %s", body)
	}

	// 401 with echoed token -> 502 redacted.
	f.intake.setResponse(http.StatusUnauthorized, nil, map[string]string{"error": "bad token " + token})
	res, body = f.call("POST", path, f.adminKey, "", valid)
	if res.StatusCode != http.StatusBadGateway {
		t.Fatalf("intake 401 = %d, want 502: %s", res.StatusCode, body)
	}
	if strings.Contains(string(body), token) {
		t.Fatalf("intake 401 leaked token: %s", body)
	}

	// 429 with Retry-After -> 429 with header and retry_after_seconds.
	f.intake.setResponse(http.StatusTooManyRequests, map[string]string{"Retry-After": "45"}, map[string]string{"error": "slow down"})
	res, body = f.call("POST", path, f.adminKey, "", valid)
	if res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("intake 429 = %d, want 429: %s", res.StatusCode, body)
	}
	if res.Header.Get("Retry-After") != "45" {
		t.Fatalf("Retry-After = %q, want 45", res.Header.Get("Retry-After"))
	}
	var rl openWarningsRateLimitResponse
	if err := json.Unmarshal(body, &rl); err != nil || rl.RetryAfterSeconds != 45 || rl.Error == "" {
		t.Fatalf("429 body = %+v (err=%v): %s", rl, err, body)
	}

	// 503 -> 503.
	f.intake.setResponse(http.StatusServiceUnavailable, nil, map[string]string{"error": "queue full"})
	if res, body := f.call("POST", path, f.adminKey, "", valid); res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("intake 503 = %d, want 503: %s", res.StatusCode, body)
	}
}

func TestOpenWarningsContributionDisabledUnconfiguredAndNilService(t *testing.T) {
	t.Parallel()

	// ONSHELF_DISABLE_ENRICHMENT=1 -> GET 200 (enrichment_disabled=true, intake_available=false), POST 409, zero outbound calls.
	disabled := newOWContributeFixture(t, owContributeOpts{
		withService:   true,
		disabled:      true,
		contributeURL: "INTAKE",
	})
	cwID := disabled.seedRawCW(disabled.workID, "death.parent", "Death of a parent", "Death", "minor", "Off-page", "manual")
	path := "/api/v1/works/" + disabled.workID + "/content-warnings/contribution"
	res, body := disabled.call("GET", path, disabled.adminKey, "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("disabled GET = %d: %s", res.StatusCode, body)
	}
	var draft openWarningsContributionResponse
	if err := json.Unmarshal(body, &draft); err != nil || !draft.EnrichmentDisabled || draft.IntakeAvailable {
		t.Fatalf("disabled draft = %+v (err=%v)", draft, err)
	}
	res, body = disabled.call("POST", path, disabled.adminKey, "", map[string]any{
		"warnings":             []map[string]any{{"local_id": cwID}},
		"cc0_confirmed":        true,
		"original_observation": true,
	})
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("disabled POST = %d, want 409: %s", res.StatusCode, body)
	}
	if hits := len(disabled.intake.requests()); hits != 0 {
		t.Fatalf("disabled POST sent %d outbound requests, want 0", hits)
	}

	// Unconfigured (service present, no URL) and nil service both support GET manual fallback and reject POST with 409.
	for name, withSvc := range map[string]bool{"unconfigured": true, "nil service": false} {
		f := newOWContributeFixture(t, owContributeOpts{withService: withSvc})
		id := f.seedRawCW(f.workID, "", "Custom Warning", "", "minor", "Note", "manual")
		p := "/api/v1/works/" + f.workID + "/content-warnings/contribution"
		res, body := f.call("GET", p, f.adminKey, "", nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s GET = %d: %s", name, res.StatusCode, body)
		}
		if strings.Contains(string(body), `"intake_url"`) {
			t.Fatalf("%s GET unexpectedly included intake_url: %s", name, body)
		}
		var d openWarningsContributionResponse
		if err := json.Unmarshal(body, &d); err != nil || d.IntakeAvailable || d.EnrichmentDisabled || len(d.EligibleWarnings) != 1 {
			t.Fatalf("%s draft = %+v (err=%v)", name, d, err)
		}
		res, body = f.call("POST", p, f.adminKey, "", map[string]any{
			"warnings":             []map[string]any{{"local_id": id}},
			"cc0_confirmed":        true,
			"original_observation": true,
		})
		if res.StatusCode != http.StatusConflict {
			t.Fatalf("%s POST = %d, want 409: %s", name, res.StatusCode, body)
		}
	}
}

func TestOpenWarningsContributionInvalidPersistedManifestURL(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		url      string
		disabled bool
	}{
		{"query enabled", "https://intake.example.org/?key=hiddenval", false},
		{"bare query enabled", "https://intake.example.org/?", false},
		{"fragment enabled", "https://intake.example.org/#fragval", false},
		{"query disabled", "https://intake.example.org/?key=hiddenval", true},
		{"bare query disabled", "https://intake.example.org/?", true},
		{"fragment disabled", "https://intake.example.org/#fragval", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newOWContributeFixture(t, owContributeOpts{
				withService: true,
				disabled:    tc.disabled,
				manifestURL: tc.url,
			})
			cwID := f.seedRawCW(f.workID, "death.parent", "Death of a parent", "Death", "minor", "Off-page", "manual")
			p := "/api/v1/works/" + f.workID + "/content-warnings/contribution"
			res, body := f.call("GET", p, f.adminKey, "", nil)
			if res.StatusCode != http.StatusOK {
				t.Fatalf("GET = %d: %s", res.StatusCode, body)
			}
			var draft openWarningsContributionResponse
			if err := json.Unmarshal(body, &draft); err != nil {
				t.Fatalf("decode draft: %v", err)
			}
			if draft.IntakeAvailable || draft.EnrichmentDisabled != tc.disabled || draft.IntakeURL != "" {
				t.Fatalf("draft = %+v, want intake_available=false enrichment_disabled=%v intake_url=\"\"", draft, tc.disabled)
			}
			res, body = f.call("POST", p, f.adminKey, "", map[string]any{
				"warnings":             []map[string]any{{"local_id": cwID}},
				"cc0_confirmed":        true,
				"original_observation": true,
			})
			if res.StatusCode != http.StatusConflict {
				t.Fatalf("POST = %d, want 409: %s", res.StatusCode, body)
			}
			if hits := len(f.intake.requests()); hits != 0 {
				t.Fatalf("POST sent %d outbound requests, want 0", hits)
			}
		})
	}
}

func TestOpenWarningsContributionOIDCAndOpenAPIParity(t *testing.T) {
	t.Parallel()
	f := newOWContributeFixture(t, owContributeOpts{
		withService:   true,
		contributeURL: "INTAKE",
	})
	cwID := f.seedRawCW(f.workID, "death.parent", "Death of a parent", "Death", "minor", "Off-page", "manual")
	path := "/api/v1/works/" + f.workID + "/content-warnings/contribution"
	valid := map[string]any{
		"warnings":             []map[string]any{{"local_id": cwID}},
		"cc0_confirmed":        true,
		"original_observation": true,
	}

	// OIDC read scope can GET but is rejected on POST with 403 insufficient_scope.
	if res, body := f.call("GET", path, f.oidcRead, "", nil); res.StatusCode != http.StatusOK {
		t.Fatalf("OIDC read GET = %d: %s", res.StatusCode, body)
	}
	res, body := f.call("POST", path, f.oidcRead, "", valid)
	if res.StatusCode != http.StatusForbidden || !strings.Contains(res.Header.Get("WWW-Authenticate"), "insufficient_scope") {
		t.Fatalf("OIDC read POST = %d (%q), want 403 insufficient_scope: %s", res.StatusCode, res.Header.Get("WWW-Authenticate"), body)
	}
	// OIDC write scope can POST.
	if res, body := f.call("POST", path, f.oidcWrite, "", valid); res.StatusCode != http.StatusCreated {
		t.Fatalf("OIDC write POST = %d: %s", res.StatusCode, body)
	}

	// Contribution must not be exposed as an MCP tool.
	mcpReq, _ := http.NewRequest("POST", f.url+"/api/v1/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	mcpReq.Header.Set("Authorization", "Bearer "+f.adminKey)
	mcpReq.Header.Set("Content-Type", "application/json")
	mcpReq.Header.Set("Accept", "application/json, text/event-stream")
	mcpRes, err := http.DefaultClient.Do(mcpReq)
	if err != nil {
		t.Fatalf("MCP tools/list: %v", err)
	}
	defer mcpRes.Body.Close()
	var mcpBuf bytes.Buffer
	_, _ = mcpBuf.ReadFrom(mcpRes.Body)
	if mcpRes.StatusCode != http.StatusOK || strings.Contains(strings.ToLower(mcpBuf.String()), "contribut") {
		t.Fatalf("MCP tools/list = %d, must not expose contribution tool: %s", mcpRes.StatusCode, mcpBuf.String())
	}

	// OpenAPI parity.
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatalf("read openapi.yaml: %v", err)
	}
	spec := string(raw)
	for _, want := range []string{
		"  /works/{id}/content-warnings/contribution:",
		"    OpenWarningsCreator:",
		"    OpenWarningsIdentifiers:",
		"        isbn13:\n          type: array\n          items: { type: string }",
		"        isbn10:\n          type: array\n          items: { type: string }",
		"        scope: { type: string, maxLength: 64 }",
		"    OpenWarningsContributionWork:",
		"    OpenWarningsContributionWarning:",
		"    OpenWarningsContributionDraft:",
		"    OpenWarningsContributionWarningInput:",
		"    OpenWarningsContributionInput:",
		"    OpenWarningsContributionResult:",
		"    OpenWarningsRateLimitError:",
		"custom_contribute_url:",
		"openwarnings_contribution_eligible:",
	} {
		if !strings.Contains(spec, want) {
			t.Errorf("openapi.yaml missing %q", want)
		}
	}
}

func TestOpenWarningsContributionEligibilityOnWorkDetail(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		opts        owContributeOpts
		seedManual  bool
		wantPresent bool
	}{
		{"custom intake no manual warning", owContributeOpts{withService: true, contributeURL: "INTAKE"}, false, false},
		{"custom intake with manual warning", owContributeOpts{withService: true, contributeURL: "INTAKE"}, true, true},
		{"manifest intake with manual warning", owContributeOpts{withService: true, manifestURL: "https://intake.example.org"}, true, true},
		{"disabled enrichment with intake", owContributeOpts{withService: true, disabled: true, contributeURL: "INTAKE"}, true, false},
		{"unconfigured intake", owContributeOpts{withService: true}, true, false},
		{"invalid manifest url", owContributeOpts{withService: true, manifestURL: "https://intake.example.org/?key=hiddenval"}, true, false},
		{"nil service", owContributeOpts{withService: false}, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newOWContributeFixture(t, tc.opts)
			if tc.seedManual {
				f.seedRawCW(f.workID, "death.parent", "Death of a parent", "Death", "minor", "Off-page", "manual")
			}
			res, body := f.call("GET", "/api/v1/works/"+f.workID, f.adminKey, "", nil)
			if res.StatusCode != http.StatusOK {
				t.Fatalf("GET work = %d: %s", res.StatusCode, body)
			}
			var raw map[string]any
			if err := json.Unmarshal(body, &raw); err != nil {
				t.Fatalf("decode work: %v", err)
			}
			val, present := raw["openwarnings_contribution_eligible"]
			if tc.wantPresent {
				if !present || val != true {
					t.Fatalf("openwarnings_contribution_eligible = %#v (present=%v), want true", val, present)
				}
			} else if present {
				t.Fatalf("expected openwarnings_contribution_eligible to be omitted, got %#v", val)
			}
		})
	}
}

func TestOpenWarningsContributionPreviewIgnoresCorruptCountsAndSingleLoad(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		opts         owContributeOpts
		wantAvail    bool
		wantDisabled bool
		wantManifest bool
		wantOverride bool
		wantLoads    int32
	}{
		{
			name:         "manifest url succeeds with one load",
			opts:         owContributeOpts{withService: true, manifestURL: "https://intake.example.org/", countsJSON: "{not-json"},
			wantAvail:    true,
			wantManifest: true,
			wantLoads:    1,
		},
		{
			name:         "operator override succeeds with zero loads",
			opts:         owContributeOpts{withService: true, manifestURL: "https://intake.example.org/", contributeURL: "INTAKE", countsJSON: "{not-json"},
			wantAvail:    true,
			wantOverride: true,
			wantLoads:    0,
		},
		{
			name:         "disabled manifest url reports disabled with one load",
			opts:         owContributeOpts{withService: true, disabled: true, manifestURL: "https://intake.example.org/", countsJSON: "{not-json"},
			wantDisabled: true,
			wantManifest: true,
			wantLoads:    1,
		},
		{
			name:      "invalid manifest url stays unavailable with one load",
			opts:      owContributeOpts{withService: true, manifestURL: "https://intake.example.org/?key=hiddenval", countsJSON: "{not-json"},
			wantLoads: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newOWContributeFixture(t, tc.opts)
			f.seedRawCW(f.workID, "death.parent", "Death of a parent", "Death", "minor", "Off-page", "manual")

			// Verify persisted counts_json really is corrupt for Status.
			if stRes, _ := f.call("GET", "/api/v1/household/openwarnings", f.adminKey, "", nil); stRes.StatusCode != http.StatusInternalServerError {
				t.Fatalf("GET household/openwarnings = %d, want 500 on corrupt counts", stRes.StatusCode)
			}

			f.owState.loads.Store(0)
			res, body := f.call("GET", "/api/v1/works/"+f.workID+"/content-warnings/contribution", f.adminKey, "", nil)
			if res.StatusCode != http.StatusOK {
				t.Fatalf("GET contribution preview = %d: %s", res.StatusCode, body)
			}
			if loads := f.owState.loads.Load(); loads != tc.wantLoads {
				t.Fatalf("StateStore.Load calls = %d, want %d", loads, tc.wantLoads)
			}
			var draft openWarningsContributionResponse
			if err := json.Unmarshal(body, &draft); err != nil {
				t.Fatalf("decode draft: %v", err)
			}
			wantURL := ""
			if tc.wantManifest {
				wantURL = "https://intake.example.org"
			} else if tc.wantOverride {
				wantURL = f.intakeURL
			}
			if draft.IntakeAvailable != tc.wantAvail || draft.EnrichmentDisabled != tc.wantDisabled || draft.IntakeURL != wantURL {
				t.Fatalf("draft intake = avail:%v disabled:%v url:%q, want avail:%v disabled:%v url:%q",
					draft.IntakeAvailable, draft.EnrichmentDisabled, draft.IntakeURL, tc.wantAvail, tc.wantDisabled, wantURL)
			}
		})
	}
}

func TestOpenWarningsContributionAssertionLevelMatch(t *testing.T) {
	t.Parallel()
	f := newOWContributeFixture(t, owContributeOpts{
		withService:   true,
		contributeURL: "INTAKE",
	})
	// The rolled-up summary (graphic, "Rolled-up summary") differs from both individual assertions,
	// so only assertion-level comparison can reject a manual entry copied from assertion A.
	f.lib.SetOpenWarningsLookup(newStubOWLookup(map[string]*library.OpenWarningsResult{
		"9780441172719": {
			WarningStatus: "has_warnings",
			Warnings: []library.OpenWarningsRolledUpWarning{{
				WarningID: "animals.testing",
				Label:     "Animal testing",
				Domain:    "Animals",
				Severity:  "graphic",
				Note:      "Rolled-up summary",
				Assertions: []library.ContentWarningAssertion{
					{SourceID: "src-a", SourceLabel: "Source A", Severity: "moderate", Spoiler: true, Scope: "chapter 2", Note: "Brief lab scene"},
					{SourceID: "src-b", SourceLabel: "Source B", Severity: "minor", Note: "Passing mention"},
				},
			}},
		},
	}))
	matchID := f.seedRawCW(f.workID, "animals.testing", "Animal testing", "Animals", "moderate", "Brief lab scene", "manual")
	path := "/api/v1/works/" + f.workID + "/content-warnings/contribution"

	// Entry identical to assertion A (severity, note, scope, spoiler) is rejected with zero outbound calls.
	res, body := f.call("POST", path, f.adminKey, "", map[string]any{
		"warnings": []map[string]any{{
			"local_id": matchID, "severity": "moderate", "spoiler": true, "scope": "chapter 2", "note": "Brief lab scene",
		}},
		"cc0_confirmed":        true,
		"original_observation": true,
	})
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("assertion-identical POST = %d, want 400: %s", res.StatusCode, body)
	}
	if hits := len(f.intake.requests()); hits != 0 {
		t.Fatalf("assertion-identical POST sent %d outbound requests, want 0", hits)
	}

	// Same warning with a different scope differs from every assertion, so it is accepted and reaches intake.
	res, body = f.call("POST", path, f.adminKey, "", map[string]any{
		"warnings": []map[string]any{{
			"local_id": matchID, "severity": "moderate", "spoiler": true, "scope": "chapter 9", "note": "Brief lab scene",
		}},
		"cc0_confirmed":        true,
		"original_observation": true,
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("distinct assertion POST = %d, want 201: %s", res.StatusCode, body)
	}
	reqs := f.intake.requests()
	if len(reqs) != 1 {
		t.Fatalf("intake request count = %d, want 1", len(reqs))
	}
	if ws := reqs[0].body.Warnings; len(ws) != 1 || ws[0].ID != "animals.testing" || ws[0].Scope != "chapter 9" {
		t.Fatalf("outbound warnings = %+v, want animals.testing scope chapter 9", ws)
	}
}
