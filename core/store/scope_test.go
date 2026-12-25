package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	robot = int64(8)
	posts = int64(-1000000000009) // the direct messages of a channel
	codes = TelegramServiceNotificationsUserID
)

func seedKinds(t *testing.T, s *Store) {
	t.Helper()
	seedRules(t, s)
	if err := s.UpsertChats(context.Background(), []Chat{
		{ID: robot, Kind: KindUser, Bot: true, Title: "Not a robot"},
		{ID: posts, Kind: KindOther, Title: "News"},
		{ID: codes, Kind: KindUser, Title: "Telegram"},
	}); err != nil {
		t.Fatal(err)
	}
}

func readable(t *testing.T, s *Store) []int64 {
	t.Helper()
	chats, err := s.SelectedChats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ids := []int64{}
	for _, c := range chats {
		ids = append(ids, c.ID)
	}
	slices.Sort(ids)
	return ids
}

func sorted(ids ...int64) []int64 {
	slices.Sort(ids)
	return append([]int64{}, ids...)
}

func wantReadable(t *testing.T, s *Store, what string, ids ...int64) {
	t.Helper()
	if got := readable(t, s); !slices.Equal(got, sorted(ids...)) {
		t.Errorf("%s: readable %v, want %v", what, got, sorted(ids...))
	}
}

func setRules(t *testing.T, s *Store, r SyncRules) {
	t.Helper()
	if _, err := s.SetSyncRules(context.Background(), r); err != nil {
		t.Fatal(err)
	}
}

// Each rule covers its own kind of chat and nothing else.
func TestEachRuleCoversItsKind(t *testing.T) {
	s := openTest(t)
	seedKinds(t, s)
	everything := []int64{alice, bob, robot, team, ops, news, posts, codes}
	if err := s.SetFolderMembers(context.Background(), map[int][]int64{7: everything}); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		rules SyncRules
		want  []int64
	}{
		"nothing":  {SyncRules{}, nil},
		"dms":      {SyncRules{AutoAllDMs: true}, []int64{alice, bob}},
		"bots":     {SyncRules{AutoAllBots: true}, []int64{robot}},
		"groups":   {SyncRules{AutoAllGroups: true}, []int64{team, ops}},
		"channels": {SyncRules{AutoAllChannels: true}, []int64{news}},
		// Everything in it, but not what nobody knows the kind of, and never the login codes.
		"folder":                  {SyncRules{AutoFolderIDs: []int{7}}, []int64{alice, bob, robot, team, ops, news}},
		"folder without channels": {SyncRules{AutoFolderIDs: []int{7}, FoldersWithoutChannels: []int{7}}, []int64{alice, bob, robot, team, ops}},
		"folder without channels, and all channels": {SyncRules{AutoAllChannels: true, AutoFolderIDs: []int{7}, FoldersWithoutChannels: []int{7}}, []int64{alice, bob, robot, team, ops, news}},
		"all": {SyncRules{AutoAllDMs: true, AutoAllBots: true, AutoAllGroups: true, AutoAllChannels: true, AutoFolderIDs: []int{7}}, []int64{alice, bob, robot, team, ops, news}},
	} {
		setRules(t, s, c.rules)
		wantReadable(t, s, name, c.want...)
		if on := c.rules.RulesActive(); on != (name != "nothing") {
			t.Errorf("%s: RulesActive = %v", name, on)
		}
	}
	// A chat of an unknown kind is opened one by one only.
	setRules(t, s, SyncRules{})
	if _, err := s.SetChatsSync(context.Background(), []int64{posts}, true); err != nil {
		t.Fatal(err)
	}
	wantReadable(t, s, "by hand", posts)
}

// Until Telegram's next answer nobody knows which private chats of an older
// index are bots: such a chat takes both rules.
func TestUnknownWhetherItIsABot(t *testing.T) {
	s := openTest(t)
	seedKinds(t, s)
	if _, err := s.db.Exec(`UPDATE chats SET bot = NULL`); err != nil {
		t.Fatal(err)
	}
	setRules(t, s, SyncRules{AutoAllDMs: true})
	wantReadable(t, s, "dms")
	setRules(t, s, SyncRules{AutoAllBots: true})
	wantReadable(t, s, "bots")
	setRules(t, s, SyncRules{AutoAllDMs: true, AutoAllBots: true})
	wantReadable(t, s, "both", alice, bob, robot)
}

