package deploy_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	operatorEnvFile      = "/etc/onshelf/onshelf.env"
	devOperatorEnvFile   = "/etc/onshelf/onshelf-dev.env"
	expectedDevImageLine = "Image=localhost/wedgwood-quadlet:onshelf-dev"
)

func parseQuadletSections(raw string) map[string][]string {
	sections := map[string][]string{}
	current := ""
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			current = trimmed[1 : len(trimmed)-1]
			continue
		}
		sections[current] = append(sections[current], trimmed)
	}
	return sections
}

func containsLine(lines []string, want string) bool {
	for _, line := range lines {
		if line == want {
			return true
		}
	}
	return false
}

func TestDeployScriptsSyntax(t *testing.T) {
	t.Parallel()

	quadlet, err := os.ReadFile("onshelf-dev.container")
	if err != nil {
		t.Fatalf("read onshelf-dev.container: %v", err)
	}
	imageLines := 0
	for _, line := range strings.Split(string(quadlet), "\n") {
		if strings.HasPrefix(line, "Image=") {
			imageLines++
		}
	}
	if imageLines != 1 {
		t.Fatalf("onshelf-dev.container must contain exactly one Image= line, got %d", imageLines)
	}

	for _, script := range []string{
		"build-stamp.sh",
		"build-image.sh",
		"build-binaries.sh",
		"publish-ghcr.sh",
		"publish-github-release.sh",
		"release-manifest.sh",
	} {
		if out, err := exec.Command("bash", "-n", script).CombinedOutput(); err != nil {
			t.Fatalf("bash -n %s failed: %v\n%s", script, err, out)
		}
	}
}

func assertQuadletMasterKey(t *testing.T, path, raw string, containerLines []string, secretName string) {
	t.Helper()
	mountPath := "/run/secrets/" + secretName
	if strings.HasPrefix(mountPath, "/data/") || mountPath == "/data" {
		t.Fatalf("%s master key mount %q must be outside /data", path, mountPath)
	}
	wantSecret := "Secret=" + secretName + ",type=mount,target=" + mountPath
	wantEnv := "Environment=ONSHELF_MASTER_KEY_FILE=" + mountPath
	if !containsLine(containerLines, wantSecret) {
		t.Fatalf("%s [Container] missing %q: %v", path, wantSecret, containerLines)
	}
	if !containsLine(containerLines, wantEnv) {
		t.Fatalf("%s [Container] missing %q: %v", path, wantEnv, containerLines)
	}
	for _, line := range containerLines {
		if strings.Contains(line, "ONSHELF_MASTER_KEY_BASE64") {
			t.Fatalf("%s [Container] must not set both master key sources: %q", path, line)
		}
	}
	if !strings.Contains(raw, secretName) || !strings.Contains(raw, "out-of-band") {
		t.Fatalf("%s comments must document out-of-band provisioning of %s", path, secretName)
	}
}

