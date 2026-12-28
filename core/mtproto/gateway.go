package mtproto

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/GramCrewHQ/telegram-mcp/core/attach"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
	"github.com/GramCrewHQ/telegram-mcp/core/waiting"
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
	case store.KindChannel, store.KindOther:
		if c.ID <= -channelOffset {
			return &tg.InputPeerChannel{ChannelID: -c.ID - channelOffset, AccessHash: c.AccessHash}, nil
		}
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
	peers map[int64]peerInfo // from every Dialogs so far
	// peersLoaded: Dialogs ran at least once on this connection.
	peersLoaded bool
	selfID      int64
	self        peerInfo
}

// NewGateway wraps an API client.
func NewGateway(api *tg.Client) *Gateway { return &Gateway{api: api, now: time.Now} }

// liveFloodWait is the longest FLOOD_WAIT that SaveDraft, ReadAttachment and
// Before sit out. AI apps give up on a call after a while and try again, which makes a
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

// Dialogs lists up to limit dialogs (newest first, archived ones too), and which
// groups moved to a new id or are gone.
func (g *Gateway) Dialogs(ctx context.Context, limit int) (store.ChatList, error) {
	var (
		out        = store.ChatList{Moved: map[int64]int64{}}
		seen       = map[int64]bool{} // every dialog, listed or not
		peers      = map[int64]peerInfo{}
		total      int
		cut        bool // something was left out
		offsetDate int
		offsetID   int
		offsetPeer tg.InputPeerClass = &tg.InputPeerEmpty{}
	)
	// Deleted accounts and the like take places on a page. The limit on pages
	// is for an account with hundreds of them.
	for page := 0; len(out.Chats) < limit && page < 2*(limit/100+1); page++ {
		res, err := g.api.MessagesGetDialogs(ctx, &tg.MessagesGetDialogsRequest{
			OffsetDate: offsetDate, OffsetID: offsetID, OffsetPeer: offsetPeer, Limit: 100,
		})
		if err != nil {
			return store.ChatList{}, err
		}
		var (
			dialogs  []tg.DialogClass
			messages []tg.MessageClass
			chats    []tg.ChatClass
			e        entities
			last     bool
		)
		switch d := res.(type) {
		case *tg.MessagesDialogs:
			dialogs, messages, chats, e, last = d.Dialogs, d.Messages, d.Chats, newEntities(d.Users, d.Chats), true
		case *tg.MessagesDialogsSlice:
			dialogs, messages, chats, e = d.Dialogs, d.Messages, d.Chats, newEntities(d.Users, d.Chats)
			total = d.Count // a page can be short without being the last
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
		states(chats, &out)
		described := map[int64]bool{}
		for _, c := range chats {
			id, _, _ := stateOf(c)
			described[id] = true
		}
		progress := false
		for _, dc := range dialogs {
			d, ok := dc.(*tg.Dialog)
			if !ok { // it stands for chats that may not be here
				cut = true
				continue
			}
			id := peerID(d.Peer)
			if seen[id] {
				continue
			}
			if len(out.Chats) >= limit {
				cut = true
				break
			}
			seen[id], progress = true, true
			c, ok := e.chat(d.Peer)
			if !ok && id < 0 && !described[id] {
				cut = true // it is there, but Telegram doesn't say what it is
			}
			if !ok || id == store.TelegramServiceNotificationsUserID {
				continue
			}
			if pi, ok := dialogInfo(e, d, g.now()); ok {
				pi.recent = len(out.Chats) < recentDialogs
				peers[c.ID] = pi
			}
			c.UnreadCount, c.TopMsgID = d.UnreadCount, d.TopMessage
			if date := msgDates[c.ID][d.TopMessage]; date > 0 {
				c.LastMessageAt = time.Unix(int64(date), 0).UTC()
			}
			out.Chats = append(out.Chats, c)
		}
		if last || len(seen) >= total {
			out.Complete = !cut
			break
		}
		if len(dialogs) == 0 {
			break // Telegram counts more than it lists
		}
		// The next page starts after the last dialog of this one, whatever it
		// was, that has a date to start from.
		moved := false
		for _, dc := range slices.Backward(dialogs) {
			d, ok := dc.(*tg.Dialog)
			if !ok {
				continue
			}
			date := msgDates[peerID(d.Peer)][d.TopMessage]
			if date == 0 {
				continue
			}
			moved = date != offsetDate || d.TopMessage != offsetID
			offsetDate, offsetID = date, d.TopMessage
			if c, ok := e.chat(d.Peer); ok {
				if p, err := InputPeer(c); err == nil {
					offsetPeer = p
				}
			}
			break
		}
		if !progress || !moved {
			break // the same page again
		}
	}
	if out.Complete {
		out.NotListed = new(int)
	} else if total > 0 {
		more := max(total-len(seen), 0)
		out.NotListed = &more
	}
	g.rememberPeers(peers)
	g.forgetPeers(out.Gone)
	return out, nil
}

// states adds to l which of the chats moved or are gone.
func states(chats []tg.ChatClass, l *store.ChatList) {
	for _, c := range chats {
		id, to, gone := stateOf(c)
		switch {
		case to != 0 && l.Moved != nil:
			l.Moved[id] = to
		case gone:
			l.Gone = append(l.Gone, id)
		}
	}
}

// stateOf says whether a group became the supergroup to, or whether the account
// is no longer in the chat.
func stateOf(c tg.ChatClass) (id, to int64, gone bool) {
	switch c := c.(type) {
	case *tg.Chat:
		if ch, ok := c.MigratedTo.(*tg.InputChannel); ok {
			return MarkChat(c.ID), MarkChannel(ch.ChannelID), false
		}
		return MarkChat(c.ID), 0, c.Left || c.Deactivated
	case *tg.ChatForbidden:
		return MarkChat(c.ID), 0, true
	case *tg.Channel:
		return MarkChannel(c.ID), 0, left(c)
	case *tg.ChannelForbidden:
		return MarkChannel(c.ID), 0, true
	}
	return 0, 0, false
}

// left reports whether the account is not in a channel or supergroup. Nobody
// joins the direct messages of a channel, and a reduced (min) entry can't tell.
func left(c *tg.Channel) bool { return c.Left && !c.Min && !c.Monoforum }

// lookupLimit is how many chats of a kind Lookup asks for in one request.
const lookupLimit = 100

// lookupRequests is how many requests one Lookup makes at most for groups, and as
// many for channels and supergroups. It takes more than one of each only if
// Telegram refuses some of the chats. Origins makes as many at most.
const lookupRequests = 10

// Found is what Lookup found out about groups and channels.
type Found struct {
	Moved map[int64]int64  // see store.ChatList, like Gone and Kinds
	Kinds map[int64]string // of those the account is in
	Gone  []int64
	// Unsure: Telegram doesn't know them, or not with the access hash that is
	// saved here. That alone doesn't mean that the account is not in them.
	Unsure []int64
	// Unasked are those left when lookupRequests were used up.
	Unasked []int64
}

// Lookup asks for the state of groups and channels that a chat list left out.
func (g *Gateway) Lookup(ctx context.Context, chats []store.Chat) (Found, error) {
	out := Found{Moved: map[int64]int64{}, Kinds: map[int64]string{}}
	var groups, channels []store.Chat
	for _, c := range chats {
		if store.IsBasicGroup(c.ID) {
			groups = append(groups, c)
		} else if c.ID < 0 {
			channels = append(channels, c)
		}
	}
	for _, ask := range []struct {
		chats []store.Chat
		get   func(chats []store.Chat) (tg.MessagesChatsClass, error)
	}{
		{groups, func(chats []store.Chat) (tg.MessagesChatsClass, error) {
			ids := make([]int64, len(chats))
			for i, c := range chats {
				ids[i] = -c.ID
			}
			return g.api.MessagesGetChats(ctx, ids)
		}},
		{channels, func(chats []store.Chat) (tg.MessagesChatsClass, error) {
			ids := make([]tg.InputChannelClass, len(chats))
			for i, c := range chats {
				ids[i] = &tg.InputChannel{ChannelID: -c.ID - channelOffset, AccessHash: c.AccessHash}
			}
			return g.api.ChannelsGetChannels(ctx, ids)
		}},
	} {
		budget := lookupRequests
		for batch := range slices.Chunk(ask.chats, lookupLimit) {
			if err := lookup(batch, ask.get, &budget, &out); err != nil {
				return Found{}, err
			}
		}
	}
	g.forgetPeers(out.Gone)
	return out, nil
}

// Origins asks which groups supergroups were before. It returns those that were
// one, old id to new id, and the supergroups that it got no answer for.
func (g *Gateway) Origins(ctx context.Context, chats []store.Chat) (moved map[int64]int64, open []int64, err error) {
	moved = map[int64]int64{}
	for i, c := range chats {
		if i >= lookupRequests {
			open = append(open, c.ID)
			continue
		}
		res, err := g.api.ChannelsGetFullChannel(ctx, &tg.InputChannel{ChannelID: -c.ID - channelOffset, AccessHash: c.AccessHash})
		if notInChat(err) {
			open = append(open, c.ID)
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		full, ok := res.FullChat.(*tg.ChannelFull)
		if !ok {
			open = append(open, c.ID)
			continue
		}
		if from, ok := full.GetMigratedFromChatID(); ok && from != 0 {
			moved[MarkChat(from)] = c.ID
		}
	}
	return moved, open, nil
}

// lookup asks for chats, and finds those that make Telegram refuse the request.
func lookup(chats []store.Chat, get func([]store.Chat) (tg.MessagesChatsClass, error), budget *int, out *Found) error {
	if *budget == 0 {
		for _, c := range chats {
			out.Unasked = append(out.Unasked, c.ID)
		}
		return nil
	}
	*budget--
	res, err := get(chats)
	switch {
	case err == nil:
		answered := map[int64]bool{}
		for _, c := range res.GetChats() {
			id, to, gone := stateOf(c)
			answered[id] = true
			ch, _ := c.(*tg.Channel)
			switch {
			case to != 0:
				out.Moved[id] = to
			case gone:
				out.Gone = append(out.Gone, id)
			case ch != nil && !ch.Min:
				out.Kinds[id] = channelKind(ch)
			}
		}
		for _, c := range chats {
			if !answered[c.ID] {
				out.Unsure = append(out.Unsure, c.ID)
			}
		}
		return nil
	case !notInChat(err):
		return err
	case len(chats) == 1:
		if tgerr.Is(err, "CHANNEL_PRIVATE") {
			out.Gone = append(out.Gone, chats[0].ID)
		} else {
			out.Unsure = append(out.Unsure, chats[0].ID)
		}
		return nil
	}
	half := len(chats) / 2
	if err := lookup(chats[:half], get, budget, out); err != nil {
		return err
	}
	return lookup(chats[half:], get, budget, out)
}

// ErrNotInChat means that the account is not in the group or channel.
var ErrNotInChat = store.ErrNotInChat

// notInChat reports whether Telegram refused a request because of its chat.
func notInChat(err error) bool {
	return errors.Is(err, ErrNotInChat) || tgerr.Is(err, "CHANNEL_PRIVATE", "CHANNEL_INVALID", "CHAT_ID_INVALID", "PEER_ID_INVALID")
}

// errNoProgress means that Telegram sent messages that it was not asked for. Going on
// from them would never end.
var errNoProgress = errors.New("mtproto: Telegram sent the same messages again")

// History fetches messages newer than minID, older than the message before (0: from
// the newest one on) and not older than since, up to max, with a request per 100 of
// them.
func (g *Gateway) History(ctx context.Context, c store.Chat, minID, before int, since time.Time, max int) (out store.Part, err error) {
	peer, err := InputPeer(c)
	if err != nil {
		return store.Part{}, err
	}
	since = time.Unix(since.Unix(), 0) // messages have no fractions, and covered can't say them
	offsetID := before
	// Joins, pins and the like take places in an answer but are not stored.
	for page := 0; len(out.Messages) < max; page++ {
		if page*100 >= max {
			out.Next = offsetID
			return out, nil
		}
		res, err := g.api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: peer, OffsetID: offsetID, Limit: 100, MinID: minID})
		if err != nil {
			return store.Part{}, err
		}
		modified, ok := res.AsModified()
		if !ok {
			return store.Part{}, errors.New("mtproto: Telegram returned no messages")
		}
		if err := stillIn(modified, c.ID); err != nil {
			return store.Part{}, err
		}
		msgs := modified.GetMessages()
		e := newEntities(modified.GetUsers(), modified.GetChats())
		for _, mc := range msgs {
			if len(out.Messages) == max { // a page has 100, however few are missing
				return out, nil
			}
			if offsetID != 0 && mc.GetID() >= offsetID {
				return store.Part{}, errNoProgress
			}
			offsetID = mc.GetID()
			if offsetID > out.Top {
				out.Top = offsetID
			}
			full, ok := mc.AsNotEmpty()
			if !ok {
				continue
			}
			date := time.Unix(int64(full.GetDate()), 0).UTC()
			if date.Before(since) {
				out.Covered = since
				return out, nil
			}
			// The one before it can be of the same second.
			out.Covered = date.Add(time.Second)
			m, ok := mc.(*tg.Message)
			if !ok {
				continue
			}
			if sm, ok := e.message(m); ok {
				sm.ChatID = c.ID
				out.Messages = append(out.Messages, sm)
			}
		}
		// Telegram can send fewer than asked for although there are more. Then only
		// its count tells where the chat begins, and with minID only an empty page or
		// the ID after it that nothing is left.
		if len(msgs) == 0 || minID == 0 && lastPage(res, page == 0, 100) || minID > 0 && offsetID == minID+1 {
			out.Covered = time.Time{}
			return out, nil
		}
	}
	return out, nil
}

