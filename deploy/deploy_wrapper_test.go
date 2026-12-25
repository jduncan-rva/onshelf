package deploy_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	wrapperValidDigest = "apps.example.test:5000/onshelf/onshelf@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	wrapperDevDigest   = "apps.example.test:5000/onshelf/onshelf-dev@sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	wrapperReleaseSHA  = "aaa1111000000000000000000000000000000000"
	wrapperEnvSHA      = "bbb2222000000000000000000000000000000000"
	wrapperGitSHA      = "ccc3333000000000000000000000000000000000"
	wrapperDeployHost  = "deploy@host.example.test"
	wrapperRegistry    = "apps.example.test:5000"
	wrapperKeyContent  = "FAKE-DEPLOY-PRIVATE-KEY\n"
)

type wrapperFixture struct {
	t          *testing.T
	root       string
	deployDir  string
	scriptPath string
	shimBin    string
	tmpDir     string
	xdgDir     string
	keyPath    string
	knownHosts string
	sshArgs    string
	sshKeyMode string
	sshKeyCopy string
	gitLog     string
}

type wrapperResult struct {
	exitCode int
	output   string
}

type sshInvocation struct {
	called    bool
	opts      []string
	keyMode   string
	keyCopied string
	host      string
	remoteCmd string
}

type remoteEval struct {
	lockPath string
	env      map[string]string
	script   string
}

func newWrapperFixture(t *testing.T) *wrapperFixture {
	t.Helper()
	scriptPath, err := filepath.Abs("deploy.sh")
	if err != nil {
		t.Fatalf("abs deploy.sh: %v", err)
	}
	root := t.TempDir()
	deployDir := filepath.Join(root, "deploy")
	shimBin := filepath.Join(root, "bin")
	tmpDir := filepath.Join(root, "tmp")
	xdgDir := filepath.Join(root, "xdg")
	for _, d := range []string{deployDir, shimBin, tmpDir, xdgDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	for _, unit := range []string{"onshelf-dev.container"} {
		data, err := os.ReadFile(unit)
		if err != nil {
			t.Fatalf("read %s: %v", unit, err)
		}
		if err := os.WriteFile(filepath.Join(deployDir, unit), data, 0o644); err != nil {
			t.Fatalf("write fixture %s: %v", unit, err)
		}
	}
	if err := os.WriteFile(filepath.Join(deployDir, "known_hosts"), []byte("default.example.test ssh-ed25519 AAAA\n"), 0o644); err != nil {
		t.Fatalf("write default known_hosts: %v", err)
	}
	keyPath := filepath.Join(root, "deploy-key")
	if err := os.WriteFile(keyPath, []byte(wrapperKeyContent), 0o600); err != nil {
		t.Fatalf("write deploy key: %v", err)
	}
	knownHosts := filepath.Join(root, "pinned-known_hosts")
	if err := os.WriteFile(knownHosts, []byte("host.example.test ssh-ed25519 BBBB\n"), 0o644); err != nil {
		t.Fatalf("write pinned known_hosts: %v", err)
	}

	f := &wrapperFixture{
		t:          t,
		root:       root,
		deployDir:  deployDir,
		scriptPath: scriptPath,
		shimBin:    shimBin,
		tmpDir:     tmpDir,
		xdgDir:     xdgDir,
		keyPath:    keyPath,
		knownHosts: knownHosts,
		sshArgs:    filepath.Join(root, "ssh.args"),
		sshKeyMode: filepath.Join(root, "ssh.keymode"),
		sshKeyCopy: filepath.Join(root, "ssh.keycopy"),
		gitLog:     filepath.Join(root, "git.log"),
	}

	writeShim(t, filepath.Join(shimBin, "ssh"), `
printf '%s\0' "$@" > "`+f.sshArgs+`"
prev=""
for arg in "$@"; do
  if [ "$prev" = "-i" ] && [ -e "$arg" ]; then
    stat -c '%a' "$arg" > "`+f.sshKeyMode+`"
    cp "$arg" "`+f.sshKeyCopy+`"
  fi
  prev="$arg"
done
`)
	writeShim(t, filepath.Join(shimBin, "git"), `
printf '%s\n' "$*" >> "`+f.gitLog+`"
if [ "${1:-}" = "rev-parse" ] && [ "${2:-}" = "--verify" ] && [ "${3:-}" = "HEAD" ]; then
  printf '%s\n' "$TEST_GIT_HEAD_SHA"
  exit 0
fi
echo "unexpected git args: $*" >&2
exit 1
`)
	return f
}

func (f *wrapperFixture) run(args []string, overrides map[string]string) wrapperResult {
	f.t.Helper()
	for _, p := range []string{f.sshArgs, f.sshKeyMode, f.sshKeyCopy, f.gitLog} {
		_ = os.Remove(p)
	}
	envMap := map[string]string{
		"PATH":                         f.shimBin + ":/usr/bin:/bin",
		"HOME":                         f.root,
		"TMPDIR":                       f.tmpDir,
		"XDG_RUNTIME_DIR":              f.xdgDir,
		"TEST_GIT_HEAD_SHA":            wrapperGitSHA,
		"WEDGWOOD_DEPLOY_SSH_KEY_FILE": f.keyPath,
		"WEDGWOOD_DEPLOY_KNOWN_HOSTS":  f.knownHosts,
		"WEDGWOOD_DEPLOY_HOST":         wrapperDeployHost,
		"WEDGWOOD_REGISTRY":            wrapperRegistry,
		"ONSHELF_IMAGE_REF":            wrapperValidDigest,
		"WEDGWOOD_COMMIT_SHA":          wrapperEnvSHA,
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

	cmd := exec.Command("bash", append([]string{f.scriptPath}, args...)...)
	cmd.Dir = f.root
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return wrapperResult{exitCode: ee.ExitCode(), output: string(out)}
		}
		f.t.Fatalf("exec deploy.sh: %v", err)
	}
	return wrapperResult{output: string(out)}
}

