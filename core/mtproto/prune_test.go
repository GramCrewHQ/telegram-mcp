package mtproto

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// topAPI is a Telegram whose chat list says which message is the newest in
// each chat; History answers up to that message.
type topAPI struct {
	fakeAPI
	kinds map[int64]string
	tops  map[int64]int // a chat left out is not in the chat list
	real  map[int64]int // the newest message History knows (default: tops)
	asked []int64
	// during runs while a history request is on its way.
	during func()
}

func (a *topAPI) Dialogs(ctx context.Context, max int) (store.ChatList, error) {
	var out []store.Chat
	for id, top := range a.tops {
		out = append(out, store.Chat{ID: id, Kind: a.kinds[id], Title: fmt.Sprint("chat ", id), TopMsgID: top})
	}
	return store.ChatList{Chats: out}, nil
}

func (a *topAPI) History(ctx context.Context, c store.Chat, minID, before int, since time.Time, max int) (store.Part, error) {
	a.asked = append(a.asked, c.ID)
	if a.during != nil {
		a.during()
	}
	top := a.tops[c.ID]
	if v, ok := a.real[c.ID]; ok {
		top = v
	}
	var out []store.Message
	for id := minID + 1; id <= top; id++ {
		out = append(out, store.Message{ChatID: c.ID, ID: id, Date: since.Add(time.Hour), Text: fmt.Sprint("message ", id)})
	}
	if len(out) == 0 {
		return store.Part{}, nil
	}
	return store.Part{Messages: out, Top: top}, nil
}

var fourKinds = map[int64]string{
	1:              store.KindUser,
	MarkChat(2):    store.KindGroup,
	MarkChannel(3): store.KindGroup, // supergroup
	MarkChannel(4): store.KindChannel,
}

