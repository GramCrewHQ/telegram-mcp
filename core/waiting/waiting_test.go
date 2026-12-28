package waiting

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/gotd/td/tg"
)

// People of the made-up chats.
const (
	ann = 101
	bob = 102
	bot = 103
)

func from(who int64, id int, more ...func(*Message)) Message {
	m := Message{ID: id, From: who, Date: 1000 + id, Bot: who == bot, Text: true}
	for _, set := range more {
		set(&m)
	}
	return m
}

func me(id int, more ...func(*Message)) Message {
	m := from(0, id, more...)
	m.Out = true
	return m
}

func at(m *Message)       { m.Mentioned, m.People = true, max(m.People, 1) }
func liked(m *Message)    { m.Reacted = true }
func wordless(m *Message) { m.Text = false }
func re(id int) func(*Message) {
	return func(m *Message) { m.ReplyTo = id }
}
func topic(id int) func(*Message) {
	return func(m *Message) { m.Topic = id }
}
func many(n int) func(*Message) {
	return func(m *Message) { m.Mentioned, m.People = true, n }
}
func album(id int64) func(*Message) {
	return func(m *Message) { m.Album = id }
}

// told writes what was found as "id state why", newest first, then the counts.
func told(f Found) string {
	var all []string
	for _, i := range f.Items {
		all = append(all, fmt.Sprintf("%d %s %s", i.ID, i.State, i.Why))
	}
	if f.ToMany > 0 {
		all = append(all, fmt.Sprintf("%d to many", f.ToMany))
	}
	if f.Bots > 0 {
		all = append(all, fmt.Sprintf("%d by bots", f.Bots))
	}
	return strings.Join(all, ", ")
}

func TestIn(t *testing.T) {
	for _, c := range []struct {
		name string
		chat []Message // oldest first
		want string
	}{
		{"nobody saw it yet", []Message{from(ann, 1, at)}, "1 open mention"},
		// Whether it was read is not looked at: that is how one forgets to answer.
		{"read and forgotten", []Message{from(ann, 1, at), from(bob, 2)}, "1 open mention"},
		{"answered with a quote", []Message{from(ann, 1, at), me(2, re(1))}, ""},
		{"answered without a quote", []Message{from(ann, 1, at), me(2)}, "1 maybe mention"},
		{"answered with a reaction", []Message{from(ann, 1, at, liked)}, ""},
		{"only somebody else got an answer", []Message{from(ann, 1, at), from(bob, 2), me(3, re(2))}, "1 open mention"},
		{"the user wrote about something else", []Message{from(ann, 1, at), from(bob, 2), me(3)}, "1 maybe mention"},
		{"the addition to it was answered", []Message{from(ann, 1, at), from(ann, 2), me(3, re(2))}, "1 maybe mention"},
		{"two questions of one person, the second one answered", []Message{from(ann, 1, at), from(ann, 2, at), me(3, re(2))}, "1 maybe mention"},
		{"two people, the second one answered", []Message{from(ann, 1, at), from(bob, 2, at), me(3, re(2))}, "1 open mention"},
		{"the user wrote in another topic", []Message{from(ann, 1, at, topic(5)), me(2, topic(9))}, "1 open mention"},
		// Telegram's own mark is not needed for it.
		{"an answer to the user", []Message{me(1), from(ann, 2, re(1))}, "2 open reply"},
		// It says "thanks". Nobody can tell that without reading it.
		{"thanks to the user", []Message{me(1), from(ann, 2, re(1), at)}, "2 open reply"},
		{"a bot answers a command", []Message{me(1), from(bot, 2, re(1))}, "1 by bots"},
		{"a call to 30 people", []Message{from(ann, 1, many(30))}, "1 to many"},

		{"a call to the least that are many", []Message{from(ann, 1, many(Many)), from(ann, 2, many(Many-1))}, "2 open mention, 1 to many"},
		{"an answer to the user that names many", []Message{me(1), from(ann, 2, re(1), many(6))}, "2 open reply"},
		{"what may be an answer to the user and names many", []Message{from(ann, 2, at, re(1), many(6))}, "2 open either"},
		{"a call to many in an answer to somebody else", []Message{from(bob, 1), from(ann, 2, re(1), many(6))}, "1 to many"},
		{"a call to many that was answered", []Message{from(ann, 1, many(30)), me(2, re(1))}, ""},
		{"a bot that got an answer", []Message{from(bot, 1, at), me(2, re(1))}, ""},
		{"two that wait, the newest first", []Message{from(ann, 1, at), from(bob, 2, at)}, "2 open mention, 1 open mention"},
		{"what the user wrote before is no answer", []Message{me(1), from(ann, 2, at)}, "2 open mention"},
		{"nobody means the user", []Message{me(1), from(ann, 2), from(bob, 3, re(2))}, ""},
		{"a mention in an answer to somebody else", []Message{from(bob, 1), from(ann, 2, at, re(1))}, "2 open mention"},
		{"an answer to a message that is not here", []Message{from(ann, 2, at, re(1))}, "2 open either"},
		{"an answer to a message in another chat", []Message{from(ann, 2, at, func(m *Message) { m.Elsewhere = true })}, "2 open either"},
		{"the user quotes another chat", []Message{from(ann, 1, at), me(2, func(m *Message) { m.Elsewhere = true })}, "1 open mention"},
		{"the user answers an older message of the same person", []Message{from(ann, 1), from(ann, 2, at), me(3, re(1))}, "2 open mention"},
		{"the user answers a message that is not here", []Message{from(ann, 2, at), me(3, re(1))}, "2 open mention"},
		{"the user adds to an own message", []Message{me(1), from(ann, 2, at), me(3, re(1))}, "2 open mention"},
		{"nobody knows who wrote the later message", []Message{from(0, 1, at), from(0, 2), me(3, re(2))}, "1 open mention"},
		{"the user wrote in the same topic", []Message{from(ann, 1, at, topic(5)), me(2, topic(5))}, "1 maybe mention"},
		{"the user wrote outside of all topics", []Message{from(ann, 1, at, topic(5)), me(2)}, "1 open mention"},

		{"an album counts once, by its caption", []Message{from(ann, 1, wordless, album(7)), from(ann, 2, at, album(7)), from(ann, 3, wordless, album(7))}, "2 open mention"},
		{"an album without a caption", []Message{me(1), from(ann, 2, wordless, re(1), album(7)), from(ann, 3, wordless, re(1), album(7))}, "2 open reply"},
		{"an album with two captions, by the one that is for the user", []Message{from(ann, 1, album(7)), from(ann, 2, at, album(7)), from(ann, 3, album(7))}, "2 open mention"},
		{"another picture of the album was answered", []Message{from(ann, 1, at, album(7)), from(ann, 2, wordless, album(7)), me(3, re(2))}, ""},
		{"another picture of the album has a reaction", []Message{from(ann, 1, at, album(7)), from(ann, 2, wordless, liked, album(7))}, ""},
		{"an answer to the user's album", []Message{me(1, album(7)), me(2, album(7), wordless), from(ann, 3, re(2))}, "3 open reply"},
	} {
		// The order must not matter.
		for range 2 {
			if got := told(In(c.chat, 0)); got != c.want {
				t.Errorf("%s: %q, want %q", c.name, got, c.want)
			}
			slices.Reverse(c.chat)
		}
	}
}

