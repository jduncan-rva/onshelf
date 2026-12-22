package audiobookshelf

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

type credFixture struct {
	dir   string
	conn  *sql.DB
	store *CredentialStore
	alice *auth.User
	bob   *auth.User
}

func newCredFixture(t *testing.T) *credFixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	users := auth.NewStore(conn)
	alice, err := users.SetupAdmin(ctx, "alice@example.test", "Alice", "password123")
	if err != nil {
		t.Fatalf("setup alice: %v", err)
	}
	bob, err := users.CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}
	store, err := NewCredentialStore(ctx, conn, dir)
	if err != nil {
		t.Fatalf("new credential store: %v", err)
	}
	return &credFixture{dir: dir, conn: conn, store: store, alice: alice, bob: bob}
}

func queryRawCiphertext(t *testing.T, conn *sql.DB, userID string) []byte {
	t.Helper()
	var blob []byte
	err := conn.QueryRow(`SELECT encrypted_token FROM audiobookshelf_connections WHERE user_id = ?`, userID).Scan(&blob)
	if err != nil {
		t.Fatalf("query ciphertext: %v", err)
	}
	return blob
}

func TestCredentialStoreCiphertextAndNonce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newCredFixture(t)

	keyPath := filepath.Join(fx.dir, KeyFileName)
	info, err := os.Stat(keyPath)
	if err != nil || info.Mode().Perm() != 0o600 || info.Size() != 32 {
		t.Fatalf("unexpected key file: info=%v err=%v", info, err)
	}

	allowed := []string{"https://abs.example.test"}
	secret := "abs_live_secret_token_do_not_echo"
	st, err := fx.store.Save(ctx, fx.alice.ID, "https://abs.example.test", secret, allowed)
	if err != nil {
		t.Fatalf("save credentials: %v", err)
	}
	rawJSON, _ := json.Marshal(st)
	if strings.Contains(string(rawJSON), secret) || !st.Linked || st.LastSyncAt != nil {
		t.Fatalf("invalid initial status: %s", rawJSON)
	}

	cipher1 := queryRawCiphertext(t, fx.conn, fx.alice.ID)
	if len(cipher1) == 0 || bytes.Contains(cipher1, []byte(secret)) {
		t.Fatal("SQLite ciphertext missing or leaked plaintext token")
	}
	if _, err := fx.store.Save(ctx, fx.alice.ID, "https://abs.example.test", secret, allowed); err != nil {
		t.Fatalf("re-save: %v", err)
	}
	if bytes.Equal(cipher1, queryRawCiphertext(t, fx.conn, fx.alice.ID)) {
		t.Fatal("expected fresh random nonce on re-save")
	}
}

func TestCredentialStoreStatusPreservedOrResetOnChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newCredFixture(t)
	allowed := []string{"https://abs.example.test"}
	const secret = "abs_secret_1"

	if _, err := fx.store.Save(ctx, fx.alice.ID, "https://abs.example.test", secret, allowed); err != nil {
		t.Fatalf("save: %v", err)
	}
	syncedAt := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)
	if err := fx.store.RecordSyncSuccess(ctx, fx.alice.ID, syncedAt); err != nil {
		t.Fatalf("record sync success: %v", err)
	}

	stSame, err := fx.store.Save(ctx, fx.alice.ID, "https://abs.example.test", secret, allowed)
	if err != nil || stSame.LastSyncAt == nil || *stSame.LastSyncAt != syncedAt {
		t.Fatalf("expected last_sync_at preserved on unchanged save: %+v (err=%v)", stSame, err)
	}

	_ = fx.store.RecordSyncError(ctx, fx.alice.ID, "audiobookshelf token invalid or expired (HTTP 401)")
	stChanged, err := fx.store.Save(ctx, fx.alice.ID, "https://abs.example.test", "abs_rotated_token_v2", allowed)
	if err != nil || stChanged.LastSyncAt != nil || stChanged.LastError != "" {
		t.Fatalf("expected sync status reset on changed credentials: %+v (err=%v)", stChanged, err)
	}
}

func TestCredentialStoreKeyReuseMissingAndCorruptKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newCredFixture(t)
	keyPath := filepath.Join(fx.dir, KeyFileName)
	origKey, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read key: %v", err)
	}

	const token = "abs_persisted_across_restart"
	if _, err := fx.store.Save(ctx, fx.alice.ID, "https://abs.example.test", token, nil); err != nil {
		t.Fatalf("save: %v", err)
	}

	// Reopen with same key directory.
	reopened, err := NewCredentialStore(ctx, fx.conn, fx.dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	creds, err := reopened.load(ctx, fx.alice.ID)
	if err != nil || creds.Token != token {
		t.Fatalf("reopened load = %+v, err = %v", creds, err)
	}

	// Missing key file with saved rows fails loudly and does not regenerate key.
	if err := os.Remove(keyPath); err != nil {
		t.Fatalf("remove key: %v", err)
	}
	if _, err := NewCredentialStore(ctx, fx.conn, fx.dir); err == nil {
		t.Fatal("expected missing key error when saved rows exist")
	}
	if _, statErr := os.Stat(keyPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("key file must not be regenerated over saved rows: %v", statErr)
	}

	// Corrupt key file fails loudly.
	if err := os.WriteFile(keyPath, []byte("corrupt-15bytes"), 0o600); err != nil {
		t.Fatalf("write corrupt key: %v", err)
	}
	if _, err := NewCredentialStore(ctx, fx.conn, fx.dir); err == nil {
		t.Fatal("expected corrupt key error")
	}

	// Restoring original key recovers access.
	if err := os.WriteFile(keyPath, origKey, 0o600); err != nil {
		t.Fatalf("restore key: %v", err)
	}
	if _, err := NewCredentialStore(ctx, fx.conn, fx.dir); err != nil {
		t.Fatalf("reopen after key restore: %v", err)
	}
}

