package api

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/tenant"
)

type tenantIdentityFamily struct {
	id     string
	admin  *auth.User
	member *auth.User
}

type tenantIdentityFixture struct {
	t           *testing.T
	control     *db.Control
	controlPath string
	pool        *tenant.Pool
	familiesDir string
	idp         *bearerIdP
	provider    *auth.SSOProvider
	router      *TenantIdentityRouter
	famA        tenantIdentityFamily
	famB        tenantIdentityFamily
}

func newTenantIdentityFixture(t *testing.T, capacity int, withOIDC bool) *tenantIdentityFixture {
	t.Helper()
	dir := t.TempDir()
	controlPath := filepath.Join(dir, "control.db")
	control, err := db.OpenControl(controlPath)
	if err != nil {
		t.Fatalf("open control: %v", err)
	}
	t.Cleanup(func() { _ = control.Close() })
	pool, err := tenant.NewPool(dir, capacity)
	if err != nil {
		t.Fatalf("new pool: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })

	f := &tenantIdentityFixture{t: t, control: control, controlPath: controlPath, pool: pool, familiesDir: filepath.Join(dir, "families")}
	if withOIDC {
		f.idp = newBearerIdP(t)
		p, err := auth.NewSSOProvider(auth.SSOConfig{
			ClientID: mockClientID, ClientSecret: mockClientSecret, RedirectURL: mockRedirectURL,
			IssuerURL: f.idp.srv.URL, ResourceURI: bearerResourceURI,
			Policy:    auth.SSOPolicy{AllowEmailLinking: true, AllowProvisioning: true, TrustAdminRole: true},
			Transport: f.idp.srv.Client().Transport,
		})
		if err != nil {
			t.Fatalf("new sso provider: %v", err)
		}
		f.provider = p
	}
	f.router = NewTenantIdentityRouter(control, pool, f.provider)
	f.famA = f.createFamily("Family A", "alice@example.test", "alice-pass-123", "member@example.test", "member-pass-456")
	f.famB = f.createFamily("Family B", "bob@example.test", "bob-pass-789", "", "")
	return f
}

func (f *tenantIdentityFixture) createFamily(name, adminEmail, adminPass, memberEmail, memberPass string) tenantIdentityFamily {
	f.t.Helper()
	ctx := context.Background()
	fam, err := publishTestFamily(ctx, f.control, name)
	if err != nil {
		f.t.Fatalf("create family %s: %v", name, err)
	}
	lease, err := f.pool.Acquire(fam.ID)
	if err != nil {
		f.t.Fatalf("acquire family %s: %v", name, err)
	}
	defer func() { _ = lease.Release() }()
	store := auth.NewStore(lease.DB)
	admin, err := store.SetupAdmin(ctx, adminEmail, name+" Admin", adminPass)
	if err != nil {
		f.t.Fatalf("setup admin %s: %v", adminEmail, err)
	}
	if err := f.control.RegisterEmail(ctx, admin.Email, fam.ID, admin.ID); err != nil {
		f.t.Fatalf("register admin email %s: %v", admin.Email, err)
	}
	out := tenantIdentityFamily{id: fam.ID, admin: admin}
	if memberEmail != "" {
		member, err := store.CreateUser(ctx, memberEmail, name+" Member", memberPass, "member")
		if err != nil {
			f.t.Fatalf("create member %s: %v", memberEmail, err)
		}
		if err := f.control.RegisterEmail(ctx, member.Email, fam.ID, member.ID); err != nil {
			f.t.Fatalf("register member email %s: %v", member.Email, err)
		}
		out.member = member
	}
	return out
}

func (f *tenantIdentityFixture) countLocalSSO(familyID string) int {
	f.t.Helper()
	lease, err := f.pool.Acquire(familyID)
	if err != nil {
		f.t.Fatalf("acquire %s: %v", familyID, err)
	}
	defer func() { _ = lease.Release() }()
	var n int
	if err := lease.DB.QueryRow(`SELECT COUNT(1) FROM sso_identities`).Scan(&n); err != nil {
		f.t.Fatalf("count sso_identities: %v", err)
	}
	return n
}

func TestTenantIdentityBrowserSSOLinkingAndKnownIdentity(t *testing.T) {
	t.Parallel()
	f := newTenantIdentityFixture(t, 1, false)
	ctx := context.Background()
	const idp = "https://idp.example.test"
	allowAll := auth.SSOPolicy{AllowEmailLinking: true, AllowProvisioning: true, TrustAdminRole: true}

	// Hold the single pool slot on Family B to prove policy denials and unknown
	// emails fail closed before opening any family DB.
	held, err := f.pool.Acquire(f.famB.id)
	if err != nil {
		t.Fatalf("hold pool slot: %v", err)
	}
	memberID := auth.SSOIdentity{
		Provider: idp, Subject: "member-sub", Email: "  Member@Example.Test  ",
		DisplayName: "Provider Override", Role: "admin",
	}
	if _, err := f.router.ResolveBrowserSSO(ctx, memberID, auth.SSOPolicy{AllowProvisioning: true, TrustAdminRole: true}); !errors.Is(err, auth.ErrSSONotPermitted) {
		t.Fatalf("linking disabled: got %v, want ErrSSONotPermitted", err)
	}
	unknown := auth.SSOIdentity{Provider: idp, Subject: "stranger-sub", Email: "stranger@example.test", DisplayName: "Stranger", Role: "admin"}
	if _, err := f.router.ResolveBrowserSSO(ctx, unknown, allowAll); !errors.Is(err, auth.ErrSSONotPermitted) {
		t.Fatalf("unknown email with provisioning enabled: got %v, want ErrSSONotPermitted", err)
	}
	if err := held.Release(); err != nil {
		t.Fatalf("release held lease: %v", err)
	}

	// Allowed first-time linking links the exact existing member account while
	// preserving password, role, and display name.
	got, err := f.router.ResolveBrowserSSO(ctx, memberID, allowAll)
	if err != nil {
		t.Fatalf("first-time link: %v", err)
	}
	if got.FamilyID != f.famA.id || *got.User != *f.famA.member {
		t.Fatalf("linked = %+v (user=%+v), want fam=%s user=%+v", got, got.User, f.famA.id, f.famA.member)
	}
	route, err := f.control.LookupSSO(ctx, idp, "member-sub")
	if err != nil || route != (db.ControlRoute{FamilyID: f.famA.id, UserID: f.famA.member.ID}) {
		t.Fatalf("control sso route = %+v (err=%v)", route, err)
	}
	lease, err := f.pool.Acquire(f.famA.id)
	if err != nil {
		t.Fatalf("acquire famA: %v", err)
	}
	if u, _, _, err := auth.NewStore(lease.DB).LoginPasswordForUser(ctx, f.famA.member.ID, f.famA.member.Email, "member-pass-456"); err != nil || *u != *f.famA.member {
		t.Fatalf("password after link = %+v (err=%v)", u, err)
	}
	_ = lease.Release()

	// Once linked, (provider, subject) wins even when the IdP email changes to
	// another family's user or an unknown address, and even with zero policy.
	for _, newEmail := range []string{f.famB.admin.Email, "moved@example.test"} {
		moved := auth.SSOIdentity{Provider: idp, Subject: "member-sub", Email: newEmail, DisplayName: "Moved", Role: "admin"}
		again, err := f.router.ResolveBrowserSSO(ctx, moved, auth.SSOPolicy{})
		if err != nil {
			t.Fatalf("known identity with email %q: %v", newEmail, err)
		}
		if again.FamilyID != f.famA.id || *again.User != *f.famA.member {
			t.Fatalf("known identity (%q) = %+v %+v, want famA member", newEmail, again.FamilyID, again.User)
		}
	}
	if f.countLocalSSO(f.famB.id) != 0 {
		t.Fatal("known identity with changed email touched Family B")
	}

	// Same subject under a different provider namespace is not mapped to Family A.
	otherNS := auth.SSOIdentity{Provider: "https://other-idp.example.test", Subject: "member-sub", Email: "stranger@example.test", DisplayName: "Other"}
	if _, err := f.router.ResolveBrowserSSO(ctx, otherNS, allowAll); !errors.Is(err, auth.ErrSSONotPermitted) {
		t.Fatalf("other provider namespace: got %v, want ErrSSONotPermitted", err)
	}
}

func (f *tenantIdentityFixture) execControl(query string, args ...any) {
	f.t.Helper()
	conn, err := sql.Open("sqlite", f.controlPath)
	if err != nil {
		f.t.Fatalf("open control sql: %v", err)
	}
	defer conn.Close()
	if _, err := conn.Exec(query, args...); err != nil {
		f.t.Fatalf("exec control: %v", err)
	}
}

func (f *tenantIdentityFixture) execFamily(familyID, query string, args ...any) {
	f.t.Helper()
	lease, err := f.pool.Acquire(familyID)
	if err != nil {
		f.t.Fatalf("acquire %s: %v", familyID, err)
	}
	defer func() { _ = lease.Release() }()
	if _, err := lease.DB.Exec(query, args...); err != nil {
		f.t.Fatalf("exec on %s: %v", familyID, err)
	}
}

func TestTenantIdentityBrowserSSORollbackAndConflicts(t *testing.T) {
	t.Parallel()
	f := newTenantIdentityFixture(t, 1, false)
	ctx := context.Background()
	const idp = "https://idp.example.test"
	allowLink := auth.SSOPolicy{AllowEmailLinking: true, AllowProvisioning: true}

	// Conflicting second subject for an already linked account is denied and
	// leaves neither a control route nor a second local link.
	first := auth.SSOIdentity{Provider: idp, Subject: "member-sub", Email: f.famA.member.Email, DisplayName: "Member"}
	if _, err := f.router.ResolveBrowserSSO(ctx, first, allowLink); err != nil {
		t.Fatalf("link member: %v", err)
	}
	rival := auth.SSOIdentity{Provider: idp, Subject: "rival-sub", Email: f.famA.member.Email, DisplayName: "Rival"}
	if _, err := f.router.ResolveBrowserSSO(ctx, rival, allowLink); !errors.Is(err, auth.ErrSSONotPermitted) {
		t.Fatalf("rival link: got %v, want ErrSSONotPermitted", err)
	}
	if _, err := f.control.LookupSSO(ctx, idp, "rival-sub"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("rival control route persisted: %v", err)
	}

	// Local insert failure rolls back the control route cleanly, then retry succeeds.
	f.execFamily(f.famA.id, `CREATE TRIGGER fail_sso_link BEFORE INSERT ON sso_identities BEGIN SELECT RAISE(ABORT, 'boom'); END`)
	aliceID := auth.SSOIdentity{Provider: idp, Subject: "alice-sub", Email: f.famA.admin.Email, DisplayName: "Alice"}
	if _, err := f.router.ResolveBrowserSSO(ctx, aliceID, allowLink); err == nil || errors.Is(err, auth.ErrSSONotPermitted) {
		t.Fatalf("local insert failure: got %v, want persistence error", err)
	}
	if _, err := f.control.LookupSSO(ctx, idp, "alice-sub"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("failed local link left control route: %v", err)
	}
	f.execFamily(f.famA.id, `DROP TRIGGER fail_sso_link`)
	if got, err := f.router.ResolveBrowserSSO(ctx, aliceID, allowLink); err != nil || *got.User != *f.famA.admin {
		t.Fatalf("retry after rollback = %+v (err=%v)", got, err)
	}

	// A control commit failure after the local write keeps the local row (the
	// route outcome may be ambiguous), and the retry adopts it and routes it.
	// A deferred foreign key violation fails only at control COMMIT.
	f.execControl(`CREATE TABLE fail_gate (id TEXT REFERENCES families(id) DEFERRABLE INITIALLY DEFERRED);
		CREATE TRIGGER fail_sso_route AFTER INSERT ON sso_routes BEGIN INSERT INTO fail_gate (id) VALUES ('missing'); END`)
	bobID := auth.SSOIdentity{Provider: idp, Subject: "bob-sub", Email: f.famB.admin.Email, DisplayName: "Bob"}
	if _, err := f.router.ResolveBrowserSSO(ctx, bobID, allowLink); err == nil || errors.Is(err, auth.ErrSSONotPermitted) {
		t.Fatalf("control commit failure: got %v, want persistence error", err)
	}
	if _, err := f.control.LookupSSO(ctx, idp, "bob-sub"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("failed control commit left route: %v", err)
	}
	if f.countLocalSSO(f.famB.id) != 1 {
		t.Fatalf("famB local links = %d, want retained 1", f.countLocalSSO(f.famB.id))
	}
	f.execControl(`DROP TRIGGER fail_sso_route`)
	if got, err := f.router.ResolveBrowserSSO(ctx, bobID, allowLink); err != nil || got.FamilyID != f.famB.id || *got.User != *f.famB.admin {
		t.Fatalf("retry after control failure = %+v (err=%v)", got, err)
	}
	if route, err := f.control.LookupSSO(ctx, idp, "bob-sub"); err != nil || route.UserID != f.famB.admin.ID {
		t.Fatalf("retry route = %+v (err=%v)", route, err)
	}
}

func TestTenantIdentityBrowserSSOConcurrentLinks(t *testing.T) {
	t.Parallel()
	f := newTenantIdentityFixture(t, 2, false)
	ctx := context.Background()
	const idp = "https://idp.example.test"
	allowLink := auth.SSOPolicy{AllowEmailLinking: true, AllowProvisioning: true}

	// Concurrent links of two different subjects for Bob's email allow exactly
	// one winner and leave zero partial routes for the loser.
	subs := [2]string{"bob-race-a", "bob-race-b"}
	_, errs := runConcurrentResolve(f.router, ctx, allowLink, []auth.SSOIdentity{
		{Provider: idp, Subject: subs[0], Email: f.famB.admin.Email, DisplayName: "Bob A"},
		{Provider: idp, Subject: subs[1], Email: f.famB.admin.Email, DisplayName: "Bob B"},
	})
	winner := expectOneWinner(t, "same-email race", errs)
	if _, err := f.control.LookupSSO(ctx, idp, subs[winner]); err != nil {
		t.Fatalf("winner route missing: %v", err)
	}
	if _, err := f.control.LookupSSO(ctx, idp, subs[1-winner]); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("loser route leaked: %v", err)
	}
	if f.countLocalSSO(f.famB.id) != 1 {
		t.Fatalf("famB local links = %d, want 1", f.countLocalSSO(f.famB.id))
	}

	// Concurrent links of the SAME subject targeting two different families
	// must not move the identity or leave a link in the losing family. When the
	// scheduler serializes the attempts, the later one finds the committed route
	// and resolves to it (an existing route wins over email), so every success
	// must resolve to the single routed family's user.
	famC := f.createFamily("Family C", "carol@example.test", "carol-pass-123", "", "")
	results, errs := runConcurrentResolve(f.router, ctx, allowLink, []auth.SSOIdentity{
		{Provider: idp, Subject: "shared-sub", Email: f.famA.admin.Email, DisplayName: "Alice"},
		{Provider: idp, Subject: "shared-sub", Email: famC.admin.Email, DisplayName: "Carol"},
	})
	route, err := f.control.LookupSSO(ctx, idp, "shared-sub")
	if err != nil {
		t.Fatalf("shared-sub route missing: %v (errs=%v)", err, errs)
	}
	families := map[string]*auth.User{f.famA.id: f.famA.admin, famC.id: famC.admin}
	wantUser, ok := families[route.FamilyID]
	if !ok || route.UserID != wantUser.ID {
		t.Fatalf("shared-sub route = %+v, want famA admin or famC admin", route)
	}
	successes := 0
	for i, err := range errs {
		if err != nil {
			if !errors.Is(err, auth.ErrSSONotPermitted) {
				t.Fatalf("same-subject cross-family race[%d]: got %v, want ErrSSONotPermitted", i, err)
			}
			continue
		}
		successes++
		if results[i].FamilyID != route.FamilyID || results[i].User == nil || results[i].User.ID != wantUser.ID {
			t.Fatalf("same-subject cross-family race[%d] = %+v, want routed family %s user %s", i, results[i], route.FamilyID, wantUser.ID)
		}
	}
	if successes == 0 {
		t.Fatalf("same-subject cross-family race: no winner: %v", errs)
	}
	for fam := range families {
		if fam != route.FamilyID && f.countLocalSSO(fam) != 0 {
			t.Fatalf("losing family %s got partial link", fam)
		}
	}
}

func TestTenantIdentityBrowserSSOPartialStateFailsClosed(t *testing.T) {
	t.Parallel()
	f := newTenantIdentityFixture(t, 1, false)
	ctx := context.Background()
	const idp = "https://idp.example.test"
	allowLink := auth.SSOPolicy{AllowEmailLinking: true, AllowProvisioning: true}

	// Control route without a local link fails closed (no email fallback).
	if err := f.control.WithSSORoute(ctx, idp, "control-only", f.famA.id, f.famA.admin.ID, nil); err != nil {
		t.Fatalf("register control-only: %v", err)
	}
	if _, err := f.router.ResolveBrowserSSO(ctx, auth.SSOIdentity{Provider: idp, Subject: "control-only", Email: f.famA.admin.Email}, allowLink); !errors.Is(err, auth.ErrSSONotPermitted) {
		t.Fatalf("control-only route: got %v, want ErrSSONotPermitted", err)
	}

	// A local-only link (interrupted first link) is adopted only by the same
	// user with a still-matching verified email; everything else fails closed
	// and creates no control route.
	f.execFamily(f.famA.id, `INSERT INTO sso_identities (provider, subject, user_id, created_at) VALUES (?, ?, ?, 1)`, idp, "local-only", f.famA.member.ID)
	if err := f.control.RegisterEmail(ctx, "stale@example.test", f.famA.id, f.famA.member.ID); err != nil {
		t.Fatalf("register stale email: %v", err)
	}
	for name, id := range map[string]auth.SSOIdentity{
		"other user":     {Provider: idp, Subject: "local-only", Email: f.famA.admin.Email},
		"email mismatch": {Provider: idp, Subject: "local-only", Email: "stale@example.test"},
		"other identity": {Provider: idp, Subject: "member-other", Email: f.famA.member.Email},
	} {
		if _, err := f.router.ResolveBrowserSSO(ctx, id, allowLink); !errors.Is(err, auth.ErrSSONotPermitted) {
			t.Fatalf("local-only %s: got %v, want ErrSSONotPermitted", name, err)
		}
		if _, err := f.control.LookupSSO(ctx, idp, id.Subject); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("local-only %s created control route: %v", name, err)
		}
	}
	got, err := f.router.ResolveBrowserSSO(ctx, auth.SSOIdentity{Provider: idp, Subject: "local-only", Email: f.famA.member.Email}, allowLink)
	if err != nil || got.FamilyID != f.famA.id || *got.User != *f.famA.member {
		t.Fatalf("adopt local-only = %+v (err=%v), want famA member", got, err)
	}
	if route, err := f.control.LookupSSO(ctx, idp, "local-only"); err != nil || route.UserID != f.famA.member.ID {
		t.Fatalf("adopted route = %+v (err=%v)", route, err)
	}
	if f.countLocalSSO(f.famA.id) != 1 {
		t.Fatalf("famA local links = %d, want 1", f.countLocalSSO(f.famA.id))
	}

	// Suspended family fails closed.
	if _, err := f.router.ResolveBrowserSSO(ctx, auth.SSOIdentity{Provider: idp, Subject: "bob-sub", Email: f.famB.admin.Email}, allowLink); err != nil {
		t.Fatalf("link bob: %v", err)
	}
	if err := f.control.UpdateFamily(ctx, f.famB.id, "Family B", "suspended"); err != nil {
		t.Fatalf("suspend famB: %v", err)
	}
	if _, err := f.router.ResolveBrowserSSO(ctx, auth.SSOIdentity{Provider: idp, Subject: "bob-sub", Email: f.famB.admin.Email}, allowLink); !errors.Is(err, auth.ErrSSONotPermitted) {
		t.Fatalf("suspended family browser SSO: got %v, want ErrSSONotPermitted", err)
	}
}

