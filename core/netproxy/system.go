package netproxy

import (
	"bufio"
	"context"
	"net"
	"net/netip"
	"path"
	"strconv"
	"strings"
	"time"
)

// System is the proxy of the operating system. No Host: there is none.
type System struct {
	Type       string
	Host       string
	Port       int
	Exceptions []string // hosts to reach directly, as the system writes them
	Script     bool     // a script picks the proxy (PAC)
}

// readTimeout bounds asking the system, which starts a small program on some.
const readTimeout = 3 * time.Second

// ReadSystem reads the proxy settings of macOS, Windows or a GNOME desktop.
// Other systems have none.
func ReadSystem(ctx context.Context) (System, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	return readSystem(ctx)
}

// skips reports whether the system's exceptions name host.
func (s System) skips(host, port string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	ip, err := netip.ParseAddr(host)
	isIP := err == nil
	for _, e := range s.Exceptions {
		e = strings.ToLower(strings.TrimSpace(e))
		if scheme, rest, ok := strings.Cut(e, "://"); ok {
			if scheme == "http" || scheme == "ftp" {
				continue // not for what is encrypted
			}
			e = rest
		}
		if h, p, err := net.SplitHostPort(e); err == nil {
			if p != port {
				continue
			}
			e = h
		}
		if a, err := netip.ParseAddr(strings.Trim(e, "[]")); err == nil {
			if isIP && a.Unmap() == ip.Unmap() {
				return true
			}
			continue
		}
		if e == "<local>" { // Windows: names without a dot
			if !isIP && !strings.Contains(host, ".") {
				return true
			}
			continue
		}
		if net, ok := prefix(e); ok {
			if isIP && net.Contains(ip.Unmap()) {
				return true
			}
			continue
		}
		if ok, err := path.Match(e, host); ok && err == nil {
			return true
		}
	}
	return false
}

// prefix reads a network such as 10.0.0.0/8, also in the short form that
// macOS uses: 169.254/16.
func prefix(s string) (netip.Prefix, bool) {
	addr, bits, ok := strings.Cut(s, "/")
	if !ok {
		return netip.Prefix{}, false
	}
	if !strings.Contains(addr, ":") {
		for strings.Count(addr, ".") < 3 {
			addr += ".0"
		}
	}
	p, err := netip.ParsePrefix(addr + "/" + bits)
	return p, err == nil
}

// parseScutil reads the output of `scutil --proxy` (macOS).
func parseScutil(out string) System {
	values := map[string]string{}
	var s System
	list, depth := false, 0
	for in := bufio.NewScanner(strings.NewReader(out)); in.Scan(); {
		line := strings.TrimSpace(in.Text())
		key, value, ok := strings.Cut(line, " : ")
		switch {
		case line == "}":
			list = false
			depth--
		case strings.HasSuffix(line, "{"):
			depth++
			list = depth == 2 && key == "ExceptionsList"
		case !ok, depth > 2, depth == 2 && !list: // the settings of one network only
		case list:
			s.Exceptions = append(s.Exceptions, value)
		default:
			values[key] = value
		}
	}
	if values["ExcludeSimpleHostnames"] == "1" {
		s.Exceptions = append(s.Exceptions, "<local>")
	}
	s.Script = values["ProxyAutoConfigEnable"] == "1" || values["ProxyAutoDiscoveryEnable"] == "1"
	// SOCKS first: it is meant for any kind of connection.
	for _, p := range []struct{ name, kind string }{{"SOCKS", SOCKS5}, {"HTTPS", HTTP}} {
		if values[p.name+"Enable"] == "1" && values[p.name+"Proxy"] != "" {
			s.Type, s.Host = p.kind, values[p.name+"Proxy"]
			s.Port, _ = strconv.Atoi(values[p.name+"Port"])
			break
		}
	}
	return s
}

// parseWindows reads the values of the Internet Settings key.
func parseWindows(enabled bool, server, override, script string) System {
	s := System{Script: script != ""}
	if !enabled {
		return s
	}
	proxies := map[string]string{}
	for _, part := range strings.FieldsFunc(server, func(r rune) bool { return r == ';' || r == ' ' }) {
		name, addr, ok := strings.Cut(part, "=")
		if !ok {
			name, addr = "https", part // one proxy for everything
		}
		proxies[strings.ToLower(name)] = addr
	}
	// HTTPS first: "socks" may be a SOCKS4 proxy here.
	for _, p := range []struct{ name, kind string }{{"https", HTTP}, {"socks", SOCKS5}} {
		addr := proxies[p.name]
		kind := p.kind
		if scheme, rest, ok := strings.Cut(addr, "://"); ok {
			addr = rest
			switch scheme = strings.ToLower(scheme); scheme {
			case "http":
				kind = HTTP
			case "socks", "socks5", "socks5h":
				kind = SOCKS5
			default:
				kind = scheme // refused later, with a reason
			}
		}
		addr = strings.TrimSuffix(addr, "/")
		if addr == "" {
			continue
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			host, port = addr, map[string]string{HTTP: "80", SOCKS5: "1080"}[kind]
		}
		s.Type, s.Host = kind, host
		s.Port, _ = strconv.Atoi(port)
		break
	}
	s.Exceptions = strings.FieldsFunc(override, func(r rune) bool { return r == ';' || r == ' ' })
	return s
}

// parseGNOME reads `gsettings list-recursively org.gnome.system.proxy`.
func parseGNOME(out string) System {
	values := map[string]string{}
	for in := bufio.NewScanner(strings.NewReader(out)); in.Scan(); {
		if f := strings.SplitN(in.Text(), " ", 3); len(f) == 3 {
			values[strings.TrimPrefix(f[0], "org.gnome.system.proxy")+"."+f[1]] = strings.Trim(strings.TrimSpace(f[2]), "'")
		}
	}
	s := System{Script: values[".mode"] == "auto"}
	// GNOME uses ".http" for encrypted connections if ".https" is not set.
	if values[".mode"] != "manual" {
		return s
	}
	for _, p := range []struct{ name, kind string }{{".socks", SOCKS5}, {".https", HTTP}, {".http", HTTP}} {
		if port, _ := strconv.Atoi(values[p.name+".port"]); values[p.name+".host"] != "" && port > 0 {
			s.Type, s.Host, s.Port = p.kind, values[p.name+".host"], port
			break
		}
	}
	for _, e := range strings.Split(strings.Trim(values[".ignore-hosts"], "[]"), ",") {
		if e = strings.Trim(strings.TrimSpace(e), "'"); e != "" {
			s.Exceptions = append(s.Exceptions, e)
		}
	}
	return s
}
