package netproxy

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/netproxy/proxytest"
)

const target = "telegram.test:443" // only the fake proxies know the way

// echo answers every line with itself.
func echo(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	return ln.Addr().String()
}

func talks(t *testing.T, d *Dialer, addr string) {
	t.Helper()
	c, err := d.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := io.WriteString(c, "ping"); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 4)
	if _, err := io.ReadFull(c, b); err != nil || string(b) != "ping" {
		t.Fatalf("%q %v", b, err)
	}
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func noSystem(context.Context) (System, error) { return System{}, nil }

func system(s System) func(context.Context) (System, error) {
	return func(context.Context) (System, error) { return s, nil }
}

func manual(p *proxytest.Proxy, user string, hasPassword bool) func() Settings {
	return func() Settings {
		return Settings{Mode: Manual, Type: p.Type, Host: p.Host, Port: p.Port, Username: user, HasPassword: hasPassword}
	}
}

func password(pw string) func() (string, error) { return func() (string, error) { return pw, nil } }

func reason(err error) Reason {
	var e *Error
	if errors.As(err, &e) {
		return e.Reason
	}
	return ""
}

func TestManualProxyCarriesTheConnection(t *testing.T) {
	for _, kind := range []string{SOCKS5, HTTP} {
		for _, auth := range []string{"", "s3cr3t:p@ss/word"} {
			t.Run(kind+"/"+auth, func(t *testing.T) {
				p := proxytest.Start(t, kind, echo(t))
				d := &Dialer{Settings: manual(p, "", false), Getenv: env(nil), System: noSystem}
				if auth != "" {
					p.RequireAuth("ann", auth)
					d.Settings, d.Password = manual(p, "ann", true), password(auth)
				}
				talks(t, d, target)
				if got := p.Targets(); len(got) != 1 || got[0] != target {
					t.Fatalf("the proxy was asked for %v", got)
				}
			})
		}
	}
}

// A proxy that doesn't work is reported. The connection never goes around it.
func TestAProxyThatFailsIsNeverBypassed(t *testing.T) {
	direct := echo(t)
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := closed.Addr().(*net.TCPAddr).Port
	_ = closed.Close()
	for _, kind := range []string{SOCKS5, HTTP} {
		other := map[string]string{SOCKS5: HTTP, HTTP: SOCKS5}[kind]
		locked := proxytest.Start(t, kind, direct)
		locked.RequireAuth("ann", "right-password")
		refusing := proxytest.Start(t, kind, "")
		wrongKind := proxytest.Start(t, other, direct)
		for name, c := range map[string]struct {
			settings Settings
			pw       func() (string, error)
			want     Reason
		}{
			"not running":    {Settings{Mode: Manual, Type: kind, Host: "127.0.0.1", Port: dead}, nil, Unreachable},
			"wrong password": {Settings{Mode: Manual, Type: kind, Host: locked.Host, Port: locked.Port, Username: "ann", HasPassword: true}, password("wrong-password"), Auth},
			"no password":    {Settings{Mode: Manual, Type: kind, Host: locked.Host, Port: locked.Port}, nil, Auth},
			"refuses":        {Settings{Mode: Manual, Type: kind, Host: refusing.Host, Port: refusing.Port}, nil, Refused},
			"another type":   {Settings{Mode: Manual, Type: kind, Host: wrongKind.Host, Port: wrongKind.Port}, nil, WrongType},
			"no host":        {Settings{Mode: Manual, Type: kind, Port: 1080}, nil, BadSettings},
			"no port":        {Settings{Mode: Manual, Type: kind, Host: "127.0.0.1"}, nil, BadSettings},
			"lost password": {Settings{Mode: Manual, Type: kind, Host: locked.Host, Port: locked.Port, Username: "ann", HasPassword: true},
				func() (string, error) { return "", errors.New("keychain: s3cret detail") }, BadSettings},
		} {
			t.Run(kind+"/"+name, func(t *testing.T) {
				d := &Dialer{Settings: func() Settings { return c.settings }, Password: c.pw, Getenv: env(nil), System: noSystem}
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				conn, err := d.DialContext(ctx, "tcp", target)
				if conn != nil || reason(err) != c.want {
					t.Fatalf("%v (%q), want %q", err, reason(err), c.want)
				}
				for _, secret := range []string{"127.0.0.1", "password\"", "wrong-password", "right-password", "s3cret", "ann"} {
					if strings.Contains(err.Error(), secret) {
						t.Fatalf("the error tells %q: %v", secret, err)
					}
				}
			})
		}
	}
}

