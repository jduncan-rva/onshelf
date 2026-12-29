package version

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultReleaseBaseURL = "https://api.github.com"
	latestReleasePath     = "/repos/jduncan-rva/onshelf/releases/latest"
	releasePagePrefix     = "https://github.com/jduncan-rva/onshelf/releases/tag/"
	defaultReleaseTimeout = 5 * time.Second
	maxReleaseBodyBytes   = int64(1 << 20)
	releaseUserAgent      = "OnShelf (https://github.com/jduncan-rva/onshelf)"
)

// ErrDevBuild is returned when checking for updates on a dev or empty-version build.
var ErrDevBuild = errors.New("update checks are disabled on development builds")

// UpstreamError wraps a failed GitHub release check with a concise, redacted
// message safe for HTTP clients while preserving the underlying cause for logs.
type UpstreamError struct {
	Message string
	Cause   error
}

func (e *UpstreamError) Error() string {
	if e.Cause != nil {
		return e.Message + ": " + e.Cause.Error()
	}
	return e.Message
}

func (e *UpstreamError) Unwrap() error { return e.Cause }

// ReleaseCheckResult describes the live result of checking GitHub's latest public release.
type ReleaseCheckResult struct {
	Tag             string `json:"tag"`
	URL             string `json:"url"`
	UpdateAvailable bool   `json:"update_available"`
}

// ReleaseChecker performs direct, uncached checks against GitHub's latest public
// release for jduncan-rva/onshelf.
type ReleaseChecker struct {
	apiURL  string
	client  *http.Client
	current func() Info
}

// NewReleaseChecker returns a checker configured with the production GitHub
// endpoint and a bounded no-redirect HTTP client.
func NewReleaseChecker() *ReleaseChecker {
	return newReleaseChecker(defaultReleaseBaseURL, defaultReleaseHTTPClient(), Current)
}

// NewReleaseCheckerForTest returns a checker with injectable base URL, HTTP
// client, and running-version function for tests.
func NewReleaseCheckerForTest(baseURL string, client *http.Client, current func() Info) *ReleaseChecker {
	return newReleaseChecker(baseURL, client, current)
}

func newReleaseChecker(baseURL string, client *http.Client, current func() Info) *ReleaseChecker {
	if baseURL == "" {
		baseURL = defaultReleaseBaseURL
	}
	if client == nil {
		client = defaultReleaseHTTPClient()
	}
	if current == nil {
		current = Current
	}
	return &ReleaseChecker{
		apiURL:  strings.TrimRight(baseURL, "/") + latestReleasePath,
		client:  client,
		current: current,
	}
}

func defaultReleaseHTTPClient() *http.Client {
	return &http.Client{
		Timeout: defaultReleaseTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Current returns the running build info without making any outbound request.
func (c *ReleaseChecker) Current() Info {
	return c.current()
}

// Check performs one direct live lookup of GitHub's latest public release tag.
// Dev and empty-version builds return ErrDevBuild without calling GitHub.
func (c *ReleaseChecker) Check(ctx context.Context) (ReleaseCheckResult, error) {
	info := c.current()
	if info.Version == "" || info.Version == "dev" {
		return ReleaseCheckResult{}, ErrDevBuild
	}
	latest, err := c.fetchLatest(ctx)
	if err != nil {
		return ReleaseCheckResult{}, err
	}
	return ReleaseCheckResult{
		Tag:             latest,
		URL:             releasePagePrefix + url.PathEscape(latest),
		UpdateAvailable: latest != info.Version,
	}, nil
}

func (c *ReleaseChecker) fetchLatest(ctx context.Context) (string, error) {
	timeout := defaultReleaseTimeout
	if c.client.Timeout > 0 {
		timeout = c.client.Timeout
	}
	fetchCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, c.apiURL, nil)
	if err != nil {
		return "", &UpstreamError{Message: "GitHub release check request failed", Cause: err}
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", releaseUserAgent)

	resp, err := c.client.Do(req)
	if err != nil {
		return "", upstreamIOError(err, "could not reach GitHub releases")
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", &UpstreamError{Message: fmt.Sprintf("GitHub releases returned HTTP %d", resp.StatusCode)}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReleaseBodyBytes+1))
	if err != nil {
		return "", upstreamIOError(err, "failed to read GitHub release response")
	}
	if int64(len(raw)) > maxReleaseBodyBytes {
		return "", &UpstreamError{Message: "GitHub release response exceeded size limit"}
	}
	var release struct {
		TagName string `json:"tag_name"`
	}
	if err := json.Unmarshal(raw, &release); err != nil {
		return "", &UpstreamError{Message: "GitHub release response was invalid JSON", Cause: err}
	}
	if strings.TrimSpace(release.TagName) == "" {
		return "", &UpstreamError{Message: "GitHub release response missing tag_name"}
	}
	return release.TagName, nil
}

func upstreamIOError(err error, fallback string) *UpstreamError {
	msg := fallback
	if errors.Is(err, context.DeadlineExceeded) {
		msg = "GitHub release check timed out"
	}
	return &UpstreamError{Message: msg, Cause: err}
}
