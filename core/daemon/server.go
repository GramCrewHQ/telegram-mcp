package daemon

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/mcp"
	"github.com/GramCrewHQ/telegram-mcp/core/safety"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// Backend is what an owner lets local programs see and change. It never
// hands out message text, sessions or keys.
type Backend interface {
	Accounts(ctx context.Context) ([]mcp.AccountSummary, error)
	// Chats lists every chat of one account, connected or not. account is an
	// ID, alias or @username; "" is the only enabled account.
	Chats(ctx context.Context, account string) (Chats, error)
	// SetSelected connects exactly these chats and switches sync rules off.
	SetSelected(ctx context.Context, account string, ids []int64) error
	Activity() []mcp.Activity
}

// FilterReporter is a Backend that can say what it hides from AI clients
// right now.
type FilterReporter interface{ Filters() safety.Filters }

// TokenSaverReporter is a Backend that can say whether AI clients get short
// text right now.
type TokenSaverReporter interface{ TokenSaver() bool }

// AttachmentReporter is a Backend that can say whether an AI may open photos and
// files right now.
type AttachmentReporter interface{ OpenAttachments() bool }

// RuleChanger is a Backend that can switch single sync rules.
type RuleChanger interface {
	ChangeRules(ctx context.Context, account string, c store.RuleChange) (store.SyncRules, error)
}

// Status describes the running owner.
type Status struct {
	Version     string               `json:"version"`
	PID         int                  `json:"pid"`
	StartedAt   time.Time            `json:"started_at"`
	MCPEndpoint string               `json:"mcp_endpoint"`
	Accounts    []mcp.AccountSummary `json:"accounts"`
	// Filters is nil when the owner is too old to filter anything.
	Filters *safety.Filters `json:"filters,omitempty"`
	// FilterKinds names the kinds of secrets that are hidden. It is nil when the
	// owner is too old to tell them apart.
	FilterKinds []string `json:"filter_kinds,omitzero"`
	// TokenSaver is nil when the owner is too old to have one.
	TokenSaver *bool `json:"token_saver,omitempty"`
	// OpenAttachments is nil when the owner is too old to keep files closed.
	OpenAttachments *bool `json:"open_attachments,omitempty"`
}

// Chats are one account's chats and the rules that decide which of them sync.
type Chats struct {
	Account mcp.Identity    `json:"account"`
	Rules   store.SyncRules `json:"rules"`
	Chats   []store.Chat    `json:"chats"`
	// NotListed is how many more chats Telegram has.
	NotListed int `json:"not_listed,omitempty"`
}

type health struct {
	Status  string `json:"status"`
	PID     int    `json:"pid"`
	Version string `json:"version"`
}

type selection struct {
	Selected []int64 `json:"selected"`
}

type failure struct {
	Error string `json:"error"`
}

const maxBody = 1 << 20

// handler serves the API. Nothing, not even which paths exist, is answered
// without the token.
func handler(info Info, o Options) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, health{"ok", info.PID, info.Version})
	})
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) {
		list, err := o.Backend.Accounts(r.Context())
		st := Status{Version: info.Version, PID: info.PID, StartedAt: info.StartedAt, MCPEndpoint: o.MCPEndpoint, Accounts: list}
		if r, ok := o.Backend.(FilterReporter); ok {
			f := r.Filters()
			st.Filters, st.FilterKinds = &f, f.Kinds().Names()
		}
		if r, ok := o.Backend.(TokenSaverReporter); ok {
			on := r.TokenSaver()
			st.TokenSaver = &on
		}
		if r, ok := o.Backend.(AttachmentReporter); ok {
			on := r.OpenAttachments()
			st.OpenAttachments = &on
		}
		answer(w, st, err)
	})
	mux.HandleFunc("GET /v1/accounts", func(w http.ResponseWriter, r *http.Request) {
		list, err := o.Backend.Accounts(r.Context())
		answer(w, list, err)
	})
	mux.HandleFunc("GET /v1/chats", func(w http.ResponseWriter, r *http.Request) {
		chats, err := o.Backend.Chats(r.Context(), r.URL.Query().Get("account"))
		answer(w, chats, err)
	})
	mux.HandleFunc("PUT /v1/chats", func(w http.ResponseWriter, r *http.Request) {
		var in selection
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
		dec.DisallowUnknownFields()
		// A missing list must not read as "disconnect everything".
		if err := dec.Decode(&in); err != nil || in.Selected == nil {
			reply(w, http.StatusBadRequest, failure{`expected {"selected":[chat ids]}`})
			return
		}
		answer(w, in, o.Backend.SetSelected(r.Context(), r.URL.Query().Get("account"), in.Selected))
	})
	if b, ok := o.Backend.(RuleChanger); ok {
		mux.HandleFunc("PATCH /v1/rules", func(w http.ResponseWriter, r *http.Request) {
			var in store.RuleChange
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&in); err != nil || dec.Decode(&struct{}{}) != io.EOF || in.Empty() {
				reply(w, http.StatusBadRequest, failure{`expected some of {"dms":true,"bots":true,"groups":true,"channels":true,"folders":{"folder id":true},"folder_channels":[folder ids]}`})
				return
			}
			rules, err := b.ChangeRules(r.Context(), r.URL.Query().Get("account"), in)
			answer(w, rules, err)
		})
	}
	mux.HandleFunc("GET /v1/activity", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, o.Backend.Activity())
	})
	var once sync.Once
	mux.HandleFunc("POST /v1/yield", func(w http.ResponseWriter, _ *http.Request) {
		if o.OnYield == nil {
			reply(w, http.StatusConflict, failure{"this GramCrew instance keeps running"})
			return
		}
		reply(w, http.StatusAccepted, struct{}{})
		go once.Do(o.OnYield) // it waits for this very request to finish
	})
	mux.Handle("/mcp", o.MCP(info.Token))

	want := []byte("Bearer " + info.Token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="gramcrew-daemon"`)
			reply(w, http.StatusUnauthorized, failure{"unauthorized"})
			return
		}
		if r.Header.Get("Origin") != "" { // browsers have no business here
			reply(w, http.StatusForbidden, failure{"forbidden origin"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func answer(w http.ResponseWriter, v any, err error) {
	if err != nil {
		reply(w, http.StatusUnprocessableEntity, failure{err.Error()})
		return
	}
	reply(w, http.StatusOK, v)
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
