package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/tenant"
)

// TenantIdentityRouter resolves verified browser SSO identities and RFC 9068
// OIDC access tokens through the instance control registry and per-family
// databases without retaining pool leases.
type TenantIdentityRouter struct {
	control *db.Control
	pool    *tenant.Pool
	sso     *auth.SSOProvider
}

// NewTenantIdentityRouter constructs a multi-family identity router. sso may
// be nil when SSO and OIDC access tokens are disabled.
func NewTenantIdentityRouter(control *db.Control, pool *tenant.Pool, sso *auth.SSOProvider) *TenantIdentityRouter {
	return &TenantIdentityRouter{control: control, pool: pool, sso: sso}
}

// TenantSSOIdentity is a browser SSO identity resolved to one family user.
type TenantSSOIdentity struct {
	FamilyID string
	User     *auth.User
}

// TenantAccessTokenGrant is a verified OIDC access token resolved to one
// family user with its granted OnShelf scopes.
type TenantAccessTokenGrant struct {
	FamilyID string
	Grant    auth.AccessTokenGrant
}

// ResolveBrowserSSO routes an already provider-verified browser SSO identity.
// An existing global (provider, subject) route always wins over email and
// policy. First-time linking requires policy.AllowEmailLinking and an existing
// verified normalized email route, preserving the exact local account without
// provisioning unknown emails even when policy.AllowProvisioning is set.
func (r *TenantIdentityRouter) ResolveBrowserSSO(ctx context.Context, id auth.SSOIdentity, policy auth.SSOPolicy) (TenantSSOIdentity, error) {
	if r == nil || r.control == nil || r.pool == nil {
		return TenantSSOIdentity{}, errors.New("tenant identity router is not configured")
	}
	if strings.TrimSpace(id.Provider) == "" || strings.TrimSpace(id.Subject) == "" {
		return TenantSSOIdentity{}, fmt.Errorf("%w: missing provider or subject", auth.ErrSSOInvalidIdentity)
	}
	route, err := r.control.LookupSSO(ctx, id.Provider, id.Subject)
	if err == nil {
		return r.confirmLinkedBrowserSSO(ctx, route, id.Provider, id.Subject)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return TenantSSOIdentity{}, err
	}
	return r.linkBrowserSSO(ctx, id, policy)
}

func (r *TenantIdentityRouter) linkBrowserSSO(ctx context.Context, id auth.SSOIdentity, policy auth.SSOPolicy) (TenantSSOIdentity, error) {
	if !policy.AllowEmailLinking {
		return TenantSSOIdentity{}, fmt.Errorf("%w: email linking is not enabled", auth.ErrSSONotPermitted)
	}
	email := strings.ToLower(strings.TrimSpace(id.Email))
	if email == "" {
		return TenantSSOIdentity{}, fmt.Errorf("%w: missing verified email", auth.ErrSSONotPermitted)
	}
	emailRoute, err := r.control.LookupEmail(ctx, email)
	if errors.Is(err, sql.ErrNoRows) {
		return TenantSSOIdentity{}, fmt.Errorf("%w: no existing account for verified email", auth.ErrSSONotPermitted)
	}
	if err != nil {
		return TenantSSOIdentity{}, err
	}
	if err := r.requireActiveFamily(ctx, emailRoute.FamilyID, auth.ErrSSONotPermitted); err != nil {
		return TenantSSOIdentity{}, err
	}
	linked, err := r.linkFamilySSO(ctx, emailRoute, id, policy)
	if err == nil {
		return TenantSSOIdentity{FamilyID: emailRoute.FamilyID, User: linked}, nil
	}
	if errors.Is(err, db.ErrRouteConflict) {
		return r.resolveSSORouteConflict(ctx, emailRoute, id.Provider, id.Subject)
	}
	return TenantSSOIdentity{}, err
}

func (r *TenantIdentityRouter) linkFamilySSO(ctx context.Context, route db.ControlRoute, id auth.SSOIdentity, policy auth.SSOPolicy) (*auth.User, error) {
	var linked *auth.User
	var localLinked bool
	err := r.withFamilyAuth(route.FamilyID, func(store *auth.Store) error {
		routeErr := r.control.WithSSORoute(ctx, id.Provider, id.Subject, route.FamilyID, route.UserID, func() error {
			u, err := store.LinkSSOIdentity(ctx, id, route.UserID, policy)
			if err != nil {
				return err
			}
			linked = u
			localLinked = true
			return nil
		})
		if routeErr != nil && localLinked {
			if cleanupErr := store.DeleteSSOIdentity(context.WithoutCancel(ctx), id.Provider, id.Subject, route.UserID); cleanupErr != nil {
				return errors.Join(routeErr, fmt.Errorf("rollback local sso link: %w", cleanupErr))
			}
		}
		return routeErr
	})
	if err != nil {
		return nil, err
	}
	return linked, nil
}

