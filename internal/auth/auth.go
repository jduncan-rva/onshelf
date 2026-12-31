package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jduncan-rva/onshelf/internal/db"
	"golang.org/x/crypto/bcrypt"
)

const (
	SessionCookieName = "onshelf_session"
	sessionTTL        = 30 * 24 * time.Hour
	apiKeyPrefix      = "onshelf_"
)

var (
	ErrUnauthorized    = errors.New("unauthorized")
	ErrNotFound        = errors.New("not found")
	ErrAlreadySetUp    = errors.New("initial admin account already exists")
	ErrEmailTaken      = errors.New("email already in use")
	ErrInvalidInput    = errors.New("invalid input")
	ErrWrongPassword   = errors.New("current password is incorrect")
	ErrPasswordChanged = errors.New("password changed concurrently")
	ErrInvalidCreds    = errors.New("invalid email or password")
)

type User struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	CreatedAt   int64  `json:"created_at"`
	HasPassword bool   `json:"has_password"`
}

type APIKey struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Prefix     string `json:"prefix"`
	LastUsedAt *int64 `json:"last_used_at,omitempty"`
	CreatedAt  int64  `json:"created_at"`
}

type Store struct {
	db              *sql.DB
	familyID        string
	now             func() time.Time
	logf            func(format string, args ...any)
	comparePassword func(hashedPassword, password []byte) error
}

