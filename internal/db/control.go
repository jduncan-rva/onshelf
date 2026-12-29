package db

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

//go:embed control_schema.sql
var controlSchema string

// OpenControl opens the instance registry without applying household migrations.
func OpenControl(path string) (*Control, error) {
	if path == ":memory:" {
		return nil, fmt.Errorf("open control: in-memory databases are not supported")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, fmt.Errorf("create control directory: %w", err)
	}
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		return nil, fmt.Errorf("open control: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(controlSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize control: %w", err)
	}
	return &Control{db}, nil
}

// OpenExistingControl opens an initialized registry without applying setup or
// changing its journal mode. It is intended for read-only offline inspection.
func OpenExistingControl(path string) (*Control, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve control registry: %w", err)
	}
	uri := (&url.URL{Scheme: "file", Path: filepath.ToSlash(absolute), RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}).String()
	conn, err := sql.Open("sqlite", uri)
	if err != nil {
		return nil, fmt.Errorf("open existing control: %w", err)
	}
	conn.SetMaxOpenConns(1)
	for _, table := range []string{"families", "email_routes", "sso_routes", "instance_admins", "openwarnings_state"} {
		var exists bool
		if err := conn.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?)`, table).Scan(&exists); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("validate control registry: %w", err)
		}
		if !exists {
			_ = conn.Close()
			return nil, fmt.Errorf("control registry is uninitialized: missing table %s", table)
		}
	}
	return &Control{conn}, nil
}

type Control struct{ db *sql.DB }

func (c *Control) Close() error { return c.db.Close() }

type Family struct {
	ID, Name, Status     string
	CreatedAt, UpdatedAt int64
}

// Durable family statuses. Only active admits work; suspended may be
// reactivated; deleting is terminal and non-routable until DeleteFamily
// removes the control rows after storage cleanup.
const (
	FamilyActive    = "active"
	FamilySuspended = "suspended"
	FamilyDeleting  = "deleting"
)

var (
	ErrAlreadyBootstrapped   = errors.New("control: a family is already registered")
	ErrRouteConflict         = errors.New("control: identity route already registered")
	ErrInvalidFamilyStatus   = errors.New("control: family status must be active or suspended")
	ErrFamilyTransition      = errors.New("control: family lifecycle transition not allowed")
	ErrInstanceAdminRequired = errors.New("control: change would leave no active family with an instance admin")
)

func controlNonempty(values ...string) error {
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("control: values must not be empty")
		}
	}
	return nil
}

func settableFamilyStatus(status string) error {
	if status != FamilyActive && status != FamilySuspended {
		return fmt.Errorf("%w: %q", ErrInvalidFamilyStatus, status)
	}
	return nil
}

func (c *Control) Family(ctx context.Context, id string) (Family, error) {
	var f Family
	err := c.db.QueryRowContext(ctx, `SELECT id, name, status, created_at, updated_at FROM families WHERE id = ?`, id).Scan(&f.ID, &f.Name, &f.Status, &f.CreatedAt, &f.UpdatedAt)
	if err != nil {
		return Family{}, fmt.Errorf("lookup family: %w", err)
	}
	return f, nil
}

// UpdateFamily changes only the non-empty fields so concurrent rename and
// status updates never overwrite each other. Deleting families are immutable
// and status may only be active or suspended.
func (c *Control) UpdateFamily(ctx context.Context, id, name, status string) error {
	if err := controlNonempty(id, name+status); err != nil {
		return err
	}
	if name != "" {
		if err := controlNonempty(name); err != nil {
			return err
		}
	}
	if status != "" {
		if err := settableFamilyStatus(status); err != nil {
			return err
		}
	}
	return c.transition(ctx, "update family", id, func(tx *sql.Tx, cur Family) error {
		if cur.Status == FamilyDeleting {
			return ErrFamilyTransition
		}
		_, err := tx.ExecContext(ctx, `UPDATE families SET name = CASE WHEN ?1 = '' THEN name ELSE ?1 END,
			status = CASE WHEN ?2 = '' THEN status ELSE ?2 END, updated_at = ?3 WHERE id = ?4`, name, status, time.Now().UnixMilli(), id)
		return err
	})
}

// MarkFamilyDeleting durably makes a family non-routable before storage
// cleanup. Retrying on an already deleting family returns it unchanged.
func (c *Control) MarkFamilyDeleting(ctx context.Context, id string) (Family, error) {
	var f Family
	err := c.transition(ctx, "mark family deleting", id, func(tx *sql.Tx, cur Family) error {
		f = cur
		if cur.Status == FamilyDeleting {
			return nil
		}
		f.Status, f.UpdatedAt = FamilyDeleting, time.Now().UnixMilli()
		_, err := tx.ExecContext(ctx, `UPDATE families SET status = ?, updated_at = ? WHERE id = ?`, f.Status, f.UpdatedAt, id)
		return err
	})
	if err != nil {
		return Family{}, err
	}
	return f, nil
}

// DeleteFamily finalizes deletion of a family already marked deleting by
// removing its family, route and grant rows.
func (c *Control) DeleteFamily(ctx context.Context, id string) error {
	return c.transition(ctx, "delete family", id, func(tx *sql.Tx, cur Family) error {
		if cur.Status != FamilyDeleting {
			return ErrFamilyTransition
		}
		for _, query := range []string{
			`DELETE FROM email_routes WHERE family_id = ?`,
			`DELETE FROM sso_routes WHERE family_id = ?`,
			`DELETE FROM instance_admins WHERE family_id = ?`,
			`DELETE FROM families WHERE id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, query, id); err != nil {
				return fmt.Errorf("%s: %w", query, err)
			}
		}
		return nil
	})
}

