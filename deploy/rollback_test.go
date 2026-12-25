package deploy_test

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	testRegistry       = "registry.example.test:5000"
	testImageRepo      = "onshelf/onshelf-dev"
	testLatestImage    = testRegistry + "/" + testImageRepo + ":latest"
	testImageRef       = testRegistry + "/" + testImageRepo + "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testContainerName  = "onshelf-dev"
	testServiceName    = "onshelf-dev.service"
	testDataDir        = "/home/jduncan/onshelf-dev-data"
	testServicePort    = "8090"
	testShortSHA       = "abc1234"
	testExpectedCommit = "abc1234000000000000000000000000000000000"
	testPrevCommit     = "1111111000000000000000000000000000000000"
	testPrevRunningImg = "sha256:prev-running-image"
	testPrevLatestImg  = "sha256:prev-latest-image"
	testPinnedQuadImg  = testRegistry + "/onshelf/onshelf-dev:pinned99"
)

type rolloutFixture struct {
	t               *testing.T
	root            string
	shimBin         string
	stateDir        string
	homeDir         string
	tmpDir          string
	quadletPath     string
	operatorEnvPath string
	script          string

	// Initial state
	prevImg        string
	prevLatestImg  string
	hasQuadlet     bool
	prevQuadlet    string
	newQuadlet     string
	expectedCommit string

	// Health responses by systemctl restart count:
	// 0 = pre-rollout probe, 1 = rollout wait_for_health, 2+ = rollback wait_for_health.
	preHealthJSON      string
	rolloutHealthJSON  string
	rollbackHealthSeq  []string // cycled? last entry repeats once exhausted
	failRolloutOnStep  string   // tag, quadlet_write, daemon_reload, restart
	failRollbackOnStep string   // quadlet_write, quadlet_rm, daemon_reload, tag, restart
}

type rolloutResult struct {
	exitCode       int
	stdout         string
	stderr         string
	duration       time.Duration
	ops            []string
	healthTimeouts []int
	latestImage    string
	quadletExists  bool
	quadletBody    string
}

func extractRemoteRolloutScript(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("deploy.sh")
	if err != nil {
		t.Fatalf("read deploy.sh: %v", err)
	}
	const startMarker = `  run_ssh_script "$(cat <<'REMOTE_ROLLOUT'`
	const endMarker = "REMOTE_ROLLOUT"

	lines := strings.Split(string(raw), "\n")
	startIdx := -1
	endIdx := -1
	for i, line := range lines {
		if line == startMarker {
			if startIdx != -1 {
				t.Fatalf("deploy.sh contains duplicate REMOTE_ROLLOUT start marker at line %d", i+1)
			}
			startIdx = i
		} else if startIdx != -1 && line == endMarker {
			endIdx = i
			break
		}
	}
	if startIdx == -1 {
		t.Fatalf("deploy.sh missing REMOTE_ROLLOUT start marker %q", startMarker)
	}
	if endIdx == -1 {
		t.Fatalf("deploy.sh missing REMOTE_ROLLOUT end marker %q", endMarker)
	}
	body := strings.Join(lines[startIdx+1:endIdx], "\n")
	if strings.TrimSpace(body) == "" {
		t.Fatal("extracted REMOTE_ROLLOUT heredoc is empty")
	}
	return body
}

func newRolloutFixture(t *testing.T) *rolloutFixture {
	t.Helper()
	root := t.TempDir()
	f := &rolloutFixture{
		t:               t,
		root:            root,
		shimBin:         filepath.Join(root, "bin"),
		stateDir:        filepath.Join(root, "state"),
		homeDir:         filepath.Join(root, "home"),
		tmpDir:          filepath.Join(root, "tmp"),
		quadletPath:     filepath.Join(root, "etc", "onshelf-dev.container"),
		operatorEnvPath: filepath.Join(root, "etc", "onshelf", "onshelf-dev.env"),
		script:          extractRemoteRolloutScript(t),
		prevImg:         testPrevRunningImg,
		prevLatestImg:   testPrevLatestImg,
		hasQuadlet:      true,
		prevQuadlet:     "[Container]\nImage=" + testLatestImage + "\n# prev\n",
		newQuadlet:      "[Container]\nImage=" + testLatestImage + "\n# new\n",
		expectedCommit:  testExpectedCommit,
		preHealthJSON:   fmt.Sprintf(`{"status":"ok","version":{"commit":"%s"}}`, testPrevCommit),
		rolloutHealthJSON: fmt.Sprintf(
			`{"status":"ok","version":{"commit":"%s"}}`, testExpectedCommit,
		),
		rollbackHealthSeq: []string{
			fmt.Sprintf(`{"status":"ok","version":{"commit":"%s"}}`, testPrevCommit),
		},
	}
	for _, dir := range []string{f.shimBin, f.stateDir, f.homeDir, f.tmpDir, filepath.Dir(f.quadletPath)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	f.installShims()
	return f
}

func (f *rolloutFixture) writeExec(name, content string) {
	f.t.Helper()
	p := filepath.Join(f.shimBin, name)
	if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
		f.t.Fatalf("write shim %s: %v", name, err)
	}
}

