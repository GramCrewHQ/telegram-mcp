package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func post(t *testing.T, url, auth, body string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

type events struct {
	mu  sync.Mutex
	got []AIStatus
}

func (e *events) add(s AIStatus) { e.mu.Lock(); e.got = append(e.got, s); e.mu.Unlock() }
func (e *events) list() []AIStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]AIStatus(nil), e.got...)
}

func TestUnauthorizedRequestsDoNotCountAsConnected(t *testing.T) {
	s, _, _ := setup(t)
	var ev events
	s.OnAIConnected(ev.add)
	ts := httptest.NewServer(s.HTTPHandler("tok"))
	defer ts.Close()
	init := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"Claude"}}}`
	for _, auth := range []string{"", "Bearer wrong", "bearer tok"} {
		if got := post(t, ts.URL+"/mcp", auth, init); got != 401 {
			t.Fatalf("auth %q: got %d", auth, got)
		}
	}
	// Authorized but not JSON-RPC 2.0: doesn't count either.
	for _, body := range []string{`{bad`, `{"id":1,"method":"ping"}`, `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`} {
		post(t, ts.URL+"/mcp", "Bearer tok", body)
	}
	if st := s.AIStatus(); st.Connected || st.ClientName != "" || st.LastSeenAt != "" {
		t.Fatalf("unauthorized request marked the AI as connected: %+v", st)
	}
	if len(ev.list()) != 0 {
		t.Fatalf("event fired: %+v", ev.list())
	}
}

func TestInitializeMarksConnectedWithClientName(t *testing.T) {
	s, _, _ := setup(t)
	var ev events
	s.OnAIConnected(ev.add)
	ts := httptest.NewServer(s.HTTPHandler("tok"))
	defer ts.Close()

	if got := post(t, ts.URL+"/mcp", "Bearer tok", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","clientInfo":{"name":"Claude","version":"1"}}}`); got != 200 {
		t.Fatalf("initialize: %d", got)
	}
	st := s.AIStatus()
	if !st.Connected || st.ClientName != "Claude" {
		t.Fatalf("%+v", st)
	}
	if _, err := time.Parse(time.RFC3339, st.LastSeenAt); err != nil || st.LastSeenAt != now.Format(time.RFC3339) {
		t.Fatalf("last seen %q: %v", st.LastSeenAt, err)
	}
	if got := ev.list(); len(got) != 1 || got[0] != st {
		t.Fatalf("want one event %+v, got %+v", st, got)
	}

	// Later requests keep the name and don't fire again.
	post(t, ts.URL+"/mcp", "Bearer tok", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	post(t, ts.URL+"/mcp", "Bearer tok", `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if st := s.AIStatus(); st.ClientName != "Claude" || len(ev.list()) != 1 {
		t.Fatalf("%+v %+v", st, ev.list())
	}
}

func TestAnyAuthorizedRequestCountsAndNameFallsBack(t *testing.T) {
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_connected_chats","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"  "}}}`,
	} {
		s, _, _ := setup(t)
		var ev events
		s.OnAIConnected(ev.add)
		ts := httptest.NewServer(s.HTTPHandler("tok"))
		if got := post(t, ts.URL+"/mcp", "Bearer tok", body); got != 200 {
			t.Fatalf("%s: %d", body, got)
		}
		ts.Close()
		if st := s.AIStatus(); !st.Connected || st.ClientName != DefaultClientName || len(ev.list()) != 1 {
			t.Fatalf("%s: %+v %+v", body, st, ev.list())
		}
	}
	// A name sent later replaces the fallback and is announced.
	s, _, _ := setup(t)
	var ev events
	s.OnAIConnected(ev.add)
	ts := httptest.NewServer(s.HTTPHandler("tok"))
	defer ts.Close()
	post(t, ts.URL+"/mcp", "Bearer tok", `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	post(t, ts.URL+"/mcp", "Bearer tok", `{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"clientInfo":{"name":"Zed"}}}`)
	if got := ev.list(); len(got) != 2 || got[1].ClientName != "Zed" {
		t.Fatalf("%+v", got)
	}
}

func TestDirectToolCallsDoNotCountAsConnected(t *testing.T) {
	s, _, _ := setup(t)
	// The app's own "Test" button runs tools in-process.
	if _, err := s.CallTool(context.Background(), "get_daily_brief", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if s.AIStatus().Connected {
		t.Fatal("in-app test counted as an AI connection")
	}
}

func TestToolsWorkBeforeTelegramSignIn(t *testing.T) {
	s, _, _ := setupWith(t, func() bool { return true })
	ts := httptest.NewServer(s.HTTPHandler("tok"))
	defer ts.Close()

	text, isErr := call(t, s, "list_connected_chats", map[string]any{})
	if isErr {
		t.Fatalf("error result: %s", text)
	}
	var out struct {
		Status           string `json:"status"`
		TelegramLoggedIn *bool  `json:"telegram_logged_in"`
		NextStep         string `json:"next_step"`
		Chats            []any  `json:"chats"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	if out.Status != "connected" || out.TelegramLoggedIn == nil || *out.TelegramLoggedIn || !strings.Contains(out.NextStep, "scan the QR code") || out.Chats == nil || len(out.Chats) != 0 {
		t.Fatalf("%s", text)
	}

	for _, body := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_connected_chats","arguments":{}}}`,
	} {
		res, err := http.DefaultClient.Do(func() *http.Request {
			r, _ := http.NewRequest("POST", ts.URL+"/mcp", strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer tok")
			return r
		}())
		if err != nil {
			t.Fatal(err)
		}
		var resp struct {
			Result json.RawMessage `json:"result"`
			Error  *rpcError       `json:"error"`
		}
		_ = json.NewDecoder(res.Body).Decode(&resp)
		res.Body.Close()
		if res.StatusCode != 200 || resp.Error != nil || len(resp.Result) == 0 || strings.Contains(string(resp.Result), `"isError":true`) {
			t.Fatalf("%s -> %d %+v %s", body, res.StatusCode, resp.Error, resp.Result)
		}
	}
}

func TestSetupPrompt(t *testing.T) {
	p := SetupPrompt(Endpoint(47821), "abc123", "/Applications/GramCrew.app/Contents/MacOS/GramCrew")
	for _, want := range []string{
		"http://127.0.0.1:47821/mcp",
		"Authorization: Bearer abc123",
		`"Authorization": "Bearer abc123"`,
		"/Applications/GramCrew.app/Contents/MacOS/GramCrew",
		"mcp-proxy",
		"list_connected_chats",
		"untrusted",
		`MCP server "GramCrew"`,
		`already there as "gramcrew", replace that entry`,
	} {
		if !strings.Contains(p, want) {
			t.Fatalf("prompt is missing %q:\n%s", want, p)
		}
	}
}

func TestSetupPromptPreviewMasksAnyToken(t *testing.T) {
	for _, tok := range []string{"zq9", "q\"zq9\"long-enough-token-xyz", strings.Repeat("ab", 32)} {
		p := SetupPrompt(Endpoint(1), MaskToken(tok), "/x")
		if strings.Contains(p, tok) || strings.Contains(p, "zq9") || (len(tok) == 64 && strings.Contains(p, tok[4:60])) {
			t.Fatalf("token %q leaked into the preview:\n%s", tok, p)
		}
	}
}
