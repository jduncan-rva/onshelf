package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type installFixture struct {
	root         string
	home         string
	tmpRoot      string
	stubBin      string
	assetsDir    string
	curlLog      string
	tmpDirRecord string
	launchRecord string
	scriptPath   string
	basePath     string
}

func newInstallFixture(t *testing.T, archiveFile string, corruptChecksum bool) *installFixture {
	t.Helper()

	root := t.TempDir()
	home := filepath.Join(root, "home")
	tmpRoot := filepath.Join(root, "tmp")
	stubBin := filepath.Join(root, "stub-bin")
	assetsDir := filepath.Join(root, "assets")
	for _, dir := range []string{home, tmpRoot, stubBin, assetsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	onshelfStub := `#!/bin/sh
set -eu
if [ "${1:-}" = "version" ]; then
  printf 'onshelf v0.0.1-test\n'
  exit 0
fi
printf 'EXE=%s\nDATA=%s\nKEY=%s\n' "$0" "${ONSHELF_DATA_DIR:-}" "${ONSHELF_MASTER_KEY_FILE:-}" > "$TEST_LAUNCH_RECORD"
`
	archiveBytes := buildTarGz(t, "onshelf", []byte(onshelfStub), 0o755)
	if err := os.WriteFile(filepath.Join(assetsDir, archiveFile), archiveBytes, 0o644); err != nil {
		t.Fatalf("write archive: %v", err)
	}

	sum := sha256.Sum256(archiveBytes)
	sumHex := hex.EncodeToString(sum[:])
	if corruptChecksum {
		sumHex = strings.Repeat("0", len(sumHex))
	}
	sums := fmt.Sprintf("%s  %s\n", sumHex, archiveFile)
	if err := os.WriteFile(filepath.Join(assetsDir, "SHA256SUMS"), []byte(sums), 0o644); err != nil {
		t.Fatalf("write SHA256SUMS: %v", err)
	}

	curlStub := `#!/bin/sh
set -eu
out=""
write_out=""
url=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o)
      out="$2"
      shift 2
      ;;
    -w)
      write_out="$2"
      shift 2
      ;;
    -*)
      shift
      ;;
    *)
      url="$1"
      shift
      ;;
  esac
done
printf '%s\n' "$url" >> "$TEST_CURL_LOG"
case "$url" in
  */releases/latest)
    if [ "${TEST_LATEST_EXIT:-0}" -ne 0 ]; then
      exit "$TEST_LATEST_EXIT"
    fi
    if [ "$write_out" != "%{url_effective}" ]; then
      printf 'unexpected -w format: %s\n' "$write_out" >&2
      exit 1
    fi
    printf '%s' "${TEST_LATEST_URL:-}"
    ;;
  */SHA256SUMS)
    if [ "${TEST_SUMS_FAIL:-0}" -ne 0 ]; then
      exit "$TEST_SUMS_FAIL"
    fi
    cp "$TEST_ASSETS_DIR/SHA256SUMS" "$out"
    ;;
  *)
    printf '%s' "${out%/*}" > "$TEST_TMPDIR_RECORD"
    if [ -n "${TEST_SIGNAL:-}" ]; then
      kill "-$TEST_SIGNAL" "$PPID"
      exit 0
    fi
    cp "$TEST_ASSETS_DIR/${url##*/}" "$out"
    ;;
esac
`
	curlPath := filepath.Join(stubBin, "curl")
	if err := os.WriteFile(curlPath, []byte(curlStub), 0o755); err != nil {
		t.Fatalf("write curl stub: %v", err)
	}

	scriptPath, err := filepath.Abs(filepath.Join("..", "..", "public", "install.sh"))
	if err != nil {
		t.Fatalf("resolve install.sh: %v", err)
	}

	return &installFixture{
		root:         root,
		home:         home,
		tmpRoot:      tmpRoot,
		stubBin:      stubBin,
		assetsDir:    assetsDir,
		curlLog:      filepath.Join(root, "curl.log"),
		tmpDirRecord: filepath.Join(root, "tmpdir.txt"),
		launchRecord: filepath.Join(root, "launch.txt"),
		scriptPath:   scriptPath,
		basePath:     stubBin + ":/usr/local/bin:/usr/bin:/bin",
	}
}

type installRunOptions struct {
	version     string
	omitVersion bool
	installDir  string
	omitDir     bool
	omitHome    bool
	pathEnv     string
	signalName  string
	latestURL   string
	latestExit  string
	sumsFail    string
}

func (f *installFixture) runInstall(installDir, pathEnv, signalName string) (string, error) {
	return f.runInstallWith(installRunOptions{
		version:    "v0.0.1-test",
		installDir: installDir,
		pathEnv:    pathEnv,
		signalName: signalName,
	})
}

func (f *installFixture) runInstallWith(opts installRunOptions) (string, error) {
	cmd := exec.Command("sh", f.scriptPath)
	env := []string{
		"TMPDIR=" + f.tmpRoot,
		"PATH=" + opts.pathEnv,
		"TEST_ASSETS_DIR=" + f.assetsDir,
		"TEST_CURL_LOG=" + f.curlLog,
		"TEST_TMPDIR_RECORD=" + f.tmpDirRecord,
		"TEST_LAUNCH_RECORD=" + f.launchRecord,
		"TEST_SIGNAL=" + opts.signalName,
		"TEST_LATEST_URL=" + opts.latestURL,
		"TEST_LATEST_EXIT=" + opts.latestExit,
		"TEST_SUMS_FAIL=" + opts.sumsFail,
	}
	if !opts.omitHome {
		env = append(env, "HOME="+f.home)
	}
	if !opts.omitVersion {
		env = append(env, "ONSHELF_VERSION="+opts.version)
	}
	if !opts.omitDir {
		env = append(env, "ONSHELF_INSTALL_DIR="+opts.installDir)
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (f *installFixture) runShell(script, pathEnv string, extraEnv ...string) (string, error) {
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = append([]string{
		"HOME=" + f.home,
		"TMPDIR=" + f.tmpRoot,
		"PATH=" + pathEnv,
		"TEST_LAUNCH_RECORD=" + f.launchRecord,
	}, extraEnv...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func assertOnlyKeyEntries(t *testing.T, keyDir string, want []string) {
	t.Helper()
	entries, err := os.ReadDir(keyDir)
	if err != nil {
		t.Fatalf("readdir %s: %v", keyDir, err)
	}
	if len(entries) != len(want) {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("key dir entries = %v, want %v", names, want)
	}
	for i, name := range want {
		if entries[i].Name() != name {
			t.Fatalf("key dir entry[%d] = %q, want %q", i, entries[i].Name(), name)
		}
	}
}

func (f *installFixture) assertTmpCleaned(t *testing.T) {
	t.Helper()
	recorded, err := os.ReadFile(f.tmpDirRecord)
	if err != nil {
		t.Fatalf("read recorded tmp dir: %v", err)
	}
	tmpDir := strings.TrimSpace(string(recorded))
	if tmpDir == "" {
		t.Fatalf("recorded tmp dir is empty")
	}
	if _, err := os.Stat(tmpDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected tmp dir %s to be removed, stat err = %v", tmpDir, err)
	}
	entries, err := os.ReadDir(f.tmpRoot)
	if err != nil {
		t.Fatalf("readdir %s: %v", f.tmpRoot, err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected clean TMPDIR %s, found %v", f.tmpRoot, entries)
	}
}

func buildTarGz(t *testing.T, name string, data []byte, mode int64) []byte {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	hdr := &tar.Header{
		Name: name,
		Mode: mode,
		Size: int64(len(data)),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatalf("tar header: %v", err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatalf("tar write: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func hostArchiveName(t *testing.T, version string) string {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Fatalf("unsupported test OS: %s", runtime.GOOS)
	}
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Fatalf("unsupported test arch: %s", runtime.GOARCH)
	}
	return fmt.Sprintf("onshelf-%s-%s-%s.tar.gz", version, runtime.GOOS, runtime.GOARCH)
}

func extractStartupBlock(t *testing.T, output string) (exportLine, block string) {
	t.Helper()
	lines := strings.Split(output, "\n")
	start := -1
	end := -1
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "export PATH=") {
			exportLine = trimmed
		}
		if trimmed == "Start OnShelf with:" {
			start = i + 1
		}
		if start != -1 && strings.HasPrefix(trimmed, "Then open ") {
			end = i
			break
		}
	}
	if start == -1 || end == -1 || end <= start {
		t.Fatalf("could not extract startup block from output:\n%s", output)
	}
	return exportLine, strings.Join(lines[start:end], "\n")
}

func parseKV(t *testing.T, path string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	kv := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("invalid record line %q", line)
		}
		kv[k] = v
	}
	return kv
}

func assertPrivateMasterKey(t *testing.T, home, dataDir, keyPath string) []byte {
	t.Helper()
	if dataDir != filepath.Join(home, ".onshelf") {
		t.Fatalf("ONSHELF_DATA_DIR = %q, want %q", dataDir, filepath.Join(home, ".onshelf"))
	}
	wantKey := filepath.Join(home, ".config", "onshelf", "master.key")
	if keyPath != wantKey {
		t.Fatalf("ONSHELF_MASTER_KEY_FILE = %q, want %q", keyPath, wantKey)
	}
	rel, err := filepath.Rel(dataDir, keyPath)
	if err != nil {
		t.Fatalf("filepath.Rel: %v", err)
	}
	if !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Fatalf("master key %q must be outside data dir %q (rel=%q)", keyPath, dataDir, rel)
	}

	dirInfo, err := os.Stat(filepath.Dir(keyPath))
	if err != nil {
		t.Fatalf("stat key dir: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm&0o077 != 0 {
		t.Fatalf("key dir permissions = %04o, want private (no group/other bits)", perm)
	}

	keyInfo, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat key file: %v", err)
	}
	if !keyInfo.Mode().IsRegular() {
		t.Fatalf("key file mode %v is not regular", keyInfo.Mode())
	}
	if perm := keyInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("key file permissions = %04o, want 0600", perm)
	}

	data, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read key file: %v", err)
	}
	if len(data) != 32 {
		t.Fatalf("key length = %d bytes, want 32", len(data))
	}
	return data
}