// transition locks the family row with a no-op write (so competing SQLite
// connections serialize instead of failing a read-to-write upgrade), runs fn,
// and rejects the change if it loses the last countable instance-admin grant
// or the last active family holding one. Grants of deleting families do not count.
func (c *Control) transition(ctx context.Context, op, id string, fn func(*sql.Tx, Family) error) error {
	return c.write(ctx, op, func(tx *sql.Tx) error {
		var cur Family
		err := tx.QueryRowContext(ctx, `UPDATE families SET status = status WHERE id = ?
			RETURNING id, name, status, created_at, updated_at`, id).Scan(&cur.ID, &cur.Name, &cur.Status, &cur.CreatedAt, &cur.UpdatedAt)
		if err != nil {
			return err
		}
		grants, active, err := instanceAdminState(ctx, tx)
		if err != nil {
			return err
		}
		if err := fn(tx, cur); err != nil {
			return err
		}
		grantsAfter, activeAfter, err := instanceAdminState(ctx, tx)
		if err != nil {
			return err
		}
		if grants > 0 && grantsAfter == 0 || active > 0 && activeAfter == 0 {
			return ErrInstanceAdminRequired
		}
		return nil
	})
}

func instanceAdminState(ctx context.Context, tx *sql.Tx) (grants, active int, err error) {
	err = tx.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(f.status = 'active'), 0)
		FROM instance_admins a JOIN families f ON f.id = a.family_id WHERE f.status <> 'deleting'`).Scan(&grants, &active)
	if err != nil {
		return 0, 0, fmt.Errorf("count instance admins: %w", err)
	}
	return grants, active, nil
}

// ListFamilies returns all families in creation order, breaking ties by ID.
func (c *Control) ListFamilies(ctx context.Context) ([]Family, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT id, name, status, created_at, updated_at FROM families ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("list families: %w", err)
	}
	defer rows.Close()
	families := []Family{}
	for rows.Next() {
		var f Family
		if err := rows.Scan(&f.ID, &f.Name, &f.Status, &f.CreatedAt, &f.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan family: %w", err)
		}
		families = append(families, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list families: %w", err)
	}
	return families, nil
}

// PublishBootstrap publishes the first initialized family with its owner's
// email route and instance-admin grant.
func (c *Control) PublishBootstrap(ctx context.Context, familyID, name, email, userID string) (Family, error) {
	return c.publish(ctx, true, true, familyID, name, email, userID)
}

// PublishFamily publishes an additional initialized active family and its
// initial admin's normalized email route without an instance-admin grant.
// A duplicate route returns ErrRouteConflict and publishes nothing.
func (c *Control) PublishFamily(ctx context.Context, familyID, name, email, userID string) (Family, error) {
	return c.publish(ctx, false, false, familyID, name, email, userID)
}

// PublishFamilyWithInstanceAdmin publishes an active family, its initial
// admin's email route, and that user's instance-admin grant atomically.
func (c *Control) PublishFamilyWithInstanceAdmin(ctx context.Context, familyID, name, email, userID string) (Family, error) {
	return c.publish(ctx, false, true, familyID, name, email, userID)
}

// publish starts with a write so concurrent SQLite connections serialize the
// bootstrap emptiness test and the insert without a read-to-write lock upgrade.
func (c *Control) publish(ctx context.Context, bootstrap, instanceAdmin bool, familyID, name, email, userID string) (Family, error) {
	if err := controlNonempty(familyID, name, email, userID); err != nil {
		return Family{}, err
	}
	op := "publish family"
	if bootstrap {
		op = "publish bootstrap"
	}
	now := time.Now().UnixMilli()
	f := Family{familyID, name, FamilyActive, now, now}
	err := c.write(ctx, op, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `INSERT INTO families (id, name, status, created_at, updated_at)
			SELECT ?, ?, ?, ?, ? WHERE NOT ? OR NOT EXISTS (SELECT 1 FROM families)`, f.ID, f.Name, f.Status, f.CreatedAt, f.UpdatedAt, bootstrap)
		if err := requireChange(result, err, ErrAlreadyBootstrapped); err != nil {
			return err
		}
		if err := insertEmailRoute(ctx, tx, email, familyID, userID); err != nil {
			return fmt.Errorf("register owner email: %w", err)
		}
		if !instanceAdmin {
			return nil
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO instance_admins (family_id, user_id) VALUES (?, ?)`, familyID, userID)
		if err != nil {
			return fmt.Errorf("grant owner instance admin: %w", err)
		}
		return nil
	})
	if err != nil {
		return Family{}, err
	}
	return f, nil
}

