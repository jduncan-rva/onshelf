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

type publishFixture struct {
	version        string
	imageRef       string
	bundleBytes    []byte
	bundleSHA      string
	secretsDir     string
	tokenFile      string
	shimBin        string
	skopeoLog      string
	srv            *httptest.Server
	mu             sync.Mutex
	lookupStatus   int
	lookupBody     string
	createStatus   int
	deleteStatus   int
	uploadStatus   int
	bundleGets     int
	releaseLookups int
	releaseCreates int
	deleted        []string
	uploaded       []string
}

func newPublishFixture(t *testing.T) *publishFixture {
	t.Helper()
	const (
		version  = "v2026.12.24-abc1234"
		commit   = "abc1234000000000000000000000000000000000"
		imageRef = "apps.example.test:5000/onshelf/onshelf@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	)
	bundleBytes, bundleSHA := buildTestBinariesBundle(t, version, commit)
	dir := t.TempDir()
	secretsDir := filepath.Join(dir, "secrets")
	shimBin := filepath.Join(dir, "bin")
	for _, d := range []string{secretsDir, shimBin} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	tokenFile := filepath.Join(secretsDir, "onshelf-github-release-token")
	if err := os.WriteFile(tokenFile, []byte("ghp_test_token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	skopeoLog := filepath.Join(dir, "skopeo.log")
	writeShim(t, filepath.Join(shimBin, "skopeo"), `printf '%s\n' "$*" >> "`+skopeoLog+`"`)

	f := &publishFixture{
		version:      version,
		imageRef:     imageRef,
		bundleBytes:  bundleBytes,
		bundleSHA:    bundleSHA,
		secretsDir:   secretsDir,
		tokenFile:    tokenFile,
		shimBin:      shimBin,
		skopeoLog:    skopeoLog,
		lookupStatus: http.StatusOK,
		lookupBody:   `{"id":42,"assets":[]}`,
		createStatus: http.StatusCreated,
		deleteStatus: http.StatusNoContent,
		uploadStatus: http.StatusCreated,
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *publishFixture) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/artifacts/bin.tar.gz":
		f.bundleGets++
		_, _ = w.Write(f.bundleBytes)
	case r.Method == http.MethodGet && r.URL.Path == "/repos/jduncan-rva/onshelf/releases/tags/"+f.version:
		f.releaseLookups++
		w.WriteHeader(f.lookupStatus)
		_, _ = w.Write([]byte(f.lookupBody))
	case r.Method == http.MethodPost && r.URL.Path == "/repos/jduncan-rva/onshelf/releases":
		f.releaseCreates++
		w.WriteHeader(f.createStatus)
		_, _ = w.Write([]byte(`{"id":42,"assets":[]}`))
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/repos/jduncan-rva/onshelf/releases/assets/"):
		f.deleted = append(f.deleted, filepath.Base(r.URL.Path))
		w.WriteHeader(f.deleteStatus)
	case r.Method == http.MethodPost && r.URL.Path == "/repos/jduncan-rva/onshelf/releases/42/assets":
		f.uploaded = append(f.uploaded, r.URL.Query().Get("name"))
		w.WriteHeader(f.uploadStatus)
		_, _ = w.Write([]byte(`{"message":"upload error"}`))
	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.String(), http.StatusNotFound)
	}
}

func (f *publishFixture) defaultOutputs(imageRef string) string {
	b, _ := json.Marshal(map[string]any{
		"onshelf-image":    map[string]string{"image_ref": imageRef},
		"onshelf-binaries": map[string]string{"download_path": "/artifacts/bin.tar.gz", "sha256": f.bundleSHA},
	})
	return string(b)
}

func (f *publishFixture) run(t *testing.T, overrides map[string]string) (int, string) {
	t.Helper()
	envMap := map[string]string{
		"PATH":                      f.shimBin + ":/usr/bin:/bin",
		"WEDGWOOD_RELEASE_OUTPUTS":  f.defaultOutputs(f.imageRef),
		"WEDGWOOD_API_URL":          f.srv.URL,
		"WEDGWOOD_POD_TOKEN":        "pod-tok",
		"WEDGWOOD_SECRETS_DIR":      f.secretsDir,
		"ONSHELF_GITHUB_API_URL":    f.srv.URL,
		"ONSHELF_GITHUB_UPLOAD_URL": f.srv.URL,
	}
	for k, v := range overrides {
		if v == "" {
			delete(envMap, k)
		} else {
			envMap[k] = v
		}
	}
	env := make([]string, 0, len(envMap))
	for k, v := range envMap {
		env = append(env, k+"="+v)
	}
	cmd := exec.Command("bash", "./publish-github-release.sh")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), string(out)
		}
		t.Fatalf("exec publish-github-release.sh: %v", err)
	}
	return 0, string(out)
}

func (f *publishFixture) assertNoSkopeo(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(f.skopeoLog); !os.IsNotExist(err) {
		calls, _ := os.ReadFile(f.skopeoLog)
		t.Fatalf("skopeo must not run, got:\n%s", calls)
	}
}

func (f *publishFixture) assertNoRequests(t *testing.T) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bundleGets != 0 || f.releaseLookups != 0 || f.releaseCreates != 0 || len(f.deleted) != 0 || len(f.uploaded) != 0 {
		t.Fatalf("expected no HTTP calls, got bundle=%d lookup=%d create=%d delete=%v upload=%v",
			f.bundleGets, f.releaseLookups, f.releaseCreates, f.deleted, f.uploaded)
	}
}

func assertFailedWith(t *testing.T, code int, out string, wants ...string) {
	t.Helper()
	if code == 0 {
		t.Fatalf("expected non-zero exit, got 0; out=%s", out)
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Fatalf("expected output to contain %q, code=%d out=%s", want, code, out)
		}
	}
}

