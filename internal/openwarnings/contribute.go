package openwarnings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
	"github.com/jduncan-rva/onshelf/internal/version"
)

const (
	contributeTimeout             = 30 * time.Second
	maxContributionResponseBytes  = 256 << 10
	maxContributionNoteBytes      = 240
	maxContributionScopeUnits     = 64
	maxBadRequestDetailRunes      = 200
	maxBadRequestLogRunes         = 512
	contributionBadRequestMessage = "OpenWarnings intake rejected the contribution payload"
)

// ErrContributeNotConfigured reports that neither an operator override nor the manifest supplies
// a usable contribution intake URL.
var ErrContributeNotConfigured = errors.New("OpenWarnings contribution endpoint is not configured")

// ContributeErrorKind classifies failures from SubmitContribution so callers can map HTTP status
// codes without inspecting error prose.
type ContributeErrorKind string

const (
	ContributeErrValidation  ContributeErrorKind = "validation"
	ContributeErrAuth        ContributeErrorKind = "auth"
	ContributeErrRateLimited ContributeErrorKind = "rate_limited"
	ContributeErrUnavailable ContributeErrorKind = "unavailable"
	ContributeErrUpstream    ContributeErrorKind = "upstream"
)

// ContributeError is a redacted error returned by SubmitContribution.
type ContributeError struct {
	Kind              ContributeErrorKind
	StatusCode        int
	RetryAfterSeconds int
	Message           string
}

func (e *ContributeError) Error() string {
	return e.Message
}

// ContributionCreator identifies a work creator in a public contribution payload.
type ContributionCreator struct {
	Name string `json:"name"`
	Role string `json:"role,omitempty"`
}

// ContributionIdentifiers carries optional public catalog identifiers for matching a work.
type ContributionIdentifiers struct {
	ISBN13          []string `json:"isbn13,omitempty"`
	ISBN10          []string `json:"isbn10,omitempty"`
	OpenLibraryWork []string `json:"openlibrary_work,omitempty"`
}

// ContributionWarning is one canonical OpenWarnings taxonomy entry in a contribution payload.
type ContributionWarning struct {
	ID       string `json:"id"`
	Severity string `json:"severity,omitempty"`
	Spoiler  bool   `json:"spoiler,omitempty"`
	Scope    string `json:"scope,omitempty"`
	Note     string `json:"note,omitempty"`
}

// ContributionPayload is the public CC0-1.0 payload sent to POST <base>/v1/contributions.
type ContributionPayload struct {
	MediaType           string                  `json:"media_type"`
	Title               string                  `json:"title"`
	Creators            []ContributionCreator   `json:"creators,omitempty"`
	ReleaseYear         int                     `json:"release_year,omitempty"`
	Identifiers         ContributionIdentifiers `json:"identifiers,omitzero"`
	VerifiedNone        bool                    `json:"verified_none,omitempty"`
	Warnings            []ContributionWarning   `json:"warnings,omitempty"`
	UnmappedLabels      []string                `json:"unmapped_labels,omitempty"`
	Client              string                  `json:"client,omitempty"`
	CC0Confirmed        bool                    `json:"cc0_confirmed"`
	OriginalObservation bool                    `json:"original_observation"`
}

// ContributionResult is the validated response from a 201 Created contribution intake call.
type ContributionResult struct {
	Status      string `json:"status"`
	PRNumber    int    `json:"pr_number,omitempty"`
	PRURL       string `json:"pr_url,omitempty"`
	IssueNumber int    `json:"issue_number,omitempty"`
	IssueURL    string `json:"issue_url,omitempty"`
	WorkID      string `json:"work_id,omitempty"`
	FilePath    string `json:"file_path,omitempty"`
}

type contributeConfig struct {
	url          *url.URL
	token        string
	customClient *http.Client
	publicClient *http.Client
}

