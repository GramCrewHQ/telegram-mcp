package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/mtproto"
	"github.com/GramCrewHQ/telegram-mcp/core/netproxy"
	"github.com/GramCrewHQ/telegram-mcp/core/netproxy/proxytest"
	"github.com/GramCrewHQ/telegram-mcp/core/vault"
)

const proxyPassword = "hunter2-hunter2"

func proxyConfig(t *testing.T, vars map[string]string) *config.Config {
	t.Helper()
	cfg, err := config.Open(t.TempDir(), func(k string) string { return vars[k] })
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func text(s string) *string { return &s }

func savedAs(t *testing.T, kr vault.Keyring) string {
	t.Helper()
	pw, err := kr.Get(vault.Service, vault.ProxyAccount)
	if err != nil && !errors.Is(err, vault.ErrKeyNotFound) {
		t.Fatal(err)
	}
	if pw == "" {
		return ""
	}
	var v secret
	if err := json.Unmarshal([]byte(pw), &v); err != nil {
		t.Fatal(err)
	}
	return v.Password
}

func TestTheProxyPasswordIsOnlyInTheKeychain(t *testing.T) {
	kr := vault.NewMemoryKeyring()
	cfg := proxyConfig(t, nil)
	p := NewProxy(cfg, kr)
	own := ProxyChoice{Mode: netproxy.Manual, Type: netproxy.SOCKS5, Host: "10.0.0.1", Port: 1080, Username: "ann", Password: text(proxyPassword)}
	set := func(c ProxyChoice) netproxy.Settings {
		t.Helper()
		if err := p.Set(c); err != nil {
			t.Fatal(err)
		}
		again, err := config.Open(cfg.Dir(), func(string) string { return "" })
		if err != nil {
			t.Fatal(err)
		}
		return again.Proxy()
	}
	if s := set(own); !s.HasPassword || s.Username != "ann" || savedAs(t, kr) != proxyPassword {
		t.Fatalf("%+v", s)
	}
	raw, err := os.ReadFile(filepath.Join(cfg.Dir(), config.FileName))
	if err != nil || strings.Contains(string(raw), proxyPassword) {
		t.Fatal("config.json has the password", err)
	}
	// The other modes keep it for later.
	for _, m := range []netproxy.Mode{netproxy.Auto, netproxy.Off} {
		if s := set(ProxyChoice{Mode: m}); s.Mode != m || s.Host != "10.0.0.1" || !s.HasPassword || savedAs(t, kr) == "" {
			t.Fatalf("%s: %+v", m, s)
		}
	}
	keep := own
	keep.Type, keep.Password = netproxy.HTTP, nil
	if s := set(keep); !s.HasPassword || s.Type != netproxy.HTTP || savedAs(t, kr) != proxyPassword {
		t.Fatalf("not kept: %+v", s)
	}
	for _, elsewhere := range []func(*ProxyChoice){func(c *ProxyChoice) { c.Host = "10.0.0.2" }, func(c *ProxyChoice) { c.Port++ }} {
		moved := keep
		elsewhere(&moved)
		if s := set(moved); s.HasPassword || savedAs(t, kr) != "" {
			t.Fatalf("another proxy was given the password: %+v", s)
		}
		set(own)
	}
	other := keep
	other.Username = "bob"
	if s := set(other); s.HasPassword || savedAs(t, kr) != "" {
		t.Fatalf("ann's password was given to bob: %+v", s)
	}
	set(own)
	none := own
	none.Password = text("")
	if s := set(none); s.HasPassword || savedAs(t, kr) != "" {
		t.Fatalf("not removed: %+v", s)
	}
	bad := own
	bad.Host = ""
	if err := p.Set(bad); err == nil || cfg.Proxy().Host != "10.0.0.1" {
		t.Fatal("a proxy without an address was saved", err)
	}
}

// brokenKeyring is a keychain that is locked.
type brokenKeyring struct{ vault.Keyring }

func (brokenKeyring) Set(string, string, string) error { return errors.New("locked: " + proxyPassword) }
func (brokenKeyring) Get(string, string) (string, error) {
	return "", errors.New("locked")
}

func TestALockedKeychainSavesNothingAndConnectsNowhere(t *testing.T) {
	cfg := proxyConfig(t, nil)
	p := NewProxy(cfg, brokenKeyring{})
	err := p.Set(ProxyChoice{Mode: netproxy.Manual, Type: netproxy.HTTP, Host: "10.0.0.1", Port: 1, Username: "ann", Password: text(proxyPassword)})
	if err == nil || strings.Contains(err.Error(), proxyPassword) || cfg.Proxy().Mode != netproxy.Auto {
		t.Fatal(err, cfg.Proxy())
	}
	if err := cfg.SetProxy(netproxy.Settings{Mode: netproxy.Manual, Type: netproxy.HTTP, Host: "10.0.0.1", Port: 1, Username: "ann", HasPassword: true}); err != nil {
		t.Fatal(err)
	}
	if st := p.Status(t.Context()); st.Code != string(netproxy.BadSettings) {
		t.Fatalf("%+v", st)
	}
	if _, err := p.DialContext(t.Context(), "tcp", "telegram.test:443"); err == nil {
		t.Fatal("connected without the password")
	}
}

// hookedKeyring runs something in the middle of a save, or fails to delete.
type hookedKeyring struct {
	vault.Keyring
	onSet     func()
	deleteErr error
}

func (k *hookedKeyring) Set(service, user, secret string) error {
	if k.onSet != nil {
		k.onSet()
	}
	return k.Keyring.Set(service, user, secret)
}

func (k *hookedKeyring) Delete(service, user string) error {
	if k.deleteErr != nil {
		return k.deleteErr
	}
	return k.Keyring.Delete(service, user)
}

func TestAnOldPasswordThatCannotBeRemovedKeepsTheOldSettings(t *testing.T) {
	kr := &hookedKeyring{Keyring: vault.NewMemoryKeyring()}
	cfg := proxyConfig(t, nil)
	p := NewProxy(cfg, kr)
	if err := p.Set(ProxyChoice{Mode: netproxy.Manual, Type: "http", Host: "10.0.0.1", Port: 1, Username: "ann", Password: text(proxyPassword)}); err != nil {
		t.Fatal(err)
	}
	kr.deleteErr = errors.New("locked")
	err := p.Set(ProxyChoice{Mode: netproxy.Manual, Type: "http", Host: "10.0.0.2", Port: 1})
	if s := cfg.Proxy(); err == nil || s.Host != "10.0.0.1" || !s.HasPassword || savedAs(t, kr) != proxyPassword {
		t.Fatalf("%v %+v", err, s)
	}
}

// A connection that starts during a save uses the old proxy with the old
// password or the new one with the new, never a mix.
func TestTheNewPasswordNeverGoesToTheOldProxy(t *testing.T) {
	before, after := proxytest.Start(t, "socks5", ""), proxytest.Start(t, "socks5", "")
	kr := &hookedKeyring{Keyring: vault.NewMemoryKeyring()}
	p := NewProxy(proxyConfig(t, nil), kr)
	if err := p.Set(ProxyChoice{Mode: netproxy.Manual, Type: "socks5", Host: before.Host, Port: before.Port, Username: "ann", Password: text("old")}); err != nil {
		t.Fatal(err)
	}
	before.RequireAuth("ann", proxyPassword) // lets in only who has the new one
	after.RequireAuth("ann", proxyPassword)
	done := make(chan struct{})
	kr.onSet = func() {
		go func() {
			defer close(done)
			_, _ = p.DialContext(context.Background(), "tcp", "telegram.test:443")
		}()
		time.Sleep(100 * time.Millisecond)
	}
	if err := p.Set(ProxyChoice{Mode: netproxy.Manual, Type: "socks5", Host: after.Host, Port: after.Port, Username: "ann", Password: text(proxyPassword)}); err != nil {
		t.Fatal(err)
	}
	<-done
	if len(before.Targets()) != 0 {
		t.Fatal("the old proxy got the new password")
	}
	if _, err := p.DialContext(t.Context(), "tcp", "telegram.test:443"); len(after.Targets()) == 0 {
		t.Fatal("the new proxy didn't get it", err)
	}
}

// The keychain has one entry for all data folders, and a crash can come
// between it and config.json.
func TestAPasswordOfAnotherProxyIsNotSent(t *testing.T) {
	first, second := proxytest.Start(t, "http", ""), proxytest.Start(t, "http", "")
	first.RequireAuth("ann", "two") // lets in only who has the password of the second
	kr := vault.NewMemoryKeyring()
	cfg := proxyConfig(t, nil)
	choice := func(x *proxytest.Proxy, pw string) ProxyChoice {
		return ProxyChoice{Mode: netproxy.Manual, Type: "http", Host: x.Host, Port: x.Port, Username: "ann", Password: text(pw)}
	}
	if err := NewProxy(cfg, kr).Set(choice(first, "one")); err != nil {
		t.Fatal(err)
	}
	if err := NewProxy(proxyConfig(t, nil), kr).Set(choice(second, "two")); err != nil {
		t.Fatal(err)
	}
	p := NewProxy(cfg, kr) // after a restart
	_, err := p.DialContext(t.Context(), "tcp", "telegram.test:443")
	var problem *netproxy.Error
	if !errors.As(err, &problem) || problem.Reason != netproxy.BadSettings || len(first.Targets()) != 0 {
		t.Fatal(err, first.Targets())
	}
}

func TestAProxyTestUsesWhatIsTypedAndSavesNothing(t *testing.T) {
	refuses := proxytest.Start(t, "http", "")
	refuses.RequireAuth("ann", proxyPassword)
	cfg := proxyConfig(t, map[string]string{"ALL_PROXY": "socks5://10.0.0.1:1"})
	kr := vault.NewMemoryKeyring()
	p := NewProxy(cfg, kr)
	c := ProxyChoice{Mode: netproxy.Manual, Type: "http", Host: refuses.Host, Port: refuses.Port, Username: "ann", Password: text(proxyPassword)}
	res := p.Test(t.Context(), c)
	if res.Code != string(netproxy.Refused) || res.Used.Address != refuses.Address() || len(refuses.Targets()) == 0 {
		t.Fatalf("%+v", res)
	}
	c.Password = text("wrong")
	if res := p.Test(t.Context(), c); res.Code != string(netproxy.Auth) {
		t.Fatalf("%+v", res)
	}
	if cfg.Proxy().Mode != netproxy.Auto || savedAs(t, kr) != "" {
		t.Fatal("the test saved something")
	}
	if st := p.Status(t.Context()); st.Current != (netproxy.Route{Source: netproxy.FromEnv, Type: "socks5", Address: "10.0.0.1:1"}) {
		t.Fatalf("%+v", st)
	}
}

// Before the first sign-in the engine already connects through the proxy, and
// a saved change is used without a restart. The log never names it.
func TestTheEngineConnectsThroughTheProxyAndFollowsAChange(t *testing.T) {
	one, two := proxytest.Start(t, "socks5", ""), proxytest.Start(t, "http", "")
	two.RequireAuth("ann", proxyPassword)
	dir := t.TempDir()
	vars := map[string]string{"ALL_PROXY": one.URL(), config.EnvAPIID: "1", config.EnvAPIHash: "0123456789abcdef0123456789abcdef"}
	raw := fmt.Sprintf(`{"mcp_port":%d}`, freePort(t))
	if err := os.WriteFile(filepath.Join(dir, config.FileName), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(dir, func(k string) string { return vars[k] })
	if err != nil {
		t.Fatal(err)
	}
	e, err := New(Options{Config: cfg, Keyring: vault.NewMemoryKeyring(), Mode: Serve})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Shutdown()
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: %+v", what, e.TelegramStatus())
			}
		}
	}
	wait("the proxy of the environment", func() bool { return len(one.Targets()) > 0 })
	wait("the problem on the screen", func() bool { return e.TelegramStatus().ErrorCode == string(netproxy.Refused) })
	if err := e.SetProxy(ProxyChoice{Mode: netproxy.Manual, Type: "http", Host: two.Host, Port: two.Port, Username: "ann", Password: text(proxyPassword)}); err != nil {
		t.Fatal(err)
	}
	wait("the new proxy", func() bool { return len(two.Targets()) > 0 })
	wait("the problem of the new one", func() bool { return e.TelegramStatus().Phase == mtproto.PhaseOffline })
	log, err := e.Log().Tail(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{proxyPassword, "ann", one.Address(), two.Address()} {
		if strings.Contains(log, secret) {
			t.Fatalf("the log has %q:\n%s", secret, log)
		}
	}
}

// The network interface in an IPv6 address counts as it is written: %eth and
// %ETH may be two networks.
func TestAPasswordStaysWithItsNetworkInterface(t *testing.T) {
	kr := vault.NewMemoryKeyring()
	p := NewProxy(proxyConfig(t, nil), kr)
	c := ProxyChoice{Mode: netproxy.Manual, Type: "http", Host: "fe80::1%eth", Port: 8080, Username: "ann", Password: text(proxyPassword)}
	if err := p.Set(c); err != nil {
		t.Fatal(err)
	}
	c.Host, c.Password = "fe80::1%ETH", nil
	if s, err := p.merge(c); err != nil || s.HasPassword {
		t.Fatalf("%+v, %v", s, err)
	}
}
