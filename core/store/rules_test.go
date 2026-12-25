package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func sources(t *testing.T, s *Store) map[int64]string {
	t.Helper()
	chats, err := s.ListChats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[int64]string{}
	for _, c := range chats {
		out[c.ID] = c.SyncSource
		if c.Selected != (c.SyncSource == SourceAuto || c.SyncSource == SourceManual) {
			t.Fatalf("chat %d: selected=%v but source %q", c.ID, c.Selected, c.SyncSource)
		}
	}
	return out
}

const (
	alice = int64(1)
	team  = int64(-2)
	news  = int64(-1000000000003)
	bob   = int64(4)
	ops   = int64(-1000000000005) // a supergroup
)

func seedRules(t *testing.T, s *Store) {
	t.Helper()
	err := s.UpsertChats(context.Background(), []Chat{
		{ID: alice, Kind: KindUser, Title: "Alice"},
		{ID: team, Kind: KindGroup, Title: "Team"},
		{ID: news, Kind: KindChannel, Title: "News"},
		{ID: bob, Kind: KindUser, Title: "Bob"},
		{ID: ops, Kind: KindGroup, Title: "Ops"},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDefaultRulesAreEmpty(t *testing.T) {
	s := openTest(t)
	seedRules(t, s)
	r, err := s.SyncRules(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r.AutoAllDMs || r.AutoAllGroups || len(r.AutoFolderIDs)+len(r.ManualIncludeIDs)+len(r.ManualExcludeIDs) != 0 {
		t.Fatalf("rules must start empty, got %+v", r)
	}
	if r.AutoFolderIDs == nil || r.ManualIncludeIDs == nil || r.ManualExcludeIDs == nil {
		t.Fatalf("lists must be non-nil (JSON []), got %+v", r)
	}
	for id, src := range sources(t, s) {
		if src != SourceNone {
			t.Fatalf("chat %d: %q", id, src)
		}
	}
}

func TestRulePriorityExcludeOverRuleOverManual(t *testing.T) {
	s := openTest(t)
	seedRules(t, s)
	ctx := context.Background()
	if err := s.SetFolderMembers(ctx, map[int][]int64{7: {news, team}}); err != nil {
		t.Fatal(err)
	}
	// All DMs + folder 7 (holds a channel and a group); Bob excluded; the
	// supergroup manually included; Alice both included and excluded.
	_, err := s.SetSyncRules(ctx, SyncRules{
		AutoAllDMs: true, AutoFolderIDs: []int{7},
		ManualIncludeIDs: []int64{ops, alice}, ManualExcludeIDs: []int64{bob, alice},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := sources(t, s)
	want := map[int64]string{
		alice: SourceExcluded, // exclude beats the rule (and the include)
		bob:   SourceExcluded,
		team:  SourceAuto,   // folder rule
		news:  SourceAuto,   // folders bring their channels
		ops:   SourceManual, // not matched, included by hand
	}
	for id, w := range want {
		if got[id] != w {
			t.Fatalf("chat %d: want %q, got %q (all %v)", id, w, got[id], got)
		}
	}
	// Without a rule for it, a channel can still be included by hand.
	if _, err := s.SetAutoRules(ctx, SyncRules{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetChatsSync(ctx, []int64{news}, true); err != nil {
		t.Fatal(err)
	}
	if got := sources(t, s); got[news] != SourceManual {
		t.Fatalf("manual channel: %q", got[news])
	}
}

func TestAllGroupsCoversSupergroupsNotChannels(t *testing.T) {
	s := openTest(t)
	seedRules(t, s)
	ctx := context.Background()
	if _, err := s.SetSyncRules(ctx, SyncRules{AutoAllGroups: true}); err != nil {
		t.Fatal(err)
	}
	got := sources(t, s)
	if got[team] != SourceAuto || got[ops] != SourceAuto || got[news] != SourceNone || got[alice] != SourceNone {
		t.Fatalf("%v", got)
	}
}

func TestToggleWritesTheRightList(t *testing.T) {
	s := openTest(t)
	seedRules(t, s)
	ctx := context.Background()
	if _, err := s.SetSyncRules(ctx, SyncRules{AutoAllDMs: true}); err != nil {
		t.Fatal(err)
	}
	// Matched chat off: excluded. On again: the exclusion goes.
	r, err := s.SetChatsSync(ctx, []int64{alice}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.ManualExcludeIDs, []int64{alice}) || len(r.ManualIncludeIDs) != 0 {
		t.Fatalf("%+v", r)
	}
	r, _ = s.SetChatsSync(ctx, []int64{alice}, true)
	if len(r.ManualExcludeIDs) != 0 || len(r.ManualIncludeIDs) != 0 {
		t.Fatalf("%+v", r)
	}
	// Unmatched chat on: included. Off again: gone.
	r, _ = s.SetChatsSync(ctx, []int64{team}, true)
	if !slices.Equal(r.ManualIncludeIDs, []int64{team}) || len(r.ManualExcludeIDs) != 0 {
		t.Fatalf("%+v", r)
	}
	if got := sources(t, s); got[team] != SourceManual || got[alice] != SourceAuto {
		t.Fatalf("%v", got)
	}
	r, _ = s.SetChatsSync(ctx, []int64{team}, false)
	if len(r.ManualIncludeIDs) != 0 {
		t.Fatalf("%+v", r)
	}
	// Batch: every DM out at once, then back.
	r, _ = s.SetChatsSync(ctx, []int64{alice, bob}, false)
	if !slices.Equal(r.ManualExcludeIDs, []int64{alice, bob}) {
		t.Fatalf("%+v", r)
	}
	if got := sources(t, s); got[alice] != SourceExcluded || got[bob] != SourceExcluded {
		t.Fatalf("%v", got)
	}
	if _, err := s.SetChatsSync(ctx, []int64{999}, true); err == nil {
		t.Fatal("unknown chat must be rejected")
	}
}

func TestUpdateRulesKeepsManualLists(t *testing.T) {
	s := openTest(t)
	seedRules(t, s)
	ctx := context.Background()
	_, _ = s.SetSyncRules(ctx, SyncRules{AutoAllDMs: true, ManualExcludeIDs: []int64{bob}, ManualIncludeIDs: []int64{team}})
	r, err := s.SetAutoRules(ctx, SyncRules{AutoAllGroups: true, AutoFolderIDs: []int{3, 3}})
	if err != nil {
		t.Fatal(err)
	}
	if r.AutoAllDMs || !r.AutoAllGroups || !slices.Equal(r.AutoFolderIDs, []int{3}) ||
		!slices.Equal(r.ManualExcludeIDs, []int64{bob}) || !slices.Equal(r.ManualIncludeIDs, []int64{team}) {
		t.Fatalf("%+v", r)
	}
	if _, err := s.SetAutoRules(ctx, SyncRules{AutoFolderIDs: []int{0}}); err == nil {
		t.Fatal("folder id 0 must be rejected")
	}
}

func TestExcludedChatIsPurgedAndHidden(t *testing.T) {
	s := openTest(t)
	seedRules(t, s)
	ctx := context.Background()
	_, _ = s.SetSyncRules(ctx, SyncRules{AutoAllDMs: true})
	if n, _ := s.InsertMessages(ctx, []Message{{ChatID: alice, ID: 1, Date: t0, Text: "quote please"}}); n != 1 {
		t.Fatal("auto chat must accept messages")
	}
	_ = s.SetCursor(ctx, alice, 1)
	if _, err := s.SetChatsSync(ctx, []int64{alice}, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Search(ctx, "quote", 0, 10); len(got) != 0 {
		t.Fatalf("excluded chat still searchable: %+v", got)
	}
	if got, _ := s.Recent(ctx, 0, t0.Add(-time.Hour), 10); len(got) != 0 {
		t.Fatalf("excluded chat still readable: %+v", got)
	}
	if _, err := s.SelectedChat(ctx, alice); err == nil {
		t.Fatal("excluded chat must be ErrNotFound")
	}
	if top, _ := s.Cursor(ctx, alice); top != 0 {
		t.Fatal("cursor of excluded chat must be dropped")
	}
	var left int
	_ = s.db.QueryRow(`SELECT count(*) FROM messages WHERE chat_id = ?`, alice).Scan(&left)
	if left != 0 {
		t.Fatalf("%d messages left on disk", left)
	}
	if n, _ := s.InsertMessages(ctx, []Message{{ChatID: alice, ID: 2, Date: t0, Text: "x"}}); n != 0 {
		t.Fatal("excluded chat must drop new messages")
	}
}

func TestNewChatsFollowTheRules(t *testing.T) {
	s := openTest(t)
	seedRules(t, s)
	ctx := context.Background()
	_, _ = s.SetSyncRules(ctx, SyncRules{AutoAllDMs: true, ManualExcludeIDs: []int64{77}})
	// From the chat list.
	if err := s.UpsertChats(ctx, []Chat{{ID: 66, Kind: KindUser, Title: "New friend"}}); err != nil {
		t.Fatal(err)
	}
	if got := sources(t, s); got[66] != SourceAuto {
		t.Fatalf("new DM from the chat list: %q", got[66])
	}
	// From a live update: the chat is added, then its message is kept.
	added, err := s.EnsureChat(ctx, Chat{ID: 55, Kind: KindUser, Title: "Stranger", LastMessageAt: t0})
	if err != nil || !added {
		t.Fatalf("%v %v", added, err)
	}
	if n, _ := s.InsertMessages(ctx, []Message{{ChatID: 55, ID: 1, Date: t0, Text: "hi"}}); n != 1 {
		t.Fatal("message of a new auto chat must be stored")
	}
	// A known chat is left as it is.
	if added, _ := s.EnsureChat(ctx, Chat{ID: 55, Kind: KindUser, Title: "Renamed"}); added {
		t.Fatal("known chat reported as added")
	}
	// A chat the user excluded before it ever appeared stays out.
	_, _ = s.EnsureChat(ctx, Chat{ID: 77, Kind: KindUser, Title: "Spam"})
	if n, _ := s.InsertMessages(ctx, []Message{{ChatID: 77, ID: 1, Date: t0, Text: "buy"}}); n != 0 {
		t.Fatal("excluded new chat must drop messages")
	}
	// A new group without a group rule stays out.
	_, _ = s.EnsureChat(ctx, Chat{ID: -88, Kind: KindGroup, Title: "Random group"})
	if got := sources(t, s); got[-88] != SourceNone || got[77] != SourceExcluded {
		t.Fatalf("%v", got)
	}
}

func TestFolderMembershipChangesFollow(t *testing.T) {
	s := openTest(t)
	seedRules(t, s)
	ctx := context.Background()
	_ = s.SetFolderMembers(ctx, map[int][]int64{3: {alice}})
	_, _ = s.SetSyncRules(ctx, SyncRules{AutoFolderIDs: []int{3}})
	if got := sources(t, s); got[alice] != SourceAuto || got[bob] != SourceNone {
		t.Fatalf("%v", got)
	}
	_ = s.SetFolderMembers(ctx, map[int][]int64{3: {bob}})
	if got := sources(t, s); got[alice] != SourceNone || got[bob] != SourceAuto {
		t.Fatalf("membership change not applied: %v", got)
	}
	ids, _ := s.FolderChatIDs(ctx, 3)
	if !slices.Equal(ids, []int64{bob}) {
		t.Fatalf("%v", ids)
	}
}

func TestWipeAllClearsRules(t *testing.T) {
	s := openTest(t)
	seedRules(t, s)
	ctx := context.Background()
	_ = s.SetFolderMembers(ctx, map[int][]int64{3: {alice}})
	_, _ = s.SetSyncRules(ctx, SyncRules{AutoAllDMs: true, AutoAllGroups: true, AutoFolderIDs: []int{3},
		ManualIncludeIDs: []int64{news}, ManualExcludeIDs: []int64{bob}})
	if err := s.WipeAll(ctx); err != nil {
		t.Fatal(err)
	}
	r, err := s.SyncRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.AutoAllDMs || r.AutoAllGroups || len(r.AutoFolderIDs)+len(r.ManualIncludeIDs)+len(r.ManualExcludeIDs) != 0 {
		t.Fatalf("rules survived sign-out: %+v", r)
	}
	// The next account's chats are not pulled in by the old rules.
	seedRules(t, s)
	for id, src := range sources(t, s) {
		if src != SourceNone {
			t.Fatalf("chat %d synced by a previous account's rules: %q", id, src)
		}
	}
	if ids, _ := s.FolderChatIDs(ctx, 3); len(ids) != 0 {
		t.Fatalf("folder members survived: %v", ids)
	}
}

func TestClearIndexKeepsRules(t *testing.T) {
	s := openTest(t)
	seedRules(t, s)
	ctx := context.Background()
	_, _ = s.SetSyncRules(ctx, SyncRules{AutoAllDMs: true, ManualExcludeIDs: []int64{bob}})
	if err := s.ClearIndex(ctx); err != nil {
		t.Fatal(err)
	}
	if got := sources(t, s); got[alice] != SourceAuto || got[bob] != SourceExcluded {
		t.Fatalf("%v", got)
	}
}

// An index written before sync rules existed keeps its ticked chats as
// manual includes, with every rule off.
func TestLegacyAllowlistMigrates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	old, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx0 := context.Background()
	_ = old.UpsertChats(ctx0, []Chat{{ID: 1, Kind: KindUser, Title: "Alice"}, {ID: -2, Kind: KindGroup, Title: "Team"}, {ID: 4, Kind: KindUser, Title: "Bob"}})
	_ = old.SetSelected(ctx0, []int64{1, -2})
	if n, _ := old.InsertMessages(ctx0, []Message{{ChatID: 1, ID: 1, Date: t0, Text: "kept"}}); n != 1 {
		t.Fatal("seed message")
	}
	_ = old.Close()
	// Turn it into an index from before sync rules: no column, no rules.
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`ALTER TABLE chats DROP COLUMN sync_source`, `DROP TABLE sync_rules`, `DROP TABLE folder_chats`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	r, _ := s.SyncRules(ctx)
	if r.AutoAllDMs || r.AutoAllGroups || !slices.Equal(r.ManualIncludeIDs, []int64{-2, 1}) {
		t.Fatalf("%+v", r)
	}
	if got := sources(t, s); got[1] != SourceManual || got[-2] != SourceManual || got[4] != SourceNone {
		t.Fatalf("%v", got)
	}
	if st, _ := s.Stats(ctx); st.Messages != 1 {
		t.Fatalf("migration lost messages: %+v", st)
	}
	// Opening again does not redo the migration.
	if _, err := s.SetChatsSync(ctx, []int64{1}, false); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if r, _ := s2.SyncRules(ctx); !slices.Equal(r.ManualIncludeIDs, []int64{-2}) {
		t.Fatalf("%+v", r)
	}
}

func TestBackfillPlanCapsAutoChats(t *testing.T) {
	var chats []Chat
	for i := 0; i < 100; i++ { // newest first, as SelectedChats returns them
		chats = append(chats, Chat{ID: int64(i + 1), SyncSource: SourceAuto, Selected: true})
	}
	chats = append(chats, Chat{ID: 500, SyncSource: SourceManual, Selected: true})
	plan := BackfillPlan(chats)
	if len(plan) != MaxAutoBackfill+1 {
		t.Fatalf("want %d chats in the plan, got %d", MaxAutoBackfill+1, len(plan))
	}
	for i := 0; i < MaxAutoBackfill; i++ {
		if plan[i].ID != int64(i+1) {
			t.Fatalf("plan[%d] = %d: the most recent auto chats come first", i, plan[i].ID)
		}
	}
	if plan[MaxAutoBackfill].ID != 500 {
		t.Fatal("manual chats are always synced")
	}
	live := LiveOnly(chats)
	if len(live) != 100-MaxAutoBackfill || !live[31] || live[30] || live[500] {
		t.Fatalf("live-only set wrong: %d", len(live))
	}
}

func TestListChatsMarksLiveOnly(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	var chats []Chat
	for i := 1; i <= 40; i++ {
		chats = append(chats, Chat{ID: int64(i), Kind: KindUser, Title: fmt.Sprint("u", i), LastMessageAt: t0.Add(-time.Duration(i) * time.Minute)})
	}
	_ = s.UpsertChats(ctx, chats)
	_, _ = s.SetSyncRules(ctx, SyncRules{AutoAllDMs: true})
	list, _ := s.ListChats(ctx)
	live := 0
	for _, c := range list {
		if c.LiveOnly {
			live++
			if c.ID <= MaxAutoBackfill {
				t.Fatalf("chat %d is among the most recent and must be backfilled", c.ID)
			}
		}
	}
	if live != 40-MaxAutoBackfill {
		t.Fatalf("live-only: %d", live)
	}
}

// Signing in with another Telegram account (the old session was revoked
// elsewhere, so no local sign-out ran) must not inherit the old account's
// rules, chats or messages.
func TestAccountOwnerDecidesWipe(t *testing.T) {
	s := openTest(t)
	seedRules(t, s)
	ctx := context.Background()
	_, _ = s.SetSyncRules(ctx, SyncRules{AutoAllDMs: true})
	need := func(id int64, fresh bool) bool {
		t.Helper()
		w, err := s.NeedsWipe(ctx, id, fresh)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	// An index from before owners were recorded, on a session that was
	// still signed in at launch: the same account, keep it.
	if need(100, false) {
		t.Fatal("a resumed session keeps an index without an owner")
	}
	// The same index, but someone had to scan a QR code: could be anyone.
	if !need(100, true) {
		t.Fatal("a fresh sign-in must not inherit an index without an owner")
	}
	if err := s.SetAccount(ctx, 100); err != nil {
		t.Fatal(err)
	}
	if need(100, true) || need(100, false) {
		t.Fatal("the owner keeps its data")
	}
	if !need(200, false) || !need(200, true) {
		t.Fatal("another account must start clean")
	}
	// Sign-out forgets the owner; an empty index needs no wipe.
	_ = s.WipeAll(ctx)
	if need(300, true) {
		t.Fatal("nothing to wipe after sign-out")
	}
	if _, err := s.NeedsWipe(ctx, 0, true); err == nil {
		t.Fatal("no account id is a mistake")
	}
}

// Live-only chats never get a cursor, yet they are as synced as they will
// get: the overview must not read "30 of 120 chats synced" forever.
func TestStatsCountLiveOnlyChatsAsSynced(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	var chats []Chat
	for i := 1; i <= 40; i++ {
		chats = append(chats, Chat{ID: int64(i), Kind: KindUser, Title: fmt.Sprint("u", i), LastMessageAt: t0.Add(-time.Duration(i) * time.Minute)})
	}
	_ = s.UpsertChats(ctx, chats)
	_, _ = s.SetSyncRules(ctx, SyncRules{AutoAllDMs: true})
	for i := 1; i <= MaxAutoBackfill; i++ {
		_ = s.SetCursor(ctx, int64(i), 1)
	}
	st, err := s.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.SelectedChats != 40 || st.SyncedChats != 40 {
		t.Fatalf("%+v", st)
	}
	// A backfilled chat still waiting for its history is not synced yet.
	_ = s.ClearIndex(ctx)
	if st, _ := s.Stats(ctx); st.SyncedChats != 40-MaxAutoBackfill {
		t.Fatalf("after clearing: %+v", st)
	}
}