func runConcurrentResolve(r *TenantIdentityRouter, ctx context.Context, policy auth.SSOPolicy, ids []auth.SSOIdentity) ([]TenantSSOIdentity, []error) {
	results := make([]TenantSSOIdentity, len(ids))
	errs := make([]error, len(ids))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(idx int, identity auth.SSOIdentity) {
			defer wg.Done()
			<-start
			results[idx], errs[idx] = r.ResolveBrowserSSO(ctx, identity, policy)
		}(i, id)
	}
	close(start)
	wg.Wait()
	return results, errs
}

func expectOneWinner(t *testing.T, label string, errs []error) int {
	t.Helper()
	winner := -1
	for i, err := range errs {
		if err == nil {
			if winner != -1 {
				t.Fatalf("%s: multiple winners: %v", label, errs)
			}
			winner = i
		} else if !errors.Is(err, auth.ErrSSONotPermitted) {
			t.Fatalf("%s[%d]: got %v, want ErrSSONotPermitted", label, i, err)
		}
	}
	if winner == -1 {
		t.Fatalf("%s: no winner: %v", label, errs)
	}
	return winner
}

func TestTenantIdentityOIDCAccessTokenRouting(t *testing.T) {
	t.Parallel()
	f := newTenantIdentityFixture(t, 1, true)
	ctx := context.Background()
	iss := f.idp.srv.URL
	allowLink := auth.SSOPolicy{AllowEmailLinking: true}

	// Link one user in Family A and one user in Family B.
	if _, err := f.router.ResolveBrowserSSO(ctx, auth.SSOIdentity{Provider: iss, Subject: "sub-a", Email: f.famA.member.Email, DisplayName: "Member"}, allowLink); err != nil {
		t.Fatalf("link famA member: %v", err)
	}
	if _, err := f.router.ResolveBrowserSSO(ctx, auth.SSOIdentity{Provider: iss, Subject: "sub-b", Email: f.famB.admin.Email, DisplayName: "Bob"}, allowLink); err != nil {
		t.Fatalf("link famB admin: %v", err)
	}

	// Valid tokens route strictly by verified (iss, sub) and preserve scopes.
	gotA, err := f.router.AuthenticateAccessToken(ctx, f.idp.mint(t, "sub-a", "openid onshelf:read", nil))
	if err != nil {
		t.Fatalf("auth sub-a: %v", err)
	}
	if gotA.FamilyID != f.famA.id || *gotA.Grant.User != *f.famA.member || !gotA.Grant.Allows(auth.ScopeRead) || gotA.Grant.Allows(auth.ScopeWrite) {
		t.Fatalf("gotA = %+v %+v", gotA.FamilyID, gotA.Grant)
	}
	gotB, err := f.router.AuthenticateAccessToken(ctx, f.idp.mint(t, "sub-b", "onshelf:write", nil))
	if err != nil {
		t.Fatalf("auth sub-b: %v", err)
	}
	if gotB.FamilyID != f.famB.id || *gotB.Grant.User != *f.famB.admin || !gotB.Grant.Allows(auth.ScopeWrite) || !gotB.Grant.Allows(auth.ScopeRead) {
		t.Fatalf("gotB = %+v %+v", gotB.FamilyID, gotB.Grant)
	}

	// Hold the single pool slot to prove invalid, disabled, and unmapped tokens
	// fail closed before opening any family database (never email fallback or provisioning).
	held, err := f.pool.Acquire(f.famA.id)
	if err != nil {
		t.Fatalf("hold slot: %v", err)
	}
	disabledRouter := NewTenantIdentityRouter(f.control, f.pool, nil)
	if _, err := disabledRouter.AuthenticateAccessToken(ctx, f.idp.mint(t, "sub-a", "onshelf:read", nil)); !errors.Is(err, auth.ErrInvalidAccessToken) {
		t.Fatalf("disabled sso: got %v, want ErrInvalidAccessToken", err)
	}
	for name, raw := range map[string]string{
		"malformed":          "not-a-jwt",
		"wrong audience":     f.idp.mint(t, "sub-a", "onshelf:read", map[string]any{"aud": "https://other.test"}),
		"wrong issuer":       f.idp.mint(t, "sub-a", "onshelf:read", map[string]any{"iss": "https://evil.test"}),
		"unmapped with mail": f.idp.mint(t, "unmapped-sub", "onshelf:read", map[string]any{"email": f.famA.admin.Email, "email_verified": true}),
	} {
		_, err := f.router.AuthenticateAccessToken(ctx, raw)
		if !errors.Is(err, auth.ErrInvalidAccessToken) {
			t.Fatalf("%s: got %v, want ErrInvalidAccessToken", name, err)
		}
		if strings.Contains(err.Error(), raw) {
			t.Fatalf("%s: error leaked raw token", name)
		}
	}
	_ = held.Release()
}