// What is older only helps to understand the rest.
func TestInSince(t *testing.T) {
	chat := []Message{me(1), from(ann, 2, at), from(ann, 3, many(30)), from(bot, 4, at), from(ann, 5, re(1))}
	if got := told(In(chat, chat[4].Date)); got != "5 open reply" {
		t.Error(got)
	}
	if got := told(In(nil, 0)); got != "" {
		t.Error(got)
	}
}

func TestLast(t *testing.T) {
	for _, c := range []struct {
		name string
		chat []Message // oldest first
		want int       // 0: nobody waits
	}{
		{"the other person wrote last", []Message{me(1), from(ann, 2), from(ann, 3)}, 3},
		{"the user wrote last", []Message{from(ann, 1), me(2)}, 0},
		{"the user reacted to it", []Message{from(ann, 1), from(ann, 2, liked)}, 0},
		{"the user reacted to one before", []Message{from(ann, 1, liked), from(ann, 2)}, 2},
		{"a bot", []Message{from(bot, 1)}, 0},
		{"an album, by its caption", []Message{from(ann, 1, album(7)), from(ann, 2, wordless, album(7))}, 1},
		{"a reaction to a picture of the album", []Message{from(ann, 1, album(7), liked), from(ann, 2, wordless, album(7))}, 0},
		{"nothing", nil, 0},
	} {
		for range 2 {
			got, ok := Last(c.chat, 0)
			if got.ID != c.want || ok != (c.want != 0) || ok && got.State != Wrote {
				t.Errorf("%s: %+v %v, want %d", c.name, got, ok, c.want)
			}
			slices.Reverse(c.chat)
		}
	}
	if got, ok := Last([]Message{from(ann, 1)}, 1002); ok {
		t.Error("from before:", got)
	}
}

