// Package vault keeps the Telegram session encrypted at rest.
//
// A random 256-bit master key lives only in the OS keychain
// (macOS Keychain / Windows Credential Manager / Secret Service). The session
// file on disk is AES-256-GCM ciphertext; nothing ever leaves the machine.
package vault

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"github.com/gotd/td/session"
	"github.com/zalando/go-keyring"
)

// Keychain identifiers.
const (
	Service     = "GramCrew"
	DEKAccount  = "session-dek"
	SessionFile = "session.enc"
	// ProxyAccount is the password of the user's proxy. It has nothing to do
	// with a Telegram account and stays when the last one is removed.
	ProxyAccount = "proxy-password"
)

var magic = []byte("GCV1")

// ErrKeyNotFound means the keychain has no such entry.
var ErrKeyNotFound = errors.New("vault: key not found")

// ErrDecrypt means the ciphertext was tampered with or the key is wrong.
var ErrDecrypt = errors.New("vault: decryption failed (data corrupted or wrong key)")

// Keyring abstracts the OS keychain.
type Keyring interface {
	Get(service, user string) (string, error)
	Set(service, user, secret string) error
	Delete(service, user string) error
}

// OSKeyring is the system keychain (pure Go; macOS uses /usr/bin/security).
type OSKeyring struct{}

func (OSKeyring) Get(s, u string) (string, error) {
	v, err := keyring.Get(s, u)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", ErrKeyNotFound
	}
	return v, err
}

func (OSKeyring) Set(s, u, v string) error { return keyring.Set(s, u, v) }
func (OSKeyring) Delete(s, u string) error {
	err := keyring.Delete(s, u)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}

// MemoryKeyring is an in-memory keychain for tests and the mock mode.
type MemoryKeyring struct {
	mu sync.Mutex
	m  map[string]string
}

// NewMemoryKeyring returns an empty in-memory keychain.
func NewMemoryKeyring() *MemoryKeyring { return &MemoryKeyring{m: map[string]string{}} }

func (k *MemoryKeyring) Get(s, u string) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	v, ok := k.m[s+"\x00"+u]
	if !ok {
		return "", ErrKeyNotFound
	}
	return v, nil
}

func (k *MemoryKeyring) Set(s, u, v string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.m[s+"\x00"+u] = v
	return nil
}

func (k *MemoryKeyring) Delete(s, u string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.m, s+"\x00"+u)
	return nil
}

// Vault encrypts local secrets with a keychain-held key.
type Vault struct {
	kr  Keyring
	dir string
	mu  *sync.Mutex
	id  int64
}

// New creates a vault storing ciphertext files under dir.
func New(kr Keyring, dir string) *Vault { return &Vault{kr: kr, dir: dir, mu: new(sync.Mutex)} }

// Account shares master-key creation with every other account in this vault.
func (v *Vault) Account(id int64) *Vault {
	return &Vault{kr: v.kr, mu: v.mu, id: id, dir: AccountDir(v.dir, id)}
}

func AccountDir(root string, id int64) string {
	return filepath.Join(root, "accounts", strconv.FormatInt(id, 10))
}

func (v *Vault) dek(create bool) ([]byte, error) {
	key, err := v.master(create)
	if err != nil {
		return nil, err
	}
	return hkdf.Key(sha256.New, key, nil, "gramcrew-account-dek-v1:"+strconv.FormatInt(v.id, 10), 32)
}

func (v *Vault) master(create bool) ([]byte, error) {
	enc, err := v.kr.Get(Service, DEKAccount)
	if errors.Is(err, ErrKeyNotFound) {
		if !create {
			return nil, ErrKeyNotFound
		}
		key := make([]byte, 32)
		if _, err := io.ReadFull(rand.Reader, key); err != nil {
			return nil, err
		}
		if err := v.kr.Set(Service, DEKAccount, base64.StdEncoding.EncodeToString(key)); err != nil {
			return nil, fmt.Errorf("vault: cannot save key to the system keychain: %w", err)
		}
		return key, nil
	}
	if err != nil {
		return nil, fmt.Errorf("vault: cannot read the system keychain: %w", err)
	}
	key, err := base64.StdEncoding.DecodeString(enc)
	if err != nil || len(key) != 32 {
		return nil, errors.New("vault: keychain entry is malformed")
	}
	return key, nil
}

func gcm(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Seal encrypts plaintext; purpose is bound as associated data.
func (v *Vault) Seal(plaintext []byte, purpose string) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	key, err := v.dek(true)
	if err != nil {
		return nil, err
	}
	aead, err := gcm(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	out := append(append([]byte{}, magic...), nonce...)
	return aead.Seal(out, nonce, plaintext, []byte("gramcrew/"+purpose)), nil
}

// Open decrypts data produced by Seal with the same purpose.
func (v *Vault) Open(data []byte, purpose string) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	key, err := v.dek(false)
	if errors.Is(err, ErrKeyNotFound) {
		return nil, ErrDecrypt
	}
	if err != nil {
		return nil, err
	}
	aead, err := gcm(key)
	if err != nil {
		return nil, err
	}
	ns := aead.NonceSize()
	if len(data) < len(magic)+ns || string(data[:len(magic)]) != string(magic) {
		return nil, ErrDecrypt
	}
	nonce := data[len(magic) : len(magic)+ns]
	pt, err := aead.Open(nil, nonce, data[len(magic)+ns:], []byte("gramcrew/"+purpose))
	if err != nil {
		return nil, ErrDecrypt
	}
	return pt, nil
}

// Destroy removes the session. Only the root vault can retire the master key.
func (v *Vault) Destroy() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := os.Remove(filepath.Join(v.dir, SessionFile)); err != nil && !os.IsNotExist(err) {
		return err
	}
	if v.id != 0 {
		return nil
	}
	return v.kr.Delete(Service, DEKAccount)
}

// SessionStorage adapts the vault to gotd's session.Storage.
func (v *Vault) SessionStorage() session.Storage { return sessionStorage{v} }

type sessionStorage struct{ v *Vault }

func (s sessionStorage) LoadSession(ctx context.Context) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(s.v.dir, SessionFile))
	if os.IsNotExist(err) {
		return nil, session.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.v.Open(data, "session")
}

func (s sessionStorage) StoreSession(ctx context.Context, data []byte) error {
	ct, err := s.v.Seal(data, "session")
	if err != nil {
		return err
	}
	return WriteFileAtomic(filepath.Join(s.v.dir, SessionFile), ct, 0o600)
}

// WriteFileAtomic writes via a temp file + rename in the same directory.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// FileKeyring keeps keys as 0600 files in Dir. It is an explicit opt-in for
// headless servers and containers without a system keychain
// (GRAMCREW_KEYRING_DIR); mount Dir separately from the data directory.
type FileKeyring struct{ Dir string }

func (k FileKeyring) path(s, u string) string {
	return filepath.Join(k.Dir, base64.RawURLEncoding.EncodeToString([]byte(s+"\x00"+u)))
}

func (k FileKeyring) Get(s, u string) (string, error) {
	b, err := os.ReadFile(k.path(s, u))
	if os.IsNotExist(err) {
		return "", ErrKeyNotFound
	}
	return string(b), err
}

func (k FileKeyring) Set(s, u, v string) error {
	if k.Dir == "" {
		return errors.New("vault: keyring directory is not set")
	}
	return WriteFileAtomic(k.path(s, u), []byte(v), 0o600)
}

func (k FileKeyring) Delete(s, u string) error {
	if err := os.Remove(k.path(s, u)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
