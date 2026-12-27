package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/db"
)

// ErrSSONotPermitted means the provider identity is valid but operator policy
// or an existing link does not allow it to sign in as a local user.
var ErrSSONotPermitted = errors.New("sso sign-in not permitted")

// SSOIdentity is a validated identity asserted by the configured provider.
// Email is normalized and provider-verified; Role is "admin" for membership in
// the configured admin group when role trust is enabled, and "member"
// otherwise. Provisioning honors the mapped admin role only when explicitly
// trusted.
type SSOIdentity struct {
	Provider    string
	Subject     string
	Email       string
	DisplayName string
	Role        string
}

// SSOPolicy holds the operator's explicit permissions for identities that are
// not mapped to a local user yet. The zero value permits nothing.
type SSOPolicy struct {
	AllowEmailLinking bool
	AllowProvisioning bool
	TrustAdminRole    bool
}

// ResolveSSOIdentity maps a validated provider identity to a local user in one
// transaction. An existing provider+subject mapping always wins, so a later
// email change at the provider can never move the identity to another account.
// Unmapped identities are linked or provisioned only as policy permits.
func (s *Store) ResolveSSOIdentity(ctx context.Context, id SSOIdentity, policy SSOPolicy) (*User, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin sso resolve: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	u, err := s.resolveSSOIdentityTx(ctx, tx, id, policy)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit sso resolve: %w", err)
	}
	return u, nil
}

func (s *Store) resolveSSOIdentityTx(ctx context.Context, tx *sql.Tx, id SSOIdentity, policy SSOPolicy) (*User, error) {
	u, err := scanSSOUser(tx.QueryRowContext(ctx, linkedSSOUserQuery, id.Provider, id.Subject))
	if err != nil || u != nil {
		return u, err
	}

	var users int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM users`).Scan(&users); err != nil {
		return nil, fmt.Errorf("count users: %w", err)
	}
	if users == 0 {
		return nil, fmt.Errorf("%w: initial local setup is not complete", ErrSSONotPermitted)
	}

	u, err = scanSSOUser(tx.QueryRowContext(ctx, `
		SELECT id, email, display_name, role, created_at, password_hash != '' FROM users WHERE email = ?
	`, id.Email))
	if err != nil {
		return nil, err
	}
	if u != nil {
		return u, s.linkSSOUserTx(ctx, tx, id, u.ID, policy)
	}
	return s.provisionSSOUserTx(ctx, tx, id, policy)
}

const linkedSSOUserQuery = `
	SELECT u.id, u.email, u.display_name, u.role, u.created_at, u.password_hash != ''
	FROM sso_identities i
	JOIN users u ON u.id = i.user_id
	WHERE i.provider = ? AND i.subject = ?
`

// LinkedSSOUser returns the local user already linked to provider+subject,
// or nil when there is no link. It never links or provisions.
func (s *Store) LinkedSSOUser(ctx context.Context, provider, subject string) (*User, error) {
	if strings.TrimSpace(provider) == "" || strings.TrimSpace(subject) == "" {
		return nil, nil
	}
	return scanSSOUser(s.db.QueryRowContext(ctx, linkedSSOUserQuery, provider, subject))
}

// LinkSSOIdentity links an unmapped provider+subject to an already existing
// local user identified by expectedUserID and normalized verified email. It
// requires policy.AllowEmailLinking, never provisions a user, and leaves the
// target user row (password, role, display name) untouched.
func (s *Store) LinkSSOIdentity(ctx context.Context, id SSOIdentity, expectedUserID string, policy SSOPolicy) (*User, error) {
	if !policy.AllowEmailLinking {
		return nil, fmt.Errorf("%w: email linking is not enabled", ErrSSONotPermitted)
	}
	email := strings.ToLower(strings.TrimSpace(id.Email))
	if strings.TrimSpace(id.Provider) == "" || strings.TrimSpace(id.Subject) == "" || email == "" || strings.TrimSpace(expectedUserID) == "" {
		return nil, fmt.Errorf("%w: incomplete identity for account linking", ErrSSONotPermitted)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin sso link: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	u, err := s.linkSSOIdentityTx(ctx, tx, id, expectedUserID, email, policy)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit sso link: %w", err)
	}
	return u, nil
}

func (s *Store) linkSSOIdentityTx(ctx context.Context, tx *sql.Tx, id SSOIdentity, expectedUserID, email string, policy SSOPolicy) (*User, error) {
	existing, err := scanSSOUser(tx.QueryRowContext(ctx, linkedSSOUserQuery, id.Provider, id.Subject))
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, fmt.Errorf("%w: identity is already linked locally", ErrSSONotPermitted)
	}
	u, err := scanSSOUser(tx.QueryRowContext(ctx, `
		SELECT id, email, display_name, role, created_at, password_hash != ''
		FROM users WHERE id = ? AND email = ?
	`, expectedUserID, email))
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, fmt.Errorf("%w: no matching local account for verified email", ErrSSONotPermitted)
	}
	if err := s.linkSSOUserTx(ctx, tx, id, u.ID, policy); err != nil {
		return nil, err
	}
	return u, nil
}

// DeleteSSOIdentity removes one exact local SSO link. Used to roll back a
// local link when committing the matching global control route fails.
func (s *Store) DeleteSSOIdentity(ctx context.Context, provider, subject, userID string) error {
	if _, err := s.db.ExecContext(ctx, `
		DELETE FROM sso_identities WHERE provider = ? AND subject = ? AND user_id = ?
	`, provider, subject, userID); err != nil {
		return fmt.Errorf("delete sso identity: %w", err)
	}
	return nil
}

func scanSSOUser(row *sql.Row) (*User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Email, &u.DisplayName, &u.Role, &u.CreatedAt, &u.HasPassword)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query sso user: %w", err)
	}
	return &u, nil
}

// linkSSOUserTx links an unmapped identity to the existing user owning its
// verified email. The user row itself (password, role, id) is left untouched.
func (s *Store) linkSSOUserTx(ctx context.Context, tx *sql.Tx, id SSOIdentity, userID string, policy SSOPolicy) error {
	if !policy.AllowEmailLinking {
		return fmt.Errorf("%w: email linking is not enabled", ErrSSONotPermitted)
	}
	var linked int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM sso_identities WHERE user_id = ?`, userID).Scan(&linked); err != nil {
		return fmt.Errorf("check sso link: %w", err)
	}
	if linked > 0 {
		return fmt.Errorf("%w: account is already linked to a different identity", ErrSSONotPermitted)
	}
	return s.insertSSOIdentityTx(ctx, tx, id, userID)
}

