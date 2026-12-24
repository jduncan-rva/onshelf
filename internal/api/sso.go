package api

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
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
	ssoMaxSpent          = 1024
)

// ssoAttempt is one pending sign-in. It lives only in the browser, sealed in
// the HttpOnly attempt cookie; State doubles as the attempt ID.
type ssoAttempt struct {
	State        string `json:"s"`
	PKCEVerifier string `json:"v"`
	Nonce        string `json:"n"`
	Expires      int64  `json:"e"` // unix seconds
}

// ssoAttempts seals pending sign-ins under a process-random key (so a restart
// invalidates them) and remembers successfully exchanged attempts so a sealed
// cookie is redeemed at most once. Only successful code exchanges add to the
// spent set, so anonymous start floods hold no server-side state.
type ssoAttempts struct {
	aead  cipher.AEAD
	mu    sync.Mutex
	now   func() time.Time
	spent map[string]time.Time
}

func newSSOAttempts() *ssoAttempts {
	key := make([]byte, 32)
	_, _ = rand.Read(key) // never fails; crashes the program on entropy failure
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(fmt.Sprintf("sso attempt cipher: %v", err))
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		panic(fmt.Sprintf("sso attempt cipher: %v", err))
	}
	return &ssoAttempts{aead: aead, now: time.Now, spent: make(map[string]time.Time)}
}

// seal stamps the expiry and returns the cookie value for attempt.
func (a *ssoAttempts) seal(attempt ssoAttempt) (string, error) {
	attempt.Expires = a.now().Add(ssoAttemptTTL).Unix()
	plain, err := json.Marshal(attempt)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, a.aead.NonceSize())
	_, _ = rand.Read(nonce)
	return base64.RawURLEncoding.EncodeToString(a.aead.Seal(nonce, nonce, plain, []byte(ssoAttemptCookieName))), nil
}

// open authenticates a sealed cookie value and checks it belongs to state,
// has not expired and has not already been redeemed.
func (a *ssoAttempts) open(value, state string) (ssoAttempt, error) {
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(raw) < a.aead.NonceSize() {
		return ssoAttempt{}, errors.New("malformed attempt cookie")
	}
	n := a.aead.NonceSize()
	plain, err := a.aead.Open(nil, raw[:n], raw[n:], []byte(ssoAttemptCookieName))
	if err != nil {
		return ssoAttempt{}, errors.New("attempt cookie failed authentication")
	}
	var attempt ssoAttempt
	if err := json.Unmarshal(plain, &attempt); err != nil {
		return ssoAttempt{}, fmt.Errorf("decode attempt cookie: %w", err)
	}
	if state == "" || subtle.ConstantTimeCompare([]byte(state), []byte(attempt.State)) != 1 {
		return ssoAttempt{}, errors.New("state does not match attempt cookie")
	}
	now := a.now()
	if now.Unix() >= attempt.Expires {
		return ssoAttempt{}, errors.New("attempt expired")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if exp, ok := a.spent[attempt.State]; ok && exp.After(now) {
		return ssoAttempt{}, errors.New("attempt already redeemed")
	}
	return attempt, nil
}

// spend records a successfully exchanged attempt and reports false if it was
// already spent (a concurrent replay). The set stays bounded: expired entries
// are pruned and, if still full, the soonest-expiring one is evicted.
func (a *ssoAttempts) spend(attempt ssoAttempt) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if exp, ok := a.spent[attempt.State]; ok && exp.After(now) {
		return false
	}
	if len(a.spent) >= ssoMaxSpent {
		var oldest string
		for k, exp := range a.spent {
			if !exp.After(now) {
				delete(a.spent, k)
			} else if oldest == "" || exp.Before(a.spent[oldest]) {
				oldest = k
			}
		}
		if len(a.spent) >= ssoMaxSpent {
			delete(a.spent, oldest)
		}
	}
	a.spent[attempt.State] = time.Unix(attempt.Expires, 0)
	return true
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
	var tokens [3]string // state, PKCE verifier, nonce
	for i := range tokens {
		tok, err := randomURLToken()
		if err != nil {
			redirectSSOError(w, r, "failed", "generate attempt token: %v", err)
			return
		}
		tokens[i] = tok
	}
	attempt := ssoAttempt{State: tokens[0], PKCEVerifier: tokens[1], Nonce: tokens[2]}

	target, err := s.cfg.SSO.AuthCodeURL(attempt.State, attempt.PKCEVerifier, attempt.Nonce)
	if err != nil {
		redirectSSOError(w, r, ssoErrorCode(err), "build authorization url: %v", err)
		return
	}
	sealed, err := s.ssoAttempts.seal(attempt)
	if err != nil {
		redirectSSOError(w, r, "failed", "seal attempt: %v", err)
		return
	}
	s.setSSOAttemptCookie(w, sealed, int(ssoAttemptTTL/time.Second))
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
	cookie, err := r.Cookie(ssoAttemptCookieName)
	if err != nil {
		redirectSSOError(w, r, "expired", "callback without sso attempt cookie")
		return
	}
	attempt, err := s.ssoAttempts.open(cookie.Value, q.Get("state"))
	if err != nil {
		redirectSSOError(w, r, "expired", "invalid sso sign-in attempt: %v", err)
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

	identity, err := s.cfg.SSO.Exchange(r.Context(), code, attempt.PKCEVerifier, attempt.Nonce)
	if err != nil {
		redirectSSOError(w, r, ssoErrorCode(err), "exchange failed: %v", err)
		return
	}
	if !s.ssoAttempts.spend(attempt) {
		redirectSSOError(w, r, "expired", "sso sign-in attempt already redeemed")
		return
	}
	u, err := s.cfg.Auth.ResolveSSOIdentity(r.Context(), identity, s.cfg.SSO.Policy())
	if err != nil {
		redirectSSOError(w, r, ssoErrorCode(err), "resolve identity failed: %v", err)
		return
	}
	if err := s.revokePresentedSession(r); err != nil {
		redirectSSOError(w, r, "failed", "%v", err)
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
