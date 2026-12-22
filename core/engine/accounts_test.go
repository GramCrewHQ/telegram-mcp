package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/mcp"
	"github.com/GramCrewHQ/telegram-mcp/core/mtproto"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
	"github.com/GramCrewHQ/telegram-mcp/core/vault"
	"github.com/gotd/td/tg"
)

func register(t *testing.T, s *Engine, id int64) {
	t.Helper()
	if err := s.StartAddAccount("Work"); err != nil {
		t.Fatal(err)
	}
	p := s.pending
	if err := p.session.StoreSession(context.Background(), []byte("test-session")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.promote(p, config.Account{ID: id, DisplayName: "Test"}); err != nil {
		t.Fatal(err)
	}
}

func TestAccountLifecycle(t *testing.T) {
	s, _ := newService(t)
	register(t, s, 1)
	register(t, s, 2)
	if err := s.UpdateAccount(1, func(a *config.Account) { a.Alias = "Primary" }); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAccountPaused(1, true); err != nil {
		t.Fatal(err)
	}
	first := entry(t, s, 1).Store
	if err := first.UpsertChats(context.Background(), []store.Chat{{ID: 777, Kind: store.KindUser}}); err != nil {
		t.Fatal(err)
	}
	if got, err := entry(t, s, 2).Store.ListChats(context.Background()); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	register(t, s, 1)
	if !s.AddAccountStatus().AlreadyConnected || len(s.cfg.Accounts()) != 2 || s.cfg.Accounts()[0].Alias != "Primary" {
		t.Fatal("duplicate registration")
	}
	if !s.cfg.Accounts()[0].SyncPaused {
		t.Fatal("refresh lost pause")
	}
	if err := s.SetAccountPaused(1, false); err != nil {
		t.Fatal(err)
	}
	for i := 3; i <= 5; i++ {
		register(t, s, int64(i))
	}
	if err := s.StartAddAccount("six"); err == nil {
		t.Fatal("limit not enforced")
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 10 {
				_ = s.AddAccountStatus()
				_, _ = mcp.Summaries(context.Background(), s.Accounts())
				_, _ = s.MCP().CallTool(context.Background(), "get_daily_brief", []byte(`{}`))
			}
		})
	}
	if _, err := s.RemoveAccount(1); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if _, err := os.Stat(filepath.Join(s.cfg.Dir(), "accounts", "1")); !os.IsNotExist(err) {
		t.Fatal("residue")
	}
	if _, err := vault.New(s.opts.Keyring, s.cfg.Dir()).Account(2).SessionStorage().LoadSession(context.Background()); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(s.cfg.Dir(), func(string) string { return "" })
	if err != nil || len(cfg.Accounts()) != 4 || cfg.Accounts()[0].SyncPaused {
		t.Fatal("registry isolation", err)
	}
}

