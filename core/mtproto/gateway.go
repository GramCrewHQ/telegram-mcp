package mtproto

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/tg"

	"github.com/GramCrewHQ/telegram-mcp/core/attach"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// channelOffset marks channel ids the same way Bot API clients do.
const channelOffset = 1_000_000_000_000

// MarkUser, MarkChat and MarkChannel convert raw ids to one signed id space.
func MarkUser(id int64) int64    { return id }
func MarkChat(id int64) int64    { return -id }
func MarkChannel(id int64) int64 { return -(channelOffset + id) }

// InputPeer builds the Telegram peer for a stored chat.
func InputPeer(c store.Chat) (tg.InputPeerClass, error) {
	switch c.Kind {
	case store.KindUser:
		return &tg.InputPeerUser{UserID: c.ID, AccessHash: c.AccessHash}, nil
	case store.KindGroup:
		if c.ID <= -channelOffset {
			return &tg.InputPeerChannel{ChannelID: -c.ID - channelOffset, AccessHash: c.AccessHash}, nil
		}
		return &tg.InputPeerChat{ChatID: -c.ID}, nil
	case store.KindChannel:
		return &tg.InputPeerChannel{ChannelID: -c.ID - channelOffset, AccessHash: c.AccessHash}, nil
	}
	return nil, fmt.Errorf("mtproto: unknown chat kind %q", c.Kind)
}

// Gateway is the only code that talks to Telegram's API. Its *tg.Client must
// be built over the Middlewares chain (production) or a test invoker.
type Gateway struct {
	api *tg.Client
	// fileDC returns the invoker for file downloads on a data center
	// (telegram.Client.FileDC, which wraps the same middlewares). nil: use api.
	fileDC func(ctx context.Context, dc int) (tg.Invoker, error)
	now    func() time.Time

	mu    sync.Mutex
	peers map[int64]peerInfo // from the last Dialogs
	// peersLoaded: Dialogs ran at least once on this connection.
	peersLoaded bool
	selfID      int64
	self        peerInfo
}

// NewGateway wraps an API client.
func NewGateway(api *tg.Client) *Gateway { return &Gateway{api: api, now: time.Now} }

// liveFloodWait is the longest FLOOD_WAIT that SaveDraft and ReadAttachment sit
// out. AI apps give up on a call after a while and try again, which makes a
// longer wait worse.
const liveFloodWait = 15 * time.Second

// SaveDraft puts text into the chat's input box. It never sends. It returns a
// *RetryLaterError if Telegram wants the account to wait.
func (g *Gateway) SaveDraft(ctx context.Context, c store.Chat, text string) error {
	peer, err := InputPeer(c)
	if err != nil {
		return err
	}
	ok, err := g.api.MessagesSaveDraft(WithFastFailFloodWait(ctx, liveFloodWait), &tg.MessagesSaveDraftRequest{Peer: peer, Message: text})
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("mtproto: Telegram did not accept the draft")
	}
	return nil
}

// ReadAttachment fetches the file of one message for an AI (see attach.Read).
// The caller checks that the chat is connected. It returns a *RetryLaterError if
// Telegram wants the account to wait.
func (g *Gateway) ReadAttachment(ctx context.Context, c store.Chat, messageID int, o attach.Options) (attach.Result, error) {
	peer, err := InputPeer(c)
	if err != nil {
		return attach.Result{}, err
	}
	return attach.Read(WithFastFailFloodWait(ctx, liveFloodWait), g.api, g.fileDC, peer, messageID, o)
}

