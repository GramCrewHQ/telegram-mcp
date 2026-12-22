package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

func TestActivityLogIsABoundedRingNewestFirst(t *testing.T) {
	l := NewActivityLog(3)
	var mu sync.Mutex
	var pushed []int64
	l.OnAdd(func(a Activity) { mu.Lock(); pushed = append(pushed, a.ID); mu.Unlock() })
	for i := 1; i <= 5; i++ {
		l.Add(Activity{Tool: fmt.Sprintf("t%d", i)})
	}
	got := l.List()
	if len(got) != 3 || got[0].Tool != "t5" || got[1].Tool != "t4" || got[2].Tool != "t3" {
		t.Fatalf("want t5,t4,t3, got %+v", got)
	}
	if got[0].ID != 5 || got[2].ID != 3 {
		t.Fatalf("ids: %+v", got)
	}
	if fmt.Sprint(pushed) != "[1 2 3 4 5]" {
		t.Fatalf("every entry is pushed live: %v", pushed)
	}
	l.Clear()
	if n := len(l.List()); n != 0 {
		t.Fatalf("cleared log still has %d entries", n)
	}
	if l.List() == nil {
		t.Fatal("List must never be nil (the UI expects an array)")
	}
	if a := l.Add(Activity{Tool: "after"}); a.ID != 6 {
		t.Fatalf("ids keep counting after Clear: %d", a.ID)
	}
	if def := NewActivityLog(0); cap(def.buf) != DefaultActivityCap || DefaultActivityCap != 200 {
		t.Fatalf("default capacity %d", cap(def.buf))
	}
}

func TestBrandOf(t *testing.T) {
	cases := map[string]string{
		"claude-ai": BrandClaude, "claude-code": BrandClaude, "Claude Desktop": BrandClaude,
		"ChatGPT": BrandChatGPT, "openai-mcp": BrandChatGPT, "codex-cli": BrandChatGPT,
		"Grok": BrandGrokBot, "grok-bot": BrandGrokBot,
		"gemini-cli": BrandGemini, "Muse": BrandMuse,
		"OpenClaw": BrandOpenClaw, "clawdbot": BrandOpenClaw,
		"": BrandOther, "AI Client": BrandOther, "my-tool": BrandOther,
	}
	for name, want := range cases {
		if got := BrandOf(name); got != want {
			t.Errorf("BrandOf(%q) = %q, want %q", name, got, want)
		}
	}
}

