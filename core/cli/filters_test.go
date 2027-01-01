package cli

import (
	"bytes"
	"context"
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
	"github.com/GramCrewHQ/telegram-mcp/core/safety"
)

func TestFilterFlags(t *testing.T) {
	for in, want := range map[string]safety.Filters{
		"":                              safety.DefaultFilters(),
		"--filter-secrets=false":        {UnsafeContent: true},
		"--filter-secrets":              safety.DefaultFilters(),
		"--filter-secrets=true":         safety.DefaultFilters(),
		"--filter-unsafe-content=false": {Secrets: true},
		"--filter-unsafe-content=false --filter-secrets=false": {},
		"--filter-bank=false --filter-codes=false":             safety.DefaultFilters().WithKinds(safety.AllKinds &^ safety.Bank &^ safety.Codes),
		"--filter-secrets=false --filter-wallets":              safety.DefaultFilters().WithKinds(safety.Wallets),
		"--filter-keys=true --filter-secrets=false":            safety.DefaultFilters().WithKinds(safety.Keys),
	} {
		o, err := filterFlags(strings.Fields(in))
		if err != nil {
			t.Fatal(in, err)
		}
		cfg, err := config.Load(t.TempDir(), func(string) string { return "" })
		if err != nil {
			t.Fatal(err)
		}
		cfg.OverrideFilters(o)
		if got := cfg.Filters(); got != want {
			t.Errorf("%q: %+v, want %+v", in, got, want)
		}
	}
	home(t)
	offline(t)
	for _, bad := range []string{"--filter-secret=false", "--filter-secrets=off", "--filter-secrets=", "false", "--filter-secrets=true --filter-secrets=false", "--filter-bank=off", "--filter-bank=true --filter-bank=true", "--filter-banks=false", "--bank=false", "bank"} {
		for _, command := range []string{"mcp", "mcp-proxy", "serve"} {
			var out, errs bytes.Buffer
			if code := Main(append([]string{command}, strings.Fields(bad)...), strings.NewReader(""), &out, &errs); code == 0 || !strings.Contains(errs.String(), "--filter-secrets=true|false") {
				t.Errorf("%s %s: exit %d %s", command, bad, code, errs.String())
			}
		}
	}
}

func TestMCPAppliesItsFilters(t *testing.T) {
	offline(t)
	home(t)
	off := false
	h := newHost(5 * time.Second)
	h.filters = config.FilterOverrides{Secrets: &off}
	t.Cleanup(h.stop)
	if _, err := h.resolve(t.Context()); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	d, err := daemon.Discover(t.Context(), cfg.Dir())
	if err != nil {
		t.Fatal(err)
	}
	if st, err := d.Status(t.Context()); err != nil || st.Filters == nil || *st.Filters != (safety.Filters{UnsafeContent: true}) || st.FilterKinds == nil || len(st.FilterKinds) != 0 {
		t.Errorf("%v %+v", err, st)
	}
	if !cfg.Filters().Secrets {
		t.Error("a flag must not be saved")
	}
}

// Messages come from the running instance. Filters that this command asks for
// must not be dropped in silence.
func TestMCPRefusesARunningInstanceWithOtherFilters(t *testing.T) {
	offline(t)
	home(t)
	startEngine(t, engine.Serve)
	on, off := true, false
	for name, c := range map[string]struct {
		flags config.FilterOverrides
		env   string
		ok    bool
	}{
		"nothing asked": {ok: true}, "same": {flags: config.FilterOverrides{Secrets: &on}, ok: true}, "other": {flags: config.FilterOverrides{UnsafeContent: &off}},
		"kind": {flags: config.FilterOverrides{Off: safety.Bank}}, "same kind": {flags: config.FilterOverrides{On: safety.Bank}, ok: true},
		"environment": {env: "false"}, "same environment": {env: "true", ok: true},
	} {
		t.Setenv(config.EnvFilterSecrets, c.env)
		h := newHost(time.Second)
		h.filters = c.flags
		if _, err := h.resolve(t.Context()); c.ok != (err == nil) || err != nil && !errors.Is(err, errOtherFilters) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// An instance from before the kinds says nothing about them.
func TestKindsNeedAnInstanceThatKnowsThem(t *testing.T) {
	home(t)
	on, old := true, safety.DefaultFilters()
	for name, c := range map[string]struct {
		flags config.FilterOverrides
		kinds []string
		ok    bool
	}{
		"old, nothing asked": {ok: true},
		"old, all":           {flags: config.FilterOverrides{Secrets: &on}, ok: true}, // as before
		"old, one kind":      {flags: config.FilterOverrides{On: safety.Bank}},
		"new, all":           {flags: config.FilterOverrides{Secrets: &on}, kinds: []string{"keys"}},
		"new, one kind":      {flags: config.FilterOverrides{On: safety.Keys}, kinds: []string{"keys"}, ok: true},
		"newer":              {flags: config.FilterOverrides{Secrets: &on}, kinds: append(safety.AllKinds.Names(), "future"), ok: true},
	} {
		cfg, err := config.Load(t.TempDir(), func(string) string { return "" })
		if err != nil {
			t.Fatal(err)
		}
		cfg.OverrideFilters(c.flags)
		if err := newHost(time.Second).checkFilters(cfg, &old, c.kinds); c.ok != (err == nil) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// oldBackend is what an instance from before the filters offers.
type oldBackend struct {
	daemon.Backend
	broken *atomic.Bool
}

func (b oldBackend) Accounts(context.Context) ([]mcp.AccountSummary, error) {
	if b.broken.Load() {
		return nil, errors.New("index unavailable")
	}
	return nil, nil
}

func TestAnInstanceWithoutFiltersIsReported(t *testing.T) {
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
	if err := old.Serve(daemon.Options{Version: "0.0.9", Backend: oldBackend{broken: &broken}, MCP: func(string) http.Handler { return http.NotFoundHandler() }}); err != nil {
		t.Fatal(err)
	}
	on, off := true, false
	for name, c := range map[string]struct {
		flags  config.FilterOverrides
		refuse bool
		warn   bool
	}{
		"default":  {warn: true}, // it worked before the update, so it goes on working
		"asked":    {flags: config.FilterOverrides{Secrets: &on}, refuse: true},
		"both off": {flags: config.FilterOverrides{Secrets: &off, UnsafeContent: &off}},
	} {
		h, warned := newHost(time.Second), false
		h.filters = c.flags
		h.warn = func(err error) { warned = errors.Is(err, errNoFilters) }
		if _, err := h.resolve(t.Context()); c.refuse != errors.Is(err, errNoFilters) || !c.refuse && err != nil || warned != c.warn {
			t.Errorf("%s: %v, warned %t", name, err, warned)
		}
	}
	var out, errs bytes.Buffer
	in := strings.NewReader(strings.Repeat(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n", 2))
	if code := Main([]string{"mcp"}, in, &out, &errs); code != 0 || strings.Count(errs.String(), "too old to hide secrets") != 1 {
		t.Errorf("exit %d: %q", code, errs.String())
	}

	broken.Store(true) // its status can't be read
	h, warned := newHost(time.Second), false
	h.warn = func(err error) { warned = errors.Is(err, errUnknownFilters) }
	if _, err := h.resolve(t.Context()); err != nil || !warned {
		t.Errorf("default: %v, warned %t", err, warned)
	}
	h.filters = config.FilterOverrides{Secrets: &on}
	if _, err := h.resolve(t.Context()); err == nil {
		t.Error("asked for a filter that nobody confirmed")
	}
}
