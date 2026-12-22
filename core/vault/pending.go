package vault

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/gotd/td/session"
)

// Pending keeps gotd writes in memory until self is verified. The same
// connection continues using the encrypted account storage after promotion.
type Pending struct {
	mu      sync.Mutex
	storage session.Storage
	data    []byte
}

func (p *Pending) LoadSession(ctx context.Context) ([]byte, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.storage != nil {
		return p.storage.LoadSession(ctx)
	}
	if len(p.data) == 0 {
		return nil, session.ErrNotFound
	}
	return append([]byte(nil), p.data...), nil
}

func (p *Pending) StoreSession(ctx context.Context, data []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.storage != nil {
		return p.storage.StoreSession(ctx, data)
	}
	clear(p.data)
	p.data = append(p.data[:0], data...)
	return nil
}

// Promote commits storage and registry together. Keep the old ciphertext
// until the registry write succeeds so a failed refresh can be rolled back.
func (p *Pending) Promote(ctx context.Context, v *Vault, commit func() error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.storage != nil || len(p.data) == 0 {
		return errors.New("vault: no pending Telegram session")
	}
	path := filepath.Join(v.dir, SessionFile)
	old, err := os.ReadFile(path)
	missing := os.IsNotExist(err)
	if err != nil && !missing {
		return err
	}
	st := v.SessionStorage()
	if err := st.StoreSession(ctx, p.data); err != nil {
		return err
	}
	if err := commit(); err != nil {
		if missing {
			return errors.Join(err, os.Remove(path))
		}
		return errors.Join(err, WriteFileAtomic(path, old, 0600))
	}
	clear(p.data)
	p.data = nil
	p.storage = st
	return nil
}

// Discard wipes the transient authorization once its transport has stopped.
func (p *Pending) Discard() {
	p.mu.Lock()
	defer p.mu.Unlock()
	clear(p.data)
	p.data = nil
}
