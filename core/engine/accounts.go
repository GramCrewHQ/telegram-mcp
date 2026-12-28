package engine

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/accounts"
	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/mcp"
	"github.com/GramCrewHQ/telegram-mcp/core/mtproto"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
	"github.com/GramCrewHQ/telegram-mcp/core/vault"
)

type login struct {
	*accounts.AccountRuntime
	session         vault.Pending
	alias           atomic.Pointer[string] // of the sign-in that is under way
	started         bool
	cancelTransport context.CancelFunc
}

func (p *login) setAlias(alias string) {
	alias = strings.TrimSpace(alias)
	p.alias.Store(&alias)
}

var errShutdown = errors.New("GramCrew is shutting down")

// LoginStatus is the progress of adding an account.
type LoginStatus struct {
	Telegram         mtproto.Status  `json:"telegram"`
	AlreadyConnected bool            `json:"already_connected"`
	Account          *config.Account `json:"account,omitempty"`
}

// LoginRunner is the connection of the sign-in in progress, or nil.
func (e *Engine) LoginRunner() *mtproto.Runner {
	e.lifecycle.Lock()
	defer e.lifecycle.Unlock()
	if e.pending != nil {
		return e.pending.Runner
	}
	return nil
}

// TelegramStatus is the connection a one-account view shows: the first
// enabled account, or the sign-in under way while it is signed out.
func (e *Engine) TelegramStatus() mtproto.Status {
	st := mtproto.Status{Phase: mtproto.PhaseConnecting}
	if a, err := e.manager.Get(0); err == nil {
		if a.SyncPaused {
			return mtproto.Status{Phase: mtproto.PhaseReady, SyncPaused: true, Account: a.DisplayName, Username: a.Username}
		}
		if st = a.Runner.Status(); st.Phase != mtproto.PhaseLoggedOut {
			return st
		}
	}
	if r := e.LoginRunner(); r != nil {
		return r.Status()
	}
	return st
}

// SubmitPassword completes two-step verification. The password is checked
// with SRP inside this process and never stored.
func (e *Engine) SubmitPassword(password string) error {
	r := e.LoginRunner()
	if r == nil {
		return mtproto.ErrNotReady
	}
	if password == "" {
		return errors.New("please enter your password")
	}
	return r.SubmitPassword(e.ctx, password)
}

// StartPhoneLogin adds one more account with a phone number in E.164 form
// (+ and the country code first). It returns once Telegram has sent the code; continue with
// SubmitCode. A QR code nobody scanned yet makes way for it. Telegram's errors
// are *mtproto.LoginError.
func (e *Engine) StartPhoneLogin(alias, phone string) (mtproto.PhoneCode, error) {
	if _, err := mtproto.NormalizePhone(phone); err != nil {
		return mtproto.PhoneCode{}, err // before anything is started
	}
	e.lifecycle.Lock()
	p, err := e.prepareLogin(mtproto.PhaseConnecting, mtproto.PhaseOffline, mtproto.PhaseLoggedOut, mtproto.PhaseQR)
	e.lifecycle.Unlock()
	if err != nil {
		return mtproto.PhoneCode{}, err
	}
	// Only a number that is really used names the account.
	return p.Runner.StartPhoneLogin(p.Context, phone, func() { p.setAlias(alias) })
}

// SubmitCode checks the code of StartPhoneLogin. The phase it returns says
// what is next: mtproto.PhasePassword means SubmitPassword. The code is never
// stored or logged.
func (e *Engine) SubmitCode(code string) (mtproto.Phase, error) {
	r := e.LoginRunner()
	if r == nil {
		return "", mtproto.ErrNotReady
	}
	return r.SubmitCode(e.ctx, code)
}

// CancelLogin leaves the 2FA password or phone code step. StartAddAccount or
// StartPhoneLogin then starts over.
func (e *Engine) CancelLogin() error {
	r := e.LoginRunner()
	if r == nil {
		return mtproto.ErrNotReady
	}
	return r.CancelLogin()
}

