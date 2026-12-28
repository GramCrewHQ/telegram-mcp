package mcp

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/GramCrewHQ/telegram-mcp/core/safety"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
	"github.com/GramCrewHQ/telegram-mcp/core/waiting"
)

// The brief begins with what waits for an answer of the user. core/waiting decides
// what that is.
const (
	waitingText   = 150  // characters of one message; it is mostly in the brief, too
	waitingName   = 80   // and of the name of its file
	waitingTokens = 2000 // of all of it
	waitingInChat = 10   // messages of one chat; more are only counted
	waitingMost   = 60   // of all chats; the tokens are never enough for more
	waitingPartly = 10   // chats that are named because not all of them was checked
)

// waiter is a message that waits, and where.
type waiter struct {
	account Account
	chat    store.Chat
	msg     store.Message
	state   waiting.State
	why     waiting.Why
}

type partly struct {
	account Account
	chat    store.Chat
	checked int
}

// waits is what waits for the user in all accounts. The numbers count what is not
// listed, too.
type waits struct {
	open, last, maybe, toMany, bots int
	list                            []waiter // open, then last, then maybe, the newest of each first
	partly                          []partly
	groups                          bool // any group was looked at
	several                         bool // name the account of each message
	offline                         []Account
	shown                           map[chatKey][]store.Message // what the brief shows of each chat
}

// in returns the messages that wait in a chat of the brief.
func (v waits) in(e excerpt) (msgs []store.Message) {
	for _, w := range v.list {
		if w.account.Info.ID == e.account.Info.ID && w.chat.ID == e.chat.ID {
			msgs = append(msgs, w.msg)
		}
	}
	return msgs
}

// waitingIn finds what waits in the chats of a brief: in groups, and in private
// chats with a person. It reads all that the index has since then, not only what the
// brief shows. Whatever may be missing is said.
func waitingIn(ctx context.Context, list []Account, chats [][]excerpt, since time.Time) (waits, error) {
	v := waits{several: len(list) > 1, shown: map[chatKey][]store.Message{}}
	for i, a := range list {
		if a.Status != "" && a.Status != "ready" && len(chats[i]) > 0 {
			v.offline = append(v.offline, a)
		}
		for _, e := range chats[i] {
			v.shown[chatKey{a.Info.ID, e.chat.ID}] = e.msgs
			if err := v.chat(ctx, a, e.chat, since); err != nil {
				return waits{}, err
			}
		}
	}
	slices.SortStableFunc(v.list, func(a, b waiter) int {
		return cmp.Or(cmp.Compare(place(a.state), place(b.state)), b.msg.Date.Compare(a.msg.Date))
	})
	v.list = v.list[:min(len(v.list), waitingMost)]
	return v, v.load(ctx)
}

// place is where a message stands in the list: those that surely wait come first.
func place(s waiting.State) int {
	return slices.Index([]waiting.State{waiting.Open, waiting.Wrote, waiting.Maybe}, s)
}

// chat adds what waits in one chat, still without its text.
func (v *waits) chat(ctx context.Context, a Account, c store.Chat, since time.Time) error {
	person := c.Kind == store.KindUser && !c.Bot && c.ID != a.Info.ID // Saved Messages has the ID of the user
	if !person && c.Kind != store.KindGroup {
		return nil
	}
	found, err := a.Store.WaitingIn(ctx, c.ID, since)
	if err != nil {
		return err
	}
	inTime := func(m waiting.Message) bool { return int64(m.Date) >= since.Unix() }
	// The latest list of chats can know of messages that are not here yet.
	active := !c.LastMessageAt.Before(since) || slices.ContainsFunc(found.Messages, inTime)
	upToDate := c.Synced && !c.Behind && !c.LiveOnly
	var items []waiting.Item
	switch {
	case c.MovedTo != 0, c.BotUnknown:
		// The user may have answered in the supergroup, where messages have other IDs. Or
		// nobody knows yet whether this is a person.
		upToDate, found.Known = false, 0
	case person:
		if last, ok := waiting.Last(found.Messages, int(since.Unix())); ok {
			items = append(items, last)
			v.last++
		}
		upToDate = upToDate && found.Unknown == 0 // a reaction of the user would be an answer
	default:
		v.groups = true
		upToDate = upToDate && found.Covered && found.Unknown == 0
		in := waiting.In(found.Messages, int(since.Unix()))
		items, v.toMany, v.bots = in.Items, v.toMany+in.ToMany, v.bots+in.Bots
		for _, item := range items {
			if item.State == waiting.Open {
				v.open++
			} else {
				v.maybe++
			}
		}
		slices.SortStableFunc(items, func(a, b waiting.Item) int { return cmp.Compare(place(a.State), place(b.State)) })
	}
	if active && !upToDate {
		v.partly = append(v.partly, partly{a, c, found.Known})
	}
	dates := map[int]int{}
	for _, m := range found.Messages {
		dates[m.ID] = m.Date
	}
	for _, item := range items[:min(len(items), waitingInChat)] {
		v.list = append(v.list, waiter{a, c, store.Message{ChatID: c.ID, ID: item.ID, Date: time.Unix(int64(dates[item.ID]), 0)}, item.State, item.Why})
	}
	return nil
}