// Dialogs lists up to max dialogs (newest first).
func (g *Gateway) Dialogs(ctx context.Context, max int) ([]store.Chat, error) {
	var (
		out        []store.Chat
		seen       = map[int64]bool{}
		peers      = map[int64]peerInfo{}
		offsetDate int
		offsetID   int
		offsetPeer tg.InputPeerClass = &tg.InputPeerEmpty{}
	)
	for len(out) < max {
		res, err := g.api.MessagesGetDialogs(ctx, &tg.MessagesGetDialogsRequest{
			OffsetDate: offsetDate, OffsetID: offsetID, OffsetPeer: offsetPeer, Limit: 100,
		})
		if err != nil {
			return nil, err
		}
		var (
			dialogs  []tg.DialogClass
			messages []tg.MessageClass
			e        entities
			last     bool
		)
		switch d := res.(type) {
		case *tg.MessagesDialogs:
			dialogs, messages, e, last = d.Dialogs, d.Messages, newEntities(d.Users, d.Chats), true
		case *tg.MessagesDialogsSlice:
			dialogs, messages, e = d.Dialogs, d.Messages, newEntities(d.Users, d.Chats)
			last = len(d.Dialogs) < 100
		default:
			return out, nil
		}
		msgDates := map[int64]map[int]int{}
		for _, m := range messages {
			var pid int64
			var id, date int
			switch mm := m.(type) {
			case *tg.Message:
				pid, id, date = peerID(mm.PeerID), mm.ID, mm.Date
			case *tg.MessageService:
				pid, id, date = peerID(mm.PeerID), mm.ID, mm.Date
			default:
				continue
			}
			if msgDates[pid] == nil {
				msgDates[pid] = map[int]int{}
			}
			msgDates[pid][id] = date
		}
		added := 0
		var lastDialog *tg.Dialog
		for _, dc := range dialogs {
			d, ok := dc.(*tg.Dialog)
			if !ok {
				continue
			}
			lastDialog = d
			c, ok := e.chat(d.Peer)
			if !ok || seen[c.ID] || len(out) >= max {
				continue
			}
			seen[c.ID] = true
			if c.ID == store.TelegramServiceNotificationsUserID {
				added++ // not listed, but the next page may start here
				continue
			}
			if pi, ok := dialogInfo(e, d, g.now()); ok {
				peers[c.ID] = pi
			}
			added++
			c.UnreadCount, c.TopMsgID = d.UnreadCount, d.TopMessage
			if date := msgDates[c.ID][d.TopMessage]; date > 0 {
				c.LastMessageAt = time.Unix(int64(date), 0).UTC()
			}
			out = append(out, c)
		}
		// Next page starts after the last dialog of this one, whatever it was.
		if lastDialog == nil || added == 0 {
			break
		}
		next := msgDates[peerID(lastDialog.Peer)][lastDialog.TopMessage]
		if next == 0 || (next == offsetDate && lastDialog.TopMessage == offsetID) {
			break // no usable offset: stop instead of fetching the same page again
		}
		offsetDate, offsetID = next, lastDialog.TopMessage
		if c, ok := e.chat(lastDialog.Peer); ok {
			if p, err := InputPeer(c); err == nil {
				offsetPeer = p
			}
		}
		if last || len(dialogs) == 0 {
			break
		}
	}
	g.rememberPeers(peers)
	return out, nil
}

// History fetches messages newer than minID and not older than since, up to
// max. It also returns the highest message id seen (for the sync cursor).
func (g *Gateway) History(ctx context.Context, c store.Chat, minID int, since time.Time, max int) ([]store.Message, int, error) {
	peer, err := InputPeer(c)
	if err != nil {
		return nil, 0, err
	}
	var (
		out      []store.Message
		top      int
		offsetID int
	)
	for len(out) < max {
		res, err := g.api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: peer, OffsetID: offsetID, Limit: 100, MinID: minID})
		if err != nil {
			return nil, 0, err
		}
		modified, ok := res.AsModified()
		if !ok {
			return out, top, nil
		}
		msgs := modified.GetMessages()
		e := newEntities(modified.GetUsers(), modified.GetChats())
		reachedOld := false
		for _, mc := range msgs {
			if mc.GetID() > top {
				top = mc.GetID()
			}
			offsetID = mc.GetID()
			m, ok := mc.(*tg.Message)
			if !ok {
				continue
			}
			date := time.Unix(int64(m.Date), 0).UTC()
			if date.Before(since) {
				reachedOld = true
				break
			}
			if sm, ok := e.message(m); ok {
				sm.ChatID = c.ID
				out = append(out, sm)
			}
		}
		if reachedOld || len(msgs) < 100 {
			break
		}
	}
	return out, top, nil
}

