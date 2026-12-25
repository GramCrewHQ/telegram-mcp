package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/mcp"
	"github.com/GramCrewHQ/telegram-mcp/core/safety"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// secret stands for anything only the owner may see: a chat title, an alias.
const secret = "Top secret chat"

type fakeBackend struct {
	mu       sync.Mutex
	selected []int64
}

func (*fakeBackend) Accounts(context.Context) ([]mcp.AccountSummary, error) {
	return []mcp.AccountSummary{{Identity: mcp.Identity{ID: 7, Alias: secret}, Status: "ready"}}, nil
}

func (*fakeBackend) Chats(_ context.Context, account string) (Chats, error) {
	if account == "Ghost" {
		return Chats{}, errors.New("unknown account")
	}
	return Chats{Account: mcp.Identity{ID: 7, Alias: account}, Chats: []store.Chat{{ID: 1, Title: secret}}}, nil
}

func (b *fakeBackend) SetSelected(_ context.Context, _ string, ids []int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.selected = ids
	return nil
}

func (*fakeBackend) ChangeRules(_ context.Context, account string, c store.RuleChange) (store.SyncRules, error) {
	if account == "Ghost" {
		return store.SyncRules{}, errors.New("unknown account")
	}
	return store.SyncRules{AutoAllBots: *c.Bots, AutoAllChannels: *c.Channels, AutoFolderIDs: slices.Concat(c.FolderChannels, slices.Collect(maps.Keys(c.Folders)))}, nil
}

func (*fakeBackend) Filters() safety.Filters { return safety.Filters{Secrets: true} }

func (*fakeBackend) Activity() []mcp.Activity { return []mcp.Activity{{Tool: "list_accounts"}} }

func fakeMCP(token string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	})
}

func start(t *testing.T, dir string, o Options) *Instance {
	t.Helper()
	i, err := TryClaim(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = i.Close() })
	if o.Backend == nil {
		o.Backend = &fakeBackend{}
	}
	o.Version, o.MCP = "1.2.3", fakeMCP
	if err := i.Serve(o); err != nil {
		t.Fatal(err)
	}
	return i
}

func readFile(t *testing.T, dir string) Info {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	var i Info
	if err := json.Unmarshal(raw, &i); err != nil {
		t.Fatal(err)
	}
	return i
}

func writeFile(t *testing.T, dir string, i Info) {
	t.Helper()
	raw, _ := json.Marshal(i)
	path := filepath.Join(dir, FileName)
	_ = os.Remove(path)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Boundary 1: a running daemon is found and reused over loopback IPC.
func TestARunningDaemonIsReused(t *testing.T) {
	dir := t.TempDir()
	b := &fakeBackend{}
	start(t, dir, Options{Backend: b, MCPEndpoint: "http://127.0.0.1:47821/mcp"})

	info := readFile(t, dir)
	if info.PID != os.Getpid() || info.Version != "1.2.3" || len(info.Token) != 64 || info.StartedAt.IsZero() || !strings.HasPrefix(info.Addr, "127.0.0.1:") {
		t.Fatalf("%+v", info)
	}
	if st, _ := os.Stat(filepath.Join(dir, FileName)); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("daemon.json must be private, got %v", st.Mode())
	}

	ctx := t.Context()
	c, err := Discover(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := c.Status(ctx)
	if err != nil || st.PID != os.Getpid() || st.Version != "1.2.3" || st.MCPEndpoint == "" || len(st.Accounts) != 1 || st.Filters == nil || *st.Filters != (safety.Filters{Secrets: true}) {
		t.Fatalf("%+v %v", st, err)
	}
	if a, err := c.Accounts(ctx); err != nil || len(a) != 1 || a[0].ID != 7 {
		t.Fatalf("%+v %v", a, err)
	}
	if ch, err := c.Chats(ctx, "@work & co"); err != nil || ch.Account.Alias != "@work & co" || len(ch.Chats) != 1 {
		t.Fatalf("%+v %v", ch, err)
	}
	if _, err := c.Chats(ctx, "Ghost"); err == nil || !strings.Contains(err.Error(), "unknown account") {
		t.Fatalf("the reason must reach the caller: %v", err)
	}
	if err := c.SetSelected(ctx, "", []int64{4, 5}); err != nil || !slices.Equal(b.selected, []int64{4, 5}) {
		t.Fatalf("%v %v", b.selected, err)
	}
	if a, err := c.Activity(ctx); err != nil || len(a) != 1 {
		t.Fatalf("%+v %v", a, err)
	}
	url, token := c.MCP()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("MCP over IPC: %v %v", res, err)
	}
	res.Body.Close()

	// A second instance on the same data dir is refused.
	if _, err := TryClaim(dir); !errors.Is(err, ErrRunning) {
		t.Fatalf("two instances would fight over Telegram and SQLite: %v", err)
	}
	if _, err := Claim(ctx, dir); !errors.Is(err, ErrRunning) {
		t.Fatalf("%v", err)
	}
}