// load reads the messages of the list. One that is gone by now is only counted.
func (v *waits) load(ctx context.Context) error {
	ids, stores := map[chatKey][]int{}, map[chatKey]*store.Store{}
	for _, w := range v.list {
		k := chatKey{w.account.Info.ID, w.chat.ID}
		ids[k], stores[k] = append(ids[k], w.msg.ID), w.account.Store
	}
	found := map[chatKey]map[int]store.Message{}
	for k, st := range stores {
		msgs, err := st.Messages(ctx, k.chat, ids[k])
		if err != nil {
			return err
		}
		found[k] = map[int]store.Message{}
		for _, m := range msgs {
			found[k][m.ID] = m
		}
	}
	list := v.list[:0]
	for _, w := range v.list {
		if m, ok := found[chatKey{w.account.Info.ID, w.chat.ID}][w.msg.ID]; ok {
			w.msg = m
			list = append(list, w)
		}
	}
	v.list = list
	return nil
}

var whyWaiting = map[waiting.Why]string{waiting.Mention: " [mentions the user]", waiting.Reply: " [replies to the user]", waiting.Either: " [mentions or replies to the user]"}

// waits writes the section, with as much as there is room for: first fewer chats
// are named, then fewer messages are listed. The numbers stay.
func (w *compact) waits(v waits) {
	write := func(count, named int) *compact {
		s := w.writeWaits(v, count, named, 0)
		if split := safety.Scan(s.String()) & safety.TagEscape; split != 0 {
			s = w.writeWaits(v, count, named, split)
		}
		return s
	}
	fits := func(count, named int) bool { return tokens(write(count, named).String()) <= waitingTokens }
	named := min(waitingPartly, len(v.partly))
	for named > 0 && !fits(min(1, len(v.list)), named) {
		named--
	}
	count := sort.Search(len(v.list), func(i int) bool { return !fits(i+1, named) })
	s := write(count, named)
	w.WriteString(s.String())
	w.hidden = w.hidden || s.hidden
}

func (w *compact) writeWaits(v waits, count, named int, split safety.Categories) *compact {
	s := &compact{filters: w.filters}
	account := func(a Account) string {
		if v.several {
			return fmt.Sprintf(", account_id %d", a.Info.ID)
		}
		return ""
	}
	list := func(state waiting.State, about string, total int) {
		if total == 0 {
			return
		}
		shown := slices.DeleteFunc(slices.Clone(v.list[:count]), func(o waiter) bool { return o.state != state })
		none := ""
		if len(shown) == 0 {
			none = ", not listed here"
		}
		fmt.Fprintf(s, "[%s: %d%s]\n", about, total, none)
		for _, o := range shown {
			e := entryOf(w.filters, o.msg)
			s.hidden = s.hidden || e.hides()
			notes, short := e.notes(false), e.shorten()
			fmt.Fprintf(s, "message %d in chat %d %s%s, %s %s%s", e.ID, o.chat.ID, o.chat.Kind, account(o.account), e.Date.UTC().Format("2006-01-02 15:04"), v.callers(w.filters, o, split)(&e), whyWaiting[o.why])
			if short {
				fmt.Fprintf(s, " [shortened, all of it: before_id %d, limit 1]", e.ID+1)
			}
			s.WriteString(notes + s.title(o.chat.Title))
			e.body(&s.Builder, split)
		}
		if len(shown) > 0 && total > len(shown) {
			fmt.Fprintf(s, "[%d more not listed here]\n", total-len(shown))
		}
	}
	if v.groups && v.open == 0 {
		s.WriteString("[waiting for an answer of the user in groups: none found in what was read]\n")
	}
	list(waiting.Open, "waiting for an answer of the user in groups", v.open)
	list(waiting.Wrote, "private chats where the other person wrote last, which often needs no answer", v.last)
	list(waiting.Maybe, "possibly answered already, because the user wrote something later", v.maybe)
	var counted []string
	if v.toMany > 0 {
		counted = append(counted, fmt.Sprintf("%d that mention %d or more people", v.toMany, waiting.Many))
	}
	if v.bots > 0 {
		counted = append(counted, fmt.Sprintf("%d by bots", v.bots))
	}
	if len(counted) > 0 {
		s.WriteString("[not listed: " + strings.Join(counted, ", ") + "]\n")
	}
	if len(v.partly) > 0 {
		s.WriteString("[some messages in these chats were not checked: chat_id, messages that were: title]\n")
		for _, p := range v.partly[:named] {
			fmt.Fprintf(s, "  %d %d%s%s", p.chat.ID, p.checked, account(p.account), s.title(p.chat.Title))
		}
		if more := len(v.partly) - named; more > 0 {
			fmt.Fprintf(s, "  and %d more\n", more)
		}
	}
	for _, a := range v.offline {
		fmt.Fprintf(s, "[account_id %d is not connected to Telegram right now: whether somebody waits there since it was last connected is unknown]\n", a.Info.ID)
	}
	return s
}

