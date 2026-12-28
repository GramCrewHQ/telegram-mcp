package mtproto

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
	"github.com/gotd/td/tg"
)

// failingAPI fails the chat list, like a dropped connection mid-round.
type failingAPI struct{ fakeAPI }

func (f *failingAPI) Dialogs(ctx context.Context, max int) (store.ChatList, error) {
	return store.ChatList{}, errors.New("connection reset")
}

func TestPauseStopsTheRoundBetweenChats(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	api := &fakeAPI{}
	s := &Syncer{API: api, Store: st, Now: time.Now, MaxDialogs: 10, MaxPerChat: 10}
	if _, err := s.RefreshDialogs(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSelected(ctx, []int64{1, -2}); err != nil {
		t.Fatal(err)
	}
	s.Stop = func() bool { return api.history >= 1 } // paused after the first chat
	if _, err := s.SyncSelected(ctx); !errors.Is(err, ErrStopped) {
		t.Fatalf("a stopped round says so: %v", err)
	}
	if api.history != 1 {
		t.Fatalf("pausing must stop before the next chat, asked Telegram %d times", api.history)
	}
	// Paused before the round reaches Telegram: no getDifference either.
	api.diffCalls = 0
	_ = st.SetMeta(ctx, metaUpdState, `{"pts":1}`)
	s.Stop = func() bool { return true }
	if _, err := s.CatchUp(ctx); !errors.Is(err, ErrStopped) || api.diffCalls != 0 {
		t.Fatalf("paused: %v, %d difference calls", err, api.diffCalls)
	}
	// A round cut short by a pause is not a finished sync.
	r := NewRunner(RunnerOptions{Store: st})
	s.Stop = func() bool { r.SetPaused(true); return true }
	if err := r.syncRound(ctx, s, false); err != nil {
		t.Fatalf("a pause is not an error: %v", err)
	}
	if got := r.Status(); !got.LastSync.IsZero() || got.Error != "" || got.Syncing {
		t.Fatalf("a paused half round must not count as synced: %+v", got)
	}
}

func TestFailedRoundDoesNotCountAsSynced(t *testing.T) {
	st := newStore(t)
	r := NewRunner(RunnerOptions{Store: st})
	s := &Syncer{API: &failingAPI{}, Store: st, Now: time.Now, MaxDialogs: 10, MaxPerChat: 10}
	if err := r.syncRound(context.Background(), s, false); err == nil {
		t.Fatal("the round failed")
	}
	got := r.Status()
	if !got.LastSync.IsZero() || got.Error == "" || got.Syncing {
		t.Fatalf("a failed round must keep the last good sync time and show the error: %+v", got)
	}
	ok := &Syncer{API: &fakeAPI{}, Store: st, Now: time.Now, MaxDialogs: 10, MaxPerChat: 10}
	if err := r.syncRound(context.Background(), ok, false); err != nil {
		t.Fatal(err)
	}
	if got := r.Status(); got.LastSync.IsZero() || got.Error != "" {
		t.Fatalf("a good round sets the time and clears the error: %+v", got)
	}
}

func TestResyncResetsCursorsInsideTheLoop(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	api := &fakeAPI{}
	r := NewRunner(RunnerOptions{Store: st})
	s := &Syncer{API: api, Store: st, Now: time.Now, MaxDialogs: 10, MaxPerChat: 10}
	if _, err := s.RefreshDialogs(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSelected(ctx, []int64{-2}); err != nil {
		t.Fatal(err)
	}
	if err := r.syncRound(ctx, s, false); err != nil {
		t.Fatal(err)
	}
	r.SetPaused(true)
	r.Resync()
	if err := r.syncRound(ctx, s, false); err != nil {
		t.Fatal(err)
	}
	if c, _ := st.Cursor(ctx, -2); c == 0 {
		t.Fatal("a paused round must not touch the cursors")
	}
	r.SetPaused(false)
	if err := r.syncRound(ctx, s, false); err != nil {
		t.Fatal(err)
	}
	if last := api.histMin[len(api.histMin)-1]; last != 0 {
		t.Fatalf("after a history change the chat is read again from the start, min_id=%d", last)
	}
	if err := r.syncRound(ctx, s, false); err != nil {
		t.Fatal(err)
	}
	if last := api.histMin[len(api.histMin)-1]; last == 0 {
		t.Fatal("the reset happens once")
	}
}

func TestRetryCutsTheReconnectWait(t *testing.T) {
	r := NewRunner(RunnerOptions{})
	r.RequestSync() // while connected: only a sync, the next outage still backs off
	if len(r.retryReq) != 0 {
		t.Fatal("a sync request while online must not cut a later back-off")
	}
	r.update(func(s *Status) { s.Phase = PhaseOffline })
	done := make(chan error, 1)
	go func() { _, err := r.waitRetry(context.Background(), time.Minute); done <- err }()
	time.Sleep(20 * time.Millisecond)
	r.RequestSync()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Retry must reconnect now, not after the back-off")
	}
}

func TestFoldersLoadedBeforeTheChatListFillInLater(t *testing.T) {
	r := NewRunner(RunnerOptions{})
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	net := folderWorld(t, now)
	gw := NewGateway(tg.NewClient(Chain(net, Guard())))
	gw.now = func() time.Time { return now }
	r.mu.Lock()
	r.gw = gw
	r.mu.Unlock()
	ctx := context.Background()
	before, err := r.LoadFolders(ctx) // the chat list isn't loaded yet
	if err != nil {
		t.Fatal(err)
	}
	members := func(fs []Folder) (n int) {
		for _, f := range fs {
			n += len(f.ChatIDs)
		}
		return n
	}
	if members(before) != 0 {
		t.Fatalf("no chats known yet: %+v", before)
	}
	if _, err := gw.Dialogs(ctx, 100); err != nil {
		t.Fatal(err)
	}
	after, err := r.LoadFolders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if members(after) == 0 {
		t.Fatal("folders cached before the chat list must fill in once it loads")
	}
	n := 0
	for _, c := range net.calls {
		if c == tg.MessagesGetDialogFiltersRequestTypeID {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("still one folder request a minute, got %d", n)
	}
}