func (f *rolloutFixture) installShims() {
	f.t.Helper()

	f.writeExec("sudo", `#!/usr/bin/env bash
set -euo pipefail
log() { printf '%s\n' "$*" >> "$STATE_DIR/ops.log"; }
count_inc() {
  local file="$STATE_DIR/$1" n=0
  if [ -f "$file" ]; then n="$(cat "$file")"; fi
  n=$((n + 1))
  printf '%d' "$n" > "$file"
  printf '%d' "$n"
}

cmd="${1:-}"
shift || true
case "$cmd" in
  mkdir)
    if [ "$#" -ne 2 ] || [ "$1" != "-p" ] || [ "$2" != "/home/jduncan/onshelf-dev-data" ]; then
      echo "sudo shim: disallowed mkdir args: $*" >&2
      exit 99
    fi
    log "sudo mkdir -p $2"
    ;;
  podman)
    log "sudo podman $*"
    exec "$SHIM_BIN/podman" "$@"
    ;;
  systemctl)
    log "sudo systemctl $*"
    exec "$SHIM_BIN/systemctl" "$@"
    ;;
  journalctl)
    log "sudo journalctl $*"
    exec "$SHIM_BIN/journalctl" "$@"
    ;;
  test)
    if [ "$#" -ne 2 ] || { [ "$1" != "-f" ] && [ "$1" != "-e" ]; } || [ "$2" != "$QUADLET_TARGET" ]; then
      echo "sudo shim: disallowed test args: $*" >&2
      exit 99
    fi
    test "$1" "$2"
    ;;
  cat)
    if [ "$#" -ne 1 ] || [ "$1" != "$QUADLET_TARGET" ]; then
      echo "sudo shim: disallowed cat args: $*" >&2
      exit 99
    fi
    log "sudo cat $1"
    cat "$1"
    ;;
  tee)
    if [ "$#" -ne 1 ] || [ "$1" != "$QUADLET_TARGET" ]; then
      echo "sudo shim: disallowed tee args: $*" >&2
      exit 99
    fi
    n="$(count_inc tee_calls)"
    log "sudo tee $1 (call=$n)"
    if [ "$n" -eq 1 ] && [ "${FAIL_ROLLOUT_STEP:-}" = "quadlet_write" ]; then
      echo "simulated tee failure on rollout" >&2
      exit 1
    fi
    if [ "$n" -eq 2 ] && [ "${FAIL_ROLLBACK_STEP:-}" = "quadlet_write" ]; then
      echo "simulated tee failure on rollback" >&2
      exit 1
    fi
    cat > "$1"
    ;;
  rm)
    if [ "$#" -ne 2 ] || [ "$1" != "-f" ] || [ "$2" != "$QUADLET_TARGET" ]; then
      echo "sudo shim: disallowed rm args: $*" >&2
      exit 99
    fi
    n="$(count_inc rm_calls)"
    log "sudo rm -f $2 (call=$n)"
    if [ "${FAIL_ROLLBACK_STEP:-}" = "quadlet_rm" ]; then
      echo "simulated rm failure on rollback" >&2
      exit 1
    fi
    rm -f "$2"
    ;;
  *)
    echo "sudo shim: disallowed command: $cmd $*" >&2
    exit 99
    ;;
esac
`)

	f.writeExec("podman", `#!/usr/bin/env bash
set -euo pipefail
count_inc() {
  local file="$STATE_DIR/$1" n=0
  if [ -f "$file" ]; then n="$(cat "$file")"; fi
  n=$((n + 1))
  printf '%d' "$n" > "$file"
  printf '%d' "$n"
}

sub="${1:-}"
shift || true
case "$sub" in
  pull)
    exit 0
    ;;
  inspect)
    if [ "$#" -eq 3 ] && [ "$1" = "--format" ] && [ "$3" = "onshelf-dev" ]; then
      if [ -s "$STATE_DIR/prev_img" ]; then
        cat "$STATE_DIR/prev_img"
        exit 0
      fi
      exit 1
    fi
    echo "podman shim: unexpected inspect args: $*" >&2
    exit 99
    ;;
  image)
    if [ "$#" -eq 4 ] && [ "$1" = "inspect" ] && [ "$2" = "--format" ] && [ "$4" = "$REG/onshelf/onshelf-dev:latest" ]; then
      if [ -s "$STATE_DIR/latest_img" ]; then
        cat "$STATE_DIR/latest_img"
        exit 0
      fi
      exit 1
    fi
    echo "podman shim: unexpected image args: $*" >&2
    exit 99
    ;;
  tag)
    if [ "$#" -ne 2 ]; then
      echo "podman shim: unexpected tag args: $*" >&2
      exit 99
    fi
    n="$(count_inc tag_calls)"
    if [ "$n" -eq 1 ] && [ "${FAIL_ROLLOUT_STEP:-}" = "tag" ]; then
      echo "simulated podman tag failure on rollout" >&2
      exit 1
    fi
    if [ "$n" -eq 2 ] && [ "${FAIL_ROLLBACK_STEP:-}" = "tag" ]; then
      echo "simulated podman tag failure on rollback" >&2
      exit 1
    fi
    if [ "$2" = "$REG/onshelf/onshelf-dev:latest" ]; then
      printf '%s' "$1" > "$STATE_DIR/latest_img"
    fi
    ;;
  logs)
    exit 0
    ;;
  *)
    echo "podman shim: unexpected subcommand: $sub $*" >&2
    exit 99
    ;;
esac
`)

	f.writeExec("systemctl", `#!/usr/bin/env bash
set -euo pipefail
count_inc() {
  local file="$STATE_DIR/$1" n=0
  if [ -f "$file" ]; then n="$(cat "$file")"; fi
  n=$((n + 1))
  printf '%d' "$n" > "$file"
  printf '%d' "$n"
}

sub="${1:-}"
shift || true
case "$sub" in
  daemon-reload)
    n="$(count_inc daemon_reload_calls)"
    if [ "$n" -eq 1 ] && [ "${FAIL_ROLLOUT_STEP:-}" = "daemon_reload" ]; then
      echo "simulated daemon-reload failure on rollout" >&2
      exit 1
    fi
    if [ "$n" -eq 2 ] && [ "${FAIL_ROLLBACK_STEP:-}" = "daemon_reload" ]; then
      echo "simulated daemon-reload failure on rollback" >&2
      exit 1
    fi
    ;;
  restart)
    if [ "$#" -ne 1 ] || [ "$1" != "onshelf-dev.service" ]; then
      echo "systemctl shim: unexpected restart args: $*" >&2
      exit 99
    fi
    n="$(count_inc restart_calls)"
    if [ "$n" -eq 1 ] && [ "${FAIL_ROLLOUT_STEP:-}" = "restart" ]; then
      echo "simulated restart failure on rollout" >&2
      exit 1
    fi
    if [ "$n" -eq 2 ] && [ "${FAIL_ROLLBACK_STEP:-}" = "restart" ]; then
      echo "simulated restart failure on rollback" >&2
      exit 1
    fi
    ;;
  *)
    echo "systemctl shim: unexpected subcommand: $sub $*" >&2
    exit 99
    ;;
esac
`)

	f.writeExec("journalctl", `#!/usr/bin/env bash
exit 0
`)

	f.writeExec("curl", `#!/usr/bin/env bash
set -euo pipefail
timeout=""
url=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -m)
      timeout="${2:-}"
      shift 2
      ;;
    -fsS)
      shift
      ;;
    *)
      url="$1"
      shift
      ;;
  esac
done

restarts=0
if [ -f "$STATE_DIR/restart_calls" ]; then
  restarts="$(cat "$STATE_DIR/restart_calls")"
fi

printf 'curl phase=%d timeout=%s url=%s\n' "$restarts" "$timeout" "$url" >> "$STATE_DIR/ops.log"
printf '%s\n' "$timeout" >> "$STATE_DIR/health_timeouts.log"

if [ "$restarts" -eq 0 ]; then
  if [ -s "$STATE_DIR/pre_health.json" ]; then
    cat "$STATE_DIR/pre_health.json"
    exit 0
  fi
  exit 22
elif [ "$restarts" -eq 1 ]; then
  if [ -s "$STATE_DIR/rollout_health.json" ]; then
    cat "$STATE_DIR/rollout_health.json"
    exit 0
  fi
  exit 22
else
  idx=0
  if [ -f "$STATE_DIR/rollback_health_idx" ]; then
    idx="$(cat "$STATE_DIR/rollback_health_idx")"
  fi
  printf '%d' "$((idx + 1))" > "$STATE_DIR/rollback_health_idx"
  resp_file="$STATE_DIR/rollback_health_${idx}.json"
  if [ ! -f "$resp_file" ]; then
    resp_file="$STATE_DIR/rollback_health_last.json"
  fi
  if [ -s "$resp_file" ]; then
    cat "$resp_file"
    exit 0
  fi
  exit 22
fi
`)
}

