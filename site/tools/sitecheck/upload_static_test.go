package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type uploadStaticFixture struct {
	root       string
	stubBin    string
	curlLog    string
	secretsDir string
	scriptPath string
	basePath   string
	// failURL makes the curl stub exit 22 when it is the upload target.
	failURL string
}

func uploadStaticNewFixture(t *testing.T) *uploadStaticFixture {
	t.Helper()

	root := t.TempDir()
	stubBin := filepath.Join(root, "stub-bin")
	if err := os.MkdirAll(stubBin, 0o755); err != nil {
		t.Fatalf("mkdir stub-bin: %v", err)
	}

	curlStub := `#!/bin/sh
set -eu
last=""
for arg in "$@"; do
  printf '%s\n' "$arg" >> "$TEST_CURL_LOG"
  last="$arg"
done
printf '%s\n' "---" >> "$TEST_CURL_LOG"
if [ -n "${TEST_CURL_FAIL_URL:-}" ] && [ "$last" = "$TEST_CURL_FAIL_URL" ]; then
  exit 22
fi
`
	if err := os.WriteFile(filepath.Join(stubBin, "curl"), []byte(curlStub), 0o755); err != nil {
		t.Fatalf("write curl stub: %v", err)
	}

	scriptPath, err := filepath.Abs(filepath.Join("..", "..", "upload-static.sh"))
	if err != nil {
		t.Fatalf("resolve upload-static.sh: %v", err)
	}

	return &uploadStaticFixture{
		root:       root,
		stubBin:    stubBin,
		curlLog:    filepath.Join(root, "curl.log"),
		secretsDir: filepath.Join(root, "no-secrets"),
		scriptPath: scriptPath,
		basePath:   stubBin + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
}

func uploadStaticRun(t *testing.T, fx *uploadStaticFixture, dir string, withCreds bool, args ...string) (string, string, int) {
	t.Helper()

	cmd := exec.Command("bash", append([]string{fx.scriptPath}, args...)...)
	if dir != "" {
		cmd.Dir = dir
	}
	env := []string{
		"PATH=" + fx.basePath,
		"HOME=" + fx.root,
		"TEST_CURL_LOG=" + fx.curlLog,
		"WEDGWOOD_SECRETS_DIR=" + fx.secretsDir,
	}
	if fx.failURL != "" {
		env = append(env, "TEST_CURL_FAIL_URL="+fx.failURL)
	}
	if withCreds {
		env = append(env,
			"R2_ACCESS_KEY_ID=test-access-key",
			"R2_SECRET_ACCESS_KEY=test-secret-key",
			"R2_BUCKET=onshelf-static",
			"R2_PUBLIC_BASE_URL=https://static.example.com/",
			"CLOUDFLARE_ACCOUNT_ID=acct123",
		)
	}
	cmd.Env = env

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("run upload-static.sh: %v", err)
		}
		exitCode = exitErr.ExitCode()
	}
	return stdout.String(), stderr.String(), exitCode
}

func uploadStaticAssertNoCurl(t *testing.T, fx *uploadStaticFixture) {
	t.Helper()
	if data, err := os.ReadFile(fx.curlLog); err == nil {
		t.Fatalf("expected curl not to be invoked, got log:\n%s", string(data))
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read curl log: %v", err)
	}
}

func TestUploadStaticRejectsDotPrefixes(t *testing.T) {
	t.Parallel()

	cases := []string{
		"./",
		"../",
		"../other-bucket/",
		"screenshots/../other/",
		"screenshots/./other/",
		"screenshots/./",
		"screenshots/../",
		"./a/./b/",
	}

	for _, prefix := range cases {
		t.Run(prefix, func(t *testing.T) {
			t.Parallel()
			fx := uploadStaticNewFixture(t)
			file := filepath.Join(fx.root, "shot.png")
			if err := os.WriteFile(file, []byte("png"), 0o644); err != nil {
				t.Fatalf("write file: %v", err)
			}

			_, stderr, code := uploadStaticRun(t, fx, "", false, prefix, file)
			if code != 2 {
				t.Fatalf("prefix %q: got exit %d, want 2 (stderr: %s)", prefix, code, stderr)
			}
			uploadStaticAssertNoCurl(t, fx)
		})
	}
}

