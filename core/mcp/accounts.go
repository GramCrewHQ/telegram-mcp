package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// Account is a point-in-time binding. A draft must always use the same
// account's store and gateway, even if the registry changes meanwhile.
type Account struct {
	Info        config.Account
	Store       *store.Store
	Drafter     func() (Drafter, error)
	Attachments func() (AttachmentReader, error)
	History     func() (HistoryReader, error)
	Status      string
	Lifetime    context.Context
	Acquire     func() (func(), error)
}

type AccountRef struct {
	ID       int64  `json:"account_id"`
	Alias    string `json:"account_alias"`
	Username string `json:"account_username"`
}

func (a Account) ref() AccountRef { return AccountRef{a.Info.ID, a.Info.Alias, a.Info.Username} }
func (a Account) attributes() string {
	return fmt.Sprintf(`account_id="%d" account_alias="%s" account_username="%s"`, a.Info.ID, escape(a.Info.Alias), escape(a.Info.Username))
}

type Identity struct {
	ID       int64  `json:"account_id"`
	Alias    string `json:"alias"`
	Username string `json:"username"`
}

func (a Account) identity() Identity { return Identity{a.Info.ID, a.Info.Alias, a.Info.Username} }

type AccountSummary struct {
	Identity
	DisplayName       string `json:"display_name"`
	Status            string `json:"status"`
	SelectedChatCount int    `json:"selected_chat_count"`
	UnreadTotal       int    `json:"unread_total"`
	SyncPaused        bool   `json:"sync_paused"`
}

func Summaries(ctx context.Context, list []Account) ([]AccountSummary, error) {
	out := make([]AccountSummary, 0, len(list))
	for _, a := range list {
		v := AccountSummary{Identity: a.identity(), DisplayName: a.Info.DisplayName, Status: a.Status, SyncPaused: a.Info.SyncPaused}
		if err := hold(ctx, a); err != nil {
			return nil, err
		}
		if a.Store == nil {
			out = append(out, v)
			continue
		}
		chats, err := a.Store.SelectedChats(ctx)
		if err != nil {
			return nil, err
		}
		v.SelectedChatCount = len(chats)
		for _, c := range chats {
			v.UnreadTotal += c.UnreadCount
		}
		out = append(out, v)
	}
	return out, nil
}

func (t tools) listAccounts(ctx context.Context, args json.RawMessage) (string, error) {
	if err := decode(args, &struct{}{}); err != nil {
		return "", err
	}
	list, err := Summaries(ctx, t.d.Accounts())
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(list)
	return string(b), err
}

// Calls hold their selected accounts through activity recording. Cancellation
// interrupts SQLite and Telegram together. Unrelated explicit calls continue.
type scopeKey struct{}
type callScope struct {
	cancel  context.CancelFunc
	release []func()
}

func hold(ctx context.Context, a Account) error {
	scope, _ := ctx.Value(scopeKey{}).(*callScope)
	if scope == nil || a.Acquire == nil {
		return nil
	}
	release, err := a.Acquire()
	if err != nil {
		return err
	}
	stop := context.AfterFunc(a.Lifetime, scope.cancel)
	scope.release = append(scope.release, func() { stop(); release() })
	return nil
}

// A present but empty or null account must never turn into automatic routing.
type selector string

func (s *selector) UnmarshalJSON(raw []byte) error {
	var v string
	if json.Unmarshal(raw, &v) != nil || strings.TrimSpace(v) == "" {
		return errors.New("account must be a non-empty string")
	}
	*s = selector(v)
	return nil
}

func accountError(key, msg string, list []Account) error {
	ids := make([]Identity, 0, len(list))
	for _, a := range list {
		ids = append(ids, a.identity())
	}
	b, _ := json.Marshal(map[string]any{"error": msg, key: ids})
	return errors.New(string(b))
}

func noteAccount(ctx context.Context, a Account) {
	if ci, ok := ctx.Value(callInfoKey{}).(*callInfo); ok {
		ci.accountID = strconv.FormatInt(a.Info.ID, 10)
		ci.alias = a.Info.Alias
	}
}

func (t tools) resolve(ctx context.Context, sel selector, chatID int64, unique bool) ([]Account, error) {
	if chatID == store.TelegramServiceNotificationsUserID {
		return nil, store.ErrServiceNotifications
	}
	var enabled, matches []Account
	for _, a := range t.d.Accounts() {
		if !a.Info.Enabled {
			continue
		}
		enabled = append(enabled, a)
		if sel == "" || a.Info.Matches(string(sel)) {
			matches = append(matches, a)
		}
	}
	if sel != "" {
		if len(matches) == 0 {
			return nil, accountError("available_accounts", "Unknown or disabled account. Choose an available account.", enabled)
		}
		if len(matches) > 1 {
			return nil, accountError("matching_accounts", "Ambiguous account. Pass an explicit account ID.", matches)
		}

	}
	for _, a := range matches {
		if a.Store == nil {
			return nil, accountError("matching_accounts", "Account index unavailable. Choose an explicit healthy account.", matches)
		}
		if err := hold(ctx, a); err != nil {
			return nil, err
		}
	}
	if sel != "" {
		noteAccount(ctx, matches[0])
	}
	if chatID == 0 && !unique {
		return matches, nil
	}
	var owners []Account
	for _, a := range matches {
		_, err := a.Store.SelectedChat(ctx, chatID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		owners = append(owners, a)
	}
	if len(owners) == 0 {
		return nil, fmt.Errorf("chat %d is not connected to GramCrew. Call list_connected_chats, or ask the user to connect it in the GramCrew app or with `gramcrew allow`", chatID)
	}
	if unique {
		if len(owners) > 1 {
			return nil, accountError("matching_accounts", "Multiple accounts have this chat. Ask the user and retry with an explicit account.", owners)
		}
		noteAccount(ctx, owners[0])
	}
	return owners, nil
}
