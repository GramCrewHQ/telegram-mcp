// Package engine runs GramCrew without a user interface: Telegram
// connections, account sign-in and removal, the MCP server and the local
// daemon API. The CLI drives it directly; an app with its own interface
// embeds it and adds what it needs through Options and the exported methods.
package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/accounts"
	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/daemon"
	"github.com/GramCrewHQ/telegram-mcp/core/diag"
	"github.com/GramCrewHQ/telegram-mcp/core/mcp"
	"github.com/GramCrewHQ/telegram-mcp/core/mtproto"
	"github.com/GramCrewHQ/telegram-mcp/core/vault"
)

// LogFileName is the local debug log inside the data dir.
const LogFileName = "gramcrew.log"

// Mode is what an Engine is started for.
type Mode int

const (
	// Serve runs until it is shut down: the desktop app and `gramcrew serve`.
	Serve Mode = iota
	// Temporary serves too, but steps aside when a Serve or Manage engine
	// wants the data dir: `gramcrew mcp`, which lives as long as one AI app.
	Temporary
	// Manage signs accounts in or out and serves nobody meanwhile.
	Manage
)

// Options configures an Engine.
type Options struct {
	Config  *config.Config
	Keyring vault.Keyring
	Mode    Mode
	Now     func() time.Time
	// OnYield is called once when a Temporary engine has to step aside; it
	// must end in Shutdown.
	OnYield func()
	// OnError receives the class (mtproto.ErrorClass) of every connection,
	// sign-in and sync error. Optional.
	OnError func(class string)
	// OnPhase fires after a Telegram connection or sign-in changed its phase.
	// Optional; it must not block or call the engine.
	OnPhase func()
	// OnAccount is called when an account's runtime is (re)started, so an app
	// can run its own workers for as long with r.Go. Optional; it must not
	// call back into the engine's account methods.
	OnAccount func(id int64, r *accounts.AccountRuntime)
	// OnRemoved is called after an account and its data are gone. Optional;
	// the same restriction applies.
	OnRemoved func(id int64) error
	// RunTelegram runs one Telegram connection; defaults to r.Run. Tests
	// replace it to stay offline.
	RunTelegram func(ctx context.Context, r *mtproto.Runner) error
	// RevokeTelegram runs one identity-checked sign-out without syncing.
	RevokeTelegram func(ctx context.Context, r *mtproto.Runner) error
}

// Engine wires the core modules together.
type Engine struct {
	opts    Options
	cfg     *config.Config
	manager *accounts.AccountManager
	vault   *vault.Vault
	mcp     *mcp.Server
	log     *diag.Log
	proxy   *Proxy

	lifecycle sync.Mutex // serializes sign-in, removal and settings of accounts
	pending   *login
	lastLogin LoginStatus
	closing   bool           // set by Shutdown; no account changes after it
	removals  sync.WaitGroup // RemoveAccount calls, which leave lifecycle while Telegram answers

	ctx       context.Context
	cancel    context.CancelFunc
	claim     *daemon.Instance
	port      net.Listener
	stopServe context.CancelFunc
	served    chan struct{}
	shutdown  sync.Once
}