func TestInstallScriptStartupAndKeyReuse(t *testing.T) {
	t.Parallel()

	f := newInstallFixture(t, hostArchiveName(t, "v0.0.1-test"), false)
	installDir := filepath.Join(f.root, "bin")
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		t.Fatalf("mkdir installDir: %v", err)
	}
	pathWithInstall := installDir + ":" + f.basePath

	out, err := f.runInstall(installDir, pathWithInstall, "")
	if err != nil {
		t.Fatalf("install.sh failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "http://localhost:8085") {
		t.Fatalf("expected localhost:8085 in output:\n%s", out)
	}
	f.assertTmpCleaned(t)

	keyPath := filepath.Join(f.home, ".config", "onshelf", "master.key")
	if _, err := os.Lstat(keyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("install.sh must not create master key during installation, err=%v", err)
	}

	exportLine, block := extractStartupBlock(t, out)
	if exportLine != "" {
		t.Fatalf("unexpected export PATH note when install dir is on PATH: %q", exportLine)
	}
	if !strings.HasSuffix(strings.TrimSpace(block), " onshelf") {
		t.Fatalf("expected bare onshelf command when on PATH, got:\n%s", block)
	}

	if runOut, err := f.runShell(block, pathWithInstall); err != nil {
		t.Fatalf("first startup block failed: %v\n%s", err, runOut)
	}
	kv := parseKV(t, f.launchRecord)
	if kv["EXE"] != filepath.Join(installDir, "onshelf") && kv["EXE"] != "onshelf" {
		t.Fatalf("unexpected launched EXE %q", kv["EXE"])
	}
	firstKey := assertPrivateMasterKey(t, f.home, kv["DATA"], kv["KEY"])
	assertOnlyKeyEntries(t, filepath.Dir(keyPath), []string{"master.key"})

	if err := os.Remove(f.launchRecord); err != nil {
		t.Fatalf("remove launch record: %v", err)
	}
	if runOut, err := f.runShell(block, pathWithInstall); err != nil {
		t.Fatalf("second startup block failed: %v\n%s", err, runOut)
	}
	kv = parseKV(t, f.launchRecord)
	secondKey := assertPrivateMasterKey(t, f.home, kv["DATA"], kv["KEY"])
	assertOnlyKeyEntries(t, filepath.Dir(keyPath), []string{"master.key"})
	if !bytes.Equal(firstKey, secondKey) {
		t.Fatalf("startup block overwrote existing valid master key")
	}
}

