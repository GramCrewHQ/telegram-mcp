package mtproto

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// chatOf has the messages 1 to n of a supergroup, one a second.
func chatOf(n int) []tg.MessageClass {
	var all []tg.MessageClass
	for id := n; id > 0; id-- {
		all = append(all, &tg.Message{ID: id, PeerID: &tg.PeerChannel{ChannelID: 6}, FromID: &tg.PeerUser{UserID: 3}, Date: id, Message: "x"})
	}
	return all
}

// The time asked for has fractions, those of messages don't.
func TestHistoryIncludesTheFirstSecond(t *testing.T) {
	var asked []tg.MessagesGetHistoryRequest
	part, err := NewGateway(tg.NewClient(answers(chatOf(150), 100, &asked))).History(t.Context(), store.Chat{ID: MarkChannel(6), Kind: store.KindGroup}, 0, 0, time.Unix(100, 5e8), 1000)
	msgs, covered := part.Messages, part.Covered
	if err != nil || msgs[len(msgs)-1].ID < int(covered.Unix()) || msgs[len(msgs)-1].ID > int(covered.Unix()) {
		t.Errorf("%v: the first is %d, complete from %d on", err, msgs[len(msgs)-1].ID, covered.Unix())
	}
}

// answers is messages.getHistory. most is how many messages it sends at most.
func answers(all []tg.MessageClass, most int, asked *[]tg.MessagesGetHistoryRequest) *recorder {
	return &recorder{reply: func(in bin.Encoder, out bin.Decoder) error {
		r, ok := in.(*tg.MessagesGetHistoryRequest)
		if !ok {
			return errors.New("unexpected")
		}
		*asked = append(*asked, *r)
		res := &tg.MessagesChannelMessages{Count: len(all)}
		for i, m := range all {
			if r.OffsetID > 0 && m.GetID() >= r.OffsetID || m.GetID() <= r.MinID || len(res.Messages) >= min(most, r.Limit) {
				continue
			}
			if len(res.Messages) == 0 {
				res.SetOffsetIDOffset(i)
			}
			res.Messages = append(res.Messages, m)
		}
		return respond(res, out)
	}}
}

func TestHistorySaysFromWhenItIsComplete(t *testing.T) {
	chat := store.Chat{ID: MarkChannel(6), Kind: store.KindGroup}
	for name, c := range map[string]struct {
		have, minID, since, max, most int
		want, covered                 int // 0: nothing is missing
		asked                         int // requests, if it matters
	}{
		"the whole chat":                     {have: 150, max: 1000, most: 100, want: 150},
		"exactly full pages":                 {have: 200, max: 1000, most: 100, want: 200},
		"up to the window":                   {have: 150, since: 100, max: 1000, most: 100, want: 51, covered: 100},
		"too many for one round":             {have: 500, max: 200, most: 100, want: 200, covered: 302},
		"all that is new":                    {have: 150, minID: 120, max: 1000, most: 100, want: 30, asked: 1},
		"a short answer with new ones":       {have: 150, minID: 20, max: 1000, most: 80, want: 130},
		"new, but long ago":                  {have: 150, minID: 20, since: 100, max: 1000, most: 100, want: 51, covered: 100},
		"a short answer that isn't the last": {have: 150, max: 1000, most: 80, want: 150},
		"an empty chat":                      {max: 1000, most: 100},
	} {
		var asked []tg.MessagesGetHistoryRequest
		part, err := NewGateway(tg.NewClient(answers(chatOf(c.have), c.most, &asked))).History(t.Context(), chat, c.minID, 0, time.Unix(int64(c.since), 0), c.max)
		msgs, covered := part.Messages, part.Covered
		if err != nil || len(msgs) != c.want || c.covered == 0 != covered.IsZero() || c.covered != 0 && covered.Unix() != int64(c.covered) {
			t.Errorf("%s: %d messages from %v (%d) on, %v", name, len(msgs), covered, covered.Unix(), err)
		}
		if c.asked != 0 && len(asked) != c.asked {
			t.Errorf("%s: %d requests", name, len(asked))
		}
	}
}