func store2(t *testing.T, s *Store, rules string) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO sync_rules(id, rules) VALUES (1, ?)`, rules); err != nil {
		t.Fatal(err)
	}
}

// Rules saved by a version without All Bots, All Channels and channels in
// folders keep exactly what they opened.
func TestOlderRulesKeepTheirReach(t *testing.T) {
	path, ctx := filepath.Join(t.TempDir(), "i.db"), context.Background()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	seedKinds(t, s)
	_ = s.SetFolderMembers(ctx, map[int][]int64{7: {robot, team, news}, 8: {ops, news}})
	reopen := func(rules string) {
		t.Helper()
		store2(t, s, rules)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if s, err = Open(path); err != nil {
			t.Fatal(err)
		}
		if err := s.UpsertChats(ctx, nil); err != nil { // the next chat list applies the rules
			t.Fatal(err)
		}
	}
	defer func() { _ = s.Close() }()

	reopen(`{"auto_all_dms":true,"auto_all_groups":false,"auto_folder_ids":[],"manual_include_ids":[],"manual_exclude_ids":[4]}`)
	wantReadable(t, s, "all_dms", alice, robot)
	r, _ := s.SyncRules(ctx)
	if !r.AutoAllDMs || !r.AutoAllBots || r.AutoAllChannels || r.AutoAllGroups {
		t.Fatalf("%+v", r)
	}
	// From now on they are two switches.
	r.AutoAllBots = false
	if _, err := s.SetAutoRules(ctx, r); err != nil {
		t.Fatal(err)
	}
	wantReadable(t, s, "without bots", alice)

	reopen(`{"auto_all_dms":false,"auto_all_groups":false,"auto_folder_ids":[7],"manual_include_ids":[],"manual_exclude_ids":[]}`)
	wantReadable(t, s, "folder", robot, team)
	if r, _ = s.SyncRules(ctx); !slices.Equal(r.FoldersWithoutChannels, []int{7}) || r.AutoAllBots {
		t.Fatalf("%+v", r)
	}
	// A folder chosen now brings its channels, the one from before does not,
	// also when an interface sends back only the fields it knows.
	if r, err = s.SetAutoRules(ctx, SyncRules{AutoFolderIDs: []int{7, 8}}); err != nil {
		t.Fatal(err)
	}
	wantReadable(t, s, "second folder", robot, team, ops, news)
	if !slices.Equal(r.FoldersWithoutChannels, []int{7}) {
		t.Fatalf("%+v", r)
	}
	_ = s.SetFolderMembers(ctx, map[int][]int64{7: {robot, team, news}, 8: {ops}})
	wantReadable(t, s, "only the older folder has the channel", robot, team, ops)
	// One step adds them.
	if r, err = s.ChangeRules(ctx, RuleChange{FolderChannels: []int{7}}); err != nil || len(r.FoldersWithoutChannels) != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	wantReadable(t, s, "folder with its channels", robot, team, ops, news)
	if _, err := s.ChangeRules(ctx, RuleChange{FolderChannels: []int{9}}); err == nil {
		t.Fatal("a folder that is not chosen has no channels to add")
	}
}

// A choice that was taken back and made again is a new one.
func TestFolderChosenAgainBringsItsChannels(t *testing.T) {
	s, ctx := openTest(t), context.Background()
	seedKinds(t, s)
	_ = s.SetFolderMembers(ctx, map[int][]int64{7: {news, team}})
	store2(t, s, `{"auto_folder_ids":[7]}`)
	for _, folders := range [][]int{{}, {7}} {
		if _, err := s.SetAutoRules(ctx, SyncRules{AutoFolderIDs: folders}); err != nil {
			t.Fatal(err)
		}
	}
	wantReadable(t, s, "chosen again", team, news)
}

// before is how versions up to 0.3.0 read the rules: these fields, folders
// without channels, and bots as direct messages.
type before struct {
	DMs     bool    `json:"auto_all_dms"`
	Groups  bool    `json:"auto_all_groups"`
	Folders []int   `json:"auto_folder_ids"`
	Include []int64 `json:"manual_include_ids"`
	Exclude []int64 `json:"manual_exclude_ids"`
}

func (r before) reads(c Chat, folder int) bool {
	if c.Kind == KindOther { // the next chat list there calls it a group
		c.Kind = KindGroup
		if r.reads(c, folder) {
			return true
		}
		c.Kind = KindOther
	}
	matched := r.DMs && c.Kind == KindUser || r.Groups && c.Kind == KindGroup || c.Kind != KindChannel && slices.Contains(r.Folders, folder)
	if matched {
		return !slices.Contains(r.Exclude, c.ID)
	}
	return slices.Contains(r.Include, c.ID)
}

// An older version that opens the index must not read more than the user
// allowed in this one.
func TestOlderVersionReadsNoMore(t *testing.T) {
	s, ctx := openTest(t), context.Background()
	seedKinds(t, s)
	_ = s.SetFolderMembers(ctx, map[int][]int64{7: {robot, news, ops, posts}})
	folder := map[int64]int{robot: 7, news: 7, ops: 7, posts: 7}
	for i := range 1 << 6 {
		on := func(bit int) bool { return i>>bit&1 == 1 }
		r := SyncRules{AutoAllDMs: on(0), AutoAllBots: on(1), AutoAllGroups: on(2), AutoAllChannels: on(3), ManualExcludeIDs: []int64{bob}, ManualIncludeIDs: []int64{news, bob}}
		if on(4) {
			r.AutoFolderIDs = []int{7}
		}
		if on(5) {
			r.FoldersWithoutChannels = r.AutoFolderIDs
		}
		setRules(t, s, r)
		if got, _ := s.SyncRules(ctx); got.AutoAllDMs != r.AutoAllDMs || got.AutoAllBots != r.AutoAllBots || !slices.Equal(got.ManualIncludeIDs, sorted(news, bob)) || !slices.Equal(got.ManualExcludeIDs, []int64{bob}) {
			t.Fatalf("%+v came back as %+v", r, got)
		}
		var raw string
		if err := s.db.QueryRow(`SELECT rules FROM sync_rules`).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var old before
		if err := json.Unmarshal([]byte(raw), &old); err != nil {
			t.Fatal(err)
		}
		chats, _ := s.ListChats(ctx)
		for _, c := range chats {
			if old.reads(c, folder[c.ID]) && !c.Selected {
				t.Errorf("rules %06b: an older version reads %s, this one does not", i, c.Title)
			}
		}
		// It drops the fields it doesn't know when it saves. Coming back from
		// there must not open anything either.
		again, _ := json.Marshal(old)
		allowed := readable(t, s)
		store2(t, s, string(again))
		if err := s.UpsertChats(ctx, nil); err != nil {
			t.Fatal(err)
		}
		for _, id := range readable(t, s) {
			if !slices.Contains(allowed, id) {
				t.Errorf("rules %06b: chat %d opened on the way back", i, id)
			}
		}
	}
}

// Rules that come without the new fields, from an interface or another
// instance, mean what they always meant.
func TestRulesJSON(t *testing.T) {
	var r SyncRules
	if err := json.Unmarshal([]byte(`{"auto_all_dms":true,"auto_folder_ids":[3]}`), &r); err != nil || !r.AutoAllBots || !slices.Equal(r.FoldersWithoutChannels, []int{3}) {
		t.Fatalf("%+v %v", r, err)
	}
	b, _ := json.Marshal(SyncRules{AutoAllDMs: true}.normalized())
	for _, field := range []string{`"auto_all_dms":true`, `"auto_all_bots":false`, `"auto_all_groups":false`, `"auto_all_channels":false`, `"auto_folder_ids":[]`, `"folders_without_channels":[]`, `"manual_include_ids":[]`, `"manual_exclude_ids":[]`} {
		if !strings.Contains(string(b), field) {
			t.Errorf("%s is missing in %s", field, b)
		}
	}
	r = SyncRules{}
	if err := json.Unmarshal(b, &r); err != nil || !r.AutoAllDMs || r.AutoAllBots {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestChangeRulesLeavesTheRestAlone(t *testing.T) {
	s, ctx := openTest(t), context.Background()
	seedKinds(t, s)
	setRules(t, s, SyncRules{AutoAllGroups: true, ManualExcludeIDs: []int64{ops}, ManualIncludeIDs: []int64{alice}})
	on, off := true, false
	if _, err := s.ChangeRules(ctx, RuleChange{Channels: &on, Bots: &on}); err != nil {
		t.Fatal(err)
	}
	wantReadable(t, s, "added", team, alice, robot, news)
	r, err := s.ChangeRules(ctx, RuleChange{Groups: &off, Channels: &off})
	if err != nil || !slices.Equal(r.ManualExcludeIDs, []int64{ops}) {
		t.Fatalf("%+v %v", r, err)
	}
	wantReadable(t, s, "removed", alice, robot)
}

// The desktop app shows rules that it read a while ago. The command line may
// have changed another one since: both changes stay.
func TestFolderSwitchKeepsChangesMadeMeanwhile(t *testing.T) {
	s, ctx := openTest(t), context.Background()
	seedKinds(t, s)
	_ = s.SetFolderMembers(ctx, map[int][]int64{7: {robot}, 8: {team, news}})
	store2(t, s, `{"auto_folder_ids":[7]}`)
	on, off := true, false
	if _, err := s.SyncRules(ctx); err != nil { // the page reads
		t.Fatal(err)
	}
	if _, err := s.ChangeRules(ctx, RuleChange{Channels: &on}); err != nil { // the command line
		t.Fatal(err)
	}
	r, err := s.ChangeRules(ctx, RuleChange{Folders: map[int]bool{8: true}}) // the page
	if err != nil || !r.AutoAllChannels || !slices.Equal(r.AutoFolderIDs, []int{7, 8}) || !slices.Equal(r.FoldersWithoutChannels, []int{7}) {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := s.ChangeRules(ctx, RuleChange{Channels: &off}); err != nil {
		t.Fatal(err)
	}
	wantReadable(t, s, "a new folder brings its channels", robot, team, news)
	r, err = s.ChangeRules(ctx, RuleChange{Folders: map[int]bool{7: false}})
	if err != nil || r.AutoAllChannels || !slices.Equal(r.AutoFolderIDs, []int{8}) || len(r.FoldersWithoutChannels) != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	wantReadable(t, s, "one folder off", team, news)
}

// Two that switch at the same moment, each with its own connection, as the
// desktop app and the command line have.
func TestRuleChangesAtTheSameMoment(t *testing.T) {
	path, ctx := filepath.Join(t.TempDir(), "x.db"), context.Background()
	var page, cli *Store
	for _, s := range []**Store{&page, &cli} {
		var err error
		if *s, err = Open(path); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = (*s).Close() }()
	}
	for i := range 20 {
		on := i%2 == 0
		errs := make(chan error, 2)
		go func() { _, err := page.ChangeRules(ctx, RuleChange{Folders: map[int]bool{7: on}}); errs <- err }()
		go func() { _, err := cli.ChangeRules(ctx, RuleChange{Channels: &on}); errs <- err }()
		if err := errors.Join(<-errs, <-errs); err != nil {
			t.Fatal(err)
		}
		if r, err := page.SyncRules(ctx); err != nil || r.AutoAllChannels != on || slices.Contains(r.AutoFolderIDs, 7) != on {
			t.Fatalf("round %d, want both %t: %+v %v", i, on, r, err)
		}
	}
}

func TestFolderSwitchEdges(t *testing.T) {
	s, ctx := openTest(t), context.Background()
	store2(t, s, `{"auto_folder_ids":[7]}`)
	if (RuleChange{Folders: map[int]bool{7: false}}).Empty() || !(RuleChange{Folders: map[int]bool{}}).Empty() {
		t.Fatal("switching a folder off is a change")
	}
	// Switched on again without having been off, it stays as it was chosen.
	r, err := s.ChangeRules(ctx, RuleChange{Folders: map[int]bool{7: true, 9: false}})
	if err != nil || !slices.Equal(r.AutoFolderIDs, []int{7}) || !slices.Equal(r.FoldersWithoutChannels, []int{7}) {
		t.Fatalf("%+v %v", r, err)
	}
	for _, on := range []bool{true, false} {
		if _, err := s.ChangeRules(ctx, RuleChange{Folders: map[int]bool{0: on}}); err == nil {
			t.Fatal("0 is no folder")
		}
	}
}

// An index from before the bots were told apart doesn't know what a private
// chat is until a chat list says it. Interfaces must not call it a person.
func TestChatSaysThatItMayBeABot(t *testing.T) {
	s, ctx := openTest(t), context.Background()
	seedKinds(t, s)
	if _, err := s.db.Exec(`UPDATE chats SET bot = NULL`); err != nil {
		t.Fatal(err)
	}
	chats, err := s.ListChats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range chats {
		if c.Bot || c.BotUnknown != (c.Kind == KindUser) {
			t.Errorf("%+v", c)
		}
	}
	if err := s.UpsertChats(ctx, []Chat{{ID: robot, Kind: KindUser, Bot: true, Title: "Robot"}, {ID: alice, Kind: KindUser, Title: "Alice"}}); err != nil {
		t.Fatal(err)
	}
	chats, _ = s.ListChats(ctx)
	for _, c := range chats {
		if (c.ID == robot || c.ID == alice) && (c.BotUnknown || c.Bot != (c.ID == robot)) {
			t.Errorf("%+v", c)
		}
	}
}

const upgraded = int64(-1000000000022) // what Team becomes

func upgrade(t *testing.T, s *Store) {
	t.Helper()
	err := s.SaveChatList(context.Background(), ChatList{
		Chats: []Chat{{ID: upgraded, Kind: KindGroup, Title: "Team"}, {ID: ops, Kind: KindGroup, Title: "Ops"}},
		Moved: map[int64]int64{team: upgraded},
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A group that becomes a supergroup gets a new id. What the user decided about
// it goes along, once.
func TestUpgradedGroupKeepsItsSetting(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		rules SyncRules
		want  string
	}{
		"rule":                     {SyncRules{AutoAllGroups: true}, SourceAuto},
		"folder":                   {SyncRules{AutoFolderIDs: []int{7}}, SourceAuto},
		"by hand":                  {SyncRules{ManualIncludeIDs: []int64{team}}, SourceManual},
		"excluded":                 {SyncRules{AutoAllGroups: true, ManualExcludeIDs: []int64{team}}, SourceExcluded},
		"excluded from its folder": {SyncRules{AutoFolderIDs: []int{7}, ManualExcludeIDs: []int64{team}}, SourceExcluded},
		"off":                      {SyncRules{}, SourceNone},
		"new one opened already":   {SyncRules{AutoAllGroups: true, ManualExcludeIDs: []int64{team}, ManualIncludeIDs: []int64{upgraded}}, SourceAuto},
		"new one excluded already": {SyncRules{AutoAllGroups: true, ManualExcludeIDs: []int64{upgraded}, ManualIncludeIDs: []int64{team}}, SourceExcluded},
	} {
		t.Run(name, func(t *testing.T) {
			s := openTest(t)
			seedRules(t, s)
			_ = s.SetFolderMembers(ctx, map[int][]int64{7: {team}})
			setRules(t, s, c.rules)
			_, _ = s.InsertMessages(ctx, []Message{{ChatID: team, ID: 900, Date: t0, Text: "before the upgrade"}})
			had := len(must(s.Recent(ctx, team, time.Unix(0, 0), 10)))
			upgrade(t, s)
			got := sources(t, s)
			if got[upgraded] != c.want {
				t.Fatalf("%q, want %q", got[upgraded], c.want)
			}
			if _, listed := got[team]; listed {
				t.Error("the old group is listed next to the new one")
			}
			// What was read before stays readable, as long as the group is.
			if now := len(must(s.Recent(ctx, team, time.Unix(0, 0), 10))); syncs(c.want) && now != had {
				t.Errorf("%d old messages, had %d", now, had)
			}
			on := syncs(c.want)
			for _, flip := range []bool{!on, on, !on} { // the user decides, and the next lists don't undo it
				if _, err := s.SetChatsSync(ctx, []int64{upgraded}, flip); err != nil {
					t.Fatal(err)
				}
				upgrade(t, s)
				ids := readable(t, s)
				if slices.Contains(ids, upgraded) != flip || slices.Contains(ids, team) != flip {
					t.Fatalf("switched to %v: readable %v", flip, ids)
				}
			}
		})
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// An older version that opens the index later knows nothing of the upgrade.
func TestUpgradedGroupStaysExcludedInAnOlderVersion(t *testing.T) {
	s := openTest(t)
	seedRules(t, s)
	setRules(t, s, SyncRules{AutoAllGroups: true, ManualExcludeIDs: []int64{team}})
	upgrade(t, s)
	old := func() (r before) {
		t.Helper()
		var raw string
		if err := s.db.QueryRow(`SELECT rules FROM sync_rules`).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	check := func(when string, want bool) {
		t.Helper()
		for _, id := range []int64{team, upgraded} {
			if old().reads(Chat{ID: id, Kind: KindGroup}, 0) != want {
				t.Errorf("%s: %d, want readable = %v", when, id, want)
			}
		}
	}
	check("excluded before", false)
	for _, on := range []bool{true, false} { // also if the user decides after the upgrade
		if _, err := s.SetChatsSync(context.Background(), []int64{upgraded}, on); err != nil {
			t.Fatal(err)
		}
		check("switched", on)
	}
}

// As long as nobody knows whether a new supergroup is the upgrade of an excluded
// group, no rule opens it. The user can.
func TestHeldGroup(t *testing.T) {
	s, ctx := openTest(t), context.Background()
	seedRules(t, s)
	setRules(t, s, SyncRules{AutoAllGroups: true, ManualExcludeIDs: []int64{team}})
	list := func(l ChatList) {
		t.Helper()
		l.Chats = []Chat{{ID: upgraded, Kind: KindGroup, Title: "New"}}
		if err := s.SaveChatList(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when, want string) {
		t.Helper()
		if got := sources(t, s)[upgraded]; got != want {
			t.Errorf("%s: %s, want %s", when, got, want)
		}
	}
	list(ChatList{Held: []int64{upgraded}})
	check("held", SourceExcluded)
	list(ChatList{})
	check("a list that can't tell", SourceExcluded)
	if _, err := s.SetChatsSync(ctx, []int64{upgraded}, true); err != nil {
		t.Fatal(err)
	}
	check("the user opened it", SourceAuto)
	list(ChatList{Held: []int64{upgraded}})
	list(ChatList{Released: []int64{upgraded}})
	check("another group", SourceAuto)
	list(ChatList{Held: []int64{upgraded}})
	list(ChatList{Released: []int64{upgraded}, Moved: map[int64]int64{team: upgraded}})
	check("the excluded one", SourceExcluded)
	if r, _ := s.SyncRules(ctx); !slices.Equal(r.ManualExcludeIDs, []int64{upgraded}) {
		t.Errorf("%+v", r)
	}
}

// An older version lists a group and its upgrade. If the user excludes one of
// them there, both are out here.
func TestExcludedInAnOlderVersion(t *testing.T) {
	s := openTest(t)
	seedRules(t, s)
	setRules(t, s, SyncRules{AutoAllGroups: true})
	upgrade(t, s)
	store2(t, s, fmt.Sprintf(`{"auto_all_groups":true,"manual_exclude_ids":[%d],"manual_include_ids":[%d]}`, team, upgraded))
	upgrade(t, s)
	wantReadable(t, s, "back again", ops)
	// Opening the old one there opens nothing new here.
	store2(t, s, fmt.Sprintf(`{"manual_include_ids":[%d]}`, team))
	upgrade(t, s)
	wantReadable(t, s, "included", []int64{}...)
}

// An older version puts the direct messages of a channel into a folder that has
// all groups.
func TestOlderVersionWorksOutFoldersItself(t *testing.T) {
	s := openTest(t)
	seedKinds(t, s)
	if err := s.SetFolderMembers(t.Context(), map[int][]int64{7: {team, ops}}); err != nil {
		t.Fatal(err)
	}
	setRules(t, s, SyncRules{AutoFolderIDs: []int{7}})
	var raw string
	var old before
	if err := s.db.QueryRow(`SELECT rules FROM sync_rules`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(raw), &old); err != nil {
		t.Fatal(err)
	}
	if old.reads(Chat{ID: posts, Kind: KindGroup}, 7) || !old.reads(Chat{ID: team, Kind: KindGroup}, 7) {
		t.Fatalf("%+v", old)
	}
}

// A chat list that was read before the upgrade is saved after it.
func TestListFromBeforeTheUpgradeDeletesNothing(t *testing.T) {
	s, ctx := openTest(t), context.Background()
	seedRules(t, s)
	setRules(t, s, SyncRules{AutoAllGroups: true})
	_, _ = s.InsertMessages(ctx, []Message{{ChatID: team, ID: 900, Date: t0, Text: "before"}})
	had := len(must(s.Recent(ctx, team, time.Unix(0, 0), 10)))
	if err := s.MoveGroups(ctx, map[int64]int64{team: upgraded}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveChatList(ctx, ChatList{Complete: true, Chats: []Chat{{ID: team, Kind: KindGroup, Title: "Team"}}}); err != nil {
		t.Fatal(err)
	}
	if now := len(must(s.Recent(ctx, team, time.Unix(0, 0), 10))); had == 0 || now != had {
		t.Fatalf("%d messages, had %d", now, had)
	}
}

// The first message of the new supergroup can arrive before anybody says which
// group it was. As long as one that is excluded might be it, it waits.
func TestNewSupergroupWaitsForTheChatList(t *testing.T) {
	s, ctx := openTest(t), context.Background()
	seedRules(t, s)
	setRules(t, s, SyncRules{AutoAllGroups: true, ManualExcludeIDs: []int64{team}})
	fresh := Chat{ID: upgraded, Kind: KindGroup, Title: "Team"}
	if added, err := s.EnsureChat(ctx, fresh); err != nil || !added {
		t.Fatalf("%v %v", added, err)
	}
	if got := sources(t, s); got[upgraded] != SourceExcluded {
		t.Fatalf("%v", got)
	}
	if n, _ := s.InsertMessages(ctx, []Message{{ChatID: upgraded, ID: 1, Date: t0, Text: "x"}}); n != 0 {
		t.Fatal("stored a message of a group that may be excluded")
	}
	if err := s.MoveGroups(ctx, map[int64]int64{team: upgraded}); err != nil {
		t.Fatal(err)
	}
	if got := sources(t, s); got[upgraded] != SourceExcluded || len(must(s.SyncRules(ctx)).ManualExcludeIDs) != 1 {
		t.Fatalf("%v", got)
	}
	// Any other new group is kept as before.
	if added, err := s.EnsureChat(ctx, Chat{ID: -31, Kind: KindGroup, Title: "New"}); err != nil || !added {
		t.Fatalf("%v %v", added, err)
	}
}

// Nothing the user is no longer in stays readable; the choice about it does.
func TestGoneGroupIsRemoved(t *testing.T) {
	s, ctx := openTest(t), context.Background()
	seedRules(t, s)
	setRules(t, s, SyncRules{AutoAllGroups: true, ManualExcludeIDs: []int64{ops}})
	upgrade(t, s)
	setRules(t, s, SyncRules{AutoAllGroups: true})
	_, _ = s.InsertMessages(ctx, []Message{{ChatID: upgraded, ID: 1, Date: t0, Text: "secret plan"}, {ChatID: team, ID: 1, Date: t0, Text: "older secret plan"}})
	setRules(t, s, SyncRules{AutoAllGroups: true, ManualExcludeIDs: []int64{ops}})
	if err := s.RemoveChats(ctx, []int64{upgraded, ops, codes, alice}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Search(ctx, "secret", 0, 10); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	got := sources(t, s)
	if _, there := got[alice]; !there || len(got) != 3 { // alice, bob, news: people are never removed
		t.Fatalf("%v", got)
	}
	// Back in the group: excluded as it was.
	_ = s.UpsertChats(ctx, []Chat{{ID: ops, Kind: KindGroup, Title: "Ops"}})
	if got := sources(t, s); got[ops] != SourceExcluded {
		t.Fatalf("%v", got)
	}
}

// Channels post a lot. They have few places of their own and take none from
// the groups and people.
func TestChannelsDoNotCrowdOutGroups(t *testing.T) {
	var chats []Chat
	for i := range 100 {
		chats = append(chats, Chat{ID: int64(-1000000001000 - i), Kind: KindChannel, SyncSource: SourceAuto, Selected: true})
	}
	for i := range 40 {
		chats = append(chats, Chat{ID: int64(-1 - i), Kind: KindGroup, SyncSource: SourceAuto, Selected: true})
	}
	n := map[string]int{}
	for _, c := range BackfillPlan(chats) {
		n[c.Kind]++
	}
	if n[KindChannel] != MaxChannelBackfill || n[KindGroup] != MaxAutoBackfill {
		t.Fatalf("%v", n)
	}
}

// The user has to be able to tell what is missing.
//
// Being among the most recent chats is not enough: -2 is, but its history was
// not fetched yet.
func TestLiveSince(t *testing.T) {
	s, ctx := openTest(t), context.Background()
	var chats []Chat
	for i := 1; i <= MaxAutoBackfill+2; i++ {
		chats = append(chats, Chat{ID: int64(-i), Kind: KindGroup, Title: fmt.Sprint(i), LastMessageAt: t0.Add(-time.Duration(i) * time.Minute)})
	}
	_ = s.UpsertChats(ctx, chats)
	setRules(t, s, SyncRules{AutoAllGroups: true})
	last := int64(-MaxAutoBackfill - 2)
	_, _ = s.InsertMessages(ctx, []Message{{ChatID: last, ID: 2, Date: t0.Add(time.Hour), Text: "b"}, {ChatID: last, ID: 1, Date: t0, Text: "a"}, {ChatID: -1, ID: 1, Date: t0, Text: "a"}})
	for _, id := range []int64{-1, last} {
		if err := s.SetCursor(ctx, id, 1); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range map[int64]Coverage{last: {Partial: true, Since: t0}, last + 1: {Partial: true}, -1: {}, -2: {Partial: true}} {
		if got, err := s.Coverage(ctx, id); err != nil || got.Partial != want.Partial || !got.Since.Equal(want.Since) {
			t.Errorf("%d: %+v %v, want %+v", id, got, err, want)
		}
	}
}

// Names prove nothing: the same, none or a very long one, each chat has its id.
func TestOddTitles(t *testing.T) {
	s, ctx := openTest(t), context.Background()
	_ = s.UpsertChats(ctx, []Chat{{ID: -1, Kind: KindGroup, Title: "Team"}, {ID: -2, Kind: KindGroup, Title: "Team"}, {ID: -3, Kind: KindGroup}, {ID: -4, Kind: KindGroup, Title: strings.Repeat("长", 5000)}})
	for _, id := range []int64{-1, -2, -3, -4} {
		setRules(t, s, SyncRules{ManualIncludeIDs: []int64{id}})
		wantReadable(t, s, "one of them", id)
	}
}