func (f *wrapperFixture) readSSH() sshInvocation {
	f.t.Helper()
	raw, err := os.ReadFile(f.sshArgs)
	if os.IsNotExist(err) {
		return sshInvocation{}
	}
	if err != nil {
		f.t.Fatalf("read ssh args: %v", err)
	}
	parts := bytes.Split(bytes.TrimSuffix(raw, []byte{0}), []byte{0})
	args := make([]string, len(parts))
	for i, p := range parts {
		args[i] = string(p)
	}

	inv := sshInvocation{called: true}
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		if (args[i] == "-i" || args[i] == "-o") && i+1 < len(args) {
			if args[i] == "-o" {
				inv.opts = append(inv.opts, args[i+1])
			}
			i += 2
			continue
		}
		i++
	}
	if i < len(args) {
		inv.host = args[i]
		inv.remoteCmd = strings.Join(args[i+1:], " ")
	}
	if mode, err := os.ReadFile(f.sshKeyMode); err == nil {
		inv.keyMode = strings.TrimSpace(string(mode))
	}
	if copied, err := os.ReadFile(f.sshKeyCopy); err == nil {
		inv.keyCopied = string(copied)
	}
	return inv
}

func (f *wrapperFixture) assertFailure(res wrapperResult, wantSubstr string) {
	f.t.Helper()
	if res.exitCode == 0 {
		f.t.Fatalf("expected non-zero exit, got 0; output=%s", res.output)
	}
	if !strings.Contains(res.output, wantSubstr) {
		f.t.Fatalf("output %q missing %q", res.output, wantSubstr)
	}
	if f.readSSH().called {
		f.t.Fatalf("ssh must not be invoked on failure (code=%d output=%s)", res.exitCode, res.output)
	}
}

func (f *wrapperFixture) assertTempCleaned() {
	f.t.Helper()
	entries, err := os.ReadDir(f.tmpDir)
	if err != nil {
		f.t.Fatalf("read tmpDir: %v", err)
	}
	if len(entries) != 0 {
		f.t.Fatalf("expected temp dir cleaned up on exit, remaining entries: %d", len(entries))
	}
}