// rpc posts one authorised JSON-RPC message and returns the session header.
func rpc(t *testing.T, url, session, body string) (string, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok")
	if session != "" {
		req.Header.Set(SessionHeader, session)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.Header.Get(SessionHeader), string(b)
}

func toolCall(name string, args any) string {
	a, _ := json.Marshal(args)
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": map[string]any{"name": name, "arguments": json.RawMessage(a)}})
	return string(b)
}

func TestToolCallsOverHTTPAreLoggedWithoutContent(t *testing.T) {
	s, st, dr := setup(t)
	ctx := context.Background()
	if err := st.SetSelected(ctx, []int64{1, -1000000000002}); err != nil {
		t.Fatal(err)
	}
	secret := "the launch code is 4242"
	if _, err := st.InsertMessages(ctx, []store.Message{{ChatID: 1, ID: 1, SenderName: "Alice", Date: now, Text: secret}}); err != nil {
		t.Fatal(err)
	}
	var live []Activity
	var mu sync.Mutex
	s.Activity().OnAdd(func(a Activity) { mu.Lock(); live = append(live, a); mu.Unlock() })
	ts := httptest.NewServer(s.HTTPHandler("tok"))
	defer ts.Close()
	url := ts.URL + "/mcp"

	// Two AIs, each with its own session: calls are attributed correctly.
	claude, _ := rpc(t, url, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"claude-ai"}}}`)
	gpt, _ := rpc(t, url, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"ChatGPT"}}}`)
	if claude == "" || gpt == "" || claude == gpt {
		t.Fatalf("initialize must hand out distinct session ids: %q %q", claude, gpt)
	}
	rpc(t, url, claude, toolCall("get_chat_thread", map[string]any{"chat_id": 1}))
	rpc(t, url, gpt, toolCall("search_messages", map[string]any{"query": "launch code"}))
	rpc(t, url, claude, toolCall("draft_reply", map[string]any{"chat_id": 1, "text": "Top secret draft words"}))
	rpc(t, url, gpt, toolCall("draft_reply", map[string]any{"chat_id": 3, "text": "not allowed"})) // not connected: error
	rpc(t, url, claude, toolCall("list_connected_chats", map[string]any{}))
	rpc(t, url, claude, toolCall("get_daily_brief", map[string]any{}))
	rpc(t, url, claude, toolCall("no_such_tool", map[string]any{})) // protocol error: not a call, not logged

	got := s.Activity().List()
	if len(got) != 6 {
		t.Fatalf("want 6 entries, got %d: %+v", len(got), got)
	}
	want := []struct{ client, brand, tool, summary, status string }{
		{"claude-ai", BrandClaude, "get_daily_brief", "Built the daily brief from 2 chats", StatusOK},
		{"claude-ai", BrandClaude, "list_connected_chats", "Listed 2 connected chats", StatusOK},
		{"ChatGPT", BrandChatGPT, "draft_reply", "Draft not saved", StatusError},
		{"claude-ai", BrandClaude, "draft_reply", "Saved draft for Alice", StatusOK},
		{"ChatGPT", BrandChatGPT, "search_messages", "Searched all connected chats", StatusOK},
		{"claude-ai", BrandClaude, "get_chat_thread", "Read messages in Alice", StatusOK},
	}
	for i, w := range want {
		g := got[i]
		if g.ClientName != w.client || g.Brand != w.brand || g.Tool != w.tool || g.Summary != w.summary || g.Status != w.status {
			t.Errorf("entry %d: got %+v, want %+v", i, g, w)
		}
		if g.Timestamp == "" || g.DurationMS < 0 {
			t.Errorf("entry %d: missing time: %+v", i, g)
		}
	}
	// Metadata only: no message text, search query, draft text or token anywhere.
	all, _ := json.Marshal(got)
	for _, leak := range []string{secret, "launch code", "Top secret", "not allowed", "tok"} {
		if strings.Contains(string(all), leak) {
			t.Fatalf("activity log leaked %q: %s", leak, all)
		}
	}
	mu.Lock()
	if len(live) != 6 {
		t.Fatalf("every call must be pushed live, got %d", len(live))
	}
	mu.Unlock()
	if len(dr.calls) != 1 {
		t.Fatalf("drafter calls: %v", dr.calls)
	}
	if n, err := st.Counter(ctx, store.CounterDraftsSaved); err != nil || n != 1 {
		t.Fatalf("drafts saved counter = %d, %v (only the successful draft counts)", n, err)
	}

	clients := s.AIClients()
	if len(clients) != 2 || clients[0].Name != "claude-ai" || clients[0].Calls != 4 || clients[1].Name != "ChatGPT" || clients[1].Calls != 2 {
		t.Fatalf("clients: %+v", clients)
	}
	if st := s.AIStatus(); st.Brand != BrandClaude {
		t.Fatalf("status brand: %+v", st)
	}
}