func (f *rolloutFixture) run() rolloutResult {
	f.t.Helper()

	writeState := func(name, content string) {
		if err := os.WriteFile(filepath.Join(f.stateDir, name), []byte(content), 0o644); err != nil {
			f.t.Fatalf("write state %s: %v", name, err)
		}
	}
	if f.prevImg != "" {
		writeState("prev_img", f.prevImg)
	}
	if f.prevLatestImg != "" {
		writeState("latest_img", f.prevLatestImg)
	}
	if f.hasQuadlet {
		if err := os.WriteFile(f.quadletPath, []byte(f.prevQuadlet), 0o644); err != nil {
			f.t.Fatalf("write initial quadlet: %v", err)
		}
	}
	writeState("pre_health.json", f.preHealthJSON)
	writeState("rollout_health.json", f.rolloutHealthJSON)
	for i, body := range f.rollbackHealthSeq {
		writeState(fmt.Sprintf("rollback_health_%d.json", i), body)
	}
	if len(f.rollbackHealthSeq) > 0 {
		writeState("rollback_health_last.json", f.rollbackHealthSeq[len(f.rollbackHealthSeq)-1])
	}

	bashPath, err := exec.LookPath("bash")
	if err != nil {
		f.t.Fatalf("find bash: %v", err)
	}

	var stdout, stderr bytes.Buffer
	cmd := exec.Command(bashPath, "-c", f.script)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.Env = []string{
		"PATH=" + f.shimBin + ":/usr/bin:/bin",
		"HOME=" + f.homeDir,
		"TMPDIR=" + f.tmpDir,
		"SHIM_BIN=" + f.shimBin,
		"STATE_DIR=" + f.stateDir,
		"REG=" + testRegistry,
		"IMAGE_REPO=" + testImageRepo,
		"IMAGE_REF=" + testImageRef,
		"CONTAINER_NAME=" + testContainerName,
		"SERVICE_NAME=" + testServiceName,
		"DATA_DIR=" + testDataDir,
		"SERVICE_PORT=" + testServicePort,
		"SHORT_SHA=" + testShortSHA,
		"EXPECTED_COMMIT=" + f.expectedCommit,
		"QUADLET_B64=" + base64.StdEncoding.EncodeToString([]byte(f.newQuadlet)),
		"QUADLET_TARGET=" + f.quadletPath,
		"FAIL_ROLLOUT_STEP=" + f.failRolloutOnStep,
		"FAIL_ROLLBACK_STEP=" + f.failRollbackOnStep,
	}

	start := time.Now()
	runErr := cmd.Run()
	elapsed := time.Since(start)

	exitCode := 0
	if runErr != nil {
		ee, ok := runErr.(*exec.ExitError)
		if !ok {
			f.t.Fatalf("run REMOTE_ROLLOUT: %v", runErr)
		}
		exitCode = ee.ExitCode()
	}

	var ops []string
	if raw, err := os.ReadFile(filepath.Join(f.stateDir, "ops.log")); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			if line != "" {
				ops = append(ops, line)
			}
		}
	}

	var timeouts []int
	if raw, err := os.ReadFile(filepath.Join(f.stateDir, "health_timeouts.log")); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			if line == "" {
				continue
			}
			v, convErr := strconv.Atoi(line)
			if convErr != nil {
				f.t.Fatalf("invalid curl timeout %q: %v", line, convErr)
			}
			timeouts = append(timeouts, v)
		}
	}

	latestBytes, _ := os.ReadFile(filepath.Join(f.stateDir, "latest_img"))
	quadletBytes, qErr := os.ReadFile(f.quadletPath)
	return rolloutResult{
		exitCode:       exitCode,
		stdout:         stdout.String(),
		stderr:         stderr.String(),
		duration:       elapsed,
		ops:            ops,
		healthTimeouts: timeouts,
		latestImage:    string(latestBytes),
		quadletExists:  qErr == nil,
		quadletBody:    string(quadletBytes),
	}
}