func TestTenantIdentityOIDCAccessTokenDriftFailsClosed(t *testing.T) {
	t.Parallel()
	f := newTenantIdentityFixture(t, 1, true)
	ctx := context.Background()
	iss := f.idp.srv.URL

	// Control route without a local link fails closed.
	if err := f.control.WithSSORoute(ctx, iss, "missing-local", f.famA.id, f.famA.admin.ID, nil); err != nil {
		t.Fatalf("register missing-local: %v", err)
	}
	if _, err := f.router.AuthenticateAccessToken(ctx, f.idp.mint(t, "missing-local", "onshelf:read", nil)); !errors.Is(err, auth.ErrInvalidAccessToken) {
		t.Fatalf("missing local link: got %v, want ErrInvalidAccessToken", err)
	}

	// Local link pointing to a different user than control.db fails closed.
	if err := f.control.WithSSORoute(ctx, iss, "wrong-user", f.famA.id, f.famA.admin.ID, nil); err != nil {
		t.Fatalf("register wrong-user: %v", err)
	}
	f.execFamily(f.famA.id, `INSERT INTO sso_identities (provider, subject, user_id, created_at) VALUES (?, ?, ?, 1)`, iss, "wrong-user", f.famA.member.ID)
	if _, err := f.router.AuthenticateAccessToken(ctx, f.idp.mint(t, "wrong-user", "onshelf:read", nil)); !errors.Is(err, auth.ErrInvalidAccessToken) {
		t.Fatalf("mismatched local user: got %v, want ErrInvalidAccessToken", err)
	}

	// Suspended family fails closed.
	if _, err := f.router.ResolveBrowserSSO(ctx, auth.SSOIdentity{Provider: iss, Subject: "sub-b", Email: f.famB.admin.Email, DisplayName: "Bob"}, auth.SSOPolicy{AllowEmailLinking: true}); err != nil {
		t.Fatalf("link bob: %v", err)
	}
	if err := f.control.UpdateFamily(ctx, f.famB.id, "Family B", "suspended"); err != nil {
		t.Fatalf("suspend famB: %v", err)
	}
	if _, err := f.router.AuthenticateAccessToken(ctx, f.idp.mint(t, "sub-b", "onshelf:read", nil)); !errors.Is(err, auth.ErrInvalidAccessToken) {
		t.Fatalf("suspended family token: got %v, want ErrInvalidAccessToken", err)
	}

	// Control store failures stay distinct from ErrInvalidAccessToken.
	if err := f.control.Close(); err != nil {
		t.Fatalf("close control: %v", err)
	}
	if _, err := f.router.AuthenticateAccessToken(ctx, f.idp.mint(t, "sub-b", "onshelf:read", nil)); err == nil || errors.Is(err, auth.ErrInvalidAccessToken) {
		t.Fatalf("closed control store: got %v, want non-ErrInvalidAccessToken", err)
	}
}