func TestBefore(t *testing.T) {
	chat := store.Chat{ID: MarkChannel(6), Kind: store.KindGroup, AccessHash: 5}
	all := chatOf(9)
	all[8] = &tg.MessageService{ID: 1, PeerID: &tg.PeerChannel{ChannelID: 6}, Date: 1, Action: &tg.MessageActionChannelMigrateFrom{ChatID: 77, Title: "Old"}}
	all[4] = &tg.MessageService{ID: 5, PeerID: &tg.PeerChannel{ChannelID: 6}, Date: 5, Action: &tg.MessageActionPinMessage{}}
	for name, c := range map[string]struct {
		before, limit, most int
		want                []int
		next                int
		group               int64
	}{
		"in the middle":     {before: 9, limit: 3, most: 100, want: []int{8, 7, 6}, next: 6},
		"a pin":             {before: 6, limit: 2, most: 100, want: []int{4}, next: 4},
		"only a pin":        {before: 6, limit: 1, most: 100, next: 5},
		"fewer than asked":  {before: 9, limit: 5, most: 2, want: []int{8, 7}, next: 7},
		"the last ones":     {before: 4, limit: 5, most: 100, want: []int{3, 2}, group: -77},
		"nothing is before": {before: 1, limit: 5, most: 100},
		"the newest":        {before: Newest, limit: 2, most: 100, want: []int{9, 8}, next: 8},
	} {
		var asked []tg.MessagesGetHistoryRequest
		net := answers(all, c.most, &asked)
		page, err := NewGateway(tg.NewClient(Chain(net, Guard()))).Before(t.Context(), chat, c.before, c.limit)
		var got []int
		for _, m := range page.Messages {
			got = append(got, m.ID)
			if m.ChatID != chat.ID {
				t.Errorf("%s: %+v", name, m)
			}
		}
		if err != nil || !slices.Equal(got, c.want) || page.Next != c.next || page.Group != c.group {
			t.Errorf("%s: %v %+v", name, err, page)
		}
		// One request, and none that marks something as read.
		if len(net.calls) != 1 || asked[0].Limit != c.limit || asked[0].OffsetID != c.before%Newest {
			t.Errorf("%s: %+v", name, asked)
		}
	}
}

func TestBeforeNeverShowsAnotherChat(t *testing.T) {
	var asked []tg.MessagesGetHistoryRequest
	gw := NewGateway(tg.NewClient(Chain(answers([]tg.MessageClass{
		&tg.Message{ID: 3, PeerID: &tg.PeerUser{UserID: 777000}, FromID: &tg.PeerUser{UserID: 777000}, Date: 3, Message: "Login code: 12345"},
		&tg.Message{ID: 2, PeerID: &tg.PeerChannel{ChannelID: 8}, Date: 2, Message: "of another chat"},
	}, 100, &asked), Guard())))
	if page, err := gw.Before(t.Context(), store.Chat{ID: MarkChannel(6), Kind: store.KindGroup}, 9, 10); err != nil || len(page.Messages) != 0 {
		t.Errorf("%v %+v", err, page)
	}
	if _, err := gw.Before(t.Context(), store.Chat{ID: store.TelegramServiceNotificationsUserID, Kind: store.KindUser}, 9, 10); !errors.Is(err, store.ErrServiceNotifications) || len(asked) != 1 {
		t.Errorf("%v, %d requests", err, len(asked))
	}
}

func TestBeforeFails(t *testing.T) {
	chat := store.Chat{ID: MarkChannel(6), Kind: store.KindGroup}
	clk := &fakeClock{now: time.Unix(0, 0)}
	pace := newPace(clk.Now, clk.Sleep, limitAll(time.Millisecond, 100, clk.Now, clk.Sleep))
	var later *RetryLaterError
	flood := &recorder{reply: func(bin.Encoder, bin.Decoder) error { return tgerr.New(420, "FLOOD_WAIT_90") }}
	gw := NewGateway(tg.NewClient(Chain(flood, pace.Middlewares()...)))
	for range 2 { // the second one doesn't even go out
		if _, err := gw.Before(t.Context(), chat, 9, 10); !errors.As(err, &later) || later.RetryAfter() < 90*time.Second || len(flood.calls) != 1 {
			t.Errorf("%v, %d requests", err, len(flood.calls))
		}
	}
	for name, reply := range map[string]func(bin.Encoder, bin.Decoder) error{
		"private": func(bin.Encoder, bin.Decoder) error { return tgerr.New(400, "CHANNEL_PRIVATE") },
		"left": func(_ bin.Encoder, out bin.Decoder) error {
			return respond(&tg.MessagesChannelMessages{Messages: chatOf(3), Count: 3, Chats: []tg.ChatClass{&tg.Channel{ID: 6, Left: true, Title: "x", Photo: &tg.ChatPhotoEmpty{}}}}, out)
		},
	} {
		if page, err := NewGateway(tg.NewClient(&recorder{reply: reply})).Before(t.Context(), chat, 9, 10); !errors.Is(err, ErrNotInChat) || len(page.Messages) != 0 {
			t.Errorf("%s: %v %+v", name, err, page)
		}
	}
}

