package mtproto

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

func respond(obj bin.Encoder, output bin.Decoder) error {
	var b bin.Buffer
	if err := obj.Encode(&b); err != nil {
		return err
	}
	return output.Decode(&b)
}

func newStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "i.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestSaveDraftOnlySavesDraft(t *testing.T) {
	net := &recorder{reply: func(in bin.Encoder, out bin.Decoder) error { return respond(&tg.BoolTrue{}, out) }}
	clk := &fakeClock{now: time.Unix(0, 0)}
	gw := NewGateway(tg.NewClient(Chain(net, Guard(), FloodWait(3, time.Minute, clk.Sleep), RateLimit(time.Second, 1, clk.Now, clk.Sleep))))
	err := gw.SaveDraft(context.Background(), store.Chat{ID: 42, Kind: store.KindUser, AccessHash: 7}, "Sounds good, see you at 3")
	if err != nil {
		t.Fatal(err)
	}
	if len(net.calls) != 1 || net.calls[0] != tg.MessagesSaveDraftRequestTypeID {
		t.Fatalf("want exactly one messages.saveDraft, got %#x", net.calls)
	}
}

func TestInputPeerMarking(t *testing.T) {
	cases := []struct {
		c    store.Chat
		want string
	}{
		{store.Chat{ID: 5, Kind: store.KindUser, AccessHash: 9}, "*tg.InputPeerUser"},
		{store.Chat{ID: MarkChat(6), Kind: store.KindGroup}, "*tg.InputPeerChat"},
		{store.Chat{ID: MarkChannel(7), Kind: store.KindGroup}, "*tg.InputPeerChannel"},
		{store.Chat{ID: MarkChannel(8), Kind: store.KindChannel}, "*tg.InputPeerChannel"},
	}
	for _, c := range cases {
		p, err := InputPeer(c.c)
		if err != nil {
			t.Fatal(err)
		}
		switch pp := p.(type) {
		case *tg.InputPeerChat:
			if pp.ChatID != 6 {
				t.Fatal(pp)
			}
		case *tg.InputPeerChannel:
			if pp.ChannelID != 7 && pp.ChannelID != 8 {
				t.Fatal(pp)
			}
		}
	}
	if _, err := InputPeer(store.Chat{Kind: "bogus"}); err == nil {
		t.Fatal("unknown kind must fail")
	}
}

func TestDialogsAndHistory(t *testing.T) {
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	net := &recorder{reply: func(in bin.Encoder, out bin.Decoder) error {
		switch req := in.(type) {
		case *tg.MessagesGetDialogsRequest:
			return respond(&tg.MessagesDialogs{
				Dialogs: []tg.DialogClass{
					&tg.Dialog{Peer: &tg.PeerUser{UserID: 1}, TopMessage: 10, UnreadCount: 2},
					&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 2}, TopMessage: 20},
					&tg.Dialog{Peer: &tg.PeerChat{ChatID: 3}, TopMessage: 30},
				},
				Messages: []tg.MessageClass{
					&tg.Message{ID: 10, PeerID: &tg.PeerUser{UserID: 1}, Date: int(now.Unix())},
				},
				Users: []tg.UserClass{&tg.User{ID: 1, FirstName: "Alice", AccessHash: 11}},
				Chats: []tg.ChatClass{
					&tg.Channel{ID: 2, Title: "Builders", Megagroup: true, AccessHash: 22, Photo: &tg.ChatPhotoEmpty{}},
					&tg.Chat{ID: 3, Title: "Family", Photo: &tg.ChatPhotoEmpty{}},
				},
			}, out)
		case *tg.MessagesGetHistoryRequest:
			if req.MinID != 5 {
				t.Errorf("min_id not forwarded: %d", req.MinID)
			}
			return respond(&tg.MessagesMessages{
				Messages: []tg.MessageClass{
					&tg.Message{ID: 9, PeerID: &tg.PeerUser{UserID: 1}, FromID: &tg.PeerUser{UserID: 1}, Date: int(now.Unix()), Message: "latest"},
					&tg.MessageService{ID: 8, PeerID: &tg.PeerUser{UserID: 1}, Date: int(now.Unix()), Action: &tg.MessageActionEmpty{}},
					&tg.Message{ID: 7, PeerID: &tg.PeerUser{UserID: 1}, Out: true, Date: int(now.Add(-time.Hour).Unix()), Message: "mine"},
					&tg.Message{ID: 6, PeerID: &tg.PeerUser{UserID: 1}, Date: int(now.Add(-30 * 24 * time.Hour).Unix()), Message: "too old"},
				},
				Users: []tg.UserClass{&tg.User{ID: 1, FirstName: "Alice"}},
			}, out)
		}
		return errors.New("unexpected")
	}}
	gw := NewGateway(tg.NewClient(Chain(net, Guard())))
	ctx := context.Background()
	list, err := gw.Dialogs(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	chats := list.Chats
	if len(chats) != 3 || chats[0].Title != "Alice" || chats[0].UnreadCount != 2 || chats[1].Kind != store.KindGroup || chats[1].ID != MarkChannel(2) || chats[2].ID != -3 {
		t.Fatalf("%+v", chats)
	}
	part, err := gw.History(ctx, chats[0], 5, 0, now.Add(-7*24*time.Hour), 100)
	if err != nil {
		t.Fatal(err)
	}
	top, msgs := part.Top, part.Messages
	if top != 9 || len(msgs) != 2 || msgs[0].SenderName != "Alice" || msgs[1].SenderName != "Me" || msgs[0].ChatID != 1 {
		t.Fatalf("top=%d %+v", top, msgs)
	}
}

