// Package waiting finds the messages that wait for an answer of the user: in a
// group those that mention or answer them, in a private chat the last one of
// the other person.
//
// It only looks at who wrote what to whom, never at the words, so it can't tell
// a question from a "thank you". What it isn't sure about it calls Maybe.
//
// The caller decides which messages may be read, loads them, and leaves out
// those of Telegram's service account (attach.FromService). Nothing here asks
// Telegram for anything.
package waiting

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/gotd/td/tg"
)

// State is what is known about an answer.
type State string

const (
	// Open: the user neither quoted the message in an answer nor reacted to it,
	// and wrote nothing later that could be meant for it.
	Open State = "open"
	// Maybe: the user wrote later in the same place without quoting anything, or
	// quoted a later message of the same person. Somebody who quotes another
	// message, also one of another chat, means that one.
	Maybe State = "maybe"
	// Wrote: the other person of a private chat wrote last. Often that needs no
	// answer.
	Wrote State = "last"
)

// Why is the reason to think that a message of a group is for the user.
type Why string

const (
	Mention Why = "mention"
	Reply   Why = "reply"
	// Either: Telegram marks both the same way, and the message that it answers
	// isn't among those that were loaded.
	Either Why = "either"
)

// Many is how many different people a message has to mention to count as a call
// to everybody. Telegram has no mark for those.
const Many = 5

// Message is what the decision needs of a message. Of makes one.
type Message struct {
	ID   int
	Date int
	Out  bool // by the user
	// From is who wrote it, unique among people, groups and channels. All
	// anonymous admins of a group are the group. 0: nobody knows.
	From int64
	Bot  bool // by a bot
	// Mentioned is Telegram's mark that the message mentions the user or answers
	// a message of theirs.
	Mentioned bool
	// People is how many different people it mentions, at least.
	People int
	// ReplyTo is the message of the same chat that it answers, or 0.
	ReplyTo int
	// Elsewhere: it answers a message of another chat.
	Elsewhere bool
	// Topic is the topic of a forum, or 0.
	Topic int
	// Album is the same for all pictures that were sent as one, or 0.
	Album int64
	// Reacted: the user reacted to it.
	Reacted bool
	// Text: it has words.
	Text bool
}

// Item is a message that waits. Of an album, ID names the picture that mentions
// the user, or else the one with the caption.
type Item struct {
	ID    int
	State State
	Why   Why // empty in a private chat
}

// Found is what waits in a group.
type Found struct {
	Items []Item // newest first
	// ToMany and Bots are how many more nobody answered that mention Many people
	// or more and don't answer the user, and that a bot wrote: each command would
	// leave one of those.
	ToMany, Bots int
}

// In finds what waits in a group. messages have to be all of the newest ones,
// without a gap, or an answer could be missed. Their order doesn't matter. Those
// from before since only help to understand the others.
func In(messages []Message, since int) Found {
	var f Found
	all := posts(messages)
	byID := make(map[int]*post)
	for i := range all {
		for _, id := range all[i].ids {
			byID[id] = &all[i]
		}
	}
	for _, p := range all {
		to := byID[p.ReplyTo]
		answers := to != nil && to.Out
		if p.Out || p.Date < since || !p.Mentioned && !answers {
			continue
		}
		why := Mention
		if answers {
			why = Reply
		} else if p.Elsewhere || p.ReplyTo != 0 && to == nil {
			why = Either
		}
		state := p.state(all, byID)
		switch {
		case state == "":
		case p.Bot:
			f.Bots++
		case p.People >= Many && why == Mention:
			f.ToMany++
		default:
			f.Items = append(f.Items, Item{p.ID, state, why})
		}
	}
	return f
}

// Last returns the last message of a private chat if the other person wrote it
// and the user didn't react to it. messages have to begin with the newest one,
// in any order.
func Last(messages []Message, since int) (Item, bool) {
	all := posts(messages)
	if len(all) == 0 {
		return Item{}, false
	}
	if p := all[0]; !p.Out && !p.Bot && !p.Reacted && p.Date >= since {
		return Item{ID: p.ID, State: Wrote}, true
	}
	return Item{}, false
}

// post is a message, or an album as one.
type post struct {
	Message
	ids []int // newest first
}

