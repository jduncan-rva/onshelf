package openwarnings

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/db"
)

func openTestControlStore(t *testing.T, controlPath string) (*db.Control, StateStore) {
	t.Helper()
	control, err := db.OpenControl(controlPath)
	if err != nil {
		t.Fatalf("open control: %v", err)
	}
	store, err := NewControlStateStore(control)
	if err != nil {
		_ = control.Close()
		t.Fatalf("new control state store: %v", err)
	}
	return control, store
}

func parsedTestManifest(t *testing.T, rel *release) *Manifest {
	t.Helper()
	raw, err := json.Marshal(rel.manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	m, err := parseManifest(raw)
	if err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	return m
}

func TestControlOpenWarningsValidation(t *testing.T) {
	t.Parallel()
	if _, err := NewControlStateStore(nil); err == nil {
		t.Fatal("expected error for nil control registry")
	}
	control, store := openTestControlStore(t, filepath.Join(t.TempDir(), "control.db"))
	t.Cleanup(func() { _ = control.Close() })
	if err := store.RecordInstalled(context.Background(), nil, "1.0.0-abc"); err == nil {
		t.Fatal("expected error for nil manifest")
	}
}

func TestControlOpenWarningsPersistenceAndIndependentUpdates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	controlPath := filepath.Join(t.TempDir(), "control.db")

	control, store := openTestControlStore(t, controlPath)
	initial, err := store.Load(ctx)
	if err != nil {
		_ = control.Close()
		t.Fatalf("load initial: %v", err)
	}
	if !initial.Enabled || initial.CountsJSON != "{}" || initial.ActiveDir != "" || initial.LastCheckedAt != 0 || initial.LastSyncedAt != 0 {
		_ = control.Close()
		t.Fatalf("unexpected initial state: %+v", initial)
	}

	if err := store.SetEnabled(ctx, false); err != nil {
		_ = control.Close()
		t.Fatalf("disable: %v", err)
	}
	if err := control.Close(); err != nil {
		t.Fatalf("close control: %v", err)
	}

	control, store = openTestControlStore(t, controlPath)
	m := parsedTestManifest(t, newRelease(t, "1.2.3"))
	gz, _ := m.artifact(artifactSQLiteGz)
	tax, _ := m.artifact(artifactTaxonomy)
	notice, _ := m.artifact(artifactNotice)
	wantCounts, err := json.Marshal(m.Counts)
	if err != nil {
		_ = control.Close()
		t.Fatalf("marshal counts: %v", err)
	}

	if err := store.RecordInstalled(ctx, m, "1.2.3-deadbeefcafe"); err != nil {
		_ = control.Close()
		t.Fatalf("record installed: %v", err)
	}
	installed, err := store.Load(ctx)
	if err != nil {
		_ = control.Close()
		t.Fatalf("load installed: %v", err)
	}
	if installed.Enabled {
		_ = control.Close()
		t.Fatalf("install overwrote disabled setting: %+v", installed)
	}
	if installed.ActiveDir != "1.2.3-deadbeefcafe" ||
		installed.Version != m.Version ||
		installed.SchemaVersion != m.SchemaVersion ||
		installed.TaxonomyVersion != m.TaxonomyVersion ||
		installed.GeneratedAt != m.GeneratedAt ||
		installed.ContributeURL != m.ContributeURL ||
		installed.SQLiteSHA != gz.SHA256 ||
		installed.TaxonomySHA != tax.SHA256 ||
		installed.NoticeSHA != notice.SHA256 ||
		installed.CountsJSON != string(wantCounts) ||
		installed.LastError != "" ||
		installed.LastCheckedAt <= 0 ||
		installed.LastSyncedAt <= 0 {
		_ = control.Close()
		t.Fatalf("installed state mismatch: %+v", installed)
	}

	if err := store.RecordChecked(ctx, "transient outage"); err != nil {
		_ = control.Close()
		t.Fatalf("record checked: %v", err)
	}
	checked, err := store.Load(ctx)
	if err != nil {
		_ = control.Close()
		t.Fatalf("load checked: %v", err)
	}
	if checked.Enabled || checked.LastError != "transient outage" ||
		checked.LastCheckedAt < installed.LastCheckedAt ||
		checked.LastSyncedAt != installed.LastSyncedAt {
		_ = control.Close()
		t.Fatalf("checked state mismatch: %+v", checked)
	}
	checked.LastError, checked.LastCheckedAt = installed.LastError, installed.LastCheckedAt
	if checked != installed {
		_ = control.Close()
		t.Fatalf("record checked altered release fields: got %+v, want %+v", checked, installed)
	}

	if err := store.SetEnabled(ctx, true); err != nil {
		_ = control.Close()
		t.Fatalf("enable: %v", err)
	}
	if err := control.Close(); err != nil {
		t.Fatalf("close control: %v", err)
	}

	control, store = openTestControlStore(t, controlPath)
	t.Cleanup(func() { _ = control.Close() })
	reloaded, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("load reloaded: %v", err)
	}
	if !reloaded.Enabled || reloaded.LastError != "transient outage" || reloaded.Version != m.Version || reloaded.LastSyncedAt != installed.LastSyncedAt {
		t.Fatalf("reloaded state mismatch: %+v", reloaded)
	}

	if err := store.ClearInstalled(ctx, "corrupt dataset"); err != nil {
		t.Fatalf("clear installed: %v", err)
	}
	cleared, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("load cleared: %v", err)
	}
	wantCleared := State{
		Enabled:       true,
		CountsJSON:    "{}",
		LastError:     "corrupt dataset",
		LastCheckedAt: reloaded.LastCheckedAt,
		LastSyncedAt:  reloaded.LastSyncedAt,
	}
	if cleared != wantCleared {
		t.Fatalf("cleared state mismatch: got %+v, want %+v", cleared, wantCleared)
	}
}