func (e *Engine) runnerOptions() mtproto.RunnerOptions {
	return mtproto.RunnerOptions{APIID: e.cfg.APIID(), APIHash: e.cfg.APIHash(), AppVersion: config.Version, Log: e.log.Printf,
		Dial:     e.proxy.DialContext,
		OnError:  e.opts.OnError,
		OnPhase:  e.opts.OnPhase,
		Lookback: func() time.Duration { return time.Duration(e.cfg.HistoryDays()) * 24 * time.Hour }}
}

func (e *Engine) run(r *accounts.AccountRuntime) {
	r.Go(func(ctx context.Context) { _ = e.opts.RunTelegram(ctx, r.Runner) })
}

func (e *Engine) restore() {
	e.lifecycle.Lock()
	defer e.lifecycle.Unlock()
	list := e.cfg.Accounts()
	for i, a := range list {
		db, err := e.manager.Open(a.ID)
		if err != nil {
			// Keep the error visible and removable. Never infer a unique owner
			// while any enabled index is unavailable.
			e.log.Printf("account index unavailable")
			e.manager.Publish(a.ID, accounts.NewRuntime(e.ctx))
			continue
		}
		if a.Enabled && !a.SyncPaused && e.manager.CheckLimit(list[:i+1]) != nil {
			r := accounts.NewRuntime(e.ctx)
			r.Store = db
			r.Suspended = true
			r.Runner = mtproto.NewRunner(mtproto.RunnerOptions{Paused: true})
			e.manager.Publish(a.ID, r)
			continue
		}
		e.restoreOne(a, db)
	}
	if _, err := e.manager.Get(0); err != nil && e.opts.Mode == Serve {
		e.newLogin()
	}
}

func (e *Engine) restoreOne(a config.Account, db *store.Store) {
	r := accounts.NewRuntime(e.ctx)
	r.Store = db
	o := e.runnerOptions()
	o.AccountID = a.ID
	o.Paused = a.SyncPaused
	o.Store = db
	o.Session = e.vault.Account(a.ID).SessionStorage()
	if old, err := e.manager.Get(a.ID); err == nil && old.Runner != nil {
		o.Pace = old.Runner.Pace()
	}
	r.Runner = mtproto.NewRunner(o)
	e.publish(a, r)
	if a.Enabled && !a.SyncPaused && e.opts.Mode != Manage {
		e.run(r)
	}
}

func (e *Engine) publish(a config.Account, r *accounts.AccountRuntime) {
	e.manager.Publish(a.ID, r)
	if e.opts.OnAccount != nil {
		e.opts.OnAccount(a.ID, r)
	}
}

// newLogin is called with lifecycle held. Only one temporary connection
// exists, regardless of how many UI clients request a code.
func (e *Engine) newLogin() {
	p := &login{AccountRuntime: accounts.NewRuntime(e.ctx)}
	o := e.runnerOptions()
	o.Session = &p.session
	o.ExceptIDs = e.signedInIDs
	o.Bind = func(id int64, name, user, masked string) (*store.Store, error) {
		return e.promote(p, config.Account{ID: id, DisplayName: name, Username: user, PhoneMasked: masked})
	}
	p.Runner = mtproto.NewRunner(o)
	e.pending = p
	e.lastLogin = LoginStatus{}
	ctx, cancel := context.WithCancel(p.Context)
	p.cancelTransport = cancel
	p.Go(func(context.Context) {
		defer p.session.Discard()
		defer cancel()
		_ = e.opts.RunTelegram(ctx, p.Runner)
	})
}

// signedInIDs lists the accounts whose Telegram session is live right now.
// Telegram refuses a QR sign-in for them, so an account that has to sign in
// again, or whose session was not checked (paused, connecting), is left out:
// promote recognises those as duplicates and refreshes them.
func (e *Engine) signedInIDs() []int64 {
	var ids []int64
	for _, a := range e.manager.List() {
		if a.Runner != nil && !a.SyncPaused && a.Runner.Status().Phase == mtproto.PhaseReady {
			ids = append(ids, a.ID)
		}
	}
	return ids
}

