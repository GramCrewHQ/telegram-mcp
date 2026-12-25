package mtproto

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

func TestGuardBlocksServiceNotifications(t *testing.T) {
	net := &recorder{}
	api := tg.NewClient(Chain(net, Guard()))
	gw := NewGateway(api)
	ctx := context.Background()
	c := store.Chat{ID: 777000, Kind: store.KindUser, AccessHash: 7}
	direct := &tg.InputPeerUser{UserID: 777000}
	calls := map[string]func() error{
		"draft": func() error { return gw.SaveDraft(ctx, c, "hi") },
		"history": func() error {
			_, _, err := gw.History(ctx, c, 0, time.Unix(0, 0), 10)
			return err
		},
		"search": func() error {
			_, err := api.MessagesSearch(ctx, &tg.MessagesSearchRequest{Peer: direct, Filter: &tg.InputMessagesFilterEmpty{}})
			return err
		},
		"peer from a message": func() error {
			_, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: &tg.InputPeerUserFromMessage{Peer: &tg.InputPeerSelf{}, UserID: 777000}})
			return err
		},
		"list of peers": func() error {
			_, err := api.MessagesGetPeerDialogs(ctx, []tg.InputDialogPeerClass{&tg.InputDialogPeer{Peer: direct}})
			return err
		},
		"all chats": func() error {
			_, err := api.MessagesSearchGlobal(ctx, &tg.MessagesSearchGlobalRequest{Q: "Login code", Filter: &tg.InputMessagesFilterEmpty{}, OffsetPeer: &tg.InputPeerEmpty{}})
			return err
		},
		"bare message id": func() error {
			_, err := api.MessagesGetMessages(ctx, []tg.InputMessageClass{&tg.InputMessageID{ID: 1}})
			return err
		},
	}
	for name, f := range calls {
		if err := f(); err == nil || !strings.Contains(err.Error(), "service notifications") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if net.count() != 0 {
		t.Errorf("%d request(s) reached Telegram", net.count())
	}
	// A group that only shares the digits, and the next page of the chat list
	// after the service chat, are fine.
	if err := check(&tg.MessagesGetHistoryRequest{Peer: &tg.InputPeerChat{ChatID: 777000}}); err != nil {
		t.Error(err)
	}
	if err := check(&tg.MessagesGetDialogsRequest{OffsetPeer: direct}); err != nil {
		t.Error(err)
	}
}

func TestDialogsLeaveOutServiceNotifications(t *testing.T) {
	var pages int
	net := &recorder{reply: func(in bin.Encoder, out bin.Decoder) error {
		pages++
		if pages > 1 {
			// The page after a service chat must start at that chat.
			p, _ := in.(*tg.MessagesGetDialogsRequest).OffsetPeer.(*tg.InputPeerUser)
			if p == nil || p.UserID != 777000 {
				t.Errorf("second page starts at %v", p)
			}
			return respond(&tg.MessagesDialogs{
				Dialogs: []tg.DialogClass{&tg.Dialog{Peer: &tg.PeerUser{UserID: 500}, TopMessage: 1}},
				Users:   []tg.UserClass{&tg.User{ID: 500, FirstName: "Bob"}},
			}, out)
		}
		res := &tg.MessagesDialogsSlice{Count: 101}
		for i := int64(1); i <= 100; i++ {
			id := i
			if i == 100 {
				id = 777000
			}
			res.Dialogs = append(res.Dialogs, &tg.Dialog{Peer: &tg.PeerUser{UserID: id}, TopMessage: int(i)})
			res.Users = append(res.Users, &tg.User{ID: id, FirstName: "U", AccessHash: 1})
			res.Messages = append(res.Messages, &tg.Message{ID: int(i), PeerID: &tg.PeerUser{UserID: id}, Date: int(1000 - i), Message: "x"})
		}
		return respond(res, out)
	}}
	gw := NewGateway(tg.NewClient(Chain(net, Guard())))
	list, err := gw.Dialogs(context.Background(), 300)
	if err != nil {
		t.Fatal(err)
	}
	chats := list.Chats
	if len(chats) != 100 || pages != 2 {
		t.Errorf("%d chats from %d pages", len(chats), pages)
	}
	for _, c := range chats {
		if c.ID == 777000 {
			t.Error("the chat list holds the service chat")
		}
	}
	folders := gw.FolderMembers(&tg.MessagesDialogFilters{Filters: []tg.DialogFilterClass{
		&tg.DialogFilter{ID: 2, NonContacts: true, IncludePeers: []tg.InputPeerClass{&tg.InputPeerUser{UserID: 777000}}},
	}}, nil)
	if len(folders) != 1 || len(folders[0].ChatIDs) != 100 {
		t.Fatalf("folders = %+v", folders)
	}
	for _, id := range folders[0].ChatIDs {
		if id == 777000 {
			t.Error("the folder holds the service chat")
		}
	}
}

// Login codes are dropped before the index sees them, also as a copy the user
// forwarded to a connected chat.
func TestServiceNotificationsAreNotConverted(t *testing.T) {
	service, alice := &tg.PeerUser{UserID: 777000}, &tg.PeerUser{UserID: 1}
	fwd := func(h tg.MessageFwdHeader) *tg.Message {
		m := &tg.Message{ID: 2, PeerID: alice, Message: "Login code: 12345"}
		m.SetFwdFrom(h)
		return m
	}
	for name, m := range map[string]*tg.Message{
		"chat":            {ID: 1, PeerID: service, Message: "Login code: 12345"},
		"sender":          {ID: 1, PeerID: &tg.PeerChat{ChatID: 5}, FromID: service, Message: "Login code: 12345"},
		"forward":         fwd(tg.MessageFwdHeader{FromID: service}),
		"saved forward":   fwd(tg.MessageFwdHeader{SavedFromPeer: service}),
		"saved from user": fwd(tg.MessageFwdHeader{SavedFromID: service}),
		"saved chat":      {ID: 1, PeerID: alice, SavedPeerID: service, Message: "Login code: 12345"},
	} {
		if got, ok := MessageFromUpdate(tg.Entities{}, m); ok {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if _, ok := MessageFromUpdate(tg.Entities{}, fwd(tg.MessageFwdHeader{FromID: &tg.PeerUser{UserID: 9}})); !ok {
		t.Error("other forwards must be kept")
	}
}