func TestInstallScriptProvisioningFailureDoesNotLaunch(t *testing.T) {
	t.Parallel()

	t.Run("openssl failure", func(t *testing.T) {
		t.Parallel()

		f := newInstallFixture(t, hostArchiveName(t, "v0.0.1-test"), false)
		installDir := filepath.Join(f.root, "bin")
		out, err := f.runInstall(installDir, installDir+":"+f.basePath, "")
		if err != nil {
			t.Fatalf("install.sh failed: %v\n%s", err, out)
		}
		_, block := extractStartupBlock(t, out)

		failBin := filepath.Join(f.root, "fail-bin")
		if err := os.MkdirAll(failBin, 0o755); err != nil {
			t.Fatalf("mkdir failBin: %v", err)
		}
		if err := os.WriteFile(filepath.Join(failBin, "openssl"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
			t.Fatalf("write failing openssl stub: %v", err)
		}

		pathEnv := failBin + ":" + installDir + ":" + f.basePath
		if runOut, err := f.runShell(block, pathEnv); err == nil {
			t.Fatalf("expected startup block to fail when openssl fails:\n%s", runOut)
		}
		if _, err := os.Stat(f.launchRecord); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("onshelf must not launch after openssl failure, err=%v", err)
		}
		assertOnlyKeyEntries(t, filepath.Join(f.home, ".config", "onshelf"), nil)
	})

	t.Run("mkdir failure", func(t *testing.T) {
		t.Parallel()

		f := newInstallFixture(t, hostArchiveName(t, "v0.0.1-test"), false)
		installDir := filepath.Join(f.root, "bin")
		out, err := f.runInstall(installDir, installDir+":"+f.basePath, "")
		if err != nil {
			t.Fatalf("install.sh failed: %v\n%s", err, out)
		}
		_, block := extractStartupBlock(t, out)

		if err := os.WriteFile(filepath.Join(f.home, ".config"), []byte("not a dir"), 0o600); err != nil {
			t.Fatalf("write blocking .config file: %v", err)
		}

		pathEnv := installDir + ":" + f.basePath
		if runOut, err := f.runShell(block, pathEnv); err == nil {
			t.Fatalf("expected startup block to fail when mkdir fails:\n%s", runOut)
		}
		if _, err := os.Stat(f.launchRecord); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("onshelf must not launch after mkdir failure, err=%v", err)
		}
	})
}