// StartAddAccount shows a QR code for one more account.
func (e *Engine) StartAddAccount(alias string) error {
	e.lifecycle.Lock()
	defer e.lifecycle.Unlock()
	p, err := e.prepareLogin(mtproto.PhaseLoggedOut)
	if err != nil {
		return err
	}
	p.setAlias(alias)
	p.Runner.StartLogin()
	return nil
}

// prepareLogin returns the connection for a new sign-in, with lifecycle held.
// One that was started already is reused only in the given phases.
func (e *Engine) prepareLogin(reuse ...mtproto.Phase) (*login, error) {
	if e.ctx == nil || e.ctx.Err() != nil || e.closing {
		return nil, mtproto.ErrNotReady
	}
	if _, err := e.cfg.ResolveCredentials(); err != nil {
		return nil, err
	}
	if e.pending != nil && e.pending.Runner.Status().LoginFailed {
		e.pending.Stop()
		e.pending = nil
	}
	if e.pending != nil && e.pending.started {
		if !slices.Contains(reuse, e.pending.Runner.Status().Phase) {
			return nil, &mtproto.LoginError{Code: mtproto.ClassLoginBusy, Message: "a login is already in progress"}
		}
		return e.pending, nil
	}
	if err := e.manager.CheckLimit(append(e.cfg.Accounts(), config.Account{Enabled: true})); err != nil && e.opts.Mode != Manage {
		expired := false
		for _, run := range e.manager.List() {
			if run.Runner != nil && run.Runner.Status().Phase == mtproto.PhaseLoggedOut {
				expired = true
				break
			}
		}
		if !expired {
			return nil, err
		}
	}
	if e.pending == nil {
		e.newLogin()
	}
	e.pending.started = true
	return e.pending, nil
}

// CancelAddAccount releases the temporary transport only. It never signs
// out a runtime that completed promotion before cancellation.
func (e *Engine) CancelAddAccount() error {
	e.lifecycle.Lock()
	p := e.pending
	if p == nil {
		e.lifecycle.Unlock()
		return errors.New("no login in progress")
	}
	e.pending = nil // nothing can be bound from here on
	e.lifecycle.Unlock()
	p.Runner.AbandonLogin()
	p.cancelTransport()
	p.Stop()
	e.lifecycle.Lock()
	defer e.lifecycle.Unlock()
	if _, err := e.manager.Get(0); err != nil && e.pending == nil && e.ctx.Err() == nil && !e.closing && e.opts.Mode == Serve {
		e.newLogin()
	}
	return nil
}

// AddAccountStatus is the progress of the sign-in, or its result.
func (e *Engine) AddAccountStatus() LoginStatus {
	e.lifecycle.Lock()
	defer e.lifecycle.Unlock()
	if e.pending != nil {
		return LoginStatus{Telegram: e.pending.Runner.Status()}
	}
	out := e.lastLogin
	if out.Account != nil {
		if run, err := e.manager.Get(out.Account.ID); err == nil {
			out.Account = &run.Account
			out.Telegram = run.Runner.Status()
			out.Telegram.QRURL = ""
		}
	}
	return out
}

