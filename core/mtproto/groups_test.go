package mtproto

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// world is a Telegram whose chats a test can change between rounds.
type world struct {
	now     time.Time
	dialogs []*tg.Dialog
	users   []tg.UserClass
	chats   []tg.ChatClass
	filters []tg.DialogFilterClass
	history map[int64][]tg.MessageClass
	refuse  map[int64]error // of a history request
	// count overrides how many dialogs Telegram says there are.
	count int
	asked []int64 // history requests
	// origins says which group (raw id) a supergroup was.
	origins map[int64]int64
	// during runs while Telegram works on a request.
	during func(method string)
	calls  map[string]int
}

func newWorld() *world {
	return &world{now: time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC), history: map[int64][]tg.MessageClass{}, refuse: map[int64]error{}, calls: map[string]int{}, origins: map[int64]int64{}}
}

// add puts a chat at the top of the list, with one message.
func (w *world) add(c tg.ChatClass, more ...func(*tg.Dialog)) int64 {
	var p tg.PeerClass
	switch c := c.(type) {
	case *tg.Channel:
		c.Photo, p = &tg.ChatPhotoEmpty{}, &tg.PeerChannel{ChannelID: c.ID}
	case *tg.Chat:
		c.Photo, p = &tg.ChatPhotoEmpty{}, &tg.PeerChat{ChatID: c.ID}
	case *tg.ChatForbidden:
		p = &tg.PeerChat{ChatID: c.ID}
	case *tg.ChannelForbidden:
		p = &tg.PeerChannel{ChannelID: c.ID}
	}
	id := peerID(p)
	w.remove(id)
	d := &tg.Dialog{Peer: p, TopMessage: 10}
	for _, f := range more {
		f(d)
	}
	w.dialogs, w.chats = append(w.dialogs, d), append(w.chats, c)
	if w.history[id] == nil {
		w.history[id] = []tg.MessageClass{&tg.Message{ID: 10, PeerID: p, Date: int(w.now.Add(-time.Hour).Unix()), Message: fmt.Sprint("hello from ", id)}}
	}
	return id
}

func (w *world) remove(id int64) {
	w.dialogs = slices.DeleteFunc(w.dialogs, func(d *tg.Dialog) bool { return peerID(d.Peer) == id })
	w.chats = slices.DeleteFunc(w.chats, func(c tg.ChatClass) bool { got, _, _ := stateOf(c); return got == id })
}

func (w *world) Invoke(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
	w.calls[MethodName(in)]++
	if w.during != nil {
		defer w.during(MethodName(in))
	}
	switch r := in.(type) {
	case *tg.MessagesGetDialogsRequest:
		res := &tg.MessagesDialogsSlice{Count: max(w.count, len(w.dialogs)), Users: w.users}
		start := 0
		if r.OffsetID != 0 {
			start = r.OffsetID % 100_000 // see below
		}
		for i := start; i < min(start+r.Limit, len(w.dialogs)); i++ {
			d := *w.dialogs[len(w.dialogs)-1-i] // the newest first
			if len(w.dialogs) > 100 {
				d.TopMessage = 100_000 + i + 1 // so the offset says where the page ends
			}
			res.Dialogs = append(res.Dialogs, &d)
			for _, c := range w.chats { // only those of this page
				if id, _, _ := stateOf(c); id == peerID(d.Peer) {
					res.Chats = append(res.Chats, c)
				}
			}
			res.Messages = append(res.Messages, &tg.Message{ID: d.TopMessage, PeerID: d.Peer, Date: int(w.now.Unix()) - i - 1, Message: "top"})
		}
		return respond(res, out)
	case *tg.MessagesGetHistoryRequest:
		id := inputPeerID(r.Peer, 0)
		w.asked = append(w.asked, id)
		if err := w.refuse[id]; err != nil {
			return err
		}
		res := &tg.MessagesMessages{Users: w.users}
		for _, m := range w.history[id] {
			if m.GetID() > r.MinID && (r.OffsetID == 0 || m.GetID() < r.OffsetID) {
				res.Messages = append(res.Messages, m)
			}
		}
		for _, c := range w.chats {
			if got, _, _ := stateOf(c); got == id {
				res.Chats = append(res.Chats, c)
			}
		}
		return respond(res, out)
	case *tg.MessagesGetChatsRequest:
		return w.lookup(r.ID, MarkChat, "CHAT_ID_INVALID", out)
	case *tg.ChannelsGetChannelsRequest:
		var ids []int64
		for _, c := range r.ID {
			ids = append(ids, c.(*tg.InputChannel).ChannelID)
		}
		return w.lookup(ids, MarkChannel, "CHANNEL_INVALID", out)
	case *tg.ChannelsGetFullChannelRequest:
		id := r.Channel.(*tg.InputChannel).ChannelID
		if err := w.refuse[MarkChannel(id)]; err != nil {
			return err
		}
		full := &tg.ChannelFull{ID: id, ChatPhoto: &tg.PhotoEmpty{}}
		if from := w.origins[id]; from != 0 {
			full.SetMigratedFromChatID(from)
		}
		return respond(&tg.MessagesChatFull{FullChat: full}, out)
	case *tg.MessagesGetDialogFiltersRequest:
		return respond(&tg.MessagesDialogFilters{Filters: w.filters}, out)
	case *tg.UpdatesGetStateRequest:
		return respond(&tg.UpdatesState{Pts: 1, Date: 1}, out)
	case *tg.UpdatesGetDifferenceRequest:
		return respond(&tg.UpdatesDifferenceEmpty{Date: 1, Seq: 1}, out)
	}
	return fmt.Errorf("unexpected %s", MethodName(in))
}

// lookup answers for the chats it knows. One it doesn't fails the request.
func (w *world) lookup(ids []int64, mark func(int64) int64, unknown string, out bin.Decoder) error {
	res := &tg.MessagesChats{}
	for _, id := range ids {
		i := slices.IndexFunc(w.chats, func(c tg.ChatClass) bool { got, _, _ := stateOf(c); return got == mark(id) })
		if i < 0 {
			return tgerr.New(400, unknown)
		}
		res.Chats = append(res.Chats, w.chats[i])
	}
	return respond(res, out)
}

type client struct {
	*world
	st *store.Store
	r  *Runner
	s  *Syncer
}

func (w *world) connect(t *testing.T) *client {
	t.Helper()
	st := newStore(t)
	r := NewRunner(RunnerOptions{Store: st})
	gw := NewGateway(tg.NewClient(Chain(w, Guard())))
	gw.now = func() time.Time { return w.now }
	s := NewSyncer(gw, st)
	s.Now = gw.now
	r.mu.Lock()
	r.gw, r.syncer = gw, s
	r.mu.Unlock()
	return &client{w, st, r, s}
}

func (c *client) rules(t *testing.T, r store.SyncRules) {
	t.Helper()
	if _, err := c.st.SetSyncRules(context.Background(), r); err != nil {
		t.Fatal(err)
	}
}

