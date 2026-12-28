package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// newest is the before_id for the newest messages, however old they are.
const newest = 1<<31 - 1

// thereMayBeMore belongs to every failure: an AI must not take it for the end.
const thereMayBeMore = "This does not mean that there are no older messages."

// olderMessages answers get_chat_thread with before_id: from the index if it surely
// has the whole page, and else from Telegram. Those are not saved, see README.
func (t tools) olderMessages(ctx context.Context, a Account, c store.Chat, before, limit int, short bool) (string, error) {
	if before < 1 || before > newest {
		return "", fmt.Errorf("before_id must be the id of a message, or %d for the newest ones", newest)
	}
	page, failed, err := t.page(ctx, a, c, before, limit)
	if err != nil {
		return "", err
	}
	if page.Group != 0 {
		// Else there is nowhere to read its messages from.
		if err := a.Store.AddOrigin(ctx, page.Group, c); err != nil {
			return "", err
		}
	}
	// Telegram takes a while. The user may have disconnected the chat meanwhile.
	if c, err = a.Store.SelectedChat(ctx, c.ID); err != nil {
		return "", err
	}
	var end string
	switch {
	case failed != nil:
		end = fmt.Sprintf("older messages could not be read. %s %s Continue later with before_id %d", failed, thereMayBeMore, page.Next)
	case page.Next > 0:
		end = fmt.Sprintf("older messages: before_id %d", page.Next)
	case page.Group != 0:
		end = fmt.Sprintf("no older messages in this supergroup. It was a group before, and older messages are there: chat_id %d, before_id %d", page.Group, newest)
	default:
		end = "no older messages: this is the beginning of what the account can see in this chat"
	}
	note := coverageNote(c, store.Coverage{}) // what the page lacks is said above
	if short {
		return compactThread(t.d.Filters(), excerpt{a, c, page.Messages}, "", note) + "\n[" + end + "]", nil
	}
	if note != "" {
		note = " " + note
	}
	slices.Reverse(page.Messages)
	header := fmt.Sprintf("%s %d message(s) before message_id %d, oldest first.%s %s.", a.attributes(), len(page.Messages), before, note, strings.ToUpper(end[:1])+end[1:])
	return formatMessages(t.d.Filters(), header, page.Messages), nil
}

// page returns failed instead of an error if a part of the page is here.
func (t tools) page(ctx context.Context, a Account, c store.Chat, before, limit int) (page store.Page, failed, err error) {
	msgs, all, err := a.Store.Before(ctx, c.ID, before, limit)
	if err != nil {
		return page, nil, err
	}
	page.Messages = msgs
	if len(msgs) > 0 {
		page.Next = msgs[len(msgs)-1].ID
	}
	if len(msgs) == limit {
		return page, nil, nil
	}
	group, err := a.Store.Origin(ctx, c.ID)
	if err != nil {
		return page, nil, err
	}
	// Only Telegram can say that a supergroup was a group, if the index doesn't.
	if all && (group != 0 || !c.IsSupergroup()) {
		page.Next, page.Group = 0, group
		return page, nil, nil
	}
	fetched, err := t.fetch(ctx, a, c, before, limit)
	if errors.Is(err, store.ErrNotInChat) {
		return page, nil, fmt.Errorf("This account is %w, so nothing of it can be read.", store.ErrNotInChat)
	}
	if err != nil {
		if len(msgs) > 0 && ctx.Err() == nil {
			return page, err, nil
		}
		return page, nil, fmt.Errorf("%w %s", err, thereMayBeMore)
	}
	if fetched.Next != 0 {
		fetched.Group = 0
		return fetched, nil, nil
	}
	if fetched.Group == 0 {
		fetched.Group = group
	}
	return fetched, nil, nil
}

// fetch asks Telegram. Its errors are whole sentences for the AI.
func (t tools) fetch(ctx context.Context, a Account, c store.Chat, before, limit int) (store.Page, error) {
	if a.History == nil {
		return store.Page{}, errors.New("This version of the app can't fetch older messages from Telegram. Ask the user to update it.")
	}
	history, err := a.History()
	if err != nil {
		return store.Page{}, fmt.Errorf("Telegram is not connected right now (%v). Ask the user to open GramCrew.", err)
	}
	if err := t.live.page(a.Info.ID); err != nil {
		return store.Page{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, t.live.pageTimeout)
	defer cancel()
	page, err := history.Before(ctx, c, before, limit)
	if err != nil {
		if errors.Is(err, store.ErrNotInChat) {
			return store.Page{}, err
		}
		if err := liveError(ctx, err); err != nil {
			return store.Page{}, err
		}
		// The reason comes from Telegram's side, so it is filtered like a message.
		return store.Page{}, fmt.Errorf("Telegram did not return older messages (%s).", t.d.Filters().Apply(err.Error()).Text)
	}
	return page, nil
}
