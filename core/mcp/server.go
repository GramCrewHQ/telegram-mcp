// Package mcp implements GramCrew's local MCP server: JSON-RPC 2.0 over
// Streamable HTTP on 127.0.0.1 (Bearer-protected) plus a stdio proxy for
// clients that only launch local commands.
package mcp

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/GramCrewHQ/telegram-mcp/core/attach"
)

// Protocol versions we speak, newest first.
var protocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// ToolDef is the MCP tool metadata.
type ToolDef struct {
	Name        string           `json:"name"`
	Title       string           `json:"title,omitempty"`
	Description string           `json:"description"`
	InputSchema json.RawMessage  `json:"inputSchema"`
	Annotations *ToolAnnotations `json:"annotations,omitempty"`
	Meta        map[string]any   `json:"_meta,omitempty"` // for one client only, such as the status texts of ChatGPT
}

// ToolAnnotations tell a client what a tool does, so that it knows when to ask the user.
// A hint that is nil is left out, and the client then assumes the worst.
type ToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    *bool  `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool  `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool  `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool  `json:"openWorldHint,omitempty"`
}

// Handler runs a tool. Errors become isError results visible to the model.
type Handler func(ctx context.Context, args json.RawMessage) ([]attach.Content, error)

// textTool is a Handler that answers with one text.
func textTool(run func(ctx context.Context, args json.RawMessage) (string, error)) Handler {
	return func(ctx context.Context, args json.RawMessage) ([]attach.Content, error) {
		text, err := run(ctx, args)
		return []attach.Content{attach.Text(text)}, err
	}
}

// DefaultClientName is shown when the AI client doesn't introduce itself.
const DefaultClientName = "AI Client"

// MaxClientNameRunes caps a client-supplied name before it reaches the UI.
const MaxClientNameRunes = 40

// AIStatus is what GramCrew knows about the AI clients using the endpoint.
// Only requests carrying the local bearer token count.
type AIStatus struct {
	Connected  bool   `json:"connected"`
	ClientName string `json:"client_name,omitempty"`  // the client heard from last
	Brand      string `json:"brand,omitempty"`        // BrandOf(ClientName)
	LastSeenAt string `json:"last_seen_at,omitempty"` // RFC3339
}

// AIClient is one AI that reached the endpoint.
type AIClient struct {
	Name       string `json:"name"`
	Brand      string `json:"brand"`
	LastSeenAt string `json:"last_seen_at"` // RFC3339
	Calls      int    `json:"calls"`        // tool calls since launch
}

// maxClients bounds the client list (and the session table) in memory.
const maxClients = 16

// SessionHeader carries the Streamable HTTP session id, which ties tool
// calls to the client that sent initialize.
const SessionHeader = "Mcp-Session-Id"

// Server dispatches JSON-RPC requests.
type Server struct {
	Name         string
	Title        string // shown to the user instead of Name (MCP 2025-06-18)
	Version      string
	Instructions string
	tools        []ToolDef
	handlers     map[string]Handler
	now          func() time.Time
	compact      *compactForm // nil: there is only the full form
	live         *liveCalls   // nil: no tool asks Telegram

	mu       sync.Mutex
	ai       AIStatus
	clients  []AIClient // every AI seen since launch, most recent first
	onAI     func(AIStatus)
	sessions map[string]string // session id -> client name
	order    []string          // session ids, oldest first
	activity *ActivityLog

	// Tool calls hold callMu for reading and run under the current account's
	// context; Reset cancels it and takes the write lock (see Reset).
	callMu    sync.RWMutex
	genMu     sync.Mutex
	genCtx    context.Context
	genCancel context.CancelFunc
}

// NewServer validates that every tool has exactly one handler.
func NewServer(name, version, instructions string, defs []ToolDef, handlers map[string]Handler) (*Server, error) {
	if len(defs) != len(handlers) {
		return nil, fmt.Errorf("mcp: %d tool definitions but %d handlers", len(defs), len(handlers))
	}
	for _, d := range defs {
		if handlers[d.Name] == nil {
			return nil, fmt.Errorf("mcp: tool %q has no handler", d.Name)
		}
	}
	genCtx, genCancel := context.WithCancel(context.Background())
	return &Server{
		Name: name, Version: version, Instructions: instructions, tools: defs, handlers: handlers, now: time.Now,
		sessions: map[string]string{}, activity: NewActivityLog(DefaultActivityCap),
		genCtx: genCtx, genCancel: genCancel,
	}, nil
}

// Reset separates two accounts (sign-out): it cancels every running tool
// call, waits for them to finish, then runs wipe while new calls wait, and
// clears the activity log. Nothing a call for the old account does can land
// after the wipe.
func (s *Server) Reset(wipe func()) {
	s.genMu.Lock()
	s.genCancel() // running calls (and any that start before the lock) fail fast
	s.genMu.Unlock()
	s.callMu.Lock()
	defer s.callMu.Unlock()
	s.genMu.Lock()
	s.genCtx, s.genCancel = context.WithCancel(context.Background())
	s.genMu.Unlock()
	if wipe != nil {
		wipe()
	}
	s.activity.Clear()
	if s.live != nil {
		s.live.forget(func(int64) bool { return true })
	}
}

// ForgetAccount drops what is kept in memory about one account: its activity,
// and the drafts and files of the last minutes. Its calls must have ended.
func (s *Server) ForgetAccount(id int64) {
	s.activity.Forget(strconv.FormatInt(id, 10))
	if s.live != nil {
		s.live.forget(func(account int64) bool { return account == id })
	}
}

// accountCtx ties ctx to the current account: Reset cancels it.
func (s *Server) accountCtx(ctx context.Context) (context.Context, func()) {
	s.genMu.Lock()
	gen := s.genCtx
	s.genMu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(gen, cancel)
	scope := &callScope{cancel: cancel}
	return context.WithValue(ctx, scopeKey{}, scope), func() {
		stop()
		cancel()
		for _, release := range scope.release {
			release()
		}
	}
}

// Activity is the log of tool calls made by AI clients over HTTP.
func (s *Server) Activity() *ActivityLog { return s.activity }

// OnAIConnected registers fn, called (outside the lock) when an AI client
// first reaches the endpoint or introduces itself under a new name.
func (s *Server) OnAIConnected(fn func(AIStatus)) {
	s.mu.Lock()
	s.onAI = fn
	s.mu.Unlock()
}

// AIStatus returns the latest authenticated client activity.
func (s *Server) AIStatus() AIStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ai
}

// AIClients lists every AI client heard from since launch, most recent
// first (one entry per name). Never nil.
func (s *Server) AIClients() []AIClient {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]AIClient{}, s.clients...)
}

func (s *Server) clock() time.Time {
	if s.now == nil {
		return time.Now()
	}
	return s.now()
}

// touchClientLocked moves name to the front of the client list.
func (s *Server) touchClientLocked(name, seen string, call bool) {
	c := AIClient{Name: name, Brand: BrandOf(name)}
	for i, old := range s.clients {
		if old.Name == name {
			c = old
			s.clients = append(s.clients[:i], s.clients[i+1:]...)
			break
		}
	}
	c.LastSeenAt = seen
	if call {
		c.Calls++
	}
	s.clients = append([]AIClient{c}, s.clients...)
	if len(s.clients) > maxClients {
		s.clients = s.clients[:maxClients]
	}
}

// rememberSession ties a session id to the client that opened it.
func (s *Server) rememberSession(id, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[id]; !ok {
		s.order = append(s.order, id)
	}
	s.sessions[id] = name
	for len(s.order) > maxClients*4 {
		delete(s.sessions, s.order[0])
		s.order = s.order[1:]
	}
}

// clientFor names the AI behind a request: the client of its session, else
// the only AI known; with several, an unknown session stays anonymous rather
// than being pinned on whichever spoke last.
func (s *Server) clientFor(session string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clientForLocked(session)
}

func (s *Server) clientForLocked(session string) string {
	if n, ok := s.sessions[session]; ok && session != "" {
		return n
	}
	if len(s.clients) == 1 {
		return s.clients[0].Name
	}
	return DefaultClientName
}

// cleanClientName makes a client-supplied name safe to show: no control
// characters, single spaces, at most MaxClientNameRunes. "" if nothing is left.
func cleanClientName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, name)
	name = strings.Join(strings.Fields(name), " ")
	if r := []rune(name); len(r) > MaxClientNameRunes {
		name = strings.TrimSpace(string(r[:MaxClientNameRunes]))
	}
	return name
}

// seen records an authenticated JSON-RPC message from an AI client. session
// is the request's Mcp-Session-Id ("" if none) and names the client when
// the message itself does not.
func (s *Server) seen(body []byte, session string) {
	var msg struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
		Params  struct {
			ClientInfo struct {
				Name string `json:"name"`
			} `json:"clientInfo"`
		} `json:"params"`
	}
	if json.Unmarshal(body, &msg) != nil || msg.JSONRPC != "2.0" || msg.Method == "" {
		return
	}
	name := ""
	if msg.Method == "initialize" {
		name = cleanClientName(msg.Params.ClientInfo.Name)
	}
	s.mu.Lock()
	if name == "" {
		name = s.clientForLocked(session)
	}
	prev := s.ai
	s.ai.Connected = true
	s.ai.LastSeenAt = s.clock().UTC().Format(time.RFC3339)
	s.ai.ClientName = name
	s.ai.Brand = BrandOf(s.ai.ClientName)
	s.touchClientLocked(s.ai.ClientName, s.ai.LastSeenAt, false)
	cur, fn := s.ai, s.onAI
	s.mu.Unlock()
	if fn != nil && (!prev.Connected || prev.ClientName != cur.ClientName) {
		fn(cur)
	}
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// JSON-RPC error codes.
const (
	codeParse          = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
)

func errResp(id json.RawMessage, code int, msg string) []byte {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	b, _ := json.Marshal(response{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg}})
	return b
}

// Handle processes one JSON-RPC message. It returns nil for notifications.
func (s *Server) Handle(ctx context.Context, body []byte) []byte {
	trimmed := strings.TrimSpace(string(body))
	if strings.HasPrefix(trimmed, "[") {
		return errResp(nil, codeInvalidRequest, "batch requests are not supported")
	}
	var req request
	if err := json.Unmarshal(body, &req); err != nil {
		return errResp(nil, codeParse, "parse error")
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		return errResp(req.ID, codeInvalidRequest, "invalid request")
	}
	if len(req.ID) == 0 { // notification
		return nil
	}
	result, rerr := s.dispatch(ctx, req)
	if rerr != nil {
		return errResp(req.ID, rerr.Code, rerr.Message)
	}
	b, _ := json.Marshal(response{JSONRPC: "2.0", ID: req.ID, Result: result})
	return b
}

type toolResult struct {
	Content []attach.Content `json:"content"`
	IsError bool             `json:"isError"`
}

func (s *Server) dispatch(ctx context.Context, req request) (any, *rpcError) {
	instructions, defs := s.Instructions, s.tools
	if s.compact.wants(ctx) {
		instructions, defs = s.compact.instructions, s.compact.tools
		ctx = context.WithValue(ctx, compactKey{}, true)
	}
	switch req.Method {
	case "initialize":
		info := map[string]any{"name": s.Name, "version": s.Version}
		if s.Title != "" {
			info["title"] = s.Title
		}
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		v := protocolVersions[0]
		if slices.Contains(protocolVersions, p.ProtocolVersion) {
			v = p.ProtocolVersion
		}
		return map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      info,
			"instructions":    instructions,
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": defs}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &rpcError{codeInvalidParams, "invalid params"}
		}
		h := s.handlers[p.Name]
		if h == nil {
			return nil, &rpcError{codeInvalidParams, "unknown tool: " + p.Name}
		}
		if len(p.Arguments) == 0 || string(p.Arguments) == "null" {
			p.Arguments = json.RawMessage("{}")
		}
		s.callMu.RLock()
		defer s.callMu.RUnlock()
		ctx, done := s.accountCtx(ctx)
		defer done()
		ci, _ := ctx.Value(callInfoKey{}).(*callInfo)
		start := s.clock()
		content, err := h(ctx, p.Arguments)
		if ci != nil { // an AI client over HTTP (in-app checks are not logged)
			s.record(ci, p.Name, start, err)
		}
		if err != nil {
			return toolResult{Content: []attach.Content{attach.Text(err.Error())}, IsError: true}, nil
		}
		return toolResult{Content: content}, nil
	}
	return nil, &rpcError{codeMethodNotFound, "method not found: " + req.Method}
}

// record adds a finished tool call to the activity log.
func (s *Server) record(ci *callInfo, tool string, start time.Time, err error) {
	end := s.clock()
	status := StatusOK
	if err != nil {
		status = StatusError
	}
	s.mu.Lock()
	s.touchClientLocked(ci.client, end.UTC().Format(time.RFC3339), true)
	s.mu.Unlock()
	s.activity.Add(Activity{
		AccountID: ci.accountID, AccountAlias: ci.alias, ClientName: ci.client,
		Brand:      BrandOf(ci.client),
		Tool:       tool,
		Summary:    summaryFor(tool, ci.summary, err != nil),
		DurationMS: end.Sub(start).Milliseconds(),
		Status:     status,
		Timestamp:  timestamp(end),
	})
}

// CallTool runs a tool directly in-process; it is not logged as AI activity.
// It returns the text of the result, without any file, and always in full: the
// token saver is for AI clients only.
func (s *Server) CallTool(ctx context.Context, name string, args json.RawMessage) (string, error) {
	h := s.handlers[name]
	if h == nil {
		return "", fmt.Errorf("unknown tool %q", name)
	}
	s.callMu.RLock()
	defer s.callMu.RUnlock()
	ctx, done := s.accountCtx(ctx)
	defer done()
	content, err := h(ctx, args)
	if err != nil {
		return "", err
	}
	var texts []string
	for _, c := range content {
		if c.Type == "text" {
			texts = append(texts, c.Text)
		}
	}
	return strings.Join(texts, "\n"), nil
}

const maxBody = 1 << 20

// HTTPHandler serves Streamable HTTP at /mcp with Bearer auth.
func (s *Server) HTTPHandler(token string) http.Handler {
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		localStatus := r.URL.Path == "/accounts" && r.Method == http.MethodGet && s.handlers["list_accounts"] != nil
		if r.URL.Path != "/mcp" && !localStatus {
			http.NotFound(w, r)
			return
		}
		// DNS-rebinding protection: browsers always send Origin; only allow
		// our own loopback origin.
		if o := r.Header.Get("Origin"); o != "" && !loopbackOrigin(o) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		if token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="gramcrew"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		// Same authorization as MCP. Local CLI status is not an AI handshake.
		if localStatus {
			text, err := s.CallTool(r.Context(), "list_accounts", json.RawMessage("{}"))
			if err != nil {
				http.Error(w, "account status unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = io.WriteString(w, text)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		chosen, err := choosing(r.Context(), r.Header.Get(TokenSaverHeader))
		if err == nil {
			chosen, err = closing(chosen, r.Header.Get(OpenAttachmentsHeader))
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		if err != nil || len(body) > maxBody {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		session := r.Header.Get(SessionHeader)
		if isInitialize(body) {
			// A new session per initialize, so tool calls name the right AI
			// when several are connected (clients echo it on every request).
			session = newSessionID()
			w.Header().Set(SessionHeader, session)
			s.rememberSession(session, clientNameOf(body))
		}
		s.seen(body, session)
		ctx, _ := withCallInfo(chosen, s.clientFor(session))
		resp := s.Handle(ctx, body)
		if resp == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(resp)
	})
}

func isInitialize(body []byte) bool {
	var m struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
	}
	return json.Unmarshal(body, &m) == nil && m.JSONRPC == "2.0" && m.Method == "initialize"
}

func clientNameOf(body []byte) string {
	var m struct {
		Params struct {
			ClientInfo struct {
				Name string `json:"name"`
			} `json:"clientInfo"`
		} `json:"params"`
	}
	_ = json.Unmarshal(body, &m)
	if n := cleanClientName(m.Params.ClientInfo.Name); n != "" {
		return n
	}
	return DefaultClientName
}

func newSessionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func loopbackOrigin(o string) bool {
	u, err := url.Parse(o)
	if err != nil {
		return false
	}
	h := u.Hostname()
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

// ErrPortInUse means another program already listens on the MCP port.
var ErrPortInUse = errors.New("the local MCP port is already in use")

// Listen binds 127.0.0.1:port only.
func Listen(port int) (net.Listener, error) {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, fmt.Errorf("%w (%d): %v", ErrPortInUse, port, err)
	}
	return ln, nil
}

// Serve runs the HTTP server on ln until ctx is done and the requests in
// progress have finished (at most two seconds later).
func Serve(ctx context.Context, ln net.Listener, h http.Handler) error {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if srv.Shutdown(sctx) != nil {
			_ = srv.Close()
		}
	}()
	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		<-drained
		return nil
	}
	return err
}

// Endpoint returns the URL clients connect to.
func Endpoint(port int) string { return fmt.Sprintf("http://127.0.0.1:%d/mcp", port) }