func (c *client) round(t *testing.T) {
	t.Helper()
	c.asked = nil
	clear(c.calls)
	c.now = c.now.Add(2 * time.Minute)
	if err := c.r.syncRound(context.Background(), c.s, false); err != nil {
		t.Fatal(err)
	}
}

// texts are the messages an AI could read, by chat.
func (c *client) texts(t *testing.T) map[int64]int {
	t.Helper()
	msgs, err := c.st.Recent(context.Background(), 0, time.Unix(0, 0), store.MaxLimit)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int64]int{}
	for _, m := range msgs {
		out[m.ChatID]++
	}
	return out
}

func (c *client) wantRead(t *testing.T, what string, ids ...int64) {
	t.Helper()
	got := c.texts(t)
	for _, id := range ids {
		if got[id] == 0 {
			t.Errorf("%s: chat %d can't be read", what, id)
		}
	}
	if len(got) != len(ids) {
		t.Errorf("%s: readable %v, want %v", what, got, ids)
	}
}

var allGroups = store.SyncRules{AutoAllGroups: true}

// Every kind of group, in every state it can be in while the user is a member.
func TestAllGroupsReadsEveryKindOfGroup(t *testing.T) {
	w := newWorld()
	muted := func(d *tg.Dialog) { d.NotifySettings.SetMuteUntil(int(w.now.Add(time.Hour).Unix())) }
	archived := func(d *tg.Dialog) { d.SetFolderID(1) }
	pinned := func(d *tg.Dialog) { d.Pinned = true }
	silenced := &tg.Channel{ID: 9, Title: "Read only", Megagroup: true}
	silenced.SetBannedRights(tg.ChatBannedRights{SendMessages: true})
	silenced.SetDefaultBannedRights(tg.ChatBannedRights{SendMessages: true})
	forum := w.add(&tg.Channel{ID: 3, Title: "Forum", Megagroup: true, Forum: true})
	general := &tg.Message{ID: 9, PeerID: &tg.PeerChannel{ChannelID: 3}, Date: int(w.now.Add(-time.Hour).Unix()), Message: "in General"}
	topic := &tg.Message{ID: 10, PeerID: &tg.PeerChannel{ChannelID: 3}, Date: int(w.now.Add(-time.Hour).Unix()), Message: "in a topic"}
	header := &tg.MessageReplyHeader{ForumTopic: true}
	header.SetReplyToMsgID(4)
	topic.SetReplyTo(header)
	w.history[forum] = []tg.MessageClass{topic, general}
	groups := []int64{
		forum,
		w.add(&tg.Chat{ID: 1, Title: "Group"}),
		w.add(&tg.Channel{ID: 1, Title: "Supergroup", Megagroup: true}),
		w.add(&tg.Channel{ID: 2, Title: "Broadcast group", Megagroup: true, Gigagroup: true}),
		w.add(&tg.Channel{ID: 21, Title: "Broadcast group, only that", Gigagroup: true}),
		w.add(&tg.Channel{ID: 4, Title: "Joined discussion group", Megagroup: true, HasLink: true}),
		w.add(&tg.Channel{ID: 5, Title: "Archived", Megagroup: true}, archived),
		w.add(&tg.Chat{ID: 5, Title: "Archived"}, archived),
		w.add(&tg.Channel{ID: 6, Title: "Muted", Megagroup: true}, muted),
		w.add(&tg.Channel{ID: 7, Title: "Pinned", Megagroup: true}, pinned),
		w.add(&tg.Channel{ID: 8, Title: "Protected", Megagroup: true, Noforwards: true}),
		w.add(&tg.Chat{ID: 8, Title: "Protected", Noforwards: true}),
		w.add(silenced),
		w.add(&tg.Channel{ID: 10, Megagroup: true}), // no name
	}
	w.add(&tg.Channel{ID: 30, Title: "Channel", Broadcast: true, HasLink: true})
	w.add(&tg.Channel{ID: 31, Title: "Direct messages of a channel", Megagroup: true, Monoforum: true, Left: true})
	w.add(&tg.Channel{ID: 32, Title: "Something new"})
	w.add(&tg.Channel{ID: 33, Title: "Discussion group, not joined", Megagroup: true, Left: true})
	c := w.connect(t)
	c.rules(t, allGroups)
	c.round(t)
	c.wantRead(t, "all groups", groups...)
	if n := c.texts(t)[forum]; n != 2 {
		t.Errorf("%d messages of the forum, want one per topic", n)
	}
}

// The direct messages of a channel are private conversations. No rule and no
// folder opens them, but the user can.
func TestChannelDirectMessagesAreOpenedByHandOnly(t *testing.T) {
	w := newWorld()
	id := w.add(&tg.Channel{ID: 31, Title: "News", Megagroup: true, Monoforum: true, Left: true, AccessHash: 5})
	w.filters = []tg.DialogFilterClass{&tg.DialogFilter{ID: 2, Groups: true, Broadcasts: true, IncludePeers: []tg.InputPeerClass{&tg.InputPeerChannel{ChannelID: 31}}}}
	c := w.connect(t)
	c.rules(t, store.SyncRules{AutoAllDMs: true, AutoAllBots: true, AutoAllGroups: true, AutoAllChannels: true, AutoFolderIDs: []int{2}})
	c.round(t)
	c.wantRead(t, "every rule")
	if _, err := c.st.SetChatsSync(context.Background(), []int64{id}, true); err != nil {
		t.Fatal(err)
	}
	c.round(t)
	c.wantRead(t, "by hand", id)
}

// Messages of a discussion group reach people who only commented there.
func TestNotJoinedGroupIsNeverAdded(t *testing.T) {
	c := newWorld().connect(t)
	c.rules(t, allGroups)
	for name, ch := range map[string]*tg.Channel{
		"not joined": {ID: 33, Title: "Comments", Megagroup: true, Left: true},
		"min":        {ID: 34, Title: "Comments", Megagroup: true, Min: true},
	} {
		m := &tg.Message{ID: 1, PeerID: &tg.PeerChannel{ChannelID: ch.ID}, Date: 1, Message: "hello"}
		if err := c.r.handleMessage(context.Background(), updateWith(nil, []tg.ChatClass{ch}), m); err != nil {
			t.Fatal(err)
		}
		c.wantRead(t, name)
		if list, _ := c.st.ListChats(context.Background()); len(list) != 0 {
			t.Errorf("%s: %+v", name, list)
		}
	}
}

// upgradeGroup turns the group with the raw id 5 into the supergroup 50.
func (w *world) upgradeGroup(listed bool) (service tg.MessageClass, old *tg.Chat) {
	old = &tg.Chat{ID: 5, Title: "Team", Deactivated: true}
	old.SetMigratedTo(&tg.InputChannel{ChannelID: 50, AccessHash: 1})
	w.add(old)
	if !listed { // Telegram still knows it
		w.dialogs = slices.DeleteFunc(w.dialogs, func(d *tg.Dialog) bool { return peerID(d.Peer) == MarkChat(5) })
	}
	w.add(&tg.Channel{ID: 50, Title: "Team", Megagroup: true})
	w.origins[50] = 5
	return &tg.MessageService{ID: 11, PeerID: &tg.PeerChat{ChatID: 5}, Date: 1, Action: &tg.MessageActionChatMigrateTo{ChannelID: 50}}, old
}