func TestInAppChecksAndUnauthorisedCallsAreNotLogged(t *testing.T) {
	s, _, _ := setup(t)
	if _, err := s.CallTool(context.Background(), "get_daily_brief", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	call(t, s, "list_connected_chats", map[string]any{}) // Handle without an HTTP client
	ts := httptest.NewServer(s.HTTPHandler("tok"))
	defer ts.Close()
	req, _ := http.NewRequest("POST", ts.URL+"/mcp", strings.NewReader(toolCall("list_connected_chats", map[string]any{})))
	req.Header.Set("Authorization", "Bearer wrong")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if n := len(s.Activity().List()); n != 0 {
		t.Fatalf("only authorised AI calls belong in the log, got %d", n)
	}
	if len(s.AIClients()) != 0 {
		t.Fatalf("clients: %+v", s.AIClients())
	}
}

func TestUnknownSessionFallsBackOnlyToTheOnlyClient(t *testing.T) {
	s, _, _ := setup(t)
	ts := httptest.NewServer(s.HTTPHandler("tok"))
	defer ts.Close()
	url := ts.URL + "/mcp"
	rpc(t, url, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"OpenClaw"}}}`)
	// A client that never echoes the session id (or one from before a restart).
	rpc(t, url, "stale-session", toolCall("list_connected_chats", map[string]any{}))
	rpc(t, url, "", toolCall("list_connected_chats", map[string]any{}))
	for _, a := range s.Activity().List() {
		if a.ClientName != "OpenClaw" || a.Brand != BrandOpenClaw {
			t.Fatalf("one AI known: want OpenClaw, got %+v", a)
		}
	}
}

func TestUnknownSessionWithSeveralClientsStaysAnonymous(t *testing.T) {
	s, _, _ := setup(t)
	ts := httptest.NewServer(s.HTTPHandler("tok"))
	defer ts.Close()
	url := ts.URL + "/mcp"
	claude, _ := rpc(t, url, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"claude-ai"}}}`)
	rpc(t, url, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"ChatGPT"}}}`)
	rpc(t, url, "stale-session", toolCall("list_connected_chats", map[string]any{}))
	rpc(t, url, "", toolCall("get_daily_brief", map[string]any{}))
	rpc(t, url, claude, toolCall("list_connected_chats", map[string]any{}))
	got := s.Activity().List()
	if len(got) != 3 {
		t.Fatalf("want 3 entries, got %+v", got)
	}
	if got[0].ClientName != "claude-ai" {
		t.Fatalf("a known session keeps its client: %+v", got[0])
	}
	for _, a := range got[1:] {
		if a.ClientName != DefaultClientName || a.Brand != BrandOther {
			t.Fatalf("two AIs known: a call without a known session must not be pinned on either, got %+v", a)
		}
	}
	for _, c := range s.AIClients() {
		if c.Name == "ChatGPT" && c.Calls != 0 {
			t.Fatalf("ChatGPT made no calls: %+v", s.AIClients())
		}
	}
}

func TestClientNamesAreCleaned(t *testing.T) {
	s, _, _ := setup(t)
	ts := httptest.NewServer(s.HTTPHandler("tok"))
	defer ts.Close()
	url := ts.URL + "/mcp"
	long := strings.Repeat("x", 200)
	sess, _ := rpc(t, url, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"  Evil\u0000\u001b[31mBot\n`+long+`  "}}}`)
	rpc(t, url, sess, toolCall("list_connected_chats", map[string]any{}))
	name := s.AIStatus().ClientName
	if strings.ContainsAny(name, "\x00\x1b\n") || utf8.RuneCountInString(name) > MaxClientNameRunes || !strings.HasPrefix(name, "Evil") {
		t.Fatalf("status name not cleaned: %q", name)
	}
	if a := s.Activity().List(); len(a) != 1 || a[0].ClientName != name {
		t.Fatalf("activity name: %+v (want %q)", a, name)
	}
	if c := s.AIClients(); len(c) != 1 || c[0].Name != name {
		t.Fatalf("clients: %+v", c)
	}
}

func TestProxyEchoesTheSession(t *testing.T) {
	s, _, _ := setup(t)
	ts := httptest.NewServer(s.HTTPHandler("tok"))
	defer ts.Close()
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"gemini-cli"}}}` + "\n" +
		toolCall("list_connected_chats", map[string]any{}) + "\n")
	var out strings.Builder
	if err := RunProxy(context.Background(), in, &out, fixed(ts.URL+"/mcp", "tok"), http.DefaultClient); err != nil {
		t.Fatal(err)
	}
	got := s.Activity().List()
	if len(got) != 1 || got[0].ClientName != "gemini-cli" || got[0].Brand != BrandGemini {
		t.Fatalf("%+v", got)
	}
}

func TestDraftCounterNeverFailsTheDraft(t *testing.T) {
	s, st, _ := setup(t)
	ctx := context.Background()
	if err := st.SetSelected(ctx, []int64{1}); err != nil {
		t.Fatal(err)
	}
	if _, isErr := call(t, s, "draft_reply", map[string]any{"chat_id": 1, "text": "hi"}); isErr {
		t.Fatal("draft failed")
	}
	if n, _ := st.Counter(ctx, store.CounterDraftsSaved); n != 1 {
		t.Fatalf("counter %d", n)
	}
}

func TestFailedDraftIsLoggedAsFailedAndNotCounted(t *testing.T) {
	s, st, dr := setup(t)
	ctx := context.Background()
	if err := st.SetSelected(ctx, []int64{1}); err != nil {
		t.Fatal(err)
	}
	dr.err = errors.New("FLOOD_WAIT")
	ts := httptest.NewServer(s.HTTPHandler("tok"))
	defer ts.Close()
	url := ts.URL + "/mcp"
	sess, _ := rpc(t, url, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"claude-ai"}}}`)
	_, body := rpc(t, url, sess, toolCall("draft_reply", map[string]any{"chat_id": 1, "text": "hi"}))
	if !strings.Contains(body, `"isError":true`) {
		t.Fatalf("draft should fail: %s", body)
	}
	got := s.Activity().List()
	if len(got) != 1 || got[0].Status != StatusError || strings.Contains(got[0].Summary, "Saved") {
		t.Fatalf("a failed draft must not read as saved: %+v", got)
	}
	if n, _ := st.Counter(ctx, store.CounterDraftsSaved); n != 0 {
		t.Fatalf("drafts saved counter = %d after a failed draft", n)
	}
}