func (r *TenantIdentityRouter) resolveSSORouteConflict(ctx context.Context, attempted db.ControlRoute, provider, subject string) (TenantSSOIdentity, error) {
	existing, err := r.control.LookupSSO(ctx, provider, subject)
	if errors.Is(err, sql.ErrNoRows) {
		return TenantSSOIdentity{}, fmt.Errorf("%w: identity route conflict", auth.ErrSSONotPermitted)
	}
	if err != nil {
		return TenantSSOIdentity{}, err
	}
	if existing != attempted {
		return TenantSSOIdentity{}, fmt.Errorf("%w: identity is already linked to another account", auth.ErrSSONotPermitted)
	}
	return r.confirmLinkedBrowserSSO(ctx, existing, provider, subject)
}

func (r *TenantIdentityRouter) confirmLinkedBrowserSSO(ctx context.Context, route db.ControlRoute, provider, subject string) (TenantSSOIdentity, error) {
	if err := r.requireActiveFamily(ctx, route.FamilyID, auth.ErrSSONotPermitted); err != nil {
		return TenantSSOIdentity{}, err
	}
	var user *auth.User
	err := r.withFamilyAuth(route.FamilyID, func(store *auth.Store) error {
		u, err := store.LinkedSSOUser(ctx, provider, subject)
		if err != nil {
			return err
		}
		if u == nil || u.ID != route.UserID {
			return fmt.Errorf("%w: local SSO link does not match control route", auth.ErrSSONotPermitted)
		}
		user = u
		return nil
	})
	if err != nil {
		return TenantSSOIdentity{}, err
	}
	return TenantSSOIdentity{FamilyID: route.FamilyID, User: user}, nil
}

// AuthenticateAccessToken verifies an RFC 9068 access token against the
// configured OIDC provider, routes its verified (issuer, subject) through the
// control registry, and confirms the exact linked local user in that family.
func (r *TenantIdentityRouter) AuthenticateAccessToken(ctx context.Context, raw string) (TenantAccessTokenGrant, error) {
	if r == nil || !r.sso.AccessTokensEnabled() {
		return TenantAccessTokenGrant{}, fmt.Errorf("%w: access tokens are not enabled", auth.ErrInvalidAccessToken)
	}
	if r.control == nil || r.pool == nil {
		return TenantAccessTokenGrant{}, errors.New("tenant identity router is not configured")
	}
	tok, err := r.sso.VerifyAccessToken(ctx, raw)
	if err != nil {
		return TenantAccessTokenGrant{}, err
	}
	return r.ResolveVerifiedAccessToken(ctx, tok)
}

// ResolveVerifiedAccessToken routes an already verified OIDC access token by
// its (issuer, subject) alone and confirms the exact local link and user in
// the target family, preserving identical scopes without email fallback or
// provisioning.
func (r *TenantIdentityRouter) ResolveVerifiedAccessToken(ctx context.Context, tok auth.VerifiedAccessToken) (TenantAccessTokenGrant, error) {
	if r == nil || r.control == nil || r.pool == nil {
		return TenantAccessTokenGrant{}, errors.New("tenant identity router is not configured")
	}
	if strings.TrimSpace(tok.Issuer) == "" || strings.TrimSpace(tok.Subject) == "" {
		return TenantAccessTokenGrant{}, fmt.Errorf("%w: missing verified issuer or subject", auth.ErrInvalidAccessToken)
	}
	route, err := r.control.LookupSSO(ctx, tok.Issuer, tok.Subject)
	if errors.Is(err, sql.ErrNoRows) {
		return TenantAccessTokenGrant{}, fmt.Errorf("%w: subject is not mapped to a family", auth.ErrInvalidAccessToken)
	}
	if err != nil {
		return TenantAccessTokenGrant{}, err
	}
	if err := r.requireActiveFamily(ctx, route.FamilyID, auth.ErrInvalidAccessToken); err != nil {
		return TenantAccessTokenGrant{}, err
	}
	var grant auth.AccessTokenGrant
	err = r.withFamilyAuth(route.FamilyID, func(store *auth.Store) error {
		var err error
		grant, err = store.ResolveAccessToken(ctx, tok, route.UserID)
		return err
	})
	if err != nil {
		return TenantAccessTokenGrant{}, err
	}
	return TenantAccessTokenGrant{FamilyID: route.FamilyID, Grant: grant}, nil
}

func (r *TenantIdentityRouter) requireActiveFamily(ctx context.Context, familyID string, rejectErr error) error {
	family, err := r.control.Family(ctx, familyID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: family is not registered", rejectErr)
	}
	if err != nil {
		return err
	}
	if family.Status != "active" {
		return fmt.Errorf("%w: family is not active", rejectErr)
	}
	return nil
}

func (r *TenantIdentityRouter) withFamilyAuth(familyID string, fn func(*auth.Store) error) (err error) {
	lease, err := r.pool.Acquire(familyID)
	if err != nil {
		return err
	}
	defer func() {
		if relErr := lease.Release(); relErr != nil {
			err = errors.Join(err, relErr)
		}
	}()
	return fn(auth.NewStore(lease.DB))
}
