package mtproto

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/gotd/td/tgerr"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// Backfill is how far back the first sync of a newly allowlisted chat goes.
const Backfill = 7 * 24 * time.Hour

// API is what the sync engine needs from Telegram (Gateway in production).
type API interface {
	Dialogs(ctx context.Context, limit int) (store.ChatList, error)
	Lookup(ctx context.Context, chats []store.Chat) (Found, error)
	Origins(ctx context.Context, chats []store.Chat) (moved map[int64]int64, open []int64, err error)
	History(ctx context.Context, c store.Chat, minID, before int, since time.Time, max int) (store.Part, error)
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
	MaxDialogs int // how many chats every round reads
	// MaxAllDialogs is how many chats are read once a day, so that those with
	// no recent message are listed and found in folders too. 0: never.
	MaxAllDialogs int
	MaxPerChat    int // per-chat cap per sync round
	// Lookback is how far the first sync of a chat goes back, read at every
	// round (Backfill if nil or 0).
	Lookback func() time.Duration
	// Progress, if set, is told how many allowlisted chats of this round
	// are done (called before the first and after every chat).
	Progress func(done, total int)
	// Stop, if set, ends the round before the next chat (sync paused).
	Stop func() bool

	mu      sync.Mutex
	longDue time.Time           // when MaxAllDialogs are read next
	checked map[int64]time.Time // see missing
	// undecided are chats past the end of the list that Telegram has not said
	// anything about. What is saved of them, such as the kind, may be wrong.
	undecided map[int64]bool
	// held are the supergroups of store.ChatList.Held, and maybeOld the groups that
	// one of them may have been, see settle.
	held     []int64
	maybeOld map[int64]bool
	left     map[int64]bool // since the chat list was asked for, see Forget
}

// NewSyncer returns a Syncer with production limits.
func NewSyncer(api API, st *store.Store) *Syncer {
	return &Syncer{API: api, Store: st, Now: time.Now, MaxDialogs: recentDialogs, MaxAllDialogs: 2000, MaxPerChat: 1000}
}

const (
	longListEvery = 24 * time.Hour
	longListRetry = time.Hour
	// checkEvery is how often a group that is not among the recent chats is
	// looked up: the user may have left it.
	checkEvery = time.Hour
	// maxPosts is the cap for a channel that a rule matched, until it is up to date:
	// they post a lot, and nobody chose this one.
	maxPosts = 200
)

// RefreshDialogs refreshes chat titles, unread counters and the id of each
// chat's newest message (not the messages). It also finds out which groups got
// a new id and which ones the user is no longer in.
func (s *Syncer) RefreshDialogs(ctx context.Context) (int, error) {
	// Read before the list: a chat that a live message adds meanwhile is not
	// one that the list leaves out.
	known, err := s.Store.ListChats(ctx)
	if err != nil {
		return 0, err
	}
	moved, err := s.Store.Moved(ctx)
	if err != nil {
		return 0, err
	}
	limit, now := s.MaxDialogs, s.Now()
	s.mu.Lock()
	s.left = map[int64]bool{}
	long := s.MaxAllDialogs > limit && !now.Before(s.longDue)
	if long {
		limit, s.longDue = s.MaxAllDialogs, now.Add(longListRetry)
	}
	s.mu.Unlock()
	list, err := s.API.Dialogs(ctx, limit)
	if err != nil {
		return 0, fmt.Errorf("load chat list: %w", err)
	}
	if !long && s.MaxAllDialogs > limit && !list.Complete {
		list.NotListed = nil // the long list knows better
	}
	if list.Complete {
		// The user left a supergroup before it was ever listed: what is here of
		// it from before the upgrade goes, too.
		for _, id := range moved {
			is := func(c store.Chat) bool { return c.ID == id }
			if !slices.ContainsFunc(known, is) && !slices.ContainsFunc(list.Chats, is) {
				list.Gone = append(list.Gone, id)
			}
		}
	}
	ask, err := s.missing(ctx, known, list, now)
	if err != nil {
		return 0, err
	}
	var found Found
	if len(ask) > 0 {
		if found, err = s.API.Lookup(ctx, ask); err != nil {
			return 0, fmt.Errorf("look up chats: %w", err)
		}
		if list.Moved == nil {
			list.Moved = map[int64]int64{}
		}
		maps.Copy(list.Moved, found.Moved)
		list.Kinds = found.Kinds
		list.Gone = append(list.Gone, found.Gone...)
		if list.Complete { // neither the list nor Telegram's answer has them
			list.Gone = append(list.Gone, found.Unsure...)
		}
	}
	maybeOld, err := s.hold(ctx, known, &list)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list.Chats = slices.DeleteFunc(list.Chats, func(c store.Chat) bool { return s.left[c.ID] })
	if err := s.Store.SaveChatList(ctx, list); err != nil {
		return 0, err
	}
	s.held, s.maybeOld = list.Held, maybeOld
	if s.undecided == nil {
		s.undecided = map[int64]bool{}
	}
	for _, c := range slices.Concat(list.Chats, ask) {
		delete(s.undecided, c.ID)
	}
	for _, id := range slices.Concat(found.Unsure, found.Unasked) {
		s.undecided[id] = true
	}
	if long {
		s.longDue = now.Add(longListEvery)
	}
	for _, c := range ask {
		if !slices.Contains(found.Unasked, c.ID) {
			s.checked[c.ID] = now
		}
	}
	return len(list.Chats), nil
}