// promote adopts the authorized connection itself. For a re-scan the
// previous writer must fully exit before the refreshed session is committed.
func (e *Engine) promote(p *login, a config.Account) (*store.Store, error) {
	e.lifecycle.Lock()
	defer e.lifecycle.Unlock()
	if p != e.pending || p.Context.Err() != nil || a.ID <= 0 {
		return nil, errors.New("invalid or expired login")
	}
	list := e.cfg.Accounts()
	prev, err := e.manager.Get(a.ID)
	duplicate := err == nil
	a.Enabled = true
	if duplicate {
		if prev.Store == nil || prev.Calls.Err() != nil {
			return nil, errors.New("account unavailable")
		}
		a.Alias, a.Color, a.Order, a.CreatedAt, a.SyncPaused = prev.Alias, prev.Color, prev.Order, prev.CreatedAt, prev.SyncPaused
		for i := range list {
			if list[i].ID == a.ID {
				list[i] = a
			}
		}
	} else {
		if alias := p.alias.Load(); alias != nil {
			a.Alias = *alias
		}
		a.CreatedAt = e.opts.Now().UTC()
		if len(list) > 0 {
			a.Order = list[len(list)-1].Order + 1
		}
		list = append(list, a)
	}
	if err := e.manager.CheckLimit(list); err != nil {
		return nil, err
	}
	var db *store.Store
	if duplicate {
		db = prev.Store
	} else {
		dir := vault.AccountDir(e.cfg.Dir(), a.ID)
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			return nil, errors.New("unexpected account directory; refusing to reuse local data")
		}
		db, err = e.manager.Open(a.ID)
		if err != nil {
			return nil, errors.Join(err, os.RemoveAll(dir))
		}
	}
	if duplicate {
		prev.Stop()
	}
	err = p.session.Promote(p.Context, e.vault.Account(a.ID), func() error { return e.cfg.SetAccounts(list) })
	if err != nil {
		if duplicate {
			e.restoreOne(prev.Account, db)
			return nil, err
		}
		return nil, errors.Join(err, db.Close(), os.RemoveAll(vault.AccountDir(e.cfg.Dir(), a.ID)))
	}
	p.Store = db
	if duplicate && prev.Runner != nil {
		p.Runner.Pace().Inherit(prev.Runner.Pace())
	}

	if len(list) == 1 && !duplicate {
		e.mcp.Activity().Clear()
	}
	if a.SyncPaused {
		// The sign-in runs inside p. Cancel without waiting on ourselves.
		p.Runner.SetPaused(true)
		p.cancelTransport()
	}
	e.publish(a, p.AccountRuntime)
	e.pending = nil
	e.lastLogin = LoginStatus{AlreadyConnected: duplicate, Account: &a}
	return db, nil
}

// Accounts is a snapshot of every registered account for the MCP tools.
func (e *Engine) Accounts() []mcp.Account {
	var out []mcp.Account
	for _, a := range e.manager.List() {
		if a.Store == nil {
			out = append(out, mcp.Account{Info: a.Account, Status: "error", Lifetime: a.Calls, Acquire: a.Acquire})
			continue
		}
		live := a.Runner.Status()
		status := string(live.Phase)
		if live.Phase == mtproto.PhaseReady {
			a.Username, a.DisplayName = live.Username, live.Account
		}
		if a.SyncPaused {
			status = "paused"
		}
		if a.Suspended {
			status = "account_limit"
		}
		if !a.Enabled {
			status = "disabled"
		}
		gateway := func() (*mtproto.Gateway, error) {
			if a.Calls.Err() != nil || a.SyncPaused {
				return nil, mtproto.ErrNotReady
			}
			return a.Runner.Gateway()
		}
		out = append(out, mcp.Account{Info: a.Account, Status: status, Store: a.Store, Lifetime: a.Calls, Acquire: a.Acquire,
			Drafter:     func() (mcp.Drafter, error) { return gateway() },
			Attachments: func() (mcp.AttachmentReader, error) { return gateway() },
			History: func() (mcp.HistoryReader, error) {
				if _, err := gateway(); err != nil {
					return nil, err
				}
				return a.Runner, nil
			}})
	}
	return out
}

