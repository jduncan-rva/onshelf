package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/tenant"
)

// familyPayload is the Family contract: control metadata only.
type familyPayload struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}

func newFamilyPayload(f db.Family) familyPayload {
	return familyPayload{ID: f.ID, Name: f.Name, Status: f.Status, CreatedAt: f.CreatedAt, UpdatedAt: f.UpdatedAt}
}

var (
	errNotInstanceAdmin           = errors.New("instance admin access required")
	errAccessTokenDenied          = errors.New("OIDC access tokens cannot manage families")
	errInstanceAdminUserNotFound  = errors.New("user not found")
	errInstanceAdminGrantNotFound = errors.New("instance admin grant not found")
)

func (t *TenantRouter) familyRoutes() {
	t.own.HandleFunc("GET /api/v1/families", t.instanceAdmin(t.handleListFamilies))
	t.own.HandleFunc("GET /api/v1/families/instance-admins", t.instanceAdmin(t.handleListInstanceAdmins))
	t.own.HandleFunc("POST /api/v1/families", t.instanceAdmin(requireJSON(t.handleCreateFamily)))
	t.own.HandleFunc("PATCH /api/v1/families/{id}", t.instanceAdmin(requireJSON(t.handleUpdateFamily)))
	t.own.HandleFunc("DELETE /api/v1/families/{id}", t.instanceAdmin(t.handleDeleteFamily))
	t.own.HandleFunc("PUT /api/v1/families/{id}/instance-admins/{user_id}", t.instanceAdmin(t.handleGrantInstanceAdmin))
	t.own.HandleFunc("DELETE /api/v1/families/{id}/instance-admins/{user_id}", t.instanceAdmin(t.handleRevokeInstanceAdmin))
}

// instanceAdmin authenticates the caller in its active family and requires a
// live control instance-admin grant before next runs. The caller's lease is
// released first, so target operations never hold a second pool handle.
func (t *TenantRouter) instanceAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authed, err := t.authorizeInstanceAdmin(r)
		switch {
		case err == nil:
			next(w, authed)
		case errors.Is(err, auth.ErrInvalidAccessToken):
			t.base.writeInvalidToken(w, r)
		case errors.Is(err, errNotInstanceAdmin), errors.Is(err, errAccessTokenDenied):
			writeErr(w, http.StatusForbidden, err.Error())
		default:
			mapErr(w, err)
		}
	}
}

func (t *TenantRouter) authorizeInstanceAdmin(r *http.Request) (*http.Request, error) {
	caller, err := t.routeCaller(r, credentialREST)
	if err != nil {
		return nil, err
	}
	if caller.grant != nil {
		return nil, errAccessTokenDenied
	}
	var u *auth.User
	err = t.withFamily(r.Context(), caller.familyID, func(fam db.Family, store *auth.Store) error {
		var err error
		if u, err = store.ResolveRequestUser(r); err != nil {
			return err
		}
		ok, err := t.cfg.Control.IsInstanceAdmin(r.Context(), fam.ID, u.ID)
		if err != nil {
			return fmt.Errorf("check instance admin: %w", err)
		}
		if !ok {
			return errNotInstanceAdmin
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return withAuditFamily(withCaller(r, u, nil), caller.familyID), nil
}

// writeFamilyErr maps lifecycle errors to the Family contract with fixed
// messages, falling back to mapErr.
func writeFamilyErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeErr(w, http.StatusNotFound, "family not found")
	case errors.Is(err, errInstanceAdminUserNotFound), errors.Is(err, errInstanceAdminGrantNotFound):
		writeErr(w, http.StatusNotFound, err.Error())
	case errors.Is(err, db.ErrInvalidFamilyStatus):
		writeErr(w, http.StatusBadRequest, "status must be active or suspended")
	case errors.Is(err, db.ErrRouteConflict):
		writeErr(w, http.StatusConflict, "email already registered")
	case errors.Is(err, db.ErrFamilyTransition):
		writeErr(w, http.StatusConflict, "family lifecycle transition not allowed")
	case errors.Is(err, db.ErrInstanceAdminRequired):
		writeErr(w, http.StatusConflict, "change would leave no active family with an instance admin")
	case errors.Is(err, tenant.ErrOutstanding):
		writeErr(w, http.StatusConflict, "family is in use; retry shortly")
	default:
		mapErr(w, err)
	}
}

func (t *TenantRouter) handleListFamilies(w http.ResponseWriter, r *http.Request) {
	families, err := t.cfg.Control.ListFamilies(r.Context())
	if err != nil {
		mapErr(w, err)
		return
	}
	out := make([]familyPayload, 0, len(families))
	for _, f := range families {
		out = append(out, newFamilyPayload(f))
	}
	writeJSON(w, http.StatusOK, out)
}

// handleListInstanceAdmins lists every grant from control.db alone, without
// admitting any listed family's storage, regardless of family status or the
// role-management gate.
func (t *TenantRouter) handleListInstanceAdmins(w http.ResponseWriter, r *http.Request) {
	grants, err := t.cfg.Control.ListInstanceAdmins(r.Context())
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, grants)
}