// evalRemoteCommand parses deploy.sh's remote command line with real bash,
// stubbing flock and bash (leaving real /usr/bin/env) to capture the exact
// quoted env values and rollout script without executing it.
func evalRemoteCommand(t *testing.T, xdgDir, remoteCmd string) remoteEval {
	t.Helper()
	evalDir := t.TempDir()
	shimBin := filepath.Join(evalDir, "bin")
	if err := os.MkdirAll(shimBin, 0o755); err != nil {
		t.Fatal(err)
	}
	lockFile := filepath.Join(evalDir, "lock.path")
	envFile := filepath.Join(evalDir, "env.nul")
	scriptFile := filepath.Join(evalDir, "script.sh")

	// Use /bin/sh for both shims so the bash shim cannot recurse into itself.
	flockShim := "#!/bin/sh\nset -eu\nprintf '%s' \"$1\" > \"" + lockFile + "\"\nshift\nexec \"$@\"\n"
	bashShim := "#!/bin/sh\nset -eu\n[ \"${1:-}\" = \"-c\" ] || { echo \"expected bash -c, got: $*\" >&2; exit 1; }\nprintf '%s' \"$2\" > \"" + scriptFile + "\"\nexec /usr/bin/env -0 > \"" + envFile + "\"\n"
	for name, body := range map[string]string{"flock": flockShim, "bash": bashShim} {
		if err := os.WriteFile(filepath.Join(shimBin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cmd := exec.Command("/usr/bin/bash", "-c", remoteCmd)
	cmd.Env = []string{"PATH=" + shimBin + ":/usr/bin:/bin", "XDG_RUNTIME_DIR=" + xdgDir}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("evaluate remote command failed: %v\ncmd: %s\nout: %s", err, remoteCmd, out)
	}

	lockBytes, err := os.ReadFile(lockFile)
	if err != nil {
		t.Fatalf("read lock file: %v", err)
	}
	scriptBytes, err := os.ReadFile(scriptFile)
	if err != nil {
		t.Fatalf("read script file: %v", err)
	}
	envBytes, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("read env file: %v", err)
	}
	env := map[string]string{}
	for _, entry := range bytes.Split(envBytes, []byte{0}) {
		if k, v, ok := strings.Cut(string(entry), "="); ok {
			env[k] = v
		}
	}
	return remoteEval{lockPath: string(lockBytes), env: env, script: string(scriptBytes)}
}

func rewriteQuadletImage(raw, newImage string) string {
	lines := strings.Split(raw, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "Image=") {
			lines[i] = "Image=" + newImage
		}
	}
	return strings.Join(lines, "\n")
}

func releaseOutputsJSON(t *testing.T, fields map[string]string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"onshelf-image": fields})
	if err != nil {
		t.Fatalf("marshal release outputs: %v", err)
	}
	return string(b)
}

func TestDeployTargetValidation(t *testing.T) {
	t.Parallel()
	f := newWrapperFixture(t)

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"missing target", nil, "Usage:"},
		{"unknown target", []string{"staging"}, "Unknown deploy target staging"},
		{"uppercase target", []string{"PROD"}, "Unknown deploy target PROD"},
		{"retired prod target", []string{"prod"}, "Unknown deploy target prod"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := f.run(tc.args, nil)
			if res.exitCode != 2 {
				t.Fatalf("got exit code %d, want 2; output=%s", res.exitCode, res.output)
			}
			f.assertFailure(res, tc.want)
		})
	}
}

