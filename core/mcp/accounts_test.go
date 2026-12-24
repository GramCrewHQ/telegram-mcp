package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/accounts"
	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

func TestMultiAccountRouting(t *testing.T) {
	const chat int64 = -10018829341
	ctx := context.Background()
	var list []Account
	ds := []*fakeDrafter{}
	for i, name := range []string{"Work", "Personal"} {
		_, st, dr := setup(t)
		ds = append(ds, dr)
		if err := st.UpsertChats(ctx, []store.Chat{{ID: chat, Title: name, Kind: store.KindGroup, UnreadCount: 2}}); err != nil {
			t.Fatal(err)
		}
		if err := st.SetSelected(ctx, []int64{chat}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.InsertMessages(ctx, []store.Message{{ChatID: chat, ID: 1, Text: "invoice " + name, Date: now.Add(time.Duration(i-1) * time.Minute)}}); err != nil {
			t.Fatal(err)
		}
		list = append(list, Account{Info: config.Account{ID: 123456789 + int64(i), Alias: name, Username: "alice_" + strings.ToLower(name), Enabled: true}, Store: st, Drafter: func() (Drafter, error) { return dr, nil }})
	}
	s, err := NewCoreServer("test", Deps{Accounts: func() []Account { return list }, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"draft_reply", "get_chat_thread"} {
		args := map[string]any{"chat_id": chat}
		if tool == "draft_reply" {
			args["text"] = "hi"
		}
		if out, bad := call(t, s, tool, args); !bad || !strings.Contains(out, "matching_accounts") || !strings.Contains(out, "Personal") || !strings.Contains(out, "alice_work") {
			t.Fatal(out)
		}
		for _, sel := range []any{"Ghost", "", nil} {
			args["account"] = sel
			if out, bad := call(t, s, tool, args); !bad || sel == "Ghost" && !strings.Contains(out, "Work") {
				t.Fatal(out)
			}
		}
		for _, sel := range []string{"Work", "wOrK", "123456789", "@alice_work", "alice_WORK"} {
			args["account"] = sel
			if tool == "draft_reply" {
				args["text"] = "hi from " + sel // the same draft twice would be saved once
			}
			if out, bad := call(t, s, tool, args); bad || !strings.Contains(out, "account_id") || !strings.Contains(out, "Work") {
				t.Fatal(out)
			}
		}
	}
	if len(ds[0].calls) != 5 || len(ds[1].calls) != 0 {
		t.Fatal("wrong draft destination")
	}
	for _, tool := range []string{"list_accounts", "list_connected_chats", "get_daily_brief", "search_messages"} {
		args := map[string]any{}
		if tool == "search_messages" {
			args["query"] = "invoice"
		}
		out, bad := call(t, s, tool, args)
		if bad || !strings.Contains(out, "Personal") || !strings.Contains(out, "Work") {
			t.Fatal(out)
		}
		if tool == "search_messages" {
			args["limit"] = 1
			if out, bad = call(t, s, tool, args); bad || !strings.Contains(out, "Personal") || strings.Contains(out, "Work") {
				t.Fatal(out)
			}
		}
	}
	if err := list[1].Store.SetSelected(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if out, bad := call(t, s, "draft_reply", map[string]any{"chat_id": chat, "text": "hi"}); bad || !strings.Contains(out, "Work") || len(ds[0].calls) != 6 || len(ds[1].calls) != 0 {
		t.Fatal(out)
	}
	list = nil
	if out, bad := call(t, s, "list_connected_chats", map[string]any{}); bad || !strings.Contains(out, "telegram_logged_in") {
		t.Fatal(out)
	}
}

func TestAccountActivityAndAmbiguousAlias(t *testing.T) {
	_, st, dr := setup(t)
	if err := st.SetSelected(context.Background(), []int64{1}); err != nil {
		t.Fatal(err)
	}
	a := Account{Info: config.Account{ID: 1, Alias: "Work", Enabled: true}, Store: st, Drafter: func() (Drafter, error) { return dr, nil }}
	b := a
	b.Info.ID = 2
	b.Info.Alias = "work"
	s, err := NewCoreServer("test", Deps{Accounts: func() []Account { return []Account{a, b} }})
	if err != nil {
		t.Fatal(err)
	}
	if out, bad := call(t, s, "draft_reply", map[string]any{"account": "Work", "chat_id": 1, "text": "hi"}); !bad || !strings.Contains(out, "matching_accounts") || len(dr.calls) > 0 {
		t.Fatal(out)
	}
	ts := httptest.NewServer(s.HTTPHandler("tok"))
	defer ts.Close()
	rpc(t, ts.URL+"/mcp", "", toolCall("get_chat_thread", map[string]any{"account": "1", "chat_id": 1}))
	rpc(t, ts.URL+"/mcp", "", toolCall("list_connected_chats", map[string]any{}))
	rows := s.Activity().List()
	if len(rows) != 2 || rows[0].AccountID != "all" || rows[1].AccountID != "1" || rows[1].AccountAlias != "Work" {
		t.Fatal(rows)
	}
	s.Activity().Forget("1")
	if left := s.Activity().List(); len(left) != 1 || left[0].AccountID != "all" {
		t.Fatal(left)
	}
}

type waitingDraft struct{ entered, release chan struct{} }

func (w waitingDraft) SaveDraft(ctx context.Context, _ store.Chat, _ string) error {
	close(w.entered)
	<-ctx.Done()
	<-w.release
	return ctx.Err()
}
func TestDrainingOneAccountDoesNotBlockOtherChat(t *testing.T) {
	r := accounts.NewRuntime(t.Context())
	defer r.Stop()
	_, st, _ := setup(t)
	if err := st.SetSelected(t.Context(), []int64{1}); err != nil {
		t.Fatal(err)
	}
	w := waitingDraft{make(chan struct{}), make(chan struct{})}
	a := Account{Info: config.Account{ID: 1, Enabled: true}, Store: st, Acquire: r.Acquire, Lifetime: r.Calls, Drafter: func() (Drafter, error) { return w, nil }}
	b := Account{Info: config.Account{ID: 2, Enabled: true}, Store: st}
	s, err := NewCoreServer("test", Deps{Accounts: func() []Account { return []Account{a, b} }})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		ctx, _ := withCallInfo(t.Context(), "client")
		s.Handle(ctx, []byte(toolCall("draft_reply", map[string]any{"account": "1", "chat_id": 1, "text": "test"})))
		close(done)
	}()
	<-w.entered
	drained := make(chan struct{})
	go func() { r.Drain(); s.Activity().Forget("1"); close(drained) }()
	<-r.Calls.Done()
	if out, bad := call(t, s, "get_chat_thread", map[string]any{"account": "2", "chat_id": 1}); bad {
		t.Fatal(out)
	}
	select {
	case <-drained:
		t.Fatal("removed during draft")
	default:
	}
	close(w.release)
	<-done
	<-drained
	if len(s.Activity().List()) != 0 {
		t.Fatal("activity returned after sign-out")
	}
}

func TestLocalAccountStatusDoesNotClaimAIConnection(t *testing.T) {
	s, _, _ := setup(t)
	ts := httptest.NewServer(s.HTTPHandler("tok"))
	defer ts.Close()
	for _, authorized := range []bool{false, true} {
		req, _ := http.NewRequest("GET", ts.URL+"/accounts", nil)
		if authorized {
			req.Header.Set("Authorization", "Bearer tok")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if authorized && resp.StatusCode != 200 || !authorized && resp.StatusCode != 401 {
			t.Fatal(resp.StatusCode)
		}
	}
	if s.AIStatus().Connected || len(s.Activity().List()) != 0 {
		t.Fatal("local status counted as an AI")
	}
}