func TestInstallScriptNoClobberRace(t *testing.T) {
	t.Parallel()

	f := newInstallFixture(t, hostArchiveName(t, "v0.0.1-test"), false)
	installDir := filepath.Join(f.root, "bin")
	out, err := f.runInstall(installDir, installDir+":"+f.basePath, "")
	if err != nil {
		t.Fatalf("install.sh failed: %v\n%s", err, out)
	}
	_, block := extractStartupBlock(t, out)

	winner := bytes.Repeat([]byte{0x5a}, 32)
	raceBin := filepath.Join(f.root, "race-bin")
	if err := os.MkdirAll(raceBin, 0o755); err != nil {
		t.Fatalf("mkdir raceBin: %v", err)
	}
	opensslStub := `#!/bin/sh
set -eu
out=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -out) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
winner="$HOME/.config/onshelf/master.key"
printf 'ZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZ' > "$winner"
chmod 600 "$winner"
printf 'YYYYYYYYYYYYYYYYYYYYYYYYYYYYYYYY' > "$out"
`
	if err := os.WriteFile(filepath.Join(raceBin, "openssl"), []byte(opensslStub), 0o755); err != nil {
		t.Fatalf("write racing openssl stub: %v", err)
	}

	pathEnv := raceBin + ":" + installDir + ":" + f.basePath
	if runOut, err := f.runShell(block, pathEnv); err != nil {
		t.Fatalf("startup block failed on concurrent key creation: %v\n%s", err, runOut)
	}
	kv := parseKV(t, f.launchRecord)
	gotKey := assertPrivateMasterKey(t, f.home, kv["DATA"], kv["KEY"])
	if !bytes.Equal(gotKey, winner) {
		t.Fatalf("master key overwritten during concurrent creation: got %x, want %x", gotKey, winner)
	}
	assertOnlyKeyEntries(t, filepath.Dir(kv["KEY"]), []string{"master.key"})
}

