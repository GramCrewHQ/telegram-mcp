package store

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// service is the literal id on purpose: a wrong constant must fail here.
const service = int64(777000)

func refusesService(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "service notifications") {
		t.Errorf("%s: want the service notifications error, got %v", what, err)
	}
}

func seedService(t *testing.T, s *Store) {
	t.Helper()
	err := s.UpsertChats(context.Background(), []Chat{
		{ID: alice, Kind: KindUser, Title: "Alice", UnreadCount: 1},
		{ID: service, Kind: KindUser, Title: "Telegram", UnreadCount: 3},
		// Other peers that only share the digits: they stay readable.
		{ID: -service, Kind: KindGroup, Title: "Basic group"},
		{ID: -1_000_000_000_000 - service, Kind: KindGroup, Title: "Supergroup"},
	})
	if err != nil {
		t.Fatal(err)
	}
}

// noService checks every read of the store. The login codes were offered to
// the index next to a normal message, which must still be there.
func noService(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.InsertMessages(ctx, []Message{
		{ChatID: service, ID: 1, Text: "Login code: 12345", Date: time.Unix(100, 0)},
		{ChatID: alice, ID: 1, Text: "Login code for the door", Date: time.Unix(100, 0)},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveHistory(ctx, 0, service, 0, Part{Messages: []Message{{ChatID: service, ID: 2, Text: "Login code: 23456", Date: time.Unix(100, 0)}}, Top: 2}); err != nil {
		t.Fatal(err)
	}
	for name, list := range map[string]func(context.Context) ([]Chat, error){"ListChats": s.ListChats, "SelectedChats": s.SelectedChats} {
		chats, err := list(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(chats, func(c Chat) bool { return c.ID == service }) {
			t.Errorf("%s returns the service chat", name)
		}
	}
	_, err := s.SelectedChat(ctx, service)
	refusesService(t, "SelectedChat", err)
	_, err = s.Recent(ctx, service, time.Unix(0, 0), 10)
	refusesService(t, "Recent", err)
	_, err = s.Search(ctx, "Login", service, 10)
	refusesService(t, "Search", err)

	recent, err := s.Recent(ctx, 0, time.Unix(0, 0), 10)
	if err != nil {
		t.Fatal(err)
	}
	fts, err := s.Search(ctx, "Login code", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	like, err := s.Search(ctx, "co", 0, 10) // too short for the FTS index
	if err != nil {
		t.Fatal(err)
	}
	for name, msgs := range map[string][]Message{"Recent": recent, "Search": fts, "short Search": like} {
		if len(msgs) != 1 || msgs[0].ChatID != alice {
			t.Errorf("%s over all chats: want Alice's message only, got %+v", name, msgs)
		}
	}
	if cur, err := s.Cursor(ctx, service); err != nil || cur != 0 {
		t.Errorf("cursor of the service chat = %d, %v", cur, err)
	}
}

func TestAllDMsNeverCoverServiceNotifications(t *testing.T) {
	s, ctx := openTest(t), context.Background()
	seedService(t, s)
	if _, err := s.SetAutoRules(ctx, SyncRules{AutoAllDMs: true, AutoAllBots: true, AutoAllGroups: true, AutoAllChannels: true}); err != nil {
		t.Fatal(err)
	}
	noService(t, s)
	for _, id := range []int64{alice, -service, -1_000_000_000_000 - service} {
		if _, err := s.SelectedChat(ctx, id); err != nil {
			t.Errorf("chat %d must stay connected: %v", id, err)
		}
	}
	// The same after a live message from the service chat.
	if added, err := s.EnsureChat(ctx, Chat{ID: service, Kind: KindUser, Title: "Telegram"}); err != nil || added {
		t.Fatalf("EnsureChat = %v, %v", added, err)
	}
	noService(t, s)
}

func TestFolderRuleNeverCoversServiceNotifications(t *testing.T) {
	s, ctx := openTest(t), context.Background()
	seedService(t, s)
	if err := s.SetFolderMembers(ctx, map[int][]int64{2: {alice, service}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetAutoRules(ctx, SyncRules{AutoFolderIDs: []int{2}}); err != nil {
		t.Fatal(err)
	}
	if ids, err := s.FolderChatIDs(ctx, 2); err != nil || !slices.Equal(ids, []int64{alice}) {
		t.Errorf("folder members = %v, %v", ids, err)
	}
	noService(t, s)
}

func TestServiceNotificationsCannotBeAllowlisted(t *testing.T) {
	s, ctx := openTest(t), context.Background()
	seedService(t, s)
	if err := s.SetSelected(ctx, []int64{alice}); err != nil {
		t.Fatal(err)
	}
	refusesService(t, "SetSelected", s.SetSelected(ctx, []int64{alice, service}))
	_, err := s.SetChatsSync(ctx, []int64{service}, true)
	refusesService(t, "SetChatsSync", err)
	_, err = s.SetSyncRules(ctx, SyncRules{ManualIncludeIDs: []int64{alice, service}})
	refusesService(t, "SetSyncRules", err)
	if _, err := s.SetChatsSync(ctx, []int64{service}, false); err != nil {
		t.Errorf("switching it off is already true: %v", err)
	}
	r, err := s.SyncRules(ctx)
	if err != nil || !slices.Equal(r.ManualIncludeIDs, []int64{alice}) {
		t.Errorf("a refused change must leave the rules alone: %+v, %v", r, err)
	}
	noService(t, s)
}

// An index written before the block holds the chat, its codes and a rule that
// names it. Reads refuse it even before the next start removes it.
func TestServiceNotificationsInAnOldIndex(t *testing.T) {
	path, ctx := filepath.Join(t.TempDir(), "i.db"), context.Background()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	seedService(t, s)
	for _, q := range []string{
		`INSERT OR REPLACE INTO chats(id, kind, title, selected, sync_source) VALUES (777000, 'user', 'Telegram', 1, 'manual')`,
		`UPDATE chats SET selected = 1, sync_source = 'manual' WHERE id = 1`,
		`INSERT INTO messages(chat_id, msg_id, date, text) VALUES (777000, 9, 100, 'Login code: 34567')`,
		`INSERT INTO folder_chats(folder_id, chat_id) VALUES (2, 777000)`,
		`INSERT OR REPLACE INTO sync_rules(id, rules) VALUES (1, '{"manual_include_ids":[1,777000]}')`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	noService(t, s)
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO cursors(chat_id, top_msg_id) VALUES (777000, 9)`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{
		`SELECT count(*) FROM chats WHERE id = 777000 AND (selected = 1 OR sync_source != 'none')`,
		`SELECT count(*) FROM messages WHERE chat_id = 777000`,
		`SELECT count(*) FROM messages_fts WHERE messages_fts MATCH '"34567"'`,
		`SELECT count(*) FROM cursors WHERE chat_id = 777000`,
		`SELECT count(*) FROM folder_chats WHERE chat_id = 777000`,
	} {
		var n int
		if err := s.db.QueryRow(q).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s = %d, %v", q, n, err)
		}
	}
	r, err := s.SyncRules(ctx)
	if err != nil || !slices.Equal(r.ManualIncludeIDs, []int64{alice}) {
		t.Errorf("rules = %+v, %v", r, err)
	}
	// Settings of an old index must stay editable.
	if _, err := s.SetAutoRules(ctx, SyncRules{AutoAllDMs: true}); err != nil {
		t.Error(err)
	}
	noService(t, s)
}

// An index without an owner whose only chat was the service chat still belongs
// to somebody: the next account must not inherit its rules.
func TestPurgeKeepsTheOwnershipCheck(t *testing.T) {
	path, ctx := filepath.Join(t.TempDir(), "i.db"), context.Background()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO chats(id, kind, title, selected, sync_source) VALUES (777000, 'user', 'Telegram', 1, 'auto')`); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if wipe, err := s.NeedsWipe(ctx, 5, true); err != nil || !wipe {
		t.Errorf("NeedsWipe = %v, %v", wipe, err)
	}
}
