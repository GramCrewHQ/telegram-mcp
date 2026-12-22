package mtproto

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// Backfill is how far back the first sync of a newly allowlisted chat goes.
const Backfill = 7 * 24 * time.Hour

// API is what the sync engine needs from Telegram (Gateway in production).
type API interface {
	Dialogs(ctx context.Context, max int) ([]store.Chat, error)
	History(ctx context.Context, c store.Chat, minID int, since time.Time, max int) ([]store.Message, int, error)
	State(ctx context.Context) (UpdState, error)
	Difference(ctx context.Context, st UpdState) ([]store.Message, UpdState, error)
}

// ErrStopped ends a sync round cut short by a pause; it is not a failure.
var ErrStopped = errors.New("sync paused")

// Syncer copies the chats the sync rules allow into the local index. With
// nothing allowed it never asks Telegram for any message.
type Syncer struct {
	API        API
	Store      *store.Store
	Now        func() time.Time
	MaxDialogs int // chat list size shown on the allowlist screen
	MaxPerChat int // per-chat cap per sync round
	// Lookback is how far the first sync of a chat goes back, read at every
	// round (Backfill if nil or 0).
	Lookback func() time.Duration
	// Progress, if set, is told how many allowlisted chats of this round
	// are done (called before the first and after every chat).
	Progress func(done, total int)
	// Stop, if set, ends the round before the next chat (sync paused).
	Stop func() bool
}

// NewSyncer returns a Syncer with production limits.
func NewSyncer(api API, st *store.Store) *Syncer {
	return &Syncer{API: api, Store: st, Now: time.Now, MaxDialogs: 300, MaxPerChat: 1000}
}

// RefreshDialogs refreshes chat titles, unread counters and the id of each
// chat's newest message (not the messages).
func (s *Syncer) RefreshDialogs(ctx context.Context) (int, error) {
	chats, err := s.API.Dialogs(ctx, s.MaxDialogs)
	if err != nil {
		return 0, fmt.Errorf("load chat list: %w", err)
	}
	return len(chats), s.Store.UpsertChats(ctx, chats)
}

// SyncSelected pulls new messages of the allowed chats, one chat at a time
// through the rate limiter. Only the chats in store.BackfillPlan are asked
// for (every chat picked by hand, the most recently active rule-matched
// ones): a broad rule never turns into hundreds of history requests, and
// the other rule-matched chats keep the messages pushed live.
//
// A chat whose newest message is already here (see upToDate) costs no
// request, so RefreshDialogs must run first in the same round.
func (s *Syncer) SyncSelected(ctx context.Context) (int, error) {
	look := Backfill
	if s.Lookback != nil {
		if d := s.Lookback(); d > 0 {
			look = d
		}
	}
	// A window changed after this line is noticed here at the next round.
	if err := s.Store.UseWindow(ctx, look); err != nil {
		return 0, err
	}
	// Before the cursors: an answer that belongs to cursors reset meanwhile is
	// then refused (store.ErrIndexReset).
	resets, err := s.Store.Resets(ctx)
	if err != nil {
		return 0, err
	}
	selected, err := s.Store.SelectedChats(ctx)
	if err != nil {
		return 0, err
	}
	chats := store.BackfillPlan(selected)
	total := 0
	since := s.Now().Add(-look)
	progress := func(done int) {
		if s.Progress != nil {
			s.Progress(done, len(chats))
		}
	}
	progress(0)
	for i, c := range chats {
		if s.stopped() {
			return total, ErrStopped
		}
		// Switched off since the round started: don't ask Telegram for it.
		if _, err := s.Store.SelectedChat(ctx, c.ID); errors.Is(err, store.ErrNotFound) {
			progress(i + 1)
			continue
		} else if err != nil {
			return total, err
		}
		cursor, err := s.Store.Cursor(ctx, c.ID)
		if err != nil {
			return total, err
		}
		if upToDate(c, cursor) {
			progress(i + 1)
			continue
		}
		msgs, top, err := s.API.History(ctx, c, cursor, since, s.MaxPerChat)
		if err != nil {
			return total, fmt.Errorf("sync %d: %w", c.ID, err)
		}
		n, err := s.Store.SaveHistory(ctx, resets, c.ID, cursor, msgs, top)
		if err != nil {
			return total, err
		}
		total += n
		progress(i + 1)
	}
	return total, nil
}

// upToDate reports whether the latest chat list shows nothing newer than the
// cursor. Only history requests move the cursor (live messages do not), so
// everything up to it was asked for (at most MaxPerChat a round). Without a cursor (never synced) or a newest
// message id (the chat is not in the list, e.g. past MaxDialogs) the chat has
// to be asked.
func upToDate(c store.Chat, cursor int) bool {
	return cursor > 0 && c.TopMsgID > 0 && c.TopMsgID <= cursor
}

const metaUpdState = "updates.state"

// CatchUp recovers missed private/group messages via updates.getDifference
// (after sleep or a reconnect), then tops up the allowlisted chats the chat
// list shows news for (this also covers channels, which getDifference does
// not include).
func (s *Syncer) CatchUp(ctx context.Context) (int, error) {
	raw, err := s.Store.Meta(ctx, metaUpdState)
	if err != nil {
		return 0, err
	}
	if s.stopped() {
		return 0, ErrStopped
	}
	total := 0
	if raw == "" {
		st, err := s.API.State(ctx)
		if err != nil {
			return 0, err
		}
		if err := s.saveState(ctx, st); err != nil {
			return 0, err
		}
	} else {
		var st UpdState
		if err := json.Unmarshal([]byte(raw), &st); err != nil {
			return 0, fmt.Errorf("corrupt update state: %w", err)
		}
		msgs, next, err := s.API.Difference(ctx, st)
		if err != nil {
			return 0, err
		}
		n, err := s.Store.InsertMessages(ctx, msgs) // drops non-allowlisted chats
		if err != nil {
			return 0, err
		}
		total += n
		if err := s.saveState(ctx, next); err != nil {
			return total, err
		}
	}
	n, err := s.SyncSelected(ctx)
	return total + n, err
}

func (s *Syncer) stopped() bool { return s.Stop != nil && s.Stop() }

func (s *Syncer) saveState(ctx context.Context, st UpdState) error {
	b, _ := json.Marshal(st)
	return s.Store.SetMeta(ctx, metaUpdState, string(b))
}

// WakeDetector reports when the wall clock jumped (the Mac slept).
type WakeDetector struct {
	Gap  time.Duration
	last time.Time
}

// Tick returns true if more than Gap passed since the previous tick. The
// monotonic reading is stripped on purpose: on macOS it stops while asleep.
func (w *WakeDetector) Tick(now time.Time) bool {
	now = now.Round(0)
	woke := !w.last.IsZero() && now.Sub(w.last) > w.Gap
	w.last = now
	return woke
}
