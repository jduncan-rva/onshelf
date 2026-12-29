package openwarnings

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/openwarnings/taxonomy"
)

func seedTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func assertPathMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s to be removed, lstat err = %v", path, err)
	}
}

func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected %s to remain: %v", path, err)
	}
	if string(got) != want {
		t.Fatalf("%s content = %q, want %q", path, got, want)
	}
}

func TestStartupReclaimsStaging(t *testing.T) {
	t.Parallel()

	t.Run("reclaims abandoned staging trees and keeps installed release and non-staging entries", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		m, srv := newMirror(t, newRelease(t, "1.0.0"))
		s := f.service(t, Config{BaseURL: srv.URL})
		if err := s.SyncNow(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}

		releasesDir := filepath.Join(f.dataDir, "openwarnings", "releases")
		installedDirs := releaseDirs(t, f)
		if len(installedDirs) != 1 || !strings.HasPrefix(installedDirs[0], "1.0.0-") {
			t.Fatalf("unexpected installed release dirs = %v", installedDirs)
		}
		installedDir := installedDirs[0]

		seedTree(t, releasesDir, map[string]string{
			".staging-crashed-1/openwarnings.sqlite.gz": "partial-gz",
			".staging-crashed-1/nested/decompressed":    "partial-db",
			"keep.txt":                                  "keep-file",
			"keep-dir/note.txt":                         "keep-dir-file",
			".staging/note.txt":                         "no-dash-dir",
			".staging-file":                             "not-a-dir",
		})
		if err := os.Mkdir(filepath.Join(releasesDir, ".staging-empty"), 0o700); err != nil {
			t.Fatal(err)
		}
		symlinkPath := filepath.Join(releasesDir, ".staging-link")
		if err := os.Symlink(filepath.Join(releasesDir, "keep-dir"), symlinkPath); err != nil {
			t.Fatal(err)
		}

		hitsBefore := m.total()
		reloaded := f.service(t, Config{BaseURL: srv.URL})
		if m.total() != hitsBefore {
			t.Fatalf("startup made network requests: hits went from %d to %d", hitsBefore, m.total())
		}

		assertPathMissing(t, filepath.Join(releasesDir, ".staging-crashed-1"))
		assertPathMissing(t, filepath.Join(releasesDir, ".staging-empty"))

		assertFileContent(t, filepath.Join(releasesDir, "keep.txt"), "keep-file")
		assertFileContent(t, filepath.Join(releasesDir, "keep-dir", "note.txt"), "keep-dir-file")
		assertFileContent(t, filepath.Join(releasesDir, ".staging", "note.txt"), "no-dash-dir")
		assertFileContent(t, filepath.Join(releasesDir, ".staging-file"), "not-a-dir")
		if info, err := os.Lstat(symlinkPath); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected staging-prefixed symlink to remain intact: info=%v err=%v", info, err)
		}
		if _, err := os.Stat(filepath.Join(releasesDir, installedDir, artifactSQLite)); err != nil {
			t.Fatalf("installed release missing sqlite artifact: %v", err)
		}

		st := status(t, reloaded)
		if !st.Installed || st.Version != "1.0.0" || st.TaxonomySource != "dataset" || st.TaxonomyVersion != "tax-1.0.0" {
			t.Fatalf("reloaded status = %+v", st)
		}
		if reloaded.Taxonomy().Version != "tax-1.0.0" || activeMetaVersion(t, reloaded) != "1.0.0" {
			t.Fatal("installed dataset not usable after staging reclaim")
		}
	})

	t.Run("reclaims staging and preserves embedded fallback for unloadable release", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		m, srv := newMirror(t, newRelease(t, "1.0.0"))
		s := f.service(t, Config{BaseURL: srv.URL})
		if err := s.SyncNow(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}

		releasesDir := filepath.Join(f.dataDir, "openwarnings", "releases")
		dirs := releaseDirs(t, f)
		if err := os.Remove(filepath.Join(releasesDir, dirs[0], artifactSQLite)); err != nil {
			t.Fatal(err)
		}
		seedTree(t, releasesDir, map[string]string{
			".staging-abandoned/openwarnings.sqlite.gz": "partial",
		})

		hitsBefore := m.total()
		reloaded := f.service(t, Config{BaseURL: srv.URL})
		if m.total() != hitsBefore {
			t.Fatalf("startup made network requests: hits went from %d to %d", hitsBefore, m.total())
		}
		assertPathMissing(t, filepath.Join(releasesDir, ".staging-abandoned"))

		st := status(t, reloaded)
		if st.Installed || st.TaxonomySource != "embedded" || !strings.Contains(st.LastError, "failed to load") ||
			reloaded.Taxonomy() != taxonomy.Embedded() {
			t.Fatalf("fallback status = %+v", st)
		}
	})

	t.Run("surfaces cleanup errors with path context", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		releasesDir := filepath.Join(f.dataDir, "openwarnings", "releases")
		locked := filepath.Join(releasesDir, ".staging-locked")
		partial := filepath.Join(locked, "partial.gz")
		seedTree(t, releasesDir, map[string]string{
			".staging-locked/partial.gz": "partial",
		})

		if err := os.Chmod(locked, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

		probe := filepath.Join(locked, "probe")
		if err := os.Link(partial, probe); err == nil {
			_ = os.Remove(probe)
			t.Skip("directory permissions do not block writes for this UID")
		}

		svc, err := NewService(context.Background(), Config{
			StateStore: f.state,
			DataDir:    f.dataDir,
			Disabled:   true,
		})
		if svc != nil {
			_ = svc.Close()
		}
		if err == nil {
			t.Fatal("expected NewService to fail when staging directory cannot be removed")
		}
		if !errors.Is(err, os.ErrPermission) {
			t.Fatalf("expected permission error, got: %v", err)
		}
		if !strings.Contains(err.Error(), locked) {
			t.Fatalf("expected error %q to include staging path %q", err.Error(), locked)
		}
	})
}
