// Package netproxy connects through the proxy the user has: the one in the
// environment, the one of the operating system, or one they typed in.
//
// A proxy that doesn't work is an error. Nothing here ever falls back to a
// direct connection, because the user may need the proxy for a reason.
package netproxy

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/http/httpproxy"
	"golang.org/x/net/proxy"
)

// Mode says where the proxy comes from.
type Mode string

// Modes. "" is Auto.
const (
	Auto   Mode = "auto"   // the environment, else the operating system, else none
	Manual Mode = "manual" // the one in Settings
	Off    Mode = "off"    // always connect directly
)

// Types of a proxy.
const (
	SOCKS5 = "socks5"
	HTTP   = "http"
)

// Settings are the user's choice as config.json has it. The password is not
// part of it: it is in the system keychain.
type Settings struct {
	Mode Mode `json:"mode,omitempty"`
	// The proxy of the Manual mode. The other modes keep it for later.
	Type        string `json:"type,omitempty"`
	Host        string `json:"host,omitempty"`
	Port        int    `json:"port,omitempty"`
	Username    string `json:"username,omitempty"`
	HasPassword bool   `json:"has_password,omitempty"`
}

// Normalize tidies what the user typed and says what is wrong with it.
func (s Settings) Normalize() (Settings, error) {
	s.Mode = cmp.Or(s.Mode, Auto)
	switch s.Mode {
	case Auto, Off:
		return s, nil
	case Manual:
	default:
		return s, badSettings()
	}
	s.Host = strings.TrimSpace(s.Host)
	if h, ok := strings.CutPrefix(s.Host, "["); ok {
		s.Host = strings.TrimSuffix(h, "]")
	}
	_, ipErr := netip.ParseAddr(s.Host)
	badHost := s.Host == "" || (ipErr != nil && strings.ContainsAny(s.Host, ":/@?#[]\\ \t\r\n"))
	if badHost || s.Port < 1 || s.Port > 65535 || (s.Type != SOCKS5 && s.Type != HTTP) ||
		len(s.Username) > maxLogin || (s.HasPassword && s.Username == "") {
		return s, badSettings()
	}
	return s, nil
}

// maxLogin is the longest username or password SOCKS5 can carry.
const maxLogin = 255

// Where the proxy in use comes from.
const (
	FromEnv      = "env"
	FromSystem   = "system"
	FromSettings = "manual"
)

// Route is how a connection leaves this computer right now. The zero value is
// a direct connection. It never holds the username or the password.
type Route struct {
	Source  string `json:"source"` // FromEnv, FromSystem or FromSettings
	Type    string `json:"type"`
	Address string `json:"address"` // host:port
	// Script: the system picks its proxy with a script (PAC), which is not
	// supported. The connection is direct.
	Script bool `json:"script,omitempty"`
}

// Reason says what is wrong with a proxy.
type Reason string

// Reasons.
const (
	Unreachable Reason = "PROXY_UNREACHABLE"
	Auth        Reason = "PROXY_AUTH"
	Refused     Reason = "PROXY_REFUSED"
	WrongType   Reason = "PROXY_WRONG_TYPE"
	BadSettings Reason = "PROXY_SETTINGS"
	NoAnswer    Reason = "PROXY_SYSTEM"
)

var messages = map[Reason]string{
	Unreachable: "Can’t reach the proxy. Check that it is running, and its address and port.",
	Auth:        "The proxy didn’t accept the username or password.",
	Refused:     "The proxy is running, but it couldn’t make the connection.",
	WrongType:   "The proxy didn’t understand the connection. Check whether it is SOCKS5 or HTTP.",
	BadSettings: "The proxy settings can’t be used. Check the type, address, port and password.",
	NoAnswer:    "Can’t read the proxy settings of the system. Set the proxy by hand, or turn it off.",
}

// Error is a problem with the proxy, not with what is behind it. Its text
// holds no address, username or password, so it can be shown and logged.
type Error struct {
	Reason Reason
	cause  error
}

func (e *Error) Error() string { return messages[e.Reason] }

// Unwrap is for errors.Is only. The text of the cause has the address in it.
func (e *Error) Unwrap() error { return e.cause }

// badSettings takes no cause: it may quote the password.
func badSettings() error { return &Error{Reason: BadSettings} }

// Dialer opens connections the way the user chose. It looks the proxy up for
// every connection, so a change applies to the next one.
type Dialer struct {
	// Settings is the user's choice; nil means Auto.
	Settings func() Settings
	// Password is asked for only if Settings.HasPassword.
	Password func() (string, error)
	Getenv   func(string) string
	// System reads the operating system's settings; nil means ReadSystem.
	System func(ctx context.Context) (System, error)
}