func TestTenantIdentityInactiveFamilyAndReactivation(t *testing.T) {
	t.Parallel()
	f := newTenantIdentityFixture(t, 1, true)
	ctx := context.Background()
	iss := f.idp.srv.URL
	allowLink := auth.SSOPolicy{AllowEmailLinking: true}

	if _, err := f.router.ResolveBrowserSSO(ctx, auth.SSOIdentity{Provider: iss, Subject: "bob-sub", Email: f.famB.admin.Email, DisplayName: "Bob"}, allowLink); err != nil {
		t.Fatalf("link bob: %v", err)
	}
	famC := f.createFamily("Family C", "carol@example.test", "carol-pass-123", "", "")

	vanishedID := db.NewID()
	f.execControl(`INSERT INTO email_routes (email, family_id, user_id) VALUES (?, ?, ?)`, "vanished@example.test", vanishedID, db.NewID())
	f.execControl(`INSERT INTO sso_routes (issuer, subject, family_id, user_id) VALUES (?, ?, ?, ?)`, iss, "vanished-sub", vanishedID, db.NewID())
	if err := f.control.UpdateFamily(ctx, f.famB.id, "", db.FamilySuspended); err != nil {
		t.Fatalf("suspend famB: %v", err)
	}
	if err := f.control.UpdateFamily(ctx, famC.id, "", db.FamilySuspended); err != nil {
		t.Fatalf("suspend famC: %v", err)
	}

	// Hold the single pool slot on Family A to prove suspended and vanished
	// identity checks reject without opening storage or requiring a pool slot.
	held, err := f.pool.Acquire(f.famA.id)
	if err != nil {
		t.Fatalf("hold slot: %v", err)
	}
	for name, id := range map[string]auth.SSOIdentity{
		"suspended known": {Provider: iss, Subject: "bob-sub", Email: f.famB.admin.Email},
		"suspended link":  {Provider: iss, Subject: "carol-sub", Email: famC.admin.Email, DisplayName: "Carol"},
		"vanished known":  {Provider: iss, Subject: "vanished-sub", Email: "vanished@example.test"},
		"vanished link":   {Provider: iss, Subject: "vanished-link-sub", Email: "vanished@example.test"},
	} {
		if _, err := f.router.ResolveBrowserSSO(ctx, id, allowLink); !errors.Is(err, auth.ErrSSONotPermitted) {
			t.Fatalf("%s browser SSO: got %v, want ErrSSONotPermitted", name, err)
		}
	}
	for name, sub := range map[string]string{"suspended": "bob-sub", "vanished": "vanished-sub"} {
		if _, err := f.router.AuthenticateAccessToken(ctx, f.idp.mint(t, sub, "onshelf:read", nil)); !errors.Is(err, auth.ErrInvalidAccessToken) {
			t.Fatalf("%s access token: got %v, want ErrInvalidAccessToken", name, err)
		}
	}
	if err := held.Release(); err != nil {
		t.Fatalf("release slot: %v", err)
	}

	// Confirm no control route, local link, or vanished family directory was created.
	for _, sub := range []string{"carol-sub", "vanished-link-sub"} {
		if _, err := f.control.LookupSSO(ctx, iss, sub); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("rejected link created control route for %q: %v", sub, err)
		}
	}
	if _, err := os.Stat(filepath.Join(f.familiesDir, vanishedID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("vanished family storage opened: %v", err)
	}
	if n := f.countLocalSSO(f.famB.id); n != 1 {
		t.Fatalf("famB local links while suspended = %d, want 1", n)
	}
	if n := f.countLocalSSO(famC.id); n != 0 {
		t.Fatalf("famC local links while suspended = %d, want 0", n)
	}

	// Reactivate both families and verify sign-in, token resolution, and linking recover.
	if err := f.control.UpdateFamily(ctx, f.famB.id, "", db.FamilyActive); err != nil {
		t.Fatalf("reactivate famB: %v", err)
	}
	if err := f.control.UpdateFamily(ctx, famC.id, "", db.FamilyActive); err != nil {
		t.Fatalf("reactivate famC: %v", err)
	}
	gotBob, err := f.router.ResolveBrowserSSO(ctx, auth.SSOIdentity{Provider: iss, Subject: "bob-sub", Email: f.famB.admin.Email}, allowLink)
	if err != nil || gotBob.FamilyID != f.famB.id || *gotBob.User != *f.famB.admin {
		t.Fatalf("reactivated bob browser SSO = %+v (err=%v)", gotBob, err)
	}
	grant, err := f.router.AuthenticateAccessToken(ctx, f.idp.mint(t, "bob-sub", "onshelf:read", nil))
	if err != nil || grant.FamilyID != f.famB.id || *grant.Grant.User != *f.famB.admin || !grant.Grant.Allows(auth.ScopeRead) || grant.Grant.Allows(auth.ScopeWrite) {
		t.Fatalf("reactivated bob access token = %+v (err=%v)", grant, err)
	}
	gotCarol, err := f.router.ResolveBrowserSSO(ctx, auth.SSOIdentity{Provider: iss, Subject: "carol-sub", Email: famC.admin.Email, DisplayName: "Carol"}, allowLink)
	if err != nil || gotCarol.FamilyID != famC.id || *gotCarol.User != *famC.admin {
		t.Fatalf("reactivated carol link = %+v (err=%v)", gotCarol, err)
	}
	if route, err := f.control.LookupSSO(ctx, iss, "carol-sub"); err != nil || route != (db.ControlRoute{FamilyID: famC.id, UserID: famC.admin.ID}) {
		t.Fatalf("reactivated carol control route = %+v (err=%v)", route, err)
	}
	if n := f.countLocalSSO(famC.id); n != 1 {
		t.Fatalf("famC local links after reactivation = %d, want 1", n)
	}
}