func TestControlOpenWarningsServiceReload(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	controlPath := filepath.Join(root, "control.db")
	dataDir := filepath.Join(root, "data")

	rel1 := newRelease(t, "1.0.0")
	mir, srv := newMirror(t, rel1)

	control, store := openTestControlStore(t, controlPath)
	svc, err := NewService(ctx, Config{DataDir: dataDir, StateStore: store, BaseURL: srv.URL})
	if err != nil {
		_ = control.Close()
		t.Fatalf("new service: %v", err)
	}
	if err := svc.SetEnabled(ctx, false); err != nil {
		_ = svc.Close()
		_ = control.Close()
		t.Fatalf("disable: %v", err)
	}
	if err := svc.SyncNow(ctx); err != nil {
		_ = svc.Close()
		_ = control.Close()
		t.Fatalf("sync v1: %v", err)
	}
	if err := svc.Close(); err != nil {
		_ = control.Close()
		t.Fatalf("close service: %v", err)
	}
	if err := control.Close(); err != nil {
		t.Fatalf("close control: %v", err)
	}

	control, store = openTestControlStore(t, controlPath)
	t.Cleanup(func() { _ = control.Close() })
	svc, err = NewService(ctx, Config{DataDir: dataDir, StateStore: store, BaseURL: srv.URL})
	if err != nil {
		t.Fatalf("reload service: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	st, err := svc.Status(ctx)
	if err != nil {
		t.Fatalf("status after reload: %v", err)
	}
	if st.Enabled || !st.Installed || st.Version != "1.0.0" || st.TaxonomySource != "dataset" ||
		st.ContributeURL != rel1.manifest.ContributeURL || st.Counts != rel1.manifest.Counts ||
		st.LastCheckedAt == "" || st.LastSyncedAt == "" || st.LastError != "" {
		t.Fatalf("reloaded status mismatch: %+v", st)
	}

	// Enable sync and verify a failed update leaves the last-good release active and enabled intact.
	if err := svc.SetEnabled(ctx, true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	bad := newRelease(t, "2.0.0")
	bad.files[artifactNotice] = []byte("corrupted")
	mir.publish(bad)
	if err := svc.SyncNow(ctx); !errors.Is(err, ErrSyncFailed) {
		t.Fatalf("expected ErrSyncFailed, got %v", err)
	}
	after, err := svc.Status(ctx)
	if err != nil {
		t.Fatalf("status after failed sync: %v", err)
	}
	if !after.Enabled || !after.Installed || after.Version != "1.0.0" || after.LastSyncedAt != st.LastSyncedAt || after.LastError == "" {
		t.Fatalf("last-good status mismatch after failed sync: %+v", after)
	}
}
