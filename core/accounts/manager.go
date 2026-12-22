// Package accounts owns Telegram runtime lifetimes independently of the UI.
package accounts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/mtproto"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
	"github.com/GramCrewHQ/telegram-mcp/core/vault"
)

const MaxAccounts = 5

type LimitError struct {
	Code  string `json:"code"`
	Limit int    `json:"limit"`
}

func (e *LimitError) Error() string {
	return fmt.Sprintf("%s: maximum %d active accounts; pause or remove an account first", e.Code, e.Limit)
}

// AccountManager serializes registry mutations. Readers take short snapshots
// and never hold a lock over Telegram requests.
type AccountManager struct {
	cfg  *config.Config
	mu   sync.RWMutex
	live map[int64]*AccountRuntime
}

func New(cfg *config.Config) *AccountManager {
	return &AccountManager{cfg: cfg, live: make(map[int64]*AccountRuntime)}
}

type AccountRuntime struct {
	Store       *store.Store
	Suspended   bool
	Runner      *mtproto.Runner
	Context     context.Context
	cancel      context.CancelFunc
	workers     sync.WaitGroup
	Calls       context.Context
	cancelCalls context.CancelFunc
	calls       sync.RWMutex
}

func NewRuntime(parent context.Context) *AccountRuntime {
	ctx, cancel := context.WithCancel(parent)
	calls, stop := context.WithCancel(ctx)
	return &AccountRuntime{Context: ctx, cancel: cancel, Calls: calls, cancelCalls: stop}
}

func (r *AccountRuntime) Go(run func(context.Context)) { r.workers.Go(func() { run(r.Context) }) }

// Acquire pins the store until the caller has finished using the account.
// Never wait behind a drain when the same request already holds a lease.
func (r *AccountRuntime) Acquire() (func(), error) {
	if err := r.Calls.Err(); err != nil {
		return nil, err
	}
	r.calls.RLock()
	if err := r.Calls.Err(); err != nil {
		r.calls.RUnlock()
		return nil, err
	}
	return r.calls.RUnlock, nil
}

func (r *AccountRuntime) BeginDrain() { r.cancelCalls() }

// Drain cancels callers but leaves Telegram available for remote sign-out.
func (r *AccountRuntime) Drain() {
	r.cancelCalls()
	r.calls.Lock()
	r.calls.Unlock()
}
func (r *AccountRuntime) Stop() { r.cancel(); r.Drain(); r.workers.Wait() }

func (r *AccountRuntime) Close() error {
	r.Stop()
	if r.Store != nil {
		return r.Store.Close()
	}
	return nil
}

func (m *AccountManager) Open(id int64) (*store.Store, error) {
	if id <= 0 {
		return nil, errors.New("invalid Telegram account")
	}
	dir := vault.AccountDir(m.cfg.Dir(), id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	st, err := store.Open(filepath.Join(dir, "index.db"))
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	mismatch, err := st.NeedsWipe(ctx, id, true)
	if mismatch {
		err = errors.New("index belongs to another account")
	}
	if err == nil {
		err = st.SetAccount(ctx, id)
	}
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	return st, nil
}

func (m *AccountManager) CheckLimit(list []config.Account) error {
	limit := m.cfg.MaxAccounts()
	if limit == 0 {
		limit = MaxAccounts
	}
	n := 0
	for _, a := range list {
		if a.Enabled && !a.SyncPaused {
			n++
		}
	}
	if n > limit {
		return &LimitError{"account_limit", limit}
	}
	return nil
}

type Entry struct {
	config.Account
	*AccountRuntime
}

func (m *AccountManager) List() []Entry {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []Entry
	for _, a := range m.cfg.Accounts() {
		if r := m.live[a.ID]; r != nil {
			if r.Suspended {
				a.SyncPaused = true
			}
			out = append(out, Entry{a, r})
		}
	}
	return out
}

func (m *AccountManager) Get(id int64) (Entry, error) {
	for _, a := range m.List() {
		if a.ID == id || id == 0 && a.Enabled && a.Store != nil {
			return a, nil
		}
	}
	return Entry{}, errors.New("account not found")
}

func (m *AccountManager) Publish(id int64, r *AccountRuntime) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.live[id] = r
}

func (m *AccountManager) Remove(id int64) error {
	m.mu.Lock()
	r := m.live[id]
	if r == nil {
		m.mu.Unlock()
		return errors.New("account not found")
	}
	list := m.cfg.Accounts()
	for i, a := range list {
		if a.ID == id {
			list = append(list[:i], list[i+1:]...)
			break
		}
	}
	if err := m.cfg.SetAccounts(list); err != nil {
		m.mu.Unlock()
		return err
	}
	delete(m.live, id)
	m.mu.Unlock()
	return errors.Join(r.Close(), os.RemoveAll(vault.AccountDir(m.cfg.Dir(), id)))
}