func newContributeConfig(rawURL, rawToken string, override http.RoundTripper) (contributeConfig, error) {
	rawURL = strings.TrimSpace(rawURL)
	token := strings.TrimSpace(rawToken)
	if token != "" && rawURL == "" {
		return contributeConfig{}, errors.New("openwarnings: ContributeToken requires an explicit ContributeURL")
	}
	var parsed *url.URL
	if rawURL != "" {
		var err error
		parsed, err = parseContributeBaseURL(rawURL)
		if err != nil {
			return contributeConfig{}, fmt.Errorf("openwarnings: %w", err)
		}
	}
	return contributeConfig{
		url:          parsed,
		token:        token,
		customClient: newContributeHTTPClient(true, override),
		publicClient: newContributeHTTPClient(false, override),
	}, nil
}

func (c contributeConfig) status(manifestURL string) (string, bool) {
	if c.url != nil {
		return redactURL(c.url), true
	}
	return redactContributeURL(manifestURL), false
}

// parseContributeBaseURL validates an operator-configured Config.ContributeURL. It allows http or
// https on mirrorAddr hosts, rejects credentials/query/fragment/link-local/unspecified/multicast,
// and trims trailing slashes.
func parseContributeBaseURL(raw string) (*url.URL, error) {
	if len(raw) > maxContributeURL {
		return nil, errors.New("OpenWarnings contribute URL is too long")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("OpenWarnings contribute URL is malformed")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("OpenWarnings contribute URL scheme %q not allowed", u.Scheme)
	}
	if u.User != nil {
		return nil, fmt.Errorf("OpenWarnings contribute URL %s must not embed credentials", redactURL(u))
	}
	if u.Hostname() == "" || u.Opaque != "" || hasQueryOrFragment(u, raw) {
		return nil, fmt.Errorf("OpenWarnings contribute URL %s must be an absolute URL without query or fragment", redactURL(u))
	}
	if addr, err := netip.ParseAddr(u.Hostname()); err == nil && !mirrorAddr(addr) {
		return nil, fmt.Errorf("OpenWarnings contribute URL address %s not allowed", addr)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = strings.TrimRight(u.RawPath, "/")
	return u, nil
}

func redactContributeURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = strings.TrimRight(u.RawPath, "/")
	return redactURL(u)
}

