// Package secretkey loads or creates raw 32-byte AES-256 key files and seals
// small secrets with AES-256-GCM (nonce || ciphertext) bound to caller AAD.
package secretkey

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
)

// Size is the raw key length in bytes stored in a key file.
const Size = 32

// ErrDecrypt reports a blob that fails authentication (wrong key, AAD, or tampering).
var ErrDecrypt = errors.New("secret could not be decrypted")

// Box seals and opens AES-256-GCM blobs laid out as nonce || ciphertext.
type Box struct {
	gcm cipher.AEAD
}

// Load returns a Box for the key file at path. A missing key file is created
// (0600, temp file + fsync + os.Link publish + directory fsync) unless required
// is true, meaning encrypted data already depends on it; then Load fails instead
// of minting a key that could never decrypt that data. An existing file must hold
// exactly Size bytes. Before returning, Load fsyncs the key directory (the entry
// may be visible but unsynced after a failed or concurrent creator); on creation
// it also fsyncs the parent of each directory this attempt created. Pre-existing
// ancestors are never opened.
func Load(path string, required bool) (*Box, error) {
	key, err := loadOrCreate(path, required, syncDir)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("init aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("init aes-gcm: %w", err)
	}
	return &Box{gcm: gcm}, nil
}

// Seal encrypts plain with a fresh random nonce, authenticating aad.
func (b *Box) Seal(plain, aad []byte) ([]byte, error) {
	nonce := make([]byte, b.gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("generate aes-gcm nonce: %w", err)
	}
	return b.gcm.Seal(nonce, nonce, plain, aad), nil
}

// Open decrypts a Seal blob, returning ErrDecrypt on any authentication failure.
func (b *Box) Open(blob, aad []byte) ([]byte, error) {
	if len(blob) < b.gcm.NonceSize()+b.gcm.Overhead() {
		return nil, ErrDecrypt
	}
	n := b.gcm.NonceSize()
	plain, err := b.gcm.Open(nil, blob[:n], blob[n:], aad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return plain, nil
}

// dirSyncer makes a directory's entries durable; it is a seam so tests can
// observe ordering and inject failures.
type dirSyncer func(dir string) error

func loadOrCreate(path string, required bool, sync dirSyncer) ([]byte, error) {
	name := filepath.Base(path)
	info, err := os.Stat(path)
	if err == nil {
		key, err := readExisting(path, name, info)
		if err != nil {
			return nil, err
		}
		// The entry may be visible but unsynced (failed or concurrent creator).
		// A retry cannot know which ancestors a prior attempt created, so it
		// only re-establishes the key directory entry.
		if err := syncKeyDirs(path, nil, sync); err != nil {
			return nil, err
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("stat key file %s: %w", name, err)
	}
	if required {
		return nil, fmt.Errorf("key file %s is missing while encrypted secrets exist; restore the key file or delete the orphaned secrets", name)
	}
	return createWith(path, writeAndSync, sync)
}

func readExisting(path, name string, info os.FileInfo) ([]byte, error) {
	if info.IsDir() {
		return nil, fmt.Errorf("corrupt key file %s: path is a directory", name)
	}
	if info.Mode().Perm()&0o077 != 0 {
		log.Printf("warning: key file %s has mode %04o and is accessible to group/others; run: chmod 600 %s", name, info.Mode().Perm(), path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read key file %s: %w", name, err)
	}
	if len(raw) != Size {
		return nil, fmt.Errorf("corrupt key file %s: expected %d bytes, got %d", name, Size, len(raw))
	}
	return raw, nil
}

// keyWriter fills the temp key file; it is a seam so tests can inject write/sync failures.
type keyWriter func(f *os.File, key []byte) error

// createWith writes the key to a temp file beside path and publishes it with
// os.Link, which fails if path already exists, then fsyncs the key directory and
// the parents of directories it created. A failure after publication may leave
// the complete key file behind but never returns the key.
func createWith(path string, write keyWriter, sync dirSyncer) ([]byte, error) {
	name := filepath.Base(path)
	dir := filepath.Dir(path)
	created, err := mkdirTracked(dir)
	if err != nil {
		return nil, fmt.Errorf("create key dir for %s: %w", name, err)
	}
	key := make([]byte, Size)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate key %s: %w", name, err)
	}
	tmp, err := os.CreateTemp(dir, name+".tmp-*")
	if err != nil {
		return nil, fmt.Errorf("create temp file for %s: %w", name, err)
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := write(tmp, key); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("close temp file for %s: %w", name, err)
	}
	if err := os.Link(tmpPath, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("key file %s was created concurrently: %w", name, err)
		}
		return nil, fmt.Errorf("publish key file %s: %w", name, err)
	}
	if err := syncKeyDirs(path, created, sync); err != nil {
		return nil, err
	}
	return key, nil
}

// mkdirTracked creates dir and any missing ancestors with mode 0700 and returns
// the absolute paths it found missing, leaf first. A directory raced into
// existence by a concurrent creator still counts, since that creator may not
// have synced its parent yet.
func mkdirTracked(dir string) ([]string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	var missing []string
	for d := abs; ; d = filepath.Dir(d) {
		_, err := os.Stat(d)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		missing = append(missing, d)
		if filepath.Dir(d) == d {
			break
		}
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, err
	}
	return missing, nil
}

// syncKeyDirs fsyncs the key directory, then the parent of each created
// directory (leaf first), stopping at the first pre-existing ancestor.
func syncKeyDirs(path string, created []string, sync dirSyncer) error {
	name := filepath.Base(path)
	if err := sync(filepath.Dir(path)); err != nil {
		return fmt.Errorf("sync key dir for %s: %w", name, err)
	}
	for _, d := range created {
		if err := sync(filepath.Dir(d)); err != nil {
			return fmt.Errorf("sync parent of created dir for %s: %w", name, err)
		}
	}
	return nil
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func writeAndSync(f *os.File, key []byte) error {
	if err := f.Chmod(0o600); err != nil {
		return fmt.Errorf("chmod key file: %w", err)
	}
	if _, err := f.Write(key); err != nil {
		return fmt.Errorf("write key file: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync key file: %w", err)
	}
	return nil
}
