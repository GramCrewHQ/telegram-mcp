package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"

	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/daemon"
	"github.com/GramCrewHQ/telegram-mcp/core/mcp"
	"github.com/GramCrewHQ/telegram-mcp/core/mtproto"
	"github.com/GramCrewHQ/telegram-mcp/core/netproxy"
	"github.com/GramCrewHQ/telegram-mcp/core/vault"
)

// ProxyChoice is what the user picks. In the automatic mode and with the proxy
// off only Mode counts, and the saved proxy stays for later.
type ProxyChoice struct {
	Mode     netproxy.Mode `json:"mode"`
	Type     string        `json:"type"`
	Host     string        `json:"host"`
	Port     int           `json:"port"`
	Username string        `json:"username"`
	// Password is nil to keep the saved one, as long as Host, Port and Username
	// are the same.
	Password *string `json:"password"`
}

// ProxyStatus is the choice and what it means right now.
type ProxyStatus struct {
	Settings netproxy.Settings `json:"settings"`
	Current  netproxy.Route    `json:"current"`
	// Code and Error say why nothing can connect with these settings.
	Code  string `json:"code,omitempty"`
	Error string `json:"error,omitempty"`
}

// ProxyTest is the result of a connection test. Code is "" if Telegram
// answered. Used is the way the test took.
type ProxyTest struct {
	Used  netproxy.Route `json:"used"`
	Code  string         `json:"code,omitempty"`
	Error string         `json:"error,omitempty"`
}

// Proxy keeps the proxy settings: the password in the keychain, the rest in
// config.json.
type Proxy struct {
	cfg    *config.Config
	kr     vault.Keyring
	redact func(secret string)

	mu     sync.Mutex
	secret *secret // of the keychain, once it was needed
}

// secret is the keychain entry. It says whose password it is, because the
// settings are saved apart from it: after a crash between the two, during a
// change, or with several data folders, it may not be that of the proxy in
// config.json. It must not be sent to that one then.
type secret struct {
	For      string `json:"for"`
	Password string `json:"password"`
}

// owner is the proxy and the user a password is for.
func owner(s netproxy.Settings) string {
	return s.Username + "@" + net.JoinHostPort(s.Host, strconv.Itoa(s.Port))
}

// NewProxy is for a program that runs no Engine.
func NewProxy(cfg *config.Config, kr vault.Keyring) *Proxy { return &Proxy{cfg: cfg, kr: kr} }

var errOtherPassword = errors.New("the saved password is for another proxy")

// password is the saved one for s.
func (p *Proxy) password(s netproxy.Settings) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.secret == nil {
		raw, err := p.kr.Get(vault.Service, vault.ProxyAccount)
		if err != nil {
			return "", err
		}
		var v secret
		if json.Unmarshal([]byte(raw), &v) != nil {
			return "", errOtherPassword
		}
		if p.redact != nil {
			p.redact(v.Password)
		}
		p.secret = &v
	}
	if p.secret.For != owner(s) {
		p.secret = nil // another program may save the right one
		return "", errOtherPassword
	}
	return p.secret.Password, nil
}

// dialer connects with s and the saved password, or the one just typed.
func (p *Proxy) dialer(s netproxy.Settings, typed *string) *netproxy.Dialer {
	return &netproxy.Dialer{
		Settings: func() netproxy.Settings { return s },
		Getenv:   p.cfg.Getenv,
		Password: func() (string, error) {
			if typed != nil {
				return *typed, nil
			}
			return p.password(s)
		},
	}
}

// DialContext connects the way the user chose, for every connection that
// leaves this computer. Problems of the proxy are a *netproxy.Error.
func (p *Proxy) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return p.dialer(p.cfg.Proxy(), nil).DialContext(ctx, network, addr)
}

// Status says which proxy is in use.
func (p *Proxy) Status(ctx context.Context) ProxyStatus {
	st := ProxyStatus{Settings: p.cfg.Proxy()}
	var err error
	if st.Current, err = p.dialer(st.Settings, nil).Current(ctx); err != nil {
		st.Code, st.Error = mtproto.ProbeResult(err)
	}
	return st
}

