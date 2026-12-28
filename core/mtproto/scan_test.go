package mtproto

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

func supergroup(id int64, left bool) *tg.Channel {
	return &tg.Channel{ID: id, Title: "Six", Megagroup: true, Left: left, Photo: &tg.ChatPhotoEmpty{}}
}

// A round may ask ten times for a chat. If deleted messages use that up, the next one
// goes on where it stopped, also if GramCrew starts again meanwhile, and until the end the
// chat is not complete. If the chat was disconnected, it begins with the newest message,
// and nothing is skipped.
func TestDeletedMessagesDoNotStopASync(t *testing.T) {
	for _, newest := range []bool{false, true} {
		for name, again := range map[string]func(t *testing.T, c *client){
			"":           nil,
			"restart":    func(_ *testing.T, c *client) { api := c.s.API; c.s = NewSyncer(api, c.st) },
			"off and on": func(t *testing.T, c *client) { c.rules(t, store.SyncRules{}); c.rules(t, allGroups) },
		} {
			w := newWorld()
			six := w.add(supergroup(6, false))
			c := w.connect(t)
			c.rules(t, allGroups)
			c.round(t)                // has message 10
			if name == "off and on" { // the cursor is 0 before and after that
				again(t, c)
			}
			const top = 2500
			text := func(id int) tg.MessageClass {
				return &tg.Message{ID: id, PeerID: &tg.PeerChannel{ChannelID: 6}, Date: int(w.now.Unix()), Message: "text"}
			}
			all := []tg.MessageClass{&tg.MessageEmpty{ID: top}}
			if newest {
				all[0] = text(top)
			}
			for id := top - 1; id > 11; id-- {
				all = append(all, &tg.MessageEmpty{ID: id})
			}
			all = append(all, text(11), text(10))
			bumpPeer(w, six, top)
			if _, err := c.s.RefreshDialogs(t.Context()); err != nil {
				t.Fatal(err)
			}
			var asked []tg.MessagesGetHistoryRequest
			c.s.API = NewGateway(tg.NewClient(answers(all, 100, &asked)))
			seen, rounds := map[int]bool{}, 3
			if name == "off and on" {
				rounds = 4
			}
			for round := range rounds {
				if round == 1 && again != nil {
					again(t, c)
					if name == "off and on" { // the list knows the chat
						clear(seen)
						if err := c.st.UpsertChats(t.Context(), []store.Chat{{ID: six, Kind: store.KindGroup, TopMsgID: top}}); err != nil {
							t.Fatal(err)
						}
					}
				}
				asked = nil
				c.s.Now = func() time.Time { return w.now }
				if _, err := c.s.SyncSelected(t.Context()); err != nil {
					t.Fatal(err)
				}
				if len(asked) > 10 || round == 1 && name == "off and on" && asked[0].OffsetID != 0 {
					t.Errorf("%q, round %d: %d requests, the first one before %d", name, round, len(asked), asked[0].OffsetID)
				}
				for _, r := range asked {
					if seen[r.OffsetID] {
						t.Errorf("%q: asked for %d again", name, r.OffsetID)
					}
					seen[r.OffsetID] = true
				}
				waits, err := c.st.WaitingIn(t.Context(), six, w.now.Add(-time.Hour))
				if err != nil || waits.Covered != (round == rounds-1) {
					t.Errorf("%q, newest=%t, round %d: complete=%t %v", name, newest, round, waits.Covered, err)
				}
			}
			if cursor, _ := c.st.Cursor(t.Context(), six); cursor != top {
				t.Errorf("%q: cursor %d", name, cursor)
			}
			if msgs, err := c.st.Messages(t.Context(), six, []int{11}); err != nil || len(msgs) != 1 {
				t.Errorf("%q: message 11 is missing: %v", name, err)
			}
			asked = nil
			if _, err := c.s.SyncSelected(t.Context()); err != nil || len(asked) != 0 {
				t.Errorf("%q: %d more requests %v", name, len(asked), err)
			}
		}
	}
}