func assertQuadletContract(t *testing.T, path, envFile, dataDir, port, imageLine, secretName string) {
	t.Helper()
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	raw := string(rawBytes)
	sections := parseQuadletSections(raw)
	assertQuadletMasterKey(t, path, raw, sections["Container"], secretName)

	var serviceEnvFiles []string
	for _, line := range sections["Service"] {
		if strings.HasPrefix(line, "EnvironmentFile=") {
			serviceEnvFiles = append(serviceEnvFiles, line)
		}
	}
	wantServiceEnvFile := []string{"EnvironmentFile=-" + envFile}
	if !reflect.DeepEqual(serviceEnvFiles, wantServiceEnvFile) {
		t.Fatalf("%s [Service] EnvironmentFile=%v, want %v", path, serviceEnvFiles, wantServiceEnvFile)
	}

	var podmanArgs []string
	for _, line := range sections["Container"] {
		if strings.HasPrefix(line, "EnvironmentFile=") {
			t.Fatalf("%s [Container] must not declare %q (not optional in Podman Quadlet)", path, line)
		}
		if strings.HasPrefix(line, "EnvironmentHost=") {
			t.Fatalf("%s [Container] must not declare %q (must scope forwarded env vars)", path, line)
		}
		if strings.HasPrefix(line, "PodmanArgs=") {
			podmanArgs = append(podmanArgs, strings.TrimPrefix(line, "PodmanArgs="))
		}
		if strings.HasPrefix(line, "Environment=") {
			key := strings.SplitN(strings.TrimPrefix(line, "Environment="), "=", 2)[0]
			if strings.HasPrefix(key, "ONSHELF_SSO_") ||
				key == "ONSHELF_GOOGLE_BOOKS_KEY" ||
				key == "ONSHELF_HARDCOVER_TOKEN" ||
				key == "ONSHELF_AUDIOBOOKSHELF_URLS" ||
				key == "ONSHELF_OPENWARNINGS_BASE_URL" ||
				key == "ONSHELF_OPENWARNINGS_CONTRIBUTE_URL" ||
				key == "ONSHELF_OPENWARNINGS_CONTRIBUTE_TOKEN" ||
				key == "ONSHELF_DISABLE_ENRICHMENT" {
				t.Fatalf("%s operator setting %q must not be hardcoded in Quadlet", path, line)
			}
		}
	}

	wantPodmanArgs := []string{
		"--env=ONSHELF_SSO_*",
		"--env=ONSHELF_GOOGLE_BOOKS_KEY",
		"--env=ONSHELF_HARDCOVER_TOKEN",
		"--env=ONSHELF_AUDIOBOOKSHELF_URLS",
		"--env=ONSHELF_OPENWARNINGS_BASE_URL",
		"--env=ONSHELF_OPENWARNINGS_CONTRIBUTE_URL",
		"--env=ONSHELF_OPENWARNINGS_CONTRIBUTE_TOKEN",
		"--env=ONSHELF_DISABLE_ENRICHMENT",
	}
	if !reflect.DeepEqual(podmanArgs, wantPodmanArgs) {
		t.Fatalf("%s [Container] PodmanArgs=%v, want %v", path, podmanArgs, wantPodmanArgs)
	}

	if !containsLine(sections["Unit"], "RequiresMountsFor="+dataDir) {
		t.Fatalf("%s [Unit] missing RequiresMountsFor=%s: %v", path, dataDir, sections["Unit"])
	}
	wantDefaults := []string{
		imageLine,
		"Network=host",
		"Volume=" + dataDir + ":/data",
		"Environment=ONSHELF_DATA_DIR=/data",
		"Environment=ONSHELF_ADDR=:" + port,
		"Environment=ONSHELF_COOKIE_SECURE=1",
		"Environment=TZ=America/New_York",
		"HealthCmd=/usr/local/bin/onshelf healthcheck",
		"HealthInterval=30s",
		"HealthRetries=3",
	}
	for _, want := range wantDefaults {
		if !containsLine(sections["Container"], want) {
			t.Fatalf("%s [Container] missing retained default %q", path, want)
		}
	}

	if !strings.Contains(raw, envFile) || !strings.Contains(raw, "0600") {
		t.Fatalf("%s comments must document %s and mode 0600", path, envFile)
	}
}

func assertComposeMasterKeyContract(t *testing.T) {
	t.Helper()
	rawBytes, err := os.ReadFile("examples/compose.yaml")
	if err != nil {
		t.Fatalf("read examples/compose.yaml: %v", err)
	}
	raw := string(rawBytes)
	for _, want := range []string{
		"ONSHELF_MASTER_KEY_FILE: /run/secrets/onshelf_master_key",
		"onshelf_master_key",
		"file: ./secrets/onshelf-master-key",
		"out-of-band",
	} {
		if !strings.Contains(raw, want) {
			t.Fatalf("examples/compose.yaml missing %q", want)
		}
	}
	if strings.Contains(raw, "ONSHELF_MASTER_KEY_BASE64") {
		t.Fatal("examples/compose.yaml must not set ONSHELF_MASTER_KEY_BASE64")
	}
}

