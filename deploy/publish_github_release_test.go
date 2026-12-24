package deploy_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func buildTestBinariesBundle(t *testing.T, version, commit string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	addFile := func(name string, body []byte) {
		hdr := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", name, err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatalf("tar write %s: %v", name, err)
		}
	}
	addFile("onshelf-"+version+"-linux-amd64.tar.gz", []byte("fake-amd64"))
	addFile("onshelf-"+version+"-linux-arm64.tar.gz", []byte("fake-arm64"))
	addFile("SHA256SUMS", []byte("deadbeef  onshelf-"+version+"-linux-amd64.tar.gz\n"))
	meta, _ := json.Marshal(map[string]string{"version": version, "commit": commit, "build_time": "2026-12-24T12:00:00Z"})
	addFile("metadata.json", meta)

	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	data := buf.Bytes()
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:])
}

func TestPublishGitHubReleasePromotesVerifiedArtifacts(t *testing.T) {
	t.Parallel()
	const (
		version  = "v2026.12.24-abc1234"
		commit   = "abc1234000000000000000000000000000000000"
		imageRef = "apps.example.test:5000/onshelf/onshelf@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	)

	bundleBytes, bundleSHA := buildTestBinariesBundle(t, version, commit)
	dir := t.TempDir()
	secretsDir := filepath.Join(dir, "secrets")
	shimBin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(shimBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretsDir, "onshelf-github-release-token"), []byte("ghp_test_token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	skopeoLog := filepath.Join(dir, "skopeo.log")
	skopeoShim := filepath.Join(shimBin, "skopeo")
	if err := os.WriteFile(skopeoShim, []byte("#!/usr/bin/env bash\nprintf '%s\\n' \"$*\" >> \""+skopeoLog+"\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	created := false
	uploaded := []string{}
	deleted := []string{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/artifacts/bin.tar.gz":
			if r.Header.Get("Authorization") != "Bearer pod-tok" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write(bundleBytes)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/jduncan-rva/onshelf/releases/tags/"+version:
			if !created {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":42,"assets":[{"id":99,"name":"SHA256SUMS"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/jduncan-rva/onshelf/releases":
			var req struct {
				TagName string `json:"tag_name"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.TagName != version {
				http.Error(w, "bad tag", http.StatusBadRequest)
				return
			}
			created = true
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":42,"assets":[]}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/jduncan-rva/onshelf/releases/assets/99":
			deleted = append(deleted, "99")
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/jduncan-rva/onshelf/releases/42/assets":
			uploaded = append(uploaded, r.URL.Query().Get("name"))
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.String(), http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	outputsJSON, _ := json.Marshal(map[string]any{
		"onshelf-image":    map[string]string{"image_ref": imageRef},
		"onshelf-binaries": map[string]string{"download_path": "/artifacts/bin.tar.gz", "sha256": bundleSHA},
	})

	runPublish := func(wantSHA string) (int, string) {
		outJSON := string(outputsJSON)
		if wantSHA != bundleSHA {
			m := map[string]any{
				"onshelf-image":    map[string]string{"image_ref": imageRef},
				"onshelf-binaries": map[string]string{"download_path": "/artifacts/bin.tar.gz", "sha256": wantSHA},
			}
			b, _ := json.Marshal(m)
			outJSON = string(b)
		}
		cmd := exec.Command("bash", "./publish-github-release.sh")
		cmd.Env = []string{
			"PATH=" + shimBin + ":/usr/bin:/bin",
			"WEDGWOOD_RELEASE_OUTPUTS=" + outJSON,
			"WEDGWOOD_API_URL=" + srv.URL,
			"WEDGWOOD_POD_TOKEN=pod-tok",
			"WEDGWOOD_SECRETS_DIR=" + secretsDir,
			"ONSHELF_GITHUB_API_URL=" + srv.URL,
			"ONSHELF_GITHUB_UPLOAD_URL=" + srv.URL,
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				return ee.ExitCode(), string(out)
			}
			t.Fatalf("exec publish-github-release.sh: %v", err)
		}
		return 0, string(out)
	}

	// SHA mismatch fails loudly before skopeo or GitHub API.
	code, out := runPublish(strings.Repeat("0", 64))
	if code == 0 || !strings.Contains(out, "SHA-256 mismatch") {
		t.Fatalf("expected SHA mismatch failure, code=%d out=%s", code, out)
	}
	if _, err := os.Stat(skopeoLog); !os.IsNotExist(err) {
		t.Fatalf("skopeo must not run on SHA mismatch")
	}

	// First run creates release and copies both tags via skopeo --all.
	code, out = runPublish(bundleSHA)
	if code != 0 {
		t.Fatalf("first run failed code=%d out=%s", code, out)
	}
	skopeoCalls, err := os.ReadFile(skopeoLog)
	if err != nil {
		t.Fatalf("read skopeo log: %v", err)
	}
	for _, want := range []string{
		"copy --all",
		"docker://" + imageRef,
		"docker://ghcr.io/jduncan-rva/onshelf:" + version,
		"docker://ghcr.io/jduncan-rva/onshelf:latest",
	} {
		if !strings.Contains(string(skopeoCalls), want) {
			t.Fatalf("skopeo log missing %q:\n%s", want, skopeoCalls)
		}
	}
	if len(uploaded) != 3 {
		t.Fatalf("expected 3 uploaded assets, got %v", uploaded)
	}

	// Second run is idempotent and replaces existing SHA256SUMS asset.
	code, out = runPublish(bundleSHA)
	if code != 0 || !strings.Contains(out, "already exists") {
		t.Fatalf("second run failed code=%d out=%s", code, out)
	}
	if len(deleted) != 1 || deleted[0] != "99" {
		t.Fatalf("expected existing asset 99 deleted on rerun, got %v", deleted)
	}
}