func newContributeHTTPClient(custom bool, override http.RoundTripper) *http.Client {
	rt := override
	if rt == nil {
		allowed := library.PublicCoverAddr
		if custom {
			allowed = mirrorAddr
		}
		rt = metadata.NewGuardedTransport(allowed)
	}
	return &http.Client{
		Timeout:   contributeTimeout,
		Transport: rt,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// ContributionEndpoint resolves the active, redacted intake base URL, preferring an operator
// override (Config.ContributeURL) over the manifest's contribute_url. It returns ("", false, nil)
// when no contribution endpoint is configured, and wraps ErrContributeNotConfigured when a persisted
// manifest contribute_url is invalid.
func (s *Service) ContributionEndpoint(ctx context.Context) (string, bool, error) {
	u, custom, err := s.resolveContributionEndpoint(ctx)
	if err != nil || u == nil {
		return "", false, err
	}
	return redactURL(u), custom, nil
}

// ContributionAvailable reports whether direct contribution intake is available: enrichment is
// enabled and a valid intake endpoint (operator override or manifest contribute_url) is
// configured. Unconfigured or invalid persisted manifest URLs return (false, nil); unexpected
// store errors are returned.
func (s *Service) ContributionAvailable(ctx context.Context) (bool, error) {
	if s.disabled {
		return false, nil
	}
	u, _, err := s.resolveContributionEndpoint(ctx)
	if errors.Is(err, ErrContributeNotConfigured) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return u != nil, nil
}

func (s *Service) resolveContributionEndpoint(ctx context.Context) (*url.URL, bool, error) {
	if s.contribute.url != nil {
		u := *s.contribute.url
		return &u, true, nil
	}
	r, err := s.state.Load(ctx)
	if err != nil {
		return nil, false, err
	}
	raw := strings.TrimSpace(r.ContributeURL)
	if raw == "" {
		return nil, false, nil
	}
	u, err := parseManifestContributeURL(raw)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %w", ErrContributeNotConfigured, err)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = strings.TrimRight(u.RawPath, "/")
	return u, false, nil
}

// SubmitContribution validates payload and proxies POST <base>/v1/contributions through the
// SSRF-guarded client. Outbound requests are refused when enrichment is disabled or unconfigured.
// The operator Bearer token is attached only when targeting an explicit Config.ContributeURL.
func (s *Service) SubmitContribution(ctx context.Context, payload ContributionPayload) (ContributionResult, error) {
	if s.disabled {
		return ContributionResult{}, ErrEnrichmentDisabled
	}
	endpoint, custom, err := s.resolveContributionEndpoint(ctx)
	if err != nil {
		return ContributionResult{}, err
	}
	if endpoint == nil {
		return ContributionResult{}, ErrContributeNotConfigured
	}
	if err := validateContributionPayload(payload); err != nil {
		return ContributionResult{}, &ContributeError{Kind: ContributeErrValidation, Message: err.Error()}
	}
	if payload.Client == "" {
		payload.Client = "onshelf/" + version.Version
	}
	req, err := s.buildContributionRequest(ctx, endpoint, custom, payload)
	if err != nil {
		return ContributionResult{}, err
	}
	client := s.contribute.publicClient
	if custom {
		client = s.contribute.customClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return ContributionResult{}, &ContributeError{
			Kind:    ContributeErrUpstream,
			Message: fmt.Sprintf("OpenWarnings intake request failed: %s", redactSecret(redactErr(err).Error(), s.contribute.token)),
		}
	}
	defer resp.Body.Close()
	return parseContributionResponse(resp, s.contribute.token)
}

func (s *Service) buildContributionRequest(ctx context.Context, endpoint *url.URL, custom bool, payload ContributionPayload) (*http.Request, error) {
	if !custom && endpoint.Scheme != "https" {
		return nil, &ContributeError{Kind: ContributeErrUpstream, Message: "manifest contribute_url must use https"}
	}
	payload.Identifiers = normalizeContributionIdentifiers(payload.Identifiers)
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, &ContributeError{Kind: ContributeErrValidation, Message: "encode OpenWarnings contribution payload"}
	}
	target := endpoint.JoinPath("v1", "contributions")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		return nil, &ContributeError{Kind: ContributeErrUpstream, Message: "build OpenWarnings intake request"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "onshelf/"+version.Version)
	if custom && s.contribute.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.contribute.token)
	}
	return req, nil
}

func normalizeContributionIdentifiers(in ContributionIdentifiers) ContributionIdentifiers {
	ol := make([]string, 0, len(in.OpenLibraryWork))
	for _, raw := range in.OpenLibraryWork {
		ol = append(ol, strings.TrimPrefix(strings.TrimSpace(raw), "/works/"))
	}
	return ContributionIdentifiers{
		ISBN13:          compactIdentifiers(in.ISBN13),
		ISBN10:          compactIdentifiers(in.ISBN10),
		OpenLibraryWork: compactIdentifiers(ol),
	}
}