func TestRulesOverTheAPI(t *testing.T) {
	ctx, yes, no := t.Context(), true, false
	change := store.RuleChange{Bots: &yes, Channels: &no, FolderChannels: []int{3}, Folders: map[int]bool{4: true}}
	dir := t.TempDir()
	start(t, dir, Options{Backend: &fakeBackend{}})
	c, err := Discover(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.ChangeRules(ctx, "", change); err != nil || !got.AutoAllBots || got.AutoAllChannels || got.AutoAllDMs || !slices.Equal(got.AutoFolderIDs, []int{3, 4}) {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := c.ChangeRules(ctx, "Ghost", change); err == nil || !strings.Contains(err.Error(), "unknown account") {
		t.Fatalf("the reason must reach the caller: %v", err)
	}
	// A field this version doesn't know must not look like it was saved.
	for _, body := range []any{map[string]bool{"everything": true}, struct{}{}, nil} {
		if code, err := c.do(ctx, http.MethodPatch, "/v1/rules", body, nil); code != http.StatusBadRequest || err == nil {
			t.Fatal(body, code, err)
		}
	}

	// An instance from before this call says so.
	old := t.TempDir()
	start(t, old, Options{Backend: struct{ Backend }{&fakeBackend{}}})
	if c, err = Discover(ctx, old); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ChangeRules(ctx, "", change); !errors.Is(err, ErrNoRules) {
		t.Fatal(err)
	}
}

// Boundary 2: no daemon, a dead pid or a closed port means standalone.
func TestNoDaemonMeansStandalone(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	check := func(what string) {
		t.Helper()
		begin := time.Now()
		if _, err := Discover(ctx, dir); !errors.Is(err, ErrNotRunning) {
			t.Fatalf("%s: %v", what, err)
		}
		if d := time.Since(begin); d > 2*ProbeTimeout {
			t.Fatalf("%s: probing took %v", what, d)
		}
	}
	check("no file")

	i := start(t, dir, Options{})
	live := readFile(t, dir)
	if err := i.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); !os.IsNotExist(err) {
		t.Fatal("daemon.json must be removed on exit")
	}
	check("clean exit")

	dead := live
	dead.PID = deadPID(t)
	writeFile(t, dir, dead)
	check("dead pid")

	writeFile(t, dir, live) // our own pid is alive, nothing listens on the port
	check("closed port")

	// The pid and the port were both reused by something else after a crash:
	// nobody holds the lock, so nothing is sent to that program.
	var asked bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked = true
		_ = json.NewEncoder(w).Encode(live)
	}))
	defer other.Close()
	squat := live
	squat.Addr = strings.TrimPrefix(other.URL, "http://")
	writeFile(t, dir, squat)
	check("reused pid and port")
	if asked {
		t.Fatal("the token was sent to an unrelated program")
	}

	// A stale file is taken over by the next daemon.
	start(t, dir, Options{})
	if now := readFile(t, dir); now.Token == live.Token || now.PID != os.Getpid() {
		t.Fatal("the stale daemon.json was not replaced")
	}
	if _, err := Discover(ctx, dir); err != nil {
		t.Fatal(err)
	}
}