// TestCredentialStoreDecryptsPreRefactorToken seals a token exactly as the pre-secretkey
// store did (raw 32-byte key file, AES-256-GCM, nonce||ciphertext, AAD=user_id).
func TestCredentialStoreDecryptsPreRefactorToken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newCredFixture(t)
	key, err := os.ReadFile(filepath.Join(fx.dir, KeyFileName))
	if err != nil {
		t.Fatalf("read key: %v", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	const token = "abs_token_saved_before_refactor"
	blob := gcm.Seal(nonce, nonce, []byte(token), []byte(fx.alice.ID))
	if _, err := fx.conn.ExecContext(ctx, `
		INSERT INTO audiobookshelf_connections (user_id, server_url, encrypted_token, last_sync_at, last_error, created_at, updated_at)
		VALUES (?, 'https://abs.example.test', ?, NULL, '', 1, 1)`, fx.alice.ID, blob); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	reopened, err := NewCredentialStore(ctx, fx.conn, fx.dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	creds, err := reopened.load(ctx, fx.alice.ID)
	if err != nil || creds.Token != token {
		t.Fatalf("legacy token load = %+v, err = %v", creds, err)
	}
}

func TestCredentialStoreIgnoresStrayTempKeyFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newCredFixture(t)
	stray := filepath.Join(fx.dir, KeyFileName+".tmp-stray")
	if err := os.WriteFile(stray, []byte("partial"), 0o600); err != nil {
		t.Fatalf("write stray temp: %v", err)
	}
	if _, err := NewCredentialStore(ctx, fx.conn, fx.dir); err != nil {
		t.Fatalf("startup with stray temp file: %v", err)
	}
}

func TestCredentialStoreTamperAADRemovalAndCascade(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newCredFixture(t)
	allowed := []string{"https://abs.example.test"}

	if _, err := fx.store.Save(ctx, fx.alice.ID, "https://abs.example.test", "alice_tok", allowed); err != nil {
		t.Fatalf("save alice: %v", err)
	}
	if _, err := fx.store.Save(ctx, fx.bob.ID, "https://abs.example.test", "bob_tok", allowed); err != nil {
		t.Fatalf("save bob: %v", err)
	}

	aliceBlob := queryRawCiphertext(t, fx.conn, fx.alice.ID)

	// Swapping Alice's ciphertext onto Bob's row fails AAD verification.
	if _, err := fx.conn.ExecContext(ctx, `UPDATE audiobookshelf_connections SET encrypted_token = ? WHERE user_id = ?`, aliceBlob, fx.bob.ID); err != nil {
		t.Fatalf("swap blob: %v", err)
	}
	if _, err := fx.store.load(ctx, fx.bob.ID); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("expected ErrDecrypt on AAD mismatch, got %v", err)
	}

	// Flipping a ciphertext byte fails GCM authentication.
	tampered := append([]byte(nil), aliceBlob...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := fx.conn.ExecContext(ctx, `UPDATE audiobookshelf_connections SET encrypted_token = ? WHERE user_id = ?`, tampered, fx.alice.ID); err != nil {
		t.Fatalf("tamper blob: %v", err)
	}
	if _, err := fx.store.load(ctx, fx.alice.ID); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("expected ErrDecrypt on tampered ciphertext, got %v", err)
	}

	// Delete removes Alice's row.
	if err := fx.store.Delete(ctx, fx.alice.ID); err != nil {
		t.Fatalf("delete alice: %v", err)
	}
	if st, err := fx.store.GetStatus(ctx, fx.alice.ID, allowed); err != nil || st.Linked {
		t.Fatalf("expected unlinked after delete: %+v, %v", st, err)
	}

	// User deletion cascades to audiobookshelf_connections.
	if _, err := fx.conn.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, fx.bob.ID); err != nil {
		t.Fatalf("delete bob user: %v", err)
	}
	ids, err := fx.store.ListLinkedUserIDs(ctx)
	if err != nil || len(ids) != 0 {
		t.Fatalf("expected 0 linked users after FK cascade, got %v (%v)", ids, err)
	}
}