func compactIdentifiers(vals []string) []string {
	var out []string
	seen := make(map[string]struct{}, len(vals))
	for _, raw := range vals {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

func validateContributionPayload(p ContributionPayload) error {
	if p.MediaType != "book" {
		return errors.New("media_type must be \"book\"")
	}
	if strings.TrimSpace(p.Title) == "" {
		return errors.New("title is required")
	}
	if !p.CC0Confirmed {
		return errors.New("cc0_confirmed must be true")
	}
	if !p.OriginalObservation {
		return errors.New("original_observation must be true")
	}
	if len(p.Warnings) == 0 && len(p.UnmappedLabels) == 0 {
		return errors.New("at least one warning or unmapped_label is required")
	}
	for _, w := range p.Warnings {
		if err := validateContributionWarning(w); err != nil {
			return err
		}
	}
	for _, label := range p.UnmappedLabels {
		if strings.TrimSpace(label) == "" {
			return errors.New("unmapped_labels must not contain blank entries")
		}
	}
	return nil
}

func validateContributionWarning(w ContributionWarning) error {
	if strings.TrimSpace(w.ID) == "" {
		return errors.New("warning id is required")
	}
	switch w.Severity {
	case "", "minor", "moderate", "graphic":
	default:
		return fmt.Errorf("invalid warning severity %q", w.Severity)
	}
	if !utf8.ValidString(w.Note) || len(w.Note) > maxContributionNoteBytes {
		return fmt.Errorf("warning note must be valid UTF-8 and at most %d bytes", maxContributionNoteBytes)
	}
	if !utf8.ValidString(w.Scope) || len(utf16.Encode([]rune(w.Scope))) > maxContributionScopeUnits {
		return fmt.Errorf("warning scope must be valid UTF-8 and at most %d characters", maxContributionScopeUnits)
	}
	return nil
}

func parseContributionResponse(resp *http.Response, token string) (ContributionResult, error) {
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return ContributionResult{}, &ContributeError{
			Kind:       ContributeErrUpstream,
			StatusCode: resp.StatusCode,
			Message:    "OpenWarnings intake redirect was refused",
		}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxContributionResponseBytes+1))
	if err != nil {
		return ContributionResult{}, &ContributeError{
			Kind:       ContributeErrUpstream,
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("read OpenWarnings intake response: %s", redactSecret(redactErr(err).Error(), token)),
		}
	}
	oversized := len(data) > maxContributionResponseBytes
	if oversized {
		data = data[:maxContributionResponseBytes]
	}
	if resp.StatusCode == http.StatusBadRequest {
		return ContributionResult{}, handleContributionBadRequest(data, oversized, token)
	}
	if oversized {
		return ContributionResult{}, &ContributeError{
			Kind:       ContributeErrUpstream,
			StatusCode: resp.StatusCode,
			Message:    "OpenWarnings intake response exceeded size limit",
		}
	}
	if resp.StatusCode != http.StatusCreated {
		return ContributionResult{}, mapContributionHTTPStatus(resp)
	}
	var res ContributionResult
	if err := json.Unmarshal(data, &res); err != nil {
		return ContributionResult{}, &ContributeError{
			Kind:       ContributeErrUpstream,
			StatusCode: resp.StatusCode,
			Message:    "OpenWarnings intake returned invalid JSON",
		}
	}
	if strings.TrimSpace(res.Status) == "" {
		return ContributionResult{}, &ContributeError{
			Kind:       ContributeErrUpstream,
			StatusCode: resp.StatusCode,
			Message:    "OpenWarnings intake response missing status",
		}
	}
	if err := validateResultURL("pr_url", res.PRURL); err != nil {
		return ContributionResult{}, err
	}
	if err := validateResultURL("issue_url", res.IssueURL); err != nil {
		return ContributionResult{}, err
	}
	return res, nil
}

func mapContributionHTTPStatus(resp *http.Response) *ContributeError {
	code := resp.StatusCode
	switch code {
	case http.StatusRequestEntityTooLarge:
		return &ContributeError{Kind: ContributeErrValidation, StatusCode: code, Message: "OpenWarnings contribution payload is too large"}
	case http.StatusUnsupportedMediaType:
		return &ContributeError{Kind: ContributeErrValidation, StatusCode: code, Message: "OpenWarnings intake rejected the request content type"}
	case http.StatusUnauthorized, http.StatusForbidden:
		return &ContributeError{Kind: ContributeErrAuth, StatusCode: code, Message: "OpenWarnings intake authentication failed"}
	case http.StatusTooManyRequests:
		return &ContributeError{
			Kind:              ContributeErrRateLimited,
			StatusCode:        code,
			RetryAfterSeconds: parseRetryAfterSeconds(resp.Header.Get("Retry-After")),
			Message:           "OpenWarnings intake rate limit exceeded",
		}
	case http.StatusServiceUnavailable:
		return &ContributeError{Kind: ContributeErrUnavailable, StatusCode: code, Message: "OpenWarnings intake is temporarily unavailable"}
	default:
		return &ContributeError{Kind: ContributeErrUpstream, StatusCode: code, Message: fmt.Sprintf("OpenWarnings intake returned HTTP %d", code)}
	}
}

