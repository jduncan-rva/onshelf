package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/tenant"
)

var errFamilyMemberLimit = errors.New("family member limit reached")

// tenantAccounts coordinates password accounts between the control registry
// and per-family databases. The two SQLite files never share a transaction, so
// every cross-file step either commits its route last or compensates locally.
type tenantAccounts struct {
	control    *db.Control
	pool       *tenant.Pool
	maxMembers int
	// createMu serializes local user creation with orphan repair so a repair
	// never deletes a concurrent creation that has not registered its route yet.
	createMu sync.Mutex
}

func newTenantAccounts(control *db.Control, pool *tenant.Pool) *tenantAccounts {
	return &tenantAccounts{control: control, pool: pool}
}

// accountSession is a freshly issued native session in a family.
type accountSession struct {
	FamilyID string
	User     *auth.User
	Token    string
	Expires  time.Time
}

// Setup creates the first family. The family database and its initial admin
// are staged under a new ID and only become routable when PublishBootstrap
// commits; losers and failures drop their unpublished storage.
func (a *tenantAccounts) Setup(ctx context.Context, email, displayName, password string) (accountSession, error) {
	families, err := a.control.ListFamilies(ctx)
	if err != nil {
		return accountSession{}, err
	}
	if len(families) > 0 {
		return accountSession{}, auth.ErrAlreadySetUp
	}
	id := db.NewID()
	lease, err := a.pool.Acquire(id)
	if err != nil {
		return accountSession{}, errors.Join(fmt.Errorf("stage family: %w", err), a.discard(id))
	}
	sess, published, err := a.publishStaged(ctx, lease.DB, id, email, displayName, password)
	err = errors.Join(err, lease.Release())
	if !published {
		return accountSession{}, errors.Join(err, a.discard(id))
	}
	if err != nil {
		return accountSession{}, err
	}
	return sess, nil
}

// publishStaged reports published=false only when the family is known not to
// be registered; an unknown outcome keeps the storage rather than risk
// dropping a routable family.
func (a *tenantAccounts) publishStaged(ctx context.Context, conn *sql.DB, id, email, displayName, password string) (accountSession, bool, error) {
	store, err := auth.NewFamilyStore(conn, id)
	if err != nil {
		return accountSession{}, false, err
	}
	u, err := store.SetupAdmin(ctx, email, displayName, password)
	if err != nil {
		return accountSession{}, false, err
	}
	if _, err := a.control.PublishBootstrap(ctx, id, u.DisplayName+"'s Library", u.Email, u.ID); err != nil {
		if errors.Is(err, db.ErrAlreadyBootstrapped) {
			return accountSession{}, false, auth.ErrAlreadySetUp
		}
		_, lookupErr := a.control.Family(context.WithoutCancel(ctx), id)
		if errors.Is(lookupErr, sql.ErrNoRows) {
			return accountSession{}, false, err
		}
		if lookupErr != nil {
			return accountSession{}, true, errors.Join(err, fmt.Errorf("confirm family %s publication: %w", id, lookupErr))
		}
	}
	tok, exp, err := store.CreateSession(ctx, u.ID)
	if err != nil {
		return accountSession{}, true, err
	}
	return accountSession{FamilyID: id, User: u, Token: tok, Expires: exp}, true, nil
}

func (a *tenantAccounts) discard(id string) error {
	if err := a.pool.Drop(id); err != nil {
		return fmt.Errorf("discard unpublished family %s: %w", id, err)
	}
	return nil
}

// Login routes by normalized email to the exact registered user. Unrouted
// emails spend the same bcrypt work and return the same error as a wrong
// password, so responses never reveal which emails or families exist.
func (a *tenantAccounts) Login(ctx context.Context, email, password string) (accountSession, error) {
	route, err := a.control.LookupEmail(ctx, email)
	if errors.Is(err, sql.ErrNoRows) {
		auth.DummyPasswordCheck(password)
		return accountSession{}, auth.ErrInvalidCreds
	}
	if err != nil {
		return accountSession{}, err
	}
	_, lease, err := a.pool.AcquireActive(ctx, a.control, route.FamilyID)
	if errors.Is(err, tenant.ErrInactive) {
		auth.DummyPasswordCheck(password)
		return accountSession{}, auth.ErrInvalidCreds
	}
	if err != nil {
		return accountSession{}, err
	}
	sess, err := loginRouted(ctx, lease.DB, route, email, password)
	if err = errors.Join(err, lease.Release()); err != nil {
		return accountSession{}, err
	}
	return sess, nil
}

func loginRouted(ctx context.Context, conn *sql.DB, route db.ControlRoute, email, password string) (accountSession, error) {
	store, err := auth.NewFamilyStore(conn, route.FamilyID)
	if err != nil {
		return accountSession{}, err
	}
	u, tok, exp, err := store.LoginPasswordForUser(ctx, route.UserID, email, password)
	if err != nil {
		return accountSession{}, err
	}
	return accountSession{FamilyID: route.FamilyID, User: u, Token: tok, Expires: exp}, nil
}