func TestInstallScriptOffPathQuotedExecutable(t *testing.T) {
	t.Parallel()

	f := newInstallFixture(t, hostArchiveName(t, "v0.0.1-test"), false)
	installDir := filepath.Join(f.root, "my bin", "o'shelf")

	out, err := f.runInstall(installDir, f.basePath, "")
	if err != nil {
		t.Fatalf("install.sh failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "http://localhost:8085") {
		t.Fatalf("expected localhost:8085 in output:\n%s", out)
	}
	f.assertTmpCleaned(t)

	exportLine, block := extractStartupBlock(t, out)
	if exportLine == "" {
		t.Fatalf("expected export PATH note when install dir is off PATH:\n%s", out)
	}

	resolved, err := f.runShell(exportLine+" && command -v onshelf", f.basePath)
	if err != nil {
		t.Fatalf("printed export PATH failed: %v\n%s", err, resolved)
	}
	wantExe := filepath.Join(installDir, "onshelf")
	if strings.TrimSpace(resolved) != wantExe {
		t.Fatalf("resolved onshelf = %q, want %q", strings.TrimSpace(resolved), wantExe)
	}

	if runOut, err := f.runShell(block, f.basePath); err != nil {
		t.Fatalf("startup block failed: %v\n%s", err, runOut)
	}
	kv := parseKV(t, f.launchRecord)
	if kv["EXE"] != wantExe {
		t.Fatalf("launched EXE = %q, want %q", kv["EXE"], wantExe)
	}
	assertPrivateMasterKey(t, f.home, kv["DATA"], kv["KEY"])
}

func TestInstallScriptChecksumMismatchCleansUp(t *testing.T) {
	t.Parallel()

	f := newInstallFixture(t, hostArchiveName(t, "v0.0.1-test"), true)
	installDir := filepath.Join(f.root, "bin")

	out, err := f.runInstall(installDir, f.basePath, "")
	if err == nil {
		t.Fatalf("expected checksum mismatch failure, got success:\n%s", out)
	}
	if !strings.Contains(out, "SHA-256 mismatch") {
		t.Fatalf("expected SHA-256 mismatch message, got:\n%s", out)
	}
	f.assertTmpCleaned(t)
	if _, err := os.Stat(filepath.Join(installDir, "onshelf")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected binary not to be installed on checksum mismatch, err=%v", err)
	}
}

func TestInstallScriptSignalsStopAndCleanUp(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		signal   string
		wantCode int
	}{
		{name: "INT", signal: "INT", wantCode: 130},
		{name: "TERM", signal: "TERM", wantCode: 143},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newInstallFixture(t, hostArchiveName(t, "v0.0.1-test"), false)
			installDir := filepath.Join(f.root, "bin")

			out, err := f.runInstall(installDir, f.basePath, tc.signal)
			if err == nil {
				t.Fatalf("expected nonzero exit on %s, got success:\n%s", tc.signal, out)
			}
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("expected *exec.ExitError, got %T: %v", err, err)
			}
			if exitErr.ExitCode() != tc.wantCode {
				t.Fatalf("exit code = %d, want %d\noutput:\n%s", exitErr.ExitCode(), tc.wantCode, out)
			}

			f.assertTmpCleaned(t)

			curlLog, err := os.ReadFile(f.curlLog)
			if err != nil {
				t.Fatalf("read curl log: %v", err)
			}
			if strings.Contains(string(curlLog), "SHA256SUMS") {
				t.Fatalf("installer continued to download SHA256SUMS after %s:\n%s", tc.signal, curlLog)
			}
			if _, err := os.Stat(filepath.Join(installDir, "onshelf")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("installer created binary after %s, err=%v", tc.signal, err)
			}
		})
	}
}

func installSHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func installWriteAssets(t *testing.T, f *installFixture, archiveFile string, archiveBytes []byte, sums string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.assetsDir, archiveFile), archiveBytes, 0o644); err != nil {
		t.Fatalf("write archive: %v", err)
	}
	if err := os.WriteFile(filepath.Join(f.assetsDir, "SHA256SUMS"), []byte(sums), 0o644); err != nil {
		t.Fatalf("write SHA256SUMS: %v", err)
	}
}

func installAssertExitCode(t *testing.T, err error, wantCode int, out string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected exit code %d, got success:\n%s", wantCode, out)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("expected *exec.ExitError, got %T: %v", err, err)
	}
	if exitErr.ExitCode() != wantCode {
		t.Fatalf("exit code = %d, want %d\noutput:\n%s", exitErr.ExitCode(), wantCode, out)
	}
}

func installAssertNoBinary(t *testing.T, installDir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(installDir, "onshelf")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no installed binary under %s, err=%v", installDir, err)
	}
}

func installStartupBlock(t *testing.T, f *installFixture) (string, string) {
	t.Helper()
	installDir := filepath.Join(f.root, "bin")
	out, err := f.runInstall(installDir, installDir+":"+f.basePath, "")
	if err != nil {
		t.Fatalf("install.sh failed: %v\n%s", err, out)
	}
	_, block := extractStartupBlock(t, out)
	return installDir, block
}

func installReadCurlLog(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read curl log: %v", err)
	}
	return string(data)
}