// posts puts the pictures of each album together. The newest post comes first.
func posts(messages []Message) []post {
	sorted := slices.Clone(messages)
	slices.SortFunc(sorted, func(a, b Message) int { return cmp.Compare(b.ID, a.ID) })
	all := make([]post, 0, len(sorted))
	albums := make(map[int64]int)
	for _, m := range sorted {
		at, known := albums[m.Album]
		if m.Album == 0 || !known {
			if m.Album != 0 {
				albums[m.Album] = len(all)
			}
			all = append(all, post{m, []int{m.ID}})
			continue
		}
		p := &all[at]
		p.ids = append(p.ids, m.ID)
		if m.Mentioned && !p.Mentioned || m.Mentioned == p.Mentioned && (m.Text || !p.Text) {
			p.ID, p.Text = m.ID, m.Text
		}
		p.Mentioned, p.Reacted = p.Mentioned || m.Mentioned, p.Reacted || m.Reacted
		p.People, p.ReplyTo, p.Elsewhere = max(p.People, m.People), cmp.Or(p.ReplyTo, m.ReplyTo), p.Elsewhere || m.Elsewhere
	}
	return all
}

// state looks for an answer of the user to p. Empty: there is one.
func (p post) state(all []post, byID map[int]*post) State {
	if p.Reacted {
		return ""
	}
	state := Open
	for _, m := range all {
		if !m.Out || m.ids[0] < p.ids[0] {
			continue
		}
		to := byID[m.ReplyTo]
		switch {
		case to != nil && to.ids[0] == p.ids[0]:
			return ""
		case m.Topic != p.Topic:
		case m.ReplyTo == 0 && !m.Elsewhere:
			state = Maybe
		case to != nil && to.ids[0] > p.ids[0] && !to.Out && to.From == p.From && p.From != 0:
			state = Maybe
		}
	}
	return state
}

// Of takes what is needed out of a message of Telegram. bot says whether a user
// is one.
func Of(m *tg.Message, bot func(user int64) bool) Message {
	from := m.FromID
	if from == nil { // The other person of a private chat, or a group that writes as itself.
		from = m.PeerID
	}
	w := Message{
		ID: m.ID, Date: m.Date, Out: m.Out, From: key(from), Mentioned: m.Mentioned, People: people(m),
		Album: m.GroupedID, Reacted: reacted(m), Text: m.Message != "",
	}
	if u, ok := from.(*tg.PeerUser); ok {
		w.Bot = bot(u.UserID)
	}
	if h, ok := m.ReplyTo.(*tg.MessageReplyHeader); ok {
		w.ReplyTo = h.ReplyToMsgID
		if h.ForumTopic {
			w.Topic = h.ReplyToTopID
			if w.Topic == 0 { // Every message of a topic names it this way, also one that answers nobody.
				w.Topic, w.ReplyTo = h.ReplyToMsgID, 0
			}
		}
		if h.ReplyToPeerID != nil {
			w.ReplyTo, w.Elsewhere = 0, true
		}
	}
	return w
}

func key(p tg.PeerClass) int64 {
	switch p := p.(type) {
	case *tg.PeerUser:
		return p.UserID
	case *tg.PeerChat:
		return -p.ChatID
	case *tg.PeerChannel:
		return -1000000000000 - p.ChannelID
	}
	return 0
}

// people counts whom a message mentions. Only Telegram knows whether somebody who
// is there by name is also one of the usernames, so the larger group counts: it is
// better to list a call to many people than to hide a question to a few.
func people(m *tg.Message) int {
	ids, names := make(map[int64]bool), make(map[string]bool)
	var units []uint16 // Telegram counts in UTF-16.
	for _, e := range m.Entities {
		switch e := e.(type) {
		case *tg.MessageEntityMentionName:
			ids[e.UserID] = true
		case *tg.MessageEntityMention:
			if units == nil {
				units = utf16.Encode([]rune(m.Message))
			}
			if e.Offset >= 0 && e.Length > 0 && e.Offset <= len(units) && e.Length <= len(units)-e.Offset {
				names[strings.ToLower(string(utf16.Decode(units[e.Offset:e.Offset+e.Length])))] = true
			}
		}
	}
	return max(len(ids), len(names))
}

func reacted(m *tg.Message) bool {
	r, _ := m.GetReactions()
	return slices.ContainsFunc(r.Results, func(c tg.ReactionCount) bool { _, ok := c.GetChosenOrder(); return ok }) ||
		slices.ContainsFunc(r.RecentReactions, func(p tg.MessagePeerReaction) bool { return p.My })
}