func assertSystemdMasterKeyContract(t *testing.T) {
	t.Helper()
	rawBytes, err := os.ReadFile("examples/onshelf.service")
	if err != nil {
		t.Fatalf("read examples/onshelf.service: %v", err)
	}
	raw := string(rawBytes)
	sections := parseQuadletSections(raw)
	for _, want := range []string{
		"LoadCredential=master-key:/etc/onshelf/master.key",
		"Environment=ONSHELF_MASTER_KEY_FILE=%d/master-key",
	} {
		if !containsLine(sections["Service"], want) {
			t.Fatalf("examples/onshelf.service [Service] missing %q: %v", want, sections["Service"])
		}
	}
	for _, line := range sections["Service"] {
		if strings.Contains(line, "ONSHELF_MASTER_KEY_BASE64") {
			t.Fatalf("examples/onshelf.service must not set both master key sources: %q", line)
		}
	}
	if !strings.Contains(raw, "out-of-band") || !strings.Contains(raw, "/etc/onshelf/master.key") {
		t.Fatal("examples/onshelf.service comments must document out-of-band provisioning of /etc/onshelf/master.key")
	}
}

func assertCloudMasterKeyTemplates(t *testing.T) {
	t.Helper()

	flyBytes, err := os.ReadFile("examples/fly.toml")
	if err != nil {
		t.Fatalf("read examples/fly.toml: %v", err)
	}
	flyRaw := string(flyBytes)
	if !strings.Contains(flyRaw, "fly secrets set ONSHELF_MASTER_KEY_BASE64=") || !strings.Contains(flyRaw, "out-of-band") {
		t.Fatal("examples/fly.toml must document out-of-band fly secrets set ONSHELF_MASTER_KEY_BASE64")
	}
	for _, line := range strings.Split(flyRaw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.Contains(trimmed, "ONSHELF_MASTER_KEY_BASE64") || strings.Contains(trimmed, "ONSHELF_MASTER_KEY_FILE") {
			t.Fatalf("examples/fly.toml must not commit master key env var in active config: %q", trimmed)
		}
	}

	railwayBytes, err := os.ReadFile("examples/railway.json")
	if err != nil {
		t.Fatalf("read examples/railway.json: %v", err)
	}
	var railway struct {
		Services struct {
			OnShelf struct {
				Variables map[string]string `json:"variables"`
			} `json:"onshelf"`
		} `json:"services"`
	}
	if err := json.Unmarshal(railwayBytes, &railway); err != nil {
		t.Fatalf("parse examples/railway.json: %v", err)
	}
	if val, ok := railway.Services.OnShelf.Variables["ONSHELF_MASTER_KEY_BASE64"]; !ok || val != "" {
		t.Fatalf("examples/railway.json ONSHELF_MASTER_KEY_BASE64 must be present with empty value (no committed key), got ok=%v val=%q", ok, val)
	}
	if _, ok := railway.Services.OnShelf.Variables["ONSHELF_MASTER_KEY_FILE"]; ok {
		t.Fatal("examples/railway.json must not set both master key sources")
	}

	renderBytes, err := os.ReadFile("examples/render.yaml")
	if err != nil {
		t.Fatalf("read examples/render.yaml: %v", err)
	}
	renderRaw := string(renderBytes)
	if !strings.Contains(renderRaw, "key: ONSHELF_MASTER_KEY_BASE64\n        sync: false") || !strings.Contains(renderRaw, "out-of-band") {
		t.Fatal("examples/render.yaml must declare ONSHELF_MASTER_KEY_BASE64 with sync: false and out-of-band comment")
	}
	if strings.Contains(renderRaw, "ONSHELF_MASTER_KEY_FILE") {
		t.Fatal("examples/render.yaml must not set both master key sources")
	}
}