// provisionSSOUserTx creates an SSO-only user. The empty password hash can
// never match a password, so the account has no local credentials.
func (s *Store) provisionSSOUserTx(ctx context.Context, tx *sql.Tx, id SSOIdentity, policy SSOPolicy) (*User, error) {
	if !policy.AllowProvisioning {
		return nil, fmt.Errorf("%w: user provisioning is not enabled", ErrSSONotPermitted)
	}
	role := "member"
	if policy.TrustAdminRole && id.Role == "admin" {
		role = "admin"
	}
	now := s.now().UnixMilli()
	u := &User{ID: db.NewID(), Email: id.Email, DisplayName: id.DisplayName, Role: role, CreatedAt: now}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO users (id, email, display_name, password_hash, role, created_at, updated_at)
		VALUES (?, ?, ?, '', ?, ?, ?)
	`, u.ID, u.Email, u.DisplayName, u.Role, now, now); err != nil {
		return nil, fmt.Errorf("insert sso user: %w", err)
	}
	return u, s.insertSSOIdentityTx(ctx, tx, id, u.ID)
}

func (s *Store) insertSSOIdentityTx(ctx context.Context, tx *sql.Tx, id SSOIdentity, userID string) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO sso_identities (provider, subject, user_id, created_at) VALUES (?, ?, ?, ?)
	`, id.Provider, id.Subject, userID, s.now().UnixMilli()); err != nil {
		return fmt.Errorf("insert sso identity: %w", err)
	}
	return nil
}