// The new group follows the setting of the old one, however GramCrew learns
// that they are the same.
func TestUpgradedGroupFollows(t *testing.T) {
	ctx, before, after := context.Background(), MarkChat(5), MarkChannel(50)
	live := func(id int64) (tg.Entities, tg.MessageClass) {
		return updateWith(nil, []tg.ChatClass{&tg.Channel{ID: id, Title: "Team", Megagroup: true}}),
			&tg.Message{ID: 2, PeerID: &tg.PeerChannel{ChannelID: id}, Date: 1, Message: "first in the new group"}
	}
	for name, learn := range map[string]func(t *testing.T, c *client){
		"chat list":                func(t *testing.T, c *client) { c.upgradeGroup(true) },
		"looked up":                func(t *testing.T, c *client) { c.upgradeGroup(false) },
		"message of the old group": func(t *testing.T, c *client) { m, _ := c.upgradeGroup(false); push(t, c, tg.Entities{}, m) },
		"entity in an update": func(t *testing.T, c *client) {
			_, old := c.upgradeGroup(false)
			e, m := live(50)
			e.Chats[5] = old
			push(t, c, e, m)
		},
		"nothing but a new message": func(t *testing.T, c *client) { c.upgradeGroup(false); e, m := live(50); push(t, c, e, m) },
		"message of the new group": func(t *testing.T, c *client) {
			c.upgradeGroup(false)
			push(t, c, tg.Entities{}, &tg.MessageService{ID: 1, PeerID: &tg.PeerChannel{ChannelID: 50}, Date: 1, Action: &tg.MessageActionChannelMigrateFrom{ChatID: 5, Title: "Team"}})
		},
		"while paused": func(t *testing.T, c *client) {
			c.r.SetPaused(true)
			m, _ := c.upgradeGroup(false)
			push(t, c, tg.Entities{}, m)
			c.r.SetPaused(false)
			e, msg := live(50)
			push(t, c, e, msg)
		},
	} {
		for setting, rules := range map[string]store.SyncRules{
			"rule":     allGroups,
			"by hand":  {ManualIncludeIDs: []int64{before}},
			"folder":   {AutoFolderIDs: []int{2}},
			"excluded": {AutoAllGroups: true, ManualExcludeIDs: []int64{before}},
		} {
			t.Run(name+", "+setting, func(t *testing.T) {
				w := newWorld()
				w.filters = []tg.DialogFilterClass{&tg.DialogFilterChatlist{ID: 2, IncludePeers: []tg.InputPeerClass{&tg.InputPeerChat{ChatID: 5}}}}
				w.add(&tg.Chat{ID: 5, Title: "Team"})
				c := w.connect(t)
				c.rules(t, rules)
				c.round(t)
				c.round(t)
				learn(t, c)
				check := func(when string) {
					t.Helper()
					if setting == "excluded" {
						c.wantRead(t, when)
						return
					}
					c.wantRead(t, when, before, after) // the older messages stay
				}
				if setting == "excluded" {
					check("before the next round")
				}
				c.round(t)
				if name == "looked up" && c.calls["messages.getChats"] != 1 {
					t.Errorf("%v", c.calls)
				}
				check("after it")
				c.round(t)
				check("and later")
				if slices.Contains(c.asked, before) {
					t.Error("the old group is still asked for new messages")
				}
				if chats, _ := c.st.ListChats(ctx); len(chats) != 1 || chats[0].ID != after {
					t.Errorf("%+v", chats)
				}
			})
		}
	}
}

func push(t *testing.T, c *client, e tg.Entities, m tg.MessageClass) {
	t.Helper()
	if err := c.r.handleMessage(context.Background(), e, m); err != nil {
		t.Fatal(err)
	}
}

// A folder that has all groups but this one keeps it out after the upgrade.
func TestUpgradedGroupStaysOutOfItsFolder(t *testing.T) {
	w := newWorld()
	w.filters = []tg.DialogFilterClass{&tg.DialogFilter{ID: 2, Groups: true, ExcludePeers: []tg.InputPeerClass{&tg.InputPeerChat{ChatID: 5}}}}
	w.add(&tg.Chat{ID: 5, Title: "Team"})
	other := w.add(&tg.Chat{ID: 6, Title: "Other"})
	c := w.connect(t)
	c.rules(t, store.SyncRules{AutoFolderIDs: []int{2}})
	c.round(t)
	c.wantRead(t, "before", other)
	w.upgradeGroup(true)
	c.round(t)
	c.wantRead(t, "after", other)
}

// A group the user is no longer in is neither read nor in the way of others.
func TestLeftGroupsAreForgotten(t *testing.T) {
	ctx := context.Background()
	for name, leave := range map[string]func(w *world){
		"left":       func(w *world) { w.add(&tg.Channel{ID: 6, Title: "Six", Megagroup: true, Left: true}) },
		"thrown out": func(w *world) { w.add(&tg.ChannelForbidden{ID: 6, Title: "Six", Megagroup: true}) },
		"missing, still known": func(w *world) {
			w.add(&tg.Channel{ID: 6, Title: "Six", Megagroup: true, Left: true})
			w.dialogs = w.dialogs[:len(w.dialogs)-1]
		},
		"missing, not known": func(w *world) { w.remove(MarkChannel(6)) },
		"history refused":    func(w *world) { w.refuse[MarkChannel(6)] = tgerr.New(406, "CHANNEL_PRIVATE"); bump(w, 6) },
		"history of a public group": func(w *world) {
			bump(w, 6)
			w.chats = append(w.chats, &tg.Channel{ID: 6, Megagroup: true, Left: true, Photo: &tg.ChatPhotoEmpty{}})
		},
		"history refused, no reason": func(w *world) { w.refuse[MarkChannel(6)] = tgerr.New(400, "CHANNEL_INVALID"); w.remove(MarkChannel(6)) },
	} {
		for how, rules := range map[string]store.SyncRules{"rule": allGroups, "by hand": {ManualIncludeIDs: []int64{MarkChannel(6), MarkChat(7)}}} {
			t.Run(name+", "+how, func(t *testing.T) {
				w := newWorld()
				six, seven := w.add(&tg.Channel{ID: 6, Title: "Six", Megagroup: true}), w.add(&tg.Chat{ID: 7, Title: "Seven"})
				c := w.connect(t)
				c.rules(t, rules)
				c.round(t)
				c.wantRead(t, "both", six, seven)
				leave(w)
				w.history[seven] = append([]tg.MessageClass{&tg.Message{ID: 12, PeerID: &tg.PeerChat{ChatID: 7}, Date: int(w.now.Unix()), Message: "news"}}, w.history[seven]...)
				bumpPeer(w, seven, 12)
				c.round(t)
				c.round(t)
				c.wantRead(t, "after", seven)
				if n := c.texts(t)[seven]; n != 2 {
					t.Errorf("the other group has %d messages", n)
				}
				if _, err := c.st.SelectedChat(ctx, six); err == nil {
					t.Error("still connected")
				}
			})
		}
	}
	for name, now := range map[string]tg.ChatClass{
		"left": &tg.Chat{ID: 7, Title: "Seven", Left: true}, "thrown out": &tg.ChatForbidden{ID: 7, Title: "Seven"}, "deleted": &tg.Chat{ID: 7, Title: "Seven", Deactivated: true},
	} {
		w := newWorld()
		w.add(&tg.Chat{ID: 7, Title: "Seven"})
		six := w.add(&tg.Channel{ID: 6, Title: "Six", Megagroup: true})
		c := w.connect(t)
		c.rules(t, allGroups)
		c.round(t)
		w.add(now)
		c.round(t)
		c.wantRead(t, "basic group "+name, six)
	}
}

