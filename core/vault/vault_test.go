package vault

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/gotd/td/session"
)

func TestSessionRoundTripIsEncryptedAtRest(t *testing.T) {
	dir := t.TempDir()
	kr := NewMemoryKeyring()
	v := New(kr, dir)
	ctx := context.Background()
	st := v.SessionStorage()

	if _, err := st.LoadSession(ctx); !errors.Is(err, session.ErrNotFound) {
		t.Fatalf("fresh vault must report session.ErrNotFound, got %v", err)
	}
	secret := []byte(`{"auth_key":"SUPER-SECRET-AUTH-KEY-MATERIAL"}`)
	if err := st.StoreSession(ctx, secret); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, SessionFile))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("SUPER-SECRET")) {
		t.Fatal("session stored in plaintext")
	}
	if info, _ := os.Stat(filepath.Join(dir, SessionFile)); info.Mode().Perm() != 0o600 {
		t.Fatalf("session file mode %v", info.Mode().Perm())
	}
	got, err := st.LoadSession(ctx)
	if err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("roundtrip: %v %q", err, got)
	}
}

func TestTamperAndWrongKeyAreRejected(t *testing.T) {
	dir := t.TempDir()
	v := New(NewMemoryKeyring(), dir)
	ctx := context.Background()
	_ = v.SessionStorage().StoreSession(ctx, []byte("hello"))
	path := filepath.Join(dir, SessionFile)
	raw, _ := os.ReadFile(path)

	flipped := append([]byte(nil), raw...)
	flipped[len(flipped)-1] ^= 1
	_ = os.WriteFile(path, flipped, 0o600)
	if _, err := v.SessionStorage().LoadSession(ctx); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("tampered file must fail with ErrDecrypt, got %v", err)
	}

	_ = os.WriteFile(path, raw, 0o600)
	other := New(NewMemoryKeyring(), dir) // different keychain => different DEK
	if _, err := other.SessionStorage().LoadSession(ctx); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("wrong key must fail with ErrDecrypt, got %v", err)
	}
}

func TestSealBindsPurpose(t *testing.T) {
	v := New(NewMemoryKeyring(), t.TempDir())
	ct, err := v.Seal([]byte("x"), "session")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Open(ct, "other"); !errors.Is(err, ErrDecrypt) {
		t.Fatal("ciphertext must be bound to its purpose (AAD)")
	}
}

func TestDestroyRemovesKeyAndFile(t *testing.T) {
	dir := t.TempDir()
	kr := NewMemoryKeyring()
	v := New(kr, dir)
	ctx := context.Background()
	_ = v.SessionStorage().StoreSession(ctx, []byte("hello"))
	if err := v.Destroy(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, SessionFile)); !os.IsNotExist(err) {
		t.Fatal("session file survived Destroy")
	}
	if _, err := kr.Get(Service, DEKAccount); !errors.Is(err, ErrKeyNotFound) {
		t.Fatal("DEK survived Destroy")
	}
	if _, err := v.SessionStorage().LoadSession(ctx); !errors.Is(err, session.ErrNotFound) {
		t.Fatal("session must be gone")
	}
	// Destroy is idempotent.
	if err := v.Destroy(); err != nil {
		t.Fatal(err)
	}
}

func TestKeyringFailureIsLoud(t *testing.T) {
	v := New(brokenKeyring{}, t.TempDir())
	if err := v.SessionStorage().StoreSession(context.Background(), []byte("x")); err == nil {
		t.Fatal("must not fall back silently when the keychain is unavailable")
	}
}

type brokenKeyring struct{}

func (brokenKeyring) Get(string, string) (string, error) { return "", errors.New("keychain locked") }
func (brokenKeyring) Set(string, string, string) error   { return errors.New("keychain locked") }
func (brokenKeyring) Delete(string, string) error        { return errors.New("keychain locked") }

func TestFileKeyring(t *testing.T) {
	kr := FileKeyring{Dir: filepath.Join(t.TempDir(), "keys")}
	v := New(kr, t.TempDir())
	ctx := context.Background()
	if err := v.SessionStorage().StoreSession(ctx, []byte("s")); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(kr.Dir)
	if len(entries) != 1 {
		t.Fatal("key file missing")
	}
	if info, _ := entries[0].Info(); info.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode %v", info.Mode().Perm())
	}
	if got, err := v.SessionStorage().LoadSession(ctx); err != nil || string(got) != "s" {
		t.Fatal(err)
	}
	if err := v.Destroy(); err != nil {
		t.Fatal(err)
	}
	if _, err := kr.Get(Service, DEKAccount); !errors.Is(err, ErrKeyNotFound) {
		t.Fatal("key survived")
	}
}