func TestInstallScriptLatestReleaseResolution(t *testing.T) {
	t.Parallel()

	const latestEndpoint = "https://github.com/jduncan-rva/onshelf/releases/latest"
	const tagBase = "https://github.com/jduncan-rva/onshelf/releases/tag/"
	const downloadBase = "https://github.com/jduncan-rva/onshelf/releases/download/v0.0.1-test/"

	cases := []struct {
		name       string
		latestURL  string
		latestExit string
		wantErr    string
	}{
		{name: "strips query and fragment", latestURL: tagBase + "v0.0.1-test?utm=1#top"},
		{name: "strips fragment", latestURL: tagBase + "v0.0.1-test#notes"},
		{name: "rejects non-tag redirect", latestURL: "https://github.com/jduncan-rva/onshelf/releases", wantErr: "unexpected release redirect URL"},
		{name: "rejects curl error", latestURL: tagBase + "v0.0.1-test", latestExit: "22", wantErr: "could not resolve latest release"},
		{name: "rejects empty tag", latestURL: tagBase, wantErr: "resolved release version is empty"},
		{name: "rejects tag stripped to empty", latestURL: tagBase + "?q=1", wantErr: "resolved release version is empty"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			archiveFile := hostArchiveName(t, "v0.0.1-test")
			f := newInstallFixture(t, archiveFile, false)
			installDir := filepath.Join(f.root, "bin")

			out, err := f.runInstallWith(installRunOptions{
				omitVersion: true,
				installDir:  installDir,
				pathEnv:     f.basePath,
				latestURL:   tc.latestURL,
				latestExit:  tc.latestExit,
			})

			curlLog := installReadCurlLog(t, f.curlLog)
			if !strings.Contains(curlLog, latestEndpoint) {
				t.Fatalf("expected curl to query %s, got:\n%s", latestEndpoint, curlLog)
			}

			if tc.wantErr != "" {
				if err == nil || !strings.Contains(out, tc.wantErr) {
					t.Fatalf("expected error containing %q, got err=%v\noutput:\n%s", tc.wantErr, err, out)
				}
				if strings.Contains(curlLog, "/releases/download/") {
					t.Fatalf("installer attempted download after failed resolution:\n%s", curlLog)
				}
				if _, statErr := os.Stat(installDir); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("expected INSTALL_DIR %s to remain untouched, err=%v", installDir, statErr)
				}
				return
			}

			if err != nil {
				t.Fatalf("install.sh failed: %v\n%s", err, out)
			}
			for _, wantURL := range []string{downloadBase + archiveFile, downloadBase + "SHA256SUMS"} {
				if !strings.Contains(curlLog, wantURL) {
					t.Fatalf("expected curl log to contain %s, got:\n%s", wantURL, curlLog)
				}
			}
			f.assertTmpCleaned(t)
			if _, statErr := os.Stat(filepath.Join(installDir, "onshelf")); statErr != nil {
				t.Fatalf("expected installed binary in %s: %v", installDir, statErr)
			}
		})
	}
}

func TestInstallScriptDefaultInstallDir(t *testing.T) {
	t.Parallel()

	t.Run("defaults to HOME/.local/bin", func(t *testing.T) {
		t.Parallel()

		f := newInstallFixture(t, hostArchiveName(t, "v0.0.1-test"), false)
		out, err := f.runInstallWith(installRunOptions{
			version: "v0.0.1-test",
			omitDir: true,
			pathEnv: f.basePath,
		})
		if err != nil {
			t.Fatalf("install.sh failed: %v\n%s", err, out)
		}
		f.assertTmpCleaned(t)

		wantBin := filepath.Join(f.home, ".local", "bin", "onshelf")
		info, err := os.Stat(wantBin)
		if err != nil {
			t.Fatalf("expected default binary at %s: %v", wantBin, err)
		}
		if info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("expected %s to be executable, mode=%v", wantBin, info.Mode())
		}
		if !strings.Contains(out, wantBin) {
			t.Fatalf("expected output to reference %s:\n%s", wantBin, out)
		}
	})

	t.Run("fails when HOME is unset", func(t *testing.T) {
		t.Parallel()

		f := newInstallFixture(t, hostArchiveName(t, "v0.0.1-test"), false)
		out, err := f.runInstallWith(installRunOptions{
			version:  "v0.0.1-test",
			omitDir:  true,
			omitHome: true,
			pathEnv:  f.basePath,
		})
		if err == nil || !strings.Contains(out, "HOME is not set") {
			t.Fatalf("expected HOME-unset error, got err=%v\noutput:\n%s", err, out)
		}
		if _, statErr := os.Stat(f.curlLog); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("installer invoked curl despite unset HOME, err=%v", statErr)
		}
		entries, err := os.ReadDir(f.tmpRoot)
		if err != nil {
			t.Fatalf("readdir %s: %v", f.tmpRoot, err)
		}
		if len(entries) != 0 {
			t.Fatalf("expected empty TMPDIR %s, found %v", f.tmpRoot, entries)
		}
	})
}

func TestInstallScriptBinaryModeChecksum(t *testing.T) {
	t.Parallel()

	archiveFile := hostArchiveName(t, "v0.0.1-test")
	f := newInstallFixture(t, archiveFile, false)
	archiveBytes, err := os.ReadFile(filepath.Join(f.assetsDir, archiveFile))
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}
	installWriteAssets(t, f, archiveFile, archiveBytes, fmt.Sprintf("%s *%s\n", installSHA256Hex(archiveBytes), archiveFile))

	installDir := filepath.Join(f.root, "bin")
	out, err := f.runInstall(installDir, f.basePath, "")
	if err != nil {
		t.Fatalf("install.sh failed on binary-mode checksum: %v\n%s", err, out)
	}
	f.assertTmpCleaned(t)
	if _, err := os.Stat(filepath.Join(installDir, "onshelf")); err != nil {
		t.Fatalf("expected installed binary: %v", err)
	}
}