func countOpsContaining(ops []string, substr string) int {
	n := 0
	for _, op := range ops {
		if strings.Contains(op, substr) {
			n++
		}
	}
	return n
}

func TestRemoteRolloutSuccess(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	res := f.run()

	if res.exitCode != 0 {
		t.Fatalf("expected exit 0, got %d\nstdout: %s\nstderr: %s", res.exitCode, res.stdout, res.stderr)
	}
	if !strings.Contains(res.stdout, "OnShelf ("+testContainerName+") healthy at "+testExpectedCommit) {
		t.Fatalf("expected healthy stdout, got %q", res.stdout)
	}
	if res.latestImage != testImageRef {
		t.Fatalf("expected :latest at digest ref %q, got %q", testImageRef, res.latestImage)
	}
	if !res.quadletExists || res.quadletBody != f.newQuadlet {
		t.Fatalf("expected new quadlet written, exists=%v body=%q", res.quadletExists, res.quadletBody)
	}
	if got := countOpsContaining(res.ops, "sudo systemctl daemon-reload"); got != 1 {
		t.Fatalf("expected 1 daemon-reload, got %d\nops: %v", got, res.ops)
	}
	if got := countOpsContaining(res.ops, "sudo systemctl restart onshelf-dev.service"); got != 1 {
		t.Fatalf("expected 1 restart, got %d\nops: %v", got, res.ops)
	}
	if strings.Contains(res.stderr, "rolling back") {
		t.Fatalf("unexpected rollback stderr: %s", res.stderr)
	}
}

func TestRemoteRolloutFailurePoints(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name              string
		failStep          string
		wantReason        string
		wantTagCalls      int
		wantReloadCalls   int
		wantRestartCalls  int
		wantRollbackProbe int
	}{
		{
			name:              "podman_tag_failure_skips_retag_and_restart",
			failStep:          "tag",
			wantReason:        "podman tag failed",
			wantTagCalls:      1,
			wantReloadCalls:   1,
			wantRestartCalls:  0,
			wantRollbackProbe: 0,
		},
		{
			name:              "quadlet_write_failure_restores_tag_and_quadlet_without_restart",
			failStep:          "quadlet_write",
			wantReason:        "failed to write Quadlet",
			wantTagCalls:      2,
			wantReloadCalls:   1,
			wantRestartCalls:  0,
			wantRollbackProbe: 0,
		},
		{
			name:              "daemon_reload_failure_restores_tag_and_quadlet_without_restart",
			failStep:          "daemon_reload",
			wantReason:        "systemctl daemon-reload failed",
			wantTagCalls:      2,
			wantReloadCalls:   2,
			wantRestartCalls:  0,
			wantRollbackProbe: 0,
		},
		{
			name:              "restart_failure_restores_and_verifies_prev_commit",
			failStep:          "restart",
			wantReason:        "systemctl restart failed",
			wantTagCalls:      2,
			wantReloadCalls:   2,
			wantRestartCalls:  2,
			wantRollbackProbe: 2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRolloutFixture(t)
			f.failRolloutOnStep = tc.failStep
			// First rollback health reply still serves EXPECTED_COMMIT to prove
			// wait_for_health checks against PREV_COMMIT and retries.
			f.rollbackHealthSeq = []string{
				fmt.Sprintf(`{"status":"ok","version":{"commit":"%s"}}`, testExpectedCommit),
				fmt.Sprintf(`{"status":"ok","version":{"commit":"%s"}}`, testPrevCommit),
			}

			res := f.run()
			if res.exitCode != 1 {
				t.Fatalf("expected exit 1, got %d\nstdout: %s\nstderr: %s", res.exitCode, res.stdout, res.stderr)
			}
			if strings.Contains(res.stdout, "OnShelf healthy at") {
				t.Fatalf("must not report healthy on failed rollout: %q", res.stdout)
			}
			if !strings.Contains(res.stderr, tc.wantReason) {
				t.Fatalf("stderr missing reason %q:\n%s", tc.wantReason, res.stderr)
			}
			if !strings.Contains(res.stderr, "Rolled back onshelf-dev to "+testPrevRunningImg) {
				t.Fatalf("stderr missing rollback confirmation:\n%s", res.stderr)
			}
			if !res.quadletExists || res.quadletBody != f.prevQuadlet {
				t.Fatalf("quadlet not restored: exists=%v body=%q", res.quadletExists, res.quadletBody)
			}
			wantLatest := testPrevRunningImg
			if tc.failStep == "tag" {
				wantLatest = testPrevLatestImg // tag never mutated
			}
			if res.latestImage != wantLatest {
				t.Fatalf("expected :latest=%q, got %q", wantLatest, res.latestImage)
			}
			if got := countOpsContaining(res.ops, "sudo podman tag "); got != tc.wantTagCalls {
				t.Fatalf("expected %d tag calls, got %d\nops: %v", tc.wantTagCalls, got, res.ops)
			}
			if got := countOpsContaining(res.ops, "sudo systemctl daemon-reload"); got != tc.wantReloadCalls {
				t.Fatalf("expected %d daemon-reload calls, got %d\nops: %v", tc.wantReloadCalls, got, res.ops)
			}
			if got := countOpsContaining(res.ops, "sudo systemctl restart onshelf-dev.service"); got != tc.wantRestartCalls {
				t.Fatalf("expected %d restart calls, got %d\nops: %v", tc.wantRestartCalls, got, res.ops)
			}
			if got := countOpsContaining(res.ops, "curl phase=2 "); got != tc.wantRollbackProbe {
				t.Fatalf("expected %d rollback health probes, got %d\nops: %v", tc.wantRollbackProbe, got, res.ops)
			}
		})
	}
}

