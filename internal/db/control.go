package db

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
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

type Control struct{ db *sql.DB }

func (c *Control) Close() error { return c.db.Close() }

type Family struct {
	ID, Name, Status     string
	CreatedAt, UpdatedAt int64
}

func controlNonempty(values ...string) error {
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("control: values must not be empty")
		}
	}
	return nil
}

func (c *Control) CreateFamily(ctx context.Context, name, status string) (Family, error) {
	if err := controlNonempty(name, status); err != nil {
		return Family{}, err
	}
	now := time.Now().UnixMilli()
	f := Family{NewID(), name, status, now, now}
	_, err := c.db.ExecContext(ctx, `INSERT INTO families (id, name, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`, f.ID, f.Name, f.Status, f.CreatedAt, f.UpdatedAt)
	if err != nil {
		return Family{}, fmt.Errorf("create family: %w", err)
	}
	return f, nil
}
func (c *Control) Family(ctx context.Context, id string) (Family, error) {
	var f Family
	err := c.db.QueryRowContext(ctx, `SELECT id, name, status, created_at, updated_at FROM families WHERE id = ?`, id).Scan(&f.ID, &f.Name, &f.Status, &f.CreatedAt, &f.UpdatedAt)
	if err != nil {
		return Family{}, fmt.Errorf("lookup family: %w", err)
	}
	return f, nil
}
func (c *Control) UpdateFamily(ctx context.Context, id, name, status string) error {
	if err := controlNonempty(id, name, status); err != nil {
		return err
	}
	res, err := c.db.ExecContext(ctx, `UPDATE families SET name = ?, status = ?, updated_at = ? WHERE id = ?`, name, status, time.Now().UnixMilli(), id)
	if err != nil {
		return fmt.Errorf("update family: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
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

func (c *Control) DeleteFamily(ctx context.Context, id string) error {
	return c.write(ctx, "delete family", func(tx *sql.Tx) error {
		for _, query := range []string{
			`DELETE FROM email_routes WHERE family_id = ?`,
			`DELETE FROM sso_routes WHERE family_id = ?`,
			`DELETE FROM instance_admins WHERE family_id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, query, id); err != nil {
				return fmt.Errorf("%s: %w", query, err)
			}
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM families WHERE id = ?`, id)
		return requireChange(result, err, sql.ErrNoRows)
	})
}

var (
	ErrAlreadyBootstrapped = errors.New("control: a family is already registered")
	ErrRouteConflict       = errors.New("control: identity route already registered")
)

// PublishBootstrap publishes an already initialized family and its owner's routes.
// The first statement is a write so concurrent SQLite connections serialize the
// emptiness test and the insert without a read-to-write lock upgrade.
func (c *Control) PublishBootstrap(ctx context.Context, familyID, name, email, userID string) (Family, error) {
	if err := controlNonempty(familyID, name, email, userID); err != nil {
		return Family{}, err
	}
	now := time.Now().UnixMilli()
	f := Family{familyID, name, "active", now, now}
	err := c.write(ctx, "publish bootstrap", func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `INSERT INTO families (id, name, status, created_at, updated_at)
			SELECT ?, ?, ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM families)`, f.ID, f.Name, f.Status, f.CreatedAt, f.UpdatedAt)
		if err := requireChange(result, err, ErrAlreadyBootstrapped); err != nil {
			return err
		}
		if err := insertEmailRoute(ctx, tx, email, familyID, userID); err != nil {
			return fmt.Errorf("register owner email: %w", err)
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
	return c.WithEmailRoute(ctx, email, familyID, userID, nil)
}

// PublishAccount registers an account's normalized global email route and,
// when instanceAdmin is true, grants instance-admin access in the same
// control transaction.
func (c *Control) PublishAccount(ctx context.Context, email, familyID, userID string, instanceAdmin bool) error {
	if err := controlNonempty(email, familyID, userID); err != nil {
		return err
	}
	return c.write(ctx, "publish account", func(tx *sql.Tx) error {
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

// WithEmailRoute reserves the normalized email in a control transaction before
// invoking writeLocal. A conflict never invokes writeLocal. The callback must not
// access this registry and the caller owns any cross-database recovery.
func (c *Control) WithEmailRoute(ctx context.Context, email, familyID, userID string, writeLocal func() error) error {
	if err := controlNonempty(email, familyID, userID); err != nil {
		return err
	}
	return c.write(ctx, "register email", func(tx *sql.Tx) error {
		return finishRoute(insertEmailRoute(ctx, tx, email, familyID, userID), writeLocal)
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
func (c *Control) RegisterSSO(ctx context.Context, issuer, subject, familyID, userID string) error {
	return c.WithSSORoute(ctx, issuer, subject, familyID, userID, nil)
}

// WithSSORoute reserves the exact issuer and subject using the same callback
// and transaction contract as WithEmailRoute.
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
func (c *Control) SetInstanceAdmin(ctx context.Context, familyID, userID string, granted bool) error {
	if err := controlNonempty(familyID, userID); err != nil {
		return err
	}
	var err error
	if granted {
		_, err = c.db.ExecContext(ctx, `INSERT INTO instance_admins (family_id, user_id) VALUES (?, ?) ON CONFLICT (family_id, user_id) DO NOTHING`, familyID, userID)
	} else {
		_, err = c.db.ExecContext(ctx, `DELETE FROM instance_admins WHERE family_id = ? AND user_id = ?`, familyID, userID)
	}
	if err != nil {
		return fmt.Errorf("set instance admin: %w", err)
	}
	return nil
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

func (c *Control) ClearOpenWarningsInstalled(ctx context.Context, lastError string) error {
	return c.updateOpenWarnings(ctx, `UPDATE openwarnings_state SET active_dir = '', installed_version = '', schema_version = '',
		taxonomy_version = '', generated_at = '', contribute_url = '', sqlite_sha256 = '', taxonomy_sha256 = '', notice_sha256 = '',
		counts_json = '{}', last_error = ?, updated_at = ? WHERE id = 1`, lastError, time.Now().UnixMilli())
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
