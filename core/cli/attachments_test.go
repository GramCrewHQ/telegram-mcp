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
)

func TestOpenAttachmentsFlag(t *testing.T) {
	yes, no := true, false
	for in, want := range map[string]*bool{
		"": nil, "--open-attachments": &yes, "--open-attachments=true": &yes, "--open-attachments=false": &no, "--token-saver=false --open-attachments=false --filter-secrets=false": &no,
	} {
		o, err := servingFlags(strings.Fields(in))
		if err != nil || (o.openAttachments == nil) != (want == nil) || want != nil && *o.openAttachments != *want {
			t.Errorf("%q: %v %v", in, o.openAttachments, err)
		}
		if more := strings.Contains(in, "secrets"); (o.filters.Secrets != nil) != more || (o.tokenSaver != nil) != more {
			t.Errorf("%q: %+v", in, o)
		}
	}
	home(t)
	offline(t)
	for _, bad := range []string{"--open-attachments=off", "--open-attachments=", "--open-attachment=false", "--open-attachments --open-attachments=false"} {
		for _, command := range []string{"mcp", "serve"} {
			var out, errs bytes.Buffer
			if code := Main(append([]string{command}, strings.Fields(bad)...), strings.NewReader(""), &out, &errs); code == 0 || !strings.Contains(errs.String(), "--open-attachments=true|false") {
				t.Errorf("%s %s: exit %d %s", command, bad, code, errs.String())
			}
		}
	}
}

func TestMCPKeepsFilesClosed(t *testing.T) {
	offline(t)
	home(t)
	off := false
	h := newHost(5 * time.Second)
	h.openAttachments = &off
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
	if st, err := d.Status(t.Context()); err != nil || st.OpenAttachments == nil || *st.OpenAttachments {
		t.Errorf("%v %+v", err, st)
	}
	if !cfg.OpenAttachments() {
		t.Error("a flag must not be saved")
	}
}

// A command can keep files closed for itself. It can't open them if the running instance doesn't.
func TestMCPNextToARunningInstance(t *testing.T) {
	offline(t)
	home(t)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	eng, err := engine.New(engine.Options{Config: cfg, Keyring: keyring(), Mode: engine.Serve, RunTelegram: runTelegram})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Shutdown)
	if err := eng.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	on, off := true, false
	for name, c := range map[string]struct {
		flag     *bool
		env      string
		instance bool
		closed   bool
		fails    bool
	}{
		"nothing asked": {instance: true}, "same": {flag: &on, instance: true}, "off": {flag: &off, instance: true, closed: true}, "environment": {env: "false", instance: true, closed: true},
		"nothing asked, closed": {}, "both off": {flag: &off, closed: true}, "on, but closed": {flag: &on, fails: true},
	} {
		if err := cfg.SetOpenAttachments(c.instance); err != nil {
			t.Fatal(err)
		}
		t.Setenv(config.EnvOpenAttachments, c.env)
		h := newHost(time.Second)
		h.openAttachments = c.flag
		target, err := h.resolve(t.Context())
		if c.fails != errors.Is(err, errOtherAttachments) || !c.fails && err != nil || target.FilesClosed != c.closed {
			t.Errorf("%s: %+v %v", name, target.FilesClosed, err)
		}
	}
}

// An instance from before the switch opens every file.
func TestAnInstanceThatCantKeepFilesClosed(t *testing.T) {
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
	if err := old.Serve(daemon.Options{Version: "0.5.0", Backend: oldBackend{broken: &broken}, MCP: func(string) http.Handler { return http.NotFoundHandler() }}); err != nil {
		t.Fatal(err)
	}
	on, off := true, false
	resolve := func(flag *bool) error {
		h := newHost(time.Second)
		h.openAttachments = flag
		_, err := h.resolve(t.Context())
		return err
	}
	// Off is always a choice of the user, so it is never only a warning.
	for _, unknown := range []bool{false, true} { // its status can't be read
		broken.Store(unknown)
		if err := cfg.SetOpenAttachments(true); err != nil {
			t.Fatal(err)
		}
		if err := resolve(nil); err != nil {
			t.Error("default: ", unknown, err)
		}
		if err := resolve(&off); err == nil || !unknown && !errors.Is(err, errNoAttachments) {
			t.Error("off: ", unknown, err)
		}
		if err := cfg.SetOpenAttachments(false); err != nil {
			t.Fatal(err)
		}
		if err := resolve(nil); err == nil || !unknown && !errors.Is(err, errNoAttachments) {
			t.Error("off in config.json: ", unknown, err)
		}
	}
	if err := resolve(&on); err == nil {
		t.Error("nobody confirmed it")
	}
	broken.Store(false)
	if err := resolve(&on); err != nil {
		t.Error("on: ", err)
	}
}
