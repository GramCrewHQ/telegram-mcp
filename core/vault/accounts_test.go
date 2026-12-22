package vault

import (
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestAccountHKDFIsolation(t *testing.T) {
	k := NewMemoryKeyring()
	v := New(k, t.TempDir())
	a, b := v.Account(101), v.Account(102)
	ctx := context.Background()
	if err := a.SessionStorage().StoreSession(ctx, []byte("one")); err != nil {
		t.Fatal(err)
	}
	enc, _ := k.Get(Service, DEKAccount)
	master, _ := base64.StdEncoding.DecodeString(enc)
	want, _ := hkdf.Key(sha256.New, master, nil, "gramcrew-account-dek-v1:101", 32)
	got, err := a.dek(false)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("unexpected derivation")
	}
	raw, err := os.ReadFile(filepath.Join(v.dir, "accounts", "101", SessionFile))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = b.Open(raw, "session"); !errors.Is(err, ErrDecrypt) {
		t.Fatal("accepted wrong account")
	}
	if err = b.Destroy(); err != nil {
		t.Fatal(err)
	}
	if _, err = a.SessionStorage().LoadSession(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPendingCommitRollback(t *testing.T) {
	ctx := context.Background()
	var p Pending
	v := New(NewMemoryKeyring(), t.TempDir()).Account(42)
	if err := p.StoreSession(ctx, []byte("test")); err != nil {
		t.Fatal(err)
	}
	fail := errors.New("registry write refused")
	if err := p.Promote(ctx, v, func() error { return fail }); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(v.dir, SessionFile)); !os.IsNotExist(err) {
		t.Fatal("partial session")
	}
	if err := p.Promote(ctx, v, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := p.StoreSession(ctx, []byte("updated")); err != nil {
		t.Fatal(err)
	}
	if b, err := v.SessionStorage().LoadSession(ctx); err != nil || string(b) != "updated" {
		t.Fatal("session handoff failed")
	}
}