func (c *Control) write(ctx context.Context, op string, fn func(*sql.Tx) error) error {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%s: begin: %w", op, err)
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%s: commit: %w", op, err)
	}
	return nil
}

func requireChange(result sql.Result, err, noChange error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return noChange
	}
	return nil
}

type ControlRoute struct{ FamilyID, UserID string }

func (c *Control) RegisterEmail(ctx context.Context, email, familyID, userID string) error {
	if err := controlNonempty(email, familyID, userID); err != nil {
		return err
	}
	return c.write(ctx, "register email", func(tx *sql.Tx) error {
		return insertEmailRoute(ctx, tx, email, familyID, userID)
	})
}

// PublishAccount registers an account's normalized global email route and,
// when instanceAdmin is true, grants instance-admin access in the same
// control transaction.
func (c *Control) PublishAccount(ctx context.Context, email, familyID, userID string, instanceAdmin bool) error {
	if err := controlNonempty(email, familyID, userID); err != nil {
		return err
	}
	return c.write(ctx, "publish account", func(tx *sql.Tx) error {
		var status string
		if err := tx.QueryRowContext(ctx, `UPDATE families SET status = status WHERE id = ? RETURNING status`, familyID).Scan(&status); err != nil {
			return fmt.Errorf("lookup family: %w", err)
		}
		if status == FamilyDeleting {
			return ErrFamilyTransition
		}
		if err := insertEmailRoute(ctx, tx, email, familyID, userID); err != nil {
			return err
		}
		if instanceAdmin {
			if _, err := tx.ExecContext(ctx, `INSERT INTO instance_admins (family_id, user_id) VALUES (?, ?)`, familyID, userID); err != nil {
				return fmt.Errorf("grant instance admin: %w", err)
			}
		}
		return nil
	})
}

func insertEmailRoute(ctx context.Context, tx *sql.Tx, email, familyID, userID string) error {
	result, err := tx.ExecContext(ctx, `INSERT INTO email_routes (email, family_id, user_id)
		VALUES (?, ?, ?) ON CONFLICT (email) DO NOTHING`, normalizeRouteEmail(email), familyID, userID)
	return requireChange(result, err, ErrRouteConflict)
}

func normalizeRouteEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func (c *Control) LookupEmail(ctx context.Context, email string) (ControlRoute, error) {
	var r ControlRoute
	err := c.db.QueryRowContext(ctx, `SELECT family_id, user_id FROM email_routes WHERE email = ?`, normalizeRouteEmail(email)).Scan(&r.FamilyID, &r.UserID)
	if err != nil {
		return r, fmt.Errorf("lookup email: %w", err)
	}
	return r, nil
}

