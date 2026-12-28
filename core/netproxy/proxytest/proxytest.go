// Package proxytest runs small SOCKS5 and HTTP proxies for tests.
package proxytest

import (
	"bufio"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"testing"
)

// Proxy is a proxy on 127.0.0.1 that connects everyone to the same upstream,
// whatever address they ask for.
type Proxy struct {
	Type string // "socks5" or "http"
	Host string
	Port int

	upstream string

	mu             sync.Mutex
	user, password string
	targets        []string
}

// Start runs a proxy until the test ends. Without an upstream it refuses every
// connection.
func Start(t testing.TB, kind, upstream string) *Proxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &Proxy{Type: kind, Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, upstream: upstream}
	serve := map[string]func(net.Conn){"socks5": p.socks5, "http": p.http}[kind]
	if serve == nil {
		t.Fatalf("proxytest: unknown type %q", kind)
	}
	var mu sync.Mutex
	open := map[net.Conn]bool{}
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for c := range open {
			_ = c.Close()
		}
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			open[c] = true
			mu.Unlock()
			go func() { defer c.Close(); serve(c) }()
		}
	}()
	return p
}

// RequireAuth makes the proxy ask for a username and password.
func (p *Proxy) RequireAuth(user, password string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.user, p.password = user, password
}

// Address is host:port.
func (p *Proxy) Address() string { return net.JoinHostPort(p.Host, strconv.Itoa(p.Port)) }

// URL is the proxy as an environment variable names it.
func (p *Proxy) URL() string { return p.Type + "://" + p.Address() }

// Targets lists the addresses the proxy was asked for by those it let in.
func (p *Proxy) Targets() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string{}, p.targets...)
}

func (p *Proxy) login() (user, password string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.user, p.password
}

func (p *Proxy) dial(target string) (net.Conn, error) {
	p.mu.Lock()
	p.targets = append(p.targets, target)
	p.mu.Unlock()
	return net.Dial("tcp", p.upstream)
}

func pipe(a net.Conn, fromA io.Reader, b net.Conn) {
	defer b.Close()
	go func() { _, _ = io.Copy(b, fromA); _ = b.Close() }()
	_, _ = io.Copy(a, b)
}

func (p *Proxy) http(c net.Conn) {
	in := bufio.NewReader(c)
	req, err := http.ReadRequest(in)
	if err != nil {
		return // closes, as many do
	}
	if user, password := p.login(); user != "" &&
		req.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+password)) {
		_, _ = io.WriteString(c, "HTTP/1.1 407 Proxy Authentication Required\r\nProxy-Authenticate: Basic\r\nContent-Length: 0\r\n\r\n")
		return
	}
	up, err := p.dial(req.Host)
	if err != nil || req.Method != http.MethodConnect {
		_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
		return
	}
	_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
	pipe(c, in, up)
}

func (p *Proxy) socks5(c net.Conn) {
	b := make([]byte, 512)
	read := func(n int) []byte {
		if _, err := io.ReadFull(c, b[:n]); err != nil {
			return nil
		}
		return b[:n]
	}
	h := read(2)
	if h == nil || h[0] != 5 {
		return
	}
	offered := string(read(int(h[1])))
	method := byte(0)
	user, password := p.login()
	if user != "" {
		method = 2
	}
	found := false
	for i := range len(offered) {
		found = found || offered[i] == method
	}
	if !found {
		_, _ = c.Write([]byte{5, 0xff})
		return
	}
	_, _ = c.Write([]byte{5, method})
	if method == 2 {
		h := read(2)
		if h == nil {
			return
		}
		u := string(read(int(h[1])))
		n := read(1)
		if n == nil {
			return
		}
		if pw := string(read(int(n[0]))); u != user || pw != password {
			_, _ = c.Write([]byte{1, 1})
			return
		}
		_, _ = c.Write([]byte{1, 0})
	}
	h = read(4)
	if h == nil {
		return
	}
	var host string
	switch h[3] {
	case 1:
		host = net.IP(read(4)).String()
	case 3:
		if n := read(1); n != nil {
			host = string(read(int(n[0])))
		}
	case 4:
		host = net.IP(read(16)).String()
	}
	port := read(2)
	if port == nil {
		return
	}
	up, err := p.dial(net.JoinHostPort(host, strconv.Itoa(int(port[0])<<8|int(port[1]))))
	if err != nil {
		_, _ = c.Write([]byte{5, 4, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	_, _ = c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	pipe(c, c, up)
}
