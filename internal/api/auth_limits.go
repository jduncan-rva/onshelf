package api

import (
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

// reserve counts one failure for key and returns the reset of its window.
func (c *failureCounter) reserve(key string, now time.Time) time.Time {
	f, ok := c.windows[key]
	if !ok || !f.reset.After(now) {
		c.makeRoom(now)
		f = failureWindow{reset: now.Add(authFailureWindow)}
	}
	f.count++
	c.windows[key] = f
	return f.reset
}

// refund returns a reservation made by reserve, unless its window has since
// expired or been evicted.
func (c *failureCounter) refund(key string, reset time.Time) {
	if f, ok := c.windows[key]; ok && f.reset.Equal(reset) && f.count > 0 {
		f.count--
		c.windows[key] = f
	}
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
// and caps concurrent bcrypt work. Every admitted check reserves a failure in
// both budgets before verifying, so concurrent attempts cannot overrun them;
// successful checks refund their reservation.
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

// wait returns how long account or client stays throttled; l.mu must be held.
func (l *authLimiter) wait(account, client string, now time.Time) time.Duration {
	return max(l.account.retryAfter(account, now), l.client.retryAfter(client, now))
}

// begin admits one credential check for account from r's client. It answers
// 429 with Retry-After and reports false while either budget is exhausted, and
// reports false without a response if r's context ends while waiting for a
// bcrypt slot. On admission it holds a bcrypt slot and a reservation in both
// budgets; the caller must call finish once with the check's outcome. A
// credential failure keeps the reservation, success refunds the client slot
// and resets the account, and any other error refunds both.
func (l *authLimiter) begin(w http.ResponseWriter, r *http.Request, account string) (finish func(err error, credFailure bool), ok bool) {
	client := clientAddr(r)
	l.mu.Lock()
	wait := l.wait(account, client, l.now())
	l.mu.Unlock()
	if wait > 0 {
		writeThrottled(w, wait)
		return nil, false
	}
	select {
	case l.sem <- struct{}{}:
	case <-r.Context().Done():
		return nil, false
	}
	l.mu.Lock()
	now := l.now()
	wait = l.wait(account, client, now)
	var accountReset, clientReset time.Time
	if wait == 0 {
		accountReset = l.account.reserve(account, now)
		clientReset = l.client.reserve(client, now)
	}
	l.mu.Unlock()
	if wait > 0 {
		<-l.sem
		writeThrottled(w, wait)
		return nil, false
	}
	return func(err error, credFailure bool) {
		defer func() { <-l.sem }()
		if credFailure {
			return
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		// The client reservation is refunded but never cleared, so an
		// attacker cannot reset it by signing in to an account of their own.
		l.client.refund(client, clientReset)
		if err == nil {
			delete(l.account.windows, account)
		} else {
			l.account.refund(account, accountReset)
		}
	}, true
}

func writeThrottled(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(int((wait+time.Second-1)/time.Second)))
	writeErr(w, http.StatusTooManyRequests, authThrottledMessage)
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
