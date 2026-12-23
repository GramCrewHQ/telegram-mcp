package mcp

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Brands GramCrew recognises in an AI client's name. Anything else is
// BrandOther and shown under the name the client gave.
const (
	BrandClaude   = "claude"
	BrandChatGPT  = "chatgpt"
	BrandGrokBot  = "grokbot"
	BrandGemini   = "gemini"
	BrandMuse     = "muse"
	BrandOpenClaw = "openclaw"
	BrandOther    = "other"
)

// BrandOf maps the name from initialize.clientInfo (e.g. "claude-ai",
// "claude-code", "openai-mcp") to one of the brands above.
func BrandOf(clientName string) string {
	n := strings.ToLower(clientName)
	switch {
	case strings.Contains(n, "claude"):
		return BrandClaude
	case strings.Contains(n, "chatgpt"), strings.Contains(n, "openai"), strings.Contains(n, "codex"):
		return BrandChatGPT
	case strings.Contains(n, "grok"):
		return BrandGrokBot
	case strings.Contains(n, "gemini"):
		return BrandGemini
	case strings.Contains(n, "muse"):
		return BrandMuse
	case strings.Contains(n, "openclaw"), strings.Contains(n, "clawd"):
		return BrandOpenClaw
	}
	return BrandOther
}

// Activity is one MCP tool call made by an AI client. It holds metadata only:
// never message text, search queries, draft text or tokens.
type Activity struct {
	AccountID    string `json:"account_id"`
	AccountAlias string `json:"account_alias"`
	ID           int64  `json:"id"`
	ClientName   string `json:"client_name"`
	Brand        string `json:"brand"`
	Tool         string `json:"tool"`
	Summary      string `json:"summary"`
	DurationMS   int64  `json:"duration_ms"`
	Status       string `json:"status"`    // "ok" or "error"
	Timestamp    string `json:"timestamp"` // RFC3339 with milliseconds, UTC
}

// Activity statuses.
const (
	StatusOK    = "ok"
	StatusError = "error"
)

// DefaultActivityCap is how many calls the log keeps (oldest drop first).
const DefaultActivityCap = 200

// ActivityLog is an in-memory ring buffer of recent tool calls.
type ActivityLog struct {
	mu     sync.Mutex
	buf    []Activity
	start  int // index of the oldest entry once the buffer is full
	nextID int64
	on     func(Activity)
}

// NewActivityLog keeps the last capacity entries (DefaultActivityCap if <= 0).
func NewActivityLog(capacity int) *ActivityLog {
	if capacity <= 0 {
		capacity = DefaultActivityCap
	}
	return &ActivityLog{buf: make([]Activity, 0, capacity)}
}

// OnAdd registers fn, called (outside the lock) for every new entry.
func (l *ActivityLog) OnAdd(fn func(Activity)) {
	l.mu.Lock()
	l.on = fn
	l.mu.Unlock()
}

// Add stores a (assigning its ID) and returns the stored entry.
func (l *ActivityLog) Add(a Activity) Activity {
	l.mu.Lock()
	l.nextID++
	a.ID = l.nextID
	if len(l.buf) < cap(l.buf) {
		l.buf = append(l.buf, a)
	} else {
		l.buf[l.start] = a
		l.start = (l.start + 1) % len(l.buf)
	}
	fn := l.on
	l.mu.Unlock()
	if fn != nil {
		fn(a)
	}
	return a
}

// List returns every entry, newest first. Never nil.
func (l *ActivityLog) List() []Activity {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Activity, 0, len(l.buf))
	for i := len(l.buf) - 1; i >= 0; i-- {
		out = append(out, l.buf[(l.start+i)%len(l.buf)])
	}
	return out
}

// Clear drops every entry (IDs keep counting up).
func (l *ActivityLog) Clear() {
	l.mu.Lock()
	l.buf = l.buf[:0]
	l.start = 0
	l.mu.Unlock()
}

// callInfo travels with an authorised HTTP request: who is calling, and the
// summary the tool handler writes for the activity log.
type callInfo struct {
	accountID, alias string

	client  string
	summary string
}

type callInfoKey struct{}

// clientName is the name of the AI app behind a call, "" for a call from
// inside GramCrew.
func clientName(ctx context.Context) string {
	if ci, ok := ctx.Value(callInfoKey{}).(*callInfo); ok {
		return ci.client
	}
	return ""
}

func withCallInfo(ctx context.Context, client string) (context.Context, *callInfo) {
	ci := &callInfo{client: client, accountID: "all", alias: "all"}
	return context.WithValue(ctx, callInfoKey{}, ci), ci
}

// noteSummary lets a tool describe what it did in plain words ("Saved draft
// for Maya Chen"). Only titles and counts belong here, never message text.
func noteSummary(ctx context.Context, format string, args ...any) {
	if ci, ok := ctx.Value(callInfoKey{}).(*callInfo); ok {
		ci.summary = fmt.Sprintf(format, args...)
	}
}

// defaultSummaries describe a call whose handler stopped before saying more.
var defaultSummaries = map[string]string{
	"list_connected_chats": "Listed connected chats",
	"get_chat_thread":      "Read a chat",
	"search_messages":      "Searched messages",
	"draft_reply":          "Saved a draft",
	"get_daily_brief":      "Built the daily brief",
	"read_attachment":      "Opened a file",
}

// failedSummaries describe a call that returned an error; a handler's note
// (written as it went) never stands in for a result that did not happen.
var failedSummaries = map[string]string{
	"list_connected_chats": "Couldn’t list chats",
	"get_chat_thread":      "Couldn’t read a chat",
	"search_messages":      "Search failed",
	"draft_reply":          "Draft not saved",
	"get_daily_brief":      "Couldn’t build the daily brief",
	"read_attachment":      "Couldn’t open a file",
}

func summaryFor(tool, noted string, failed bool) string {
	if failed {
		if s, ok := failedSummaries[tool]; ok {
			return s
		}
		return "Called " + tool + " (failed)"
	}
	if noted != "" {
		return noted
	}
	if s, ok := defaultSummaries[tool]; ok {
		return s
	}
	return "Called " + tool
}

func timestamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z07:00") }

// Forget removes one account's activity while preserving the ring order.
func (l *ActivityLog) Forget(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	next := make([]Activity, 0, cap(l.buf))
	for i := range l.buf {
		a := l.buf[(l.start+i)%len(l.buf)]
		if a.AccountID != id {
			next = append(next, a)
		}
	}
	l.buf = next
	l.start = 0
}
