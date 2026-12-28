package mtproto

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
	"github.com/gotd/td/tg"
)

// manyAPI lists n private chats, chat i active i minutes ago.
type manyAPI struct {
	fakeAPI
	n      int
	now    time.Time
	asked  map[int64]bool
	groups int
}

func (m *manyAPI) Dialogs(ctx context.Context, max int) (store.ChatList, error) {
	var out []store.Chat
	for i := 1; i <= m.n; i++ {
		out = append(out, store.Chat{ID: int64(i), Kind: store.KindUser, Title: fmt.Sprint("dm", i), LastMessageAt: m.now.Add(-time.Duration(i) * time.Minute)})
	}
	for i := 1; i <= m.groups; i++ {
		out = append(out, store.Chat{ID: -int64(i), Kind: store.KindGroup, Title: fmt.Sprint("g", i), LastMessageAt: m.now.Add(-time.Duration(i) * time.Hour)})
	}
	return store.ChatList{Chats: out}, nil
}

func (m *manyAPI) History(ctx context.Context, c store.Chat, minID, before int, since time.Time, max int) (store.Part, error) {
	if m.asked == nil {
		m.asked = map[int64]bool{}
	}
	m.asked[c.ID] = true
	return m.fakeAPI.History(ctx, c, minID, before, since, max)
}

// Switching on "All DMs" with 200 chats fetches the history of the 30 most
// recently active only (plus chats the user picked by hand); the rest
// collect live messages.
func TestAllDMsBackfillsOnlyTheMostRecent(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	api := &manyAPI{n: 200, groups: 3, now: now}
	var progress []int
	sy := &Syncer{API: api, Store: st, Now: func() time.Time { return now }, MaxDialogs: 300, MaxPerChat: 10,
		Progress: func(done, total int) { progress = append(progress, total) }}
	if _, err := sy.RefreshDialogs(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetSyncRules(ctx, store.SyncRules{AutoAllDMs: true, ManualIncludeIDs: []int64{-3}}); err != nil {
		t.Fatal(err)
	}
	if _, err := sy.SyncSelected(ctx); err != nil {
		t.Fatal(err)
	}
	if api.history != store.MaxAutoBackfill+1 {
		t.Fatalf("want %d history requests, got %d", store.MaxAutoBackfill+1, api.history)
	}
	for i := int64(1); i <= store.MaxAutoBackfill; i++ {
		if !api.asked[i] {
			t.Fatalf("chat %d is among the most recent and must be backfilled", i)
		}
	}
	if api.asked[store.MaxAutoBackfill+1] || !api.asked[-3] {
		t.Fatalf("plan wrong: %v", api.asked)
	}
	if progress[len(progress)-1] != store.MaxAutoBackfill+1 {
		t.Fatalf("progress counts the chats of the round: %v", progress)
	}
	// Chat 150 is live: a pushed message is stored without any request.
	before := api.history
	if n, _ := st.InsertMessages(ctx, []store.Message{{ChatID: 150, ID: 9, Date: now, Text: "live"}}); n != 1 {
		t.Fatal("a live-only chat keeps pushed messages")
	}
	// Later rounds stay within the same budget.
	if _, err := sy.SyncSelected(ctx); err != nil {
		t.Fatal(err)
	}
	if api.history-before != store.MaxAutoBackfill+1 {
		t.Fatalf("second round: %d requests", api.history-before)
	}
}

func updateWith(users []tg.UserClass, chats []tg.ChatClass) tg.Entities {
	e := tg.Entities{Users: map[int64]*tg.User{}, Chats: map[int64]*tg.Chat{}, Channels: map[int64]*tg.Channel{}}
	for _, u := range users {
		uu := u.(*tg.User)
		e.Users[uu.ID] = uu
	}
	for _, c := range chats {
		switch cc := c.(type) {
		case *tg.Chat:
			e.Chats[cc.ID] = cc
		case *tg.Channel:
			e.Channels[cc.ID] = cc
		}
	}
	return e
}

// A message from a DM GramCrew has never seen is kept when "All DMs" is on:
// the chat is added and the rules applied before the message is stored.
func TestLiveMessageFromNewChatFollowsTheRules(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	r := NewRunner(RunnerOptions{Store: st})
	if _, err := st.SetSyncRules(ctx, store.SyncRules{AutoAllDMs: true, ManualExcludeIDs: nil}); err != nil {
		t.Fatal(err)
	}
	now := int(time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC).Unix())
	e := updateWith([]tg.UserClass{&tg.User{ID: 42, FirstName: "New", AccessHash: 7}}, []tg.ChatClass{&tg.Chat{ID: 9, Title: "Fresh group"}})
	dm := &tg.Message{ID: 1, PeerID: &tg.PeerUser{UserID: 42}, FromID: &tg.PeerUser{UserID: 42}, Date: now, Message: "hello there"}
	grp := &tg.Message{ID: 2, PeerID: &tg.PeerChat{ChatID: 9}, FromID: &tg.PeerUser{UserID: 42}, Date: now, Message: "group hello"}
	if err := r.handleMessage(ctx, e, dm); err != nil {
		t.Fatal(err)
	}
	if err := r.handleMessage(ctx, e, grp); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Search(ctx, "hello", 0, 10); len(got) != 1 || got[0].ChatID != 42 {
		t.Fatalf("only the new DM is covered by a rule: %+v", got)
	}
	chats, _ := st.ListChats(ctx)
	if len(chats) != 2 {
		t.Fatalf("both new chats are listed: %+v", chats)
	}
	// Paused: nothing is added or stored.
	r.SetPaused(true)
	_ = r.handleMessage(ctx, updateWith([]tg.UserClass{&tg.User{ID: 43, FirstName: "Other"}}, nil),
		&tg.Message{ID: 1, PeerID: &tg.PeerUser{UserID: 43}, Date: now, Message: "paused hello"})
	if chats, _ := st.ListChats(ctx); len(chats) != 2 {
		t.Fatal("paused sync must not add chats")
	}
}

