package audiobookshelf

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	defaultRequestTimeout = 15 * time.Second
	maxJSONBodyBytes      = 8 << 20 // 8 MiB
	userAgent             = "OnShelf/0.1 (Audiobookshelf Connector)"
)

var errRedirectRefused = errors.New("audiobookshelf redirect refused")

// UpstreamError represents a sanitized failure communicating with Audiobookshelf.
// It never embeds raw upstream bodies, tokens, or unredacted URL errors.
type UpstreamError struct {
	StatusCode int
	Message    string
}

func (e *UpstreamError) Error() string { return e.Message }

// CanonicalizeBaseURL validates and normalizes an HTTP(S) Audiobookshelf base URL.
// It rejects credentials, query strings, fragments, and dot-segment paths, and strips trailing slashes.
func CanonicalizeBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", newSafeError(ErrInvalidInput, "server_url is required")
	}
	if hasControlOrBackslash(trimmed) {
		return "", newSafeError(ErrInvalidInput, "server_url contains invalid characters")
	}
	if strings.ContainsAny(trimmed, "?#") {
		return "", newSafeError(ErrInvalidInput, "server_url must not include query parameters or fragments")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", newSafeError(ErrInvalidInput, "server_url is invalid")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", newSafeError(ErrInvalidInput, "server_url must use http or https")
	}
	if u.User != nil {
		return "", newSafeError(ErrInvalidInput, "server_url must not include user credentials")
	}
	if err := validateHostPort(u); err != nil {
		return "", err
	}
	cleanPath, err := canonicalBasePath(u)
	if err != nil {
		return "", err
	}
	return scheme + "://" + strings.ToLower(u.Host) + cleanPath, nil
}

func hasControlOrBackslash(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return true
		}
	}
	return false
}

func validateHostPort(u *url.URL) error {
	if u.Host == "" || u.Hostname() == "" {
		return newSafeError(ErrInvalidInput, "server_url must include a valid host")
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return newSafeError(ErrInvalidInput, "server_url has an invalid port")
		}
	}
	return nil
}

func canonicalBasePath(u *url.URL) (string, error) {
	escaped := u.EscapedPath()
	lowerRaw := strings.ToLower(escaped)
	if strings.Contains(lowerRaw, "%2f") || strings.Contains(lowerRaw, "%5c") || strings.Contains(lowerRaw, "%2e") {
		return "", newSafeError(ErrInvalidInput, "server_url contains invalid encoded path segments")
	}
	if escaped == "" || escaped == "/" {
		return "", nil
	}
	if !strings.HasPrefix(escaped, "/") {
		return "", newSafeError(ErrInvalidInput, "server_url path is invalid")
	}
	trimmed := strings.TrimSuffix(strings.TrimPrefix(escaped, "/"), "/")
	if trimmed == "" {
		return "", nil
	}
	parts := strings.Split(trimmed, "/")
	out := make([]string, len(parts))
	for i, part := range parts {
		clean, err := canonicalBaseSegment(part)
		if err != nil {
			return "", err
		}
		out[i] = clean
	}
	return "/" + strings.Join(out, "/"), nil
}

func canonicalBaseSegment(part string) (string, error) {
	decoded, err := url.PathUnescape(part)
	if err != nil {
		return "", newSafeError(ErrInvalidInput, "server_url contains invalid encoded path segments")
	}
	if decoded == "" || decoded == "." || decoded == ".." {
		return "", newSafeError(ErrInvalidInput, "server_url contains invalid path segments")
	}
	if hasControlOrBackslash(decoded) {
		return "", newSafeError(ErrInvalidInput, "server_url contains invalid characters")
	}
	return url.PathEscape(decoded), nil
}

// ParseAllowedURLs parses ONSHELF_AUDIOBOOKSHELF_URLS into canonical deduplicated base URLs.
// An empty string returns an empty slice, disabling outbound connector requests.
func ParseAllowedURLs(rawEnv string) ([]string, error) {
	if strings.TrimSpace(rawEnv) == "" {
		return []string{}, nil
	}
	seen := make(map[string]struct{})
	out := make([]string, 0)
	for _, entry := range strings.Split(rawEnv, ",") {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		canon, err := CanonicalizeBaseURL(entry)
		if err != nil {
			return nil, fmt.Errorf("invalid URL in ONSHELF_AUDIOBOOKSHELF_URLS: %w", err)
		}
		if _, ok := seen[canon]; !ok {
			seen[canon] = struct{}{}
			out = append(out, canon)
		}
	}
	return out, nil
}

func escapeItemID(raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if id == "" || id == "." || id == ".." {
		return "", newSafeError(ErrInvalidInput, "invalid audiobookshelf item ID")
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f {
			return "", newSafeError(ErrInvalidInput, "invalid audiobookshelf item ID")
		}
	}
	return url.PathEscape(id), nil
}

// Client performs bounded, read-only requests against allowlisted Audiobookshelf servers.
type Client struct {
	allowed      []string
	allowedSet   map[string]struct{}
	httpClient   *http.Client
	maxBodyBytes int64
}