func TestTenantIdentityFamilyScopedAuthStore(t *testing.T) {
	t.Parallel()
	f := newTenantIdentityFixture(t, 1, false)
	ctx := context.Background()

	// Issue a family-scoped API key in Family A through the identity router's store.
	var rawKey string
	err := f.router.withFamilyAuth(ctx, f.famA.id, auth.ErrUnauthorized, func(store *auth.Store) error {
		_, raw, err := store.CreateAPIKey(ctx, f.famA.member.ID, "scoped")
		rawKey = raw
		return err
	})
	if err != nil {
		t.Fatalf("issue family A key: %v", err)
	}
	if id, ok := auth.APIKeyFamilyID(rawKey); !ok || id != f.famA.id {
		t.Fatalf("issued key family = %q ok=%v, want %q", id, ok, f.famA.id)
	}

	// A legacy (unscoped) key written directly to Family A must be rejected by the scoped store.
	lease, err := f.pool.Acquire(f.famA.id)
	if err != nil {
		t.Fatalf("acquire family A: %v", err)
	}
	_, legacyKey, err := auth.NewStore(lease.DB).CreateAPIKey(ctx, f.famA.member.ID, "legacy")
	if relErr := lease.Release(); err == nil {
		err = relErr
	}
	if err != nil {
		t.Fatalf("issue legacy key: %v", err)
	}

	err = f.router.withFamilyAuth(ctx, f.famA.id, auth.ErrUnauthorized, func(store *auth.Store) error {
		if u, err := store.AuthenticateAPIKey(ctx, rawKey); err != nil || u.ID != f.famA.member.ID {
			t.Fatalf("own family key: user=%v err=%v", u, err)
		}
		if _, err := store.AuthenticateAPIKey(ctx, legacyKey); !errors.Is(err, auth.ErrUnauthorized) {
			t.Fatalf("legacy key in scoped store: got %v, want ErrUnauthorized", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("authenticate in family A: %v", err)
	}

	// Family A's key must not authenticate in Family B.
	err = f.router.withFamilyAuth(ctx, f.famB.id, auth.ErrUnauthorized, func(store *auth.Store) error {
		if _, err := store.AuthenticateAPIKey(ctx, rawKey); !errors.Is(err, auth.ErrUnauthorized) {
			t.Fatalf("other-family key in family B: got %v, want ErrUnauthorized", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("authenticate in family B: %v", err)
	}
}

func TestTenantIdentityWithFamilyAuthInvalidFamilyFailsClosed(t *testing.T) {
	t.Parallel()
	f := newTenantIdentityFixture(t, 1, false)
	ctx := context.Background()

	suspended := f.createFamily("Family S", "sam@example.test", "sam-pass-123", "", "")
	if err := f.control.UpdateFamily(ctx, suspended.id, "", db.FamilySuspended); err != nil {
		t.Fatalf("suspend family: %v", err)
	}

	for name, familyID := range map[string]string{
		"malformed family": "not-a-family",
		"suspended family": suspended.id,
		"unknown family":   db.NewID(),
	} {
		called := false
		err := f.router.withFamilyAuth(ctx, familyID, auth.ErrSSONotPermitted, func(*auth.Store) error {
			called = true
			return nil
		})
		if err == nil {
			t.Fatalf("%s: got nil error, want rejection", name)
		}
		if called {
			t.Fatalf("%s: callback invoked for invalid family", name)
		}
	}
}