func TestRemoteRollbackSkipsCommitCheckWhenPrevMatchesExpected(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	f.failRolloutOnStep = "restart"
	f.preHealthJSON = fmt.Sprintf(`{"status":"ok","version":{"commit":"%s"}}`, testExpectedCommit)
	// Return a different commit with status=ok; rollback must accept it on the first probe
	// because PREV_COMMIT == EXPECTED_COMMIT skips commit verification.
	f.rollbackHealthSeq = []string{
		`{"status":"ok","version":{"commit":"other-commit-still-ok"}}`,
	}

	res := f.run()
	if res.exitCode != 1 {
		t.Fatalf("expected exit 1, got %d\nstderr: %s", res.exitCode, res.stderr)
	}
	if !strings.Contains(res.stderr, "Rolled back onshelf-dev to "+testPrevRunningImg) {
		t.Fatalf("expected successful rollback, stderr:\n%s", res.stderr)
	}
	if got := countOpsContaining(res.ops, "curl phase=2 "); got != 1 {
		t.Fatalf("expected exactly 1 rollback health probe, got %d\nops: %v", got, res.ops)
	}
}

func TestRemoteRollbackTagSelectionAndPredecessor(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name            string
		hasQuadlet      bool
		prevQuadlet     string
		prevImg         string
		prevLatestImg   string
		wantLatest      string
		wantTagCalls    int
		wantQuadletKeep bool
		wantRestart     int
		wantStderr      string
	}{
		{
			name:            "latest_quadlet_retags_prev_running_img",
			hasQuadlet:      true,
			prevQuadlet:     "[Container]\nImage=" + testLatestImage + "\n",
			prevImg:         testPrevRunningImg,
			prevLatestImg:   testPrevLatestImg,
			wantLatest:      testPrevRunningImg,
			wantTagCalls:    2,
			wantQuadletKeep: true,
			wantRestart:     2,
			wantStderr:      "Rolled back onshelf-dev to " + testPrevRunningImg,
		},
		{
			name:            "no_image_line_retags_prev_running_img",
			hasQuadlet:      true,
			prevQuadlet:     "[Container]\nExec=/usr/local/bin/onshelf\n",
			prevImg:         testPrevRunningImg,
			prevLatestImg:   testPrevLatestImg,
			wantLatest:      testPrevRunningImg,
			wantTagCalls:    2,
			wantQuadletKeep: true,
			wantRestart:     2,
			wantStderr:      "Rolled back onshelf-dev to " + testPrevRunningImg,
		},
		{
			name:            "pinned_quadlet_retags_prev_latest_img",
			hasQuadlet:      true,
			prevQuadlet:     "[Container]\nImage=" + testPinnedQuadImg + "\n",
			prevImg:         testPrevRunningImg,
			prevLatestImg:   testPrevLatestImg,
			wantLatest:      testPrevLatestImg,
			wantTagCalls:    2,
			wantQuadletKeep: true,
			wantRestart:     2,
			wantStderr:      "Rolled back onshelf-dev to " + testPrevRunningImg,
		},
		{
			name:            "no_quadlet_removes_new_file_and_retags_prev_running_img",
			hasQuadlet:      false,
			prevImg:         testPrevRunningImg,
			prevLatestImg:   testPrevLatestImg,
			wantLatest:      testPrevRunningImg,
			wantTagCalls:    2,
			wantQuadletKeep: false,
			wantRestart:     2,
			wantStderr:      "Rolled back onshelf-dev to " + testPrevRunningImg,
		},
		{
			name:            "no_predecessor_latest_quadlet_restores_prev_latest_and_skips_restart",
			hasQuadlet:      true,
			prevQuadlet:     "[Container]\nImage=" + testLatestImage + "\n",
			prevImg:         "",
			prevLatestImg:   testPrevLatestImg,
			wantLatest:      testPrevLatestImg,
			wantTagCalls:    2,
			wantQuadletKeep: true,
			wantRestart:     1,
			wantStderr:      "No running predecessor image found; rollback impossible",
		},
		{
			name:            "no_predecessor_pinned_quadlet_restores_prev_latest_and_skips_restart",
			hasQuadlet:      true,
			prevQuadlet:     "[Container]\nImage=" + testPinnedQuadImg + "\n",
			prevImg:         "",
			prevLatestImg:   testPrevLatestImg,
			wantLatest:      testPrevLatestImg,
			wantTagCalls:    2,
			wantQuadletKeep: true,
			wantRestart:     1,
			wantStderr:      "No running predecessor image found; rollback impossible",
		},
		{
			name:            "no_predecessor_no_quadlet_removes_file_and_skips_restart",
			hasQuadlet:      false,
			prevImg:         "",
			prevLatestImg:   testPrevLatestImg,
			wantLatest:      testPrevLatestImg,
			wantTagCalls:    2,
			wantQuadletKeep: false,
			wantRestart:     1,
			wantStderr:      "No running predecessor image found; rollback impossible",
		},
		{
			name:            "no_predecessor_and_no_prev_latest_skips_retag_and_restart",
			hasQuadlet:      false,
			prevImg:         "",
			prevLatestImg:   "",
			wantLatest:      testImageRef,
			wantTagCalls:    1,
			wantQuadletKeep: false,
			wantRestart:     1,
			wantStderr:      "No running predecessor image found; rollback impossible",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRolloutFixture(t)
			f.hasQuadlet = tc.hasQuadlet
			f.prevQuadlet = tc.prevQuadlet
			f.prevImg = tc.prevImg
			f.prevLatestImg = tc.prevLatestImg
			f.failRolloutOnStep = "restart"

			res := f.run()
			if res.exitCode != 1 {
				t.Fatalf("expected exit 1, got %d\nstderr: %s", res.exitCode, res.stderr)
			}
			if !strings.Contains(res.stderr, tc.wantStderr) {
				t.Fatalf("stderr missing %q:\n%s", tc.wantStderr, res.stderr)
			}
			if res.latestImage != tc.wantLatest {
				t.Fatalf("expected :latest=%q, got %q", tc.wantLatest, res.latestImage)
			}
			if res.quadletExists != tc.wantQuadletKeep {
				t.Fatalf("expected quadletExists=%v, got %v (body=%q)", tc.wantQuadletKeep, res.quadletExists, res.quadletBody)
			}
			if tc.wantQuadletKeep && res.quadletBody != tc.prevQuadlet {
				t.Fatalf("expected restored quadlet %q, got %q", tc.prevQuadlet, res.quadletBody)
			}
			if got := countOpsContaining(res.ops, "sudo podman tag "); got != tc.wantTagCalls {
				t.Fatalf("expected %d tag calls, got %d\nops: %v", tc.wantTagCalls, got, res.ops)
			}
			if got := countOpsContaining(res.ops, "sudo systemctl restart onshelf-dev.service"); got != tc.wantRestart {
				t.Fatalf("expected %d restart calls, got %d\nops: %v", tc.wantRestart, got, res.ops)
			}
			if tc.prevImg == "" {
				if got := countOpsContaining(res.ops, "curl phase=2 "); got != 0 {
					t.Fatalf("must not probe health after skipping rollback restart, got %d probes", got)
				}
				if strings.Contains(res.stderr, "Rolled back onshelf-dev to") {
					t.Fatalf("must not report successful rollback without predecessor:\n%s", res.stderr)
				}
			}
		})
	}
}

