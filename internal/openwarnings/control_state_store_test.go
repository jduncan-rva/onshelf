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

	if err := store.ClearInstalled(ctx, "1.0.0-superseded", "stale load error"); err != nil {
		t.Fatalf("stale clear installed: %v", err)
	}
	if unchanged, err := store.Load(ctx); err != nil || unchanged != reloaded {
		t.Fatalf("stale clear mutated state: got %+v, want %+v (err=%v)", unchanged, reloaded, err)
	}

	if err := store.ClearInstalled(ctx, "1.2.3-deadbeefcafe", "corrupt dataset"); err != nil {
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

type staleLoadStore struct {
	StateStore
	stale State
}

func (s staleLoadStore) Load(context.Context) (State, error) { return s.stale, nil }

func assertNoArtifactRedownload(t *testing.T, mir *mirror, wantManifestHits int) {
	t.Helper()
	if mir.count(artifactManifest) != wantManifestHits ||
		mir.count(artifactSQLiteGz) != 1 ||
		mir.count(artifactTaxonomy) != 1 ||
		mir.count(artifactNotice) != 1 {
		t.Fatalf("unexpected mirror hits (want manifest=%d, artifacts=1): %v", wantManifestHits, mir.hits)
	}
}

func TestStaleStartupClearPreservesNewerRelease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	mir, srv := newMirror(t, newRelease(t, "1.0.0"))
	svc := f.service(t, Config{BaseURL: srv.URL})
	if err := svc.SyncNow(ctx); err != nil {
		t.Fatal(err)
	}
	v1State, err := f.state.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}

	mir.publish(newRelease(t, "2.0.0"))
	if err := svc.SyncNow(ctx); err != nil {
		t.Fatal(err)
	}
	v2State, err := f.state.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate another process (e.g. onshelf check) loading v1's active_dir just before serve
	// promoted v2 and pruned v1 from disk.
	staleSvc, err := NewService(ctx, Config{
		DataDir:    f.dataDir,
		StateStore: staleLoadStore{StateStore: f.state, stale: v1State},
		Disabled:   true,
	})
	if err != nil {
		t.Fatalf("startup with superseded release failed: %v", err)
	}
	t.Cleanup(func() { _ = staleSvc.Close() })

	if after, err := f.state.Load(ctx); err != nil || after != v2State {
		t.Fatalf("stale clear modified newer release: got %+v, want %+v (err=%v)", after, v2State, err)
	}
	if st := status(t, svc); !st.Installed || st.Version != "2.0.0" || st.LastError != "" {
		t.Fatalf("active service status degraded: %+v", st)
	}
}