// UpdateAccount changes the saved settings of one account and restarts its
// connection if it was paused, resumed, enabled or disabled.
func (e *Engine) UpdateAccount(id int64, change func(*config.Account)) error {
	e.lifecycle.Lock()
	defer e.lifecycle.Unlock()
	if e.closing {
		return errShutdown
	}
	list := e.cfg.Accounts()
	for i, a := range list {
		if a.ID != id {
			continue
		}
		run, err := e.manager.Get(id)
		if err != nil || run.Store == nil || run.Calls.Err() != nil {
			return errors.New("account unavailable")
		}
		change(&list[i])
		if list[i].ID != id {
			return errors.New("an account's ID can't change")
		}
		if err := e.manager.CheckLimit(list); err != nil && !list[i].SyncPaused {
			return err
		}
		if err := e.cfg.SetAccounts(list); err != nil {
			return err
		}
		if a.Enabled != list[i].Enabled || a.SyncPaused != list[i].SyncPaused || run.Suspended {
			run.Stop()
			e.restoreOne(list[i], run.Store)
		}
		return nil
	}
	return errors.New("account not found")
}

// SetAccountPaused disconnects an account and keeps its index, or resumes it.
func (e *Engine) SetAccountPaused(id int64, paused bool) error {
	return e.UpdateAccount(id, func(a *config.Account) { a.SyncPaused = paused })
}

// LogoutResult reports what sign-out did.
type LogoutResult struct {
	TelegramSignedOut bool   `json:"telegram_signed_out"`
	Note              string `json:"note,omitempty"`
}

// RemoveAccount signs one account out and deletes its session, index and rules.
func (e *Engine) RemoveAccount(id int64) (LogoutResult, error) {
	var res LogoutResult
	if id <= 0 {
		return res, errors.New("account id required")
	}
	e.lifecycle.Lock()
	if e.closing {
		e.lifecycle.Unlock()
		return res, errShutdown
	}
	a, err := e.manager.Get(id)
	if err != nil || a.Calls.Err() != nil {
		e.lifecycle.Unlock()
		return res, errors.New("account unavailable")
	}
	a.BeginDrain()
	e.removals.Add(1)
	defer e.removals.Done()
	e.lifecycle.Unlock()

	// Reject new calls and drain existing ones before touching Telegram.
	// No service-wide lock is held over the RPC.
	a.Drain()
	ctx, cancel := context.WithTimeout(e.ctx, 10*time.Second)
	var gw *mtproto.Gateway
	if a.Runner != nil {
		gw, _ = a.Runner.Gateway()
	}
	if gw != nil {
		res.TelegramSignedOut = gw.LogOut(ctx) == nil
	} else {
		a.Stop()
		o := e.runnerOptions()
		o.AccountID, o.RevokeOnly, o.Session = id, true, e.vault.Account(id).SessionStorage()
		// Without app credentials only the local data can be removed.
		if _, loadErr := o.Session.LoadSession(ctx); loadErr == nil && o.APIID != 0 {
			res.TelegramSignedOut = e.opts.RevokeTelegram(ctx, mtproto.NewRunner(o)) == nil
		}
	}
	cancel()
	if !res.TelegramSignedOut {
		res.Note = "Telegram sign-out could not be confirmed. GramCrew Local may still be listed in Telegram → Devices."
	}

	e.lifecycle.Lock()
	defer e.lifecycle.Unlock()
	err = e.manager.Remove(id)
	if _, lookupErr := e.manager.Get(id); lookupErr == nil {
		a.Stop()
		if a.Store != nil {
			e.restoreOne(a.Account, a.Store)
		} else {
			e.manager.Publish(id, accounts.NewRuntime(e.ctx))
		}
		return res, err
	}
	if e.opts.OnRemoved != nil {
		err = errors.Join(err, e.opts.OnRemoved(id))
	}
	e.mcp.ForgetAccount(id)
	if e.lastLogin.Account != nil && e.lastLogin.Account.ID == id {
		e.lastLogin = LoginStatus{}
	}
	if len(e.cfg.Accounts()) == 0 {
		err = errors.Join(err, e.vault.Destroy())
		e.mcp.Reset(nil)
	}
	if _, noAccount := e.manager.Get(0); noAccount != nil && e.pending == nil && e.ctx.Err() == nil && !e.closing && e.opts.Mode == Serve {
		e.newLogin()
	}
	return res, err
}