// Telegram sends the same page whatever it is asked. That ends with an error, not with
// "nothing older", and the other chats are still read.
func TestTheSamePageAgain(t *testing.T) {
	same := func(in bin.Encoder, out bin.Decoder) error {
		return respond(&tg.MessagesChannelMessages{Count: 900, Messages: chatOf(9)[:2]}, out)
	}
	gw := NewGateway(tg.NewClient(&recorder{reply: same}))
	six := store.Chat{ID: MarkChannel(6), Kind: store.KindGroup}
	if page, err := gw.Before(t.Context(), six, 9, 5); !errors.Is(err, errNoProgress) || len(page.Messages) != 0 {
		t.Errorf("%+v %v", page, err)
	}
	if part, err := gw.History(t.Context(), six, 0, 0, time.Time{}, 1000); !errors.Is(err, errNoProgress) {
		t.Errorf("%+v %v", part, err)
	}
	w := newWorld()
	w.add(&tg.Chat{ID: 7, Title: "Seven"})
	w.add(supergroup(6, false))
	c := w.connect(t)
	c.rules(t, allGroups)
	if _, err := c.s.RefreshDialogs(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.s.API = stuck{c.s.API, six.ID}
	if _, err := c.s.SyncSelected(t.Context()); !errors.Is(err, errNoProgress) {
		t.Error(err)
	}
	c.wantRead(t, "the others", MarkChat(7))
}

type stuck struct {
	API
	chat int64
}

func (a stuck) History(ctx context.Context, c store.Chat, minID, before int, since time.Time, max int) (store.Part, error) {
	if c.ID == a.chat {
		return store.Part{}, errNoProgress
	}
	return a.API.History(ctx, c, minID, before, since, max)
}

// Deleted posts don't raise what is read of a channel that a rule connects: 200 posts in all
// rounds together. The same if the posts that are here were deleted meanwhile, and GramCrew
// started again.
func TestDeletedPostsDoNotRaiseTheLimitOfAChannel(t *testing.T) {
	const every = -1 // second one
	for i, deleted := range []int{0, 100, 150, 350, every, 0, 100, 150, 350, every} {
		restart := i >= 5
		w := newWorld()
		id := w.add(&tg.Channel{ID: 6, Title: "News", Broadcast: true})
		c := w.connect(t)
		c.rules(t, store.SyncRules{AutoAllChannels: true})
		top := max(deleted, 400) + 400
		bumpPeer(w, id, top)
		if _, err := c.s.RefreshDialogs(t.Context()); err != nil {
			t.Fatal(err)
		}
		var all []tg.MessageClass
		for i := top; i > 0; i-- {
			if i > top-deleted || deleted == every && i%2 == 0 {
				all = append(all, &tg.MessageEmpty{ID: i})
			} else {
				all = append(all, &tg.Message{ID: i, PeerID: &tg.PeerChannel{ChannelID: 6}, Date: int(w.now.Unix()), Message: "post"})
			}
		}
		var asked []tg.MessagesGetHistoryRequest
		c.s.API = NewGateway(tg.NewClient(answers(all, 100, &asked)))
		for range 6 {
			if restart {
				if scan, err := c.st.Scan(t.Context(), id); err != nil || scan.Before != 0 {
					for i := range all[:top-scan.Before+1] {
						all[i] = &tg.MessageEmpty{ID: all[i].GetID()}
					}
				}
				now, api := c.s.Now, c.s.API
				c.s = NewSyncer(api, c.st)
				c.s.Now = now
			}
			asked = nil
			if _, err := c.s.SyncSelected(t.Context()); err != nil || len(asked) > 2 {
				t.Errorf("%d requests in one round, %v", len(asked), err)
			}
		}
		if in, err := c.st.Stats(t.Context()); err != nil || in.Messages != 200 {
			t.Errorf("%d deleted: %d posts, want 200 (%v)", deleted, in.Messages, err)
		}
		if cursor, _ := c.st.Cursor(t.Context(), id); cursor != top || len(asked) != 0 {
			t.Errorf("%d deleted: cursor %d, still %d requests", deleted, cursor, len(asked))
		}
	}
}

// A channel that the user picked is read further than one of a rule. If it is one of a rule
// before that is done, it doesn't count as complete.
func TestAChannelThatIsNoLongerPicked(t *testing.T) {
	w := newWorld()
	id := w.add(&tg.Channel{ID: 6, Title: "News", Broadcast: true})
	c := w.connect(t)
	c.rules(t, store.SyncRules{ManualIncludeIDs: []int64{id}})
	bumpPeer(w, id, 3000)
	if _, err := c.s.RefreshDialogs(t.Context()); err != nil {
		t.Fatal(err)
	}
	var all []tg.MessageClass
	for i := 3000; i > 0; i-- {
		if i%2 == 0 {
			all = append(all, &tg.MessageEmpty{ID: i})
		} else {
			all = append(all, &tg.Message{ID: i, PeerID: &tg.PeerChannel{ChannelID: 6}, Date: int(w.now.Unix()) + i - 3000, Message: "post"})
		}
	}
	var asked []tg.MessagesGetHistoryRequest
	c.s.API = NewGateway(tg.NewClient(answers(all, 100, &asked)))
	for i, want := range []int{500, 501, 501} {
		if _, err := c.s.SyncSelected(t.Context()); err != nil {
			t.Fatal(err)
		}
		if in, err := c.st.Stats(t.Context()); err != nil || in.Messages != want {
			t.Errorf("round %d: %d posts, want %d (%v)", i, in.Messages, want, err)
		}
		if waits, err := c.st.WaitingIn(t.Context(), id, w.now.Add(-time.Hour)); err != nil || waits.Covered {
			t.Errorf("round %d: called complete (%v)", i, err)
		}
		c.rules(t, store.SyncRules{AutoAllChannels: true})
	}
}

// A chat list that doesn't have the chat, or shows nothing new of it, or a restart: none of
// that makes a chat complete that isn't.
func TestAnUnfinishedChatStaysIncomplete(t *testing.T) {
	for name, between := range map[string]func(w *world, c *client, six int64){
		"not in the list": func(w *world, c *client, six int64) {
			w.dialogs, w.count = nil, 50
			if _, err := c.s.RefreshDialogs(context.Background()); err != nil {
				t.Error(err)
			}
		},
		"nothing new in the list": func(w *world, c *client, six int64) {
			if err := c.st.UpsertChats(context.Background(), []store.Chat{{ID: six, Kind: store.KindGroup, TopMsgID: 10}}); err != nil {
				t.Error(err)
			}
		},
	} {
		for _, restart := range []bool{false, true} {
			w := newWorld()
			six := w.add(supergroup(6, false))
			c := w.connect(t)
			c.rules(t, allGroups)
			c.round(t)
			all := []tg.MessageClass{}
			for id := 1011; id > 11; id-- {
				all = append(all, &tg.MessageEmpty{ID: id})
			}
			all = append(all, &tg.Message{ID: 11, PeerID: &tg.PeerChannel{ChannelID: 6}, Date: int(w.now.Unix()), Message: "text"})
			bumpPeer(w, six, 1011)
			if _, err := c.s.RefreshDialogs(t.Context()); err != nil {
				t.Fatal(err)
			}
			var asked []tg.MessagesGetHistoryRequest
			api := c.s.API
			round := func() bool {
				c.s.API = NewGateway(tg.NewClient(answers(all, 100, &asked)))
				if _, err := c.s.SyncSelected(t.Context()); err != nil {
					t.Fatal(err)
				}
				c.s.API = api
				w, err := c.st.WaitingIn(t.Context(), six, w.now.Add(-time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				return w.Covered
			}
			if round() {
				t.Fatal("the test is wrong")
			}
			between(w, c, six)
			if restart {
				c.s = NewSyncer(api, c.st)
				c.s.Now = func() time.Time { return w.now }
			}
			if waits, err := c.st.WaitingIn(t.Context(), six, w.now.Add(-time.Hour)); err != nil || waits.Covered {
				t.Errorf("%s, restart=%t: called complete (%v)", name, restart, err)
			}
			rounds := 0
			for rounds < 4 && !round() {
				rounds++
			}
			if msgs, err := c.st.Messages(t.Context(), six, []int{11}); err != nil || len(msgs) != 1 || rounds > 1 {
				t.Errorf("%s, restart=%t: complete after %d more rounds, %d of 1 message (%v)", name, restart, rounds, len(msgs), err)
			}
		}
	}
}
