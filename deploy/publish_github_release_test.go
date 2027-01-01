package deploy_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

type tarEntry struct {
	name string
	body []byte
}

func tarGz(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o755, Size: int64(len(e.body))}); err != nil {
			t.Fatalf("tar header %s: %v", e.name, err)
		}
		if _, err := tw.Write(e.body); err != nil {
			t.Fatalf("tar write %s: %v", e.name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}

func untarGz(t *testing.T, data []byte) map[string]string {
	t.Helper()
	gr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer func() { _ = gr.Close() }()
	tr := tar.NewReader(gr)
	out := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("tar read %s: %v", hdr.Name, err)
		}
		out[hdr.Name] = string(body)
	}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func writeShim(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/usr/bin/env bash\nset -euo pipefail\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("write shim %s: %v", path, err)
	}
}

func initCommitRepo(t *testing.T, dir string) string {
	t.Helper()
	run := func(env []string, args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append([]string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + dir,
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.test",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.test",
			"GIT_AUTHOR_DATE=2026-12-24T12:00:00Z",
			"GIT_COMMITTER_DATE=2026-12-24T12:00:00Z",
		}, env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run(nil, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(nil, "add", "README.md")
	run(nil, "commit", "-m", "initial")
	return run(nil, "rev-parse", "HEAD")
}

func TestPublishGHCRPromotesDigestPinnedManifest(t *testing.T) {
	t.Parallel()
	const imageRef = "apps.example.test:5000/onshelf/onshelf@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	scriptAbs, err := filepath.Abs("publish-ghcr.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	repoDir := filepath.Join(dir, "repo")
	shimBin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(shimBin, 0o755); err != nil {
		t.Fatal(err)
	}
	commit := initCommitRepo(t, repoDir)
	expectedVersion := "v2026.12.24-" + commit[:7]

	authFile := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(authFile, []byte(`{"auths":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	skopeoLog := filepath.Join(dir, "skopeo.log")
	writeShim(t, filepath.Join(shimBin, "skopeo"), `printf '%s\n' "$*" >> "`+skopeoLog+`"`)

	runGHCR := func(outputsJSON, authPath string) (int, string) {
		cmd := exec.Command("bash", scriptAbs)
		cmd.Dir = repoDir
		env := []string{
			"PATH=" + shimBin + ":/usr/bin:/bin",
		}
		if outputsJSON != "" {
			env = append(env, "WEDGWOOD_RELEASE_OUTPUTS="+outputsJSON)
		}
		if authPath != "" {
			env = append(env, "REGISTRY_AUTH_FILE="+authPath)
		}
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				return ee.ExitCode(), string(out)
			}
			t.Fatalf("exec publish-ghcr.sh: %v", err)
		}
		return 0, string(out)
	}

	// Happy path with source_commit_sha and REGISTRY_AUTH_FILE.
	outJSON, _ := json.Marshal(map[string]any{
		"onshelf-image": map[string]string{
			"image_ref":         imageRef,
			"source_commit_sha": commit,
		},
	})
	code, out := runGHCR(string(outJSON), authFile)
	if code != 0 {
		t.Fatalf("publish-ghcr.sh failed code=%d out=%s", code, out)
	}
	callsBytes, err := os.ReadFile(skopeoLog)
	if err != nil {
		t.Fatalf("read skopeo log: %v", err)
	}
	calls := string(callsBytes)
	for _, want := range []string{
		"copy --all --src-tls-verify=false --dest-authfile " + authFile + " docker://" + imageRef + " docker://ghcr.io/jduncan-rva/onshelf:" + expectedVersion,
		"copy --all --src-tls-verify=false --dest-authfile " + authFile + " docker://" + imageRef + " docker://ghcr.io/jduncan-rva/onshelf:latest",
	} {
		if !strings.Contains(calls, want) {
			t.Fatalf("skopeo log missing %q:\n%s", want, calls)
		}
	}

	// Fail-closed cases.
	for _, tc := range []struct {
		name    string
		outputs string
		want    string
	}{
		{"missing WEDGWOOD_RELEASE_OUTPUTS", "", "WEDGWOOD_RELEASE_OUTPUTS is required"},
		{"non-digest tag", `{"onshelf-image":{"image_ref":"apps.example.test:5000/onshelf/onshelf:latest"}}`, "digest-pinned"},
		{"bad digest", `{"onshelf-image":{"image_ref":"apps.example.test:5000/onshelf/onshelf@sha256:deadbeef"}}`, "digest-pinned"},
		{"unresolvable source_commit_sha", `{"onshelf-image":{"image_ref":"` + imageRef + `","source_commit_sha":"deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"}}`, "cannot resolve"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(skopeoLog)
			code, out := runGHCR(tc.outputs, "")
			assertFailedWith(t, code, out, tc.want)
			if _, err := os.Stat(skopeoLog); !os.IsNotExist(err) {
				t.Fatalf("skopeo must not run on %s", tc.name)
			}
		})
	}
}

type publishFixture struct {
	version        string
	commit         string
	dir            string
	bundleBytes    []byte
	bundleSHA      string
	pubFile        string
	shimBin        string
	signTool       string
	signLog        string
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
	uploadedBodies map[string][]byte
}

func newPublishFixture(t *testing.T, omitEntries ...string) *publishFixture {
	t.Helper()
	const (
		version = "v2026.12.24-abc1234"
		commit  = "abc1234000000000000000000000000000000000"
	)
	omit := map[string]bool{}
	for _, name := range omitEntries {
		omit[name] = true
	}
	meta, _ := json.Marshal(map[string]string{"version": version, "commit": commit, "build_time": "2026-12-24T12:00:00Z"})
	allEntries := []tarEntry{
		{"onshelf-" + version + "-linux-amd64.tar.gz", tarGz(t, tarEntry{"onshelf", []byte("bin-linux-amd64")})},
		{"onshelf-" + version + "-linux-arm64.tar.gz", tarGz(t, tarEntry{"onshelf", []byte("bin-linux-arm64")})},
		{"onshelf-" + version + "-darwin-amd64.tar.gz", tarGz(t, tarEntry{"onshelf", []byte("unsigned-darwin-amd64")})},
		{"onshelf-" + version + "-darwin-arm64.tar.gz", tarGz(t, tarEntry{"onshelf", []byte("unsigned-darwin-arm64")})},
		{"onshelf-" + version + "-windows-amd64.tar.gz", tarGz(t, tarEntry{"onshelf.exe", []byte("bin-windows-amd64")})},
		{"SHA256SUMS", []byte("stale\n")},
		{"metadata.json", meta},
	}
	entries := make([]tarEntry, 0, len(allEntries))
	for _, e := range allEntries {
		if !omit[e.name] {
			entries = append(entries, e)
		}
	}
	bundleBytes := tarGz(t, entries...)
	bundleSHA := sha256Hex(bundleBytes)

	dir := t.TempDir()
	pubDir := filepath.Join(dir, "publishers")
	shimBin := filepath.Join(dir, "bin")
	for _, d := range []string{pubDir, shimBin} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	pubFile := filepath.Join(pubDir, "github-releases-onshelf.json")
	if err := os.WriteFile(pubFile, []byte(`{"repository":"jduncan-rva/onshelf","token":"ghp_test_token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	signLog := filepath.Join(dir, "sign.log")
	signTool := filepath.Join(shimBin, "apple-macos-cli-sign-notarize")
	writeShim(t, signTool, `
for p in "$@"; do
  printf '%s\n' "$p" >> "`+signLog+`"
  printf 'SIGNED:%s' "$(cat "$p")" > "$p.tmp"
  mv "$p.tmp" "$p"
done`)

	f := &publishFixture{
		version:        version,
		commit:         commit,
		dir:            dir,
		bundleBytes:    bundleBytes,
		bundleSHA:      bundleSHA,
		pubFile:        pubFile,
		shimBin:        shimBin,
		signTool:       signTool,
		signLog:        signLog,
		lookupStatus:   http.StatusNotFound,
		lookupBody:     `{"message":"Not Found"}`,
		createStatus:   http.StatusCreated,
		deleteStatus:   http.StatusNoContent,
		uploadStatus:   http.StatusCreated,
		uploadedBodies: map[string][]byte{},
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
		if r.Header.Get("Authorization") != "Bearer pod-tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write(f.bundleBytes)
	case r.Method == http.MethodGet && r.URL.Path == "/repos/jduncan-rva/onshelf/releases/tags/"+f.version:
		f.releaseLookups++
		w.WriteHeader(f.lookupStatus)
		_, _ = w.Write([]byte(f.lookupBody))
	case r.Method == http.MethodPost && r.URL.Path == "/repos/jduncan-rva/onshelf/releases":
		f.releaseCreates++
		var req struct {
			TagName string `json:"tag_name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.TagName != f.version {
			http.Error(w, "bad tag", http.StatusBadRequest)
			return
		}
		w.WriteHeader(f.createStatus)
		_, _ = w.Write([]byte(`{"id":42,"assets":[]}`))
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/repos/jduncan-rva/onshelf/releases/assets/"):
		f.deleted = append(f.deleted, filepath.Base(r.URL.Path))
		w.WriteHeader(f.deleteStatus)
	case r.Method == http.MethodPost && r.URL.Path == "/repos/jduncan-rva/onshelf/releases/42/assets":
		name := r.URL.Query().Get("name")
		body, _ := io.ReadAll(r.Body)
		f.uploaded = append(f.uploaded, name)
		f.uploadedBodies[name] = body
		w.WriteHeader(f.uploadStatus)
		_, _ = w.Write([]byte(`{"message":"upload error"}`))
	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.String(), http.StatusNotFound)
	}
}

func (f *publishFixture) defaultOutputs(wantSHA string) string {
	b, _ := json.Marshal(map[string]any{
		"onshelf-binaries": map[string]string{
			"download_path": "/artifacts/bin.tar.gz",
			"sha256":        wantSHA,
		},
	})
	return string(b)
}

func (f *publishFixture) run(t *testing.T, overrides map[string]string) (int, string) {
	t.Helper()
	envMap := map[string]string{
		"PATH":                     f.shimBin + ":/usr/bin:/bin",
		"WEDGWOOD_RELEASE_OUTPUTS": f.defaultOutputs(f.bundleSHA),
		"WEDGWOOD_API_URL":         f.srv.URL,
		"WEDGWOOD_POD_TOKEN":       "pod-tok",
		"WEDGWOOD_STORE_PUBLISHER_GITHUB_RELEASES_ONSHELF_FILE": f.pubFile,
		"ONSHELF_GITHUB_API_URL":                                f.srv.URL,
		"ONSHELF_GITHUB_UPLOAD_URL":                             f.srv.URL,
		"ONSHELF_APPLE_CLI_SIGN_TOOL":                           f.signTool,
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

func (f *publishFixture) assertNoSigning(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(f.signLog); !os.IsNotExist(err) {
		calls, _ := os.ReadFile(f.signLog)
		t.Fatalf("sign tool must not run, got:\n%s", calls)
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

func TestPublishGitHubReleaseSignsAndPublishesAtomically(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)

	// First run creates the release after signing both darwin binaries in a single invocation.
	code, out := f.run(t, nil)
	if code != 0 {
		t.Fatalf("first run failed code=%d out=%s", code, out)
	}
	if f.bundleGets != 1 {
		t.Fatalf("expected 1 bundle download, got %d", f.bundleGets)
	}
	signLinesBytes, err := os.ReadFile(f.signLog)
	if err != nil {
		t.Fatalf("read sign log: %v", err)
	}
	signLines := strings.TrimSpace(string(signLinesBytes))
	if !strings.Contains(signLines, "darwin-amd64/onshelf") || !strings.Contains(signLines, "darwin-arm64/onshelf") {
		t.Fatalf("expected both darwin binaries signed, got:\n%s", signLines)
	}

	// Verify darwin tarballs are signed and non-darwin tarballs are untouched.
	for _, arch := range []string{"amd64", "arm64"} {
		name := "onshelf-" + f.version + "-darwin-" + arch + ".tar.gz"
		files := untarGz(t, f.uploadedBodies[name])
		want := "SIGNED:unsigned-darwin-" + arch
		if got := files["onshelf"]; got != want {
			t.Fatalf("%s contents = %q, want %q", name, got, want)
		}
	}
	if got := untarGz(t, f.uploadedBodies["onshelf-"+f.version+"-linux-amd64.tar.gz"])["onshelf"]; got != "bin-linux-amd64" {
		t.Fatalf("linux-amd64 binary altered: %q", got)
	}
	if got := untarGz(t, f.uploadedBodies["onshelf-"+f.version+"-windows-amd64.tar.gz"])["onshelf.exe"]; got != "bin-windows-amd64" {
		t.Fatalf("windows-amd64 binary altered: %q", got)
	}

	// Verify SHA256SUMS matches every uploaded tarball in sorted order.
	tarNames := []string{}
	for name := range f.uploadedBodies {
		if strings.HasSuffix(name, ".tar.gz") {
			tarNames = append(tarNames, name)
		}
	}
	sort.Strings(tarNames)
	if len(tarNames) != 5 {
		t.Fatalf("expected 5 uploaded tarballs, got %v", tarNames)
	}
	var wantSums strings.Builder
	for _, name := range tarNames {
		wantSums.WriteString(sha256Hex(f.uploadedBodies[name]) + "  " + name + "\n")
	}
	if got := string(f.uploadedBodies["SHA256SUMS"]); got != wantSums.String() {
		t.Fatalf("SHA256SUMS mismatch:\ngot:\n%s\nwant:\n%s", got, wantSums.String())
	}
	wantUploaded := append(append([]string(nil), tarNames...), "SHA256SUMS")
	if strings.Join(f.uploaded, "\n") != strings.Join(wantUploaded, "\n") {
		t.Fatalf("uploaded assets mismatch:\ngot:  %v\nwant: %v", f.uploaded, wantUploaded)
	}

	// Second run is idempotent: reuses existing release and deletes+replaces matching assets.
	f.lookupStatus = http.StatusOK
	f.lookupBody = `{"id":42,"assets":[{"id":99,"name":"SHA256SUMS"}]}`
	f.deleted = nil
	code, out = f.run(t, nil)
	if code != 0 || !strings.Contains(out, "already exists") {
		t.Fatalf("second run failed code=%d out=%s", code, out)
	}
	if len(f.deleted) != 1 || f.deleted[0] != "99" {
		t.Fatalf("expected asset 99 deleted on rerun, got %v", f.deleted)
	}
}

func TestPublishGitHubReleaseFailClosed(t *testing.T) {
	t.Parallel()

	t.Run("missing sign tool before any HTTP call", func(t *testing.T) {
		t.Parallel()
		f := newPublishFixture(t)
		code, out := f.run(t, map[string]string{"ONSHELF_APPLE_CLI_SIGN_TOOL": filepath.Join(f.dir, "missing-sign")})
		assertFailedWith(t, code, out, "not executable")
		f.assertNoRequests(t)
		f.assertNoSigning(t)
	})

	t.Run("SHA mismatch before signing or GitHub calls", func(t *testing.T) {
		t.Parallel()
		f := newPublishFixture(t)
		code, out := f.run(t, map[string]string{"WEDGWOOD_RELEASE_OUTPUTS": f.defaultOutputs(strings.Repeat("0", 64))})
		assertFailedWith(t, code, out, "SHA-256 mismatch")
		f.assertNoSigning(t)
		if f.releaseLookups != 0 || f.releaseCreates != 0 || len(f.uploaded) != 0 {
			t.Fatalf("must not touch GitHub on SHA mismatch")
		}
	})

	t.Run("signing failure aborts before GitHub calls", func(t *testing.T) {
		t.Parallel()
		f := newPublishFixture(t)
		writeShim(t, f.signTool, `echo "notary rejected" >&2; exit 1`)
		code, out := f.run(t, nil)
		assertFailedWith(t, code, out, "notary rejected")
		if f.releaseLookups != 0 || f.releaseCreates != 0 || len(f.uploaded) != 0 {
			t.Fatalf("must not touch GitHub after sign failure")
		}
	})

	t.Run("missing darwin tarball", func(t *testing.T) {
		t.Parallel()
		f := newPublishFixture(t, "onshelf-v2026.12.24-abc1234-darwin-arm64.tar.gz")
		code, out := f.run(t, nil)
		assertFailedWith(t, code, out, "darwin-arm64.tar.gz missing")
		f.assertNoSigning(t)
		if f.releaseLookups != 0 || f.releaseCreates != 0 {
			t.Fatalf("must not touch GitHub when darwin tarball missing")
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
					t.Fatalf("must not mutate on lookup %d", tc.status)
				}
			})
		}
	})

	t.Run("release create non-201", func(t *testing.T) {
		t.Parallel()
		f := newPublishFixture(t)
		f.createStatus = http.StatusInternalServerError
		code, out := f.run(t, nil)
		assertFailedWith(t, code, out, "create release failed", "HTTP 500")
		if f.releaseCreates != 1 || len(f.deleted) != 0 || len(f.uploaded) != 0 {
			t.Fatalf("unexpected mutations on create failure")
		}
	})

	t.Run("upload_asset non-204 delete", func(t *testing.T) {
		t.Parallel()
		f := newPublishFixture(t)
		firstAsset := "onshelf-" + f.version + "-darwin-amd64.tar.gz"
		f.lookupStatus = http.StatusOK
		f.lookupBody = `{"id":42,"assets":[{"id":99,"name":"` + firstAsset + `"},{"id":100,"name":"SHA256SUMS"}]}`
		f.deleteStatus = http.StatusInternalServerError
		code, out := f.run(t, nil)
		assertFailedWith(t, code, out, "delete existing asset "+firstAsset, "HTTP 500")
		if len(f.deleted) != 1 || f.deleted[0] != "99" || len(f.uploaded) != 0 {
			t.Fatalf("must stop after failed delete: delete=%v upload=%v", f.deleted, f.uploaded)
		}
	})

	t.Run("upload_asset non-201 upload", func(t *testing.T) {
		t.Parallel()
		f := newPublishFixture(t)
		firstAsset := "onshelf-" + f.version + "-darwin-amd64.tar.gz"
		f.lookupStatus = http.StatusOK
		f.lookupBody = `{"id":42,"assets":[{"id":99,"name":"` + firstAsset + `"},{"id":100,"name":"SHA256SUMS"}]}`
		f.uploadStatus = http.StatusInternalServerError
		code, out := f.run(t, nil)
		assertFailedWith(t, code, out, "upload asset "+firstAsset, "HTTP 500")
		if len(f.deleted) != 1 || f.deleted[0] != "99" || len(f.uploaded) != 1 || f.uploaded[0] != firstAsset {
			t.Fatalf("must stop after failed upload: delete=%v upload=%v", f.deleted, f.uploaded)
		}
	})

	t.Run("init env and publisher guards", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name      string
			overrides map[string]string
			pubBody   *string
			want      string
		}{
			{"missing WEDGWOOD_RELEASE_OUTPUTS", map[string]string{"WEDGWOOD_RELEASE_OUTPUTS": ""}, nil, "WEDGWOOD_RELEASE_OUTPUTS is required"},
			{"missing WEDGWOOD_API_URL", map[string]string{"WEDGWOOD_API_URL": ""}, nil, "WEDGWOOD_API_URL and WEDGWOOD_POD_TOKEN are required"},
			{"missing WEDGWOOD_POD_TOKEN", map[string]string{"WEDGWOOD_POD_TOKEN": ""}, nil, "WEDGWOOD_API_URL and WEDGWOOD_POD_TOKEN are required"},
			{"missing publisher env var", map[string]string{"WEDGWOOD_STORE_PUBLISHER_GITHUB_RELEASES_ONSHELF_FILE": ""}, nil, "WEDGWOOD_STORE_PUBLISHER_GITHUB_RELEASES_ONSHELF_FILE is required"},
			{"missing publisher file", nil, nil, "publisher file missing or empty"},
			{"empty publisher file", nil, strPtr(""), "publisher file missing or empty"},
			{"missing token field", nil, strPtr(`{"repository":"jduncan-rva/onshelf"}`), "missing token"},
			{"blank token", nil, strPtr(`{"repository":"jduncan-rva/onshelf","token":"   \t\n"}`), "token is blank"},
			{"missing repository field", nil, strPtr(`{"token":"ghp_test_token"}`), "missing repository"},
			{"blank repository", nil, strPtr(`{"repository":"   ","token":"ghp_test_token"}`), "missing repository"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f := newPublishFixture(t)
				if tc.name == "missing publisher file" {
					if err := os.Remove(f.pubFile); err != nil {
						t.Fatal(err)
					}
				} else if tc.pubBody != nil {
					if err := os.WriteFile(f.pubFile, []byte(*tc.pubBody), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				code, out := f.run(t, tc.overrides)
				assertFailedWith(t, code, out, tc.want)
				f.assertNoSigning(t)
				f.assertNoRequests(t)
			})
		}
	})
}

func strPtr(s string) *string { return &s }

func TestPublishGHCRTagMatchesBuildStampForSourceCommit(t *testing.T) {
	t.Parallel()
	const imageRef = "apps.example.test:5000/onshelf/onshelf@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	scriptAbs, err := filepath.Abs("publish-ghcr.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	repoDir := filepath.Join(dir, "repo")
	shimBin := filepath.Join(dir, "bin")
	for _, d := range []string{repoDir, shimBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sourceSHA := initCommitRepo(t, repoDir)

	// Advance HEAD to a commit with a different date and SHA than the source.
	cmd := exec.Command("git", "commit", "--allow-empty", "-q", "-m", "later")
	cmd.Dir = repoDir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + dir,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.test",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.test",
		"GIT_AUTHOR_DATE=2026-03-01T12:00:00Z",
		"GIT_COMMITTER_DATE=2026-03-01T12:00:00Z",
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit failed: %v\n%s", err, out)
	}

	skopeoLog := filepath.Join(dir, "skopeo.log")
	writeShim(t, filepath.Join(shimBin, "skopeo"), `printf '%s\n' "$*" >> "`+skopeoLog+`"`)

	outJSON, err := json.Marshal(map[string]any{
		"onshelf-image": map[string]string{"image_ref": imageRef, "source_commit_sha": sourceSHA},
	})
	if err != nil {
		t.Fatal(err)
	}
	run := exec.Command("bash", scriptAbs)
	run.Dir = repoDir
	run.Env = []string{
		"PATH=" + shimBin + ":/usr/bin:/bin",
		"WEDGWOOD_RELEASE_OUTPUTS=" + string(outJSON),
	}
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("publish-ghcr.sh failed: %v\n%s", err, out)
	}

	calls, err := os.ReadFile(skopeoLog)
	if err != nil {
		t.Fatalf("read skopeo log: %v", err)
	}
	wantTag := "ghcr.io/jduncan-rva/onshelf:" + buildStampCommitTag(t, repoDir, sourceSHA)
	if !strings.Contains(string(calls), "docker://"+wantTag) {
		t.Fatalf("skopeo log missing build-stamp tag %q:\n%s", wantTag, calls)
	}
}
