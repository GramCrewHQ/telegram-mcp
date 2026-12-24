package cli

import (
	"bytes"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/daemon"
	"github.com/GramCrewHQ/telegram-mcp/core/engine"
	"github.com/GramCrewHQ/telegram-mcp/core/mcp"
)

func TestTokenSaverFlag(t *testing.T) {
	yes, no := true, false
	for in, want := range map[string]*bool{
		"": nil, "--token-saver": &yes, "--token-saver=true": &yes, "--token-saver=false": &no, "--filter-secrets=false --token-saver=false": &no,
	} {
		o, err := servingFlags(strings.Fields(in))
		if err != nil || (o.tokenSaver == nil) != (want == nil) || want != nil && *o.tokenSaver != *want {
			t.Errorf("%q: %v %v", in, o.tokenSaver, err)
		}
		if (o.filters.Secrets != nil) != strings.Contains(in, "secrets") {
			t.Errorf("%q: %+v", in, o.filters)
		}
	}
	home(t)
	offline(t)
	for _, bad := range []string{"--token-saver=off", "--token-saver=", "--token-savers", "--token-saver --token-saver=false"} {
		for _, command := range []string{"mcp", "serve"} {
			var out, errs bytes.Buffer
			if code := Main(append([]string{command}, strings.Fields(bad)...), strings.NewReader(""), &out, &errs); code == 0 || !strings.Contains(errs.String(), "--token-saver=true|false") {
				t.Errorf("%s %s: exit %d %s", command, bad, code, errs.String())
			}
		}
	}
}

// The first command is the instance for later ones. What it was told about the form holds for itself only.
func TestTheFirstMCPKeepsItsFormToItself(t *testing.T) {
	offline(t)
	for _, c := range []struct {
		file, env string
		flag      bool
		own, rest bool
	}{{"true", "false", false, false, true}, {"true", "", true, false, true}, {"false", "true", false, true, false}} {
		dir := home(t)
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.SetTokenSaver(c.file == "true"); err != nil {
			t.Fatal(dir, err)
		}
		t.Setenv(config.EnvTokenSaver, c.env)
		first := newHost(5 * time.Second)
		if c.flag {
			first.tokenSaver = &c.own
		}
		short := func(h *host) bool {
			var out strings.Builder
			in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n")
			if err := mcp.RunProxy(t.Context(), in, &out, h.resolve, daemon.LocalHTTPClient(time.Minute)); err != nil || !strings.Contains(out.String(), "get_chat_thread") {
				t.Fatal(err, out.String())
			}
			return strings.Contains(out.String(), "with_held_back")
		}
		if got := short(first); got != c.own {
			t.Errorf("%+v: the first gets short text: %t", c, got)
		}
		t.Setenv(config.EnvTokenSaver, "")
		if got := short(newHost(5 * time.Second)); got != c.rest {
			t.Errorf("%+v: the others get short text: %t", c, got)
		}
		first.stop()
	}
}

// The option of a command holds for that command, whatever the running instance does for others.
func TestMCPAsksARunningInstanceForItsForm(t *testing.T) {
	offline(t)
	home(t)
	startEngine(t, engine.Serve)
	on, off := true, false
	for name, c := range map[string]struct {
		flag *bool
		env  string
		want *bool
	}{
		"nothing asked": {}, "on": {flag: &on, want: &on}, "off": {flag: &off, want: &off}, "environment": {env: "false", want: &off}, "flag first": {flag: &on, env: "false", want: &on},
	} {
		t.Setenv(config.EnvTokenSaver, c.env)
		h := newHost(time.Second)
		h.tokenSaver = c.flag
		target, err := h.resolve(t.Context())
		if err != nil || (target.TokenSaver == nil) != (c.want == nil) || c.want != nil && *target.TokenSaver != *c.want {
			t.Errorf("%s: %v %v", name, target.TokenSaver, err)
		}
	}
}

// An instance from before the token saver always gives the long form.
func TestAnInstanceWithoutATokenSaver(t *testing.T) {
	offline(t)
	home(t)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	old, err := daemon.TryClaim(cfg.Dir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = old.Close() })
	var broken atomic.Bool
	if err := old.Serve(daemon.Options{Version: "0.2.0", Backend: oldBackend{broken: &broken}, MCP: func(string) http.Handler { return http.NotFoundHandler() }}); err != nil {
		t.Fatal(err)
	}
	on, off := true, false
	for _, unknown := range []bool{false, true} { // its status can't be read
		broken.Store(unknown)
		for name, c := range map[string]struct {
			flag *bool
			ok   bool
		}{"default": {ok: true}, "off": {&off, true}, "on": {&on, false}} {
			h := newHost(time.Second)
			h.tokenSaver = c.flag
			if _, err := h.resolve(t.Context()); c.ok != (err == nil) || !unknown && err != nil && !errors.Is(err, errNoTokenSaver) {
				t.Errorf("%s, unknown %t: %v", name, unknown, err)
			}
		}
	}
}