func bump(w *world, channel int64) { bumpPeer(w, MarkChannel(channel), 12) }
func bumpPeer(w *world, id int64, top int) {
	for _, d := range w.dialogs {
		if peerID(d.Peer) == id {
			d.TopMessage = top
		}
	}
}

// Telegram says at once that the user is out of a group. If it is one that
// isn't among the recent chats, it was looked up not long ago.
func TestLeavingAnOldGroupIsNoticedAtOnce(t *testing.T) {
	w := newWorld()
	old := w.add(&tg.Channel{ID: 6, Title: "Old", Megagroup: true})
	for i := range int64(recentDialogs + 20) {
		w.add(&tg.Chat{ID: 1000 + i, Title: "Busy"})
	}
	c := w.connect(t)
	c.rules(t, store.SyncRules{ManualIncludeIDs: []int64{old}})
	c.round(t)
	c.round(t)
	c.round(t)
	c.wantRead(t, "a member", old)
	if n := w.calls["channels.getChannels"]; n != 0 {
		t.Errorf("looked up %d times within an hour", n)
	}
	for _, ch := range w.chats {
		if ch, ok := ch.(*tg.Channel); ok {
			ch.Left = true
		}
	}
	if err := c.r.channelChanged(context.Background(), tg.Entities{}, 6); err != nil {
		t.Fatal(err)
	}
	c.round(t)
	c.wantRead(t, "left")
}

// With more chats than a round reads, every group is found, stays found, and
// what is still missing is counted.
func TestManyChats(t *testing.T) {
	ctx := context.Background()
	w := newWorld()
	w.filters = []tg.DialogFilterClass{
		&tg.DialogFilterChatlist{ID: 2, IncludePeers: []tg.InputPeerClass{&tg.InputPeerChannel{ChannelID: 6}}},
		&tg.DialogFilter{ID: 3, Groups: true},
		&tg.DialogFilter{ID: 4, Groups: true, ExcludeMuted: true},
	}
	oldest := w.add(&tg.Channel{ID: 6, Title: "Oldest", Megagroup: true})
	for i := range int64(700) {
		w.add(&tg.Chat{ID: 1000 + i, Title: "Busy"})
	}
	c := w.connect(t)
	c.round(t)
	list, _ := c.st.ListChats(ctx)
	if len(list) != 701 || list[700].ID != oldest {
		t.Fatalf("%d chats", len(list))
	}
	if n, _ := c.st.Counter(ctx, store.CounterChatsNotListed); n != 0 || w.calls["messages.getDialogs"] != 8 {
		t.Fatalf("%d not listed, %v", n, w.calls)
	}
	for _, r := range []store.SyncRules{allGroups, {AutoFolderIDs: []int{2}}, {AutoFolderIDs: []int{3}}, {ManualIncludeIDs: []int64{oldest}}} {
		c.rules(t, r)
		for range 3 { // also when a round reads the recent chats only
			c.round(t)
			if w.calls["messages.getDialogs"] != 3 {
				t.Fatalf("%v", w.calls)
			}
			if _, err := c.st.SelectedChat(ctx, oldest); err != nil {
				t.Fatalf("%+v: %v", r, err)
			}
		}
	}
	// Whether an old chat is muted now is not known, so that folder has the recent ones only.
	c.rules(t, store.SyncRules{AutoFolderIDs: []int{4}})
	c.round(t)
	if got, _ := c.st.SelectedChats(ctx); len(got) != recentDialogs {
		t.Errorf("%d chats", len(got))
	}
	// The next day the long list is read again. This time it isn't enough.
	c.s.MaxAllDialogs = 400
	c.now = c.now.Add(25 * time.Hour)
	c.round(t)
	if n, _ := c.st.Counter(ctx, store.CounterChatsNotListed); n != 301 {
		t.Errorf("%d not listed", n)
	}
	c.round(t)
	if n, _ := c.st.Counter(ctx, store.CounterChatsNotListed); n != 301 {
		t.Errorf("a short list changed it to %d", n)
	}
	// A message brings a chat that was not listed.
	e := updateWith(nil, []tg.ChatClass{&tg.Chat{ID: 9999, Title: "Silent so far"}})
	push(t, c, e, &tg.Message{ID: 1, PeerID: &tg.PeerChat{ChatID: 9999}, Date: 1, Message: "hello"})
	if list, _ := c.st.ListChats(ctx); len(list) != 702 {
		t.Errorf("%d chats", len(list))
	}
}

// A page full of deleted accounts, or one that ends with a chat without a date,
// is not the end of the list.
func TestChatListGoesOnPastOddPages(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	net := &recorder{reply: func(in bin.Encoder, out bin.Decoder) error {
		first := in.(*tg.MessagesGetDialogsRequest).OffsetID
		res := &tg.MessagesDialogsSlice{Count: 250}
		for id := first + 1; id <= min(first+100, 250); id++ {
			p := &tg.PeerUser{UserID: int64(id)}
			res.Dialogs = append(res.Dialogs, &tg.Dialog{Peer: p, TopMessage: id})
			res.Users = append(res.Users, &tg.User{ID: int64(id), FirstName: "U", Deleted: id <= 100})
			if id != 200 { // its newest message was deleted
				res.Messages = append(res.Messages, &tg.Message{ID: id, PeerID: p, Date: int(now.Unix()) - id, Message: "x"})
			}
		}
		return respond(res, out)
	}}
	list, err := NewGateway(tg.NewClient(Chain(net, Guard()))).Dialogs(context.Background(), 300)
	if err != nil || len(list.Chats) != 150 || !list.Complete || *list.NotListed != 0 {
		t.Fatalf("%d chats, %+v, %v", len(list.Chats), list.NotListed, err)
	}
}

// All Channels is on for an account with hundreds of them.
func TestAllChannelsAsksForFewHistories(t *testing.T) {
	w := newWorld()
	group := w.add(&tg.Channel{ID: 6, Title: "Quiet group", Megagroup: true})
	for i := range int64(250) {
		w.add(&tg.Channel{ID: 1000 + i, Title: "News", Broadcast: true})
	}
	c := w.connect(t)
	c.rules(t, store.SyncRules{AutoAllGroups: true, AutoAllChannels: true})
	c.round(t)
	if len(c.asked) != store.MaxChannelBackfill+1 || !slices.Contains(c.asked, group) {
		t.Fatalf("asked for %d histories: %v", len(c.asked), c.asked)
	}
	// Any other channel keeps what arrives.
	quiet := MarkChannel(1000)
	e := updateWith(nil, []tg.ChatClass{&tg.Channel{ID: 1000, Title: "News", Broadcast: true}})
	push(t, c, e, &tg.Message{ID: 11, PeerID: &tg.PeerChannel{ChannelID: 1000}, Date: int(w.now.Unix()), Message: "post"})
	if c.texts(t)[quiet] != 1 {
		t.Error("a post that arrived is missing")
	}
}