func (t *TenantRouter) handleCreateFamily(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name          string          `json:"name"`
		Email         string          `json:"email"`
		DisplayName   string          `json:"display_name"`
		Password      string          `json:"password"`
		InstanceAdmin json.RawMessage `json:"instance_admin"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	// RawMessage keeps an explicit null distinct from omission.
	var instanceAdmin bool
	switch string(body.InstanceAdmin) {
	case "", "false":
	case "true":
		instanceAdmin = true
	default:
		writeErr(w, http.StatusBadRequest, "instance_admin must be a boolean")
		return
	}
	if instanceAdmin && !t.cfg.AllowInstanceAdminRoles {
		t.base.audit(r, "family.create", "failure", "", "reason", "disabled")
		t.base.audit(r, "family.instance_admin.grant", "failure", "", "reason", "disabled")
		writeErr(w, http.StatusForbidden, "instance admin role management is disabled")
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		writeErr(w, http.StatusBadRequest, "name is required")
		return
	}
	fam, userID, err := t.createFamily(r.Context(), name, body.Email, body.DisplayName, body.Password, instanceAdmin)
	if err != nil {
		t.base.audit(r, "family.create", "failure", "")
		if instanceAdmin {
			t.base.audit(r, "family.instance_admin.grant", "failure", "")
		}
		writeFamilyErr(w, err)
		return
	}
	t.base.audit(r, "family.create", "success", fam.ID)
	if instanceAdmin {
		t.base.audit(r, "family.instance_admin.grant", "success", fam.ID, "target_user_id", userID)
	}
	writeJSON(w, http.StatusCreated, newFamilyPayload(fam))
}

// createFamily stages storage and the local initial admin under a new
// canonical ID, then publishes the family and email route, plus the initial
// admin's instance grant when requested, atomically and without a session.
// It returns the initial admin's user ID. Known-unpublished stages are
// dropped; an unknown publish outcome keeps storage rather than risk dropping
// a routable family.
func (t *TenantRouter) createFamily(ctx context.Context, name, email, displayName, password string, instanceAdmin bool) (db.Family, string, error) {
	id := db.NewID()
	lease, err := t.cfg.Pool.Acquire(id)
	if err != nil {
		return db.Family{}, "", t.discardStaged(id, fmt.Errorf("stage family: %w", err))
	}
	u, err := stageInitialAdmin(ctx, lease.DB, id, email, displayName, password)
	if err = errors.Join(err, lease.Release()); err != nil {
		return db.Family{}, "", t.discardStaged(id, err)
	}
	publish := t.cfg.Control.PublishFamily
	if instanceAdmin {
		publish = t.cfg.Control.PublishFamilyWithInstanceAdmin
	}
	fam, err := publish(ctx, id, name, u.Email, u.ID)
	if err == nil {
		return fam, u.ID, nil
	}
	fam, lookupErr := t.cfg.Control.Family(context.WithoutCancel(ctx), id)
	switch {
	case lookupErr == nil:
		return fam, u.ID, nil
	case errors.Is(lookupErr, sql.ErrNoRows):
		return db.Family{}, "", t.discardStaged(id, err)
	default:
		return db.Family{}, "", errors.Join(err, fmt.Errorf("confirm family %s publication: %w", id, lookupErr))
	}
}

func stageInitialAdmin(ctx context.Context, conn *sql.DB, id, email, displayName, password string) (*auth.User, error) {
	store, err := auth.NewFamilyStore(conn, id)
	if err != nil {
		return nil, err
	}
	return store.SetupAdmin(ctx, email, displayName, password)
}

// discardStaged drops an unpublished stage and returns cause. A failed drop
// replaces cause's sentinel with an internal error so leaked storage is not
// reported as a client error.
func (t *TenantRouter) discardStaged(id string, cause error) error {
	if err := t.accounts.discard(id); err != nil {
		return fmt.Errorf("%v; %w", cause, err)
	}
	return cause
}

func (t *TenantRouter) handleUpdateFamily(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Name   *string `json:"name"`
		Status *string `json:"status"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if body.Name == nil && body.Status == nil {
		writeErr(w, http.StatusBadRequest, "name or status is required")
		return
	}
	var name, status string
	if body.Name != nil {
		if name = strings.TrimSpace(*body.Name); name == "" {
			writeErr(w, http.StatusBadRequest, "name must not be empty")
			return
		}
	}
	if body.Status != nil {
		if status = *body.Status; status != db.FamilyActive && status != db.FamilySuspended {
			writeErr(w, http.StatusBadRequest, "status must be active or suspended")
			return
		}
	}
	if !tenant.ValidFamilyID(id) {
		writeFamilyErr(w, sql.ErrNoRows)
		return
	}
	err := t.cfg.Control.UpdateFamily(r.Context(), id, name, status)
	var fam db.Family
	if err == nil {
		fam, err = t.cfg.Control.Family(r.Context(), id)
	}
	if err != nil {
		t.base.audit(r, "family.update", "failure", id)
		writeFamilyErr(w, err)
		return
	}
	t.base.audit(r, "family.update", "success", id, "status", fam.Status, "renamed", name != "")
	writeJSON(w, http.StatusOK, newFamilyPayload(fam))
}

