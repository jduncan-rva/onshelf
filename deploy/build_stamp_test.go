package deploy_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	rfc3339UTCRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`)
	calverRe     = regexp.MustCompile(`^v\d{4}\.\d{2}\.\d{2}-[0-9a-f]{7}$`)
)

func expectedCalver(t *testing.T, dir, headSHA string) string {
	t.Helper()
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(baseCleanEnv(dir), "TZ=UTC")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	datePart := run("show", "-s", "--format=%cd", "--date=format-local:%Y.%m.%d", headSHA)
	shortSHA := run("rev-parse", "--short=7", headSHA)
	ver := "v" + datePart + "-" + shortSHA
	if !calverRe.MatchString(ver) {
		t.Fatalf("derived version %q does not match %s", ver, calverRe)
	}
	return ver
}

type stampResult struct {
	exitCode  int
	stderr    string
	version   string
	commit    string
	buildTime string
	exported  map[string]string
}

func baseCleanEnv(workDir string) []string {
	return []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + filepath.Join(workDir, "home"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(workDir),
		"GIT_AUTHOR_NAME=OnShelf Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=OnShelf Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	}
}

func initGitRepo(t *testing.T, dir string, withCommit bool) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "home"), 0o755); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}
	runGit := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = baseCleanEnv(dir)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q")
	if !withCommit {
		return ""
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("fixture\n"), 0o644); err != nil {
		t.Fatalf("write fixture file: %v", err)
	}
	runGit("add", "README.md")
	runGit("commit", "-q", "-m", "initial")
	return runGit("rev-parse", "HEAD")
}

func runBuildStamp(t *testing.T, dir string, extraEnv []string, args ...string) stampResult {
	t.Helper()
	scriptPath, err := filepath.Abs("build-stamp.sh")
	if err != nil {
		t.Fatalf("abs build-stamp.sh: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "home"), 0o755); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}
	wrapper := `script="$1"
