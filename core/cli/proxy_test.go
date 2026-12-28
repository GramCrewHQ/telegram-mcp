package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/netproxy"
	"github.com/GramCrewHQ/telegram-mcp/core/netproxy/proxytest"
)

func TestProxyCommand(t *testing.T) {
	offline(t)
	dir := home(t)
	for _, name := range []string{"ALL_PROXY", "all_proxy", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy"} {
		t.Setenv(name, "")
	}
	call := func(in string, args ...string) (int, string) {
		var out, errs bytes.Buffer
		code := Main(append([]string{"proxy"}, args...), strings.NewReader(in), &out, &errs)
		return code, out.String() + errs.String()
	}
	good := func(in string, want string, args ...string) string {
		t.Helper()
		code, out := call(in, args...)
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("%v: %d %s", args, code, out)
		}
		return out
	}
	t.Setenv("ALL_PROXY", "socks5://ann:s3cret@10.0.0.1:1080")
	if out := good("", "from your environment: socks5://10.0.0.1:1080"); !strings.Contains(out, "automatic") || strings.Contains(out, "s3cret") || strings.Contains(out, "ann") {
		t.Fatal(out)
	}
	good("", "Saved", "off")
	good("", "Connecting directly")

	p := proxytest.Start(t, "http", "")
	p.RequireAuth("ann", "typed-in")
	if out := good("typed-in\n", "Saved", "http://ann@"+p.Address()); strings.Contains(out, "typed-in") {
		t.Fatal(out)
	}
	good("", "Using the proxy: http://"+p.Address())
	raw, _ := os.ReadFile(filepath.Join(dir, config.FileName))
	if strings.Contains(string(raw), "typed-in") {
		t.Fatal("the password is in config.json")
	}
	cfg, err := loadConfig()
	if err != nil || !cfg.Proxy().HasPassword || cfg.Accounts()[0].Alias != "Work" {
		t.Fatal(err, cfg.Proxy())
	}
	if code, out := call("", "test"); code != 1 || !strings.Contains(out, (&netproxy.Error{Reason: netproxy.Refused}).Error()) || len(p.Targets()) == 0 {
		t.Fatal(code, out)
	}
	good("", "Saved", "auto")
	good("", "socks5://10.0.0.1:1080")
	for _, bad := range []string{"on", "socks4://h:1", "http://h", "http://h:1/x", "http://u:s3cret@h:1", "http://u:s3cret@h:x", "http://h:99999"} {
		if code, out := call("", bad); code != 1 || strings.Contains(out, "s3cret") {
			t.Fatalf("%s: %d %s", bad, code, out)
		}
	}
	if code := Main([]string{"proxy", "a", "b"}, nil, io.Discard, io.Discard); code != 2 {
		t.Fatal(code)
	}
}