func TestSyncReconcilesContributeURLWithoutRedownload(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	rel := newRelease(t, "1.0.0")
	rel.manifest.ContributeURL = "https://intake-a.example/v1"
	mir, srv := newMirror(t, rel)
	svc := f.service(t, Config{BaseURL: srv.URL})
	if err := svc.SyncNow(ctx); err != nil {
		t.Fatal(err)
	}

	checkTarget := func(wantURL string, wantAvail bool) {
		t.Helper()
		st := status(t, svc)
		if st.ContributeURL != wantURL || st.CustomContributeURL || st.LastError != "" {
			t.Fatalf("status = %+v, want contribute_url=%q", st, wantURL)
		}
		persisted, err := f.state.Load(ctx)
		if err != nil || persisted.ContributeURL != wantURL {
			t.Fatalf("persisted contribute_url = %q (err=%v), want %q", persisted.ContributeURL, err, wantURL)
		}
		ep, custom, err := svc.ContributionEndpoint(ctx)
		if err != nil || ep != wantURL || custom {
			t.Fatalf("ContributionEndpoint = (%q, %v, %v), want (%q, false, nil)", ep, custom, err, wantURL)
		}
		avail, err := svc.ContributionAvailable(ctx)
		if err != nil || avail != wantAvail {
			t.Fatalf("ContributionAvailable = (%v, %v), want (%v, nil)", avail, err, wantAvail)
		}
	}
	checkTarget("https://intake-a.example/v1", true)

	updated := *rel
	updated.manifest.ContributeURL = "https://intake-b.example/v2"
	mir.publish(&updated)
	if err := svc.SyncNow(ctx); err != nil {
		t.Fatalf("sync changed contribute_url: %v", err)
	}
	assertNoArtifactRedownload(t, mir, 2)
	checkTarget("https://intake-b.example/v2", true)

	removed := *rel
	removed.manifest.ContributeURL = ""
	mir.publish(&removed)
	if err := svc.SyncNow(ctx); err != nil {
		t.Fatalf("sync removed contribute_url: %v", err)
	}
	assertNoArtifactRedownload(t, mir, 3)
	checkTarget("", false)

	// Operator ContributeURL override continues to take precedence over persisted manifest state.
	override := f.service(t, Config{BaseURL: srv.URL, ContributeURL: "https://operator.example/intake"})
	if st := status(t, override); st.ContributeURL != "https://operator.example/intake" || !st.CustomContributeURL {
		t.Fatalf("override status = %+v", st)
	}
	if ep, custom, err := override.ContributionEndpoint(ctx); err != nil || ep != "https://operator.example/intake" || !custom {
		t.Fatalf("override endpoint = (%q, %v, %v)", ep, custom, err)
	}
	if avail, err := override.ContributionAvailable(ctx); err != nil || !avail {
		t.Fatalf("override available = (%v, %v)", avail, err)
	}
}

func TestSyncRestoresClearedStateUnderLiveRelease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	rel := newRelease(t, "1.0.0")
	mir, srv := newMirror(t, rel)
	svc := f.service(t, Config{BaseURL: srv.URL})
	if err := svc.SyncNow(ctx); err != nil {
		t.Fatal(err)
	}
	installed, err := f.state.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if err := f.state.ClearInstalled(ctx, installed.ActiveDir, "cleared externally"); err != nil {
		t.Fatal(err)
	}
	if st := status(t, svc); !st.Installed || st.Version != "" || st.Counts != (Counts{}) || st.LastError == "" {
		t.Fatalf("expected cleared metadata under live release, got %+v", st)
	}

	if err := svc.SyncNow(ctx); err != nil {
		t.Fatalf("sync after clear failed: %v", err)
	}
	assertNoArtifactRedownload(t, mir, 2)

	restored, err := f.state.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if restored.ActiveDir != installed.ActiveDir || restored.Version != "1.0.0" ||
		restored.ContributeURL != rel.manifest.ContributeURL || restored.CountsJSON != installed.CountsJSON ||
		restored.LastError != "" {
		t.Fatalf("restored state mismatch: got %+v, want active=%s", restored, installed.ActiveDir)
	}
	if st := status(t, svc); !st.Installed || st.Version != "1.0.0" || st.Counts != rel.manifest.Counts ||
		st.ContributeURL != rel.manifest.ContributeURL || st.LastError != "" {
		t.Fatalf("restored status mismatch: %+v", st)
	}
	if got := activeMetaVersion(t, svc); got != "1.0.0" {
		t.Fatalf("active dataset version = %q, want 1.0.0", got)
	}

	// Once persisted state fully matches the manifest, a subsequent sync short-circuits to RecordChecked.
	if err := svc.SyncNow(ctx); err != nil {
		t.Fatalf("subsequent matching sync failed: %v", err)
	}
	assertNoArtifactRedownload(t, mir, 3)
	if after, err := f.state.Load(ctx); err != nil || after.LastSyncedAt != restored.LastSyncedAt {
		t.Fatalf("matching sync unexpectedly rewrote install metadata: got %+v, want LastSyncedAt=%d (err=%v)", after, restored.LastSyncedAt, err)
	}
}