// WithSSORoute reserves the exact issuer and subject in a control transaction
// before invoking writeLocal (nil means reserve only). The route is committed
// only if writeLocal succeeds; a write error rolls the reservation back so the
// caller can retry. A conflicting route returns ErrRouteConflict and never
// invokes writeLocal. writeLocal must not access this registry; the caller owns
// any cross-database recovery.
func (c *Control) WithSSORoute(ctx context.Context, issuer, subject, familyID, userID string, writeLocal func() error) error {
	if err := controlNonempty(issuer, subject, familyID, userID); err != nil {
		return err
	}
	return c.write(ctx, "register SSO", func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `INSERT INTO sso_routes (issuer, subject, family_id, user_id)
			VALUES (?, ?, ?, ?) ON CONFLICT (issuer, subject) DO NOTHING`, issuer, subject, familyID, userID)
		return finishRoute(requireChange(result, err, ErrRouteConflict), writeLocal)
	})
}

func finishRoute(err error, writeLocal func() error) error {
	if err != nil || writeLocal == nil {
		return err
	}
	if err := writeLocal(); err != nil {
		return fmt.Errorf("write local identity: %w", err)
	}
	return nil
}

func (c *Control) LookupSSO(ctx context.Context, issuer, subject string) (ControlRoute, error) {
	var r ControlRoute
	err := c.db.QueryRowContext(ctx, `SELECT family_id, user_id FROM sso_routes WHERE issuer = ? AND subject = ?`, issuer, subject).Scan(&r.FamilyID, &r.UserID)
	if err != nil {
		return r, fmt.Errorf("lookup SSO: %w", err)
	}
	return r, nil
}

// InstanceAdminGrant identifies a control-plane grant and its optional email route.
type InstanceAdminGrant struct {
	FamilyID   string  `json:"family_id"`
	FamilyName string  `json:"family_name"`
	UserID     string  `json:"user_id"`
	Email      *string `json:"email"`
}

// ListInstanceAdmins lists all current grants from the control registry,
// independent of family status. For multiple routes it uses the first email
// in lexical order.
func (c *Control) ListInstanceAdmins(ctx context.Context) ([]InstanceAdminGrant, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT a.family_id, f.name, a.user_id,
		(SELECT MIN(e.email) FROM email_routes e WHERE e.family_id = a.family_id AND e.user_id = a.user_id)
		FROM instance_admins a JOIN families f ON f.id = a.family_id
		ORDER BY a.family_id, a.user_id`)
	if err != nil {
		return nil, fmt.Errorf("list instance admins: %w", err)
	}
	defer rows.Close()
	grants := []InstanceAdminGrant{}
	for rows.Next() {
		var grant InstanceAdminGrant
		if err := rows.Scan(&grant.FamilyID, &grant.FamilyName, &grant.UserID, &grant.Email); err != nil {
			return nil, fmt.Errorf("scan instance admin: %w", err)
		}
		grants = append(grants, grant)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list instance admins: %w", err)
	}
	return grants, nil
}

// SetInstanceAdmin grants or revokes a grant for a non-deleting family. A
// revoke that would leave no grant or no active instance-admin family fails
// with ErrInstanceAdminRequired.
func (c *Control) SetInstanceAdmin(ctx context.Context, familyID, userID string, granted bool) error {
	if err := controlNonempty(familyID, userID); err != nil {
		return err
	}
	return c.transition(ctx, "set instance admin", familyID, func(tx *sql.Tx, cur Family) error {
		if cur.Status == FamilyDeleting {
			return ErrFamilyTransition
		}
		query := `DELETE FROM instance_admins WHERE family_id = ? AND user_id = ?`
		if granted {
			query = `INSERT INTO instance_admins (family_id, user_id) VALUES (?, ?) ON CONFLICT (family_id, user_id) DO NOTHING`
		}
		_, err := tx.ExecContext(ctx, query, familyID, userID)
		return err
	})
}
func (c *Control) IsInstanceAdmin(ctx context.Context, familyID, userID string) (bool, error) {
	var exists bool
	err := c.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM instance_admins WHERE family_id = ? AND user_id = ?)`, familyID, userID).Scan(&exists)
	return exists, err
}

type ControlOpenWarnings struct {
	Enabled                                                                                 bool
	ActiveDir, InstalledVersion, SchemaVersion, TaxonomyVersion, GeneratedAt, ContributeURL string
	SQLiteSHA256, TaxonomySHA256, NoticeSHA256, CountsJSON, LastError                       string
	LastCheckedAt, LastSyncedAt, UpdatedAt                                                  int64
}