// UpdState is the common update sequence state.
type UpdState struct {
	Pts  int `json:"pts"`
	Qts  int `json:"qts"`
	Date int `json:"date"`
	Seq  int `json:"seq"`
}

// State fetches the current update state.
func (g *Gateway) State(ctx context.Context) (UpdState, error) {
	s, err := g.api.UpdatesGetState(ctx)
	if err != nil {
		return UpdState{}, err
	}
	return UpdState{Pts: s.Pts, Qts: s.Qts, Date: s.Date, Seq: s.Seq}, nil
}

// Difference fetches messages missed since st (e.g. after the Mac slept).
// Channel messages are recovered separately by History catch-up.
func (g *Gateway) Difference(ctx context.Context, st UpdState) ([]store.Message, UpdState, error) {
	var out []store.Message
	for i := 0; i < 10; i++ {
		res, err := g.api.UpdatesGetDifference(ctx, &tg.UpdatesGetDifferenceRequest{Pts: st.Pts, Date: st.Date, Qts: st.Qts})
		if err != nil {
			return out, st, err
		}
		collect := func(msgs []tg.MessageClass, users []tg.UserClass, chats []tg.ChatClass) {
			e := newEntities(users, chats)
			for _, mc := range msgs {
				if m, ok := mc.(*tg.Message); ok {
					if sm, ok := e.message(m); ok {
						out = append(out, sm)
					}
				}
			}
		}
		switch d := res.(type) {
		case *tg.UpdatesDifferenceEmpty:
			st.Date, st.Seq = d.Date, d.Seq
			return out, st, nil
		case *tg.UpdatesDifference:
			collect(d.NewMessages, d.Users, d.Chats)
			s := d.State
			return out, UpdState{Pts: s.Pts, Qts: s.Qts, Date: s.Date, Seq: s.Seq}, nil
		case *tg.UpdatesDifferenceSlice:
			collect(d.NewMessages, d.Users, d.Chats)
			s := d.IntermediateState
			st = UpdState{Pts: s.Pts, Qts: s.Qts, Date: s.Date, Seq: s.Seq}
		case *tg.UpdatesDifferenceTooLong:
			st.Pts = d.Pts
			return out, st, nil
		default:
			return out, st, nil
		}
	}
	return out, st, nil
}

// LogOut terminates the Telegram session server-side.
func (g *Gateway) LogOut(ctx context.Context) error {
	_, err := g.api.AuthLogOut(ctx)
	return err
}

type entities struct {
	users    map[int64]*tg.User
	chats    map[int64]*tg.Chat
	channels map[int64]*tg.Channel
}

func newEntities(users []tg.UserClass, chats []tg.ChatClass) entities {
	e := entities{users: map[int64]*tg.User{}, chats: map[int64]*tg.Chat{}, channels: map[int64]*tg.Channel{}}
	for _, u := range users {
		if uu, ok := u.(*tg.User); ok {
			e.users[uu.ID] = uu
		}
	}
	for _, c := range chats {
		switch cc := c.(type) {
		case *tg.Chat:
			e.chats[cc.ID] = cc
		case *tg.Channel:
			e.channels[cc.ID] = cc
		}
	}
	return e
}

// MessageFromUpdate converts a pushed update message (see UpdateDispatcher).
func MessageFromUpdate(t tg.Entities, mc tg.MessageClass) (store.Message, bool) {
	m, ok := mc.(*tg.Message)
	if !ok {
		return store.Message{}, false
	}
	return entities{users: t.Users, chats: t.Chats, channels: t.Channels}.message(m)
}