// New prepares an engine; Start brings it to life.
func New(o Options) (*Engine, error) {
	if o.Config == nil || o.Keyring == nil {
		return nil, errors.New("engine: config and keyring are required")
	}
	if (o.Mode == Temporary) != (o.OnYield != nil) {
		return nil, errors.New("engine: OnYield goes with the Temporary mode")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.RunTelegram == nil {
		o.RunTelegram = func(ctx context.Context, r *mtproto.Runner) error { return r.Run(ctx) }
	}
	if o.RevokeTelegram == nil {
		o.RevokeTelegram = o.RunTelegram
	}
	logf, err := diag.Open(filepath.Join(o.Config.Dir(), LogFileName), diag.MaxBytes, o.Now)
	if err != nil {
		return nil, fmt.Errorf("could not open the debug log: %w", err)
	}
	e := &Engine{opts: o, cfg: o.Config, manager: accounts.New(o.Config), vault: vault.New(o.Keyring, o.Config.Dir()), log: logf}
	e.proxy = NewProxy(o.Config, o.Keyring)
	e.proxy.redact = logf.Redact
	e.mcp, err = mcp.NewCoreServer(config.Version, mcp.Deps{Accounts: e.Accounts, Now: o.Now, Filters: e.cfg.Filters, OpenAttachments: e.cfg.OpenAttachments, TokenSaver: e.cfg.TokenSaver})
	if err != nil {
		_ = logf.Close()
		return nil, err
	}
	return e, nil
}

// Start takes the data dir, opens every account and serves MCP and the
// daemon API. The error is daemon.ErrRunning when another GramCrew owns the
// data dir, mcp.ErrPortInUse when another program has the MCP port and
// config.ErrMissingCredentials when it can't connect to Telegram (in the
// Manage mode StartAddAccount returns that). Call Shutdown in any case.
func (e *Engine) Start(ctx context.Context) error {
	e.ctx, e.cancel = context.WithCancel(ctx)
	if err := e.start(); err != nil {
		e.log.Printf("start: %v", err)
		e.cancel()
		return err
	}
	return nil
}

func (e *Engine) start() (err error) {
	take := func(dir string) (*daemon.Instance, error) { return daemon.Claim(e.ctx, dir) }
	if e.opts.Mode == Temporary {
		take = daemon.TryClaim
	}
	if e.claim, e.port, err = own(e.cfg, take); err != nil {
		return err
	}
	// Only now: next to a running instance the credentials don't matter.
	if e.opts.Mode != Manage {
		if _, err := e.cfg.ResolveCredentials(); err != nil {
			return err
		}
	}
	e.log.Redact(e.cfg.MCPToken())
	e.log.Redact(e.cfg.APIHash())
	e.log.Printf("start: GramCrew %s (%s/%s), Telegram app credentials from %s, MCP port %d",
		config.Version, runtime.GOOS, runtime.GOARCH, cmp.Or(e.cfg.CredentialSource(), "nowhere"), e.cfg.MCPPort())
	// Do not route a shared chat while only part of the registry is visible.
	e.restore()
	if e.opts.Mode == Manage {
		return nil
	}
	serveCtx, stop := context.WithCancel(e.ctx)
	e.stopServe, e.served = stop, make(chan struct{})
	go func() {
		defer close(e.served)
		if err := mcp.Serve(serveCtx, &heldPort{Listener: e.port}, e.mcp.HTTPHandler(e.cfg.MCPToken())); err != nil {
			e.log.Printf("mcp: %v", err)
		}
	}()
	return e.claim.Serve(daemon.Options{
		Version: config.Version, MCPEndpoint: mcp.Endpoint(e.cfg.MCPPort()),
		Backend: backend{e}, MCP: e.mcp.HTTPHandler, OnYield: e.opts.OnYield,
	})
}

// own makes this process the only one that may open the accounts of a data
// dir. The caller closes whatever is returned, also with an error.
func own(cfg *config.Config, take func(dir string) (*daemon.Instance, error)) (*daemon.Instance, net.Listener, error) {
	claim, err := take(cfg.Dir())
	if err != nil {
		return nil, nil, err
	}
	// The previous owner may have changed the registry before it left.
	if err := cfg.Reload(); err != nil {
		return claim, nil, err
	}
	// Versions without the daemon API know each other by this port only.
	port, err := mcp.Listen(cfg.MCPPort())
	return claim, port, err
}

// heldPort stops accepting on Close but keeps the port taken. An app version
// that knows no lock may start as soon as the port is free, so Shutdown frees
// it together with the data dir, after the last write.
type heldPort struct {
	net.Listener
	closed atomic.Bool
}

func (p *heldPort) Accept() (net.Conn, error) {
	c, err := p.Listener.Accept()
	if p.closed.Load() {
		if err == nil {
			_ = c.Close()
		}
		return nil, net.ErrClosed
	}
	return c, err
}

func (p *heldPort) Close() error {
	p.closed.Store(true)
	return p.Listener.(*net.TCPListener).SetDeadline(time.Unix(1, 0)) // wakes Accept
}

// Shutdown finishes the requests in progress, disconnects Telegram, closes
// every index and only then lets another program take the data dir.
func (e *Engine) Shutdown() {
	e.shutdown.Do(func() {
		if e.claim != nil {
			e.claim.Unpublish()
		}
		if e.stopServe != nil {
			e.stopServe()
			<-e.served
		}
		e.lifecycle.Lock()
		p := e.pending
		e.pending, e.closing = nil, true
		e.lifecycle.Unlock()
		if p != nil {
			p.Runner.AbandonLogin() // while it is still connected
		}
		if e.cancel != nil {
			e.cancel()
		}
		e.removals.Wait() // they write the registry and delete files
		if p != nil {
			p.Stop()
		}
		for _, a := range e.manager.List() {
			_ = a.Close()
		}
		if e.port != nil {
			_ = e.port.Close()
		}
		e.log.Printf("shutdown")
		_ = e.log.Close()
		if e.claim != nil {
			_ = e.claim.Close()
		}
	})
}

// MCP is the MCP server.
func (e *Engine) MCP() *mcp.Server { return e.mcp }

// Log is the local debug log.
func (e *Engine) Log() *diag.Log { return e.log }

// Manager holds the running accounts.
func (e *Engine) Manager() *accounts.AccountManager { return e.manager }