// hold finds out which groups the supergroups that are new here were, if the
// upgrade of a group that the list lacks would matter. Until Telegram has said so,
// no rule opens them. Returns the groups that they may have been.
func (s *Syncer) hold(ctx context.Context, known []store.Chat, list *store.ChatList) (map[int64]bool, error) {
	rules, err := s.Store.SyncRules(ctx)
	if err != nil {
		return nil, err
	}
	moved, err := s.Store.Moved(ctx)
	if err != nil {
		return nil, err
	}
	maps.Copy(moved, list.Moved)
	here, was, target := map[int64]bool{}, map[int64]bool{}, map[int64]bool{}
	var basic []int64
	for _, c := range known {
		if store.IsBasicGroup(c.ID) {
			basic = append(basic, c.ID)
		}
	}
	for _, c := range list.Chats {
		here[c.ID] = true
	}
	for _, id := range moved {
		target[id] = true
	}
	for _, c := range slices.Concat(known, list.Chats) {
		if c.Held || !store.IsBasicGroup(c.ID) && c.Kind == store.KindGroup {
			list.Released = append(list.Released, c.ID)
		}
	}
	maybeOld := map[int64]bool{}
	for _, id := range rules.MayHaveMoved(moved, basic) {
		if !here[id] {
			maybeOld[id] = true
		}
	}
	if len(maybeOld) == 0 {
		return nil, nil // each of them is still what it was
	}
	var ask []store.Chat
	for _, c := range known {
		if was[c.ID] = true; c.Held && !target[c.ID] {
			ask = append(ask, c)
		}
	}
	for _, c := range list.Chats {
		if c.Kind == store.KindGroup && !store.IsBasicGroup(c.ID) && !was[c.ID] && !target[c.ID] {
			ask = append(ask, c)
		}
	}
	if len(ask) == 0 {
		return nil, nil
	}
	origins, open, err := s.API.Origins(ctx, ask)
	if err != nil {
		return nil, fmt.Errorf("look up new groups: %w", err)
	}
	if list.Moved == nil {
		list.Moved = map[int64]int64{}
	}
	maps.Copy(list.Moved, origins)
	for id := range origins {
		delete(maybeOld, id)
	}
	list.Held = open
	list.Released = slices.DeleteFunc(list.Released, func(id int64) bool { return slices.Contains(open, id) })
	return maybeOld, nil
}

