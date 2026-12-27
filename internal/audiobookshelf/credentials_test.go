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
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/secretkey"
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
	store, err := NewCredentialStore(conn, testMasterKey(t))
	if err != nil {
		t.Fatalf("new credential store: %v", err)
	}
	return &credFixture{dir: dir, conn: conn, store: store, alice: alice, bob: bob}
}

// testMasterKey returns the fixed master key shared by this package's fixtures.
func testMasterKey(t *testing.T) *secretkey.MasterKey {
	t.Helper()
	m, err := secretkey.NewMasterKey(bytes.Repeat([]byte{1}, secretkey.Size))
	if err != nil {
		t.Fatal(err)
	}
	return m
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

	if keys, err := filepath.Glob(filepath.Join(fx.dir, "*.key")); err != nil || len(keys) != 0 {
		t.Fatalf("no key files may be created in the data dir: %v, %v", keys, err)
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

func TestCredentialStoreMasterKeyReopenAndLegacyResave(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newCredFixture(t)

	const token = "abs_persisted_across_restart"
	if _, err := fx.store.Save(ctx, fx.alice.ID, "https://abs.example.test", token, nil); err != nil {
		t.Fatalf("save: %v", err)
	}
	reopened, err := NewCredentialStore(fx.conn, testMasterKey(t))
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if creds, err := reopened.load(ctx, fx.alice.ID); err != nil || creds.Token != token {
		t.Fatalf("reopened load = %+v, err = %v", creds, err)
	}

	// A token sealed the legacy way (raw key file, AAD=user_id) must not gate
	// startup, fails per use with ErrDecrypt, and can be re-saved in place.
	legacyKey := bytes.Repeat([]byte{0x42}, 32)
	block, err := aes.NewCipher(legacyKey)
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
	legacy := gcm.Seal(nonce, nonce, []byte("abs_legacy_token"), []byte(fx.bob.ID))
	if _, err := fx.conn.ExecContext(ctx, `
		INSERT INTO audiobookshelf_connections (user_id, server_url, encrypted_token, last_sync_at, last_error, created_at, updated_at)
		VALUES (?, 'https://abs.example.test', ?, '2026-01-01T00:00:00Z', '', 1, 1)`, fx.bob.ID, legacy); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	started, err := NewCredentialStore(fx.conn, testMasterKey(t))
	if err != nil {
		t.Fatalf("legacy ciphertext must not gate construction: %v", err)
	}
	if _, err := started.load(ctx, fx.bob.ID); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("legacy token load: want ErrDecrypt, got %v", err)
	}
	if creds, err := started.load(ctx, fx.alice.ID); err != nil || creds.Token != token {
		t.Fatalf("other user's credentials must stay usable: %+v, %v", creds, err)
	}
	st, err := started.Save(ctx, fx.bob.ID, "https://abs.example.test", "abs_legacy_token", nil)
	if err != nil || !st.Linked || st.LastSyncAt != nil {
		t.Fatalf("re-save legacy credentials: %+v, %v", st, err)
	}
	if creds, err := started.load(ctx, fx.bob.ID); err != nil || creds.Token != "abs_legacy_token" {
		t.Fatalf("re-saved load = %+v, err = %v", creds, err)
	}

	other, err := secretkey.NewMasterKey(bytes.Repeat([]byte{9}, secretkey.Size))
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := NewCredentialStore(fx.conn, other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := foreign.load(ctx, fx.alice.ID); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("different master key: want ErrDecrypt, got %v", err)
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

func TestCredentialStoreFamilyIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newCredFixture(t)
	const famA, famB = "0123456789abcdef0123456789abcdef", "fedcba9876543210fedcba9876543210"

	a, err := NewFamilyCredentialStore(fx.conn, famA, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Save(ctx, fx.alice.ID, "https://abs.example.test", "fam_tok", nil); err != nil {
		t.Fatal(err)
	}
	again, err := NewFamilyCredentialStore(fx.conn, famA, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	if c, err := again.load(ctx, fx.alice.ID); err != nil || c.Token != "fam_tok" {
		t.Fatalf("same family reopen = %+v, %v", c, err)
	}
	b, err := NewFamilyCredentialStore(fx.conn, famB, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.load(ctx, fx.alice.ID); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("other family: want ErrDecrypt, got %v", err)
	}
	if _, err := NewFamilyCredentialStore(fx.conn, "bad", testMasterKey(t)); err == nil {
		t.Fatal("invalid family ID accepted")
	}
}
