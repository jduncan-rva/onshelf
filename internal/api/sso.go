package api

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
)

const (
	ssoAttemptCookieName = "onshelf_sso"
	ssoCookiePath        = "/api/v1/auth/sso"
	ssoAttemptTTL        = 10 * time.Minute
	ssoMaxAttempts       = 1024
)

// ssoAttempt is the server-side half of one pending sign-in. The browser only
// ever holds the state (via the provider redirect) and the binding cookie.
type ssoAttempt struct {
	browserHash  [sha256.Size]byte
	pkceVerifier string
	nonce        string
	expires      time.Time
}

// ssoAttempts is a bounded, expiring, in-memory store of pending sign-ins
// keyed by state. Entries are single-use.
type ssoAttempts struct {
	mu      sync.Mutex
	now     func() time.Time
	pending map[string]ssoAttempt
}

func newSSOAttempts() *ssoAttempts {
	return &ssoAttempts{now: time.Now, pending: make(map[string]ssoAttempt)}
}

// add stores a pending attempt and reports false when the store is full of
// unexpired attempts.
func (a *ssoAttempts) add(state string, attempt ssoAttempt) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if len(a.pending) >= ssoMaxAttempts {
		for k, v := range a.pending {
			if !v.expires.After(now) {
				delete(a.pending, k)
			}
		}
	}
	if len(a.pending) >= ssoMaxAttempts {
		return false
	}
	attempt.expires = now.Add(ssoAttemptTTL)
	a.pending[state] = attempt
	return true
}

// consume atomically removes the attempt for state, so a state can be redeemed
// at most once, and returns it only if it has not expired.
func (a *ssoAttempts) consume(state string) (ssoAttempt, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	attempt, ok := a.pending[state]
	delete(a.pending, state)
	return attempt, ok && attempt.expires.After(a.now())
}

func randomURLToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (s *Server) setSSOAttemptCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     ssoAttemptCookieName,
		Value:    value,
		Path:     ssoCookiePath,
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.cfg.CookieSecure,
	})
}

// ssoReady rejects SSO requests while SSO is disabled or before the initial
// local admin account exists.
func (s *Server) ssoReady(w http.ResponseWriter, r *http.Request) bool {
	if s.cfg.SSO == nil {
		redirectSSOError(w, r, "disabled", "sso is not enabled")
		return false
	}
	n, err := s.cfg.Auth.UserCount(r.Context())
	if err != nil {
		redirectSSOError(w, r, "failed", "count users: %v", err)
		return false
	}
	if n == 0 {
		redirectSSOError(w, r, "setup_required", "initial local setup must be completed before sso sign-in")
		return false
	}
	return true
}

func (s *Server) handleSSOStart(w http.ResponseWriter, r *http.Request) {
	if !s.ssoReady(w, r) {
		return
	}
	var tokens [4]string // state, browser binding, PKCE verifier, nonce
	for i := range tokens {
		tok, err := randomURLToken()
		if err != nil {
			redirectSSOError(w, r, "failed", "generate attempt token: %v", err)
			return
		}
		tokens[i] = tok
	}
	state, binding, pkceVerifier, nonce := tokens[0], tokens[1], tokens[2], tokens[3]

	target, err := s.cfg.SSO.AuthCodeURL(state, pkceVerifier, nonce)
	if err != nil {
		redirectSSOError(w, r, ssoErrorCode(err), "build authorization url: %v", err)
		return
	}
	attempt := ssoAttempt{browserHash: sha256.Sum256([]byte(binding)), pkceVerifier: pkceVerifier, nonce: nonce}
	if !s.ssoAttempts.add(state, attempt) {
		redirectSSOError(w, r, "busy", "too many pending sso sign-in attempts")
		return
	}
	s.setSSOAttemptCookie(w, binding, int(ssoAttemptTTL/time.Second))
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, target, http.StatusFound)
}

func (s *Server) handleSSOCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	s.setSSOAttemptCookie(w, "", -1)
	if !s.ssoReady(w, r) {
		return
	}

	q := r.URL.Query()
	attempt, ok := s.consumeSSOAttempt(r, q.Get("state"))
	if !ok {
		redirectSSOError(w, r, "expired", "invalid or expired sso sign-in attempt")
		return
	}
	if q.Get("error") != "" {
		redirectSSOError(w, r, "cancelled", "provider did not complete sign-in")
		return
	}
	code := q.Get("code")
	if code == "" {
		redirectSSOError(w, r, "expired", "callback missing authorization code")
		return
	}

	identity, err := s.cfg.SSO.Exchange(r.Context(), code, attempt.pkceVerifier, attempt.nonce)
	if err != nil {
		redirectSSOError(w, r, ssoErrorCode(err), "exchange failed: %v", err)
		return
	}
	u, err := s.cfg.Auth.ResolveSSOIdentity(r.Context(), identity, s.cfg.SSO.Policy())
	if err != nil {
		redirectSSOError(w, r, ssoErrorCode(err), "resolve identity failed: %v", err)
		return
	}
	tok, exp, err := s.cfg.Auth.CreateSession(r.Context(), u.ID)
	if err != nil {
		redirectSSOError(w, r, ssoErrorCode(err), "create session failed: %v", err)
		return
	}
	s.setSessionCookie(w, tok, exp)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// consumeSSOAttempt redeems the pending attempt for state and checks that the
// callback comes from the browser that started it.
func (s *Server) consumeSSOAttempt(r *http.Request, state string) (ssoAttempt, bool) {
	if state == "" {
		return ssoAttempt{}, false
	}
	attempt, ok := s.ssoAttempts.consume(state)
	if !ok {
		return ssoAttempt{}, false
	}
	cookie, err := r.Cookie(ssoAttemptCookieName)
	if err != nil {
		return ssoAttempt{}, false
	}
	got := sha256.Sum256([]byte(cookie.Value))
	if subtle.ConstantTimeCompare(got[:], attempt.browserHash[:]) != 1 {
		return ssoAttempt{}, false
	}
	return attempt, true
}

func ssoErrorCode(err error) string {
	switch {
	case errors.Is(err, auth.ErrSSOUpstream):
		return "provider"
	case errors.Is(err, auth.ErrSSOInvalidIdentity):
		return "rejected"
	case errors.Is(err, auth.ErrSSONotPermitted):
		return "not_permitted"
	default:
		return "failed"
	}
}

// redirectSSOError logs the detailed cause server-side and redirects the browser
// to the SPA with a stable contract error code, never carrying provider
// payloads, codes or tokens.
func redirectSSOError(w http.ResponseWriter, r *http.Request, code, format string, args ...any) {
	log.Printf("sso: "+format+" (code=%s)", append(args, code)...)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/?sso_error="+code, http.StatusSeeOther)
}
