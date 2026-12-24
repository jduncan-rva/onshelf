package version

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	defaultReleaseBaseURL = "https://api.github.com"
	latestReleasePath     = "/repos/jduncan-rva/onshelf/releases/latest"
	releasePagePrefix     = "https://github.com/jduncan-rva/onshelf/releases/tag/"
	defaultReleaseTimeout = 5 * time.Second
	maxReleaseBodyBytes   = int64(1 << 20)
	defaultSuccessTTL     = 6 * time.Hour
	defaultFailureTTL     = 10 * time.Minute
	releaseUserAgent      = "OnShelf (https://github.com/jduncan-rva/onshelf)"
)

// ReleaseUpdate describes a newer public GitHub release.
type ReleaseUpdate struct {
	Tag string `json:"tag"`
	URL string `json:"url"`
}

// Status combines the running build info with an optional newer release.
type Status struct {
	Info
	Update *ReleaseUpdate `json:"update"`
}

type inflightRelease struct {
	done chan struct{}
	tag  string
}

// ReleaseChecker checks GitHub's latest public release for jduncan-rva/onshelf
// and caches both successes and failures in memory.
type ReleaseChecker struct {
	apiURL     string
	client     *http.Client
	successTTL time.Duration
	failureTTL time.Duration
	now        func() time.Time
	current    func() Info

	mu        sync.Mutex
	cachedTag string
	cached    bool
	expiresAt time.Time
	inflight  *inflightRelease
}

// NewReleaseChecker returns a checker configured with the production GitHub
// endpoint, bounded no-redirect HTTP client, and default cache TTLs.
func NewReleaseChecker() *ReleaseChecker {
	return newReleaseChecker(
		defaultReleaseBaseURL,
		defaultReleaseHTTPClient(),
		defaultSuccessTTL,
		defaultFailureTTL,
		time.Now,
		Current,
	)
}

// NewReleaseCheckerForTest returns a checker with injectable base URL, HTTP
// client, and running-version function for tests.
func NewReleaseCheckerForTest(baseURL string, client *http.Client, current func() Info) *ReleaseChecker {
	return newReleaseChecker(baseURL, client, defaultSuccessTTL, defaultFailureTTL, time.Now, current)
}

func newReleaseChecker(
	baseURL string,
	client *http.Client,
	successTTL, failureTTL time.Duration,
	now func() time.Time,
	current func() Info,
) *ReleaseChecker {
	if baseURL == "" {
		baseURL = defaultReleaseBaseURL
	}
	if client == nil {
		client = defaultReleaseHTTPClient()
	}
	if now == nil {
		now = time.Now
	}
	if current == nil {
		current = Current
	}
	return &ReleaseChecker{
		apiURL:     strings.TrimRight(baseURL, "/") + latestReleasePath,
		client:     client,
		successTTL: successTTL,
		failureTTL: failureTTL,
		now:        now,
		current:    current,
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

// Check returns the running version and, when running a stamped build whose
// version differs from the latest cached GitHub release tag, the update link.
// Dev builds skip upstream checks and always return Update == nil.
func (c *ReleaseChecker) Check(ctx context.Context) Status {
	info := c.current()
	status := Status{Info: info}
	if info.Version == "" || info.Version == "dev" {
		return status
	}
	latest := c.latestTag(ctx)
	if latest != "" && latest != info.Version {
		status.Update = &ReleaseUpdate{
			Tag: latest,
			URL: releasePagePrefix + url.PathEscape(latest),
		}
	}
	return status
}

func (c *ReleaseChecker) latestTag(ctx context.Context) string {
	now := c.now()

	c.mu.Lock()
	if c.cached && now.Before(c.expiresAt) {
		tag := c.cachedTag
		c.mu.Unlock()
		return tag
	}
	if call := c.inflight; call != nil {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.tag
		case <-ctx.Done():
			return ""
		}
	}
	if ctx.Err() != nil {
		c.mu.Unlock()
		return ""
	}
	call := &inflightRelease{done: make(chan struct{})}
	c.inflight = call
	c.mu.Unlock()

	tag, ok := c.fetchLatest(ctx)
	ttl := c.failureTTL
	if ok {
		ttl = c.successTTL
	}

	c.mu.Lock()
	call.tag = tag
	c.cachedTag = tag
	c.cached = true
	c.expiresAt = c.now().Add(ttl)
	c.inflight = nil
	close(call.done)
	c.mu.Unlock()
	return tag
}

func (c *ReleaseChecker) fetchLatest(ctx context.Context) (string, bool) {
	timeout := defaultReleaseTimeout
	if c.client.Timeout > 0 {
		timeout = c.client.Timeout
	}
	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, c.apiURL, nil)
	if err != nil {
		log.Printf("version: build release check request: %v", err)
		return "", false
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", releaseUserAgent)

	resp, err := c.client.Do(req)
	if err != nil {
		log.Printf("version: fetch latest release: %v", err)
		return "", false
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		log.Printf("version: latest release returned HTTP %d", resp.StatusCode)
		return "", false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReleaseBodyBytes+1))
	if err != nil {
		log.Printf("version: read latest release response: %v", err)
		return "", false
	}
	if int64(len(raw)) > maxReleaseBodyBytes {
		log.Printf("version: latest release response exceeded %d bytes", maxReleaseBodyBytes)
		return "", false
	}
	var release struct {
		TagName string `json:"tag_name"`
	}
	if err := json.Unmarshal(raw, &release); err != nil {
		log.Printf("version: decode latest release: %v", err)
		return "", false
	}
	if strings.TrimSpace(release.TagName) == "" {
		log.Printf("version: latest release response missing tag_name")
		return "", false
	}
	return release.TagName, true
}