// NewClient constructs an allowlist-enforcing Audiobookshelf HTTP client that refuses redirects.
func NewClient(allowedURLs []string, baseHTTP *http.Client) (*Client, error) {
	canonList := make([]string, 0, len(allowedURLs))
	allowedSet := make(map[string]struct{}, len(allowedURLs))
	for _, raw := range allowedURLs {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		canon, err := CanonicalizeBaseURL(raw)
		if err != nil {
			return nil, err
		}
		if _, exists := allowedSet[canon]; !exists {
			allowedSet[canon] = struct{}{}
			canonList = append(canonList, canon)
		}
	}

	var hc http.Client
	if baseHTTP != nil {
		hc = *baseHTTP
	}
	if hc.Timeout <= 0 {
		hc.Timeout = defaultRequestTimeout
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error {
		return errRedirectRefused
	}

	return &Client{
		allowed:      canonList,
		allowedSet:   allowedSet,
		httpClient:   &hc,
		maxBodyBytes: maxJSONBodyBytes,
	}, nil
}

// AllowedURLs returns a copy of the canonical operator-approved server URLs.
func (c *Client) AllowedURLs() []string {
	return cloneStrings(c.allowed)
}

// ValidateBaseURL canonicalizes raw and verifies exact membership in the allowlist.
func (c *Client) ValidateBaseURL(raw string) (string, error) {
	canon, err := CanonicalizeBaseURL(raw)
	if err != nil {
		return "", err
	}
	if len(c.allowed) == 0 {
		return "", newSafeError(ErrUnavailable, "audiobookshelf connector is disabled")
	}
	if _, ok := c.allowedSet[canon]; !ok {
		return "", newSafeError(ErrDisallowedURL, "server_url is not in ONSHELF_AUDIOBOOKSHELF_URLS")
	}
	return canon, nil
}

// FetchMe calls GET /api/me and returns the authenticated upstream user ID and mediaProgress snapshot.
func (c *Client) FetchMe(ctx context.Context, serverURL, token string) (*MeResponse, error) {
	var me MeResponse
	if err := c.getJSON(ctx, serverURL, "/api/me", token, &me); err != nil {
		return nil, err
	}
	if strings.TrimSpace(me.ID) == "" {
		return nil, &UpstreamError{Message: "audiobookshelf returned invalid user profile"}
	}
	return &me, nil
}

// FetchItem calls GET /api/items/{id} with an escaped item ID.
func (c *Client) FetchItem(ctx context.Context, serverURL, token, itemID string) (*ItemResponse, error) {
	escaped, err := escapeItemID(itemID)
	if err != nil {
		return nil, err
	}
	var item ItemResponse
	if err := c.getJSON(ctx, serverURL, "/api/items/"+escaped, token, &item); err != nil {
		return nil, err
	}
	return &item, nil
}

func validateBearerToken(raw string) (string, error) {
	tok := strings.TrimSpace(raw)
	if tok == "" {
		return "", newSafeError(ErrInvalidInput, "audiobookshelf token is required")
	}
	for _, r := range tok {
		if r < 0x20 || r == 0x7f {
			return "", newSafeError(ErrInvalidInput, "audiobookshelf token contains invalid characters")
		}
	}
	return tok, nil
}

func (c *Client) getJSON(ctx context.Context, serverURL, endpointPath, token string, dst any) error {
	base, err := c.ValidateBaseURL(serverURL)
	if err != nil {
		return err
	}
	cleanToken, err := validateBearerToken(token)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+endpointPath, nil)
	if err != nil {
		return newSafeError(ErrInvalidInput, "failed to construct audiobookshelf request")
	}
	req.Header.Set("Authorization", "Bearer "+cleanToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return classifyTransportError(ctx, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return classifyStatusError(resp.StatusCode)
	}

	limit := c.maxBodyBytes
	if limit <= 0 {
		limit = maxJSONBodyBytes
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return classifyTransportError(ctx, err)
	}
	if int64(len(body)) > limit {
		return &UpstreamError{StatusCode: http.StatusOK, Message: "audiobookshelf response exceeded size limit"}
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return &UpstreamError{StatusCode: http.StatusOK, Message: "audiobookshelf returned invalid JSON response"}
	}
	return nil
}

func classifyTransportError(ctx context.Context, err error) error {
	if errors.Is(err, errRedirectRefused) {
		return &UpstreamError{Message: "audiobookshelf redirect refused; check server URL"}
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) || isTimeoutError(err) {
		return &UpstreamError{Message: "audiobookshelf request timed out"}
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	return &UpstreamError{Message: "audiobookshelf server unreachable"}
}

func isTimeoutError(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func classifyStatusError(code int) error {
	switch code {
	case http.StatusUnauthorized, http.StatusForbidden:
		return &UpstreamError{
			StatusCode: code,
			Message:    fmt.Sprintf("audiobookshelf token invalid or expired (HTTP %d)", code),
		}
	case http.StatusNotFound:
		return &UpstreamError{
			StatusCode: code,
			Message:    "audiobookshelf endpoint not found (HTTP 404)",
		}
	case http.StatusTooManyRequests:
		return &UpstreamError{
			StatusCode: code,
			Message:    "audiobookshelf rate limited request (HTTP 429)",
		}
	default:
		return &UpstreamError{
			StatusCode: code,
			Message:    fmt.Sprintf("audiobookshelf returned HTTP %d", code),
		}
	}
}

// MeResponse models the verified fields of GET /api/me in Audiobookshelf.
type MeResponse struct {
	ID            string          `json:"id"`
	Username      string          `json:"username"`
	MediaProgress []ProgressEntry `json:"mediaProgress"`
}

// ProgressEntry models an entry in user.mediaProgress from GET /api/me.
type ProgressEntry struct {
	ID                        string     `json:"id"`
	LibraryItemID             string     `json:"libraryItemId"`
	EpisodeID                 string     `json:"episodeId"`
	MediaItemType             string     `json:"mediaItemType"`
	Duration                  float64    `json:"duration"`
	Progress                  float64    `json:"progress"`
	CurrentTime               float64    `json:"currentTime"`
	IsFinished                bool       `json:"isFinished"`
	HideFromContinueListening bool       `json:"hideFromContinueListening"`
	EbookLocation             string     `json:"ebookLocation"`
	EbookProgress             float64    `json:"ebookProgress"`
	StartedAt                 *unixMilli `json:"startedAt"`
	FinishedAt                *unixMilli `json:"finishedAt"`
	LastUpdate                *unixMilli `json:"lastUpdate"`
}

type unixMilli int64

func (m *unixMilli) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if iv, err := strconv.ParseInt(string(trimmed), 10, 64); err == nil {
		*m = unixMilli(iv)
		return nil
	}
	fv, err := strconv.ParseFloat(string(trimmed), 64)
	if err != nil {
		return err
	}
	*m = unixMilli(math.Round(fv))
	return nil
}

func formatUnixMilliUTC(m *unixMilli) string {
	if m == nil || int64(*m) <= 0 {
		return ""
	}
	return time.UnixMilli(int64(*m)).UTC().Format(time.RFC3339)
}

// ItemResponse models the verified fields of GET /api/items/{id} in Audiobookshelf.
type ItemResponse struct {
	ID        string    `json:"id"`
	MediaType string    `json:"mediaType"`
	Media     ItemMedia `json:"media"`
}

type ItemMedia struct {
	Metadata      ItemMetadata      `json:"metadata"`
	Duration      float64           `json:"duration"`
	AudioFiles    []json.RawMessage `json:"audioFiles"`
	Tracks        []json.RawMessage `json:"tracks"`
	NumAudioFiles *int              `json:"numAudioFiles"`
	NumTracks     *int              `json:"numTracks"`
	EbookFile     json.RawMessage   `json:"ebookFile"`
	EbookFormat   string            `json:"ebookFormat"`
}

type ItemMetadata struct {
	Title      string        `json:"title"`
	AuthorName string        `json:"authorName"`
	Authors    []authorEntry `json:"authors"`
	ISBN       string        `json:"isbn"`
	ASIN       string        `json:"asin"`
}

type authorEntry struct {
	Name string
}

func (a *authorEntry) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '"' {
		return json.Unmarshal(trimmed, &a.Name)
	}
	var obj struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	a.Name = obj.Name
	return nil
}

// PrimaryAuthor extracts the primary author from media.metadata.authors or media.metadata.authorName.
func (it *ItemResponse) PrimaryAuthor() string {
	for _, a := range it.Media.Metadata.Authors {
		if name := strings.TrimSpace(a.Name); name != "" {
			return name
		}
	}
	if raw := strings.TrimSpace(it.Media.Metadata.AuthorName); raw != "" {
		first, _, _ := strings.Cut(raw, ",")
		return strings.TrimSpace(first)
	}
	return ""
}

// IsEbookOnly reports whether the library item has no audio content (ebook-only).
func (it *ItemResponse) IsEbookOnly(p ProgressEntry) bool {
	if it.hasAudio(p) {
		return false
	}
	hasEbook := hasNonNullJSON(it.Media.EbookFile) ||
		strings.TrimSpace(it.Media.EbookFormat) != "" ||
		strings.TrimSpace(p.EbookLocation) != "" ||
		p.EbookProgress > 0
	explicitEmptyAudio := it.Media.AudioFiles != nil ||
		it.Media.Tracks != nil ||
		it.Media.NumAudioFiles != nil ||
		it.Media.NumTracks != nil
	return hasEbook || explicitEmptyAudio
}

func (it *ItemResponse) hasAudio(p ProgressEntry) bool {
	if it.Media.Duration > 0 || p.Duration > 0 {
		return true
	}
	if len(it.Media.AudioFiles) > 0 || len(it.Media.Tracks) > 0 {
		return true
	}
	if it.Media.NumAudioFiles != nil && *it.Media.NumAudioFiles > 0 {
		return true
	}
	return it.Media.NumTracks != nil && *it.Media.NumTracks > 0
}

func hasNonNullJSON(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}