func TestRemoteRollbackFailureAggregation(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name               string
		hasQuadlet         bool
		failRollbackOnStep string
		wantRestartCalls   int
		wantRollbackProbes int
	}{
		{
			name:               "quadlet_restore_write_fails",
			hasQuadlet:         true,
			failRollbackOnStep: "quadlet_write",
			wantRestartCalls:   2,
			wantRollbackProbes: 1,
		},
		{
			name:               "quadlet_remove_fails",
			hasQuadlet:         false,
			failRollbackOnStep: "quadlet_rm",
			wantRestartCalls:   2,
			wantRollbackProbes: 1,
		},
		{
			name:               "daemon_reload_fails",
			hasQuadlet:         true,
			failRollbackOnStep: "daemon_reload",
			wantRestartCalls:   2,
			wantRollbackProbes: 1,
		},
		{
			name:               "podman_tag_fails",
			hasQuadlet:         true,
			failRollbackOnStep: "tag",
			wantRestartCalls:   2,
			wantRollbackProbes: 1,
		},
		{
			name:               "restart_fails",
			hasQuadlet:         true,
			failRollbackOnStep: "restart",
			wantRestartCalls:   2,
			wantRollbackProbes: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRolloutFixture(t)
			f.hasQuadlet = tc.hasQuadlet
			f.failRolloutOnStep = "restart"
			f.failRollbackOnStep = tc.failRollbackOnStep

			res := f.run()
			if res.exitCode != 1 {
				t.Fatalf("expected exit 1, got %d\nstderr: %s", res.exitCode, res.stderr)
			}
			wantMsg := "Rollback to " + testPrevRunningImg + " FAILED; manual intervention required"
			if !strings.Contains(res.stderr, wantMsg) {
				t.Fatalf("stderr missing %q:\n%s", wantMsg, res.stderr)
			}
			if strings.Contains(res.stderr, "Rolled back onshelf-dev to") {
				t.Fatalf("must not report successful rollback when restore failed:\n%s", res.stderr)
			}
			if strings.Contains(res.stdout, "OnShelf healthy at") {
				t.Fatalf("must not report healthy rollout:\n%s", res.stdout)
			}
			if got := countOpsContaining(res.ops, "sudo systemctl restart onshelf-dev.service"); got != tc.wantRestartCalls {
				t.Fatalf("expected %d restart calls, got %d\nops: %v", tc.wantRestartCalls, got, res.ops)
			}
			if got := countOpsContaining(res.ops, "curl phase=2 "); got != tc.wantRollbackProbes {
				t.Fatalf("expected %d rollback health probes, got %d\nops: %v", tc.wantRollbackProbes, got, res.ops)
			}
		})
	}
}