// An old access hash doesn't mean that the account is out.
func TestBeforeWithAnUnknownPeer(t *testing.T) {
	gw := NewGateway(tg.NewClient(&recorder{reply: func(bin.Encoder, bin.Decoder) error { return tgerr.New(400, "CHANNEL_INVALID") }}))
	if _, err := gw.Before(t.Context(), store.Chat{ID: MarkChannel(6), Kind: store.KindGroup}, 9, 10); err == nil || errors.Is(err, ErrNotInChat) {
		t.Error(err)
	}
}

// What core/waiting needs is kept on every way into the index.
func TestMessagesKeepWhatTheyAnswer(t *testing.T) {
	m := &tg.Message{ID: 9, PeerID: &tg.PeerChannel{ChannelID: 6}, FromID: &tg.PeerUser{UserID: 3}, Date: 5, Message: "yes", Mentioned: true}
	m.SetReplyTo(&tg.MessageReplyHeader{ReplyToMsgID: 4})
	live, ok := MessageFromUpdate(tg.Entities{Users: map[int64]*tg.User{3: {ID: 3, Bot: true}}}, m)
	if !ok || live.Waiting == nil || !live.Waiting.Mentioned || live.Waiting.ReplyTo != 4 || !live.Waiting.Bot {
		t.Fatalf("%+v", live.Waiting)
	}
	var asked []tg.MessagesGetHistoryRequest
	part, err := NewGateway(tg.NewClient(answers([]tg.MessageClass{m}, 100, &asked))).History(t.Context(), store.Chat{ID: MarkChannel(6), Kind: store.KindGroup}, 0, 0, time.Unix(0, 0), 10)
	msgs := part.Messages
	if err != nil || len(msgs) != 1 || msgs[0].Waiting == nil || !msgs[0].Waiting.Mentioned {
		t.Fatalf("%v %+v", err, msgs)
	}
}

// floodAPI refuses one of its history requests.
type floodAPI struct {
	topAPI
	refuse int
}

func (a *floodAPI) History(ctx context.Context, c store.Chat, minID, before int, since time.Time, max int) (store.Part, error) {
	if len(a.asked) == a.refuse {
		a.asked = append(a.asked, 0)
		return store.Part{}, tgerr.New(420, "FLOOD_WAIT_60")
	}
	return a.topAPI.History(ctx, c, minID, before, since, max)
}