func NewStore(conn *sql.DB) *Store {
	return &Store{db: conn, now: time.Now, logf: log.Printf, comparePassword: bcrypt.CompareHashAndPassword}
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func randomToken(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (s *Store) UserCount(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM users`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count users: %w", err)
	}
	return n, nil
}

func hashPassword(pw string) (string, error) {
	if len(pw) < 8 {
		return "", fmt.Errorf("%w: password must be at least 8 characters", ErrInvalidInput)
	}
	if len(pw) > 72 {
		return "", fmt.Errorf("%w: password must be at most 72 bytes", ErrInvalidInput)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("hash password: %w", err)
	}
	return string(hash), nil
}

func prepareNewUser(email, displayName, password, role string, now int64) (*User, string, error) {
	email = strings.TrimSpace(strings.ToLower(email))
	displayName = strings.TrimSpace(displayName)
	if email == "" || !strings.Contains(email, "@") {
		return nil, "", fmt.Errorf("%w: valid email is required", ErrInvalidInput)
	}
	if displayName == "" {
		return nil, "", fmt.Errorf("%w: display name is required", ErrInvalidInput)
	}
	if role != "admin" && role != "member" {
		return nil, "", fmt.Errorf("%w: role must be admin or member", ErrInvalidInput)
	}
	hash, err := hashPassword(password)
	if err != nil {
		return nil, "", err
	}
	u := &User{
		ID:          db.NewID(),
		Email:       email,
		DisplayName: displayName,
		Role:        role,
		CreatedAt:   now,
		HasPassword: true,
	}
	return u, hash, nil
}

func (s *Store) SetupAdmin(ctx context.Context, email, displayName, password string) (*User, error) {
	count, err := s.UserCount(ctx)
	if err != nil {
		return nil, err
	}
	if count > 0 {
		return nil, ErrAlreadySetUp
	}
	u, hash, err := prepareNewUser(email, displayName, password, "admin", s.now().UnixMilli())
	if err != nil {
		return nil, err
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO users (id, email, display_name, password_hash, role, created_at, updated_at)
		SELECT ?, ?, ?, ?, ?, ?, ?
		WHERE NOT EXISTS (SELECT 1 FROM users)
	`, u.ID, u.Email, u.DisplayName, hash, u.Role, u.CreatedAt, u.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("setup admin: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("setup admin rows affected: %w", err)
	}
	if n == 0 {
		return nil, ErrAlreadySetUp
	}
	return u, nil
}

func (s *Store) CreateUser(ctx context.Context, email, displayName, password, role string) (*User, error) {
	u, hash, err := prepareNewUser(email, displayName, password, role, s.now().UnixMilli())
	if err != nil {
		return nil, err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO users (id, email, display_name, password_hash, role, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, u.ID, u.Email, u.DisplayName, hash, u.Role, u.CreatedAt, u.CreatedAt)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, ErrEmailTaken
		}
		return nil, fmt.Errorf("insert user: %w", err)
	}
	return u, nil
}

func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, email, display_name, role, created_at, password_hash != ''
		FROM users
		ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	defer rows.Close()
	out := make([]User, 0)
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Email, &u.DisplayName, &u.Role, &u.CreatedAt, &u.HasPassword); err != nil {
			return nil, fmt.Errorf("scan user: %w", err)
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// LoginPassword verifies local credentials and creates a session only if the
// verified password hash is still current when the session row is inserted.
func (s *Store) LoginPassword(ctx context.Context, email, password string) (*User, string, time.Time, error) {
	return s.loginPassword(ctx, email, password, nil)
}

// LoginPasswordForUser requires both the routed user ID and the normalized email.
func (s *Store) LoginPasswordForUser(ctx context.Context, userID, email, password string) (*User, string, time.Time, error) {
	return s.loginPassword(ctx, email, password, &userID)
}

func (s *Store) loginPassword(ctx context.Context, email, password string, userID *string) (*User, string, time.Time, error) {
	u, hash, err := s.verifyPassword(ctx, email, password, userID)
	if err != nil {
		return nil, "", time.Time{}, err
	}
	tok, exp, err := s.insertSession(ctx, u.ID, `AND password_hash = ?`, hash)
	if err != nil {
		return nil, "", time.Time{}, err
	}
	return u, tok, exp, nil
}

// dummyHash is a bcrypt hash at the store's cost. It is compared when there is
// no local hash to check, so unknown and SSO-only logins take as long as a wrong password.
var dummyHash = sync.OnceValue(func() string {
	h, err := bcrypt.GenerateFromPassword([]byte("onshelf-timing-dummy"), bcrypt.DefaultCost)
	if err != nil {
		panic(fmt.Sprintf("generate dummy password hash: %v", err))
	}
	return string(h)
})

// DummyPasswordCheck performs the same bcrypt work as a failed local login.
// Use it when an email has no control-registry route.
func DummyPasswordCheck(password string) {
	checkDummyPassword(bcrypt.CompareHashAndPassword, password)
}

func checkDummyPassword(compare func([]byte, []byte) error, password string) {
	_ = compare([]byte(dummyHash()), []byte(password))
}

// verifyPassword returns the user and the hash the password was verified against.
func (s *Store) verifyPassword(ctx context.Context, email, password string, userID *string) (*User, string, error) {
	email = strings.TrimSpace(strings.ToLower(email))
	var u User
	var hash string
	// Scan releases the connection before the CPU-bound password comparison.
	err := s.db.QueryRowContext(ctx, `
		SELECT id, email, display_name, role, created_at, password_hash
		FROM users
		WHERE email = ? AND (? IS NULL OR id = ?)
	`, email, userID, userID).Scan(&u.ID, &u.Email, &u.DisplayName, &u.Role, &u.CreatedAt, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		hash = ""
	} else if err != nil {
		return nil, "", fmt.Errorf("query user: %w", err)
	}
	if hash == "" {
		// Unknown email or no local password: spend the same bcrypt time as a wrong password.
		checkDummyPassword(s.comparePassword, password)
		return nil, "", ErrInvalidCreds
	}
	if s.comparePassword([]byte(hash), []byte(password)) != nil {
		return nil, "", ErrInvalidCreds
	}
	u.HasPassword = true
	return &u, hash, nil
}

// ChangePassword changes local credentials and revokes all but the calling session.
func (s *Store) ChangePassword(ctx context.Context, userID, currentPassword, newPassword, keepSessionToken string) error {
	hash, err := hashPassword(newPassword)
	if err != nil {
		return err
	}
	// Scan releases the connection before the CPU-bound password comparison.
	var oldHash string
	err = s.db.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id = ?`, userID).Scan(&oldHash)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("read password hash: %w", err)
	}
	if oldHash != "" && s.comparePassword([]byte(oldHash), []byte(currentPassword)) != nil {
		return ErrWrongPassword
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin password change: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ? AND password_hash = ?`, hash, s.now().UnixMilli(), userID, oldHash)
	if !s.acceptsSession(keepSessionToken) {
		keepSessionToken = ""
	}
	return finishPasswordUpdate(ctx, tx, res, err, userID, keepSessionToken)
}