func TestAProxyThatNeverAnswersEndsWithTheContext(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0") // accepts, says nothing
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	for kind, want := range map[string]Reason{SOCKS5: WrongType, HTTP: Refused} {
		d := &Dialer{Settings: func() Settings {
			return Settings{Mode: Manual, Type: kind, Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port}
		}, Getenv: env(nil), System: noSystem}
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		begin := time.Now()
		_, err := d.DialContext(ctx, "tcp", target)
		cancel()
		if reason(err) != want || time.Since(begin) > 3*time.Second {
			t.Fatalf("%s: %v after %v", kind, err, time.Since(begin))
		}
	}
}

func TestThisComputerIsNeverReachedThroughAProxy(t *testing.T) {
	local := echo(t)
	_, port, _ := net.SplitHostPort(local)
	p := proxytest.Start(t, SOCKS5, local)
	for name, d := range map[string]*Dialer{
		"manual": {Settings: manual(p, "", false), Getenv: env(nil), System: noSystem},
		"env":    {Getenv: env(map[string]string{"ALL_PROXY": p.URL()}), System: noSystem},
		"system": {Getenv: env(nil), System: system(System{Type: p.Type, Host: p.Host, Port: p.Port})},
	} {
		talks(t, d, local)
		talks(t, d, "localhost:"+port)
		if got := p.Targets(); len(got) != 0 {
			t.Fatalf("%s: the proxy was asked for %v", name, got)
		}
	}
}

// Which proxy the automatic mode picks, and that the other modes ignore it.
func TestModesAndPriority(t *testing.T) {
	sys := System{Type: HTTP, Host: "10.0.0.9", Port: 8080}
	all := map[string]string{"ALL_PROXY": "socks5://10.0.0.1:1", "all_proxy": "socks5://10.0.0.2:2", "HTTPS_PROXY": "http://10.0.0.3:3", "https_proxy": "10.0.0.4:4"}
	without := func(names ...string) map[string]string {
		m := map[string]string{}
		for k, v := range all {
			m[k] = v
		}
		for _, n := range names {
			delete(m, n)
		}
		return m
	}
	own := Settings{Mode: Manual, Type: SOCKS5, Host: "10.0.0.7", Port: 7}
	for name, c := range map[string]struct {
		settings Settings
		env      map[string]string
		sys      System
		want     Route
	}{
		"ALL_PROXY first":    {Settings{}, all, sys, Route{Source: FromEnv, Type: SOCKS5, Address: "10.0.0.1:1"}},
		"then all_proxy":     {Settings{Mode: Auto}, without("ALL_PROXY"), sys, Route{Source: FromEnv, Type: SOCKS5, Address: "10.0.0.2:2"}},
		"then HTTPS_PROXY":   {Settings{Mode: Auto}, without("ALL_PROXY", "all_proxy"), sys, Route{Source: FromEnv, Type: HTTP, Address: "10.0.0.3:3"}},
		"then https_proxy":   {Settings{Mode: Auto}, without("ALL_PROXY", "all_proxy", "HTTPS_PROXY"), sys, Route{Source: FromEnv, Type: HTTP, Address: "10.0.0.4:4"}},
		"then the system":    {Settings{Mode: Auto}, nil, sys, Route{Source: FromSystem, Type: HTTP, Address: "10.0.0.9:8080"}},
		"else direct":        {Settings{Mode: Auto}, nil, System{}, Route{}},
		"script unsupported": {Settings{Mode: Auto}, nil, System{Script: true}, Route{Script: true}},
		"no proxy for all":   {Settings{}, map[string]string{"ALL_PROXY": "socks5://10.0.0.1:1", "NO_PROXY": "*"}, sys, Route{}},
		"IPv6":               {Settings{}, nil, System{Type: HTTP, Host: "[::1]", Port: 80}, Route{Source: FromSystem, Type: HTTP, Address: "[::1]:80"}},
		"manual ignores":     {own, all, sys, Route{Source: FromSettings, Type: SOCKS5, Address: "10.0.0.7:7"}},
		"off ignores":        {Settings{Mode: Off, Type: SOCKS5, Host: "10.0.0.7", Port: 7}, all, sys, Route{}},
		"GNOME's spelling":   {Settings{}, map[string]string{"ALL_PROXY": "socks://10.0.0.1:1/"}, sys, Route{Source: FromEnv, Type: SOCKS5, Address: "10.0.0.1:1"}},
		"default ports":      {Settings{}, map[string]string{"ALL_PROXY": "socks5h://ann:secret@proxy.test"}, sys, Route{Source: FromEnv, Type: SOCKS5, Address: "proxy.test:1080"}},
	} {
		d := &Dialer{Settings: func() Settings { return c.settings }, Getenv: env(c.env), System: system(c.sys)}
		if got, err := d.Current(t.Context()); err != nil || got != c.want {
			t.Errorf("%s: %+v %v, want %+v", name, got, err, c.want)
		}
	}
	for _, bad := range []string{"socks4://10.0.0.1:1", "ftp://10.0.0.1", "socks5://", "://", "http://10.0.0.1:99999"} {
		d := &Dialer{Getenv: env(map[string]string{"ALL_PROXY": bad}), System: system(sys)}
		if got, err := d.Current(t.Context()); reason(err) != BadSettings || strings.Contains(err.Error(), "10.0.0.1") {
			t.Errorf("%s: %+v %v", bad, got, err)
		}
		if _, err := d.DialContext(t.Context(), "tcp", target); reason(err) != BadSettings {
			t.Errorf("%s: dialed: %v", bad, err)
		}
	}
	d := &Dialer{Settings: func() Settings { return Settings{Mode: "sometimes"} }, Getenv: env(nil), System: noSystem}
	if _, err := d.Current(t.Context()); reason(err) != BadSettings {
		t.Error("an unknown mode:", err)
	}
}