// After a reconnect the chats of the long list are still known.
func TestReconnectKeepsTheLongList(t *testing.T) {
	gw, next, other := NewGateway(nil), NewGateway(nil), NewGateway(nil)
	gw.SetSelf(&tg.User{ID: 1})
	next.SetSelf(&tg.User{ID: 1})
	other.SetSelf(&tg.User{ID: 2})
	gw.rememberPeers(map[int64]peerInfo{-5: {kind: store.KindGroup, recent: true}})
	next.inherit(gw)
	other.inherit(gw)
	if next.PeersLoaded() || len(next.peers) != 1 || len(other.peers) != 0 {
		t.Fatalf("%v %v", next.peers, other.peers)
	}
	next.rememberPeers(map[int64]peerInfo{-6: {kind: store.KindGroup, recent: true}})
	if next.peers[-5].recent || !next.peers[-6].recent || !gw.peers[-5].recent {
		t.Fatalf("%v %v", next.peers, gw.peers)
	}
}

// An update that shows that the user left counts at once, also while paused.
func TestLeavingIsSeenInAnUpdate(t *testing.T) {
	ctx := context.Background()
	out := &tg.Channel{ID: 6, Title: "Six", Megagroup: true, Left: true}
	e := updateWith(nil, []tg.ChatClass{out})
	for name, tell := range map[string]func(t *testing.T, c *client){
		"message": func(t *testing.T, c *client) {
			push(t, c, e, &tg.Message{ID: 11, PeerID: &tg.PeerChannel{ChannelID: 6}, Date: 1, Message: "for members"})
		},
		"channel": func(t *testing.T, c *client) {
			if err := c.r.channelChanged(ctx, e, 6); err != nil {
				t.Fatal(err)
			}
		},
	} {
		for _, paused := range []bool{false, true} {
			w := newWorld()
			six, seven := w.add(&tg.Channel{ID: 6, Title: "Six", Megagroup: true}), w.add(&tg.Chat{ID: 7, Title: "Seven"})
			c := w.connect(t)
			c.rules(t, allGroups)
			c.round(t)
			c.wantRead(t, "both", six, seven)
			c.r.SetPaused(paused)
			tell(t, c)
			c.wantRead(t, fmt.Sprintf("%s, paused=%v", name, paused), seven)
		}
	}
}

// Telegram doesn't know a chat, for example because the access hash is an old
// one. As long as it can be past the end of the list, its messages stay.
func TestUnknownChatIsNotGone(t *testing.T) {
	w := newWorld()
	six := w.add(&tg.Channel{ID: 6, Title: "Six", Megagroup: true})
	c := w.connect(t)
	c.rules(t, allGroups)
	c.round(t)
	w.remove(six)
	w.count = 50
	w.refuse[six] = tgerr.New(400, "CHANNEL_INVALID")
	seven := w.add(&tg.Chat{ID: 7, Title: "Seven"})
	for range 3 {
		c.round(t)
		c.wantRead(t, "not in a list that has more", six, seven)
	}
	w.count = 0
	c.now = c.now.Add(checkEvery)
	c.round(t)
	c.wantRead(t, "not in the whole list", seven)
}

// A group moves while the chat list is read.
func TestUpgradeDuringARound(t *testing.T) {
	w := newWorld()
	before := w.add(&tg.Chat{ID: 5, Title: "Team"})
	c := w.connect(t)
	c.rules(t, allGroups)
	c.round(t)
	w.during = func(method string) {
		if method == "messages.getDialogs" {
			w.during = nil
			if err := c.st.MoveGroups(context.Background(), map[int64]int64{before: MarkChannel(50)}); err != nil {
				t.Error(err)
			}
		}
	}
	c.round(t)
	c.wantRead(t, "the list from before", before)
	w.upgradeGroup(false)
	c.round(t)
	c.wantRead(t, "the next one", before, MarkChannel(50))

	// If the user leaves before the new group was ever listed, all of it goes.
	w = newWorld()
	w.add(&tg.Chat{ID: 5, Title: "Team"})
	c = w.connect(t)
	c.rules(t, allGroups)
	c.round(t)
	m, _ := w.upgradeGroup(false)
	push(t, c, tg.Entities{}, m)
	w.remove(MarkChannel(50))
	c.round(t)
	c.wantRead(t, "left at once")
}

// An index of an older version has the direct messages of a channel as a group.
// They may be past the end of the chat list.
func TestOldKindIsCorrected(t *testing.T) {
	w := newWorld()
	id := w.add(&tg.Channel{ID: 31, Title: "News", Megagroup: true, Monoforum: true})
	w.dialogs, w.count = nil, 50
	c := w.connect(t)
	if err := c.st.UpsertChats(context.Background(), []store.Chat{{ID: id, Kind: store.KindGroup, Title: "News"}}); err != nil {
		t.Fatal(err)
	}
	c.rules(t, allGroups)
	c.round(t)
	c.wantRead(t, "after the first round")
	if len(c.asked) != 0 {
		t.Errorf("asked for %v", c.asked)
	}
}

// However many chats Telegram refuses, a round makes few requests, and later
// ones finish the work.
func TestLookupsAreFew(t *testing.T) {
	w := newWorld()
	w.count = 5000
	c := w.connect(t)
	var chats []store.Chat
	var excluded []int64
	for i := range int64(100) {
		chats = append(chats, store.Chat{ID: MarkChannel(100 + i), Kind: store.KindGroup}, store.Chat{ID: MarkChat(100 + i), Kind: store.KindGroup})
		excluded = append(excluded, MarkChat(100+i))
	}
	if err := c.st.UpsertChats(context.Background(), chats); err != nil {
		t.Fatal(err)
	}
	c.rules(t, store.SyncRules{ManualExcludeIDs: excluded})
	for i := range 40 {
		c.round(t)
		if w.calls["messages.getChats"] > lookupRequests || w.calls["channels.getChannels"] > lookupRequests {
			t.Fatalf("round %d: %v", i, w.calls)
		}
	}
	if n := len(c.s.checked); n != 200 {
		t.Errorf("%d of 200 were looked up", n)
	}
}

