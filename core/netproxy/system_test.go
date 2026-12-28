package netproxy

import (
	"reflect"
	"strings"
	"testing"
)

func TestReadingMacOS(t *testing.T) {
	const all = `<dictionary> {
  ExceptionsList : <array> {
    0 : *.local
    1 : 169.254/16
  }
  ExcludeSimpleHostnames : 1
  FTPPassive : 1
  HTTPEnable : 1
  HTTPPort : 7890
  HTTPProxy : 127.0.0.1
  HTTPSEnable : 1
  HTTPSPort : 7890
  HTTPSProxy : 127.0.0.1
  ProxyAutoConfigEnable : 0
  SOCKSEnable : 1
  SOCKSPort : 7891
  SOCKSProxy : 127.0.0.1
}
`
	exceptions := []string{"*.local", "169.254/16", "<local>"}
	for name, c := range map[string]struct {
		out  string
		want System
	}{
		"everything":  {all, System{Type: SOCKS5, Host: "127.0.0.1", Port: 7891, Exceptions: exceptions}},
		"https only":  {"<dictionary> {\n  HTTPSEnable : 1\n  HTTPSPort : 7890\n  HTTPSProxy : proxy.test\n  SOCKSEnable : 0\n  SOCKSPort : 1\n  SOCKSProxy : old.test\n}", System{Type: HTTP, Host: "proxy.test", Port: 7890}},
		"IPv6":        {"<dictionary> {\n  SOCKSEnable : 1\n  SOCKSPort : 7890\n  SOCKSProxy : ::1\n}", System{Type: SOCKS5, Host: "::1", Port: 7890}},
		"script":      {"<dictionary> {\n  ProxyAutoConfigEnable : 1\n  ProxyAutoConfigURLString : http://127.0.0.1/proxy.pac\n}", System{Script: true}},
		"none":        {"<dictionary> {\n  FTPPassive : 1\n}\n", System{}},
		"one network": {"<dictionary> {\n  SOCKSEnable : 0\n  __SCOPED__ : <dictionary> {\n    en0 : <dictionary> {\n      ExceptionsList : <array> {\n        0 : a.test\n      }\n      SOCKSEnable : 1\n      SOCKSPort : 1\n      SOCKSProxy : scoped.test\n    }\n  }\n  FTPPassive : 1\n}\n", System{}},
	} {
		if got := parseScutil(c.out); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

func TestReadingWindows(t *testing.T) {
	for name, c := range map[string]struct {
		on                       bool
		server, override, script string
		want                     System
	}{
		"one for everything": {true, "127.0.0.1:7890", "localhost;127.*;<local>", "", System{Type: HTTP, Host: "127.0.0.1", Port: 7890, Exceptions: []string{"localhost", "127.*", "<local>"}}},
		"one by kind":        {true, "http=10.0.0.1:1;https=10.0.0.2:2;socks=10.0.0.3:3", "", "", System{Type: HTTP, Host: "10.0.0.2", Port: 2, Exceptions: []string{}}},
		"socks only":         {true, "socks=10.0.0.3:3", "", "", System{Type: SOCKS5, Host: "10.0.0.3", Port: 3, Exceptions: []string{}}},
		"with a scheme":      {true, "socks5://10.0.0.3:3", "", "", System{Type: SOCKS5, Host: "10.0.0.3", Port: 3, Exceptions: []string{}}},
		"http scheme":        {true, "https=http://10.0.0.3:3/", "", "", System{Type: HTTP, Host: "10.0.0.3", Port: 3, Exceptions: []string{}}},
		"no port":            {true, "proxy.test", "", "", System{Type: HTTP, Host: "proxy.test", Port: 80, Exceptions: []string{}}},
		"socks, no port":     {true, "socks5://proxy.test", "", "", System{Type: SOCKS5, Host: "proxy.test", Port: 1080, Exceptions: []string{}}},
		"IPv6, no port":      {true, "[::1]", "", "", System{Type: HTTP, Host: "[::1]", Port: 80, Exceptions: []string{}}},
		"another type":       {true, "socks4://proxy.test:1", "", "", System{Type: "socks4", Host: "proxy.test", Port: 1, Exceptions: []string{}}},
		"web pages only":     {true, "http=10.0.0.1:1", "", "", System{Exceptions: []string{}}},
		"switched off":       {false, "127.0.0.1:7890", "", "", System{}},
		"script":             {false, "", "", "http://proxy.test/a.pac", System{Script: true}},
	} {
		if got := parseWindows(c.on, c.server, c.override, c.script); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

func TestReadingGNOME(t *testing.T) {
	const manual = `org.gnome.system.proxy autoconfig-url ''
org.gnome.system.proxy ignore-hosts ['localhost', '127.0.0.0/8', '::1']
org.gnome.system.proxy mode 'manual'
org.gnome.system.proxy.http host 'web.test'
org.gnome.system.proxy.http port 8080
org.gnome.system.proxy.https host '127.0.0.1'
org.gnome.system.proxy.https port 7890
org.gnome.system.proxy.socks host ''
org.gnome.system.proxy.socks port 0
`
	want := System{Type: HTTP, Host: "127.0.0.1", Port: 7890, Exceptions: []string{"localhost", "127.0.0.0/8", "::1"}}
	if got := parseGNOME(manual); !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
	if got := parseGNOME("org.gnome.system.proxy mode 'none'\norg.gnome.system.proxy.socks host 'old.test'\norg.gnome.system.proxy.socks port 1\n"); !reflect.DeepEqual(got, System{}) {
		t.Errorf("%+v", got)
	}
	// GNOME uses the web proxy for everything encrypted if there is no other.
	webOnly := strings.NewReplacer("https host '127.0.0.1'", "https host ''", "https port 7890", "https port 0").Replace(manual)
	if got := parseGNOME(webOnly); got.Type != HTTP || got.Host != "web.test" || got.Port != 8080 {
		t.Errorf("%+v", got)
	}
	if got := parseGNOME("org.gnome.system.proxy mode 'auto'\n"); !got.Script {
		t.Errorf("%+v", got)
	}
}