func TestDevQuadletOperatorEnvContract(t *testing.T) {
	t.Parallel()

	assertQuadletContract(t, "onshelf-dev.container", devOperatorEnvFile, "/home/jduncan/onshelf-dev-data", "8090", expectedDevImageLine, "onshelf-dev-master-key")

	example, err := os.ReadFile("examples/onshelf.container")
	if err != nil {
		t.Fatalf("read examples/onshelf.container: %v", err)
	}
	exampleSections := parseQuadletSections(string(example))
	assertQuadletMasterKey(t, "examples/onshelf.container", string(example), exampleSections["Container"], "onshelf-master-key")
	for _, want := range []string{
		"PodmanArgs=--env=ONSHELF_OPENWARNINGS_BASE_URL",
		"PodmanArgs=--env=ONSHELF_OPENWARNINGS_CONTRIBUTE_URL",
		"PodmanArgs=--env=ONSHELF_OPENWARNINGS_CONTRIBUTE_TOKEN",
	} {
		if !containsLine(exampleSections["Container"], want) {
			t.Fatalf("examples/onshelf.container missing %s: %v", want, exampleSections["Container"])
		}
	}
	for _, line := range exampleSections["Container"] {
		if strings.HasPrefix(line, "Environment=") {
			key := strings.SplitN(strings.TrimPrefix(line, "Environment="), "=", 2)[0]
			if key == "ONSHELF_OPENWARNINGS_CONTRIBUTE_URL" || key == "ONSHELF_OPENWARNINGS_CONTRIBUTE_TOKEN" {
				t.Fatalf("examples/onshelf.container operator setting %q must not be hardcoded in Quadlet", line)
			}
		}
	}

	assertComposeMasterKeyContract(t)
	assertSystemdMasterKeyContract(t)
	assertCloudMasterKeyTemplates(t)

	readme, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	if !strings.Contains(string(readme), operatorEnvFile) || !strings.Contains(string(readme), "0600") {
		t.Fatalf("README.md must document %s and mode 0600", operatorEnvFile)
	}
}

func runManifestHelper(t *testing.T, script string, env []string, args ...string) (int, string, string) {
	t.Helper()
	helperAbs, err := filepath.Abs("release-manifest.sh")
	if err != nil {
		t.Fatalf("abs release-manifest.sh: %v", err)
	}
	cmd := exec.Command("bash", append([]string{"-c", "set -euo pipefail; source \"$1\"; shift; " + script, "--", helperAbs}, args...)...)
	cmd.Env = env
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	if err == nil {
		return 0, stdout.String(), stderr.String()
	}
	ee, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("exec release-manifest.sh: %v", err)
	}
	return ee.ExitCode(), stdout.String(), stderr.String()
}

