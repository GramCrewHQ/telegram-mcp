package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/daemon"
)

func bare(t *testing.T) Options {
	t.Helper()
	o := testOptions(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, config.FileName), fmt.Appendf(nil, `{"mcp_port": %d, "mcp_token": "tok"}`, freePort(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	if o.Config, err = config.Load(dir, func(string) string { return "" }); err != nil {
		t.Fatal(err)
	}
	return o
}

func TestStartNeedsCredentials(t *testing.T) {
	for _, mode := range []Mode{Serve, Temporary} {
		o := bare(t)
		o.Mode = mode
		if mode == Temporary {
			o.OnYield = func() {}
		}
		e, err := New(o)
		if err != nil {
			t.Fatal(err)
		}
		err = e.Start(t.Context())
		e.Shutdown()
		if !errors.Is(err, config.ErrMissingCredentials) {
			t.Fatalf("mode %d: %v", mode, err)
		}
		// The data dir is free again.
		claim, err := daemon.TryClaim(o.Config.Dir())
		if err != nil {
			t.Fatal(err)
		}
		_ = claim.Close()
	}
}

func TestSignInNeedsCredentials(t *testing.T) {
	o := bare(t)
	o.Mode = Manage
	e := startWith(t, o)
	if err := e.StartAddAccount(""); !errors.Is(err, config.ErrMissingCredentials) || e.LoginRunner() != nil {
		t.Fatal(err)
	}
}

// Credentials injected by an app built on the engine are enough.
func TestStartWithBuildCredentials(t *testing.T) {
	config.BuildAPIID, config.BuildAPIHash = "111", "0123456789abcdef0123456789abcdef"
	defer func() { config.BuildAPIID, config.BuildAPIHash = "", "" }()
	e := startWith(t, bare(t))
	if o := e.runnerOptions(); o.APIID != 111 {
		t.Fatal(o.APIID)
	}
}
