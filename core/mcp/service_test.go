package mcp

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/safety"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// Telegram's login codes come from user 777000. No tool may show or touch that
// chat, whatever the sync rules say.
func TestToolsNeverReachServiceNotifications(t *testing.T) {
	srv, st, dr := setup(t)
	ctx := context.Background()
	if err := st.UpsertChats(ctx, []store.Chat{
		{ID: 1, Kind: store.KindUser, Title: "Alice", UnreadCount: 2},
		{ID: 777000, Kind: store.KindUser, Title: "Telegram", UnreadCount: 5},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetAutoRules(ctx, store.SyncRules{AutoAllDMs: true, AutoAllGroups: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertMessages(ctx, []store.Message{
		{ChatID: 777000, ID: 1, SenderID: 777000, SenderName: "Telegram", Text: "Login code: 12345", Date: now.Add(-time.Minute)},
		{ChatID: 1, ID: 1, SenderID: 1, SenderName: "Alice", Text: "Login code for the door", Date: now.Add(-time.Minute)},
	}); err != nil {
		t.Fatal(err)
	}

	for tool, args := range map[string]map[string]any{
		"get_chat_thread": {"chat_id": 777000},
		"search_messages": {"chat_id": 777000, "query": "Login"},
		"draft_reply":     {"chat_id": 777000, "text": "hi"},
	} {
		for _, account := range []string{"", "1"} {
			if account != "" {
				args["account"] = account
			}
			out, failed := call(t, srv, tool, args)
			if !failed || !strings.Contains(out, "service notifications") {
				t.Errorf("%s: failed=%v %s", tool, failed, out)
			}
		}
	}
	if len(dr.calls) != 0 {
		t.Errorf("drafts reached Telegram: %v", dr.calls)
	}

	for tool, args := range map[string]map[string]any{
		"list_connected_chats": {},
		"list_accounts":        {},
		"get_daily_brief":      {},
		"search_messages":      {"query": "Login code"},
	} {
		out, failed := call(t, srv, tool, args)
		if failed || strings.Contains(out, "777000") || strings.Contains(out, "12345") {
			t.Errorf("%s: failed=%v %s", tool, failed, out)
		}
		if tool == "list_accounts" && !strings.Contains(out, `"unread_total":2`) {
			t.Errorf("unread total counts the service chat: %s", out)
		}
		if (tool == "search_messages" || tool == "get_daily_brief") && !strings.Contains(out, "for the door") {
			t.Errorf("%s lost Alice's message: %s", tool, out)
		}
	}
	if out, failed := call(t, srv, "draft_reply", map[string]any{"chat_id": 1, "text": "hi"}); failed || len(dr.calls) != 1 {
		t.Errorf("a normal DM must still take drafts: %s", out)
	}
}

// An answer from a chat without history must not pass for the whole story.
func TestChatsWithoutHistorySaySo(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "i.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	chats := []store.Chat{{ID: -900, Kind: store.KindGroup, Title: "Quiet", LastMessageAt: now.Add(-48 * time.Hour)}, {ID: -901, Kind: store.KindGroup, Title: "Silent", LastMessageAt: now.Add(-49 * time.Hour)}}
	for i := range store.MaxAutoBackfill {
		chats = append(chats, store.Chat{ID: int64(-1 - i), Kind: store.KindGroup, Title: "Busy", LastMessageAt: now})
	}
	if err := st.UpsertChats(ctx, chats); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetAutoRules(ctx, store.SyncRules{AutoAllGroups: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertMessages(ctx, []store.Message{{ChatID: -900, ID: 5, SenderID: 3, SenderName: "Bob", Text: "roof", Date: now.Add(-time.Hour)}, {ChatID: -1, ID: 5, SenderID: 3, SenderName: "Bob", Text: "wall", Date: now.Add(-time.Hour)}}); err != nil {
		t.Fatal(err)
	}
	for i := range store.MaxAutoBackfill {
		if err := st.SetCursor(ctx, int64(-1-i), 5); err != nil {
			t.Fatal(err)
		}
	}
	acct := Account{Info: config.Account{ID: 1, Alias: "Work", Enabled: true}, Store: st, Status: "ready"}
	const partial = "This chat may be incomplete"
	since := "The oldest one here is from " + now.Add(-time.Hour).UTC().Format("2006-01-02 15:04") + " UTC."
	for _, short := range []bool{true, false} {
		srv := server(t, short, acct)
		for _, c := range []struct {
			tool string
			args map[string]any
			want []string
		}{
			{"get_chat_thread", map[string]any{"chat_id": -900}, []string{partial, since}},
			{"get_chat_thread", map[string]any{"chat_id": -901}, []string{partial, "None is here yet."}},
			{"search_messages", map[string]any{"chat_id": -901, "query": "roof"}, []string{"0 match", partial}},
			{"search_messages", map[string]any{"query": "roof"}, []string{"messages can be missing in 2 connected chats"}},
		} {
			out := ask(t, srv, c.tool, c.args)
			for _, w := range c.want {
				if !strings.Contains(out, w) {
					t.Errorf("short=%v %s %v: no %q in\n%s", short, c.tool, c.args, w, out)
				}
			}
		}
		for tool, args := range map[string]map[string]any{"get_chat_thread": {"chat_id": -1}, "search_messages": {"chat_id": -1, "query": "wall"}} {
			if out := ask(t, srv, tool, args); strings.Contains(out, "can be missing") {
				t.Errorf("%s of a chat with its history: %s", tool, out)
			}
		}
		mark := map[bool]string{true: "[may be incomplete]", false: `"live_only":true`}[short]
		if n := strings.Count(ask(t, srv, "list_connected_chats", nil), mark); n != 2 {
			t.Errorf("short=%v: %d chats are marked", short, n)
		}
	}
	if out := ask(t, server(t, false, acct), "get_daily_brief", nil); strings.Count(out, `live_only="true"`) != 2 {
		t.Error(out)
	}
	if out := ask(t, server(t, true, acct), "get_daily_brief", nil); strings.Count(out, "[may be incomplete]") != 2 {
		t.Error(out)
	}
}

// With the same chat in two accounts, the one that lacks messages counts.
func TestSearchNoteCoversEveryAccount(t *testing.T) {
	const id = -1000000000007
	var accounts []Account
	for i := range 2 {
		_, st, _ := setup(t)
		if err := st.UpsertChats(t.Context(), []store.Chat{{ID: id, Kind: store.KindGroup}}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.SetAutoRules(t.Context(), store.SyncRules{AutoAllGroups: true}); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := st.SetCursor(t.Context(), id, 9); err != nil {
				t.Fatal(err)
			}
		}
		accounts = append(accounts, Account{Info: config.Account{ID: int64(i + 1), Enabled: true}, Store: st, Status: "ready"})
	}
	for range 2 {
		if out := ask(t, server(t, true, accounts...), "search_messages", map[string]any{"chat_id": id, "query": "invoice"}); !strings.Contains(out, "This chat may be incomplete") {
			t.Error(out)
		}
		accounts[0], accounts[1] = accounts[1], accounts[0]
	}
}

// server answers in the short or the long form.
func server(t *testing.T, short bool, list ...Account) *Server {
	t.Helper()
	s, err := NewCoreServer("test", Deps{
		Accounts: func() []Account { return list }, Now: func() time.Time { return now },
		Filters: safety.DefaultFilters, TokenSaver: func() bool { return short },
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The AI finds the old messages of an upgraded group and drafts in the new one.
func TestUpgradedGroupInTheTools(t *testing.T) {
	srv, st, dr := setup(t)
	ctx := context.Background()
	const old, super = -55, -1000000000055
	if err := st.UpsertChats(ctx, []store.Chat{{ID: old, Kind: store.KindGroup, Title: "Team"}}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSelected(ctx, []int64{old}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertMessages(ctx, []store.Message{{ChatID: old, ID: 1, SenderID: 3, SenderName: "Bob", Text: "before the move", Date: now.Add(-time.Hour)}}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveChatList(ctx, store.ChatList{Chats: []store.Chat{{ID: super, Kind: store.KindGroup, Title: "Team"}}, Moved: map[int64]int64{old: super}}); err != nil {
		t.Fatal(err)
	}
	if out := ask(t, srv, "get_chat_thread", map[string]any{"chat_id": old}); !strings.Contains(out, "before the move") || !strings.Contains(out, "became the supergroup -1000000000055") {
		t.Error(out)
	}
	if out := ask(t, srv, "list_connected_chats", nil); !strings.Contains(out, fmt.Sprint(super)) || !strings.Contains(out, `"moved_to":-1000000000055`) {
		t.Error(out)
	}
	if out, failed := call(t, srv, "draft_reply", map[string]any{"chat_id": old, "text": "hi"}); !failed || !strings.Contains(out, fmt.Sprint(super)) || len(dr.calls) != 0 {
		t.Error(out, dr.calls)
	}
	if out, failed := call(t, srv, "draft_reply", map[string]any{"chat_id": super, "text": "hi"}); failed || len(dr.calls) != 1 {
		t.Error(out, dr.calls)
	}
}
