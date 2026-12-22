package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func seed(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	err := s.UpsertChats(ctx, []Chat{
		{ID: 1, Kind: KindUser, Title: "Alice"},
		{ID: -2, Kind: KindGroup, Title: "Team"},
		{ID: -1000000000003, Kind: KindChannel, Title: "News"},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDefaultAllowlistIsEmpty(t *testing.T) {
	s := openTest(t)
	seed(t, s)
	ctx := context.Background()
	got, err := s.SelectedChats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("want empty non-nil slice, got %#v", got)
	}
	n, err := s.InsertMessages(ctx, []Message{{ChatID: 1, ID: 1, Date: t0, Text: "quote please"}})
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("messages of unselected chats must be dropped, inserted %d", n)
	}
	if err := s.SetCursor(ctx, 1, 10); err != nil {
		t.Fatal(err)
	}
	if c, _ := s.Cursor(ctx, 1); c != 0 {
		t.Fatalf("cursor for unselected chat must not be stored, got %d", c)
	}
}

func TestSearchOnlyAllowlistedClampedAndSafe(t *testing.T) {
	s := openTest(t)
	seed(t, s)
	ctx := context.Background()
	if err := s.SetSelected(ctx, []int64{1, -2}); err != nil {
		t.Fatal(err)
	}
	var msgs []Message
	for i := 1; i <= 80; i++ {
		msgs = append(msgs, Message{ChatID: 1, ID: i, Date: t0.Add(time.Duration(i) * time.Minute), Text: "need a quote for shipping"})
	}
	msgs = append(msgs, Message{ChatID: -2, ID: 1, Date: t0, Text: "Quote approved", SenderName: "Bob"})
	if _, err := s.InsertMessages(ctx, msgs); err != nil {
		t.Fatal(err)
	}
	// Deselect -2 -> purged; channel never selected.
	_, _ = s.InsertMessages(ctx, []Message{{ChatID: -1000000000003, ID: 1, Date: t0, Text: "quote from channel"}})

	got, err := s.Search(ctx, "quote", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != MaxLimit {
		t.Fatalf("limit must clamp to %d, got %d", MaxLimit, len(got))
	}
	for _, m := range got {
		if m.ChatID == -1000000000003 {
			t.Fatal("result from non-allowlisted chat")
		}
	}
	if got[0].ID != 80 || got[0].ChatTitle != "Alice" {
		t.Fatalf("newest first with chat title, got %+v", got[0])
	}

	// FTS syntax in user input must not error or widen the query.
	for _, q := range []string{`quote OR *`, `"quote`, `NEAR(quote ship)`, `text:quote`, `quote) OR (1`, `%`, `_`} {
		if _, err := s.Search(ctx, q, 0, 10); err != nil {
			t.Fatalf("query %q errored: %v", q, err)
		}
	}
	if got, _ := s.Search(ctx, `%`, 0, 10); len(got) != 0 {
		t.Fatalf("LIKE wildcard must be escaped, got %d", len(got))
	}

	if err := s.SetSelected(ctx, []int64{1}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.Search(ctx, "approved", 0, 10)
	if len(got) != 0 {
		t.Fatalf("deselected chat must be purged, got %d", len(got))
	}
	if st, _ := s.Stats(ctx); st.Messages != 80 || st.SelectedChats != 1 {
		t.Fatalf("stats %+v", st)
	}
}

func TestSearchCJKAndShortTokens(t *testing.T) {
	s := openTest(t)
	seed(t, s)
	ctx := context.Background()
	_ = s.SetSelected(ctx, []int64{-2})
	_, _ = s.InsertMessages(ctx, []Message{
		{ChatID: -2, ID: 1, Date: t0, Text: "明天给客户的报价单"},
		{ChatID: -2, ID: 2, Date: t0, Text: "午饭吃什么"},
	})
	for _, q := range []string{"报价", "报价单", "客户 报价"} {
		got, err := s.Search(ctx, q, 0, 10)
		if err != nil || len(got) != 1 || got[0].ID != 1 {
			t.Fatalf("query %q: %v %+v", q, err, got)
		}
	}
	if _, err := s.Search(ctx, "   ", 0, 10); !errors.Is(err, ErrEmptyQuery) {
		t.Fatalf("want ErrEmptyQuery, got %v", err)
	}
}

func TestSetSelectedUnknownChat(t *testing.T) {
	s := openTest(t)
	seed(t, s)
	if err := s.SetSelected(context.Background(), []int64{999}); err == nil {
		t.Fatal("selecting an unknown chat must fail")
	}
}

func TestUpsertKeepsSelectionAndCursorMonotonic(t *testing.T) {
	s := openTest(t)
	seed(t, s)
	ctx := context.Background()
	_ = s.SetSelected(ctx, []int64{1})
	_ = s.UpsertChats(ctx, []Chat{{ID: 1, Kind: KindUser, Title: "Alice R.", UnreadCount: 3}})
	c, err := s.SelectedChat(ctx, 1)
	if err != nil || !c.Selected || c.Title != "Alice R." || c.UnreadCount != 3 {
		t.Fatalf("%v %+v", err, c)
	}
	if _, err := s.SelectedChat(ctx, -2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unselected chat must be ErrNotFound, got %v", err)
	}
	_ = s.SetCursor(ctx, 1, 50)
	_ = s.SetCursor(ctx, 1, 40)
	if top, _ := s.Cursor(ctx, 1); top != 50 {
		t.Fatalf("cursor moved backwards: %d", top)
	}
}

func TestRecentAndClearIndex(t *testing.T) {
	s := openTest(t)
	seed(t, s)
	ctx := context.Background()
	_ = s.SetSelected(ctx, []int64{1, -2})
	_, _ = s.InsertMessages(ctx, []Message{
		{ChatID: 1, ID: 1, Date: t0.Add(-48 * time.Hour), Text: "old"},
		{ChatID: 1, ID: 2, Date: t0, Text: "new"},
		{ChatID: -2, ID: 3, Date: t0, Text: "group"},
	})
	got, _ := s.Recent(ctx, 1, t0.Add(-time.Hour), 10)
	if len(got) != 1 || got[0].Text != "new" {
		t.Fatalf("%+v", got)
	}
	got, _ = s.Recent(ctx, 0, t0.Add(-time.Hour), 10)
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	_ = s.SetCursor(ctx, 1, 2)
	if err := s.ClearIndex(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Search(ctx, "group", 0, 10); len(got) != 0 {
		t.Fatal("index not cleared")
	}
	if top, _ := s.Cursor(ctx, 1); top != 0 {
		t.Fatal("cursor not cleared")
	}
	if sel, _ := s.SelectedChats(ctx); len(sel) != 2 {
		t.Fatal("allowlist must survive clearing the index")
	}
}

func TestKVNamespaceIsolation(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	if err := s.KVSet(ctx, "ext.a", "k", "secret-a"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.KVGet(ctx, "ext.b", "k"); ok {
		t.Fatal("namespace leak")
	}
	if v, ok, _ := s.KVGet(ctx, "ext.a", "k"); !ok || v != "secret-a" {
		t.Fatal("kv roundtrip failed")
	}
	for _, ns := range []string{"", "../x", "Ext.A", "a b"} {
		if err := s.KVSet(ctx, ns, "k", "v"); !errors.Is(err, ErrBadNamespace) {
			t.Fatalf("namespace %q accepted", ns)
		}
	}
}

func TestWipeAll(t *testing.T) {
	s := openTest(t)
	seed(t, s)
	ctx := context.Background()
	_ = s.SetSelected(ctx, []int64{1})
	_, _ = s.InsertMessages(ctx, []Message{{ChatID: 1, ID: 1, Date: t0, Text: "private"}})
	_ = s.KVSet(ctx, "ext.a", "k", "v")
	if err := s.WipeAll(ctx); err != nil {
		t.Fatal(err)
	}
	chats, _ := s.ListChats(ctx)
	st, _ := s.Stats(ctx)
	_, ok, _ := s.KVGet(ctx, "ext.a", "k")
	if len(chats) != 0 || st.Messages != 0 || ok {
		t.Fatalf("not wiped: %d %+v %v", len(chats), st, ok)
	}
}

// The newest message id of each chat comes from the latest chat list only: a
// chat missing from it goes back to 0 (unknown), never keeps an old value.
func TestTopMsgIDFollowsTheLatestChatList(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	tops := func() map[int64]int {
		chats, err := s.ListChats(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := map[int64]int{}
		for _, c := range chats {
			out[c.ID] = c.TopMsgID
		}
		return out
	}
	a, b := Chat{ID: 1, Kind: KindUser, Title: "Alice", TopMsgID: 10}, Chat{ID: -2, Kind: KindGroup, Title: "Team", TopMsgID: 20}
	if err := s.UpsertChats(ctx, []Chat{a, b}); err != nil {
		t.Fatal(err)
	}
	if got := tops(); got[1] != 10 || got[-2] != 20 {
		t.Fatalf("%v", got)
	}
	a.TopMsgID = 8 // the newest message was deleted
	if err := s.UpsertChats(ctx, []Chat{a}); err != nil {
		t.Fatal(err)
	}
	if got := tops(); len(got) != 2 || got[1] != 8 || got[-2] != 0 {
		t.Fatalf("%v", got)
	}
}

// An index written before Item 253 gains the column and keeps everything
// else; opening it again changes nothing.
func TestTopMsgIDColumnIsAddedToAnOldIndex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	ctx := context.Background()
	old, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = old.UpsertChats(ctx, []Chat{{ID: 1, Kind: KindUser, Title: "Alice"}, {ID: -2, Kind: KindGroup, Title: "Team"}})
	_ = old.SetSelected(ctx, []int64{1})
	_, _ = old.InsertMessages(ctx, []Message{{ChatID: 1, ID: 5, Date: t0, Text: "kept"}})
	_ = old.SetCursor(ctx, 1, 5)
	_ = old.SetMeta(ctx, "updates.state", "kept")
	if _, err := old.db.Exec(`ALTER TABLE chats DROP COLUMN top_msg_id`); err != nil {
		t.Fatal(err)
	}
	_ = old.Close()
	for i := 0; i < 2; i++ {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		sel, err := s.SelectedChats(ctx)
		if err != nil || len(sel) != 1 || sel[0].ID != 1 || sel[0].TopMsgID != 0 || !sel[0].Synced {
			t.Fatalf("%v %+v", err, sel)
		}
		cursor, _ := s.Cursor(ctx, 1)
		meta, _ := s.Meta(ctx, "updates.state")
		if st, _ := s.Stats(ctx); st.Messages != 1 || cursor != 5 || meta != "kept" {
			t.Fatalf("migration lost data: %+v cursor=%d meta=%q", st, cursor, meta)
		}
		// The version before this one writes chats without the new column.
		if _, err := s.db.Exec(`INSERT INTO chats(id, kind, title) VALUES (?, 'user', 'Old build')`, 100+i); err != nil {
			t.Fatal(err)
		}
		_ = s.Close()
	}
}