func TestUploadStaticAllowsSafeDottedPrefixes(t *testing.T) {
	t.Parallel()

	cases := []string{
		"v1.0/",
		"a..b/",
		".hidden/",
		"screenshots/2026.12/v1.0/",
		"foo/..bar/",
	}

	for _, prefix := range cases {
		t.Run(prefix, func(t *testing.T) {
			t.Parallel()
			fx := uploadStaticNewFixture(t)
			file := filepath.Join(fx.root, "shot.png")
			if err := os.WriteFile(file, []byte("png"), 0o644); err != nil {
				t.Fatalf("write file: %v", err)
			}

			stdout, stderr, code := uploadStaticRun(t, fx, "", true, prefix, file)
			if code != 0 {
				t.Fatalf("prefix %q: got exit %d, want 0 (stderr: %s)", prefix, code, stderr)
			}
			wantURL := "https://static.example.com/" + prefix + "shot.png\n"
			if stdout != wantURL {
				t.Fatalf("prefix %q: got stdout %q, want %q", prefix, stdout, wantURL)
			}
			logBytes, err := os.ReadFile(fx.curlLog)
			if err != nil {
				t.Fatalf("read curl log: %v", err)
			}
			wantEndpoint := "https://acct123.r2.cloudflarestorage.com/onshelf-static/" + prefix + "shot.png"
			if !strings.Contains(string(logBytes), wantEndpoint) {
				t.Fatalf("curl log missing endpoint %q:\n%s", wantEndpoint, string(logBytes))
			}
		})
	}
}

func TestUploadStaticLeadingDashFilename(t *testing.T) {
	t.Parallel()

	fx := uploadStaticNewFixture(t)
	file := filepath.Join(fx.root, "-shot.png")
	if err := os.WriteFile(file, []byte("png"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	stdout, stderr, code := uploadStaticRun(t, fx, fx.root, true, "screenshots/", "-shot.png")
	if code != 0 {
		t.Fatalf("relative -shot.png: got exit %d, want 0 (stderr: %s)", code, stderr)
	}
	wantURL := "https://static.example.com/screenshots/-shot.png\n"
	if stdout != wantURL {
		t.Fatalf("got stdout %q, want %q", stdout, wantURL)
	}

	logBytes, err := os.ReadFile(fx.curlLog)
	if err != nil {
		t.Fatalf("read curl log: %v", err)
	}
	args := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
	if !strings.Contains(string(logBytes), "Content-Type: image/png") {
		t.Fatalf("curl log missing content type header:\n%s", string(logBytes))
	}
	wantEndpoint := "https://acct123.r2.cloudflarestorage.com/onshelf-static/screenshots/-shot.png"
	foundUpload := false
	foundEndpoint := false
	for i, arg := range args {
		if arg == "--upload-file" && i+1 < len(args) && args[i+1] == "-shot.png" {
			foundUpload = true
		}
		if arg == wantEndpoint {
			foundEndpoint = true
		}
	}
	if !foundUpload {
		t.Fatalf("curl args missing --upload-file -shot.png: %q", args)
	}
	if !foundEndpoint {
		t.Fatalf("curl args missing endpoint %q: %q", wantEndpoint, args)
	}
}

func TestUploadStaticRejectsBadArgs(t *testing.T) {
	t.Parallel()

	fx := uploadStaticNewFixture(t)
	_, stderr, code := uploadStaticRun(t, fx, "", false, "screenshots/")
	if code != 2 {
		t.Fatalf("missing file arg: got exit %d, want 2 (stderr: %s)", code, stderr)
	}
	uploadStaticAssertNoCurl(t, fx)

	file := filepath.Join(fx.root, "shot.png")
	if err := os.WriteFile(file, []byte("png"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	_, stderr, code = uploadStaticRun(t, fx, "", false, "screenshots", file)
	if code != 2 {
		t.Fatalf("missing trailing slash: got exit %d, want 2 (stderr: %s)", code, stderr)
	}
	uploadStaticAssertNoCurl(t, fx)
}

func TestUploadStaticStopsOnCurlFailure(t *testing.T) {
	t.Parallel()

	fx := uploadStaticNewFixture(t)
	files := []string{"a.png", "b.png", "c.png", "d.png"}
	var paths []string
	for _, name := range files {
		file := filepath.Join(fx.root, name)
		if err := os.WriteFile(file, []byte("png"), 0o644); err != nil {
			t.Fatalf("write file: %v", err)
		}
		paths = append(paths, file)
	}
	fx.failURL = "https://acct123.r2.cloudflarestorage.com/onshelf-static/screenshots/b.png"

	stdout, stderr, code := uploadStaticRun(t, fx, "", true, append([]string{"screenshots/"}, paths...)...)
	if code == 0 {
		t.Fatalf("got exit 0, want nonzero when curl fails (stdout: %s, stderr: %s)", stdout, stderr)
	}
	wantStdout := "https://static.example.com/screenshots/a.png\n"
	if stdout != wantStdout {
		t.Fatalf("got stdout %q, want %q (failed object must not be printed)", stdout, wantStdout)
	}

	logBytes, err := os.ReadFile(fx.curlLog)
	if err != nil {
		t.Fatalf("read curl log: %v", err)
	}
	log := string(logBytes)
	if !strings.Contains(log, fx.failURL) {
		t.Fatalf("curl log missing failed upload %q:\n%s", fx.failURL, log)
	}
	for _, name := range []string{"c.png", "d.png"} {
		if strings.Contains(log, name) {
			t.Fatalf("curl invoked for %s after failure:\n%s", name, log)
		}
	}
}