// With a folder rule, loading the folders records their members and the
// folder's chats (its channels too) are synced.
func TestFolderRuleUsesLoadedMembers(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	r := NewRunner(RunnerOptions{Store: st})
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	gw := NewGateway(tg.NewClient(Chain(folderWorld(t, now), Guard())))
	gw.now = func() time.Time { return now }
	r.mu.Lock()
	r.gw = gw
	r.mu.Unlock()
	// Folders asked for before the chat list: nothing is recorded (an empty
	// membership would drop every folder chat).
	if _, err := st.SetSyncRules(ctx, store.SyncRules{AutoFolderIDs: []int{4, 5}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.LoadFolders(ctx); err != nil {
		t.Fatal(err)
	}
	chats, err := gw.Dialogs(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveChatList(ctx, chats); err != nil {
		t.Fatal(err)
	}
	if ids, _ := st.FolderChatIDs(ctx, 4); len(ids) != 0 {
		t.Fatalf("recorded before the chat list: %v", ids)
	}
	sources := func() map[int64]string {
		got := map[int64]string{}
		list, _ := st.ListChats(ctx)
		for _, c := range list {
			got[c.ID] = c.SyncSource
		}
		return got
	}
	// Folder 4: the bot (user 3) and the pinned group 6. Folder 5: channel 5 only.
	if _, err := r.LoadFolders(ctx); err != nil {
		t.Fatal(err)
	}
	if got := sources(); got[3] != store.SourceAuto || got[MarkChannel(5)] != store.SourceAuto || got[1] != store.SourceNone {
		t.Fatalf("%v", got)
	}
	// The basic group follows in the sync round, which looks for upgrades first.
	if _, err := r.loadFolders(ctx, NewSyncer(gw, st)); err != nil {
		t.Fatal(err)
	}
	if got := sources(); got[3] != store.SourceAuto || got[MarkChat(6)] != store.SourceAuto || got[MarkChannel(5)] != store.SourceAuto || got[1] != store.SourceNone {
		t.Fatalf("%v", got)
	}
}

// Background rounds keep folder members current too, so a chat taken out of a
// folder stops being readable without a manual sync.
func TestPeriodicRoundRefreshesFolderMembers(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	r := NewRunner(RunnerOptions{Store: st})
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	gw := NewGateway(tg.NewClient(Chain(folderWorld(t, now), Guard())))
	gw.now = func() time.Time { return now }
	r.mu.Lock()
	r.gw = gw
	r.mu.Unlock()
	chats, _ := gw.Dialogs(ctx, 100)
	_ = st.SaveChatList(ctx, chats)
	_, _ = st.SetSyncRules(ctx, store.SyncRules{AutoFolderIDs: []int{4}})
	sy := &Syncer{API: &fakeAPI{}, Store: st, Now: func() time.Time { return now }, MaxDialogs: 10, MaxPerChat: 10}
	if err := r.syncRound(ctx, sy, false); err != nil {
		t.Fatal(err)
	}
	if ids, _ := st.FolderChatIDs(ctx, 4); len(ids) == 0 {
		t.Fatal("a background round must refresh folder members")
	}
}

// countingAPI counts chat list requests.
type countingAPI struct {
	fakeAPI
	dialogs int
}

func (c *countingAPI) Dialogs(ctx context.Context, max int) (store.ChatList, error) {
	c.dialogs++
	return c.fakeAPI.Dialogs(ctx, max)
}

// Every round reads the chat list once: it says which chats have news (Item
// 253) and, with a folder rule on, which ones the folder still holds (that can
// depend on a chat being muted, read or archived).
func TestEveryRoundRefreshesTheChatListOnce(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	r := NewRunner(RunnerOptions{Store: st})
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	gw := NewGateway(tg.NewClient(Chain(folderWorld(t, now), Guard())))
	gw.now = func() time.Time { return now }
	r.mu.Lock()
	r.gw = gw
	r.mu.Unlock()
	api := &countingAPI{}
	sy := &Syncer{API: api, Store: st, Now: func() time.Time { return now }, MaxDialogs: 10, MaxPerChat: 10}
	if err := r.syncRound(ctx, sy, false); err != nil || api.dialogs != 1 {
		t.Fatalf("no folder rule: %v, %d chat list requests", err, api.dialogs)
	}
	_, _ = st.SetSyncRules(ctx, store.SyncRules{AutoFolderIDs: []int{4}})
	if err := r.syncRound(ctx, sy, false); err != nil || api.dialogs != 2 {
		t.Fatalf("folder rule: %v, %d chat list requests", err, api.dialogs)
	}
	// Folders that can't be loaded fail the round instead of passing as synced.
	r.mu.Lock()
	r.gw = nil
	r.mu.Unlock()
	if err := r.syncRound(ctx, sy, false); err == nil || r.Status().Error == "" {
		t.Fatalf("a round without folder members must fail: %v", err)
	}
}

// A chat switched off while the round waits for its turn is not asked for.
func TestExcludedMidRoundIsNotFetched(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	api := &fakeAPI{}
	sy := &Syncer{API: api, Store: st, Now: time.Now, MaxDialogs: 10, MaxPerChat: 10}
	_, _ = sy.RefreshDialogs(ctx)
	_ = st.SetSelected(ctx, []int64{1, -2})
	sy.Progress = func(done, total int) {
		if done == 1 { // after the first chat (-2, same activity, lower id), the user switches the second off
			_, _ = st.SetChatsSync(ctx, []int64{1}, false)
		}
	}
	if _, err := sy.SyncSelected(ctx); err != nil {
		t.Fatal(err)
	}
	if api.history != 1 {
		t.Fatalf("the switched-off chat was still fetched: %d requests", api.history)
	}
}

// A different account signing in wipes the old one's data and the folder
// definitions cached for it, through the app's reset hook.
func TestClaimAccountResetsTheOldAccount(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	resets := 0
	r := NewRunner(RunnerOptions{Store: st, ResetAccount: func(ctx context.Context) error { resets++; return st.WipeAll(ctx) }})
	_ = st.UpsertChats(ctx, []store.Chat{{ID: 1, Kind: store.KindUser, Title: "Old friend"}})
	_, _ = st.SetSyncRules(ctx, store.SyncRules{AutoAllDMs: true, AutoFolderIDs: []int{2}})
	if err := r.claimAccount(ctx, 100, false); err != nil || resets != 0 {
		t.Fatalf("resumed session keeps its index: %v %d", err, resets)
	}
	r.mu.Lock()
	r.folders, r.filters, r.foldersAt = []Folder{{ID: 2, Title: "Old"}}, &tg.MessagesDialogFilters{}, time.Now()
	r.mu.Unlock()
	if err := r.claimAccount(ctx, 200, true); err != nil || resets != 1 {
		t.Fatalf("another account: %v %d", err, resets)
	}
	rules, _ := st.SyncRules(ctx)
	chats, _ := st.ListChats(ctx)
	if rules.RulesActive() || len(chats) != 0 || len(r.Folders()) != 0 {
		t.Fatalf("old account survived: %+v %d %d", rules, len(chats), len(r.Folders()))
	}
	r.mu.Lock()
	cached := r.filters
	r.mu.Unlock()
	if cached != nil {
		t.Fatal("folder definitions of the old account must not be reused")
	}
}