// handleDeleteFamily marks the family deleting under an exclusive pool drop
// once no lease is outstanding, removes its storage, then removes its control
// rows. Any failure after marking leaves it deleting and non-routable; a
// repeated DELETE resumes cleanup.
func (t *TenantRouter) handleDeleteFamily(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !tenant.ValidFamilyID(id) {
		writeFamilyErr(w, sql.ErrNoRows)
		return
	}
	if _, err := t.cfg.Control.Family(r.Context(), id); err != nil {
		writeFamilyErr(w, err)
		return
	}
	ctx := context.WithoutCancel(r.Context())
	marked := false
	err := t.cfg.Pool.DropWith(id, func() error {
		if _, err := t.cfg.Control.MarkFamilyDeleting(ctx, id); err != nil {
			return err
		}
		marked = true
		return nil
	})
	if err == nil {
		err = t.cfg.Control.DeleteFamily(ctx, id)
	}
	switch {
	case err == nil:
		t.base.audit(r, "family.delete", "success", id)
		w.WriteHeader(http.StatusNoContent)
	case marked:
		t.base.audit(r, "family.delete", "failure", id, "status", db.FamilyDeleting)
		writeInternalErr(w, fmt.Errorf("finish deleting family %s: %w", id, err))
	default:
		t.base.audit(r, "family.delete", "failure", id)
		writeFamilyErr(w, err)
	}
}

func (t *TenantRouter) handleGrantInstanceAdmin(w http.ResponseWriter, r *http.Request) {
	t.setInstanceAdmin(w, r, true)
}

func (t *TenantRouter) handleRevokeInstanceAdmin(w http.ResponseWriter, r *http.Request) {
	t.setInstanceAdmin(w, r, false)
}

func (t *TenantRouter) setInstanceAdmin(w http.ResponseWriter, r *http.Request, grant bool) {
	event := "family.instance_admin.revoke"
	if grant {
		event = "family.instance_admin.grant"
	}
	familyID := r.PathValue("id")
	userID := r.PathValue("user_id")
	if !t.cfg.AllowInstanceAdminRoles {
		t.base.audit(r, event, "failure", familyID, "target_user_id", userID, "reason", "disabled")
		writeErr(w, http.StatusForbidden, "instance admin role management is disabled")
		return
	}
	if !tenant.ValidFamilyID(familyID) {
		t.base.audit(r, event, "failure", familyID, "target_user_id", userID)
		writeFamilyErr(w, sql.ErrNoRows)
		return
	}
	if err := t.applyInstanceAdmin(r.Context(), familyID, userID, grant); err != nil {
		t.base.audit(r, event, "failure", familyID, "target_user_id", userID)
		writeFamilyErr(w, err)
		return
	}
	t.base.audit(r, event, "success", familyID, "target_user_id", userID)
	w.WriteHeader(http.StatusNoContent)
}

// applyInstanceAdmin validates that familyID exists and is not deleting, that
// userID is an account in that family's DB (reading users only), and for
// revokes that the grant exists, then applies the change through control.db.
func (t *TenantRouter) applyInstanceAdmin(ctx context.Context, familyID, userID string, grant bool) error {
	exists, err := t.familyUserExists(ctx, familyID, userID)
	if err != nil {
		return err
	}
	if !exists {
		return errInstanceAdminUserNotFound
	}
	if !grant {
		has, err := t.cfg.Control.IsInstanceAdmin(ctx, familyID, userID)
		if err != nil {
			return fmt.Errorf("check instance admin: %w", err)
		}
		if !has {
			return errInstanceAdminGrantNotFound
		}
	}
	return t.cfg.Control.SetInstanceAdmin(ctx, familyID, userID, grant)
}

// familyUserExists admits an active or suspended family through the pool's
// registry admission, so a concurrent DELETE either sees this lease or runs
// first and leaves this lookup a not-found or transition error without
// recreating storage.
func (t *TenantRouter) familyUserExists(ctx context.Context, familyID, userID string) (bool, error) {
	_, lease, err := t.cfg.Pool.AcquireRegistered(ctx, t.cfg.Control, familyID, db.FamilyActive, db.FamilySuspended)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, err
	case errors.Is(err, tenant.ErrInactive):
		return false, fmt.Errorf("%w: %w", db.ErrFamilyTransition, err)
	case err != nil:
		return false, err
	}
	var exists bool
	err = lease.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id = ?)`, userID).Scan(&exists)
	if relErr := lease.Release(); relErr != nil {
		err = errors.Join(err, relErr)
	}
	return exists, err
}