func TestPublishGitHubReleaseFailClosed(t *testing.T) {
	t.Parallel()

	t.Run("non-digest image_ref", func(t *testing.T) {
		t.Parallel()
		for _, ref := range []string{
			"apps.example.test:5000/onshelf/onshelf:latest",
			"apps.example.test:5000/onshelf/onshelf@sha256:deadbeef",
		} {
			f := newPublishFixture(t)
			code, out := f.run(t, map[string]string{"WEDGWOOD_RELEASE_OUTPUTS": f.defaultOutputs(ref)})
			assertFailedWith(t, code, out, "digest-pinned", ref)
			f.assertNoSkopeo(t)
			f.assertNoRequests(t)
		}
	})

	t.Run("release lookup errors", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			status int
			want   string
		}{
			{"401", http.StatusUnauthorized, "HTTP 401"},
			{"500", http.StatusInternalServerError, "HTTP 500"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f := newPublishFixture(t)
				f.lookupStatus = tc.status
				f.lookupBody = `{"message":"lookup boom"}`
				code, out := f.run(t, nil)
				assertFailedWith(t, code, out, "lookup release", tc.want)
				if f.releaseCreates != 0 || len(f.deleted) != 0 || len(f.uploaded) != 0 {
					t.Fatalf("must not create/delete/upload on lookup %d, got create=%d delete=%v upload=%v",
						tc.status, f.releaseCreates, f.deleted, f.uploaded)
				}
			})
		}
	})

	t.Run("release create non-201", func(t *testing.T) {
		t.Parallel()
		f := newPublishFixture(t)
		f.lookupStatus = http.StatusNotFound
		f.lookupBody = `{"message":"Not Found"}`
		f.createStatus = http.StatusInternalServerError
		code, out := f.run(t, nil)
		assertFailedWith(t, code, out, "create release failed", "HTTP 500")
		if f.releaseCreates != 1 || len(f.deleted) != 0 || len(f.uploaded) != 0 {
			t.Fatalf("unexpected mutations on create failure: create=%d delete=%v upload=%v",
				f.releaseCreates, f.deleted, f.uploaded)
		}
	})

	t.Run("upload_asset non-204 delete", func(t *testing.T) {
		t.Parallel()
		f := newPublishFixture(t)
		firstAsset := "onshelf-" + f.version + "-linux-amd64.tar.gz"
		f.lookupBody = `{"id":42,"assets":[{"id":99,"name":"` + firstAsset + `"},{"id":100,"name":"SHA256SUMS"}]}`
		f.deleteStatus = http.StatusInternalServerError
		code, out := f.run(t, nil)
		assertFailedWith(t, code, out, "delete existing asset "+firstAsset, "HTTP 500")
		if strings.Contains(out, "Published") {
			t.Fatalf("must not report Published on delete failure: %s", out)
		}
		if len(f.deleted) != 1 || f.deleted[0] != "99" || len(f.uploaded) != 0 {
			t.Fatalf("must stop after failed delete: delete=%v upload=%v", f.deleted, f.uploaded)
		}
	})

	t.Run("upload_asset non-201 upload", func(t *testing.T) {
		t.Parallel()
		f := newPublishFixture(t)
		firstAsset := "onshelf-" + f.version + "-linux-amd64.tar.gz"
		f.lookupBody = `{"id":42,"assets":[{"id":99,"name":"` + firstAsset + `"},{"id":100,"name":"SHA256SUMS"}]}`
		f.uploadStatus = http.StatusInternalServerError
		code, out := f.run(t, nil)
		assertFailedWith(t, code, out, "upload asset "+firstAsset, "HTTP 500")
		if strings.Contains(out, "Published") {
			t.Fatalf("must not report Published on upload failure: %s", out)
		}
		if len(f.deleted) != 1 || f.deleted[0] != "99" {
			t.Fatalf("must not delete further assets after failed upload: delete=%v", f.deleted)
		}
		if len(f.uploaded) != 1 || f.uploaded[0] != firstAsset {
			t.Fatalf("must not upload further assets after failed upload: upload=%v", f.uploaded)
		}
	})

	t.Run("release_init", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name      string
			overrides map[string]string
			token     *string
			want      string
		}{
			{"missing WEDGWOOD_RELEASE_OUTPUTS", map[string]string{"WEDGWOOD_RELEASE_OUTPUTS": ""}, nil, "WEDGWOOD_RELEASE_OUTPUTS is required"},
			{"missing WEDGWOOD_API_URL", map[string]string{"WEDGWOOD_API_URL": ""}, nil, "WEDGWOOD_API_URL and WEDGWOOD_POD_TOKEN are required"},
			{"missing WEDGWOOD_POD_TOKEN", map[string]string{"WEDGWOOD_POD_TOKEN": ""}, nil, "WEDGWOOD_API_URL and WEDGWOOD_POD_TOKEN are required"},
			{"missing token secret", nil, nil, "token secret missing or empty"},
			{"empty token secret", nil, strPtr(""), "token secret missing or empty"},
			{"newline-only token secret", nil, strPtr("\n"), "is blank"},
			{"whitespace-only token secret", nil, strPtr("   \t\n"), "is blank"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f := newPublishFixture(t)
				if tc.name == "missing token secret" {
					if err := os.Remove(f.tokenFile); err != nil {
						t.Fatal(err)
					}
				} else if tc.token != nil {
					if err := os.WriteFile(f.tokenFile, []byte(*tc.token), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				code, out := f.run(t, tc.overrides)
				assertFailedWith(t, code, out, tc.want)
				f.assertNoSkopeo(t)
				f.assertNoRequests(t)
			})
		}
	})
}

func strPtr(s string) *string { return &s }