// A daemon that hangs must not hang the CLI.
func TestAHangingDaemonTimesOut(t *testing.T) {
	dir := t.TempDir()
	i, err := TryClaim(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer i.Close()
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer slow.Close()
	defer close(release)
	writeFile(t, dir, Info{PID: os.Getpid(), Addr: strings.TrimPrefix(slow.URL, "http://"), Token: strings.Repeat("a", 64)})
	begin := time.Now()
	if _, err := Discover(t.Context(), dir); !errors.Is(err, ErrNotRunning) {
		t.Fatal(err)
	}
	if d := time.Since(begin); d > 2*ProbeTimeout {
		t.Fatalf("took %v", d)
	}
}

// Boundary 3: a wrong token gets 401 and not one byte of data, on every route.
func TestAWrongTokenGetsNothing(t *testing.T) {
	dir := t.TempDir()
	b := &fakeBackend{}
	start(t, dir, Options{Backend: b, OnYield: func() { t.Error("yielded to a stranger") }})
	info := readFile(t, dir)

	for _, auth := range []string{"", "Bearer ", "Bearer " + strings.Repeat("0", 64), "Bearer " + info.Token[:63], "Basic " + info.Token, info.Token} {
		for _, r := range [][2]string{{"GET", "/health"}, {"GET", "/v1/status"}, {"GET", "/v1/accounts"}, {"GET", "/v1/chats"}, {"PUT", "/v1/chats"}, {"GET", "/v1/activity"}, {"POST", "/v1/yield"}, {"POST", "/mcp"}, {"GET", "/nope"}} {
			req, _ := http.NewRequest(r[0], "http://"+info.Addr+r[1], strings.NewReader(`{"selected":[9]}`))
			if auth != "" {
				req.Header.Set("Authorization", auth)
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode != http.StatusUnauthorized || strings.Contains(string(body), secret) || strings.Contains(string(body), "1.2.3") {
				t.Fatalf("%q %v: %d %s", auth, r, res.StatusCode, body)
			}
		}
	}
	if b.selected != nil {
		t.Fatal("an unauthorized request changed the allowlist")
	}

	forged := info
	forged.Token = strings.Repeat("0", 64)
	writeFile(t, dir, forged)
	if _, err := Discover(t.Context(), dir); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a forged token: %v", err)
	}
}

// A page in a browser can't use the API even if it learned the token.
func TestBrowsersAreRefused(t *testing.T) {
	dir := t.TempDir()
	start(t, dir, Options{})
	info := readFile(t, dir)
	req, _ := http.NewRequest("GET", "http://"+info.Addr+"/v1/chats", nil)
	req.Header.Set("Authorization", "Bearer "+info.Token)
	req.Header.Set("Origin", "http://127.0.0.1:3000")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatal(res.StatusCode)
	}
}

// A forged file never makes the CLI talk to another machine or trust a file
// other users can write.
func TestAForgedFileIsNotFollowed(t *testing.T) {
	dir := t.TempDir()
	i, err := TryClaim(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer i.Close()
	good := Info{PID: os.Getpid(), Addr: "127.0.0.1:1", Token: strings.Repeat("a", 64)}
	for name, change := range map[string]func(*Info){
		"remote ip": func(i *Info) { i.Addr = "203.0.113.5:80" }, "host name": func(i *Info) { i.Addr = "localhost:80" },
		"all interfaces": func(i *Info) { i.Addr = "0.0.0.0:80" }, "url in addr": func(i *Info) { i.Addr = "127.0.0.1:80@203.0.113.5:80" },
		"no port": func(i *Info) { i.Addr = "127.0.0.1" }, "port 0": func(i *Info) { i.Addr = "127.0.0.1:0" },
		"short token": func(i *Info) { i.Token = "abc" }, "header in token": func(i *Info) { i.Token = strings.Repeat("a", 62) + "\r\n" },
		"no pid": func(i *Info) { i.PID = 0 }, "pid group": func(i *Info) { i.PID = -1 },
	} {
		bad := good
		change(&bad)
		writeFile(t, dir, bad)
		if _, err := Discover(t.Context(), dir); !errors.Is(err, ErrUntrusted) {
			t.Errorf("%s: %v", name, err)
		}
	}
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Discover(t.Context(), dir); !errors.Is(err, ErrUntrusted) {
		t.Errorf("not JSON: %v", err)
	}
	if runtime.GOOS != "windows" {
		writeFile(t, dir, good)
		for _, mode := range []os.FileMode{0o644, 0o620, 0o602} {
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
			if _, err := Discover(t.Context(), dir); !errors.Is(err, ErrUntrusted) {
				t.Errorf("mode %o: %v", mode, err)
			}
		}
	}
}

// `gramcrew mcp` holds the data dir only until the app or `serve` wants it.
func TestATemporaryInstanceStepsAside(t *testing.T) {
	dir := t.TempDir()
	var temp *Instance
	temp = start(t, dir, Options{OnYield: func() { _ = temp.Close() }})
	next, err := Claim(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if _, err := Discover(t.Context(), dir); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("the old daemon.json must be gone: %v", err)
	}
	if err := next.Serve(Options{Backend: &fakeBackend{}, MCP: fakeMCP}); err != nil {
		t.Fatal(err)
	}
	if err := temp.Close(); err != nil { // closing twice must not touch the new owner's file
		t.Fatal(err)
	}
	if _, err := Discover(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
}

func TestOnlyOneOfManyClaimsWins(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	won := make(chan *Instance, 32)
	for range 32 {
		wg.Go(func() {
			if i, err := TryClaim(dir); err == nil {
				won <- i
			} else if !errors.Is(err, ErrRunning) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	close(won)
	if len(won) != 1 {
		t.Fatalf("%d instances", len(won))
	}
	_ = (<-won).Close()
}