type fakeAPI struct {
	history   int
	histSince []time.Time
	histMin   []int
	diff      []store.Message
	diffCalls int
}

func (f *fakeAPI) Dialogs(ctx context.Context, max int) (store.ChatList, error) {
	return store.ChatList{Chats: []store.Chat{{ID: 1, Kind: store.KindUser, Title: "A"}, {ID: -2, Kind: store.KindGroup, Title: "B"}}}, nil
}

func (f *fakeAPI) Origins(context.Context, []store.Chat) (map[int64]int64, []int64, error) {
	return nil, nil, nil
}

func (f *fakeAPI) Lookup(ctx context.Context, chats []store.Chat) (Found, error) {
	return Found{}, nil
}

func (f *fakeAPI) History(ctx context.Context, c store.Chat, minID, before int, since time.Time, max int) (store.Part, error) {
	f.history++
	f.histSince = append(f.histSince, since)
	f.histMin = append(f.histMin, minID)
	return store.Part{Messages: []store.Message{{ChatID: c.ID, ID: minID + 1, Date: since.Add(time.Hour), Text: "hello"}}, Top: minID + 1}, nil
}

func (f *fakeAPI) State(ctx context.Context) (UpdState, error) { return UpdState{Pts: 100}, nil }

func (f *fakeAPI) Difference(ctx context.Context, st UpdState) ([]store.Message, UpdState, error) {
	f.diffCalls++
	return f.diff, UpdState{Pts: st.Pts + 5}, nil
}

func TestSyncWithEmptyAllowlistFetchesNothing(t *testing.T) {
	s := newStore(t)
	api := &fakeAPI{}
	sy := &Syncer{API: api, Store: s, Now: time.Now, MaxDialogs: 10, MaxPerChat: 10}
	ctx := context.Background()
	if _, err := sy.RefreshDialogs(ctx); err != nil {
		t.Fatal(err)
	}
	n, err := sy.SyncSelected(ctx)
	if err != nil || n != 0 || api.history != 0 {
		t.Fatalf("n=%d err=%v history calls=%d", n, err, api.history)
	}
}

func TestSyncBackfillsSevenDaysThenUsesCursor(t *testing.T) {
	s := newStore(t)
	api := &fakeAPI{}
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	sy := &Syncer{API: api, Store: s, Now: func() time.Time { return now }, MaxDialogs: 10, MaxPerChat: 10}
	ctx := context.Background()
	_, _ = sy.RefreshDialogs(ctx)
	_ = s.SetSelected(ctx, []int64{-2})
	if n, err := sy.SyncSelected(ctx); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if _, err := sy.SyncSelected(ctx); err != nil {
		t.Fatal(err)
	}
	if api.history != 2 || !api.histSince[0].Equal(now.Add(-7*24*time.Hour)) || api.histMin[0] != 0 || api.histMin[1] != 1 {
		t.Fatalf("calls=%d since=%v min=%v", api.history, api.histSince, api.histMin)
	}
}

func TestCatchUpUsesDifferenceAndFiltersAllowlist(t *testing.T) {
	s := newStore(t)
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	api := &fakeAPI{diff: []store.Message{
		{ChatID: 1, ID: 50, Date: now, Text: "selected"},
		{ChatID: -2, ID: 51, Date: now, Text: "not selected"},
	}}
	sy := &Syncer{API: api, Store: s, Now: func() time.Time { return now }, MaxDialogs: 10, MaxPerChat: 10}
	ctx := context.Background()
	_, _ = sy.RefreshDialogs(ctx)
	_ = s.SetSelected(ctx, []int64{1})
	if _, err := sy.CatchUp(ctx); err != nil { // first: records state only
		t.Fatal(err)
	}
	if _, err := sy.CatchUp(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Search(ctx, "selected", 0, 10)
	if len(got) != 1 || got[0].ChatID != 1 {
		t.Fatalf("%+v", got)
	}
	if raw, _ := s.Meta(ctx, metaUpdState); raw != `{"pts":105,"qts":0,"date":0,"seq":0}` {
		t.Fatalf("state not advanced: %s", raw)
	}
}

func TestWakeDetector(t *testing.T) {
	w := &WakeDetector{Gap: 90 * time.Second}
	t0 := time.Unix(1000, 0)
	if w.Tick(t0) || w.Tick(t0.Add(30*time.Second)) {
		t.Fatal("no wake expected")
	}
	if !w.Tick(t0.Add(30 * time.Minute)) {
		t.Fatal("sleep gap not detected")
	}
}

func TestDialogsPaginationAlwaysTerminates(t *testing.T) {
	page := func() *tg.MessagesDialogsSlice {
		res := &tg.MessagesDialogsSlice{Count: 1000}
		for i := 1; i <= 100; i++ {
			res.Dialogs = append(res.Dialogs, &tg.Dialog{Peer: &tg.PeerUser{UserID: int64(i)}, TopMessage: i, NotifySettings: tg.PeerNotifySettings{}})
			res.Users = append(res.Users, &tg.User{ID: int64(i), FirstName: "U"})
		}
		return res // no messages: top-message dates are unknown
	}
	net := &recorder{reply: func(in bin.Encoder, out bin.Decoder) error { return respond(page(), out) }}
	gw := NewGateway(tg.NewClient(Chain(net, Guard())))
	list, err := gw.Dialogs(context.Background(), 300)
	if err != nil {
		t.Fatal(err)
	}
	if chats := list.Chats; len(chats) != 100 || net.count() != 1 {
		t.Fatalf("chats=%d calls=%d", len(chats), net.count())
	}
}