type route struct {
	Route
	tls  bool // talk TLS to the proxy itself
	user *proxy.Auth
	// skips says which hosts the user wants to reach directly.
	skips func(host, port string) bool
}

// direct reports whether host is reached without the proxy.
func (r route) direct(host, port string) bool {
	return r.Address == "" || local(host) || (r.skips != nil && r.skips(host, port))
}

// local is this computer. Its connections never go through a proxy.
func local(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Unmap().IsLoopback() || ip.IsUnspecified()
	}
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	return h == "localhost" || strings.HasSuffix(h, ".localhost")
}

// Current is the proxy a connection would use now.
func (d *Dialer) Current(ctx context.Context) (Route, error) {
	r, err := d.route(ctx)
	return r.Route, err
}

func (d *Dialer) route(ctx context.Context) (route, error) {
	var s Settings
	if d.Settings != nil {
		s = d.Settings()
	}
	s, err := s.Normalize()
	if err != nil {
		return route{}, err
	}
	switch s.Mode {
	case Off:
		return route{}, nil
	case Manual:
		r := route{Route: Route{Source: FromSettings, Type: s.Type, Address: net.JoinHostPort(s.Host, strconv.Itoa(s.Port))}}
		if s.Username != "" {
			r.user = &proxy.Auth{User: s.Username}
		}
		if s.HasPassword {
			if d.Password == nil {
				return route{}, badSettings()
			}
			if r.user.Password, err = d.Password(); err != nil {
				return route{}, badSettings()
			}
		}
		return r, nil
	}
	for _, name := range []string{"ALL_PROXY", "all_proxy", "HTTPS_PROXY", "https_proxy"} {
		if v := strings.TrimSpace(d.Getenv(name)); v != "" {
			except := cmp.Or(d.Getenv("NO_PROXY"), d.Getenv("no_proxy"))
			if strings.TrimSpace(except) == "*" {
				return route{}, nil
			}
			r, err := parse(v)
			r.Source = FromEnv
			r.skips = noProxy(except)
			return r, err
		}
	}
	read := d.System
	if read == nil {
		read = ReadSystem
	}
	sys, err := read(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return route{}, ctx.Err()
		}
		// There may be a proxy, so connecting without one is no answer.
		return route{}, &Error{NoAnswer, err}
	}
	if sys.Host == "" {
		return route{Route: Route{Script: sys.Script}}, nil
	}
	s, err = Settings{Mode: Manual, Type: sys.Type, Host: sys.Host, Port: sys.Port}.Normalize()
	if err != nil {
		return route{}, err
	}
	return route{Route: Route{Source: FromSystem, Type: s.Type, Address: net.JoinHostPort(s.Host, strconv.Itoa(s.Port))}, skips: sys.skips}, nil
}

// parse reads a proxy from an environment variable: a URL, or host:port of an
// HTTP proxy.
func parse(v string) (route, error) {
	if !strings.Contains(v, "://") {
		v = "http://" + v
	}
	u, err := url.Parse(v)
	if err != nil {
		return route{}, badSettings() // err quotes the password
	}
	if strings.Contains(u.Path+u.RawQuery+u.Fragment, "@") {
		return route{}, badSettings() // a "/", "?" or "#" in the password: Host is a part of the login
	}
	var r route
	port := ""
	switch strings.ToLower(u.Scheme) {
	case "socks5", "socks5h", "socks": // GNOME writes socks://
		r.Type, port = SOCKS5, "1080"
	case "http":
		r.Type, port = HTTP, "80"
	case "https":
		r.Type, port, r.tls = HTTP, "443", true
	default:
		return route{}, badSettings()
	}
	port = cmp.Or(u.Port(), port)
	n, _ := strconv.Atoi(port)
	if _, err := (Settings{Mode: Manual, Type: r.Type, Host: u.Hostname(), Port: n}).Normalize(); err != nil {
		return route{}, err
	}
	r.Address = net.JoinHostPort(u.Hostname(), port)
	if u.User != nil {
		pw, _ := u.User.Password()
		r.user = &proxy.Auth{User: u.User.Username(), Password: pw}
	}
	return r, nil
}

// noProxy understands NO_PROXY the way Go's HTTP client does.
func noProxy(list string) func(host, port string) bool {
	find := (&httpproxy.Config{HTTPSProxy: "http://proxy.invalid", NoProxy: list}).ProxyFunc()
	return func(host, port string) bool {
		u, err := find(&url.URL{Scheme: "https", Host: net.JoinHostPort(host, port)})
		return err == nil && u == nil
	}
}

