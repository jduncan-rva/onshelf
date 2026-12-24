package metadata

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"

	"github.com/jduncan-rva/onshelf/internal/library"
)

const maxCoverRedirects = 5

// newCoverClient builds the client for user/provider-derived cover URLs. Every connection is
// checked against allowed after DNS resolution, and every redirect target is re-validated, so
// hostnames resolving to (or redirecting toward) prohibited addresses are refused. No proxy is
// used so the dialed address is the real destination.
func newCoverClient(allowed func(netip.Addr) bool) *http.Client {
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: newGuardedTransport(allowed),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxCoverRedirects {
				return errors.New("too many cover redirects")
			}
			_, err := library.CheckCoverURL(req.URL.String(), allowed)
			return err
		},
	}
}

// newGuardedTransport dials only addresses accepted by allowed (checked after DNS resolution) and uses no proxy.
func newGuardedTransport(allowed func(netip.Addr) bool) *http.Transport {
	dialer := &net.Dialer{
		Timeout: 5 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return fmt.Errorf("cover dial address %q: %w", address, err)
			}
			if !allowed(ap.Addr()) {
				return fmt.Errorf("cover destination %s not allowed", ap.Addr())
			}
			return nil
		},
	}
	return &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 8 * time.Second,
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
	}
}