func TestEnvironmentProxyWithPasswordAndNoProxy(t *testing.T) {
	p := proxytest.Start(t, HTTP, echo(t))
	p.RequireAuth("ann", "p@ss")
	vars := map[string]string{"HTTPS_PROXY": "http://ann:p%40ss@" + p.Address()}
	d := &Dialer{Getenv: env(vars), System: noSystem}
	talks(t, d, target)
	if len(p.Targets()) != 1 {
		t.Fatal("not through the proxy")
	}
	direct := func(addr string) bool {
		r, err := d.route(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		host, port, _ := net.SplitHostPort(addr)
		return r.direct(host, port)
	}
	for _, c := range []struct {
		noProxy, addr string
		want          bool
	}{
		{"", "149.154.167.50:443", false},
		{"149.154.160.0/20", "149.154.167.50:443", true},
		{"149.154.167.50", "149.154.167.50:443", true},
		{"149.154.167.51", "149.154.167.50:443", false},
		{"example.com, .telegram.test", "dc.telegram.test:443", true},
		{"*.telegram.test", "dc.telegram.test:443", true},
		{"*", "149.154.167.50:443", true},
		{"2001:b28::/32", "[2001:b28:f23d:f001::a]:443", true},
	} {
		vars["NO_PROXY"] = c.noProxy
		if got := direct(c.addr); got != c.want {
			t.Errorf("NO_PROXY=%q %s: direct=%t", c.noProxy, c.addr, got)
		}
	}
	delete(vars, "NO_PROXY")
	vars["no_proxy"] = "149.154.167.50"
	if !direct("149.154.167.50:443") {
		t.Error("no_proxy is ignored")
	}
}

func TestSystemExceptions(t *testing.T) {
	s := System{Type: SOCKS5, Host: "10.0.0.9", Port: 1, Exceptions: []string{"*.local", "169.254/16", "192.168.*", "<local>", "Intranet.Example.com", "https://a.test", "http://web.test", "b.test:443", "c.test:80", "[2001:4860:0:0::8]", "2001:b28::/32"}}
	d := &Dialer{Getenv: env(nil), System: system(s)}
	r, err := d.route(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{
		"printer.local": true, "169.254.7.7": true, "192.168.1.5": true, "nas": true, "web.test": false, "b.test": true, "c.test": false, "2001:4860::8": true, "intranet.example.com": true, "a.test": true,
		"2001:b28::1": true, "149.154.167.50": false, "example.com": false, "2001:67c::1": false,
	} {
		if got := r.direct(host, "443"); got != want {
			t.Errorf("%s: direct=%t", host, got)
		}
	}
}

// The system proxy is looked up again for a later connection.
func TestTheSystemProxyIsFollowed(t *testing.T) {
	one, two := proxytest.Start(t, SOCKS5, echo(t)), proxytest.Start(t, HTTP, echo(t))
	now := one
	d := &Dialer{Getenv: env(nil), System: func(context.Context) (System, error) {
		return System{Type: now.Type, Host: now.Host, Port: now.Port}, nil
	}}
	talks(t, d, target)
	now = two
	talks(t, d, target)
	if len(one.Targets()) != 1 || len(two.Targets()) != 1 {
		t.Fatal(one.Targets(), two.Targets())
	}
}

func TestCheckSettings(t *testing.T) {
	ok := Settings{Mode: Manual, Type: HTTP, Host: " proxy.test ", Port: 8080}
	if got, err := ok.Normalize(); err != nil || got.Host != "proxy.test" {
		t.Fatal(got, err)
	}
	if got, err := (Settings{Mode: Manual, Type: SOCKS5, Host: "[::1]", Port: 1}).Normalize(); err != nil || got.Host != "::1" {
		t.Fatal(got, err)
	}
	for _, host := range []string{"", "http://proxy.test", "proxy.test:80", "a b", "user@host", "proxy.test/path"} {
		s := ok
		s.Host = host
		if _, err := s.Normalize(); reason(err) != BadSettings {
			t.Errorf("host %q: %v", host, err)
		}
	}
	for _, change := range []func(*Settings){
		func(s *Settings) { s.Port = 0 }, func(s *Settings) { s.Port = 65536 }, func(s *Settings) { s.Type = "socks4" },
		func(s *Settings) { s.Username = strings.Repeat("a", 256) }, func(s *Settings) { s.Mode = "x" }, func(s *Settings) { s.HasPassword = true },
	} {
		s := ok
		change(&s)
		if _, err := s.Normalize(); reason(err) != BadSettings {
			t.Errorf("%+v: %v", s, err)
		}
	}
}

// Not knowing whether there is a proxy is no reason to go without one.
func TestUnreadableSystemSettingsAreAnError(t *testing.T) {
	d := &Dialer{Getenv: env(nil), System: func(context.Context) (System, error) { return System{}, errors.New("scutil: timed out") }}
	if _, err := d.DialContext(t.Context(), "tcp", target); reason(err) != NoAnswer || strings.Contains(err.Error(), "scutil") {
		t.Fatal(err)
	}
	d.Settings = func() Settings { return Settings{Mode: Off} }
	if _, err := d.Current(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// A server that speaks first can be heard together with the proxy's answer.
func TestWhatComesWithTheAnswerOfAnHTTPProxyIsKept(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	long := strings.Repeat("x", 2*maxAnswer)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = c.Read(make([]byte, 4096))
		_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n"+long)
	}()
	at := ln.Addr().(*net.TCPAddr)
	d := &Dialer{Settings: func() Settings { return Settings{Mode: Manual, Type: HTTP, Host: "127.0.0.1", Port: at.Port} }, Getenv: env(nil)}
	conn, err := d.DialContext(t.Context(), "tcp", target)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if got, err := io.ReadAll(conn); err != nil || string(got) != long {
		t.Fatal(len(got), err)
	}
}

// Without its % code, a "/", "?" or "#" in a password ends the address early:
// the username became the proxy and the start of the password its port.
func TestAPasswordIsNotTakenForAnAddress(t *testing.T) {
	for _, v := range []string{"http://ann:12/34@proxy.test:8080", "socks5://ann:12#34@proxy.test:1080", "ann:12?34@proxy.test:8080"} {
		d := &Dialer{Getenv: env(map[string]string{"ALL_PROXY": v}), System: noSystem}
		if r, err := d.Current(t.Context()); reason(err) != BadSettings || r.Address != "" {
			t.Errorf("%s: %+v, %v", v, r, err)
		}
	}
	d := &Dialer{Getenv: env(map[string]string{"ALL_PROXY": "http://ann:p%2Fw@proxy.test:8080/"}), System: noSystem}
	if r, err := d.Current(t.Context()); err != nil || r.Address != "proxy.test:8080" {
		t.Errorf("%+v, %v", r, err)
	}
}
