package mcp

import (
	"context"
	"strings"
	"testing"
	"time"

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
	if _, err := st.SetAutoRules(ctx, true, true, nil); err != nil {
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