// merge turns a choice into settings. A saved password goes on only with the
// same proxy and username: another proxy must not get it.
func (p *Proxy) merge(c ProxyChoice) (netproxy.Settings, error) {
	was := p.cfg.Proxy()
	if c.Mode = cmp.Or(c.Mode, netproxy.Auto); c.Mode != netproxy.Manual {
		was.Mode = c.Mode
		return was.Normalize()
	}
	typed := c.Password != nil && *c.Password != ""
	if typed && len(*c.Password) > 255 { // SOCKS5 has no room for more
		return netproxy.Settings{}, &netproxy.Error{Reason: netproxy.BadSettings}
	}
	s, err := netproxy.Settings{Mode: c.Mode, Type: c.Type, Host: c.Host, Port: c.Port, Username: c.Username, HasPassword: typed}.Normalize()
	if c.Password == nil && was.HasPassword && owner(was) == owner(s) {
		s.HasPassword = true
	}
	return s, err
}

// Set saves a choice. It applies to the next connection.
func (p *Proxy) Set(c ProxyChoice) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	s, err := p.merge(c)
	if err != nil {
		return err
	}
	undo := func() {}
	add := s.Mode == netproxy.Manual && s.HasPassword && c.Password != nil
	if remove := p.cfg.Proxy().HasPassword && !s.HasPassword; add || remove {
		old, err := p.kr.Get(vault.Service, vault.ProxyAccount)
		switch {
		case err == nil:
			undo = func() { _ = p.kr.Set(vault.Service, vault.ProxyAccount, old) }
		case errors.Is(err, vault.ErrKeyNotFound):
			undo = func() { _ = p.kr.Delete(vault.Service, vault.ProxyAccount) }
		default:
			return errKeychain
		}
		p.secret = nil // read again when it is needed
		if add {
			raw, _ := json.Marshal(secret{For: owner(s), Password: *c.Password})
			err = p.kr.Set(vault.Service, vault.ProxyAccount, string(raw))
		} else {
			err = p.kr.Delete(vault.Service, vault.ProxyAccount)
		}
		if err != nil {
			return errKeychain
		}
	}
	if err := p.cfg.SetProxy(s); err != nil {
		undo() // if that fails too, the password is not used: it is for another proxy
		return fmt.Errorf("could not save the proxy settings: %w", err)
	}
	return nil
}

// errKeychain has no cause: its text may hold the password.
var errKeychain = errors.New("could not change the proxy password in the system keychain")

// Test tries a choice without saving it.
func (p *Proxy) Test(ctx context.Context, c ProxyChoice) ProxyTest {
	var t ProxyTest
	s, err := p.merge(c)
	if err == nil {
		d := p.dialer(s, c.Password)
		if t.Used, err = d.Current(ctx); err == nil {
			err = mtproto.Probe(ctx, d.DialContext)
		}
	}
	t.Code, t.Error = mtproto.ProbeResult(err)
	return t
}

// Proxy is the engine's own; use SetProxy to change it.
func (e *Engine) Proxy() *Proxy { return e.proxy }

// SetProxy saves how to connect and reconnects every account.
func (e *Engine) SetProxy(c ProxyChoice) error {
	e.lifecycle.Lock()
	closing := e.closing
	e.lifecycle.Unlock()
	if closing {
		return errShutdown
	}
	// Without the lock: the keychain may ask the user first.
	if err := e.proxy.Set(c); err != nil {
		return err
	}
	e.log.Printf("proxy: mode=%s", e.cfg.Proxy().Mode)
	e.lifecycle.Lock()
	defer e.lifecycle.Unlock()
	for _, a := range e.manager.List() {
		if a.Runner != nil {
			a.Runner.Reconnect()
		}
	}
	if e.pending != nil {
		e.pending.Runner.Reconnect()
	}
	return nil
}

// SetProxy saves how to connect, for a program that runs no Engine. It follows
// the rules of Start, like SetCredentials.
func SetProxy(ctx context.Context, dir string, getenv func(string) string, kr vault.Keyring, c ProxyChoice) error {
	return whileIdle(ctx, dir, getenv, func(cfg *config.Config) error { return NewProxy(cfg, kr).Set(c) })
}

// whileIdle changes config.json while no instance runs: a running one keeps
// the settings in memory and would write the old ones back.
func whileIdle(ctx context.Context, dir string, getenv func(string) string, change func(*config.Config) error) error {
	claim, err := daemon.Claim(ctx, dir)
	if err != nil {
		return err
	}
	defer claim.Close()
	cfg, err := config.Open(dir, getenv)
	if err != nil {
		return err
	}
	port, err := mcp.Listen(cfg.MCPPort())
	if err != nil {
		return err
	}
	defer port.Close()
	return change(cfg)
}