// stillIn returns ErrNotInChat if an answer shows that the account is not in the
// chat. The history of a public group can still be read after leaving it.
func stillIn(res tg.ModifiedMessagesMessages, chatID int64) error {
	for _, ch := range res.GetChats() {
		if id, _, gone := stateOf(ch); gone && id == chatID {
			return ErrNotInChat
		}
	}
	return nil
}

// lastPage reports whether a chat has no older messages than those of an answer to
// a request for limit of them. Telegram can send fewer although there are more, so
// only an exact count tells, or an empty page. newest: it began with the newest.
func lastPage(res tg.MessagesMessagesClass, newest bool, limit int) bool {
	end := func(n, count int, inexact bool, position int, known bool) bool {
		return n == 0 || !inexact && count > 0 && (known || newest) && position+n >= count
	}
	switch m := res.(type) {
	case *tg.MessagesMessagesSlice:
		position, ok := m.GetOffsetIDOffset()
		return end(len(m.Messages), m.Count, m.Inexact, position, ok)
	case *tg.MessagesChannelMessages:
		position, ok := m.GetOffsetIDOffset()
		return end(len(m.Messages), m.Count, m.Inexact, position, ok)
	case *tg.MessagesMessages: // Says that it is everything.
		return len(m.Messages) < limit
	}
	return false
}