// SetPassword resets local credentials and revokes every session for the user.
func (s *Store) SetPassword(ctx context.Context, userID, newPassword string) error {
	hash, err := hashPassword(newPassword)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin password reset: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ?`, hash, s.now().UnixMilli(), userID)
	return finishPasswordUpdate(ctx, tx, res, err, userID, "")
}

func finishPasswordUpdate(ctx context.Context, tx *sql.Tx, res sql.Result, err error, userID, keepSessionToken string) error {
	if err != nil {
		return fmt.Errorf("update password: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("password update rows affected: %w", err)
	}
	if n == 0 {
		// A conditional password update may have lost a race with another change.
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id = ?)`, userID).Scan(&exists); err != nil {
			return fmt.Errorf("check password update user: %w", err)
		}
		if exists {
			return ErrPasswordChanged
		}
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND token_hash != ?`, userID, hashToken(keepSessionToken)); err != nil {
		return fmt.Errorf("revoke sessions: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit password update: %w", err)
	}
	return nil
}

func (s *Store) CreateSession(ctx context.Context, userID string) (string, time.Time, error) {
	return s.insertSession(ctx, userID, "")
}

// insertSession inserts a session in one statement guarded by an optional
// users-table condition, so the guard and insert are atomic relative to
// password updates and session revocation.
func (s *Store) insertSession(ctx context.Context, userID, userCond string, condArgs ...any) (string, time.Time, error) {
	raw, err := randomToken(sessionSecretBytes)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("generate session token: %w", err)
	}
	if s.familyID != "" {
		raw = sessionPrefix + s.familyID + "." + raw
	}
	now := s.now()
	exp := now.Add(sessionTTL)
	args := append([]any{db.NewID(), hashToken(raw), exp.UnixMilli(), now.UnixMilli(), userID}, condArgs...)
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO sessions (id, user_id, token_hash, expires_at, created_at)
		SELECT ?, id, ?, ?, ? FROM users WHERE id = ? `+userCond, args...)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("insert session: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", time.Time{}, fmt.Errorf("insert session rows affected: %w", err)
	}
	if n == 0 {
		if userCond != "" {
			return "", time.Time{}, ErrInvalidCreds
		}
		return "", time.Time{}, ErrNotFound
	}
	return raw, exp, nil
}

func (s *Store) AuthenticateSession(ctx context.Context, raw string) (*User, error) {
	u, _, err := s.AuthenticateSessionWithExpiry(ctx, raw)
	return u, err
}

// AuthenticateSessionWithExpiry returns the authenticated user and the stored expiry in Unix milliseconds.
func (s *Store) AuthenticateSessionWithExpiry(ctx context.Context, raw string) (*User, int64, error) {
	if !s.acceptsSession(raw) {
		return nil, 0, ErrUnauthorized
	}
	now := s.now().UnixMilli()
	var u User
	var exp int64
	err := s.db.QueryRowContext(ctx, `
		SELECT u.id, u.email, u.display_name, u.role, u.created_at, u.password_hash != '', s.expires_at
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ?
	`, hashToken(raw)).Scan(&u.ID, &u.Email, &u.DisplayName, &u.Role, &u.CreatedAt, &u.HasPassword, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, ErrUnauthorized
	}
	if err != nil {
		return nil, 0, fmt.Errorf("authenticate session: %w", err)
	}
	if exp <= now {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hashToken(raw)); err != nil {
			s.logf("auth: delete expired session: %v", err)
		}
		return nil, 0, ErrUnauthorized
	}
	return &u, exp, nil
}