func (c *Control) OpenWarnings(ctx context.Context) (ControlOpenWarnings, error) {
	var s ControlOpenWarnings
	err := c.db.QueryRowContext(ctx, `SELECT enabled, active_dir, installed_version, schema_version, taxonomy_version, generated_at, contribute_url, sqlite_sha256, taxonomy_sha256, notice_sha256, counts_json, last_error, last_checked_at, last_synced_at, updated_at FROM openwarnings_state WHERE id = 1`).Scan(&s.Enabled, &s.ActiveDir, &s.InstalledVersion, &s.SchemaVersion, &s.TaxonomyVersion, &s.GeneratedAt, &s.ContributeURL, &s.SQLiteSHA256, &s.TaxonomySHA256, &s.NoticeSHA256, &s.CountsJSON, &s.LastError, &s.LastCheckedAt, &s.LastSyncedAt, &s.UpdatedAt)
	if err != nil {
		return s, fmt.Errorf("load OpenWarnings state: %w", err)
	}
	return s, nil
}
func (c *Control) SetOpenWarningsEnabled(ctx context.Context, enabled bool) error {
	return c.updateOpenWarnings(ctx, `UPDATE openwarnings_state SET enabled = ?, updated_at = ? WHERE id = 1`,
		enabled, time.Now().UnixMilli())
}

func (c *Control) RecordOpenWarningsChecked(ctx context.Context, lastError string) error {
	now := time.Now().UnixMilli()
	return c.updateOpenWarnings(ctx, `UPDATE openwarnings_state SET last_checked_at = ?, last_error = ?, updated_at = ? WHERE id = 1`,
		now, lastError, now)
}

// RecordOpenWarningsInstalled replaces release metadata without changing Enabled.
func (c *Control) RecordOpenWarningsInstalled(ctx context.Context, s ControlOpenWarnings) error {
	now := time.Now().UnixMilli()
	return c.updateOpenWarnings(ctx, `UPDATE openwarnings_state SET active_dir = ?, installed_version = ?, schema_version = ?,
		taxonomy_version = ?, generated_at = ?, contribute_url = ?, sqlite_sha256 = ?, taxonomy_sha256 = ?, notice_sha256 = ?,
		counts_json = ?, last_error = '', last_checked_at = ?, last_synced_at = ?, updated_at = ? WHERE id = 1`,
		s.ActiveDir, s.InstalledVersion, s.SchemaVersion, s.TaxonomyVersion, s.GeneratedAt, s.ContributeURL,
		s.SQLiteSHA256, s.TaxonomySHA256, s.NoticeSHA256, s.CountsJSON, now, now, now)
}

// ClearOpenWarningsInstalled clears installed release metadata and records lastError only while
// active_dir still matches expectedDir. If a newer release has superseded expectedDir, the row is
// left unchanged (including last_error) and nil is returned.
func (c *Control) ClearOpenWarningsInstalled(ctx context.Context, expectedDir, lastError string) error {
	_, err := c.db.ExecContext(ctx, `UPDATE openwarnings_state SET active_dir = '', installed_version = '', schema_version = '',
		taxonomy_version = '', generated_at = '', contribute_url = '', sqlite_sha256 = '', taxonomy_sha256 = '', notice_sha256 = '',
		counts_json = '{}', last_error = ?, updated_at = ? WHERE id = 1 AND active_dir = ? AND active_dir <> ''`,
		lastError, time.Now().UnixMilli(), expectedDir)
	if err != nil {
		return fmt.Errorf("clear OpenWarnings state: %w", err)
	}
	return nil
}

func (c *Control) updateOpenWarnings(ctx context.Context, query string, args ...any) error {
	result, err := c.db.ExecContext(ctx, query, args...)
	if err := requireChange(result, err, sql.ErrNoRows); err != nil {
		return fmt.Errorf("update OpenWarnings state: %w", err)
	}
	return nil
}

// FamilyHasInstanceAdmin reports whether any member of the family holds the grant.
func (c *Control) FamilyHasInstanceAdmin(ctx context.Context, familyID string) (bool, error) {
	var exists bool
	err := c.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM instance_admins WHERE family_id = ?)`, familyID).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("family instance admin: %w", err)
	}
	return exists, nil
}