// dialTimeout bounds one connection, with everything the proxy has to do.
const dialTimeout = 20 * time.Second

// DialContext connects to addr, through the proxy if there is one. Problems of
// the proxy are an *Error.
func (d *Dialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	r := route{}
	if !local(host) { // which must not wait for the system settings
		if r, err = d.route(ctx); err != nil {
			return nil, err
		}
	}
	var direct net.Dialer
	if r.direct(host, port) {
		return direct.DialContext(ctx, network, addr)
	}
	conn, err := direct.DialContext(ctx, "tcp", r.Address)
	if err != nil {
		return nil, &Error{Unreachable, err}
	}
	if r.tls {
		name, _, _ := net.SplitHostPort(r.Address)
		secure := tls.Client(conn, &tls.Config{ServerName: name})
		if err := secure.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, &Error{Unreachable, err}
		}
		conn = secure
	}
	heard := &listener{Conn: conn}
	through := connectHTTP
	if r.Type == SOCKS5 {
		through = connectSOCKS5
	}
	out, err := through(ctx, heard, r, addr)
	if err != nil {
		_ = conn.Close()
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, ctx.Err()
		}
		var known *Error
		if !errors.As(err, &known) {
			known = &Error{classify(err, r.Type == SOCKS5 && !heard.any), err}
		}
		return nil, known
	}
	return out, nil
}

// listener notes whether the proxy said anything.
type listener struct {
	net.Conn
	any bool
}

func (l *listener) Read(b []byte) (int, error) {
	n, err := l.Conn.Read(b)
	if n > 0 {
		l.any = true
	}
	return n, err
}

// classify explains why a proxy that took the connection didn't finish it.
// mute: a SOCKS5 proxy didn't answer the greeting, which it does at once. An
// HTTP proxy waits there for the rest of a line.
func classify(err error, mute bool) Reason {
	text := err.Error()
	switch {
	case mute:
		return WrongType
	case strings.Contains(text, "authentication"), strings.Contains(text, "username/password"):
		return Auth
	case strings.Contains(text, "unexpected protocol version"), strings.Contains(text, "malformed HTTP"),
		errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		return WrongType
	}
	return Refused
}

// given is a proxy.Dialer that hands out a connection that is open already.
type given struct{ conn net.Conn }

func (g given) Dial(string, string) (net.Conn, error) { return g.conn, nil }
func (g given) DialContext(context.Context, string, string) (net.Conn, error) {
	return g.conn, nil
}

func connectSOCKS5(ctx context.Context, conn net.Conn, r route, addr string) (net.Conn, error) {
	if r.user != nil && (len(r.user.User) > maxLogin || len(r.user.Password) > maxLogin) {
		return nil, badSettings()
	}
	d, err := proxy.SOCKS5("tcp", r.Address, r.user, given{conn})
	if err != nil {
		return nil, err
	}
	return d.(proxy.ContextDialer).DialContext(ctx, "tcp", addr)
}

// maxAnswer bounds what a proxy may say before the connection is open.
const maxAnswer = 64 << 10

func connectHTTP(ctx context.Context, conn net.Conn, r route, addr string) (net.Conn, error) {
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: addr}, Host: addr, Header: http.Header{}}
	if r.user != nil {
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(r.user.User+":"+r.user.Password)))
	}
	if err := req.Write(conn); err != nil {
		return nil, err
	}
	limited := &io.LimitedReader{R: conn, N: maxAnswer}
	in := bufio.NewReader(limited)
	res, err := http.ReadResponse(in, req)
	if err != nil {
		return nil, err
	}
	switch {
	case res.StatusCode == http.StatusProxyAuthRequired:
		return nil, &Error{Auth, nil}
	case res.StatusCode/100 != 2:
		return nil, &Error{Refused, fmt.Errorf("HTTP %d", res.StatusCode)}
	}
	if !stop() {
		return nil, ctx.Err() // the deadline is or will be in the past
	}
	if in.Buffered() == 0 {
		return conn, nil
	}
	early := make([]byte, in.Buffered())
	if _, err := io.ReadFull(in, early); err != nil {
		return nil, err
	}
	return &earlyConn{Conn: conn, r: io.MultiReader(bytes.NewReader(early), conn)}, nil
}

// earlyConn returns first what came together with the proxy's answer.
type earlyConn struct {
	net.Conn
	r io.Reader
}

func (c *earlyConn) Read(b []byte) (int, error) { return c.r.Read(b) }
