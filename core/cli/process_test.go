package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/daemon"
	"github.com/GramCrewHQ/telegram-mcp/core/mtproto"
)

// envAsCLI makes this test binary behave like gramcrew without a network, so
// tests can run, and kill, real processes.
const envAsCLI = "GRAMCREW_TEST_AS_CLI"

func TestMain(m *testing.M) {
	if os.Getenv(envAsCLI) == "" {
		os.Exit(m.Run())
	}
	runTelegram = func(ctx context.Context, _ *mtproto.Runner) error { <-ctx.Done(); return ctx.Err() }
	os.Exit(Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// A daemon that is killed can't clean up. The next process must notice and
// take over, and the CLI must keep working in between.
func TestTakeOverAfterACrash(t *testing.T) {
	offline(t)
	dir := home(t)
	cmd := exec.Command(os.Args[0], "serve")
	cmd.Env = append(os.Environ(), envAsCLI+"=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	var c *daemon.Client
	for try := 0; c == nil && try < 200; try++ {
		time.Sleep(50 * time.Millisecond)
		c, _ = daemon.Discover(t.Context(), dir)
	}
	if c == nil || c.PID() != cmd.Process.Pid {
		t.Fatal("the daemon did not come up", c)
	}
	if out := run(t, "accounts"); strings.Contains(out, "offline") {
		t.Fatal(out)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if _, err := os.Stat(filepath.Join(dir, daemon.FileName)); err != nil {
		t.Fatal("this test needs the stale file of a killed daemon:", err)
	}
	if out := run(t, "accounts"); !strings.Contains(out, "offline") {
		t.Fatal(out)
	}
	h := newHost(5 * time.Second)
	defer h.stop()
	if _, err := h.resolve(t.Context()); err != nil {
		t.Fatal(err)
	}
	if c, err := daemon.Discover(t.Context(), dir); err != nil || c.PID() != os.Getpid() {
		t.Fatal("no take-over", err)
	}
}