// missing picks the groups and channels to look up because the list doesn't
// have them: they may be past its end, or the user left them, or they became a
// supergroup. At most one full request of each kind, those that were not looked up
// for the longest time first, and of these the synced ones.
func (s *Syncer) missing(ctx context.Context, known []store.Chat, list store.ChatList, now time.Time) ([]store.Chat, error) {
	rules, err := s.Store.SyncRules(ctx)
	if err != nil {
		return nil, err
	}
	skip, err := s.Store.Moved(ctx) // the keys are what counts
	if err != nil {
		return nil, err
	}
	maps.Copy(skip, list.Moved)
	for _, c := range list.Chats {
		skip[c.ID] = 0
	}
	for _, id := range list.Gone {
		skip[id] = 0
	}
	// A group with a choice of the user may have moved, also if it isn't here
	// any more.
	chosen := []store.Chat{}
	for _, id := range slices.Concat(rules.ManualExcludeIDs, rules.ManualIncludeIDs) {
		if store.IsBasicGroup(id) {
			chosen = append(chosen, store.Chat{ID: id, Kind: store.KindGroup, Selected: true})
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.checked == nil {
		s.checked = map[int64]time.Time{}
	}
	var groups, channels []store.Chat
	for _, c := range slices.Concat(chosen, known) {
		if _, ok := skip[c.ID]; ok || c.ID > 0 || now.Sub(s.checked[c.ID]) < checkEvery {
			continue
		}
		skip[c.ID] = 0
		if store.IsBasicGroup(c.ID) {
			groups = append(groups, c)
		} else {
			channels = append(channels, c)
		}
	}
	first := func(chats []store.Chat) []store.Chat {
		slices.SortStableFunc(chats, func(a, b store.Chat) int {
			if d := s.checked[a.ID].Compare(s.checked[b.ID]); d != 0 || a.Selected == b.Selected {
				return d
			}
			if a.Selected {
				return -1
			}
			return 1
		})
		return chats[:min(lookupLimit, len(chats))]
	}
	return slices.Concat(first(groups), first(channels)), nil
}

// settle corrects the members of a folder while it is open which group a new
// supergroup was. A folder that left the old one out may seem to have it, because
// it names the new id now: it gets no such group that it didn't have. And one that
// had it doesn't lose it, with its messages, if the new one is there.
func (s *Syncer) settle(members, before []int64) []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.held) == 0 {
		return members
	}
	lose := !slices.ContainsFunc(s.held, func(id int64) bool { return slices.Contains(members, id) })
	return keep(members, before, lose, func(id int64) bool { return s.maybeOld[id] })
}

// keep returns members without the chats that are not certain and were not there
// before. Unless lose is set, those that were stay.
func keep(members, before []int64, lose bool, uncertain func(id int64) bool) []int64 {
	out := slices.DeleteFunc(slices.Clone(members), func(id int64) bool { return uncertain(id) && !slices.Contains(before, id) })
	for _, id := range before {
		if !lose && uncertain(id) && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// Forget removes a chat that the account is not in. A chat list that was asked
// for before doesn't bring it back.
func (s *Syncer) Forget(ctx context.Context, id int64) error {
	s.mu.Lock() // so it runs before or after a list is saved
	defer s.mu.Unlock()
	delete(s.checked, id)
	if s.left != nil {
		s.left[id] = true
	}
	return s.Store.RemoveChats(ctx, []int64{id})
}

// Recheck has a chat looked up in the next round if the list doesn't have it.
func (s *Syncer) Recheck(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.checked, id)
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
	total, failed := 0, error(nil)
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
		// Deleted messages can use up the requests of a round. Then it goes on here.
		scan, err := s.Store.Scan(ctx, c.ID)
		if err != nil {
			return total, err
		}
		s.mu.Lock()
		undecided := s.undecided[c.ID]
		s.mu.Unlock()
		if undecided && c.SyncSource == store.SourceAuto {
			progress(i + 1)
			continue
		}
		limit := s.MaxPerChat
		if c.Kind == store.KindChannel && c.SyncSource == store.SourceAuto {
			limit = max(1, min(limit, maxPosts)-scan.Posts)
		}
		part, err := s.API.History(ctx, c, cursor, scan.Before, since, limit)
		if notInChat(err) {
			// One such chat must not keep the others from being read. If
			// Telegram doesn't say that the user is out, the next chat lists tell.
			if errors.Is(err, ErrNotInChat) || tgerr.Is(err, "CHANNEL_PRIVATE") {
				if err := s.Store.RemoveChats(ctx, []int64{c.ID}); err != nil {
					return total, err
				}
				s.Recheck(c.ID)
			}
			progress(i + 1)
			continue
		}
		if errors.Is(err, errNoProgress) { // the others go on, too
			failed = errors.Join(failed, fmt.Errorf("sync %d: %w", c.ID, err))
			progress(i + 1)
			continue
		}
		if err != nil {
			return total, fmt.Errorf("sync %d: %w", c.ID, err)
		}
		part.Scan = scan
		n, err := s.Store.SaveHistory(ctx, resets, c.ID, cursor, part)
		if err != nil {
			return total, err
		}
		total += n
		progress(i + 1)
	}
	return total, failed
}

// upToDate reports whether the latest chat list shows nothing newer than the
// cursor, and no earlier request for this chat is unfinished. Only history
// requests move the cursor (live messages do not), so
// everything up to it was asked for (at most MaxPerChat a round). Without a cursor (never synced) or a newest
// message id (the chat is not in the list, e.g. past MaxDialogs) the chat has
// to be asked.
func upToDate(c store.Chat, cursor int) bool {
	return cursor > 0 && c.TopMsgID > 0 && c.TopMsgID <= cursor && !c.Behind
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