// ChatFromUpdate returns the chat a pushed message belongs to, if the update
// carried its details.
func ChatFromUpdate(t tg.Entities, mc tg.MessageClass) (store.Chat, bool) {
	m, ok := mc.(*tg.Message)
	if !ok {
		return store.Chat{}, false
	}
	c, ok := entities{users: t.Users, chats: t.Chats, channels: t.Channels}.chat(m.PeerID)
	if ok {
		c.LastMessageAt = time.Unix(int64(m.Date), 0).UTC()
	}
	return c, ok
}

func peerID(p tg.PeerClass) int64 {
	switch pp := p.(type) {
	case *tg.PeerUser:
		return MarkUser(pp.UserID)
	case *tg.PeerChat:
		return MarkChat(pp.ChatID)
	case *tg.PeerChannel:
		return MarkChannel(pp.ChannelID)
	}
	return 0
}

func userName(u *tg.User) string {
	if u.Self {
		return "Saved Messages"
	}
	return accountName(u)
}

// accountName is the person's own name (userName shows "Saved Messages" for
// the chat with oneself, which is not how the signed-in account is called).
func accountName(u *tg.User) string {
	name := strings.TrimSpace(u.FirstName + " " + u.LastName)
	if name == "" {
		name = u.Username
	}
	if name == "" {
		name = "Deleted account"
	}
	return name
}

func (e entities) chat(p tg.PeerClass) (store.Chat, bool) {
	switch pp := p.(type) {
	case *tg.PeerUser:
		u, ok := e.users[pp.UserID]
		if !ok || u.Deleted {
			return store.Chat{}, false
		}
		return store.Chat{ID: MarkUser(u.ID), Kind: store.KindUser, Title: userName(u), Username: u.Username, AccessHash: u.AccessHash}, true
	case *tg.PeerChat:
		c, ok := e.chats[pp.ChatID]
		if !ok || c.Deactivated || c.Left {
			return store.Chat{}, false
		}
		return store.Chat{ID: MarkChat(c.ID), Kind: store.KindGroup, Title: c.Title}, true
	case *tg.PeerChannel:
		c, ok := e.channels[pp.ChannelID]
		if !ok || c.Left {
			return store.Chat{}, false
		}
		kind := store.KindChannel
		if c.Megagroup || c.Gigagroup {
			kind = store.KindGroup
		}
		return store.Chat{ID: MarkChannel(c.ID), Kind: kind, Title: c.Title, Username: c.Username, AccessHash: c.AccessHash}, true
	}
	return store.Chat{}, false
}

func (e entities) senderName(m *tg.Message) (int64, string) {
	if m.Out {
		return 0, "Me"
	}
	from := m.FromID
	if from == nil {
		from = m.PeerID
	}
	switch f := from.(type) {
	case *tg.PeerUser:
		if u, ok := e.users[f.UserID]; ok {
			return u.ID, userName(u)
		}
		return f.UserID, ""
	case *tg.PeerChannel:
		if c, ok := e.channels[f.ChannelID]; ok {
			return MarkChannel(c.ID), c.Title
		}
	case *tg.PeerChat:
		if c, ok := e.chats[f.ChatID]; ok {
			return MarkChat(c.ID), c.Title
		}
	}
	return 0, ""
}

// message converts a message for the index. Every path into it (history, missed
// and live messages) comes through here.
func (e entities) message(m *tg.Message) (store.Message, bool) {
	if attach.FromService(m) {
		return store.Message{}, false
	}
	text := m.Message
	if text == "" {
		if m.Media == nil {
			return store.Message{}, false
		}
		text = store.NoText
	}
	sid, sname := e.senderName(m)
	return store.Message{
		ChatID:     peerID(m.PeerID),
		ID:         m.ID,
		SenderID:   sid,
		SenderName: sname,
		Date:       time.Unix(int64(m.Date), 0).UTC(),
		Text:       text,
		Outgoing:   m.Out,
		Attachment: attach.Describe(m),
	}, true
}