func TestReleaseManifestHelper(t *testing.T) {
	t.Parallel()
	baseEnv := []string{"PATH=/usr/bin:/bin", "LC_ALL=en_US.UTF-8"}

	t.Run("filters sorts and formats SHA256SUMS", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		archives := map[string][]byte{
			"onshelf-a.tar.gz":                 []byte("lower-a"),
			"onshelf-B.tar.gz":                 []byte("upper-b"),
			"onshelf-v1.0-linux-amd64.tar.gz":  []byte("linux"),
			"onshelf-v1.0-darwin-amd64.tar.gz": []byte("darwin"),
		}
		for name, body := range archives {
			if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for _, ignored := range []string{"metadata.json", "other.tar.gz", "SHA256SUMS"} {
			if err := os.WriteFile(filepath.Join(dir, ignored), []byte("ignore"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Mkdir(filepath.Join(dir, "onshelf-dir.tar.gz"), 0o755); err != nil {
			t.Fatal(err)
		}

		sumsPath := filepath.Join(dir, "SHA256SUMS")
		code, _, stderr := runManifestHelper(t, `onshelf_write_sha256sums "$1" "$2"`, baseEnv, dir, sumsPath)
		if code != 0 {
			t.Fatalf("onshelf_write_sha256sums failed code=%d stderr=%s", code, stderr)
		}

		// LC_ALL=C puts uppercase 'B' before lowercase 'a'.
		wantOrder := []string{
			"onshelf-B.tar.gz",
			"onshelf-a.tar.gz",
			"onshelf-v1.0-darwin-amd64.tar.gz",
			"onshelf-v1.0-linux-amd64.tar.gz",
		}
		var wantSums strings.Builder
		for _, name := range wantOrder {
			wantSums.WriteString(sha256Hex(archives[name]) + "  " + name + "\n")
		}
		gotSums, err := os.ReadFile(sumsPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(gotSums) != wantSums.String() {
			t.Fatalf("SHA256SUMS mismatch:\ngot:\n%s\nwant:\n%s", gotSums, wantSums.String())
		}

		code, stdout, stderr := runManifestHelper(t, `onshelf_manifest_archives "$1"`, baseEnv, sumsPath)
		if code != 0 {
			t.Fatalf("onshelf_manifest_archives failed code=%d stderr=%s", code, stderr)
		}
		if got := stdout; got != strings.Join(wantOrder, "\n")+"\n" {
			t.Fatalf("manifest archives mismatch:\ngot:\n%s\nwant:\n%s", got, strings.Join(wantOrder, "\n")+"\n")
		}
	})

	t.Run("fails loudly when no archives exist", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "other.tar.gz"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		sumsPath := filepath.Join(dir, "SHA256SUMS")
		code, _, stderr := runManifestHelper(t, `onshelf_write_sha256sums "$1" "$2"`, baseEnv, dir, sumsPath)
		if code == 0 || !strings.Contains(stderr, "no onshelf-*.tar.gz") {
			t.Fatalf("expected failure for missing archives, got code=%d stderr=%s", code, stderr)
		}
		if _, err := os.Stat(sumsPath); !os.IsNotExist(err) {
			t.Fatalf("must not create SHA256SUMS when no archives exist")
		}
	})

	t.Run("falls back to shasum without sha256sum", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		binDir := filepath.Join(dir, "bin")
		if err := os.Mkdir(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		sha256sumPath, err := exec.LookPath("sha256sum")
		if err != nil {
			t.Skip("sha256sum not available to back shasum shim")
		}
		for _, tool := range []string{"awk", "basename", "bash", "sort", "mv", "rm"} {
			src, err := exec.LookPath(tool)
			if err != nil {
				t.Fatalf("lookup %s: %v", tool, err)
			}
			if err := os.Symlink(src, filepath.Join(binDir, tool)); err != nil {
				t.Fatal(err)
			}
		}
		shasumLog := filepath.Join(dir, "shasum.log")
		writeShim(t, filepath.Join(binDir, "shasum"), `
printf '%s\n' "$*" >> "`+shasumLog+`"
[ "$1" = "-a" ] && [ "$2" = "256" ]
shift 2
exec "`+sha256sumPath+`" "$@"`)

		sample := filepath.Join(dir, "onshelf-v1.0-darwin-arm64.tar.gz")
		if err := os.WriteFile(sample, []byte("payload"), 0o644); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runManifestHelper(t, `onshelf_sha256_file "$1"`, []string{"PATH=" + binDir}, sample)
		if code != 0 {
			t.Fatalf("onshelf_sha256_file failed code=%d stderr=%s", code, stderr)
		}
		if got := strings.TrimSpace(stdout); got != sha256Hex([]byte("payload")) {
			t.Fatalf("digest mismatch: got %q, want %q", got, sha256Hex([]byte("payload")))
		}
		logBytes, err := os.ReadFile(shasumLog)
		if err != nil || !strings.Contains(string(logBytes), "-a 256 ") {
			t.Fatalf("expected shasum -a 256 fallback, log=%q err=%v", logBytes, err)
		}
	})

	t.Run("rejects malformed manifest line", func(t *testing.T) {
		t.Parallel()
		manifest := filepath.Join(t.TempDir(), "SHA256SUMS")
		if err := os.WriteFile(manifest, []byte("not-a-valid-line\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runManifestHelper(t, `onshelf_manifest_archives "$1"`, baseEnv, manifest)
		if code == 0 || !strings.Contains(stderr, "invalid SHA256SUMS line") {
			t.Fatalf("expected invalid line error, got code=%d stderr=%s", code, stderr)
		}
	})
}

func runJSONGet(t *testing.T, env []string, input string, keys ...string) (int, string, string) {
	t.Helper()
	return runManifestHelper(t, `printf '%s' "$1" | onshelf_json_get "${@:2}"`, env, append([]string{input}, keys...)...)
}

func TestReleaseManifestJSONGet(t *testing.T) {
	t.Parallel()
	baseEnv := []string{"PATH=/usr/bin:/bin", "LC_ALL=en_US.UTF-8"}

	t.Run("prints nested value", func(t *testing.T) {
		t.Parallel()
		input := `{"onshelf-image":{"image_ref":"ghcr.io/x@sha256:abc"}}`
		code, stdout, stderr := runJSONGet(t, baseEnv, input, "onshelf-image", "image_ref")
		if code != 0 {
			t.Fatalf("onshelf_json_get failed code=%d stderr=%s", code, stderr)
		}
		if got := strings.TrimSpace(stdout); got != "ghcr.io/x@sha256:abc" {
			t.Fatalf("got %q, want nested image_ref", got)
		}
	})

	t.Run("fails loudly on missing, empty, or non-object fields", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name, input, want string
			keys              []string
		}{
			{"missing leaf", `{"a":{}}`, "missing JSON field a.b", []string{"a", "b"}},
			{"empty value", `{"a":""}`, "missing JSON field a", []string{"a"}},
			{"non-object traversal", `{"a":"str"}`, "missing JSON field a.b", []string{"a", "b"}},
		}
		for _, tc := range cases {
			code, _, stderr := runJSONGet(t, baseEnv, tc.input, tc.keys...)
			if code == 0 || !strings.Contains(stderr, tc.want) {
				t.Fatalf("%s: expected %q failure, got code=%d stderr=%s", tc.name, tc.want, code, stderr)
			}
		}
	})

	t.Run("honors custom PYTHON and defaults to python3", func(t *testing.T) {
		t.Parallel()
		realPython, err := exec.LookPath("python3")
		if err != nil {
			t.Skip("python3 not available")
		}
		dir := t.TempDir()
		logPath := filepath.Join(dir, "python.log")
		shimBody := `printf 'called\n' >> "` + logPath + `"
exec "` + realPython + `" "$@"`

		customShim := filepath.Join(dir, "custom-python")
		writeShim(t, customShim, shimBody)
		code, stdout, stderr := runJSONGet(t, append(baseEnv, "PYTHON="+customShim), `{"k":"v"}`, "k")
		if code != 0 || strings.TrimSpace(stdout) != "v" {
			t.Fatalf("custom PYTHON failed code=%d stdout=%q stderr=%s", code, stdout, stderr)
		}
		if logBytes, err := os.ReadFile(logPath); err != nil || !strings.Contains(string(logBytes), "called") {
			t.Fatalf("custom PYTHON shim was not invoked: log=%q err=%v", logBytes, err)
		}

		binDir := filepath.Join(dir, "bin")
		if err := os.Mkdir(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeShim(t, filepath.Join(binDir, "python3"), shimBody)
		if err := os.Remove(logPath); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr = runJSONGet(t, []string{"PATH=" + binDir + ":/usr/bin:/bin"}, `{"k":"v"}`, "k")
		if code != 0 || strings.TrimSpace(stdout) != "v" {
			t.Fatalf("default python3 failed code=%d stdout=%q stderr=%s", code, stdout, stderr)
		}
		if logBytes, err := os.ReadFile(logPath); err != nil || !strings.Contains(string(logBytes), "called") {
			t.Fatalf("default python3 shim was not invoked: log=%q err=%v", logBytes, err)
		}
	})
}
