package deploy_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func untarGz(t *testing.T, data []byte) map[string]string {
	t.Helper()
	gr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	tr := tar.NewReader(gr)
	files := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return files
		}
		if err != nil {
			t.Fatalf("untar: %v", err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files[strings.TrimPrefix(hdr.Name, "./")] = string(body)
	}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func writeShim(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/usr/bin/env bash\nset -euo pipefail\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestSignMacOSReleaseSignsNotarizesAndReplacesDarwinAssets(t *testing.T) {
	t.Parallel()
	const version = "v2026.12.24-abc1234"
	darwinAMD := "onshelf-" + version + "-darwin-amd64.tar.gz"
	darwinARM := "onshelf-" + version + "-darwin-arm64.tar.gz"
	linuxAMD := "onshelf-" + version + "-linux-amd64.tar.gz"
	windows := "onshelf-" + version + "-windows-amd64.tar.gz"

	linuxTar := tarGz(t, tarEntry{"onshelf", []byte("linux-bin")})
	windowsTar := tarGz(t, tarEntry{"onshelf.exe", []byte("windows-bin")})
	meta, _ := json.Marshal(map[string]string{"version": version, "commit": "abc1234"})
	bundle := tarGz(t,
		tarEntry{darwinAMD, tarGz(t, tarEntry{"onshelf", []byte("darwin-amd64-bin")})},
		tarEntry{darwinARM, tarGz(t, tarEntry{"onshelf", []byte("darwin-arm64-bin")})},
		tarEntry{linuxAMD, linuxTar},
		tarEntry{windows, windowsTar},
		tarEntry{"SHA256SUMS", []byte("stale\n")},
		tarEntry{"metadata.json", meta},
	)
	bundleSHA := sha256Hex(bundle)

	dir := t.TempDir()
	secretsDir := filepath.Join(dir, "secrets")
	shimBin := filepath.Join(dir, "bin")
	for _, d := range []string{secretsDir, shimBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const p8 = "-----BEGIN PRIVATE KEY-----\nfake\n-----END PRIVATE KEY-----\n"
	asc, _ := json.Marshal(map[string]string{"team_id": "TEAM", "key_id": "KEY123", "issuer_id": "issuer-uuid", "key_p8_b64": base64.StdEncoding.EncodeToString([]byte(p8))})
	for name, body := range map[string][]byte{"onshelf-github-release-token": []byte("ghp_test\n"), "apple-asc-api": asc} {
		if err := os.WriteFile(filepath.Join(secretsDir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	callLog := filepath.Join(dir, "calls.log")
	keyPathLog := filepath.Join(dir, "p8-path")
	keychainExec := filepath.Join(dir, "apple-keychain-exec")
	writeShim(t, keychainExec, `echo "keychain-exec $1" >> "`+callLog+`"
[ "$1" = "--" ] && shift
export APPLE_KEYCHAIN_PATH=/tmp/test.keychain-db APPLE_SIGNING_IDENTITY=0123456789ABCDEF0123456789ABCDEF01234567
exec "$@"
`)
	// Signing appends a marker so the repacked archive proves it holds the signed binary.
	writeShim(t, filepath.Join(shimBin, "codesign"), `echo "codesign $*" >> "`+callLog+`"
case " $* " in *" --sign "*) printf -- '-signed' >> "${!#}" ;; esac
`)
	writeShim(t, filepath.Join(shimBin, "ditto"), `echo "ditto $*" >> "`+callLog+`"
cp "${@: -2:1}" "${!#}"
`)
	writeShim(t, filepath.Join(shimBin, "xcrun"), `echo "xcrun $*" >> "`+callLog+`"
while [ "$1" != "--key" ]; do shift; done
printf '%s' "$2" > "`+keyPathLog+`"
diff -q "$2" - <<<"$EXPECT_P8" >/dev/null || { echo "bad p8" >&2; exit 1; }
printf '{"id":"sub-1","status":"%s"}\n' "$NOTARY_STATUS"
`)

	var mu sync.Mutex
	var deleted []string
	uploads := map[string][]byte{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/artifacts/bin.tar.gz":
			_, _ = w.Write(bundle)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/jduncan-rva/onshelf/releases/tags/"+version:
			assets, _ := json.Marshal(map[string]any{"id": 42, "assets": []map[string]any{
				{"id": 11, "name": darwinAMD}, {"id": 12, "name": darwinARM},
				{"id": 13, "name": linuxAMD}, {"id": 14, "name": windows}, {"id": 15, "name": "SHA256SUMS"},
			}})
			_, _ = w.Write(assets)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/repos/jduncan-rva/onshelf/releases/assets/"):
			deleted = append(deleted, filepath.Base(r.URL.Path))
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/jduncan-rva/onshelf/releases/42/assets":
			body, _ := io.ReadAll(r.Body)
			uploads[r.URL.Query().Get("name")] = body
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.String(), http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	run := func(wantSHA, notaryStatus string) (int, string) {
		_ = os.Remove(callLog)
		outputs, _ := json.Marshal(map[string]any{
			"onshelf-binaries": map[string]string{"download_path": "/artifacts/bin.tar.gz", "sha256": wantSHA},
		})
		cmd := exec.Command("bash", "./sign-macos-release.sh")
		cmd.Env = []string{
			"HOME=" + dir,
			"PATH=" + shimBin + ":/usr/bin:/bin",
			"WEDGWOOD_RELEASE_OUTPUTS=" + string(outputs),
			"WEDGWOOD_API_URL=" + srv.URL,
			"WEDGWOOD_POD_TOKEN=pod-tok",
			"WEDGWOOD_SECRETS_DIR=" + secretsDir,
			"ONSHELF_GITHUB_API_URL=" + srv.URL,
			"ONSHELF_GITHUB_UPLOAD_URL=" + srv.URL,
			"ONSHELF_APPLE_KEYCHAIN_EXEC=" + keychainExec,
			"NOTARY_STATUS=" + notaryStatus,
			"EXPECT_P8=" + strings.TrimSuffix(p8, "\n"),
		}
		out, err := cmd.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), string(out)
		} else if err != nil {
			t.Fatalf("exec sign-macos-release.sh: %v", err)
		}
		return 0, string(out)
	}

	code, out := run(strings.Repeat("0", 64), "Accepted")
	if code == 0 || !strings.Contains(out, "SHA-256 mismatch") {
		t.Fatalf("expected SHA mismatch failure, code=%d out=%s", code, out)
	}
	if _, err := os.Stat(callLog); !os.IsNotExist(err) {
		t.Fatalf("nothing may be signed on SHA mismatch")
	}

	code, out = run(bundleSHA, "Invalid")
	if code == 0 || !strings.Contains(out, "Invalid, not Accepted") {
		t.Fatalf("expected notarization failure, code=%d out=%s", code, out)
	}
	if len(uploads) != 0 || len(deleted) != 0 {
		t.Fatalf("rejected notarization must not touch the release: uploads=%v deleted=%v", uploads, deleted)
	}

	code, out = run(bundleSHA, "Accepted")
	if code != 0 {
		t.Fatalf("sign run failed code=%d out=%s", code, out)
	}
	calls, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"codesign --force --sign 0123456789ABCDEF0123456789ABCDEF01234567 --keychain /tmp/test.keychain-db --options runtime --timestamp ",
		"xcrun notarytool submit ",
		"--key-id KEY123 --issuer issuer-uuid --wait --output-format json",
	} {
		if n := strings.Count(string(calls), want); n != 2 {
			t.Fatalf("want %q once per darwin binary, got %d:\n%s", want, n, calls)
		}
	}
	if n := strings.Count(string(calls), "keychain-exec --\n"); n != 2 {
		t.Fatalf("codesign must run under apple-keychain-exec for both binaries, got %d", n)
	}

	p8Path, err := os.ReadFile(keyPathLog)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(string(p8Path)); !os.IsNotExist(err) {
		t.Fatalf("decoded p8 %s must be removed on exit", p8Path)
	}

	sort.Strings(deleted)
	if strings.Join(deleted, ",") != "11,12,15" {
		t.Fatalf("only darwin assets and SHA256SUMS may be replaced, deleted %v", deleted)
	}
	if len(uploads) != 3 || uploads[linuxAMD] != nil || uploads[windows] != nil {
		t.Fatalf("expected only darwin tarballs and SHA256SUMS uploaded, got %d uploads", len(uploads))
	}
	wantSums := ""
	for _, name := range []string{darwinAMD, darwinARM, linuxAMD, windows} {
		body := map[string][]byte{linuxAMD: linuxTar, windows: windowsTar}[name]
		if body == nil {
			body = uploads[name]
			arch := strings.TrimSuffix(strings.TrimPrefix(name, "onshelf-"+version+"-darwin-"), ".tar.gz")
			files := untarGz(t, body)
			if len(files) != 1 || files["onshelf"] != "darwin-"+arch+"-bin-signed" {
				t.Fatalf("%s must contain only the signed onshelf binary, got %v", name, files)
			}
		}
		wantSums += sha256Hex(body) + "  " + name + "\n"
	}
	if got := string(uploads["SHA256SUMS"]); got != wantSums {
		t.Fatalf("SHA256SUMS mismatch:\ngot:\n%s\nwant:\n%s", got, wantSums)
	}
}

type signMacOSFixture struct {
	version        string
	darwinAMD      string
	darwinARM      string
	dir            string
	secretsDir     string
	ascFile        string
	shimBin        string
	callLog        string
	keychainExec   string
	bundle         []byte
	bundleSHA      string
	srv            *httptest.Server
	mu             sync.Mutex
	lookupStatus   int
	bundleGets     int
	releaseLookups int
	deleted        []string
	uploads        map[string][]byte
}

func newSignMacOSFixture(t *testing.T, omitEntries ...string) *signMacOSFixture {
	t.Helper()
	const (
		version = "v2026.12.24-abc1234"
		p8      = "-----BEGIN PRIVATE KEY-----\nfake\n-----END PRIVATE KEY-----\n"
	)
	omit := map[string]bool{}
	for _, name := range omitEntries {
		omit[name] = true
	}
	darwinAMD := "onshelf-" + version + "-darwin-amd64.tar.gz"
	darwinARM := "onshelf-" + version + "-darwin-arm64.tar.gz"
	linuxAMD := "onshelf-" + version + "-linux-amd64.tar.gz"
	meta, _ := json.Marshal(map[string]string{"version": version, "commit": "abc1234"})
	all := []tarEntry{
		{darwinAMD, tarGz(t, tarEntry{"onshelf", []byte("darwin-amd64-bin")})},
		{darwinARM, tarGz(t, tarEntry{"onshelf", []byte("darwin-arm64-bin")})},
		{linuxAMD, tarGz(t, tarEntry{"onshelf", []byte("linux-bin")})},
		{"SHA256SUMS", []byte("stale\n")},
		{"metadata.json", meta},
	}
	var entries []tarEntry
	for _, e := range all {
		if !omit[e.name] {
			entries = append(entries, e)
		}
	}
	bundle := tarGz(t, entries...)

	dir := t.TempDir()
	secretsDir := filepath.Join(dir, "secrets")
	shimBin := filepath.Join(dir, "bin")
	for _, d := range []string{secretsDir, shimBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ascFile := filepath.Join(secretsDir, "apple-asc-api")
	asc, _ := json.Marshal(map[string]string{
		"team_id":    "TEAM",
		"key_id":     "KEY123",
		"issuer_id":  "issuer-uuid",
		"key_p8_b64": base64.StdEncoding.EncodeToString([]byte(p8)),
	})
	if err := os.WriteFile(filepath.Join(secretsDir, "onshelf-github-release-token"), []byte("ghp_test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ascFile, asc, 0o600); err != nil {
		t.Fatal(err)
	}

	callLog := filepath.Join(dir, "calls.log")
	keychainExec := filepath.Join(dir, "apple-keychain-exec")
	writeShim(t, keychainExec, `echo "keychain-exec $1" >> "`+callLog+`"
[ "$1" = "--" ] && shift
export APPLE_KEYCHAIN_PATH=/tmp/test.keychain-db APPLE_SIGNING_IDENTITY=0123456789ABCDEF0123456789ABCDEF01234567
exec "$@"
`)
	writeShim(t, filepath.Join(shimBin, "codesign"), `echo "codesign $*" >> "`+callLog+`"`)
	writeShim(t, filepath.Join(shimBin, "ditto"), `echo "ditto $*" >> "`+callLog+`"
cp "${@: -2:1}" "${!#}"
`)
	writeShim(t, filepath.Join(shimBin, "xcrun"), `echo "xcrun $*" >> "`+callLog+`"
printf '{"id":"sub-1","status":"Accepted"}\n'
`)

	f := &signMacOSFixture{
		version:      version,
		darwinAMD:    darwinAMD,
		darwinARM:    darwinARM,
		dir:          dir,
		secretsDir:   secretsDir,
		ascFile:      ascFile,
		shimBin:      shimBin,
		callLog:      callLog,
		keychainExec: keychainExec,
		bundle:       bundle,
		bundleSHA:    sha256Hex(bundle),
		lookupStatus: http.StatusOK,
		uploads:      map[string][]byte{},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *signMacOSFixture) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/artifacts/bin.tar.gz":
		f.bundleGets++
		_, _ = w.Write(f.bundle)
	case r.Method == http.MethodGet && r.URL.Path == "/repos/jduncan-rva/onshelf/releases/tags/"+f.version:
		f.releaseLookups++
		w.WriteHeader(f.lookupStatus)
		if f.lookupStatus == http.StatusOK {
			assets, _ := json.Marshal(map[string]any{"id": 42, "assets": []map[string]any{
				{"id": 11, "name": f.darwinAMD}, {"id": 12, "name": f.darwinARM}, {"id": 15, "name": "SHA256SUMS"},
			}})
			_, _ = w.Write(assets)
		} else {
			_, _ = w.Write([]byte(`{"message":"lookup error"}`))
		}
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/repos/jduncan-rva/onshelf/releases/assets/"):
		f.deleted = append(f.deleted, filepath.Base(r.URL.Path))
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && r.URL.Path == "/repos/jduncan-rva/onshelf/releases/42/assets":
		body, _ := io.ReadAll(r.Body)
		f.uploads[r.URL.Query().Get("name")] = body
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.String(), http.StatusNotFound)
	}
}

func (f *signMacOSFixture) run(t *testing.T) (int, string) {
	t.Helper()
	outputs, _ := json.Marshal(map[string]any{
		"onshelf-binaries": map[string]string{"download_path": "/artifacts/bin.tar.gz", "sha256": f.bundleSHA},
	})
	cmd := exec.Command("bash", "./sign-macos-release.sh")
	cmd.Env = []string{
		"HOME=" + f.dir,
		"PATH=" + f.shimBin + ":/usr/bin:/bin",
		"WEDGWOOD_RELEASE_OUTPUTS=" + string(outputs),
		"WEDGWOOD_API_URL=" + f.srv.URL,
		"WEDGWOOD_POD_TOKEN=pod-tok",
		"WEDGWOOD_SECRETS_DIR=" + f.secretsDir,
		"ONSHELF_GITHUB_API_URL=" + f.srv.URL,
		"ONSHELF_GITHUB_UPLOAD_URL=" + f.srv.URL,
		"ONSHELF_APPLE_KEYCHAIN_EXEC=" + f.keychainExec,
	}
	out, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), string(out)
	} else if err != nil {
		t.Fatalf("exec sign-macos-release.sh: %v", err)
	}
	return 0, string(out)
}

func (f *signMacOSFixture) assertNoSigning(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(f.callLog); !os.IsNotExist(err) {
		calls, _ := os.ReadFile(f.callLog)
		t.Fatalf("signing must not run, got:\n%s", calls)
	}
}

func (f *signMacOSFixture) assertNoReleaseMutations(t *testing.T) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.deleted) != 0 || len(f.uploads) != 0 {
		t.Fatalf("release must not be mutated: deleted=%v uploads=%d", f.deleted, len(f.uploads))
	}
}