// A busy channel takes two requests, and what is not stored is counted, too.
func TestHistoryRequestsAreBounded(t *testing.T) {
	p := &tg.PeerChannel{ChannelID: 6}
	for name, c := range map[string]struct {
		limit, want int
		message     func(id int) tg.MessageClass
	}{
		"posts": {maxPosts, 2, func(id int) tg.MessageClass { return &tg.Message{ID: id, PeerID: p, Date: 5, Message: "x"} }},
		"joins": {1000, 10, func(id int) tg.MessageClass {
			return &tg.MessageService{ID: id, PeerID: p, Date: 5, Action: &tg.MessageActionPinMessage{}}
		}},
	} {
		next, calls := 100_000, 0
		net := &recorder{reply: func(in bin.Encoder, out bin.Decoder) error {
			calls++
			res := &tg.MessagesMessages{}
			for range 100 {
				next--
				res.Messages = append(res.Messages, c.message(next))
			}
			return respond(res, out)
		}}
		chat := store.Chat{ID: MarkChannel(6), Kind: store.KindChannel}
		if _, err := NewGateway(tg.NewClient(Chain(net, Guard()))).History(context.Background(), chat, 0, 0, time.Unix(0, 0), c.limit); err != nil || calls != c.want {
			t.Errorf("%s: %d requests, want %d (%v)", name, calls, c.want, err)
		}
	}
}

// A page can have fewer chats than asked for although there are more.
func TestShortPageIsNotTheEnd(t *testing.T) {
	for stuck, want := range map[bool]int{false: 250, true: 80} {
		net := &recorder{reply: func(in bin.Encoder, out bin.Decoder) error {
			first := in.(*tg.MessagesGetDialogsRequest).OffsetID
			if stuck {
				first = 0
			}
			res := &tg.MessagesDialogsSlice{Count: 250}
			for id := first + 1; id <= min(first+80, 250); id++ {
				p := &tg.PeerUser{UserID: int64(id)}
				res.Dialogs = append(res.Dialogs, &tg.Dialog{Peer: p, TopMessage: id})
				res.Users = append(res.Users, &tg.User{ID: int64(id), FirstName: "U"})
				res.Messages = append(res.Messages, &tg.Message{ID: id, PeerID: p, Date: 10_000 - id, Message: "x"})
			}
			return respond(res, out)
		}}
		list, err := NewGateway(tg.NewClient(Chain(net, Guard()))).Dialogs(context.Background(), 300)
		if err != nil {
			t.Fatal(err)
		}
		if list.Complete == stuck || *list.NotListed != 250-want || len(list.Chats) != want {
			t.Errorf("stuck=%v: %d chats, complete=%v, %d not listed", stuck, len(list.Chats), list.Complete, *list.NotListed)
		}
	}
}

// The long list counts as read once it is saved.
func TestLongListIsReadAgainAfterAFailure(t *testing.T) {
	w := newWorld()
	for i := range int64(500) {
		w.add(&tg.Chat{ID: 1000 + i, Title: "Busy"})
	}
	c := w.connect(t)
	ctx, cancel := context.WithCancel(context.Background())
	w.during = func(string) {
		if w.calls["messages.getDialogs"] == 5 {
			cancel() // too late for Telegram, in time for the index
		}
	}
	if _, err := c.s.RefreshDialogs(ctx); err == nil {
		t.Fatal("saved")
	}
	w.during = nil
	c.now = c.now.Add(longListRetry)
	c.round(t)
	if list, _ := c.st.ListChats(context.Background()); len(list) != 500 {
		t.Fatalf("%d chats", len(list))
	}
}

// The user leaves while the chat list is read. The list still has the group.
func TestLateListDoesNotBringAGroupBack(t *testing.T) {
	w := newWorld()
	id := w.add(&tg.Channel{ID: 6, Title: "Six", Megagroup: true})
	c := w.connect(t)
	c.rules(t, allGroups)
	c.round(t)
	e := updateWith(nil, []tg.ChatClass{&tg.Channel{ID: 6, Title: "Six", Megagroup: true, Left: true}})
	w.during = func(method string) {
		if method == "messages.getDialogs" {
			w.during = nil
			if err := c.r.channelChanged(t.Context(), e, 6); err != nil {
				t.Error(err)
			}
			w.remove(id)
		}
	}
	c.round(t)
	push(t, c, tg.Entities{}, &tg.Message{ID: 11, PeerID: &tg.PeerChannel{ChannelID: 6}, Date: 5, Message: "late"})
	c.wantRead(t, "after the late list")
}

func TestLeavingIsSeenInAServiceMessage(t *testing.T) {
	w := newWorld()
	id := w.add(&tg.Chat{ID: 6, Title: "Six"})
	c := w.connect(t)
	c.rules(t, allGroups)
	c.round(t)
	c.wantRead(t, "a member", id)
	c.r.SetPaused(true)
	push(t, c, updateWith(nil, []tg.ChatClass{&tg.Chat{ID: 6, Title: "Six", Left: true}}), &tg.MessageService{ID: 12, PeerID: &tg.PeerChat{ChatID: 6}, Action: &tg.MessageActionChatDeleteUser{UserID: 1}})
	c.wantRead(t, "left")
}

// The first message after an update of GramCrew comes before the first round. It
// says what kind of chat this really is.
func TestOldKindIsCorrectedByAMessage(t *testing.T) {
	c := newWorld().connect(t)
	if err := c.st.UpsertChats(t.Context(), []store.Chat{{ID: MarkChannel(31), Kind: store.KindGroup}}); err != nil {
		t.Fatal(err)
	}
	c.rules(t, allGroups)
	e := updateWith(nil, []tg.ChatClass{&tg.Channel{ID: 31, Title: "News", Megagroup: true, Monoforum: true}})
	push(t, c, e, &tg.Message{ID: 123, PeerID: &tg.PeerChannel{ChannelID: 31}, Date: 5, Message: "private"})
	c.wantRead(t, "direct messages of a channel")
}

// No history is fetched for a chat that could not be looked up yet.
func TestNoHistoryBeforeTheLookup(t *testing.T) {
	w := newWorld()
	w.count = 5000
	id := w.add(&tg.Channel{ID: 500, Title: "News", Megagroup: true, Monoforum: true})
	w.dialogs = nil
	c := w.connect(t)
	chats := []store.Chat{{ID: id, Kind: store.KindGroup}}
	for i := range int64(29) { // more recent, and refused
		chats = append(chats, store.Chat{ID: MarkChannel(1 + i), Kind: store.KindGroup, LastMessageAt: w.now, Title: "Old"})
	}
	chats[0].LastMessageAt = w.now.Add(-time.Minute)
	if err := c.st.UpsertChats(t.Context(), chats); err != nil {
		t.Fatal(err)
	}
	c.rules(t, allGroups)
	for range 20 {
		c.round(t)
		if slices.Contains(c.asked, id) {
			t.Fatal("asked for private conversations")
		}
	}
}