func TestDeployImageRefGuards(t *testing.T) {
	t.Parallel()
	f := newWrapperFixture(t)

	shortDigest := "apps.example.test:5000/onshelf/onshelf@sha256:" + strings.Repeat("a", 63)
	longDigest := "apps.example.test:5000/onshelf/onshelf@sha256:" + strings.Repeat("a", 65)
	upperDigest := "apps.example.test:5000/onshelf/onshelf@sha256:" + strings.Repeat("A", 64)
	tagRef := "apps.example.test:5000/onshelf/onshelf:latest"

	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"missing image ref and release outputs", map[string]string{"ONSHELF_IMAGE_REF": ""}, "WEDGWOOD_RELEASE_OUTPUTS (or ONSHELF_IMAGE_REF) is required"},
		{"release outputs empty object", map[string]string{"ONSHELF_IMAGE_REF": "", "WEDGWOOD_RELEASE_OUTPUTS": "{}"}, "Missing onshelf-image.image_ref"},
		{"release outputs missing image_ref", map[string]string{"ONSHELF_IMAGE_REF": "", "WEDGWOOD_RELEASE_OUTPUTS": releaseOutputsJSON(t, map[string]string{"source_commit_sha": wrapperReleaseSHA})}, "Missing onshelf-image.image_ref"},
		{"env mutable tag", map[string]string{"ONSHELF_IMAGE_REF": tagRef}, "must be pinned by @sha256 digest"},
		{"env short digest", map[string]string{"ONSHELF_IMAGE_REF": shortDigest}, "must be pinned by @sha256 digest"},
		{"env long digest", map[string]string{"ONSHELF_IMAGE_REF": longDigest}, "must be pinned by @sha256 digest"},
		{"env uppercase digest", map[string]string{"ONSHELF_IMAGE_REF": upperDigest}, "must be pinned by @sha256 digest"},
		{"env trailing tag after digest", map[string]string{"ONSHELF_IMAGE_REF": wrapperValidDigest + ":latest"}, "must be pinned by @sha256 digest"},
		{"invalid env does not fall back to release outputs", map[string]string{"ONSHELF_IMAGE_REF": tagRef, "WEDGWOOD_RELEASE_OUTPUTS": releaseOutputsJSON(t, map[string]string{"image_ref": wrapperValidDigest})}, "must be pinned by @sha256 digest"},
		{"release outputs mutable tag", map[string]string{"ONSHELF_IMAGE_REF": "", "WEDGWOOD_RELEASE_OUTPUTS": releaseOutputsJSON(t, map[string]string{"image_ref": tagRef})}, "must be pinned by @sha256 digest"},
		{"release outputs short digest", map[string]string{"ONSHELF_IMAGE_REF": "", "WEDGWOOD_RELEASE_OUTPUTS": releaseOutputsJSON(t, map[string]string{"image_ref": shortDigest})}, "must be pinned by @sha256 digest"},
		{"release outputs uppercase digest", map[string]string{"ONSHELF_IMAGE_REF": "", "WEDGWOOD_RELEASE_OUTPUTS": releaseOutputsJSON(t, map[string]string{"image_ref": upperDigest})}, "must be pinned by @sha256 digest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.assertFailure(f.run([]string{"dev"}, tc.env), tc.want)
		})
	}
}

func TestDeploySSHPrerequisiteGuards(t *testing.T) {
	t.Parallel()
	f := newWrapperFixture(t)

	type guardCase struct {
		name string
		env  map[string]string
		want string
	}
	cases := []guardCase{
		{"missing deploy key", map[string]string{"WEDGWOOD_DEPLOY_SSH_KEY_FILE": filepath.Join(f.root, "no-key")}, "Deploy SSH private key not readable"},
		{"missing known_hosts", map[string]string{"WEDGWOOD_DEPLOY_KNOWN_HOSTS": filepath.Join(f.root, "no-kh")}, "Pinned SSH known_hosts file not readable"},
	}
	if os.Geteuid() != 0 {
		noReadKey := filepath.Join(f.root, "chmod000-key")
		noReadKH := filepath.Join(f.root, "chmod000-kh")
		for _, p := range []string{noReadKey, noReadKH} {
			if err := os.WriteFile(p, []byte("x"), 0o000); err != nil {
				t.Fatal(err)
			}
		}
		cases = append(cases,
			guardCase{"chmod 000 deploy key", map[string]string{"WEDGWOOD_DEPLOY_SSH_KEY_FILE": noReadKey}, "Deploy SSH private key not readable"},
			guardCase{"chmod 000 known_hosts", map[string]string{"WEDGWOOD_DEPLOY_KNOWN_HOSTS": noReadKH}, "Pinned SSH known_hosts file not readable"},
		)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f.assertFailure(f.run([]string{"dev"}, tc.env), tc.want)
			f.assertTempCleaned()
		})
	}
}

func TestDeployQuadletValidationGuards(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		missing bool
		content string
		want    string
	}{
		{"zero Image lines", false, "[Unit]\nDescription=No Image\n[Container]\nContainerName=onshelf\n", "Quadlet must contain exactly one Image= line"},
		{"two Image lines", false, "[Container]\nImage=example.test/a:1\nImage=example.test/b:2\n", "Quadlet must contain exactly one Image= line, found 2"},
		{"missing Quadlet file", true, "", "Quadlet unit not readable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newWrapperFixture(t)
			quadletPath := filepath.Join(f.deployDir, "onshelf-dev.container")
			if tc.missing {
				if err := os.Remove(quadletPath); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(quadletPath, []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			f.assertFailure(f.run([]string{"dev"}, nil), tc.want)
			f.assertTempCleaned()
		})
	}
}

