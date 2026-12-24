package api

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	authFailureWindow   = 15 * time.Minute
	authAccountFailures = 5   // per normalized email or user id per window
	authClientFailures  = 100 // per client address per window
	authMaxTracked      = 4096
	authMaxConcurrent   = 4 // concurrent bcrypt-bound credential checks

	authThrottledMessage = "Too many failed attempts. Please wait a few minutes and try again."
)

// failureWindow counts failures in a fixed window that ends at reset.
type failureWindow struct {
	count int
	reset time.Time
}

// failureCounter is a bounded map of fixed-window failure counts.
type failureCounter struct {
	limit   int
	windows map[string]failureWindow
}

// retryAfter returns how long key stays throttled, or 0 when it may proceed.
func (c *failureCounter) retryAfter(key string, now time.Time) time.Duration {
	f, ok := c.windows[key]
	if !ok || !f.reset.After(now) || f.count < c.limit {
		return 0
	}
	return f.reset.Sub(now)
}

func (c *failureCounter) fail(key string, now time.Time) {
	f, ok := c.windows[key]
	if !ok || !f.reset.After(now) {
		c.makeRoom(now)
		f = failureWindow{reset: now.Add(authFailureWindow)}
	}
	f.count++
	c.windows[key] = f
}

// makeRoom keeps the map bounded: it prunes expired windows and, if still
// full, evicts the window closest to expiry.
func (c *failureCounter) makeRoom(now time.Time) {
	if len(c.windows) < authMaxTracked {
		return
	}
	var oldest string
	var oldestReset time.Time
	for k, f := range c.windows {
		if !f.reset.After(now) {
			delete(c.windows, k)
		} else if oldest == "" || f.reset.Before(oldestReset) {
			oldest, oldestReset = k, f.reset
		}
	}
	if len(c.windows) >= authMaxTracked {
		delete(c.windows, oldest)
	}
}

// authLimiter throttles failed credential checks per account and per client
// and caps concurrent bcrypt work. Successful checks consume no budget.
type authLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	account failureCounter
	client  failureCounter
	sem     chan struct{}
}

func newAuthLimiter() *authLimiter {
	return &authLimiter{
		now:     time.Now,
		account: failureCounter{limit: authAccountFailures, windows: make(map[string]failureWindow)},
		client:  failureCounter{limit: authClientFailures, windows: make(map[string]failureWindow)},
		sem:     make(chan struct{}, authMaxConcurrent),
	}
}

// allow answers 429 with Retry-After and reports false while either the
// account or the client has exhausted its failure budget.
func (l *authLimiter) allow(w http.ResponseWriter, account, client string) bool {
	l.mu.Lock()
	now := l.now()
	wait := max(l.account.retryAfter(account, now), l.client.retryAfter(client, now))
	l.mu.Unlock()
	if wait == 0 {
		return true
	}
	w.Header().Set("Retry-After", strconv.Itoa(int((wait+time.Second-1)/time.Second)))
	writeErr(w, http.StatusTooManyRequests, authThrottledMessage)
	return false
}

func (l *authLimiter) fail(account, client string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.account.fail(account, now)
	l.client.fail(client, now)
}

// succeed resets the account counter; the client counter is kept so an
// attacker cannot clear it by signing in to an account of their own.
func (l *authLimiter) succeed(account string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.account.windows, account)
}

// acquire waits for a bcrypt slot; it reports false if ctx ends first.
func (l *authLimiter) acquire(ctx context.Context) (release func(), ok bool) {
	select {
	case l.sem <- struct{}{}:
		return func() { <-l.sem }, true
	case <-ctx.Done():
		return nil, false
	}
}

// clientAddr identifies the client by its peer address. Only a loopback peer
// (the local reverse proxy) is trusted to report the client via the rightmost
// X-Forwarded-For entry.
func clientAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil || !peer.IsLoopback() {
		return host
	}
	values := r.Header.Values("X-Forwarded-For")
	if len(values) == 0 {
		return host
	}
	entries := strings.Split(values[len(values)-1], ",")
	if fwd, err := netip.ParseAddr(strings.TrimSpace(entries[len(entries)-1])); err == nil {
		return fwd.Unmap().String()
	}
	return host
}