func TestRestartAndPauseLimit(t *testing.T) {
	s, _ := newService(t)
	register(t, s, 11)
	register(t, s, 22)
	if err := s.SetAccountPaused(11, true); err != nil {
		t.Fatal(err)
	}
	first, err := s.manager.Get(11)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Runner.Status().SyncPaused {
		t.Fatal("not paused")
	}
	if err := first.Store.UpsertChats(context.Background(), []store.Chat{{ID: 77, Kind: store.KindGroup}}); err != nil {
		t.Fatal(err)
	}
	if err := first.Store.SetSelected(context.Background(), []int64{77}); err != nil {
		t.Fatal(err)
	}
	opts := s.opts
	s.Shutdown()
	cfg, err := config.Load(opts.Config.Dir(), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	opts.Config = cfg
	next, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Shutdown()
	if err := next.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows, err := mcp.Summaries(context.Background(), next.Accounts())
	if err != nil || len(rows) != 2 || rows[0].Status != "paused" || rows[0].SelectedChatCount != 1 || rows[1].SelectedChatCount != 0 {
		t.Fatal(err, rows)
	}
}

func TestLiveRescanStopsPreviousWriter(t *testing.T) {
	s, _ := newService(t)
	register(t, s, 42)
	old, _ := s.manager.Get(42)
	if err := s.StartAddAccount("new"); err != nil {
		t.Fatal(err)
	}
	p := s.pending
	if err := p.session.StoreSession(t.Context(), []byte("fresh")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.promote(p, config.Account{ID: 42}); err != nil {
		t.Fatal(err)
	}
	cur, err := s.manager.Get(42)
	if err != nil || old.Context.Err() == nil || cur.Runner != p.Runner || cur.Store != old.Store || len(s.manager.List()) != 1 || !s.AddAccountStatus().AlreadyConnected {
		t.Fatal("duplicate writer or index")
	}
	if data, err := s.vault.Account(42).SessionStorage().LoadSession(t.Context()); err != nil || string(data) != "fresh" {
		t.Fatal("not refreshed")
	}
}

func TestFailedBindRevokesAndAllowsRetry(t *testing.T) {
	fake := &fakeTelegram{checks: 2}
	s, done := signIn(t, fake)
	if err := os.MkdirAll(vault.AccountDir(s.cfg.Dir(), 7), 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.SubmitPassword("pw-right-secret"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, mtproto.ErrBindFailed) {
		t.Fatal(err)
	}
	fake.mu.Lock()
	revoked := slices.Contains(fake.calls, "auth.logOut")
	fake.mu.Unlock()
	if !revoked || !s.AddAccountStatus().Telegram.LoginFailed || len(s.cfg.Accounts()) != 0 {
		t.Fatal("failed authorization not retired")
	}
	fake.mu.Lock()
	fake.signedIn = false
	fake.scanned = false
	fake.mu.Unlock()
	if err := s.StartAddAccount("retry"); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, s, "retry QR", func(st mtproto.Status) bool { return st.Phase == mtproto.PhaseQR })
}

func TestPinnedSessionRejectsWrongSelfAndExpiredSession(t *testing.T) {
	for _, signed := range []bool{true, false} {
		f := &fakeTelegram{signedIn: signed}
		r := mtproto.NewRunner(mtproto.RunnerOptions{AccountID: 99})
		err := r.Session(t.Context(), tg.NewClient(mtproto.Chain(f, mtproto.Guard())), nil, nil)
		if err == nil || r.Status().Phase != mtproto.PhaseLoggedOut || len(f.calls) != 1 {
			t.Fatal("did not fail closed", err, f.calls)
		}
	}
}

func TestPausedLogoutUsesOnlyRevocation(t *testing.T) {
	s, _ := newService(t)
	register(t, s, 7)
	if err := s.SetAccountPaused(7, true); err != nil {
		t.Fatal(err)
	}
	f := &fakeTelegram{signedIn: true}
	s.opts.RevokeTelegram = func(ctx context.Context, r *mtproto.Runner) error {
		return r.Session(ctx, tg.NewClient(mtproto.Chain(f, mtproto.Guard())), nil, nil)
	}
	result, err := s.RemoveAccount(7)
	if err != nil || !result.TelegramSignedOut || !slices.Equal(f.calls, []string{"users.getUsers", "auth.logOut"}) {
		t.Fatal(err, result, f.calls)
	}
}

func TestDamagedIndexIsolatedAndRemovable(t *testing.T) {
	s, _ := newService(t)
	register(t, s, 1)
	register(t, s, 2)
	opts := s.opts
	s.Shutdown()
	if err := os.WriteFile(filepath.Join(vault.AccountDir(s.cfg.Dir(), 1), "index.db"), []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	next, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Shutdown()
	if err := next.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := mcp.Summaries(t.Context(), next.Accounts())
	if err != nil || len(rows) != 2 || rows[0].Status != "error" {
		t.Fatal(err, rows)
	}
	if _, err := next.MCP().CallTool(t.Context(), "list_connected_chats", []byte(`{"account":"2"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := next.MCP().CallTool(t.Context(), "draft_reply", []byte(`{"chat_id":11,"text":"hi"}`)); err == nil || !strings.Contains(err.Error(), "matching_accounts") {
		t.Fatal("unverified routing", err)
	}
	if _, err := next.RemoveAccount(1); err != nil {
		t.Fatal(err)
	}
	if rows, err := mcp.Summaries(t.Context(), next.Accounts()); err != nil || len(rows) != 1 || rows[0].ID != 2 {
		t.Fatal(err, rows)
	}
}

func TestPausedRescanKeepsNewLifetime(t *testing.T) {
	s, _ := newService(t)
	register(t, s, 1)
	if err := s.SetAccountPaused(1, true); err != nil {
		t.Fatal(err)
	}
	register(t, s, 1)
	a, err := s.manager.Get(1)
	if err != nil || a.Context.Err() != nil || !a.SyncPaused || s.TelegramStatus().Phase != mtproto.PhaseReady {
		t.Fatal("paused account has no usable local lifetime")
	}
}

func TestExpiredAtCapacityUsesPendingLogin(t *testing.T) {
	s, _ := newService(t)
	for i := 1; i <= 5; i++ {
		register(t, s, int64(i))
	}
	if err := s.SetAccountPaused(1, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAccountPaused(1, false); err != nil {
		t.Fatal(err)
	}
	a, _ := s.manager.Get(1)
	f := &fakeTelegram{}
	if err := a.Runner.Session(t.Context(), tg.NewClient(f), nil, nil); err == nil {
		t.Fatal("expected expired session")
	}
	if s.TelegramStatus().Phase != mtproto.PhaseLoggedOut {
		t.Fatal("no re-authentication prompt")
	}
	if err := s.StartAddAccount(""); err != nil {
		t.Fatal(err)
	}
	if s.TelegramStatus().Phase != mtproto.PhaseConnecting {
		t.Fatal("did not switch to pending login")
	}
	if err := s.CancelAddAccount(); err != nil {
		t.Fatal(err)
	}
	if len(s.manager.List()) != 5 || s.TelegramStatus().Phase != mtproto.PhaseLoggedOut {
		t.Fatal("cancellation changed registered accounts")
	}
}

// Only accounts whose session is live are named when a QR code is made:
// Telegram refuses to sign in a named account, so one that has to sign in
// again, or whose state is unknown (paused), must be left out.
func TestQRCodeNamesOnlyLiveAccounts(t *testing.T) {
	s, _ := newService(t)
	for id := int64(1); id <= 3; id++ {
		register(t, s, id)
	}
	live := func(id int64, fake *fakeTelegram) {
		t.Helper()
		a, _ := s.manager.Get(id)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); _ = a.Runner.Session(ctx, tg.NewClient(fake), nil, nil) }()
		t.Cleanup(func() { cancel(); <-done })
	}
	reach := func(id int64, want mtproto.Phase) {
		t.Helper()
		for i := 0; i < 500; i++ {
			if a, _ := s.manager.Get(id); a.Runner.Status().Phase == want {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("account %d never reached %s", id, want)
	}
	// Restored accounts are pinned to their id (the fake signs in user 7).
	restart := func(id int64) {
		t.Helper()
		for _, paused := range []bool{true, false} {
			if err := s.SetAccountPaused(id, paused); err != nil {
				t.Fatal(err)
			}
		}
	}
	register(t, s, 7)
	restart(7)
	fake7 := &fakeTelegram{signedIn: true}
	live(7, fake7)
	reach(7, mtproto.PhaseReady)
	restart(2)
	live(2, &fakeTelegram{}) // signed out from another device
	reach(2, mtproto.PhaseLoggedOut)
	if err := s.SetAccountPaused(3, true); err != nil {
		t.Fatal(err)
	}
	if err := s.StartAddAccount(""); err != nil {
		t.Fatal(err)
	}
	if got := s.signedInIDs(); !slices.Equal(got, []int64{7}) {
		t.Fatalf("named %v, want only the live account 7", got)
	}
	// Its session is ended from another device while it runs: the next sync
	// notices, and it can be signed in again.
	fake7.mu.Lock()
	fake7.revoked = true
	fake7.mu.Unlock()
	a, _ := s.manager.Get(7)
	a.Runner.RequestSync()
	reach(7, mtproto.PhaseLoggedOut)
	if got := s.signedInIDs(); len(got) != 0 {
		t.Fatalf("named %v: a signed-out account could never sign in again", got)
	}
}
