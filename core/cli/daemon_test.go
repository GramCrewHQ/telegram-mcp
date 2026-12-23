package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/daemon"
	"github.com/GramCrewHQ/telegram-mcp/core/engine"
	"github.com/GramCrewHQ/telegram-mcp/core/mcp"
	"github.com/GramCrewHQ/telegram-mcp/core/mtproto"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
	"github.com/GramCrewHQ/telegram-mcp/core/vault"
)

// offline stands in for Telegram; dialed counts the connections opened.
func offline(t *testing.T) (dialed func() int) {
	t.Helper()
	calls := make(chan struct{}, 100)
	old := runTelegram
	runTelegram = func(ctx context.Context, _ *mtproto.Runner) error {
		calls <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	t.Cleanup(func() { runTelegram = old })
	return func() int { return len(calls) }
}

// home is a data dir with one signed-in account, "Work", and two chats.
func home(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	dir := t.TempDir()
	t.Setenv("GRAMCREW_HOME", dir)
	t.Setenv(EnvKeyringDir, t.TempDir())
	body := fmt.Sprintf(`{"mcp_port":%d,"mcp_token":"tok","api_id":1,"api_hash":"test","accounts":[{"id":7,"alias":"Work","username":"alex","enabled":true}]}`, port)
	if err := os.WriteFile(filepath.Join(dir, config.FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	path := vault.AccountDir(dir, 7)
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(path, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.UpsertChats(t.Context(), []store.Chat{{ID: 1, Kind: store.KindUser, Title: "Alice"}, {ID: 2, Kind: store.KindGroup, Title: "Team"}}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetAccount(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	return dir
}

func startEngine(t *testing.T, mode engine.Mode) *engine.Engine {
	t.Helper()
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	e, err := engine.New(engine.Options{Config: cfg, Keyring: keyring(), Mode: mode, RunTelegram: runTelegram})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Shutdown)
	if err := e.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return e
}

func run(t *testing.T, args ...string) string {
	t.Helper()
	var out, errs bytes.Buffer
	if code := Main(args, nil, &out, &errs); code != 0 {
		t.Fatalf("%v: exit %d: %s", args, code, errs.String())
	}
	return out.String()
}

// Boundary 1: with a daemon running, every command goes through it.
func TestCommandsReuseTheRunningDaemon(t *testing.T) {
	dialed := offline(t)
	home(t)
	e := startEngine(t, engine.Serve)
	// The daemon's index has a chat title no other process can know: it
	// proves where the answer came from.
	acct, err := e.Manager().Get(7)
	if err != nil {
		t.Fatal(err)
	}
	if out := run(t, "status"); !strings.Contains(out, fmt.Sprintf("running (pid %d", os.Getpid())) || !strings.Contains(out, "Work") {
		t.Fatal(out)
	}
	if out := run(t, "accounts"); !strings.Contains(out, `"alias":"Work"`) || strings.Contains(out, "offline") {
		t.Fatal(out)
	}
	if out := run(t, "allow", "--account", "work", "2"); !strings.Contains(out, "1 chat(s) connected") {
		t.Fatal(out)
	}
	if got, _ := acct.Store.SelectedChats(t.Context()); len(got) != 1 || got[0].ID != 2 {
		t.Fatalf("%+v", got)
	}
	if out := run(t, "chats"); !strings.Contains(out, "✓ 2") || !strings.Contains(out, "Alice") {
		t.Fatal(out)
	}

	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"claude-code"}}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_connected_chats","arguments":{}}}` + "\n")
	var out, errs bytes.Buffer
	if code := Main([]string{"mcp"}, in, &out, &errs); code != 0 || !strings.Contains(out.String(), "Team") {
		t.Fatal(code, out.String(), errs.String())
	}
	// The daemon's own audit log has the call, so it ran there.
	if log := e.MCP().Activity().List(); len(log) != 1 || log[0].ClientName != "claude-code" {
		t.Fatalf("%+v", log)
	}
	if out := run(t, "activity"); !strings.Contains(out, "claude-code") || !strings.Contains(out, "list_connected_chats") {
		t.Fatal(out)
	}
	if dialed() != 1 {
		t.Fatalf("%d Telegram connections for one account", dialed())
	}
	// Nothing may manage accounts behind the daemon's back.
	for _, args := range [][]string{{"serve"}, {"login"}, {"logout", "Work"}} {
		errs.Reset()
		if code := Main(args, nil, &out, &errs); code != 1 || !strings.Contains(errs.String(), "another GramCrew instance is running") {
			t.Fatal(args, code, errs.String())
		}
	}
}

// Boundary 2: without one, the CLI works on its own, also after a crash.
func TestCommandsWorkStandalone(t *testing.T) {
	dialed := offline(t)
	dir := home(t)
	for _, crashed := range []bool{false, true} {
		if crashed {
			stale := daemon.Info{PID: os.Getpid(), Addr: "127.0.0.1:1", Token: strings.Repeat("a", 64)}
			raw, _ := json.Marshal(stale)
			if err := os.WriteFile(filepath.Join(dir, daemon.FileName), raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if out := run(t, "status"); !strings.Contains(out, "not running") || !strings.Contains(out, "Work") {
			t.Fatal(out)
		}
		if out := run(t, "accounts"); !strings.Contains(out, `"status":"offline"`) {
			t.Fatal(out)
		}
		if out := run(t, "allow", "1"); !strings.Contains(out, "1 chat(s) connected") {
			t.Fatal(out)
		}
		if out := run(t, "chats"); !strings.Contains(out, "✓ 1") {
			t.Fatal(out)
		}
		if dialed() != 0 {
			t.Fatal("reading the index must not connect to Telegram")
		}
	}

	// `mcp` becomes the instance: one connection, and it answers.
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_connected_chats","arguments":{}}}` + "\n")
	var out, errs bytes.Buffer
	if code := Main([]string{"mcp"}, in, &out, &errs); code != 0 || !strings.Contains(out.String(), "Alice") {
		t.Fatal(code, out.String(), errs.String())
	}
	if dialed() != 1 {
		t.Fatalf("%d connections", dialed())
	}
	if _, err := os.Stat(filepath.Join(dir, daemon.FileName)); !os.IsNotExist(err) {
		t.Fatal("daemon.json left behind")
	}
}

func TestAllowSaysWhenAPausedAccountSyncs(t *testing.T) {
	offline(t)
	dir := home(t)
	path := filepath.Join(dir, config.FileName)
	raw, _ := os.ReadFile(path)
	if err := os.WriteFile(path, bytes.Replace(raw, []byte(`"enabled":true`), []byte(`"enabled":true,"sync_paused":true`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := run(t, "allow", "1"); !strings.Contains(out, "once it is resumed") {
		t.Fatal("standalone:", out)
	}
	startEngine(t, engine.Serve)
	if out := run(t, "allow", "1"); !strings.Contains(out, "once it is resumed") {
		t.Fatal("daemon:", out)
	}
}

// Boundary 3: a forged token is refused by the daemon and the CLI stops,
// instead of opening a second connection next to it.
func TestAForgedDaemonFileStopsTheCLI(t *testing.T) {
	dialed := offline(t)
	dir := home(t)
	startEngine(t, engine.Serve)
	path := filepath.Join(dir, daemon.FileName)
	var info daemon.Info
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &info) != nil {
		t.Fatal(err)
	}
	info.Token = strings.Repeat("0", 64)
	raw, _ = json.Marshal(info)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"status"}, {"accounts"}, {"chats"}, {"allow", "1"}, {"activity"}} {
		var out, errs bytes.Buffer
		if code := Main(args, nil, &out, &errs); code != 1 || out.Len() != 0 || !strings.Contains(errs.String(), "rejected the token") {
			t.Fatal(args, code, out.String(), errs.String())
		}
	}
	h := newHost(hostPatience)
	defer h.stop()
	begin := time.Now()
	if _, err := h.resolve(t.Context()); !errors.Is(err, daemon.ErrUnauthorized) || time.Since(begin) > 5*time.Second {
		t.Fatalf("mcp must say what is wrong, soon, and not start next to a live daemon: %v after %v", err, time.Since(begin))
	}
	if dialed() != 1 {
		t.Fatalf("%d connections", dialed())
	}
}

// Two AI apps each start `gramcrew mcp`: the second uses the first, takes
// over when it ends, and both make room for `serve`.
func TestSeveralAIAppsShareOneConnection(t *testing.T) {
	dialed := offline(t)
	dir := home(t)
	one, two := newHost(5*time.Second), newHost(5*time.Second)
	defer one.stop()
	defer two.stop()
	a, err := one.resolve(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	b, err := two.resolve(t.Context())
	if err != nil || a != b || dialed() != 1 {
		t.Fatalf("%v %v %v, %d connections", a, b, err, dialed())
	}
	one.stop()
	if b, err = two.resolve(t.Context()); err != nil || a == b || dialed() != 2 {
		t.Fatalf("no take-over: %v %v, %d", b, err, dialed())
	}
	startEngine(t, engine.Serve)
	c, err := daemon.Discover(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	url, _ := c.MCP()
	if got, err := two.resolve(t.Context()); err != nil || got.Endpoint != url || got == b || dialed() != 3 {
		t.Fatalf("%v %v, want %s, %d", got, err, url, dialed())
	}
}

// An app version without daemon.json holds the MCP port: use it as before.
func TestAnOlderAppIsUsedThroughItsPort(t *testing.T) {
	dialed := offline(t)
	dir := home(t)
	e := startEngine(t, engine.Serve)
	// Make it look like one: no lock, no daemon.json. (The lock file is
	// replaced, so the engine's own lock no longer guards the dir.)
	for _, f := range []string{daemon.FileName, "daemon.lock"} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Skip("the platform keeps locked files:", err)
		}
	}
	if out := run(t, "accounts"); strings.Contains(out, "offline") || !strings.Contains(out, "Work") {
		t.Fatal(out)
	}
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_accounts","arguments":{}}}` + "\n")
	var out bytes.Buffer
	if code := Main([]string{"mcp-proxy"}, in, &out, io.Discard); code != 0 || !strings.Contains(out.String(), "Work") {
		t.Fatal(code, out.String())
	}
	if len(e.MCP().Activity().List()) != 1 || dialed() != 1 {
		t.Fatal("the call did not reach the older app, or Telegram was opened twice", dialed())
	}
}

// The MCP token stays on this computer: no request goes through a proxy or
// follows a redirect. The older app's port is where both clients of this
// package send it.
func TestTheTokenNeverLeavesThroughAProxyOrRedirect(t *testing.T) {
	record := func(hits *atomic.Int32) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			_, _ = io.WriteString(w, "[]")
		}))
		t.Cleanup(s.Close)
		return s
	}
	var proxied, redirected, direct atomic.Int32
	proxy, elsewhere := record(&proxied), record(&redirected)

	// Go never proxies loopback addresses from the environment, so give the
	// default transport a proxy that takes everything.
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	old := http.DefaultTransport
	tr := old.(*http.Transport).Clone()
	tr.Proxy = http.ProxyURL(proxyURL)
	http.DefaultTransport = tr
	t.Cleanup(func() { http.DefaultTransport = old; tr.CloseIdleConnections() })

	offline(t)
	dir := home(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"mcp_port":%d,"mcp_token":"tok","api_id":1,"api_hash":"test"}`, ln.Addr().(*net.TCPAddr).Port)
	if err := os.WriteFile(filepath.Join(dir, config.FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	older := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer tok" {
			direct.Add(1)
		}
		http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
	})}
	go func() { _ = older.Serve(ln) }()
	t.Cleanup(func() { _ = older.Close() })

	for name, call := range map[string]func(){
		"olderAccounts": func() {
			if rows, ok := olderAccounts(t.Context(), cfg); ok {
				t.Errorf("a redirect is not an answer: %v", rows)
			}
		},
		"runMCP": func() {
			var out bytes.Buffer
			in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n")
			if err := runMCP(config.FilterOverrides{}, in, &out, io.Discard); err != nil || !strings.Contains(out.String(), "HTTP 307") {
				t.Errorf("runMCP: %v %s", err, out.String())
			}
		},
	} {
		proxied.Store(0)
		redirected.Store(0)
		direct.Store(0)
		call()
		if p, r, d := proxied.Load(), redirected.Load(), direct.Load(); p != 0 || r != 0 || d != 1 {
			t.Errorf("%s: %d via proxy, %d redirected, %d direct (want 0, 0, 1)", name, p, r, d)
		}
	}
}

// Opening an index can migrate it, so even a read needs the data dir. While
// somebody has it but doesn't answer, commands must refuse.
func TestTheIndexIsNeverOpenedNextToAnotherOwner(t *testing.T) {
	offline(t)
	dir := home(t)
	index := filepath.Join(vault.AccountDir(dir, 7), "index.db")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	refused := func(what, want string) {
		t.Helper()
		for _, args := range [][]string{{"chats"}, {"allow", "1"}} {
			var out, errs bytes.Buffer
			if code := Main(args, nil, &out, &errs); code != 1 || !strings.Contains(errs.String(), want) {
				t.Fatalf("%s: %v: %d %s%s", what, args, code, out.String(), errs.String())
			}
		}
		if after, _ := os.ReadFile(index); !bytes.Equal(before, after) {
			t.Fatalf("%s: the index was written", what)
		}
	}
	claim, err := daemon.TryClaim(dir) // starting, or signing in
	if err != nil {
		t.Fatal(err)
	}
	refused("owner without an API", "another GramCrew instance is running")
	_ = claim.Close()

	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := mcp.Listen(cfg.MCPPort()) // an app version that knows no lock
	if err != nil {
		t.Fatal(err)
	}
	refused("older app", "port is already in use")
	_ = ln.Close()

	st, err := store.Open(index)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetAccount(t.Context(), 8); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	if before, err = os.ReadFile(index); err != nil {
		t.Fatal(err)
	}
	refused("someone else's index", "belongs to another account")
}
