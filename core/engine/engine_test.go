package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/accounts"
	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/daemon"
	"github.com/GramCrewHQ/telegram-mcp/core/mcp"
	"github.com/GramCrewHQ/telegram-mcp/core/mtproto"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
	"github.com/GramCrewHQ/telegram-mcp/core/vault"
)

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// offline stands in for the Telegram connection so tests never dial out.
func offline(ctx context.Context, _ *mtproto.Runner) error { <-ctx.Done(); return ctx.Err() }

func notRevoked(context.Context, *mtproto.Runner) error { return mtproto.ErrNotReady }

func testOptions(t *testing.T) Options {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, config.FileName), fmt.Appendf(nil, `{"mcp_port": %d, "mcp_token": "tok", "api_id": 1, "api_hash": "test"}`, freePort(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(dir, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	return Options{Config: cfg, Keyring: vault.NewMemoryKeyring(), RunTelegram: offline, RevokeTelegram: notRevoked}
}

func startWith(t *testing.T, o Options) *Engine {
	t.Helper()
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Shutdown)
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

func newService(t *testing.T) (*Engine, *vault.MemoryKeyring) {
	t.Helper()
	o := testOptions(t)
	return startWith(t, o), o.Keyring.(*vault.MemoryKeyring)
}

func entry(t *testing.T, s *Engine, id int64) accounts.Entry {
	t.Helper()
	a, err := s.Manager().Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestMCPEndpointServesEmptyAllowlist(t *testing.T) {
	s, _ := newService(t)
	register(t, s, 1)
	req, _ := http.NewRequest("POST", mcp.Endpoint(s.cfg.MCPPort()), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_connected_chats","arguments":{}}}`))
	req.Header.Set("Authorization", "Bearer tok")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if b, _ := io.ReadAll(res.Body); !strings.Contains(string(b), `"text":"[]"`) {
		t.Fatalf("%s", b)
	}
}

func TestLogoutWipesEverything(t *testing.T) {
	s, kr := newService(t)
	register(t, s, 1)
	if _, err := s.RemoveAccount(1); err != nil {
		t.Fatal(err)
	}
	if _, err := kr.Get(vault.Service, vault.DEKAccount); !errors.Is(err, vault.ErrKeyNotFound) {
		t.Fatal("keychain key survived logout")
	}
	if _, err := os.Stat(vault.AccountDir(s.cfg.Dir(), 1)); !os.IsNotExist(err) {
		t.Fatal("local data survived logout")
	}
}

type failingDelete struct{ vault.Keyring }

func (failingDelete) Delete(service, account string) error { return errors.New("keychain locked") }

func TestLogoutWipesLocalDataEvenIfKeychainFails(t *testing.T) {
	o := testOptions(t)
	o.Keyring = failingDelete{o.Keyring}
	s := startWith(t, o)
	register(t, s, 1)
	if _, err := s.RemoveAccount(1); err == nil || !strings.Contains(err.Error(), "keychain") {
		t.Fatalf("want a loud keychain error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(vault.AccountDir(s.cfg.Dir(), 1), vault.SessionFile)); !os.IsNotExist(err) {
		t.Fatal("encrypted session must be removed")
	}
}

// An app built on the engine follows accounts through the two hooks.
func TestHooksFollowTheAccounts(t *testing.T) {
	var mu sync.Mutex
	var events []string
	note := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, fmt.Sprintf(format, args...))
	}
	o := testOptions(t)
	o.OnAccount = func(id int64, r *accounts.AccountRuntime) {
		note("start %d", id)
		r.Go(func(ctx context.Context) { <-ctx.Done(); note("stop %d", id) })
	}
	o.OnRemoved = func(id int64) error { note("removed %d", id); return errors.New("cleanup failed") }
	s := startWith(t, o)
	register(t, s, 5)
	if _, err := s.RemoveAccount(5); err == nil || !strings.Contains(err.Error(), "cleanup failed") {
		t.Fatalf("a failed cleanup must be reported: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(events, []string{"start 5", "stop 5", "removed 5"}) {
		t.Fatal(events)
	}
}

// Two engines on one data dir would sign each other out of Telegram.
func TestOneEnginePerDataDir(t *testing.T) {
	s, _ := newService(t)
	register(t, s, 1)
	o := s.opts
	o.RunTelegram = func(context.Context, *mtproto.Runner) error { t.Error("opened Telegram twice"); return nil }
	for _, mode := range []Mode{Serve, Manage, Temporary} {
		o.Mode, o.OnYield = mode, nil
		if mode == Temporary {
			o.OnYield = func() {}
		}
		second, err := New(o)
		if err != nil {
			t.Fatal(err)
		}
		if err := second.Start(t.Context()); !errors.Is(err, daemon.ErrRunning) {
			t.Fatalf("mode %d: %v", mode, err)
		}
		if second.StartAddAccount("") == nil {
			t.Fatalf("mode %d could sign in next to the running engine", mode)
		}
		second.Shutdown()
	}
	if _, err := daemon.Discover(t.Context(), s.cfg.Dir()); err != nil {
		t.Fatalf("a refused start damaged the running one: %v", err)
	}
}

func TestPortTakenByAnotherProgram(t *testing.T) {
	o := testOptions(t)
	ln, err := mcp.Listen(o.Config.MCPPort())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(t.Context()); !errors.Is(err, mcp.ErrPortInUse) {
		t.Fatal(err)
	}
	s.Shutdown()
	claim, err := daemon.TryClaim(o.Config.Dir())
	if err != nil {
		t.Fatalf("a failed start keeps the data dir locked: %v", err)
	}
	_ = claim.Close()
}

// The next owner starts only after the previous one let go of everything:
// the tool call in progress, the index and the port.
func TestShutdownFinishesTheCallInProgress(t *testing.T) {
	o := testOptions(t)
	s := startWith(t, o)
	register(t, s, 1)
	a := entry(t, s, 1)
	if err := a.Store.UpsertChats(t.Context(), []store.Chat{{ID: 9, Kind: store.KindUser, Title: "Maya"}}); err != nil {
		t.Fatal(err)
	}
	c, err := daemon.Discover(t.Context(), o.Config.Dir())
	if err != nil {
		t.Fatal(err)
	}
	release, err := a.Acquire() // a call that is still running
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { s.Shutdown(); close(done) }()
	time.Sleep(50 * time.Millisecond)
	if _, err := daemon.TryClaim(o.Config.Dir()); !errors.Is(err, daemon.ErrRunning) {
		t.Fatalf("the data dir was free while a call still used the index: %v", err)
	}
	if _, err := a.Store.ListChats(context.Background()); err != nil {
		t.Fatalf("the index was closed under a running call: %v", err)
	}
	release()
	<-done
	if _, err := c.Accounts(t.Context()); err == nil {
		t.Fatal("still serving")
	}
	o.Config, err = config.Load(o.Config.Dir(), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	startWith(t, o) // the same port and index are free again
}

func TestBackendNeverGuessesTheAccount(t *testing.T) {
	s, _ := newService(t)
	b := backend{s}
	if _, err := b.Chats(t.Context(), ""); !errors.Is(err, ErrNoAccount) {
		t.Fatal(err)
	}
	register(t, s, 1)
	if got, err := b.Chats(t.Context(), ""); err != nil || got.Account.ID != 1 {
		t.Fatal(got, err)
	}
	register(t, s, 2) // both have the alias Work
	for _, sel := range []string{"", "work"} {
		if err := b.SetSelected(t.Context(), sel, []int64{}); err == nil {
			t.Fatalf("%q is ambiguous", sel)
		}
	}
	if got, err := b.Chats(t.Context(), "2"); err != nil || got.Account.ID != 2 {
		t.Fatal(got, err)
	}
	if err := s.UpdateAccount(1, func(a *config.Account) { a.Enabled = false }); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Chats(t.Context(), "1"); err == nil {
		t.Fatal("a disabled account answered")
	}
}

// The registry may change while Start waits for the previous owner to leave;
// saving what was loaded before that would drop its accounts.
func TestStartReadsTheRegistryAfterTheHandover(t *testing.T) {
	o := testOptions(t)
	late := o
	var err error
	if late.Config, err = config.Load(o.Config.Dir(), func(string) string { return "" }); err != nil {
		t.Fatal(err)
	}
	first := startWith(t, o)
	register(t, first, 1)
	first.Shutdown()
	second := startWith(t, late)
	register(t, second, 2)
	saved, err := config.Load(o.Config.Dir(), func(string) string { return "" })
	if err != nil || len(saved.Accounts()) != 2 {
		t.Fatalf("an account was lost: %+v %v", saved.Accounts(), err)
	}
}

// A removal that is still talking to Telegram must finish before the next
// program gets the data dir: it writes the registry and deletes files.
func TestShutdownWaitsForARemoval(t *testing.T) {
	t.Run("shutdown", func(t *testing.T) { shutdownDuringRemoval(t, false) })
	t.Run("context canceled first", func(t *testing.T) { shutdownDuringRemoval(t, true) }) // SIGTERM
}

func shutdownDuringRemoval(t *testing.T, cancelFirst bool) {
	asked, answer := make(chan struct{}), make(chan struct{})
	o := testOptions(t)
	o.RevokeTelegram = func(context.Context, *mtproto.Runner) error { close(asked); <-answer; return nil }
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Shutdown)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	register(t, s, 1)
	removed, down := make(chan error, 1), make(chan struct{})
	go func() { _, err := s.RemoveAccount(1); removed <- err }()
	<-asked
	if cancelFirst {
		cancel()
		time.Sleep(100 * time.Millisecond)
	}
	go func() { s.Shutdown(); close(down) }()
	time.Sleep(200 * time.Millisecond)
	_, err = daemon.TryClaim(o.Config.Dir())
	port, portErr := mcp.Listen(o.Config.MCPPort())
	close(answer)
	if portErr == nil { // all that an older app looks at
		_ = port.Close()
		t.Fatal("the MCP port was free during a removal")
	}
	if !errors.Is(err, daemon.ErrRunning) {
		t.Fatalf("the data dir was free during a removal: %v", err)
	}
	<-down
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	if _, err := s.RemoveAccount(1); err == nil {
		t.Fatal("removal after shutdown")
	}
	if err := s.UpdateAccount(1, func(*config.Account) {}); err == nil {
		t.Fatal("update after shutdown")
	}
	if port, err = mcp.Listen(o.Config.MCPPort()); err != nil {
		t.Fatalf("the port is still taken after shutdown: %v", err)
	}
	_ = port.Close()
}

func TestDisablingAnAccountDisconnectsIt(t *testing.T) {
	var live, started atomic.Int32
	o := testOptions(t)
	o.RunTelegram = func(ctx context.Context, _ *mtproto.Runner) error {
		started.Add(1)
		live.Add(1)
		defer live.Add(-1)
		<-ctx.Done()
		return ctx.Err()
	}
	s := startWith(t, o)
	register(t, s, 1)
	register(t, s, 2)
	set := func(on bool) {
		t.Helper()
		if err := s.UpdateAccount(1, func(a *config.Account) { a.Enabled = on }); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(want int32) {
		t.Helper()
		for range 200 {
			if live.Load() == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("%d connections, want %d", live.Load(), want)
	}
	wait(2)
	set(false)
	wait(1)
	before := started.Load()
	set(true)
	wait(2)
	if n := started.Load() - before; n != 1 {
		t.Fatalf("enabling started %d connections", n)
	}
	if err := s.UpdateAccount(1, func(a *config.Account) { a.ID = 3 }); err == nil {
		t.Fatal("an account ID can't change")
	}
}
