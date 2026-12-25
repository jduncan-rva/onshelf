package openwarnings

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
)

const (
	maxRedirects    = 5
	requestTimeout  = 10 * time.Minute
	manifestTimeout = 30 * time.Second
	userAgent       = "OnShelf OpenWarnings sync"
)

// mirrorAddr guards an operator-configured mirror: self-hosted/LAN hosts are allowed, but
// link-local (cloud metadata), unspecified and multicast destinations are always refused.
func mirrorAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	return addr.IsValid() && !addr.IsUnspecified() && !addr.IsLinkLocalUnicast() &&
		!addr.IsLinkLocalMulticast() && !addr.IsInterfaceLocalMulticast() && !addr.IsMulticast()
}

// parseBaseURL validates the release base URL. The default public URL must be HTTPS; an operator
// override may be http(s) on any non-link-local host and may carry mirror credentials.
func parseBaseURL(raw string, custom bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("OpenWarnings base URL is malformed")
	}
	if u.Scheme != "https" && (!custom || u.Scheme != "http") {
		return nil, fmt.Errorf("OpenWarnings base URL scheme %q not allowed", u.Scheme)
	}
	if u.Hostname() == "" || u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("OpenWarnings base URL %s must be an absolute URL without query or fragment", redactURL(u))
	}
	allowed := library.PublicCoverAddr
	if custom {
		allowed = mirrorAddr
	}
	if addr, err := netip.ParseAddr(u.Hostname()); err == nil && !allowed(addr) {
		return nil, fmt.Errorf("OpenWarnings base URL address %s not allowed", addr)
	}
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	return u, nil
}

// originRouter sends requests for the configured base origin through the base transport and
// everything else (cross-origin redirects, e.g. GitHub release CDN hops) through the
// public-only transport, which additionally requires HTTPS.
type originRouter struct {
	origin string
	base   http.RoundTripper
	public http.RoundTripper
}

func (r originRouter) RoundTrip(req *http.Request) (*http.Response, error) {
	if originOf(req.URL) == r.origin {
		return r.base.RoundTrip(req)
	}
	if req.URL.Scheme != "https" {
		return nil, fmt.Errorf("cross-origin request to %s must use https", redactURL(req.URL))
	}
	return r.public.RoundTrip(req)
}

func originOf(u *url.URL) string {
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

// newHTTPClient builds the release client. override, when non-nil, replaces both guarded
// transports (tests); the scheme and redirect policy still apply.
func newHTTPClient(base *url.URL, custom bool, override http.RoundTripper) *http.Client {
	public := http.RoundTripper(metadata.NewGuardedTransport(library.PublicCoverAddr))
	baseRT := public
	if custom {
		baseRT = metadata.NewGuardedTransport(mirrorAddr)
	}
	if override != nil {
		public, baseRT = override, override
	}
	return &http.Client{
		Timeout:       requestTimeout,
		Transport:     originRouter{origin: originOf(base), base: baseRT, public: public},
		CheckRedirect: checkRedirect,
	}
}

// checkRedirect caps hops, refuses HTTPS->HTTP downgrades, and never forwards credentials.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return errors.New("too many OpenWarnings redirects")
	}
	if via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme != "https" {
		return fmt.Errorf("refusing https to %s downgrade redirect", req.URL.Scheme)
	}
	req.URL.User = nil
	for _, h := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
		req.Header.Del(h)
	}
	return nil
}

// fetcher downloads release artifacts relative to the base URL.
type fetcher struct {
	base   *url.URL
	client *http.Client
}

func (f *fetcher) open(ctx context.Context, name string) (*http.Response, error) {
	target := f.base.JoinPath(name)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("build request for %s: %w", name, err)
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", name, redactErr(err))
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("fetch %s: unexpected HTTP %d", name, resp.StatusCode)
	}
	return resp, nil
}

// fetchManifest downloads manifest.json under a short timeout and a 1 MiB cap.
func (f *fetcher) fetchManifest(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, manifestTimeout)
	defer cancel()
	resp, err := f.open(ctx, artifactManifest)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", artifactManifest, redactErr(err))
	}
	if len(data) > maxManifestBytes {
		return nil, fmt.Errorf("%s exceeds %d bytes", artifactManifest, maxManifestBytes)
	}
	return data, nil
}

// download streams one artifact into path, verifying its exact size and SHA-256.
func (f *fetcher) download(ctx context.Context, a Artifact, path string) error {
	resp, err := f.open(ctx, a.Name)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := writeVerified(path, resp.Body, a); err != nil {
		return fmt.Errorf("download %s: %w", a.Name, err)
	}
	return nil
}

// decompress gunzips src into dst. When the manifest lists the decompressed database (want),
// its exact size and SHA-256 are enforced; otherwise output is capped at maxSQLiteBytes.
func decompress(src, dst string, want *Artifact) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	zr, err := gzip.NewReader(in)
	if err != nil {
		return fmt.Errorf("decompress %s: %w", artifactSQLiteGz, err)
	}
	defer zr.Close()
	if want != nil {
		err = writeVerified(dst, zr, *want)
	} else {
		_, err = writeLimited(dst, zr, maxSQLiteBytes, false)
	}
	if err != nil {
		return fmt.Errorf("decompress %s: %w", artifactSQLiteGz, err)
	}
	return nil
}

func writeVerified(path string, r io.Reader, a Artifact) error {
	sum, err := writeLimited(path, r, a.SizeBytes, true)
	if err != nil {
		return err
	}
	if sum != a.SHA256 {
		return fmt.Errorf("%s sha256 mismatch", a.Name)
	}
	return nil
}

// writeLimited copies at most limit bytes into a new file and returns the hex SHA-256. When exact
// is set the stream must be exactly limit bytes; otherwise it must not exceed limit.
func writeLimited(path string, r io.Reader, limit int64, exact bool) (string, error) {
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(r, limit+1))
	if err := errors.Join(redactErr(copyErr), out.Close()); err != nil {
		return "", err
	}
	if n > limit || (exact && n != limit) {
		return "", fmt.Errorf("size mismatch: got %d bytes, want %d", n, limit)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// redactErr strips credentials and query strings from URLs embedded in net/http errors.
func redactErr(err error) error {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	if u, perr := url.Parse(ue.URL); perr == nil {
		return fmt.Errorf("%s %s: %w", ue.Op, redactURL(u), ue.Err)
	}
	return fmt.Errorf("%s: %w", ue.Op, ue.Err)
}