func TestInstallScriptFailureCleanup(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		sumsFail       string
		prepareAssets  func(t *testing.T, f *installFixture, archiveFile string)
		wantErr        string
		wantArchiveLog bool
	}{
		{
			name:           "SHA256SUMS download failure",
			sumsFail:       "22",
			wantErr:        "failed to download",
			wantArchiveLog: true,
		},
		{
			name: "missing checksum entry",
			prepareAssets: func(t *testing.T, f *installFixture, archiveFile string) {
				sums := fmt.Sprintf("%s  onshelf-v0.0.1-test-other.tar.gz\n", strings.Repeat("a", 64))
				if err := os.WriteFile(filepath.Join(f.assetsDir, "SHA256SUMS"), []byte(sums), 0o644); err != nil {
					t.Fatalf("write SHA256SUMS: %v", err)
				}
			},
			wantErr: "not found in SHA256SUMS",
		},
		{
			name: "corrupt archive extraction",
			prepareAssets: func(t *testing.T, f *installFixture, archiveFile string) {
				corrupt := []byte("not a valid gzip archive")
				installWriteAssets(t, f, archiveFile, corrupt, fmt.Sprintf("%s  %s\n", installSHA256Hex(corrupt), archiveFile))
			},
			wantErr: "failed to extract",
		},
		{
			name: "archive omitting onshelf",
			prepareAssets: func(t *testing.T, f *installFixture, archiveFile string) {
				archive := buildTarGz(t, "README.txt", []byte("no binary here"), 0o644)
				installWriteAssets(t, f, archiveFile, archive, fmt.Sprintf("%s  %s\n", installSHA256Hex(archive), archiveFile))
			},
			wantErr: "did not contain onshelf",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			archiveFile := hostArchiveName(t, "v0.0.1-test")
			f := newInstallFixture(t, archiveFile, false)
			if tc.prepareAssets != nil {
				tc.prepareAssets(t, f, archiveFile)
			}
			installDir := filepath.Join(f.root, "bin")

			out, err := f.runInstallWith(installRunOptions{
				version:    "v0.0.1-test",
				installDir: installDir,
				pathEnv:    f.basePath,
				sumsFail:   tc.sumsFail,
			})
			if err == nil || !strings.Contains(out, tc.wantErr) {
				t.Fatalf("expected error containing %q, got err=%v\noutput:\n%s", tc.wantErr, err, out)
			}
			if tc.wantArchiveLog {
				curlLog := installReadCurlLog(t, f.curlLog)
				if !strings.Contains(curlLog, archiveFile) || !strings.Contains(curlLog, "SHA256SUMS") {
					t.Fatalf("expected both archive and SHA256SUMS in curl log:\n%s", curlLog)
				}
			}
			f.assertTmpCleaned(t)
			installAssertNoBinary(t, installDir)
		})
	}
}

func TestInstallScriptKeyGuardDanglingSymlink(t *testing.T) {
	t.Parallel()

	f := newInstallFixture(t, hostArchiveName(t, "v0.0.1-test"), false)
	installDir, block := installStartupBlock(t, f)

	keyDir := filepath.Join(f.home, ".config", "onshelf")
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		t.Fatalf("mkdir keyDir: %v", err)
	}
	keyPath := filepath.Join(keyDir, "master.key")
	danglingTarget := filepath.Join(f.root, "missing-target")
	if err := os.Symlink(danglingTarget, keyPath); err != nil {
		t.Fatalf("create dangling symlink: %v", err)
	}

	failBin := filepath.Join(f.root, "fail-bin")
	if err := os.MkdirAll(failBin, 0o755); err != nil {
		t.Fatalf("mkdir failBin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(failBin, "openssl"), []byte("#!/bin/sh\necho openssl-called >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatalf("write openssl guard stub: %v", err)
	}

	pathEnv := failBin + ":" + installDir + ":" + f.basePath
	if runOut, err := f.runShell(block, pathEnv); err != nil {
		t.Fatalf("startup block failed on dangling symlink: %v\n%s", err, runOut)
	}

	info, err := os.Lstat(keyPath)
	if err != nil {
		t.Fatalf("lstat master.key: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected master.key to remain a symlink, mode=%v", info.Mode())
	}
	gotTarget, err := os.Readlink(keyPath)
	if err != nil {
		t.Fatalf("readlink master.key: %v", err)
	}
	if gotTarget != danglingTarget {
		t.Fatalf("symlink target = %q, want %q", gotTarget, danglingTarget)
	}
	assertOnlyKeyEntries(t, keyDir, []string{"master.key"})

	kv := parseKV(t, f.launchRecord)
	if kv["KEY"] != keyPath {
		t.Fatalf("ONSHELF_MASTER_KEY_FILE = %q, want %q", kv["KEY"], keyPath)
	}
}