func TestRemoteRolloutHealthDeadlineRollback(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	// Return status=ok with a stale commit throughout rollout so the real 30s deadline expires.
	f.rolloutHealthJSON = `{"status":"ok","version":{"commit":"stale-commit"}}`
	f.rollbackHealthSeq = []string{
		fmt.Sprintf(`{"status":"ok","version":{"commit":"%s"}}`, testPrevCommit),
	}

	res := f.run()
	if res.exitCode != 1 {
		t.Fatalf("expected exit 1, got %d\nstdout: %s\nstderr: %s", res.exitCode, res.stdout, res.stderr)
	}
	if res.duration < 29*time.Second || res.duration > 45*time.Second {
		t.Fatalf("expected real ~30s health deadline, elapsed %s", res.duration)
	}
	if !strings.Contains(res.stderr, "health check did not report status=ok version.commit="+testExpectedCommit+" within 30s") {
		t.Fatalf("stderr missing health timeout reason:\n%s", res.stderr)
	}
	if !strings.Contains(res.stderr, "Rolled back onshelf-dev to "+testPrevRunningImg) {
		t.Fatalf("stderr missing rollback confirmation:\n%s", res.stderr)
	}
	if strings.Contains(res.stdout, "OnShelf healthy at") {
		t.Fatalf("must not report healthy rollout:\n%s", res.stdout)
	}
	if res.latestImage != testPrevRunningImg {
		t.Fatalf("expected :latest restored to %q, got %q", testPrevRunningImg, res.latestImage)
	}
	if !res.quadletExists || res.quadletBody != f.prevQuadlet {
		t.Fatalf("quadlet not restored: exists=%v body=%q", res.quadletExists, res.quadletBody)
	}
	if got := countOpsContaining(res.ops, "sudo systemctl restart onshelf-dev.service"); got != 2 {
		t.Fatalf("expected 2 restarts (rollout + rollback), got %d\nops: %v", got, res.ops)
	}
	if got := countOpsContaining(res.ops, "curl phase=2 "); got != 1 {
		t.Fatalf("expected rollback health check after restart, got %d probes", got)
	}
	if len(res.healthTimeouts) < 2 {
		t.Fatalf("expected multiple health probes, got %v", res.healthTimeouts)
	}
	for i, timeout := range res.healthTimeouts {
		if timeout < 1 || timeout > 5 {
			t.Fatalf("probe %d used out-of-range curl timeout -m %d (want 1..5)", i, timeout)
		}
	}
}

func loadDevQuadlet(t *testing.T, image string) string {
	t.Helper()
	raw, err := os.ReadFile("onshelf-dev.container")
	if err != nil {
		t.Fatalf("read onshelf-dev.container: %v", err)
	}
	lines := strings.Split(string(raw), "\n")
	count := 0
	for i, line := range lines {
		if strings.HasPrefix(line, "Image=") {
			lines[i] = "Image=" + image
			count++
		}
	}
	if count != 1 {
		t.Fatalf("onshelf-dev.container must contain exactly one Image= line, got %d", count)
	}
	return strings.Join(lines, "\n")
}

func writeOperatorEnvFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir operator env dir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("write operator env file: %v", err)
	}
	// Ensure exact mode regardless of process umask.
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod operator env file: %v", err)
	}
}

func assertOperatorEnvFile(t *testing.T, path, wantContent string, wantMode os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("operator env file missing: %v", err)
	}
	if info.Mode().Perm() != wantMode {
		t.Fatalf("operator env file mode changed: got %04o, want %04o", info.Mode().Perm(), wantMode)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read operator env file: %v", err)
	}
	if string(body) != wantContent {
		t.Fatalf("operator env file contents changed")
	}
}

func assertNoSecretLeak(t *testing.T, res rolloutResult, newQuadlet string, secrets ...string) {
	t.Helper()
	encodedQuadlet := base64.StdEncoding.EncodeToString([]byte(newQuadlet))
	joinedOps := strings.Join(res.ops, "\n")
	for _, secret := range secrets {
		if strings.Contains(res.quadletBody, secret) {
			t.Fatalf("secret leaked into installed Quadlet body")
		}
		if strings.Contains(encodedQuadlet, secret) {
			t.Fatalf("secret leaked into QUADLET_B64 payload")
		}
		if strings.Contains(res.stdout, secret) || strings.Contains(res.stderr, secret) {
			t.Fatalf("secret leaked into rollout stdout/stderr")
		}
		if strings.Contains(joinedOps, secret) {
			t.Fatalf("secret leaked into rollout ops log")
		}
	}
	if strings.Contains(joinedOps, "onshelf-dev.env") {
		t.Fatalf("rollout unexpectedly touched or logged onshelf-dev.env:\n%s", joinedOps)
	}
}

