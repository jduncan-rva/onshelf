package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

var legacyKeyFiles = []string{"audiobookshelf.key", "llm.key", "embeddings.key", "reranker.key"}

// seedLegacyDataDir creates a data directory with a database holding
// ciphertext sealed under the removed per-purpose key files, plus those files.
func seedLegacyDataDir(t *testing.T) string {
	t.Helper()
	dataDir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Open(filepath.Join(dataDir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	admin, err := auth.NewStore(conn).SetupAdmin(ctx, "admin@example.test", "Admin", "password123")
	if err != nil {
		t.Fatal(err)
	}
	legacy := bytes.Repeat([]byte{0xEE}, 44)
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO audiobookshelf_connections (user_id, server_url, encrypted_token, last_sync_at, last_error, created_at, updated_at) VALUES (?, 'https://abs.example.test', ?, NULL, '', 1, 1)`, []any{admin.ID, legacy}},
		{`INSERT INTO household_llm_settings (id, enabled, base_url, model_id, encrypted_api_key, updated_at) VALUES (1, 1, 'http://127.0.0.1:1/v1', 'm', ?, 1)`, []any{legacy}},
		{`INSERT INTO household_embedding_settings (id, enabled, base_url, model_id, encrypted_api_key, updated_at) VALUES (1, 0, '', '', ?, 1)`, []any{legacy}},
		{`INSERT INTO household_reranker_settings (id, enabled, base_url, model_id, encrypted_api_key, updated_at) VALUES (1, 0, '', '', ?, 1)`, []any{legacy}},
	} {
		if _, err := conn.ExecContext(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed %q: %v", stmt.sql, err)
		}
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	for i, name := range legacyKeyFiles {
		if err := os.WriteFile(filepath.Join(dataDir, name), bytes.Repeat([]byte{byte(i + 1)}, 32), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dataDir
}

// snapshotDir maps each path under root to its mode, mtime and content hash.
func snapshotDir(t *testing.T, root string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		entry := fmt.Sprintf("%v %d", info.Mode(), info.ModTime().UnixNano())
		if !d.IsDir() {
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			entry += fmt.Sprintf(" %x", sha256.Sum256(raw))
		}
		snap[path] = entry
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// cliEnv returns a minimal environment without any inherited master key.
func cliEnv(extra ...string) []string {
	return append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "ONSHELF_DISABLE_ENRICHMENT=1"}, extra...)
}

func TestServeMasterKeyRejectedBeforeTouchingDataDir(t *testing.T) {
	t.Parallel()
	bin := onshelfBinary(t)
	dataDir := seedLegacyDataDir(t)
	secret := bytes.Repeat([]byte{0x7C}, 32)
	secretB64 := base64.StdEncoding.EncodeToString(secret)
	outside := t.TempDir()
	shortFile := filepath.Join(outside, "short.key")
	if err := os.WriteFile(shortFile, secret[:20], 0o600); err != nil {
		t.Fatal(err)
	}
	goodFile := filepath.Join(outside, "good.key")
	if err := os.WriteFile(goodFile, secret, 0o600); err != nil {
		t.Fatal(err)
	}
	missingDir := filepath.Join(t.TempDir(), "never-created")
	before := snapshotDir(t, dataDir)

	cases := []struct {
		name    string
		dataDir string
		env     []string
		want    string
	}{
		{"missing", dataDir, nil, "master key is required"},
		{"missing with absent data dir", missingDir, nil, "master key is required"},
		{"dual", dataDir, []string{"ONSHELF_MASTER_KEY_FILE=" + goodFile, "ONSHELF_MASTER_KEY_BASE64=" + secretB64}, "set exactly one"},
		{"malformed base64", dataDir, []string{"ONSHELF_MASTER_KEY_BASE64=" + secretB64[:40] + "%%%%"}, "not valid standard Base64"},
		{"wrong-length base64", dataDir, []string{"ONSHELF_MASTER_KEY_BASE64=" + base64.StdEncoding.EncodeToString(secret[:31])}, "got 31"},
		{"short file", dataDir, []string{"ONSHELF_MASTER_KEY_FILE=" + shortFile}, "got 20"},
		{"unreadable file", dataDir, []string{"ONSHELF_MASTER_KEY_FILE=" + filepath.Join(outside, "absent.key")}, "open key file"},
		{"file inside data dir", dataDir, []string{"ONSHELF_MASTER_KEY_FILE=" + filepath.Join(dataDir, "llm.key")}, "outside ONSHELF_DATA_DIR"},
	}
	for _, tc := range cases {
		for _, args := range [][]string{{"serve"}, nil} {
			name := tc.name + " explicit"
			if args == nil {
				name = tc.name + " implicit"
			}
			t.Run(name, func(t *testing.T) {
				addr := freeAddr(t)
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, bin, args...)
				cmd.Env = cliEnv(append([]string{"ONSHELF_DATA_DIR=" + tc.dataDir, "ONSHELF_ADDR=" + addr}, tc.env...)...)
				out, err := cmd.CombinedOutput()
				if err == nil || ctx.Err() != nil {
					t.Fatalf("serve must exit non-zero promptly: err=%v ctx=%v out=%s", err, ctx.Err(), out)
				}
				msg := string(out)
				if !strings.Contains(msg, "load master key") || !strings.Contains(msg, tc.want) {
					t.Fatalf("output %q missing %q", msg, tc.want)
				}
				if strings.Contains(msg, secretB64[:16]) || bytes.Contains(out, secret[:8]) || strings.Contains(msg, "listening") {
					t.Fatalf("output leaked key material or reached listen: %q", msg)
				}
			})
		}
	}
	if after := snapshotDir(t, dataDir); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("data dir changed on rejected startup:\nbefore %v\nafter  %v", before, after)
	}
	if _, err := os.Stat(missingDir); !os.IsNotExist(err) {
		t.Fatalf("rejected startup created the data dir: %v", err)
	}
}

func TestServeMasterKeyStartsExistingDatabaseWithLegacyCiphertext(t *testing.T) {
	t.Parallel()
	bin := onshelfBinary(t)
	raw := bytes.Repeat([]byte{0x11}, 32)
	keyFile := filepath.Join(t.TempDir(), "master.key")
	if err := os.WriteFile(keyFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	sources := map[string]string{
		"file":   "ONSHELF_MASTER_KEY_FILE=" + keyFile,
		"base64": "ONSHELF_MASTER_KEY_BASE64=" + base64.StdEncoding.EncodeToString(raw),
	}
	for name, source := range sources {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dataDir := seedLegacyDataDir(t)
			legacy := map[string][]byte{}
			for _, f := range legacyKeyFiles {
				b, err := os.ReadFile(filepath.Join(dataDir, f))
				if err != nil {
					t.Fatal(err)
				}
				legacy[f] = b
			}
			addr := freeAddr(t)
			var out bytes.Buffer
			cmd := exec.Command(bin, "serve")
			cmd.Env = cliEnv("ONSHELF_DATA_DIR="+dataDir, "ONSHELF_ADDR="+addr, source)
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			healthy := false
			for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline) && !healthy; {
				select {
				case err := <-done:
					t.Fatalf("serve exited early: %v\n%s", err, out.String())
				case <-time.After(50 * time.Millisecond):
				}
				resp, err := http.Get("http://" + addr + "/api/v1/health")
				if err == nil {
					healthy = resp.StatusCode == http.StatusOK
					_ = resp.Body.Close()
				}
			}
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("serve shutdown: %v\n%s", err, out.String())
			}
			if !healthy {
				t.Fatalf("serve never became healthy:\n%s", out.String())
			}
			keys, err := filepath.Glob(filepath.Join(dataDir, "*.key*"))
			if err != nil || len(keys) != len(legacyKeyFiles) {
				t.Fatalf("key files in data dir = %v (%v); want only the untouched legacy files", keys, err)
			}
			for f, want := range legacy {
				if got, err := os.ReadFile(filepath.Join(dataDir, f)); err != nil || !bytes.Equal(got, want) {
					t.Fatalf("legacy key file %s changed: %v", f, err)
				}
			}
		})
	}
}

func seedLiveDataDir(t *testing.T) (string, string) {
	t.Helper()
	dataDir := filepath.Join(t.TempDir(), "data")
	control, err := db.OpenControl(filepath.Join(dataDir, "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	fam, err := control.CreateFamily(ctx, "Live Household", "active")
	if err != nil {
		t.Fatal(err)
	}
	famDir := filepath.Join(dataDir, "families", fam.ID)
	if err := os.MkdirAll(filepath.Join(famDir, "covers"), 0o700); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Open(filepath.Join(famDir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := auth.NewFamilyStore(conn, fam.ID)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := store.SetupAdmin(ctx, "admin@example.test", "Admin", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if err := control.PublishAccount(ctx, admin.Email, fam.ID, admin.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := control.Close(); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	return dataDir, fam.ID
}

func TestOfflineCommandsNeedNoMasterKey(t *testing.T) {
	t.Parallel()
	bin := onshelfBinary(t)
	dataDir, famID := seedLiveDataDir(t)
	run := func(stdin string, args ...string) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = cliEnv("ONSHELF_DATA_DIR=" + dataDir)
		cmd.Stdin = strings.NewReader(stdin)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("onshelf %v without master key: %v\n%s", args, err, out)
		}
	}
	run("", "version")
	run("password123\n", "user", "create", "--email", "member@example.test", "--name", "Member")
	run("new-password-123\n", "user", "set-password", "--email", "member@example.test")
	run("", "export", "json", "--user", "admin@example.test", "--output", filepath.Join(t.TempDir(), "export.json"))
	backupDir := filepath.Join(t.TempDir(), "backup")
	run("", "backup", backupDir)
	for _, p := range []string{
		filepath.Join(backupDir, "control.db"),
		filepath.Join(backupDir, "families", famID, "onshelf.db"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected backup file %s: %v", p, err)
		}
	}
	run("", "check", "9780441478125")
}