shift
source "$script" "$@"
rc=$?
printf 'VERSION=%s\nCOMMIT=%s\nBUILD_TIME=%s\n' "${VERSION-}" "${COMMIT-}" "${BUILD_TIME-}"
env | grep -E '^(VERSION|COMMIT|BUILD_TIME)=' || true
exit "$rc"
`
	cmdArgs := append([]string{"-c", wrapper, "--", scriptPath}, args...)
	cmd := exec.Command("bash", cmdArgs...)
	cmd.Dir = dir
	cmd.Env = append(baseCleanEnv(dir), extraEnv...)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	exitCode := 0
	if runErr != nil {
		ee, ok := runErr.(*exec.ExitError)
		if !ok {
			t.Fatalf("run build-stamp.sh: %v", runErr)
		}
		exitCode = ee.ExitCode()
	}

	res := stampResult{
		exitCode: exitCode,
		stderr:   stderr.String(),
		exported: make(map[string]string),
	}
	lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
	for i, line := range lines {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if i < 3 {
			switch k {
			case "VERSION":
				res.version = v
			case "COMMIT":
				res.commit = v
			case "BUILD_TIME":
				res.buildTime = v
			}
			continue
		}
		res.exported[k] = v
	}
	return res
}

func TestBuildStampCanonicalWithHeadOverridesCaller(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	headSHA := initGitRepo(t, dir, true)

	res := runBuildStamp(t, dir, []string{
		"WEDGWOOD_COMMIT_SHA=" + headSHA,
		"VERSION=caller-version",
		"COMMIT=caller-commit",
		"BUILD_TIME=2000-01-01T00:00:00Z",
	}, "--canonical")

	if res.exitCode != 0 {
		t.Fatalf("expected exit 0, got %d\nstderr: %s", res.exitCode, res.stderr)
	}
	wantVer := expectedCalver(t, dir, headSHA)
	if res.version != wantVer || res.exported["VERSION"] != wantVer {
		t.Fatalf("expected exported VERSION=%q, got %q (exported=%q)", wantVer, res.version, res.exported["VERSION"])
	}
	if res.commit != headSHA || res.exported["COMMIT"] != headSHA {
		t.Fatalf("expected exported COMMIT=%q, got %q (exported=%q)", headSHA, res.commit, res.exported["COMMIT"])
	}
	if !rfc3339UTCRe.MatchString(res.buildTime) || res.buildTime == "2000-01-01T00:00:00Z" {
		t.Fatalf("expected fresh RFC3339 UTC BUILD_TIME, got %q", res.buildTime)
	}
	if res.exported["BUILD_TIME"] != res.buildTime {
		t.Fatalf("expected exported BUILD_TIME=%q, got %q", res.buildTime, res.exported["BUILD_TIME"])
	}
}

func TestBuildStampCanonicalWithoutHeadFails(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		gitInit bool
	}{
		{name: "not_a_git_repo", gitInit: false},
		{name: "empty_git_repo_no_head", gitInit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if tc.gitInit {
				initGitRepo(t, dir, false)
			}

			res := runBuildStamp(t, dir, nil, "--canonical")
			if res.exitCode != 1 {
				t.Fatalf("expected exit 1, got %d\nstderr: %s", res.exitCode, res.stderr)
			}
			if !strings.Contains(res.stderr, "git HEAD is required for canonical deploy stamp") {
				t.Fatalf("unexpected stderr: %s", res.stderr)
			}
		})
	}
}

func TestBuildStampMismatchedWedgwoodCommitFails(t *testing.T) {
	t.Parallel()
	const wrongSHA = "0000000000000000000000000000000000000000"

	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "non_canonical", args: nil},
		{name: "canonical", args: []string{"--canonical"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			headSHA := initGitRepo(t, dir, true)

			res := runBuildStamp(t, dir, []string{
				"WEDGWOOD_COMMIT_SHA=" + wrongSHA,
			}, tc.args...)
			if res.exitCode != 1 {
				t.Fatalf("expected exit 1, got %d\nstderr: %s", res.exitCode, res.stderr)
			}
			if !strings.Contains(res.stderr, "does not match git HEAD") ||
				!strings.Contains(res.stderr, wrongSHA) ||
				!strings.Contains(res.stderr, headSHA) {
				t.Fatalf("unexpected stderr: %s", res.stderr)
			}
		})
	}
}

func TestBuildStampWedgwoodCommitWithoutHeadFails(t *testing.T) {
	t.Parallel()
	const suppliedSHA = "deadbeef00000000000000000000000000000000"
	dir := t.TempDir()

	res := runBuildStamp(t, dir, []string{
		"WEDGWOOD_COMMIT_SHA=" + suppliedSHA,
	})
	if res.exitCode != 1 {
		t.Fatalf("expected exit 1, got %d\nstderr: %s", res.exitCode, res.stderr)
	}
	if !strings.Contains(res.stderr, "set without git HEAD") || !strings.Contains(res.stderr, suppliedSHA) {
		t.Fatalf("unexpected stderr: %s", res.stderr)
	}
}

func TestBuildStampNonCanonicalPreservesSuppliedValues(t *testing.T) {
	t.Parallel()

	t.Run("preserves_caller_values_with_head", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		initGitRepo(t, dir, true)

		res := runBuildStamp(t, dir, []string{
			"VERSION=custom-v",
			"COMMIT=custom-c",
			"BUILD_TIME=2025-01-02T03:04:05Z",
		})
		if res.exitCode != 0 {
			t.Fatalf("expected exit 0, got %d\nstderr: %s", res.exitCode, res.stderr)
		}
		if res.version != "custom-v" || res.exported["VERSION"] != "custom-v" {
			t.Fatalf("VERSION not preserved: %q (exported=%q)", res.version, res.exported["VERSION"])
		}
		if res.commit != "custom-c" || res.exported["COMMIT"] != "custom-c" {
			t.Fatalf("COMMIT not preserved: %q (exported=%q)", res.commit, res.exported["COMMIT"])
		}
		if res.buildTime != "2025-01-02T03:04:05Z" || res.exported["BUILD_TIME"] != "2025-01-02T03:04:05Z" {
			t.Fatalf("BUILD_TIME not preserved: %q (exported=%q)", res.buildTime, res.exported["BUILD_TIME"])
		}
	})

	t.Run("defaults_without_head", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()

		res := runBuildStamp(t, dir, nil)
		if res.exitCode != 0 {
			t.Fatalf("expected exit 0, got %d\nstderr: %s", res.exitCode, res.stderr)
		}
		if res.version != "dev" || res.commit != "local" || !rfc3339UTCRe.MatchString(res.buildTime) {
			t.Fatalf("unexpected defaults: version=%q commit=%q buildTime=%q", res.version, res.commit, res.buildTime)
		}
	})

	t.Run("defaults_with_head", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		headSHA := initGitRepo(t, dir, true)

		res := runBuildStamp(t, dir, nil)
		if res.exitCode != 0 {
			t.Fatalf("expected exit 0, got %d\nstderr: %s", res.exitCode, res.stderr)
		}
		wantVer := expectedCalver(t, dir, headSHA)
		if res.version != wantVer || res.commit != headSHA || !rfc3339UTCRe.MatchString(res.buildTime) {
			t.Fatalf("unexpected defaults: version=%q commit=%q buildTime=%q", res.version, res.commit, res.buildTime)
		}
	})
}

func TestBuildStampUnknownOptionExitCode(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "bare_unknown_option", args: []string{"--bogus"}},
		{name: "canonical_plus_unknown_option", args: []string{"--canonical", "--bogus"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()

			res := runBuildStamp(t, dir, nil, tc.args...)
			if res.exitCode != 2 {
				t.Fatalf("expected exit 2, got %d\nstderr: %s", res.exitCode, res.stderr)
			}
			if !strings.Contains(res.stderr, "unknown option: --bogus") {
				t.Fatalf("unexpected stderr: %s", res.stderr)
			}
		})
	}
}

// buildStampCommitTag returns onshelf_commit_tag's output for an arbitrary commit.
func buildStampCommitTag(t *testing.T, dir, sha string) string {
	t.Helper()
	scriptPath, err := filepath.Abs("build-stamp.sh")
	if err != nil {
		t.Fatalf("abs build-stamp.sh: %v", err)
	}
	cmd := exec.Command("bash", "-c", `source "$1" && onshelf_commit_tag "$2"`, "--", scriptPath, sha)
	cmd.Dir = dir
	cmd.Env = append(baseCleanEnv(dir), "ONSHELF_BUILD_STAMP_LIB_ONLY=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("onshelf_commit_tag %s failed: %v\n%s", sha, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestBuildStampCommitTagMatchesAnyCommit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	headSHA := initGitRepo(t, dir, true)

	if got, want := buildStampCommitTag(t, dir, headSHA), expectedCalver(t, dir, headSHA); got != want {
		t.Fatalf("onshelf_commit_tag = %q, want %q", got, want)
	}

	res := runBuildStamp(t, dir, nil)
	if res.version != buildStampCommitTag(t, dir, headSHA) {
		t.Fatalf("resolver VERSION %q differs from onshelf_commit_tag", res.version)
	}
}

func TestBuildStampCommitTagUnresolvableFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	initGitRepo(t, dir, true)

	cmd := exec.Command("bash", "-c", `source "$1" && onshelf_commit_tag "$2"`, "--",
		mustAbs(t, "build-stamp.sh"), "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef")
	cmd.Dir = dir
	cmd.Env = append(baseCleanEnv(dir), "ONSHELF_BUILD_STAMP_LIB_ONLY=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected failure, got success: %s", out)
	}
	if !strings.Contains(string(out), "cannot resolve commit deadbeef") {
		t.Fatalf("unexpected output: %s", out)
	}
}

func mustAbs(t *testing.T, p string) string {
	t.Helper()
	abs, err := filepath.Abs(p)
	if err != nil {
		t.Fatalf("abs %s: %v", p, err)
	}
	return abs
}