// CreateUser adds a member or admin to the leased family and registers its
// global email route. The local row is unroutable until the route commits;
// any failure deletes it, and a leftover from a crash is repaired on retry.
func (a *tenantAccounts) CreateUser(ctx context.Context, conn *sql.DB, familyID, email, displayName, password, role string) (*auth.User, error) {
	store, err := auth.NewFamilyStore(conn, familyID)
	if err != nil {
		return nil, err
	}
	a.createMu.Lock()
	defer a.createMu.Unlock()
	if err := a.checkMemberLimit(ctx, conn, familyID); err != nil {
		return nil, err
	}
	u, err := store.CreateUser(ctx, email, displayName, password, role)
	if errors.Is(err, auth.ErrEmailTaken) {
		if err := a.repairUnrouted(ctx, conn, familyID, email); err != nil {
			return nil, err
		}
		u, err = store.CreateUser(ctx, email, displayName, password, role)
	}
	if err != nil {
		return nil, err
	}
	err = a.control.RegisterEmail(ctx, u.Email, familyID, u.ID)
	if err == nil {
		return u, nil
	}
	cleanupCtx := context.WithoutCancel(ctx)
	if errors.Is(err, db.ErrRouteConflict) {
		return nil, errors.Join(auth.ErrEmailTaken, dropUnroutedUser(cleanupCtx, conn, u.ID))
	}
	route, lookupErr := a.control.LookupEmail(cleanupCtx, u.Email)
	switch {
	case lookupErr == nil && route == (db.ControlRoute{FamilyID: familyID, UserID: u.ID}):
		return u, nil
	case lookupErr == nil || errors.Is(lookupErr, sql.ErrNoRows):
		return nil, errors.Join(err, dropUnroutedUser(cleanupCtx, conn, u.ID))
	default:
		// Unknown outcome: keep the row; a retry repairs it if it stayed unrouted.
		return nil, errors.Join(err, fmt.Errorf("confirm email route: %w", lookupErr))
	}
}

func (a *tenantAccounts) checkMemberLimit(ctx context.Context, conn *sql.DB, familyID string) error {
	if a.maxMembers == 0 {
		return nil
	}
	count, candidates, err := memberLimitCandidates(ctx, conn, familyID)
	if err != nil {
		return fmt.Errorf("count family users: %w", err)
	}
	if count < a.maxMembers {
		return nil
	}
	// Unrouted staging rows don't use a slot, but may belong to an operator
	// create in flight. Only the same-email repair path may delete a row.
	for _, candidate := range candidates {
		unrouted, err := a.isUnrouted(ctx, candidate.email, candidate.local)
		if err != nil {
			return err
		}
		if unrouted {
			count--
		}
	}
	if count >= a.maxMembers {
		return errFamilyMemberLimit
	}
	return nil
}

type memberLimitCandidate struct {
	email string
	local db.ControlRoute
}

func memberLimitCandidates(ctx context.Context, conn *sql.DB, familyID string) (int, []memberLimitCandidate, error) {
	rows, err := conn.QueryContext(ctx, `SELECT id, email, (`+unusedPasswordUser+`) FROM users`)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	var count int
	var candidates []memberLimitCandidate
	for rows.Next() {
		candidate := memberLimitCandidate{local: db.ControlRoute{FamilyID: familyID}}
		var unused bool
		if err := rows.Scan(&candidate.local.UserID, &candidate.email, &unused); err != nil {
			return 0, nil, err
		}
		count++
		if unused {
			candidates = append(candidates, candidate)
		}
	}
	return count, candidates, rows.Err()
}

func (a *tenantAccounts) isUnrouted(ctx context.Context, email string, local db.ControlRoute) (bool, error) {
	route, err := a.control.LookupEmail(ctx, email)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	return err == nil && route != local, err
}

// repairUnrouted deletes the local password user holding email when the
// control registry does not route that email to it. Anything else is a real
// duplicate.
func (a *tenantAccounts) repairUnrouted(ctx context.Context, conn *sql.DB, familyID, email string) error {
	var localID string
	err := conn.QueryRowContext(ctx, `SELECT id FROM users WHERE email = ?`, strings.ToLower(strings.TrimSpace(email))).Scan(&localID)
	if errors.Is(err, sql.ErrNoRows) {
		return auth.ErrEmailTaken
	}
	if err != nil {
		return fmt.Errorf("lookup local user: %w", err)
	}
	unrouted, err := a.isUnrouted(ctx, email, db.ControlRoute{FamilyID: familyID, UserID: localID})
	if err != nil {
		return err
	}
	if !unrouted {
		return auth.ErrEmailTaken
	}
	if err := dropUnroutedUser(ctx, conn, localID); err != nil {
		return errors.Join(auth.ErrEmailTaken, err)
	}
	return nil
}

const unusedPasswordUser = `password_hash != ''
	AND NOT EXISTS (SELECT 1 FROM sso_identities WHERE user_id = users.id)
	AND NOT EXISTS (SELECT 1 FROM sessions WHERE user_id = users.id)
	AND NOT EXISTS (SELECT 1 FROM api_keys WHERE user_id = users.id)`

// dropUnroutedUser deletes a password user that has never been usable: no SSO
// link, session or API key. It refuses to touch any other account.
func dropUnroutedUser(ctx context.Context, conn *sql.DB, userID string) error {
	res, err := conn.ExecContext(ctx, `DELETE FROM users WHERE id = ? AND `+unusedPasswordUser, userID)
	if err := requireDeleted(res, err); err != nil {
		return fmt.Errorf("remove unrouted user %s: %w", userID, err)
	}
	return nil
}

func requireDeleted(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("user is in use or missing")
	}
	return nil
}