func TestInstallScriptKeyProvisioningSignals(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		signal   string
		wantCode int
	}{
		{name: "INT", signal: "INT", wantCode: 130},
		{name: "TERM", signal: "TERM", wantCode: 143},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newInstallFixture(t, hostArchiveName(t, "v0.0.1-test"), false)
			installDir, block := installStartupBlock(t, f)

			sigBin := filepath.Join(f.root, "sig-bin")
			if err := os.MkdirAll(sigBin, 0o755); err != nil {
				t.Fatalf("mkdir sigBin: %v", err)
			}
			opensslStub := `#!/bin/sh
set -eu
out=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -out) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
printf 'partial' > "$out"
printf '%s' "$out" > "$TEST_KEY_TMP_RECORD"
kill "-$TEST_SIGNAL" "$PPID"
exit 0
`
			if err := os.WriteFile(filepath.Join(sigBin, "openssl"), []byte(opensslStub), 0o755); err != nil {
				t.Fatalf("write signaling openssl stub: %v", err)
			}

			keyTmpRecord := filepath.Join(f.root, "key-tmp.txt")
			pathEnv := sigBin + ":" + installDir + ":" + f.basePath
			out, err := f.runShell(block, pathEnv, "TEST_KEY_TMP_RECORD="+keyTmpRecord, "TEST_SIGNAL="+tc.signal)
			installAssertExitCode(t, err, tc.wantCode, out)

			recorded, err := os.ReadFile(keyTmpRecord)
			if err != nil {
				t.Fatalf("read recorded temp key path: %v", err)
			}
			tmpKey := strings.TrimSpace(string(recorded))
			if tmpKey == "" {
				t.Fatalf("recorded temp key path is empty")
			}
			if _, err := os.Lstat(tmpKey); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected temp key %s to be deleted on %s, err=%v", tmpKey, tc.signal, err)
			}

			assertOnlyKeyEntries(t, filepath.Join(f.home, ".config", "onshelf"), nil)
			if _, err := os.Stat(f.launchRecord); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("onshelf must not launch after %s during key provisioning, err=%v", tc.signal, err)
			}
		})
	}
}

const unixInstallCommand = "curl -fsSL https://onshelf.cc/install.sh | sh"

// unixStartupBlock returns the unescaped Unix quick-install code block from a page.
func unixStartupBlock(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	const open, closing = `<pre class="code-block"><code>`, `</code></pre>`
	rest := string(raw)
	for {
		i := strings.Index(rest, open)
		if i < 0 {
			t.Fatalf("%s: no Unix install code block containing %q", path, unixInstallCommand)
		}
		rest = rest[i+len(open):]
		j := strings.Index(rest, closing)
		if j < 0 {
			t.Fatalf("%s: unterminated code block", path)
		}
		block := html.UnescapeString(rest[:j])
		if strings.Contains(block, unixInstallCommand) {
			return block
		}
		rest = rest[j+len(closing):]
	}
}

// startupCommandLines returns the trimmed lines from the key-provisioning
// subshell onward. The final run command is normalized away because install.sh
// emits a bare `onshelf` when its directory is on PATH, while the docs show the
// default install path.
func startupCommandLines(t *testing.T, block string) string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(block), "\n")
	start := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "(" {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("startup block has no key provisioning subshell:\n%s", block)
	}
	lines = lines[start:]
	const envPrefix = `ONSHELF_DATA_DIR="$HOME/.onshelf" ONSHELF_MASTER_KEY_FILE="$HOME/.config/onshelf/master.key"`
	last := strings.TrimSpace(lines[len(lines)-1])
	if !strings.HasPrefix(last, envPrefix) {
		t.Fatalf("startup block must end with the ONSHELF_* run line:\n%s", block)
	}
	lines[len(lines)-1] = envPrefix
	for i, line := range lines {
		lines[i] = strings.TrimSpace(line)
	}
	return strings.Join(lines, "\n")
}

func TestUnixQuickInstallDocsMatchInstallerStartup(t *testing.T) {
	t.Parallel()

	f := newInstallFixture(t, hostArchiveName(t, "v0.0.1-test"), false)
	_, installed := installStartupBlock(t, f)
	want := startupCommandLines(t, installed)

	pages := []string{
		"../../public/index.html",
		"../../public/docs/self-hosting/index.html",
	}
	for _, page := range pages {
		t.Run(page, func(t *testing.T) {
			t.Parallel()

			if got := startupCommandLines(t, unixStartupBlock(t, page)); got != want {
				t.Fatalf("quick-install block diverges from install.sh startup block\nwant:\n%s\n\ngot:\n%s", want, got)
			}
		})
	}
}