func topWorld(t *testing.T) (*topAPI, *Syncer, *store.Store) {
	t.Helper()
	st := newStore(t)
	api := &topAPI{kinds: fourKinds, tops: map[int64]int{}, real: map[int64]int{}}
	var ids []int64
	for id := range fourKinds {
		api.tops[id] = 5
		ids = append(ids, id)
	}
	s := &Syncer{API: api, Store: st, Now: time.Now, MaxDialogs: 10, MaxPerChat: 100}
	ctx := context.Background()
	if _, err := s.RefreshDialogs(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSelected(ctx, ids); err != nil {
		t.Fatal(err)
	}
	return api, s, st
}

func syncOnce(t *testing.T, s *Syncer) int {
	t.Helper()
	ctx := context.Background()
	if _, err := s.RefreshDialogs(ctx); err != nil {
		t.Fatal(err)
	}
	n, err := s.SyncSelected(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A chat whose newest message is already here costs no request, whatever its
// kind; the progress still reaches the end.
func TestUnchangedChatsAskForNoHistory(t *testing.T) {
	api, s, st := topWorld(t)
	ctx := context.Background()
	if n := syncOnce(t, s); n != 4*5 || len(api.asked) != 4 {
		t.Fatalf("never synced chats (cursor 0) are fetched: %d messages, asked %v", n, api.asked)
	}
	for id := range fourKinds {
		if c, _ := st.Cursor(ctx, id); c != 5 {
			t.Fatalf("chat %d: cursor %d", id, c)
		}
	}
	api.asked = nil
	var steps []string
	s.Progress = func(done, total int) { steps = append(steps, fmt.Sprintf("%d/%d", done, total)) }
	if n := syncOnce(t, s); n != 0 || len(api.asked) != 0 {
		t.Fatalf("nothing new: want 0 history requests, asked %v", api.asked)
	}
	if fmt.Sprint(steps) != "[0/4 1/4 2/4 3/4 4/4]" {
		t.Fatalf("skipped chats count as done: %v", steps)
	}
}

// Only the chat with something new is asked, from its cursor on.
func TestOnlyChatsWithNewMessagesAreFetched(t *testing.T) {
	api, s, st := topWorld(t)
	syncOnce(t, s)
	for id := range fourKinds {
		api.asked = nil
		api.tops[id] = 8
		if n := syncOnce(t, s); n != 3 || len(api.asked) != 1 || api.asked[0] != id {
			t.Fatalf("chat %d: %d messages, asked %v", id, n, api.asked)
		}
		if c, _ := st.Cursor(context.Background(), id); c != 8 {
			t.Fatalf("chat %d: cursor %d", id, c)
		}
	}
}

// A chat missing from the latest chat list (past the first 300, say) is
// always asked: an older list's newest message says nothing about today.
func TestChatMissingFromTheListIsStillFetched(t *testing.T) {
	api, s, _ := topWorld(t)
	syncOnce(t, s)
	id := MarkChannel(4)
	delete(api.tops, id)
	api.real[id] = 9
	api.asked = nil
	if n := syncOnce(t, s); n != 4 || len(api.asked) != 1 || api.asked[0] != id {
		t.Fatalf("a chat not in the list must be read: %d messages, asked %v", n, api.asked)
	}
	// A list without a newest message for it is no better.
	api.tops[id] = 0
	api.asked = nil
	syncOnce(t, s)
	if len(api.asked) != 1 || api.asked[0] != id {
		t.Fatalf("unknown newest message: asked %v", api.asked)
	}
}

// Live messages do not move the cursor: a gap before one is still filled.
func TestLiveMessageDoesNotHideAGap(t *testing.T) {
	api, s, st := topWorld(t)
	syncOnce(t, s)
	id := MarkChannel(4)
	// 6 and 7 were missed, 8 came in live.
	if _, err := st.InsertMessages(context.Background(), []store.Message{{ChatID: id, ID: 8, Date: time.Now(), Text: "live"}}); err != nil {
		t.Fatal(err)
	}
	api.tops[id] = 8
	if n := syncOnce(t, s); n != 2 {
		t.Fatalf("messages 6 and 7 must be recovered, got %d", n)
	}
}

// Clearing the index, or switching a chat off and on, while its history is on
// the way must not leave a cursor without the messages before it: the next
// round would take the chat for up to date.
func TestIndexClearedDuringARequestIsFilledAgain(t *testing.T) {
	ctx := context.Background()
	id := MarkChannel(4)
	for name, clear := range map[string]func(st *store.Store) error{
		"clear index":  func(st *store.Store) error { return st.ClearIndex(ctx) },
		"reset cursor": func(st *store.Store) error { return st.ResetCursors(ctx) },
		"off and on": func(st *store.Store) error {
			if _, err := st.SetChatsSync(ctx, []int64{id}, false); err != nil {
				return err
			}
			_, err := st.SetChatsSync(ctx, []int64{id}, true)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			api, s, st := topWorld(t)
			syncOnce(t, s)
			api.tops[id] = 7
			api.during = func() {
				api.during = nil
				if err := clear(st); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.RefreshDialogs(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := s.SyncSelected(ctx); err != nil && !errors.Is(err, store.ErrIndexReset) {
				t.Fatal(err)
			}
			syncOnce(t, s)
			got, err := st.Recent(ctx, id, time.Time{}, 50)
			if err != nil || len(got) != 7 {
				t.Fatalf("want messages 1 to 7 back, got %d (%v)", len(got), err)
			}
		})
	}
}

// A longer history window chosen during a chat's very first request: the
// answer to the old window must not count, even if the app restarts before the
// next round (nothing but the index remembers the change then).
func TestWindowChangedDuringTheFirstRequestIsReadAgain(t *testing.T) {
	api, s, st := topWorld(t)
	ctx := context.Background()
	days := 7
	s.Lookback = func() time.Duration { return time.Duration(days) * 24 * time.Hour }
	api.during = func() {
		api.during = nil
		days = 30
		if err := st.ResetCursors(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.SyncSelected(ctx); !errors.Is(err, store.ErrIndexReset) {
		t.Fatalf("the round must stop: %v", err)
	}
	for id := range fourKinds {
		if c, _ := st.Cursor(ctx, id); c != 0 {
			t.Fatalf("chat %d counts as read with the old window (cursor %d)", id, c)
		}
	}
	if n := syncOnce(t, s); n != 4*5 {
		t.Fatalf("read again: %d messages", n)
	}
}

// The index remembers the window its cursors were read with: a change that
// never reached it (the app quit first, or the index could not be opened) is
// noticed at the next round, once.
func TestWindowChangeTheIndexMissedIsNoticed(t *testing.T) {
	api, s, _ := topWorld(t)
	days := 7
	s.Lookback = func() time.Duration { return time.Duration(days) * 24 * time.Hour }
	for _, want := range []struct{ days, asked int }{{7, 4}, {7, 0}, {30, 4}, {30, 0}} {
		days, api.asked = want.days, nil
		syncOnce(t, s)
		if len(api.asked) != want.asked {
			t.Fatalf("%d days: asked %v, want %d chats", want.days, api.asked, want.asked)
		}
	}
}

// An index from before the window was recorded may have missed a change: its
// chats are read again once, then skipped as usual.
func TestIndexWithoutAWindowIsReadAgainOnce(t *testing.T) {
	api, s, st := topWorld(t)
	for id := range fourKinds {
		if err := st.SetCursor(context.Background(), id, 5); err != nil {
			t.Fatal(err)
		}
	}
	for round, want := range []int{4, 0} {
		api.asked = nil
		syncOnce(t, s)
		if len(api.asked) != want {
			t.Fatalf("round %d: asked %v, want %d chats", round+1, api.asked, want)
		}
	}
}

// After the index is cleared the window shows a first sync again.
func TestClearedIndexForgetsTheLastSyncTime(t *testing.T) {
	_, s, st := topWorld(t)
	ctx := context.Background()
	r := NewRunner(RunnerOptions{Store: st})
	if err := r.syncRound(ctx, s, false); err != nil || r.Status().LastSync.IsZero() {
		t.Fatalf("%v %+v", err, r.Status())
	}
	if err := st.ClearIndex(ctx); err != nil {
		t.Fatal(err)
	}
	seen := false
	s.Progress = func(done, total int) {
		if seen = true; !r.Status().LastSync.IsZero() {
			t.Errorf("%d/%d: still shows the time of the cleared index", done, total)
		}
	}
	if err := r.syncRound(ctx, s, false); err != nil || !seen || r.Status().LastSync.IsZero() {
		t.Fatalf("%v %t %+v", err, seen, r.Status())
	}
}

// A round during which the index was cleared did not sync it: no time is
// saved, and another round starts right away.
func TestClearedRoundIsNotSavedAsLastSync(t *testing.T) {
	api, s, st := topWorld(t)
	ctx := context.Background()
	r := NewRunner(RunnerOptions{Store: st})
	calls := 0
	api.during = func() {
		if calls++; calls == 4 { // the last chat of the round
			if err := st.ClearIndex(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := r.syncRound(ctx, s, false); err != nil {
		t.Fatalf("a reset is not a failure: %v", err)
	}
	if v, _ := st.Meta(ctx, metaLastSync); v != "" || !r.Status().LastSync.IsZero() || r.Status().Error != "" || r.Status().Syncing {
		t.Fatalf("saved %q, %+v", v, r.Status())
	}
	if len(r.syncReq) != 1 {
		t.Fatal("the cleared index must be filled again right away")
	}
	if err := r.syncRound(ctx, s, false); err != nil || r.Status().LastSync.IsZero() {
		t.Fatalf("%v %+v", err, r.Status())
	}
}

// Background rounds read the chat list too, or a skipped channel would never
// be seen to have news (getDifference does not cover channels).
func TestBackgroundRoundFindsNewChannelMessages(t *testing.T) {
	api, s, st := topWorld(t)
	ctx := context.Background()
	r := NewRunner(RunnerOptions{Store: st})
	if err := r.syncRound(ctx, s, false); err != nil {
		t.Fatal(err)
	}
	api.asked = nil
	api.tops[MarkChannel(4)] = 6
	if err := r.syncRound(ctx, s, false); err != nil {
		t.Fatal(err)
	}
	if len(api.asked) != 1 || api.asked[0] != MarkChannel(4) {
		t.Fatalf("asked %v", api.asked)
	}
}

func TestDialogsReportTheNewestMessage(t *testing.T) {
	net := &recorder{reply: func(in bin.Encoder, out bin.Decoder) error {
		return respond(&tg.MessagesDialogs{
			Dialogs: []tg.DialogClass{
				&tg.Dialog{Peer: &tg.PeerUser{UserID: 1}, TopMessage: 10},
				&tg.Dialog{Peer: &tg.PeerChat{ChatID: 2}, TopMessage: 20},
				&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 3}, TopMessage: 30},
			},
			Users: []tg.UserClass{&tg.User{ID: 1, FirstName: "Maya"}},
			Chats: []tg.ChatClass{&tg.Chat{ID: 2, Title: "Family", Photo: &tg.ChatPhotoEmpty{}}, &tg.Channel{ID: 3, Title: "News", Broadcast: true, Photo: &tg.ChatPhotoEmpty{}}},
		}, out)
	}}
	list, err := NewGateway(tg.NewClient(Chain(net, Guard()))).Dialogs(context.Background(), 100)
	chats := list.Chats
	if err != nil || len(chats) != 3 {
		t.Fatalf("%v %+v", err, chats)
	}
	for i, want := range []int{10, 20, 30} {
		if chats[i].TopMsgID != want {
			t.Fatalf("chat %d: newest message %d, want %d", chats[i].ID, chats[i].TopMsgID, want)
		}
	}
}

// accountNet is a signed-in Telegram whose chat list waits for release.
func accountNet(release <-chan struct{}) *recorder {
	return &recorder{reply: func(in bin.Encoder, out bin.Decoder) error {
		switch in.(type) {
		case *tg.UsersGetUsersRequest:
			return respond(&tg.UserClassVector{Elems: []tg.UserClass{&tg.User{ID: 7, Self: true, FirstName: "Alex"}}}, out)
		case *tg.MessagesGetDialogsRequest:
			<-release
			return respond(&tg.MessagesDialogs{}, out)
		case *tg.UpdatesGetStateRequest:
			return respond(&tg.UpdatesState{Pts: 1, Date: 1}, out)
		case *tg.UpdatesGetDifferenceRequest:
			return respond(&tg.UpdatesDifferenceEmpty{Date: 1, Seq: 1}, out)
		}
		return fmt.Errorf("unexpected %s", MethodName(in))
	}}
}

func waitStatus(t *testing.T, r *Runner, what string, ok func(Status) bool) Status {
	t.Helper()
	for i := 0; i < 400; i++ {
		if st := r.Status(); ok(st) {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s: never happened, %+v", what, r.Status())
	return Status{}
}

// The time of the last good sync survives a restart, so the window does not
// take every launch for a first sync. A new account still has none.
func TestLastSyncSurvivesARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	launch := func(check func(r *Runner, release chan struct{})) {
		st, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		r := NewRunner(RunnerOptions{Store: st, AccountID: 7})
		release := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = r.Session(ctx, tg.NewClient(Chain(accountNet(release), Guard())), nil, nil)
		}()
		check(r, release)
		cancel()
		<-done
	}
	var first time.Time
	launch(func(r *Runner, release chan struct{}) {
		st := waitStatus(t, r, "first launch syncing", func(s Status) bool { return s.Phase == PhaseReady && s.Syncing })
		if !st.LastSync.IsZero() {
			t.Fatalf("never synced yet: %v", st.LastSync)
		}
		close(release)
		first = waitStatus(t, r, "first sync", func(s Status) bool { return !s.Syncing && !s.LastSync.IsZero() }).LastSync
	})
	launch(func(r *Runner, release chan struct{}) {
		st := waitStatus(t, r, "second launch syncing", func(s Status) bool { return s.Phase == PhaseReady && s.Syncing })
		if st.LastSync.Unix() != first.Unix() {
			t.Errorf("restart lost the last sync time: %v, want %v", st.LastSync, first)
		}
		close(release)
	})
}

// A damaged time is not worth a dead session: it reads as never synced.
func TestDamagedLastSyncReadsAsNever(t *testing.T) {
	st := newStore(t)
	r := NewRunner(RunnerOptions{Store: st})
	ctx := context.Background()
	if err := st.SetMeta(ctx, metaLastSync, "yesterday"); err != nil {
		t.Fatal(err)
	}
	if at, err := r.savedLastSync(ctx); err != nil || !at.IsZero() {
		t.Fatalf("%v %v", at, err)
	}
}

// Failed and paused rounds leave the saved time alone.
func TestOnlyAFinishedRoundIsSavedAsLastSync(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	r := NewRunner(RunnerOptions{Store: st})
	bad := &Syncer{API: &failingAPI{}, Store: st, Now: time.Now, MaxDialogs: 10, MaxPerChat: 10}
	_ = r.syncRound(ctx, bad, false)
	if v, _ := st.Meta(ctx, metaLastSync); v != "" {
		t.Fatalf("a failed round saved %q", v)
	}
	ok := &Syncer{API: &fakeAPI{}, Store: st, Now: time.Now, MaxDialogs: 10, MaxPerChat: 10}
	if err := r.syncRound(ctx, ok, false); err != nil {
		t.Fatal(err)
	}
	v, _ := st.Meta(ctx, metaLastSync)
	if at, err := time.Parse(time.RFC3339, v); err != nil || time.Since(at) > time.Minute {
		t.Fatalf("saved %q: %v", v, err)
	}
}

// A launch with 300 dialogs and 34 synced chats, through the production
// limiter: the first sync asks every chat, the next one none.
func TestColdStartWithNothingNewSkipsHistory(t *testing.T) {
	const dialogs, synced = 300, 34
	at := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	clk := &fakeClock{now: at}
	calls := map[string]int{}
	net := &recorder{reply: func(in bin.Encoder, out bin.Decoder) error {
		calls[MethodName(in)]++
		date := func(id int) int { return int(at.Unix()) - id }
		switch req := in.(type) {
		case *tg.MessagesGetDialogsRequest:
			first := 1
			if p, ok := req.OffsetPeer.(*tg.InputPeerUser); ok {
				first = int(p.UserID) + 1
			}
			res := &tg.MessagesDialogsSlice{Count: dialogs}
			for id := first; id < first+100 && id <= dialogs; id++ {
				peer := &tg.PeerUser{UserID: int64(id)}
				res.Dialogs = append(res.Dialogs, &tg.Dialog{Peer: peer, TopMessage: 1000 + id})
				res.Messages = append(res.Messages, &tg.Message{ID: 1000 + id, PeerID: peer, Date: date(id), Message: "hi"})
				res.Users = append(res.Users, &tg.User{ID: int64(id), FirstName: "U"})
			}
			return respond(res, out)
		case *tg.MessagesGetHistoryRequest:
			id := int(req.Peer.(*tg.InputPeerUser).UserID)
			return respond(&tg.MessagesMessages{Messages: []tg.MessageClass{&tg.Message{ID: 1000 + id, PeerID: &tg.PeerUser{UserID: int64(id)}, Date: date(id), Message: "hi"}}}, out)
		case *tg.UpdatesGetStateRequest:
			return respond(&tg.UpdatesState{Pts: 1, Date: 1}, out)
		case *tg.UpdatesGetDifferenceRequest:
			return respond(&tg.UpdatesDifferenceEmpty{Date: 1, Seq: 1}, out)
		}
		return fmt.Errorf("unexpected %s", MethodName(in))
	}}
	st := newStore(t)
	ctx := context.Background()
	round := func() time.Duration { // one launch: a new connection with a full bucket
		clear(calls)
		start := clk.Now()
		chain := Chain(net, Guard(), FloodWait(3, 5*time.Minute, clk.Sleep), RateLimit(requestInterval, requestBurst, clk.Now, clk.Sleep))
		s := NewSyncer(NewGateway(tg.NewClient(chain)), st)
		s.Now = clk.Now
		if err := NewRunner(RunnerOptions{Store: st}).syncRound(ctx, s, false); err != nil {
			t.Fatal(err)
		}
		return clk.Now().Sub(start)
	}
	round() // the chat list, before anything is picked
	var ids []int64
	for id := int64(1); id <= synced; id++ {
		ids = append(ids, id)
	}
	if err := st.SetSelected(ctx, ids); err != nil {
		t.Fatal(err)
	}
	if took := round(); calls["messages.getHistory"] != synced {
		t.Fatalf("first sync: %v in %v", calls, took)
	}
	took := round()
	if calls["messages.getHistory"] != 0 || calls["messages.getDialogs"] != 3 || calls["updates.getDifference"] != 1 {
		t.Fatalf("nothing new: %v", calls)
	}
	if took > time.Second {
		t.Fatalf("nothing new: the limiter alone took %v", took)
	}
	t.Logf("nothing new: %v, limiter wait %v", calls, took)
}