func TestSignMacOSReleaseFailClosed(t *testing.T) {
	t.Parallel()

	t.Run("lookup release non-200", func(t *testing.T) {
		t.Parallel()
		for _, status := range []int{http.StatusNotFound, http.StatusInternalServerError} {
			f := newSignMacOSFixture(t)
			f.lookupStatus = status
			code, out := f.run(t)
			assertFailedWith(t, code, out, "lookup release", "publish must run first", fmt.Sprintf("HTTP %d", status))
			f.assertNoReleaseMutations(t)
		}
	})

	t.Run("missing darwin-amd64 tarball", func(t *testing.T) {
		t.Parallel()
		const name = "onshelf-v2026.12.24-abc1234-darwin-amd64.tar.gz"
		f := newSignMacOSFixture(t, name)
		code, out := f.run(t)
		assertFailedWith(t, code, out, name+" missing from binaries bundle")
		f.assertNoSigning(t)
		f.assertNoReleaseMutations(t)
		if f.releaseLookups != 0 {
			t.Fatalf("must not look up release when darwin tarball missing, got %d", f.releaseLookups)
		}
	})

	t.Run("missing darwin-arm64 tarball", func(t *testing.T) {
		t.Parallel()
		const name = "onshelf-v2026.12.24-abc1234-darwin-arm64.tar.gz"
		f := newSignMacOSFixture(t, name)
		code, out := f.run(t)
		assertFailedWith(t, code, out, name+" missing from binaries bundle")
		f.assertNoReleaseMutations(t)
		if f.releaseLookups != 0 {
			t.Fatalf("must not look up release when darwin tarball missing, got %d", f.releaseLookups)
		}
	})

	t.Run("invalid key_p8_b64", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name string
			asc  map[string]string
		}{
			{"bad base64", map[string]string{"team_id": "TEAM", "key_id": "KEY123", "issuer_id": "issuer-uuid", "key_p8_b64": "!!!not-base64!!!"}},
			{"missing field", map[string]string{"team_id": "TEAM", "key_id": "KEY123", "issuer_id": "issuer-uuid"}},
			{"empty string", map[string]string{"team_id": "TEAM", "key_id": "KEY123", "issuer_id": "issuer-uuid", "key_p8_b64": ""}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f := newSignMacOSFixture(t)
				b, _ := json.Marshal(tc.asc)
				if err := os.WriteFile(f.ascFile, b, 0o600); err != nil {
					t.Fatal(err)
				}
				code, out := f.run(t)
				assertFailedWith(t, code, out, "key_p8_b64")
				f.assertNoSigning(t)
				f.assertNoReleaseMutations(t)
				if f.bundleGets != 0 || f.releaseLookups != 0 {
					t.Fatalf("must not download bundle or call GitHub on invalid key_p8_b64: bundle=%d lookup=%d",
						f.bundleGets, f.releaseLookups)
				}
			})
		}
	})
}