func TestDeployHappyPathSSHPinningAndQuoting(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		target        string
		quadletFile   string
		env           map[string]string
		wantKnownHost string
		wantImageRef  string
		wantRepo      string
		wantContainer string
		wantService   string
		wantDataDir   string
		wantPort      string
		wantTarget    string
		wantCommit    string
		wantRegistry  string
	}{
		{
			name: "dev via ONSHELF_IMAGE_REF", target: "dev", quadletFile: "onshelf-dev.container",
			wantImageRef: wrapperValidDigest, wantRepo: "onshelf/onshelf-dev", wantContainer: "onshelf-dev",
			wantService: "onshelf-dev.service", wantDataDir: "/home/jduncan/onshelf-dev-data", wantPort: "8090",
			wantTarget: "/etc/containers/systemd/onshelf-dev.container", wantCommit: wrapperEnvSHA, wantRegistry: wrapperRegistry,
		},
		{
			name: "dev via release outputs with default known_hosts", target: "dev", quadletFile: "onshelf-dev.container",
			env: map[string]string{
				"ONSHELF_IMAGE_REF": "", "WEDGWOOD_DEPLOY_KNOWN_HOSTS": "",
				"WEDGWOOD_RELEASE_OUTPUTS": releaseOutputsJSON(t, map[string]string{"image_ref": wrapperDevDigest, "source_commit_sha": wrapperReleaseSHA}),
			},
			wantKnownHost: "deploy/known_hosts", wantImageRef: wrapperDevDigest, wantRepo: "onshelf/onshelf-dev",
			wantContainer: "onshelf-dev", wantService: "onshelf-dev.service", wantDataDir: "/home/jduncan/onshelf-dev-data",
			wantPort: "8090", wantTarget: "/etc/containers/systemd/onshelf-dev.container", wantCommit: wrapperReleaseSHA, wantRegistry: wrapperRegistry,
		},
		{
			name: "shell metacharacters quoted faithfully", target: "dev", quadletFile: "onshelf-dev.container",
			env: map[string]string{
				"WEDGWOOD_REGISTRY":    "reg.example.test:5000/a'b $HOME",
				"ONSHELF_QUADLET_PATH": "/tmp/dir with 'quote'/$HOME;echo PWNED/onshelf-dev.container",
				"WEDGWOOD_COMMIT_SHA":  "abc'123 $HOME;uname",
			},
			wantImageRef: wrapperValidDigest, wantRepo: "onshelf/onshelf-dev", wantContainer: "onshelf-dev",
			wantService: "onshelf-dev.service", wantDataDir: "/home/jduncan/onshelf-dev-data", wantPort: "8090",
			wantTarget: "/tmp/dir with 'quote'/$HOME;echo PWNED/onshelf-dev.container", wantCommit: "abc'123 $HOME;uname",
			wantRegistry: "reg.example.test:5000/a'b $HOME",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newWrapperFixture(t)
			wantKH := tc.wantKnownHost
			if wantKH == "" {
				wantKH = f.knownHosts
			}
			res := f.run([]string{tc.target}, tc.env)
			if res.exitCode != 0 {
				t.Fatalf("deploy.sh %s failed code=%d output=%s", tc.target, res.exitCode, res.output)
			}
			inv := f.readSSH()
			wantOpts := []string{"UserKnownHostsFile=" + wantKH, "StrictHostKeyChecking=yes", "BatchMode=yes"}
			if !inv.called || !reflect.DeepEqual(inv.opts, wantOpts) || inv.host != wrapperDeployHost {
				t.Fatalf("unexpected ssh invocation: called=%v opts=%v (want %v) host=%q", inv.called, inv.opts, wantOpts, inv.host)
			}
			if inv.keyMode != "600" || inv.keyCopied != wrapperKeyContent {
				t.Fatalf("temp deploy key mode=%q (want 600) content match=%v", inv.keyMode, inv.keyCopied == wrapperKeyContent)
			}
			f.assertTempCleaned()

			eval := evalRemoteCommand(t, f.xdgDir, inv.remoteCmd)
			if eval.lockPath != f.xdgDir+"/onshelf-podman.lock" {
				t.Fatalf("flock path = %q, want %q", eval.lockPath, f.xdgDir+"/onshelf-podman.lock")
			}
			if !strings.Contains(eval.script, "wait_for_health") || !strings.Contains(eval.script, "rollback") {
				t.Fatal("remote script missing expected rollout body")
			}
			wantEnv := map[string]string{
				"REG": tc.wantRegistry, "IMAGE_REPO": tc.wantRepo, "IMAGE_REF": tc.wantImageRef,
				"CONTAINER_NAME": tc.wantContainer, "SERVICE_NAME": tc.wantService, "DATA_DIR": tc.wantDataDir,
				"SERVICE_PORT": tc.wantPort, "EXPECTED_COMMIT": tc.wantCommit, "SHORT_SHA": tc.wantCommit[:7],
				"QUADLET_TARGET": tc.wantTarget,
			}
			for k, want := range wantEnv {
				if got := eval.env[k]; got != want {
					t.Errorf("remote env %s = %q, want %q", k, got, want)
				}
			}
			decoded, err := base64.StdEncoding.DecodeString(eval.env["QUADLET_B64"])
			if err != nil {
				t.Fatalf("decode QUADLET_B64: %v", err)
			}
			origQuadlet, err := os.ReadFile(filepath.Join(f.deployDir, tc.quadletFile))
			if err != nil {
				t.Fatalf("read fixture quadlet: %v", err)
			}
			wantQuadlet := rewriteQuadletImage(string(origQuadlet), tc.wantRegistry+"/"+tc.wantRepo+":latest")
			if string(decoded) != wantQuadlet {
				t.Fatalf("decoded QUADLET_B64 mismatch:\ngot:\n%s\nwant:\n%s", decoded, wantQuadlet)
			}
		})
	}
}