// Two new supergroups have the title of the excluded group. Telegram says which
// one it is, or nothing: then both wait.
func TestExcludedGroupIsFoundByItsOrigin(t *testing.T) {
	for _, silent := range []bool{false, true} {
		w := newWorld()
		old := w.add(&tg.Chat{ID: 5, Title: "Team"})
		c := w.connect(t)
		c.rules(t, store.SyncRules{AutoAllGroups: true, ManualExcludeIDs: []int64{old}})
		c.round(t)
		w.remove(old) // and Telegram knows nothing of it
		target := w.add(&tg.Channel{ID: 50, Title: "Renamed", Megagroup: true})
		other := w.add(&tg.Channel{ID: 60, Title: "Team", Megagroup: true})
		w.origins[50] = 5
		if silent {
			w.refuse[target], w.refuse[other] = tgerr.New(400, "CHANNEL_INVALID"), tgerr.New(400, "CHANNEL_INVALID")
			c.round(t)
			c.wantRead(t, "no answer")
			clear(w.refuse)
		}
		c.round(t)
		c.wantRead(t, "with an answer", other)
		if m, _ := c.st.Moved(t.Context()); m[old] != target {
			t.Errorf("%v", m)
		}
		c.round(t)
		if n := w.calls["channels.getFullChannel"]; n != 0 {
			t.Errorf("asked again: %d", n)
		}
	}
}

// Many new groups at once: few requests a round, and every group in the end.
func TestNewGroupsWithAnExcludedOneGone(t *testing.T) {
	w := newWorld()
	c := w.connect(t)
	c.rules(t, store.SyncRules{AutoAllGroups: true, ManualExcludeIDs: []int64{MarkChat(5)}})
	var ids []int64
	for i := range int64(25) {
		ids = append(ids, w.add(&tg.Channel{ID: 100 + i, Title: "New", Megagroup: true}))
	}
	for range 3 {
		c.round(t)
		if n := w.calls["channels.getFullChannel"]; n > lookupRequests {
			t.Fatalf("%d requests", n)
		}
	}
	c.wantRead(t, "all of them", ids...)
}

// A folder names the old group. The upgrade is known before the new one is in a
// chat list.
func TestFolderKeepsTheHistoryOfAnUpgradedGroup(t *testing.T) {
	for name, f := range map[string]tg.DialogFilterClass{
		"named": &tg.DialogFilterChatlist{ID: 2, IncludePeers: []tg.InputPeerClass{&tg.InputPeerChat{ChatID: 5}}},
		"kind":  &tg.DialogFilter{ID: 2, Groups: true},
	} {
		w := newWorld()
		old := w.add(&tg.Chat{ID: 5, Title: "Team"})
		w.filters = []tg.DialogFilterClass{f}
		c := w.connect(t)
		c.rules(t, store.SyncRules{AutoFolderIDs: []int{2}})
		c.round(t)
		c.wantRead(t, name+", before", old)
		w.during = func(method string) {
			if method == "messages.getDialogs" {
				w.during = nil
				if err := c.st.MoveGroups(t.Context(), map[int64]int64{old: MarkChannel(50)}); err != nil {
					t.Error(err)
				}
			}
		}
		c.round(t)
		c.wantRead(t, name+", late list", old)
		w.upgradeGroup(false)
		c.round(t)
		c.wantRead(t, name+", new group listed", old, MarkChannel(50))
	}
}

// Telegram lists a chat but doesn't describe it. That is no reason to delete it.
func TestDialogWithoutItsChat(t *testing.T) {
	w := newWorld()
	id := w.add(&tg.Channel{ID: 6, Title: "Six", Megagroup: true})
	old := w.add(&tg.Chat{ID: 5, Title: "Team"})
	c := w.connect(t)
	c.rules(t, allGroups)
	c.round(t)
	m, _ := w.upgradeGroup(false)
	push(t, c, tg.Entities{}, m)
	w.chats = nil
	c.round(t)
	c.wantRead(t, "listed without details", id, old)
}

// Hundreds of old exclusions that Telegram doesn't know any more don't keep the
// others from being looked up.
func TestLookupsAreFair(t *testing.T) {
	w := newWorld()
	w.count = 5000
	c := w.connect(t)
	var excluded []int64
	for i := range int64(400) {
		excluded = append(excluded, MarkChat(1+i))
	}
	c.rules(t, store.SyncRules{AutoAllGroups: true, ManualExcludeIDs: excluded})
	var chats []store.Chat
	for i := range int64(31) {
		chats = append(chats, store.Chat{ID: MarkChannel(1 + i), Kind: store.KindGroup})
	}
	if err := c.st.UpsertChats(t.Context(), chats); err != nil {
		t.Fatal(err)
	}
	last := w.add(&tg.Channel{ID: 1, Left: true, Megagroup: true})
	w.dialogs = nil
	for range 15 {
		c.round(t)
	}
	if _, err := c.st.SelectedChat(t.Context(), last); err == nil {
		t.Error("a group that the user left is still connected")
	}
	for range 200 {
		c.round(t)
	}
	if n := len(c.s.checked); n < 400 {
		t.Errorf("%d were looked up", n)
	}
}

// A group past the recent chats was looked up a moment ago. Then it moves, and no
// update says so, for example because the computer slept.
func TestSilentUpgradeOfAnOldGroup(t *testing.T) {
	const minute = time.Minute
	old, now := MarkChat(5), MarkChannel(50)
	oldPeer, newPeer := []tg.InputPeerClass{&tg.InputPeerChat{ChatID: 5}}, []tg.InputPeerClass{&tg.InputPeerChannel{ChannelID: 50}}
	folder := store.SyncRules{AutoFolderIDs: []int{2}}
	for name, c := range map[string]struct {
		rules        store.SyncRules
		before, then *tg.DialogFilter
		read         bool
	}{
		"excluded":                        {store.SyncRules{AutoAllGroups: true, ManualExcludeIDs: []int64{old}}, nil, nil, false},
		"by hand":                         {store.SyncRules{ManualIncludeIDs: []int64{old}}, nil, nil, true},
		"left out of its folder":          {folder, &tg.DialogFilter{ID: 2, Groups: true, ExcludePeers: oldPeer}, nil, false},
		"left out, folder has the new":    {folder, &tg.DialogFilter{ID: 2, Groups: true, ExcludePeers: oldPeer}, &tg.DialogFilter{ID: 2, Groups: true, ExcludePeers: newPeer}, false},
		"named in its folder":             {folder, &tg.DialogFilter{ID: 2, IncludePeers: oldPeer}, nil, true},
		"named in it, folder has the new": {folder, &tg.DialogFilter{ID: 2, IncludePeers: oldPeer}, &tg.DialogFilter{ID: 2, IncludePeers: newPeer}, true},
	} {
		for _, live := range []bool{false, true} { // a message of the new group comes first
			for _, refused := range []bool{false, true} { // Telegram answers later
				t.Run(fmt.Sprintf("%s, live=%v, refused=%v", name, live, refused), func(t *testing.T) {
					w := newWorld()
					w.add(&tg.Chat{ID: 5, Title: "Team"})
					for i := range int64(recentDialogs) {
						w.add(&tg.Channel{ID: 100 + i, Title: "News", Broadcast: true})
					}
					if c.before != nil {
						w.filters = []tg.DialogFilterClass{c.before}
					}
					cl := w.connect(t)
					cl.rules(t, c.rules)
					cl.round(t)
					cl.round(t)
					if cl.s.checked[old].IsZero() {
						t.Fatal("not looked up")
					}
					w.upgradeGroup(false)
					if c.then != nil {
						w.filters = []tg.DialogFilterClass{c.then}
					}
					check := func(when string) {
						t.Helper()
						if got := cl.texts(t); !c.read && len(got) != 0 || slices.Contains(cl.asked, now) != (c.read && when == "after") {
							t.Errorf("%s: readable %v, asked for %v", when, got, cl.asked)
						}
					}
					if live {
						e := updateWith(nil, []tg.ChatClass{&tg.Channel{ID: 50, Title: "Team", Megagroup: true}})
						cl.asked = nil
						push(t, cl, e, &tg.Message{ID: 2, PeerID: &tg.PeerChannel{ChannelID: 50}, Date: 1, Message: "new"})
						check("live")
					}
					if refused {
						w.refuse[now] = tgerr.New(400, "CHANNEL_INVALID")
						cl.r.foldersAt = time.Time{}
						cl.round(t)
						check("no answer")
						clear(w.refuse)
					}
					cl.now = cl.now.Add(-minute)
					cl.r.foldersAt = time.Time{}
					cl.round(t)
					check("after")
					if c.read {
						cl.wantRead(t, "after", old, now)
					}
				})
			}
		}
	}
}