func TestRemoteRolloutDevQuadletOperatorEnv(t *testing.T) {
	t.Parallel()

	const (
		fakeSSOSecret   = "fake-sso-client-secret-never-log"
		fakeGoogleKey   = "fake-google-books-key-never-log"
		fakeEnvContents = "ONSHELF_SSO_CLIENT_ID=fake-client\n" +
			"ONSHELF_SSO_CLIENT_SECRET=" + fakeSSOSecret + "\n" +
			"ONSHELF_GOOGLE_BOOKS_KEY=" + fakeGoogleKey + "\n"
		preFeatureQuadlet = "[Container]\nImage=" + testLatestImage + "\n# pre-feature\n"
	)

	t.Run("absent_env_file_remains_absent_on_success", func(t *testing.T) {
		t.Parallel()
		f := newRolloutFixture(t)
		f.prevQuadlet = preFeatureQuadlet
		f.newQuadlet = loadDevQuadlet(t, testLatestImage)

		res := f.run()
		if res.exitCode != 0 {
			t.Fatalf("expected exit 0, got %d\nstdout: %s\nstderr: %s", res.exitCode, res.stdout, res.stderr)
		}
		if !res.quadletExists || res.quadletBody != f.newQuadlet {
			t.Fatalf("expected dev Quadlet installed, exists=%v", res.quadletExists)
		}
		if !strings.Contains(res.quadletBody, "EnvironmentFile=-"+devOperatorEnvFile) ||
			!strings.Contains(res.quadletBody, "PodmanArgs=--env=ONSHELF_SSO_*") {
			t.Fatalf("installed Quadlet missing optional operator env directives:\n%s", res.quadletBody)
		}
		if _, err := os.Stat(f.operatorEnvPath); !os.IsNotExist(err) {
			t.Fatalf("expected absent operator env file to remain absent, stat err=%v", err)
		}
		assertNoSecretLeak(t, res, f.newQuadlet, fakeSSOSecret, fakeGoogleKey)
	})

	t.Run("present_env_file_unchanged_and_unleaked_on_success", func(t *testing.T) {
		t.Parallel()
		f := newRolloutFixture(t)
		writeOperatorEnvFile(t, f.operatorEnvPath, fakeEnvContents, 0o600)
		f.prevQuadlet = preFeatureQuadlet
		f.newQuadlet = loadDevQuadlet(t, testLatestImage)

		res := f.run()
		if res.exitCode != 0 {
			t.Fatalf("expected exit 0, got %d\nstdout: %s\nstderr: %s", res.exitCode, res.stdout, res.stderr)
		}
		if !res.quadletExists || res.quadletBody != f.newQuadlet {
			t.Fatalf("expected dev Quadlet installed, exists=%v", res.quadletExists)
		}
		assertOperatorEnvFile(t, f.operatorEnvPath, fakeEnvContents, 0o600)
		assertNoSecretLeak(t, res, f.newQuadlet, fakeSSOSecret, fakeGoogleKey)
	})

	t.Run("rollback_to_supporting_unit_preserves_env_file", func(t *testing.T) {
		t.Parallel()
		f := newRolloutFixture(t)
		writeOperatorEnvFile(t, f.operatorEnvPath, fakeEnvContents, 0o600)
		devQuadlet := loadDevQuadlet(t, testLatestImage)
		f.prevQuadlet = devQuadlet + "\n# prev-supporting\n"
		f.newQuadlet = devQuadlet + "\n# new-supporting\n"
		f.failRolloutOnStep = "restart"

		res := f.run()
		if res.exitCode != 1 {
			t.Fatalf("expected exit 1, got %d\nstderr: %s", res.exitCode, res.stderr)
		}
		if !strings.Contains(res.stderr, "Rolled back onshelf-dev to "+testPrevRunningImg) {
			t.Fatalf("stderr missing rollback confirmation:\n%s", res.stderr)
		}
		if res.latestImage != testPrevRunningImg {
			t.Fatalf("expected :latest restored to %q, got %q", testPrevRunningImg, res.latestImage)
		}
		if !res.quadletExists || res.quadletBody != f.prevQuadlet {
			t.Fatalf("supporting predecessor Quadlet not restored verbatim: exists=%v", res.quadletExists)
		}
		if !strings.Contains(res.quadletBody, "EnvironmentFile=-"+devOperatorEnvFile) ||
			!strings.Contains(res.quadletBody, "PodmanArgs=--env=ONSHELF_SSO_*") {
			t.Fatalf("restored supporting Quadlet missing operator env directives:\n%s", res.quadletBody)
		}
		assertOperatorEnvFile(t, f.operatorEnvPath, fakeEnvContents, 0o600)
		assertNoSecretLeak(t, res, f.newQuadlet, fakeSSOSecret, fakeGoogleKey)
	})

	t.Run("rollback_to_pre_feature_unit_does_not_rewrite_predecessor", func(t *testing.T) {
		t.Parallel()
		f := newRolloutFixture(t)
		writeOperatorEnvFile(t, f.operatorEnvPath, fakeEnvContents, 0o600)
		f.prevQuadlet = preFeatureQuadlet
		f.newQuadlet = loadDevQuadlet(t, testLatestImage)
		f.failRolloutOnStep = "restart"

		res := f.run()
		if res.exitCode != 1 {
			t.Fatalf("expected exit 1, got %d\nstderr: %s", res.exitCode, res.stderr)
		}
		if !strings.Contains(res.stderr, "Rolled back onshelf-dev to "+testPrevRunningImg) {
			t.Fatalf("stderr missing rollback confirmation:\n%s", res.stderr)
		}
		if !res.quadletExists || res.quadletBody != preFeatureQuadlet {
			t.Fatalf("pre-feature predecessor Quadlet was not restored verbatim: exists=%v body=%q", res.quadletExists, res.quadletBody)
		}
		assertOperatorEnvFile(t, f.operatorEnvPath, fakeEnvContents, 0o600)
		assertNoSecretLeak(t, res, f.newQuadlet, fakeSSOSecret, fakeGoogleKey)
	})
}