// callers is how to write the sender of o, next to the others who wait in its chat.
func (v waits) callers(f safety.Filters, o waiter, split safety.Categories) func(*entry) string {
	var all []entry
	for _, m := range append(v.in(excerpt{account: o.account, chat: o.chat}), v.shown[chatKey{o.account.Info.ID, o.chat.ID}]...) {
		all = append(all, entryOf(f, m))
	}
	return callers(all, split)
}

// shorten keeps the beginning of a message. Only after the filters, which have to
// see all of it.
func (e *entry) shorten() bool {
	short := false
	if !e.text.Hidden {
		if at := cutAt(e.text.Text, waitingText); at < len(e.text.Text) {
			e.text.Text, short = strings.TrimSpace(e.text.Text[:at]), true
		}
	}
	if !e.file.Hidden && utf8.RuneCountInString(e.file.Text) > waitingName {
		e.file.Text = string([]rune(e.file.Text)[:waitingName-1]) + "…"
	}
	return short
}

var (
	// address is anything that could be one, rather too much than too little: a
	// protocol, a name with a dot, numbers like 10.0.0.1, or somebody's @name.
	address = regexp.MustCompile(`(?i)[a-z]:[^\s:]|[\p{L}\p{M}\p{N}_-]\.(?:\p{L}|\d+\.\d+\.\d)|[a-z\d-][。．｡][a-z]|@\w`)
	// ideographs are written without spaces, so an address can stand right behind one.
	ideographs = []*unicode.RangeTable{unicode.Han, unicode.Hiragana, unicode.Katakana}
)

// endsSentence: a sign of Chinese or Japanese.
func endsSentence(r rune) bool {
	return r >= 0x3001 && r <= 0x303f || r >= 0xff01 && r <= 0xff0f || r >= 0xff1a && r <= 0xff20 || r == 0xff61
}

// cutAt returns where to cut a text of more than most characters: there, or before
// an address or a placeholder of the filters that would be cut. A part of an address
// can lead somewhere else.
func cutAt(text string, most int) int {
	end := 0
	for i := range text {
		if most--; most < 0 {
			end = i
			break
		}
	}
	if end == 0 {
		return len(text)
	}
	flat := strings.ReplaceAll(text, safety.SecretPlaceholder, strings.Repeat("_", len(safety.SecretPlaceholder)))
	if flat != text {
		for i := 0; ; {
			j := strings.Index(text[i:], safety.SecretPlaceholder)
			if j < 0 || i+j >= end {
				break
			}
			if i += j + len(safety.SecretPlaceholder); i > end {
				end = i - len(safety.SecretPlaceholder)
				break
			}
		}
	}
	from := strings.LastIndexFunc(flat[:end], unicode.IsSpace) + 1
	if from > 0 { // behind the last byte of that space
		_, size := utf8.DecodeRuneInString(flat[from-1:])
		from += size - 1
	}
	run := flat[from:]
	if i := strings.IndexFunc(run, unicode.IsSpace); i >= 0 {
		run = run[:i]
	}
	cut := end - from
	if cut >= len(run) {
		return end
	}
	for _, m := range address.FindAllStringIndex(run[:min(len(run), cut+label)], -1) {
		start := addressStart(run, m[0])
		if start >= cut {
			break
		}
		// A name can end at a sign of Chinese or Japanese. Nobody knows where an address
		// with a path ends, so there only white space counts.
		if m[1] < cut {
			rest := run[m[1]:cut]
			if i := strings.IndexFunc(rest, endsSentence); i >= 0 && !strings.ContainsAny(rest[:i], "/?=&#%") {
				continue
			}
		}
		return from + start
	}
	return end
}

// label is how far behind the cut an address can show that it is one: a part of a
// domain has at most 63 characters.
const label = 64

// addressStart goes back from a sign of an address to its beginning.
func addressStart(run string, at int) int {
	first, _ := utf8.DecodeRuneInString(run[at:])
	wide := unicode.In(first, ideographs...)
	end := strings.LastIndexFunc(run[:at], func(r rune) bool {
		if unicode.In(r, ideographs...) {
			return !wide
		}
		return !unicode.In(r, unicode.L, unicode.M, unicode.N) && !strings.ContainsRune("_-.+", r)
	})
	if end < 0 {
		return 0
	}
	_, size := utf8.DecodeRuneInString(run[end:])
	return end + size
}

// tokens is about how many tokens a text has, rather a few more.
func tokens(text string) int {
	n, run := 0.0, 0
	for _, r := range text {
		if run++; r == ' ' || r == '\n' {
			run = 0
		}
		switch {
		case r < 128 && run > 24: // rather a key or an address than a word
			n += 0.6
		case r < 128:
			n += 0.31
		case r < 0x10000:
			n++
		default: // emoji
			n += 3
		}
	}
	return int(n) + 1
}