// More new groups than a round can ask about don't keep a chat that has nothing to
// do with them in a folder.
func TestFoldersAreCurrentWhileGroupsAreHeld(t *testing.T) {
	for name, change := range map[string]func(w *world, f *tg.DialogFilter){
		"removed": func(w *world, f *tg.DialogFilter) { f.IncludePeers = nil },
		"read": func(w *world, f *tg.DialogFilter) {
			f.IncludePeers, f.Broadcasts, f.ExcludeRead = nil, true, true
		},
	} {
		for _, groups := range []int64{lookupRequests, lookupRequests + 1} {
			w := newWorld()
			w.add(&tg.Chat{ID: 5, Title: "Old"})
			for i := range int64(recentDialogs) {
				w.add(&tg.Channel{ID: 1000 + i, Title: "News", Broadcast: true})
			}
			id := w.add(&tg.Channel{ID: 6, Title: "In the folder", Broadcast: true})
			f := &tg.DialogFilter{ID: 2, IncludePeers: []tg.InputPeerClass{&tg.InputPeerChannel{ChannelID: 6}}}
			w.filters = []tg.DialogFilterClass{f}
			c := w.connect(t)
			c.rules(t, store.SyncRules{AutoFolderIDs: []int{2}})
			c.round(t)
			c.wantRead(t, name+", before", id)
			change(w, f)
			for i := range groups {
				w.add(&tg.Channel{ID: 100 + i, Title: "New", Megagroup: true})
			}
			bump(w, 6)
			c.r.foldersAt = time.Time{}
			c.round(t)
			c.wantRead(t, fmt.Sprintf("%s, %d new groups", name, groups))
			if slices.Contains(c.asked, id) {
				t.Errorf("%s, %d new groups: asked for its history", name, groups)
			}
		}
	}
}

// The chat list screen loads the folders at any time, and Telegram can say at any
// time which group a new one was. Neither opens a group that the folder leaves
// out, or drops the messages of one that it has.
func TestFoldersBetweenRounds(t *testing.T) {
	ctx := context.Background()
	old, now := MarkChat(5), MarkChannel(50)
	oldPeer, newPeer := []tg.InputPeerClass{&tg.InputPeerChat{ChatID: 5}}, []tg.InputPeerClass{&tg.InputPeerChannel{ChannelID: 50}}
	message := func(id int) (tg.Entities, tg.MessageClass) {
		return updateWith(nil, []tg.ChatClass{&tg.Channel{ID: 50, Title: "Team", Megagroup: true}}),
			&tg.Message{ID: id, PeerID: &tg.PeerChannel{ChannelID: 50}, Date: 1, Message: "new"}
	}
	setup := func(t *testing.T, f *tg.DialogFilter) *client {
		w := newWorld()
		w.add(&tg.Chat{ID: 5, Title: "Team"})
		for i := range int64(recentDialogs) {
			w.add(&tg.Channel{ID: 1000 + i, Title: "News", Broadcast: true})
		}
		w.filters = []tg.DialogFilterClass{f}
		c := w.connect(t)
		c.rules(t, store.SyncRules{AutoFolderIDs: []int{2}})
		c.round(t)
		c.round(t)
		w.upgradeGroup(false)
		return c
	}
	many := func(c *client) { // so that the origin of the group stays open for a round
		for i := range int64(lookupRequests) {
			c.add(&tg.Channel{ID: 200 + i, Title: "Other", Megagroup: true})
		}
		c.r.foldersAt = time.Time{}
	}
	closed := func(t *testing.T, c *client, when string) {
		t.Helper()
		if got := c.texts(t); got[old]+got[now] != 0 || slices.Contains(c.asked, old) || slices.Contains(c.asked, now) {
			t.Errorf("%s: readable %v, asked for %v", when, got, c.asked)
		}
	}
	load := func(t *testing.T, c *client) {
		t.Helper()
		c.r.foldersAt = time.Time{}
		if _, err := c.r.LoadFolders(ctx); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("left out, an update says it moved", func(t *testing.T) {
		c := setup(t, &tg.DialogFilter{ID: 2, Groups: true, ExcludePeers: oldPeer})
		many(c)
		c.round(t)
		push(t, c, tg.Entities{}, &tg.MessageService{ID: 1, PeerID: &tg.PeerChannel{ChannelID: 50}, Action: &tg.MessageActionChannelMigrateFrom{ChatID: 5}})
		e, m := message(2)
		push(t, c, e, m)
		closed(t, c, "before the next round")
		c.round(t)
		closed(t, c, "after it")
	})
	t.Run("left out, a message before the folders are loaded", func(t *testing.T) {
		c := setup(t, &tg.DialogFilter{ID: 2, Groups: true, ExcludePeers: oldPeer})
		many(c)
		c.round(t)
		c.during = func(method string) {
			if method == "messages.getDialogFilters" {
				c.during = nil
				e, m := message(2)
				push(t, c, e, m)
				closed(t, c, "meanwhile")
			}
		}
		c.r.foldersAt = time.Time{}
		c.round(t)
		closed(t, c, "after the round")
	})
	t.Run("left out, folders loaded first", func(t *testing.T) {
		c := setup(t, &tg.DialogFilter{ID: 2, Groups: true, ExcludePeers: oldPeer})
		c.filters = []tg.DialogFilterClass{&tg.DialogFilter{ID: 2, Groups: true, ExcludePeers: newPeer}}
		load(t, c)
		many(c)
		c.round(t)
		closed(t, c, "the origin is open")
		c.round(t)
		closed(t, c, "it is known")
	})
	t.Run("named, folders loaded first", func(t *testing.T) {
		c := setup(t, &tg.DialogFilter{ID: 2, IncludePeers: oldPeer})
		c.filters = []tg.DialogFilterClass{&tg.DialogFilter{ID: 2, IncludePeers: newPeer}}
		e, m := message(2)
		push(t, c, e, m)
		load(t, c)
		c.wantRead(t, "before the round", old)
		c.round(t)
		c.wantRead(t, "after it", old, now)
	})
}
