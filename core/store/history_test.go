package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/waiting"
)

const builders = int64(-1000000000002)

func at(sec int) time.Time { return time.Unix(int64(sec), 0).UTC() }

func openedWith(t *testing.T, ids ...int64) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "i.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	var chats []Chat
	for _, id := range ids {
		kind := KindGroup
		if id > 0 {
			kind = KindUser
		}
		chats = append(chats, Chat{ID: id, Kind: kind, Title: fmt.Sprint("chat ", id)})
	}
	if err := s.UpsertChats(t.Context(), chats); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSelected(t.Context(), ids); err != nil {
		t.Fatal(err)
	}
	return s
}

// An index of version 0.5.0 keeps everything, and what it can't know about its
// messages is unknown until they are read again.
func TestIndexFromBeforeTheWaitingMessages(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "i.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetAccount(ctx, 4711); err != nil {
		t.Fatal(err)
	}
	_ = s.UpsertChats(ctx, []Chat{{ID: alice, Kind: KindUser, Title: "Alice", UnreadCount: 3}, {ID: builders, Kind: KindGroup, Title: "Builders"}, {ID: 9, Kind: KindUser, Title: "Out"}})
	rules := SyncRules{AutoAllDMs: true, ManualIncludeIDs: []int64{builders}, ManualExcludeIDs: []int64{9}}
	if _, err := s.SetSyncRules(ctx, rules); err != nil {
		t.Fatal(err)
	}
	old := []Message{
		{ChatID: builders, ID: 7, SenderID: 3, SenderName: "Bob", Date: at(100), Text: "@me the quote?"},
		{ChatID: alice, ID: 5, SenderID: alice, SenderName: "Alice", Date: at(90), Text: "the quote"},
	}
	if n, err := s.InsertMessages(ctx, old); n != 2 || err != nil {
		t.Fatal(n, err)
	}
	const window = 7 * 24 * time.Hour
	_ = s.SetCursor(ctx, builders, 7)
	_ = s.SetMeta(ctx, metaWindow, window.String()+" +attachments")
	before, _ := s.ListChats(ctx)
	_ = s.Close()
	db, _ := sql.Open("sqlite", path)
	for _, q := range []string{`ALTER TABLE messages DROP COLUMN waiting`, `ALTER TABLE cursors DROP COLUMN covered_from`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()

	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if after, err := s.ListChats(ctx); err != nil || !slices.Equal(before, after) {
		t.Errorf("%v\n%+v\n%+v", err, before, after)
	}
	if r, err := s.SyncRules(ctx); err != nil || !r.AutoAllDMs || !slices.Equal(r.ManualIncludeIDs, rules.ManualIncludeIDs) || !slices.Equal(r.ManualExcludeIDs, rules.ManualExcludeIDs) {
		t.Errorf("%v %+v", err, r)
	}
	if wipe, err := s.NeedsWipe(ctx, 4711, false); err != nil || wipe {
		t.Errorf("the index does not belong to its account any more: %t %v", wipe, err)
	}
	if found, err := s.Search(ctx, "quote", 0, 10); err != nil || len(found) != 2 {
		t.Errorf("%v %+v", err, found)
	}
	if w, err := s.WaitingIn(ctx, builders, at(50)); err != nil || w.Unknown != 1 || w.Known != 0 || w.Covered {
		t.Errorf("%v %+v", err, w)
	}
	if msgs, all, err := s.Before(ctx, builders, 8, 10); err != nil || len(msgs) != 0 || all {
		t.Errorf("nobody knows what is missing: %v %v %t", err, msgs, all)
	}

	// The next round reads the chat again, once.
	if err := s.UseWindow(ctx, window); err != nil {
		t.Fatal(err)
	}
	if c, _ := s.Cursor(ctx, builders); c != 0 {
		t.Fatalf("cursor %d: not read again", c)
	}
	again := old[0]
	again.Waiting = &waiting.Message{Mentioned: true, People: 1}
	if n, err := s.SaveHistory(ctx, 0, builders, 0, Part{Messages: []Message{again}, Top: 7, Covered: at(40)}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if err := s.UseWindow(ctx, window); err != nil {
		t.Fatal(err)
	}
	if c, _ := s.Cursor(ctx, builders); c != 7 {
		t.Errorf("cursor %d: read again every time", c)
	}
	w, err := s.WaitingIn(ctx, builders, at(50))
	if err != nil || w.Known != 1 || w.Unknown != 0 || !w.Covered || !w.Messages[0].Mentioned || w.Messages[0].From != 3 {
		t.Errorf("%v %+v", err, w)
	}
}

func TestWhatIsKnownAboutAMessage(t *testing.T) {
	ctx := t.Context()
	s := openedWith(t, builders)
	want := waiting.Message{ID: 12, Date: 200, From: 3, Bot: true, Mentioned: true, People: 6, ReplyTo: 2, Elsewhere: true, Topic: 4, Album: 99, Reacted: true, Text: true}
	put := func(id, sec int, w *waiting.Message) int {
		n, err := s.InsertMessages(ctx, []Message{{ChatID: builders, ID: id, SenderID: 3, Date: at(sec), Text: "x", Waiting: w}})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	put(12, 200, &want)
	put(2, 20, &waiting.Message{})
	put(1, 10, &waiting.Message{})
	w, err := s.WaitingIn(ctx, builders, at(100))
	if err != nil || len(w.Messages) != 2 || w.Messages[0] != want || w.Messages[1].ID != 2 || w.Known != 1 {
		t.Fatalf("not the message and the older one that it answers: %v %+v", err, w)
	}
	// The user takes a reaction back. A version that knows nothing about it changes nothing.
	want.Reacted = false
	if put(12, 200, &want) != 1 || put(12, 200, &want) != 0 || put(12, 200, nil) != 0 {
		t.Error("written, or not written")
	}
	if w, _ := s.WaitingIn(ctx, builders, at(100)); w.Messages[0] != want {
		t.Errorf("%+v", w.Messages[0])
	}
	_ = s.SetSelected(ctx, nil)
	if w, err := s.WaitingIn(ctx, builders, at(0)); err != nil || len(w.Messages) != 0 {
		t.Errorf("a chat that is not connected: %v %+v", err, w)
	}
	if msgs, err := s.Messages(ctx, builders, []int{12}); err != nil || len(msgs) != 0 {
		t.Errorf("a chat that is not connected: %v %+v", err, msgs)
	}
}

func TestBeforeReturnsOnlyWhatIsSurelyComplete(t *testing.T) {
	ctx := t.Context()
	s := openedWith(t, builders)
	round := func(from, top int, covered time.Time, ids ...int) {
		t.Helper()
		var msgs []Message
		for _, id := range ids {
			msgs = append(msgs, Message{ChatID: builders, ID: id, Date: at(id * 10), Text: "x"})
		}
		if n, err := s.SaveHistory(ctx, 0, builders, from, Part{Messages: msgs, Top: top, Covered: covered}); err != nil || n != len(ids) {
			t.Fatal(n, err)
		}
	}
	check := func(before, limit int, all bool, want ...int) {
		t.Helper()
		msgs, end, err := s.Before(ctx, builders, before, limit)
		got := []int{}
		for _, m := range msgs {
			got = append(got, m.ID)
		}
		if err != nil || end != all || !slices.Equal(got, append([]int{}, want...)) {
			t.Errorf("before %d, limit %d: %v %t %v, want %v %t", before, limit, got, end, err, want, all)
		}
	}
	check(10, 5, false)
	round(0, 6, at(35), 6, 5, 4)
	check(7, 2, false, 6, 5)
	check(7, 5, false, 6, 5, 4)
	check(4, 5, false)
	// A live message: between it and the last round there may be more.
	_, _ = s.InsertMessages(ctx, []Message{{ChatID: builders, ID: 9, Date: at(90), Text: "live"}, {ChatID: builders, ID: 2, Date: at(20), Text: "from before the gap"}})
	check(9, 5, false)
	check(8, 5, false)
	check(7, 5, false, 6, 5, 4)
	round(6, 8, time.Time{}, 8, 7) // no new gap, so the old one stays
	check(9, 9, false, 8, 7, 6, 5, 4)
	round(8, 20, at(175), 20, 19, 18) // too many for one round
	check(21, 9, false, 20, 19, 18)
	if w, err := s.WaitingIn(ctx, builders, at(170)); err != nil || w.Covered {
		t.Error("a gap in the time asked for", err)
	}
	if w, err := s.WaitingIn(ctx, builders, at(175)); err != nil || !w.Covered {
		t.Error("no gap in the time asked for", err)
	}

	_ = s.ResetCursors(ctx)
	check(21, 9, false)
	resets, _ := s.Resets(ctx)
	if _, err := s.SaveHistory(ctx, resets, builders, 0, Part{Top: 20}); err != nil {
		t.Fatal(err)
	}
	check(5, 9, true, 4, 2)
	check(5, 2, false, 4, 2) // a full page doesn't say that it is the last
	if _, _, err := s.Before(ctx, TelegramServiceNotificationsUserID, 5, 9); err == nil {
		t.Error("the chat with the login codes")
	}
}

// The group that a supergroup was is readable if the supergroup is, and a choice
// of the user about it counts for both.
func TestAddOrigin(t *testing.T) {
	ctx := t.Context()
	const old = int64(-77)
	for name, c := range map[string]struct {
		rules SyncRules
		open  bool
	}{
		"by hand":  {SyncRules{ManualIncludeIDs: []int64{builders}}, true},
		"by rule":  {SyncRules{AutoAllGroups: true}, true},
		"excluded": {SyncRules{AutoAllGroups: true, ManualExcludeIDs: []int64{old}}, false},
	} {
		s := openedWith(t, builders)
		if _, err := s.SetSyncRules(ctx, c.rules); err != nil {
			t.Fatal(err)
		}
		chat, err := s.SelectedChat(ctx, builders)
		if err != nil {
			t.Fatal(name, err)
		}
		if err := s.AddOrigin(ctx, old, chat); err != nil {
			t.Fatal(name, err)
		}
		// Again: the exclusion holds for both by now.
		if err := s.AddOrigin(ctx, old, chat); c.open != (err == nil) || err != nil && !errors.Is(err, ErrNotFound) {
			t.Fatal(name, err)
		}
		if id, err := s.Origin(ctx, builders); err != nil || id != old {
			t.Errorf("%s: %d %v", name, id, err)
		}
		for _, id := range []int64{old, builders} {
			if _, err := s.SelectedChat(ctx, id); (err == nil) != c.open {
				t.Errorf("%s: %d: %v", name, id, err)
			}
		}
		if list, _ := s.ListChats(ctx); len(list) != 1 {
			t.Errorf("%s: the user sees both: %+v", name, list)
		}
	}
	s := openedWith(t, builders)
	if id, err := s.Origin(ctx, builders); err != nil || id != 0 {
		t.Error(id, err)
	}
}

// The user left while Telegram answered: the old group must not come back.
func TestAddOriginOfAChatThatIsGone(t *testing.T) {
	ctx := t.Context()
	for name, leave := range map[string]func(*Store) error{
		"left":         func(s *Store) error { return s.RemoveChats(ctx, []int64{builders}) },
		"disconnected": func(s *Store) error { _, err := s.SetSyncRules(ctx, SyncRules{}); return err },
	} {
		s := openedWith(t, builders)
		if _, err := s.SetSyncRules(ctx, SyncRules{AutoAllGroups: true}); err != nil {
			t.Fatal(err)
		}
		chat, err := s.SelectedChat(ctx, builders)
		if err != nil {
			t.Fatal(err)
		}
		if err := leave(s); err != nil {
			t.Fatal(err)
		}
		if err := s.AddOrigin(ctx, -77, chat); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v", name, err)
		}
		if c, err := s.SelectedChat(ctx, -77); err == nil {
			t.Errorf("%s: readable: %+v", name, c)
		}
	}
}

// Between the last request and a live message there may be more, unless the IDs of
// a supergroup show that there is nothing.
func TestAGapBeforeALiveMessage(t *testing.T) {
	ctx := t.Context()
	for name, c := range map[string]struct {
		chat    int64
		live    []int
		covered bool
	}{
		"none": {builders, nil, true}, "the next ones": {builders, []int{102, 103}, true}, "a gap": {builders, []int{102, 105}, false}, "a group": {-55, []int{102}, false},
	} {
		s := openedWith(t, c.chat)
		if _, err := s.SaveHistory(ctx, 0, c.chat, 0, Part{Messages: []Message{{ChatID: c.chat, ID: 101, Date: at(101), Text: "x"}}, Top: 101}); err != nil {
			t.Fatal(err)
		}
		for _, id := range c.live {
			if _, err := s.InsertMessages(ctx, []Message{{ChatID: c.chat, ID: id, Date: at(id), Text: "live"}}); err != nil {
				t.Fatal(err)
			}
		}
		if w, err := s.WaitingIn(ctx, c.chat, at(50)); err != nil || w.Covered != c.covered {
			t.Errorf("%s: %t %v", name, w.Covered, err)
		}
	}
}

// Messages and what is known to be complete are read at one moment, also while a
// sync round closes the gap before a live message.
func TestWaitingInDuringASyncRound(t *testing.T) {
	ctx := t.Context()
	s := openedWith(t, builders)
	msg := func(id int) []Message { return []Message{{ChatID: builders, ID: id, Date: at(id), Text: "x"}} }
	if _, err := s.SaveHistory(ctx, 0, builders, 0, Part{Messages: msg(1), Top: 1}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		for id := 2; id < 400; id += 2 {
			if _, err := s.InsertMessages(ctx, msg(id+1)); err != nil {
				done <- err
				return
			}
			if _, err := s.SaveHistory(ctx, 0, builders, id-1, Part{Messages: msg(id), Top: id + 1}); err != nil {
				done <- err
				return
			}
			for range id / 2 % 4 { // or both sides take turns in the same way each time
				if _, err := s.Resets(ctx); err != nil {
					done <- err
					return
				}
			}
		}
		done <- nil
	}()
	for {
		w, err := s.WaitingIn(ctx, builders, at(1))
		if err != nil {
			t.Fatal(err)
		}
		last := 0
		for _, m := range w.Messages {
			last = max(last, m.ID)
		}
		if w.Covered && last != len(w.Messages) {
			t.Fatalf("complete, but only %d of %d messages", len(w.Messages), last)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			return
		default:
		}
	}
}

// Part of an answer is kept, but the cursor doesn't move, and nobody says that nothing is
// missing. The same goes for a message that only the chat list has shown so far.
func TestPartOfAnAnswer(t *testing.T) {
	ctx := t.Context()
	s := openedWith(t, builders)
	if _, err := s.SaveHistory(ctx, 0, builders, 0, Part{Messages: []Message{{ChatID: builders, ID: 1, Date: at(5), Text: "x"}}, Top: 1}); err != nil {
		t.Fatal(err)
	}
	covered := func() bool {
		w, err := s.WaitingIn(ctx, builders, at(1))
		if err != nil {
			t.Fatal(err)
		}
		return w.Covered
	}
	behind := func() bool {
		c, err := s.SelectedChat(ctx, builders)
		if err != nil {
			t.Fatal(err)
		}
		return c.Behind
	}
	if !covered() || behind() {
		t.Fatal("the test is wrong")
	}
	if err := s.UpsertChats(ctx, []Chat{{ID: builders, Kind: KindGroup, TopMsgID: 90}}); err != nil {
		t.Fatal(err)
	}
	if covered() {
		t.Error("says that it has message 90")
	}
	if err := s.UpsertChats(ctx, nil); err != nil || !covered() { // the next list doesn't have the chat
		t.Fatal(err)
	}
	msg := func(id int) []Message { return []Message{{ChatID: builders, ID: id, Date: at(id), Text: "new"}} }
	steps := []struct {
		part   Part
		cursor int
		want   Scan
	}{
		{Part{Top: 90, Next: 60}, 1, Scan{90, 60, 0}}, // only deleted ones
		{Part{Messages: msg(55), Top: 59, Next: 50}, 1, Scan{90, 50, 1}},
		{Part{Messages: msg(45), Top: 49, Next: 40}, 1, Scan{90, 40, 2}},
		{Part{Messages: msg(35), Top: 39}, 90, Scan{}},
	}
	for i, step := range steps {
		var err error
		if step.part.Scan, err = s.Scan(ctx, builders); err != nil {
			t.Fatal(err)
		}
		if _, err := s.SaveHistory(ctx, 0, builders, 1, step.part); err != nil {
			t.Fatal(err)
		}
		cursor, _ := s.Cursor(ctx, builders)
		scan, err := s.Scan(ctx, builders)
		if done := i == len(steps)-1; err != nil || cursor != step.cursor || scan != step.want || covered() != done || behind() == done {
			t.Errorf("step %d: cursor %d, %+v, covered %t, behind %t (%v)", i, cursor, scan, covered(), behind(), err)
		}
	}
}

func (s *Store) inOldVersion(statements ...string) error {
	for _, q := range statements {
		if _, err := s.db.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// How far a chat was read goes with the cursor. An answer that went on from there is not
// saved afterwards: the messages before it are not here any more.
func TestAScanGoesWithTheCursor(t *testing.T) {
	ctx := t.Context()
	for name, forget := range map[string]func(s *Store) error{
		"switched off and on": func(s *Store) error {
			return errors.Join(s.SetSelected(ctx, []int64{alice}), s.SetSelected(ctx, []int64{alice, builders}))
		},
		"left and joined": func(s *Store) error {
			return errors.Join(s.RemoveChats(ctx, []int64{builders}), s.UpsertChats(ctx, []Chat{{ID: builders, Kind: KindGroup}}))
		},
		// Desktop 0.6.0 knows nothing of scans. These are its statements (23bbc9b).
		"switched off and on by an older version": func(s *Store) error {
			return s.inOldVersion(
				`UPDATE chats SET sync_source = 'none', selected = 0 WHERE id = `+fmt.Sprint(builders),
				`DELETE FROM messages WHERE chat_id NOT IN (SELECT id FROM chats WHERE selected = 1)`,
				`DELETE FROM cursors WHERE chat_id NOT IN (SELECT id FROM chats WHERE selected = 1)`,
				`UPDATE chats SET sync_source = 'manual', selected = 1 WHERE id = `+fmt.Sprint(builders))
		},
		"left and joined with an older version": func(s *Store) error {
			return s.inOldVersion(
				`DELETE FROM messages WHERE chat_id = `+fmt.Sprint(builders),
				`DELETE FROM cursors WHERE chat_id = `+fmt.Sprint(builders),
				`DELETE FROM chats WHERE id = `+fmt.Sprint(builders),
				`INSERT INTO chats(id, kind, title, selected, sync_source) VALUES (`+fmt.Sprint(builders)+`, 'group', '', 1, 'manual')`)
		},
		"cursors reset":  func(s *Store) error { return s.ResetCursors(ctx) },
		"another window": func(s *Store) error { return s.UseWindow(ctx, 99*time.Hour) },
		"index cleared":  func(s *Store) error { return s.ClearIndex(ctx) },
	} {
		s := openedWith(t, builders, alice)
		if _, err := s.SaveHistory(ctx, 0, builders, 0, Part{Top: 90, Next: 60}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.SaveHistory(ctx, 0, alice, 0, Part{Top: 9, Next: 6}); err != nil {
			t.Fatal(err)
		}
		before, err := s.Scan(ctx, builders)
		if err != nil || before != (Scan{90, 60, 0}) {
			t.Fatal(before, err)
		}
		if err := forget(s); err != nil {
			t.Fatal(name, err)
		}
		if scan, err := s.Scan(ctx, builders); err != nil || scan != (Scan{}) {
			t.Errorf("%s: goes on with %+v (%v)", name, scan, err)
		}
		other, err := s.Scan(ctx, alice)
		if one := strings.HasPrefix(name, "switched off") || strings.HasPrefix(name, "left"); err != nil || (other != Scan{}) != one {
			t.Errorf("%s: the other chat goes on with %+v (%v)", name, other, err)
		}
		resets, err := s.Resets(ctx)
		if err != nil {
			t.Fatal(err)
		}
		late := Part{Messages: []Message{{ChatID: builders, ID: 50, Date: at(50), Text: "late"}}, Top: 59, Scan: before}
		if n, err := s.SaveHistory(ctx, resets, builders, 0, late); err != nil || n != 0 {
			t.Errorf("%s: %d late messages (%v)", name, n, err)
		}
		if cursor, err := s.Cursor(ctx, builders); err != nil || cursor != 0 {
			t.Errorf("%s: cursor %d (%v)", name, cursor, err)
		}
	}
}