func TestOf(t *testing.T) {
	bots := func(id int64) bool { return id == bot }
	group := &tg.PeerChannel{ChannelID: 4}
	mention := func(text string, names ...string) []tg.MessageEntityClass {
		var all []tg.MessageEntityClass
		for _, n := range names {
			before, _, _ := strings.Cut(text, n)
			all = append(all, &tg.MessageEntityMention{Offset: len(utf16.Encode([]rune(before))), Length: len(utf16.Encode([]rune(n)))})
		}
		return all
	}
	const call = "🎉 @ann @Bob @ann2 @bob"
	for name, c := range map[string]struct {
		in   tg.Message
		want Message
	}{
		"a plain message":    {tg.Message{ID: 1, Date: 5, PeerID: group, FromID: &tg.PeerUser{UserID: ann}, Message: "hi"}, Message{ID: 1, Date: 5, From: ann, Text: true}},
		"of the user":        {tg.Message{ID: 1, Out: true, PeerID: group}, Message{ID: 1, Out: true, From: -1000000000004}},
		"of a bot":           {tg.Message{ID: 1, PeerID: group, FromID: &tg.PeerUser{UserID: bot}, Mentioned: true}, Message{ID: 1, From: bot, Bot: true, Mentioned: true}},
		"in a private chat":  {tg.Message{ID: 1, PeerID: &tg.PeerUser{UserID: ann}}, Message{ID: 1, From: ann}},
		"of a group as such": {tg.Message{ID: 1, PeerID: &tg.PeerChat{ChatID: 3}}, Message{ID: 1, From: -3}},
		"in an album":        {tg.Message{ID: 1, PeerID: group, GroupedID: 9}, Message{ID: 1, From: -1000000000004, Album: 9}},
		// "@Bob" and "@bob" are one person, and Telegram counts in UTF-16.
		"with usernames": {tg.Message{ID: 1, PeerID: group, Message: call, Entities: mention(call, "@ann", "@Bob", "@ann2", "@bob")}, Message{ID: 1, From: -1000000000004, Text: true, People: 3}},
		"with people without a username": {tg.Message{ID: 1, PeerID: group, Message: "Ann Bob", Entities: []tg.MessageEntityClass{
			&tg.MessageEntityMentionName{Length: 3, UserID: ann}, &tg.MessageEntityMentionName{Offset: 4, Length: 3, UserID: bob}, &tg.MessageEntityBold{Length: 3}, &tg.MessageEntityMention{Offset: 5, Length: 90},
		}}, Message{ID: 1, From: -1000000000004, Text: true, People: 2}},
		// Nobody can tell whether Ann is @ann, so she must not make a call to many people out of it.
		"with somebody in both ways": {tg.Message{ID: 1, PeerID: group, Message: "@ann @bob Ann", Entities: append(mention("@ann @bob Ann", "@ann", "@bob"), &tg.MessageEntityMentionName{Offset: 10, Length: 3, UserID: ann})}, Message{ID: 1, From: -1000000000004, Text: true, People: 2}},
	} {
		if got := Of(&c.in, bots); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
	for name, c := range map[string]struct {
		in   tg.MessageReplyHeader
		want Message
	}{
		"an answer":                        {tg.MessageReplyHeader{ReplyToMsgID: 7}, Message{ReplyTo: 7}},
		"in a thread of comments":          {tg.MessageReplyHeader{ReplyToMsgID: 7, ReplyToTopID: 5}, Message{ReplyTo: 7}},
		"in a topic, to nobody":            {tg.MessageReplyHeader{ForumTopic: true, ReplyToMsgID: 5}, Message{Topic: 5}},
		"in a topic, an answer":            {tg.MessageReplyHeader{ForumTopic: true, ReplyToMsgID: 7, ReplyToTopID: 5}, Message{Topic: 5, ReplyTo: 7}},
		"to another chat":                  {tg.MessageReplyHeader{ReplyToMsgID: 7, ReplyToPeerID: group}, Message{Elsewhere: true}},
		"to another chat, in a topic":      {tg.MessageReplyHeader{ForumTopic: true, ReplyToMsgID: 7, ReplyToTopID: 5, ReplyToPeerID: group}, Message{Topic: 5, Elsewhere: true}},
		"to a message that nobody can see": {tg.MessageReplyHeader{}, Message{}},
	} {
		c.want.ID, c.want.From = 1, ann
		m := tg.Message{ID: 1, PeerID: group, FromID: &tg.PeerUser{UserID: ann}}
		m.SetReplyTo(&c.in)
		if got := Of(&m, bots); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
	own, others := tg.ReactionCount{Reaction: &tg.ReactionEmoji{Emoticon: "👍"}, Count: 2}, tg.ReactionCount{Reaction: &tg.ReactionEmoji{Emoticon: "🔥"}, Count: 1}
	own.SetChosenOrder(0) // The first one. Without the flag 0 means that it is not the user's.
	for name, c := range map[string]struct {
		in   tg.MessageReactions
		want bool
	}{
		"of others":            {tg.MessageReactions{Results: []tg.ReactionCount{others}}, false},
		"of the user, too":     {tg.MessageReactions{Results: []tg.ReactionCount{others, own}}, true},
		"of the user, by name": {tg.MessageReactions{Results: []tg.ReactionCount{others}, RecentReactions: []tg.MessagePeerReaction{{My: true}}}, true},
	} {
		m := tg.Message{ID: 1, PeerID: group}
		m.SetReactions(c.in)
		if got := Of(&m, bots); got.Reacted != c.want {
			t.Errorf("a reaction %s: %+v", name, got)
		}
	}
}
