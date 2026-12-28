package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/attach"
)

func TestAttachmentsAreKeptWithTheMessage(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "i.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_ = s.UpsertChats(ctx, []Chat{{ID: alice, Kind: KindUser, Title: "Alice"}})
	_ = s.SetSelected(ctx, []int64{alice})
	want := attach.Info{Kind: attach.KindFile, Name: `Q3 "final".pdf`, MIME: "application/pdf", Size: 512_000}
	if n, err := s.InsertMessages(ctx, []Message{
		{ChatID: alice, ID: 1, Date: time.Unix(100, 0), Text: "the quote", Attachment: &want},
		{ChatID: alice, ID: 2, Date: time.Unix(101, 0), Text: "thanks"},
	}); n != 2 || err != nil {
		t.Fatal(n, err)
	}
	found, err := s.Search(ctx, "quote", 0, 10)
	if err != nil || len(found) != 1 || found[0].Attachment == nil || *found[0].Attachment != want {
		t.Fatalf("%v %+v", err, found)
	}
	msgs, err := s.Recent(ctx, alice, time.Unix(0, 0), 10)
	if err != nil || len(msgs) != 2 || msgs[0].Attachment != nil || msgs[1].Attachment == nil {
		t.Fatalf("%v %+v", err, msgs)
	}
}

// An index from before attachments were kept is read again once, and the
// messages that are already there get what they lacked. The same happens after
// an older version has used the index in between.
func TestOldIndexLearnsAboutAttachments(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "i.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	_ = s.UpsertChats(ctx, []Chat{{ID: alice, Kind: KindUser, Title: "Alice"}})
	_ = s.SetSelected(ctx, []int64{alice})
	old := Message{ChatID: alice, ID: 7, Date: time.Unix(100, 0), Text: "the quote"}
	_, _ = s.InsertMessages(ctx, []Message{old})
	_ = s.Close()
	db, _ := sql.Open("sqlite", path)
	if _, err := db.Exec(`ALTER TABLE messages DROP COLUMN attachment`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}

	const window = 7 * 24 * time.Hour
	for _, id := range []int{7, 8} {
		// What the older version leaves behind: its window, its cursor and a
		// message without the info.
		old.ID = id
		_, _ = s.InsertMessages(ctx, []Message{old})
		if err := s.SetMeta(ctx, metaWindow, window.String()); err != nil {
			t.Fatal(err)
		}
		_ = s.SetCursor(ctx, alice, id)
		if err := s.UseWindow(ctx, window); err != nil {
			t.Fatal(err)
		}
		if c, _ := s.Cursor(ctx, alice); c != 0 {
			t.Fatalf("cursor = %d: the chat is not read again", c)
		}
		again := old
		again.Attachment = &attach.Info{Kind: attach.KindPhoto}
		if _, err := s.SaveHistory(ctx, 0, alice, 0, Part{Messages: []Message{again}, Top: id}); err != nil {
			t.Fatal(err)
		}
		// A second copy without the info takes nothing away, and once is enough.
		if _, err := s.InsertMessages(ctx, []Message{old}); err != nil {
			t.Fatal(err)
		}
		if err := s.UseWindow(ctx, window); err != nil {
			t.Fatal(err)
		}
		if c, _ := s.Cursor(ctx, alice); c != id {
			t.Fatalf("cursor = %d: read again without need", c)
		}
		found, err := s.Search(ctx, "quote", 0, 10)
		if err != nil || len(found) != id-6 || found[0].ID != id || found[0].Attachment == nil {
			t.Fatalf("%v %+v", err, found)
		}
	}
}