func (s *Store) DeleteSession(ctx context.Context, raw string) error {
	if !s.acceptsSession(raw) {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hashToken(raw))
	return err
}

func (s *Store) CreateAPIKey(ctx context.Context, userID, name string) (APIKey, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return APIKey{}, "", fmt.Errorf("%w: key name is required", ErrInvalidInput)
	}
	secret, err := randomToken(apiKeySecretBytes)
	if err != nil {
		return APIKey{}, "", fmt.Errorf("generate api key: %w", err)
	}
	prefix := apiKeyPrefix
	if s.familyID != "" {
		prefix += s.familyID + "_"
	}
	raw := prefix + secret
	now := s.now().UnixMilli()
	k := APIKey{
		ID:        db.NewID(),
		Name:      name,
		Prefix:    prefix + secret[:6],
		CreatedAt: now,
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO api_keys (id, user_id, name, prefix, key_hash, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, k.ID, userID, k.Name, k.Prefix, hashToken(raw), now)
	if err != nil {
		return APIKey{}, "", fmt.Errorf("insert api key: %w", err)
	}
	return k, raw, nil
}

func (s *Store) ListAPIKeys(ctx context.Context, userID string) ([]APIKey, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, prefix, last_used_at, created_at
		FROM api_keys
		WHERE user_id = ?
		ORDER BY created_at DESC
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	defer rows.Close()
	out := make([]APIKey, 0)
	for rows.Next() {
		var k APIKey
		var last sql.NullInt64
		if err := rows.Scan(&k.ID, &k.Name, &k.Prefix, &last, &k.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan api key: %w", err)
		}
		if last.Valid {
			v := last.Int64
			k.LastUsedAt = &v
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (s *Store) DeleteAPIKey(ctx context.Context, userID, keyID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM api_keys WHERE id = ? AND user_id = ?`, keyID, userID)
	if err != nil {
		return fmt.Errorf("delete api key: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete api key rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) AuthenticateAPIKey(ctx context.Context, raw string) (*User, error) {
	if !s.acceptsAPIKey(raw) {
		return nil, ErrUnauthorized
	}
	h := hashToken(raw)
	var u User
	var keyID string
	err := s.db.QueryRowContext(ctx, `
		SELECT k.id, u.id, u.email, u.display_name, u.role, u.created_at, u.password_hash != ''
		FROM api_keys k
		JOIN users u ON u.id = k.user_id
		WHERE k.key_hash = ?
	`, h).Scan(&keyID, &u.ID, &u.Email, &u.DisplayName, &u.Role, &u.CreatedAt, &u.HasPassword)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, fmt.Errorf("authenticate api key: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE api_keys SET last_used_at = ? WHERE id = ?`, s.now().UnixMilli(), keyID); err != nil {
		s.logf("auth: update api key last_used_at (key id %s): %v", keyID, err)
	}
	return &u, nil
}

type userContextKey struct{}

func WithUser(ctx context.Context, u *User) context.Context {
	return context.WithValue(ctx, userContextKey{}, u)
}

func UserFromContext(ctx context.Context) (*User, bool) {
	u, ok := ctx.Value(userContextKey{}).(*User)
	return u, ok && u != nil
}

// ResolveRequestUser checks Bearer API keys first, then the session cookie.
func (s *Store) ResolveRequestUser(r *http.Request) (*User, error) {
	values := r.Header.Values("Authorization")
	if len(values) > 1 {
		return nil, ErrUnauthorized
	}
	if len(values) == 1 {
		if h := strings.TrimSpace(values[0]); h != "" {
			scheme, token, ok := strings.Cut(h, " ")
			token = strings.TrimSpace(token)
			if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || strings.ContainsAny(token, " \t") {
				return nil, ErrUnauthorized
			}
			return s.AuthenticateAPIKey(r.Context(), token)
		}
	}
	cookie, err := r.Cookie(SessionCookieName)
	if err != nil || cookie.Value == "" {
		return nil, ErrUnauthorized
	}
	return s.AuthenticateSession(r.Context(), cookie.Value)
}