func TestDeployExpectedCommitPrecedence(t *testing.T) {
	t.Parallel()
	f := newWrapperFixture(t)

	for _, tc := range []struct {
		name       string
		env        map[string]string
		wantCommit string
		wantGit    bool
	}{
		{"release source_commit_sha beats env and git", map[string]string{"WEDGWOOD_RELEASE_OUTPUTS": releaseOutputsJSON(t, map[string]string{"image_ref": wrapperValidDigest, "source_commit_sha": wrapperReleaseSHA}), "WEDGWOOD_COMMIT_SHA": wrapperEnvSHA}, wrapperReleaseSHA, false},
		{"WEDGWOOD_COMMIT_SHA beats git", map[string]string{"WEDGWOOD_RELEASE_OUTPUTS": releaseOutputsJSON(t, map[string]string{"image_ref": wrapperValidDigest}), "WEDGWOOD_COMMIT_SHA": wrapperEnvSHA}, wrapperEnvSHA, false},
		{"git HEAD fallback", map[string]string{"WEDGWOOD_RELEASE_OUTPUTS": releaseOutputsJSON(t, map[string]string{"image_ref": wrapperValidDigest}), "WEDGWOOD_COMMIT_SHA": ""}, wrapperGitSHA, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := f.run([]string{"dev"}, tc.env)
			if res.exitCode != 0 {
				t.Fatalf("deploy.sh failed code=%d output=%s", res.exitCode, res.output)
			}
			inv := f.readSSH()
			if !inv.called {
				t.Fatal("expected ssh call")
			}
			eval := evalRemoteCommand(t, f.xdgDir, inv.remoteCmd)
			if eval.env["EXPECTED_COMMIT"] != tc.wantCommit || eval.env["SHORT_SHA"] != tc.wantCommit[:7] {
				t.Fatalf("commit env = (%q, %q), want (%q, %q)", eval.env["EXPECTED_COMMIT"], eval.env["SHORT_SHA"], tc.wantCommit, tc.wantCommit[:7])
			}
			gitBytes, err := os.ReadFile(f.gitLog)
			gitCalled := err == nil && len(bytes.TrimSpace(gitBytes)) > 0
			if gitCalled != tc.wantGit {
				t.Fatalf("git called = %v (log=%q), want %v", gitCalled, gitBytes, tc.wantGit)
			}
		})
	}

	t.Run("malformed release outputs JSON fails closed", func(t *testing.T) {
		f.assertFailure(f.run([]string{"dev"}, map[string]string{"WEDGWOOD_RELEASE_OUTPUTS": "{not-json"}), "parse error")
	})
}