// Newest stands for the ID behind the newest message of any chat.
const Newest = 1<<31 - 1

// Before fetches the messages of a chat before one of them, for an AI that asks
// for older ones than the index has. It makes one request, stores nothing and marks
// nothing as read. The caller checks that the chat is connected. It returns a
// *RetryLaterError if Telegram wants the account to wait.
func (g *Gateway) Before(ctx context.Context, c store.Chat, before, limit int) (store.Page, error) {
	peer, err := InputPeer(c)
	if err != nil {
		return store.Page{}, err
	}
	if before == Newest {
		before = 0
	}
	res, err := g.api.MessagesGetHistory(WithFastFailFloodWait(ctx, liveFloodWait), &tg.MessagesGetHistoryRequest{Peer: peer, OffsetID: before, Limit: limit})
	if tgerr.Is(err, "CHANNEL_PRIVATE") { // the others of notInChat can also be an old access hash
		return store.Page{}, ErrNotInChat
	}
	if err != nil {
		return store.Page{}, err
	}
	modified, ok := res.AsModified()
	if !ok {
		return store.Page{}, errors.New("mtproto: Telegram returned no messages")
	}
	if err := stillIn(modified, c.ID); err != nil {
		return store.Page{}, err
	}
	page, e := store.Page{Messages: []store.Message{}}, newEntities(modified.GetUsers(), modified.GetChats())
	for _, mc := range modified.GetMessages() {
		if before != 0 && mc.GetID() >= before {
			return store.Page{}, errNoProgress
		}
		page.Next = mc.GetID()
		switch m := mc.(type) {
		case *tg.Message:
			if sm, ok := e.message(m); ok && sm.ChatID == c.ID {
				page.Messages = append(page.Messages, sm)
			}
		case *tg.MessageService: // the first one of a supergroup that was a group
			if a, ok := m.Action.(*tg.MessageActionChannelMigrateFrom); ok {
				page.Group = MarkChat(a.ChatID)
			}
		}
	}
	if page.Next <= 1 || lastPage(res, before == 0, limit) {
		page.Next = 0
	}
	return page, nil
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
// carried its details. A reduced (min) entry doesn't say whether the account is
// in the group, so the next chat list has to.
func ChatFromUpdate(t tg.Entities, mc tg.MessageClass) (store.Chat, bool) {
	m, ok := mc.(*tg.Message)
	if !ok {
		return store.Chat{}, false
	}
	if p, ok := m.PeerID.(*tg.PeerChannel); ok && t.Channels[p.ChannelID] != nil && t.Channels[p.ChannelID].Min {
		return store.Chat{}, false
	}
	c, ok := entities{users: t.Users, chats: t.Chats, channels: t.Channels}.chat(m.PeerID)
	if ok {
		c.LastMessageAt = time.Unix(int64(m.Date), 0).UTC()
	}
	return c, ok
}

// goneByUpdate reports whether an update shows that the account is not in the
// group or channel p.
func goneByUpdate(t tg.Entities, p tg.PeerClass) bool {
	switch p := p.(type) {
	case *tg.PeerChat:
		if c := t.Chats[p.ChatID]; c != nil {
			_, _, gone := stateOf(c)
			return gone
		}
	case *tg.PeerChannel:
		c := t.Channels[p.ChannelID]
		return c != nil && left(c)
	}
	return false
}

// MovedByUpdate returns the groups that a pushed message shows to have become
// supergroups, old id to new id.
func MovedByUpdate(t tg.Entities, mc tg.MessageClass) map[int64]int64 {
	l := store.ChatList{Moved: map[int64]int64{}}
	for _, c := range t.Chats {
		states([]tg.ChatClass{c}, &l)
	}
	if m, ok := mc.(*tg.MessageService); ok {
		switch a := m.Action.(type) {
		case *tg.MessageActionChatMigrateTo: // the last message of the old group
			if p, ok := m.PeerID.(*tg.PeerChat); ok {
				l.Moved[MarkChat(p.ChatID)] = MarkChannel(a.ChannelID)
			}
		case *tg.MessageActionChannelMigrateFrom: // the first one of the new group
			if p, ok := m.PeerID.(*tg.PeerChannel); ok {
				l.Moved[MarkChat(a.ChatID)] = MarkChannel(p.ChannelID)
			}
		}
	}
	return l.Moved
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

// channelKind sorts what Telegram calls a channel. The direct messages of a
// channel (monoforum) are called a supergroup there, but are private: one person
// writes to the channel, and its admins see everybody who does. So they are no
// group here, and neither is anything that says of itself neither.
func channelKind(c *tg.Channel) string {
	switch {
	case c.Monoforum:
		return store.KindOther
	case c.Megagroup || c.Gigagroup:
		return store.KindGroup
	case c.Broadcast:
		return store.KindChannel
	}
	return store.KindOther
}

func (e entities) chat(p tg.PeerClass) (store.Chat, bool) {
	switch pp := p.(type) {
	case *tg.PeerUser:
		u, ok := e.users[pp.UserID]
		if !ok || u.Deleted {
			return store.Chat{}, false
		}
		return store.Chat{ID: MarkUser(u.ID), Kind: store.KindUser, Bot: u.Bot, Title: userName(u), Username: u.Username, AccessHash: u.AccessHash}, true
	case *tg.PeerChat:
		c, ok := e.chats[pp.ChatID]
		if !ok || c.Deactivated || c.Left {
			return store.Chat{}, false
		}
		return store.Chat{ID: MarkChat(c.ID), Kind: store.KindGroup, Title: c.Title}, true
	case *tg.PeerChannel:
		c, ok := e.channels[pp.ChannelID]
		if !ok || c.Left && !c.Monoforum {
			return store.Chat{}, false
		}
		return store.Chat{ID: MarkChannel(c.ID), Kind: channelKind(c), Title: c.Title, Username: c.Username, AccessHash: c.AccessHash}, true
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
	about := waiting.Of(m, func(id int64) bool { return e.users[id] != nil && e.users[id].Bot })
	return store.Message{
		ChatID:     peerID(m.PeerID),
		ID:         m.ID,
		SenderID:   sid,
		SenderName: sname,
		Date:       time.Unix(int64(m.Date), 0).UTC(),
		Text:       text,
		Outgoing:   m.Out,
		Attachment: attach.Describe(m),
		Waiting:    &about,
	}, true
}