func handleContributionBadRequest(data []byte, oversized bool, token string) *ContributeError {
	logBody := sanitizeIntakeSnippet(string(data), token, maxBadRequestLogRunes)
	if oversized {
		log.Printf("openwarnings: contribution intake returned HTTP 400 (body exceeded %d bytes, truncated): %s", maxContributionResponseBytes, logBody)
		return &ContributeError{Kind: ContributeErrValidation, StatusCode: http.StatusBadRequest, Message: contributionBadRequestMessage}
	}
	log.Printf("openwarnings: contribution intake returned HTTP 400: %s", logBody)
	detail := sanitizeIntakeSnippet(extractContributionBadRequestDetail(data), token, maxBadRequestDetailRunes)
	if detail == "" {
		return &ContributeError{Kind: ContributeErrValidation, StatusCode: http.StatusBadRequest, Message: contributionBadRequestMessage}
	}
	return &ContributeError{
		Kind:       ContributeErrValidation,
		StatusCode: http.StatusBadRequest,
		Message:    contributionBadRequestMessage + ": " + detail,
	}
}

func extractContributionBadRequestDetail(data []byte) string {
	var body struct {
		Error   json.RawMessage `json:"error"`
		Message json.RawMessage `json:"message"`
		Errors  json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return ""
	}
	parts := make([]string, 0, 4)
	parts = appendJSONStringField(parts, body.Error)
	parts = appendJSONStringField(parts, body.Message)
	parts = appendJSONErrorsField(parts, body.Errors)
	return strings.Join(parts, "; ")
}

func appendJSONStringField(parts []string, raw json.RawMessage) []string {
	if len(raw) == 0 {
		return parts
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return parts
	}
	return appendUniqueString(parts, s)
}

func appendJSONErrorsField(parts []string, raw json.RawMessage) []string {
	if len(raw) == 0 {
		return parts
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return appendJSONStringField(parts, raw)
	}
	for _, item := range items {
		var s string
		if err := json.Unmarshal(item, &s); err == nil {
			parts = appendUniqueString(parts, s)
			continue
		}
		var obj struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(item, &obj); err == nil {
			parts = appendUniqueString(parts, obj.Message)
		}
	}
	return parts
}

func appendUniqueString(parts []string, val string) []string {
	val = strings.TrimSpace(val)
	if val == "" {
		return parts
	}
	for _, existing := range parts {
		if existing == val {
			return parts
		}
	}
	return append(parts, val)
}

func sanitizeIntakeSnippet(raw, token string, maxRunes int) string {
	s := redactSecret(strings.ToValidUTF8(raw, ""), token)
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\r' || r == '\n' || r == '\t':
			b.WriteByte(' ')
		case unicode.IsControl(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	s = strings.Join(strings.Fields(b.String()), " ")
	if maxRunes <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return strings.TrimSpace(string(runes[:maxRunes-3])) + "..."
}

func validateResultURL(field, raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.Opaque != "" || u.User != nil {
		return &ContributeError{
			Kind:       ContributeErrUpstream,
			StatusCode: http.StatusCreated,
			Message:    fmt.Sprintf("OpenWarnings intake returned invalid %s", field),
		}
	}
	return nil
}

func parseRetryAfterSeconds(raw string) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if secs, err := strconv.Atoi(raw); err == nil {
		if secs > 0 {
			return secs
		}
		return 0
	}
	if t, err := http.ParseTime(raw); err == nil {
		secs := int(math.Ceil(time.Until(t).Seconds()))
		if secs > 0 {
			return secs
		}
	}
	return 0
}

func redactSecret(msg, secret string) string {
	if secret == "" {
		return msg
	}
	return strings.ReplaceAll(msg, secret, "[redacted]")
}