// After an update every chat is read again, but only once: a FLOOD_WAIT in the
// middle ends the round, and the next one goes on behind it.
func TestReadingAgainGoesOnAfterAFloodWait(t *testing.T) {
	ctx := t.Context()
	st := newStore(t)
	api := &floodAPI{topAPI: topAPI{kinds: fourKinds, tops: map[int64]int{1: 3, MarkChat(2): 3, MarkChannel(3): 3, MarkChannel(4): 3}}, refuse: -1}
	sy := &Syncer{API: api, Store: st, Now: time.Now, MaxDialogs: 10, MaxPerChat: 10}
	round := func() error {
		if _, err := sy.RefreshDialogs(ctx); err != nil {
			t.Fatal(err)
		}
		_, err := sy.SyncSelected(ctx)
		return err
	}
	if _, err := sy.RefreshDialogs(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSelected(ctx, []int64{1, MarkChat(2), MarkChannel(3), MarkChannel(4)}); err != nil {
		t.Fatal(err)
	}
	if err := round(); err != nil || len(api.asked) != 4 {
		t.Fatal(err, api.asked)
	}
	// What version 0.5.0 leaves behind.
	if err := st.SetMeta(ctx, "sync.window", Backfill.String()+" +attachments"); err != nil {
		t.Fatal(err)
	}
	api.asked, api.refuse = nil, 2
	if _, ok := tgerr.AsFloodWait(round()); !ok || len(api.asked) != 3 {
		t.Fatal("no wait", api.asked)
	}
	if err := round(); err != nil || len(api.asked) != 5 {
		t.Fatal(err, api.asked)
	}
	seen := map[int64]int{}
	for _, id := range api.asked {
		seen[id]++
	}
	for id := range fourKinds {
		if seen[id] != 1 {
			t.Errorf("chat %d was read %d times: %v", id, seen[id], api.asked)
		}
	}
	if err := round(); err != nil || len(api.asked) != 5 {
		t.Error("read again and again", err, api.asked)
	}
}

// If a round may not ask often enough to get past deleted messages, it says where the
// next one has to go on.
func TestHistoryOfOnlyDeletedMessages(t *testing.T) {
	var all []tg.MessageClass
	for id := 20; id > 0; id-- {
		all = append(all, &tg.MessageEmpty{ID: id})
	}
	chat := store.Chat{ID: MarkChannel(6), Kind: store.KindGroup}
	for name, c := range map[string]struct {
		before, max, top, next int
	}{"more than a round": {0, 1000, 20, 11}, "the rest": {11, 1000, 10, 0}, "all of them": {0, 3000, 20, 0}} {
		var asked []tg.MessagesGetHistoryRequest
		part, err := NewGateway(tg.NewClient(answers(all, 1, &asked))).History(t.Context(), chat, 2, c.before, time.Time{}, c.max)
		if err != nil || len(part.Messages) != 0 || part.Top != c.top || part.Next != c.next || !part.Covered.IsZero() {
			t.Errorf("%s: %+v %v", name, part, err)
		}
	}
}

// Telegram says so when an AI asks for older messages. Then what is here of the
// chat goes at once, also while sync is paused, and nothing else does.
func TestOlderMessagesOfALeftGroupRemoveIt(t *testing.T) {
	for name, c := range map[string]struct {
		reply func(bin.Encoder, bin.Decoder) error
		gone  bool
	}{
		"private": {func(bin.Encoder, bin.Decoder) error { return tgerr.New(400, "CHANNEL_PRIVATE") }, true},
		"left": {func(_ bin.Encoder, out bin.Decoder) error {
			return respond(&tg.MessagesChannelMessages{Messages: chatOf(3), Count: 3, Chats: []tg.ChatClass{&tg.Channel{ID: 6, Left: true, Title: "x", Photo: &tg.ChatPhotoEmpty{}}}}, out)
		}, true},
		"an old access hash": {func(bin.Encoder, bin.Decoder) error { return tgerr.New(400, "CHANNEL_INVALID") }, false},
	} {
		for _, paused := range []bool{false, true} {
			w := newWorld()
			six, seven := w.add(&tg.Channel{ID: 6, Title: "Six", Megagroup: true}), w.add(&tg.Chat{ID: 7, Title: "Seven"})
			cl := w.connect(t)
			cl.rules(t, allGroups)
			cl.round(t)
			cl.r.SetPaused(paused)
			cl.r.mu.Lock()
			cl.r.gw = NewGateway(tg.NewClient(&recorder{reply: c.reply}))
			cl.r.mu.Unlock()
			_, err := cl.r.Before(t.Context(), store.Chat{ID: six, Kind: store.KindGroup}, 9, 10)
			if err == nil || errors.Is(err, ErrNotInChat) != c.gone {
				t.Errorf("%s: %v", name, err)
			}
			_, err = cl.st.SelectedChat(t.Context(), six)
			if (err != nil) != c.gone {
				t.Errorf("%s, paused=%v: still readable: %v", name, paused, err == nil)
			}
			if _, err := cl.st.SelectedChat(t.Context(), seven); err != nil {
				t.Errorf("%s: the other one: %v", name, err)
			}
		}
	}
}
