package mtproto

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
)

// folderWorld is a fake Telegram with six dialogs, profile photos and folders.
func folderWorld(t *testing.T, now time.Time) *recorder {
	t.Helper()
	return &recorder{reply: func(in bin.Encoder, out bin.Decoder) error {
		switch in.(type) {
		case *tg.MessagesGetDialogsRequest:
			muted := tg.PeerNotifySettings{}
			muted.SetMuteUntil(int(now.Add(time.Hour).Unix()))
			return respond(&tg.MessagesDialogs{
				Dialogs: []tg.DialogClass{
					&tg.Dialog{Peer: &tg.PeerUser{UserID: 1}, UnreadCount: 3},                              // contact with photo
					&tg.Dialog{Peer: &tg.PeerUser{UserID: 2}},                                              // non-contact, read
					&tg.Dialog{Peer: &tg.PeerUser{UserID: 3}, UnreadCount: 1},                              // bot
					&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 4}, UnreadCount: 9},                        // supergroup
					&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 5}, UnreadCount: 2, NotifySettings: muted}, // channel, muted
					&tg.Dialog{Peer: &tg.PeerChat{ChatID: 6}, UnreadCount: 1, FolderID: 1},                 // archived group
				},
				Users: []tg.UserClass{
					&tg.User{ID: 1, FirstName: "Maya", Contact: true, AccessHash: 11, Photo: &tg.UserProfilePhoto{PhotoID: 501, DCID: 4, StrippedThumb: []byte{1, 2, 3}}},
					&tg.User{ID: 2, FirstName: "Stranger", AccessHash: 12},
					&tg.User{ID: 3, FirstName: "Helper", Bot: true, AccessHash: 13},
				},
				Chats: []tg.ChatClass{
					&tg.Channel{ID: 4, Title: "Product Core", Megagroup: true, AccessHash: 44, Photo: &tg.ChatPhoto{PhotoID: 504, DCID: 2}},
					&tg.Channel{ID: 5, Title: "News", Broadcast: true, AccessHash: 55, Photo: &tg.ChatPhotoEmpty{}},
					&tg.Chat{ID: 6, Title: "Old Group", Photo: &tg.ChatPhotoEmpty{}},
				},
			}, out)
		case *tg.MessagesGetDialogFiltersRequest:
			return respond(&tg.MessagesDialogFilters{Filters: []tg.DialogFilterClass{
				&tg.DialogFilterDefault{},
				// "Work": all groups, except muted/archived, plus Maya, minus Product Core.
				&tg.DialogFilter{ID: 2, Title: tg.TextWithEntities{Text: "Work"}, Groups: true, Broadcasts: true, ExcludeMuted: true, ExcludeArchived: true,
					IncludePeers: []tg.InputPeerClass{&tg.InputPeerUser{UserID: 1, AccessHash: 11}},
					ExcludePeers: []tg.InputPeerClass{&tg.InputPeerChannel{ChannelID: 4, AccessHash: 44}},
				},
				// "People": contacts and non-contacts, unread only.
				&tg.DialogFilter{ID: 3, Title: tg.TextWithEntities{Text: "People"}, Contacts: true, NonContacts: true, ExcludeRead: true},
				// Bots, plus a pinned chat.
				&tg.DialogFilter{ID: 4, Title: tg.TextWithEntities{Text: "Bots"}, Bots: true, PinnedPeers: []tg.InputPeerClass{&tg.InputPeerChat{ChatID: 6}}},
				// A shared folder (chat list): exactly its chats.
				&tg.DialogFilterChatlist{ID: 5, Title: tg.TextWithEntities{Text: "Shared"}, IncludePeers: []tg.InputPeerClass{&tg.InputPeerChannel{ChannelID: 5, AccessHash: 55}}},
				// No title: still listed.
				&tg.DialogFilter{ID: 6, Broadcasts: true},
			}}, out)
		case *tg.UploadGetFileRequest:
			return respond(&tg.UploadFile{Type: &tg.StorageFileJpeg{}, Bytes: []byte("\xff\xd8jpeg\xff\xd9")}, out)
		}
		return fmt.Errorf("unexpected %T", in)
	}}
}

func TestFoldersFollowTelegramRules(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	gw := NewGateway(tg.NewClient(Chain(folderWorld(t, now), Guard())))
	gw.now = func() time.Time { return now }
	ctx := context.Background()
	if _, err := gw.Dialogs(ctx, 100); err != nil {
		t.Fatal(err)
	}
	folders, err := gw.Folders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]int64{}
	for _, f := range folders {
		got[f.Title] = f.ChatIDs
	}
	want := map[string][]int64{
		"Work":     {1},              // groups+channels minus muted (News), archived (Old Group), excluded (Product Core); plus Maya
		"People":   {1},              // Stranger is read, Helper is a bot
		"Bots":     {MarkChat(6), 3}, // pinned chat + the bot
		"Shared":   {MarkChannel(5)}, // chat list: exactly its peers
		"Folder 6": {MarkChannel(5)}, // untitled folder still listed
	}
	for title, ids := range want {
		w := slices.Clone(ids)
		slices.Sort(w)
		if fmt.Sprint(got[title]) != fmt.Sprint(w) {
			t.Errorf("folder %q: got %v, want %v", title, got[title], w)
		}
	}
	if len(folders) != 5 {
		t.Fatalf("the default \"All chats\" folder is not listed: %+v", folders)
	}
}

func TestNoFoldersIsAnEmptyList(t *testing.T) {
	net := &recorder{reply: func(in bin.Encoder, out bin.Decoder) error {
		return respond(&tg.MessagesDialogFilters{Filters: []tg.DialogFilterClass{&tg.DialogFilterDefault{}}}, out)
	}}
	folders, err := NewGateway(tg.NewClient(Chain(net, Guard()))).Folders(context.Background())
	if err != nil || folders == nil || len(folders) != 0 {
		t.Fatalf("%v %v", folders, err)
	}
}

// Profile photos use upload.getFile: a read the guard lets through, sent on
// the photo's data center and paced by the same shared bucket as
// every other call (FileDC wraps the client's own middlewares).
func TestPhotoDownloadIsGuardedAndRateLimited(t *testing.T) {
	if err := Policy("upload.getFile"); err != nil {
		t.Fatalf("upload.getFile must be allowed: %v", err)
	}
	for _, m := range []string{"upload.saveFilePart", "upload.saveBigFilePart", "photos.uploadProfilePhoto", "photos.updateProfilePhoto"} {
		if err := Policy(m); !errors.Is(err, ErrForbiddenWrite) {
			t.Fatalf("%s must stay blocked, got %v", m, err)
		}
	}

	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	clk := &fakeClock{now: now}
	net := folderWorld(t, now)
	// One middleware set, as telegram.Client shares Options.Middlewares
	// between the main connection and FileDC.
	mws := []telegram.Middleware{Guard(), FloodWait(3, time.Minute, clk.Sleep), RateLimit(time.Second, 1, clk.Now, clk.Sleep)}
	gw := NewGateway(tg.NewClient(Chain(net, mws...)))
	gw.now = clk.Now
	var dcs []int
	gw.fileDC = func(ctx context.Context, dc int) (tg.Invoker, error) {
		dcs = append(dcs, dc)
		return Chain(net, mws...), nil
	}
	gw.SetSelf(&tg.User{ID: 77, Self: true, FirstName: "Alex", Photo: &tg.UserProfilePhoto{PhotoID: 900, DCID: 5}})
	ctx := context.Background()
	if _, err := gw.Dialogs(ctx, 100); err != nil {
		t.Fatal(err)
	}
	start := clk.Now()
	for _, id := range []int64{1, MarkChannel(4)} {
		b, err := gw.DownloadPhoto(ctx, id, false)
		if err != nil || string(b) != "\xff\xd8jpeg\xff\xd9" {
			t.Fatalf("photo %d: %q %v", id, b, err)
		}
	}
	if _, err := gw.DownloadPhoto(ctx, 0, true); err != nil {
		t.Fatalf("self photo: %v", err)
	}
	if got := clk.Now().Sub(start); got < 3*time.Second {
		t.Fatalf("3 downloads after a chat list call must span >= 3s, spanned %v", got)
	}
	if fmt.Sprint(dcs) != "[4 2 5]" {
		t.Fatalf("each photo is fetched on its own DC, got %v", dcs)
	}
	if _, err := gw.DownloadPhoto(ctx, 2, false); !errors.Is(err, ErrNoPhoto) {
		t.Fatalf("no photo: %v", err)
	}
	if _, err := gw.DownloadPhoto(ctx, 12345, false); !errors.Is(err, ErrUnknownPeer) {
		t.Fatalf("unknown chat: %v", err)
	}
	ref, err := gw.PhotoRef(1, false)
	if err != nil || ref.ID != 501 || string(ref.Stripped) != "\x01\x02\x03" {
		t.Fatalf("photo ref %+v %v", ref, err)
	}
	if gw.SelfID() != 77 {
		t.Fatal("self id")
	}
	// Only reads went out: the chat list and three upload.getFile calls.
	for _, c := range net.calls {
		if c != tg.MessagesGetDialogsRequestTypeID && c != tg.UploadGetFileRequestTypeID {
			t.Fatalf("unexpected request %#x", c)
		}
	}
}

func TestSyncReportsProgressAndUsesTheLookback(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	api := &fakeAPI{}
	now := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	s := &Syncer{API: api, Store: st, Now: func() time.Time { return now }, MaxDialogs: 10, MaxPerChat: 10, Lookback: func() time.Duration { return 30 * 24 * time.Hour }}
	if _, err := s.RefreshDialogs(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSelected(ctx, []int64{1, -2}); err != nil {
		t.Fatal(err)
	}
	var steps []string
	s.Progress = func(done, total int) { steps = append(steps, fmt.Sprintf("%d/%d", done, total)) }
	if _, err := s.SyncSelected(ctx); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(steps) != "[0/2 1/2 2/2]" {
		t.Fatalf("progress %v", steps)
	}
	for _, since := range api.histSince {
		if !since.Equal(now.Add(-30 * 24 * time.Hour)) {
			t.Fatalf("first sync must look back 30 days, got %v", since)
		}
	}
	chats, _ := st.ListChats(ctx)
	for _, c := range chats {
		if !c.Synced {
			t.Fatalf("chat %d synced once, flag not set", c.ID)
		}
	}
	// Default look-back stays 7 days.
	s.Lookback = nil
	if err := st.ResetCursors(ctx); err != nil {
		t.Fatal(err)
	}
	api.histSince = nil
	if _, err := s.SyncSelected(ctx); err != nil {
		t.Fatal(err)
	}
	if len(api.histSince) != 2 || !api.histSince[0].Equal(now.Add(-Backfill)) {
		t.Fatalf("%v", api.histSince)
	}
}

func TestPauseAndResume(t *testing.T) {
	r := NewRunner(RunnerOptions{Paused: true})
	if !r.Status().SyncPaused || !r.paused() {
		t.Fatal("a runner can start paused (the setting survives restarts)")
	}
	if len(r.syncReq) != 0 {
		t.Fatal("no sync requested yet")
	}
	r.SetPaused(false)
	if r.Status().SyncPaused {
		t.Fatal("resumed")
	}
	if len(r.syncReq) != 1 {
		t.Fatal("resuming catches up right away")
	}
	r.SetPaused(true)
	if !r.Status().SyncPaused {
		t.Fatal("paused")
	}
	if r.Folders() == nil {
		t.Fatal("folders must be an empty list, not nil")
	}
}

func TestLoadFoldersIsCachedAndNeedsASession(t *testing.T) {
	r := NewRunner(RunnerOptions{})
	if f, err := r.LoadFolders(context.Background()); !errors.Is(err, ErrNotReady) || f == nil {
		t.Fatalf("before sign-in: %v %v", f, err)
	}
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	net := folderWorld(t, now)
	gw := NewGateway(tg.NewClient(Chain(net, Guard())))
	gw.now = func() time.Time { return now }
	if _, err := gw.Dialogs(context.Background(), 100); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.gw = gw
	r.mu.Unlock()
	for i := 0; i < 3; i++ {
		f, err := r.LoadFolders(context.Background())
		if err != nil || len(f) != 5 {
			t.Fatalf("%v %v", f, err)
		}
	}
	n := 0
	for _, c := range net.calls {
		if c == tg.MessagesGetDialogFiltersRequestTypeID {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("folders are asked for once per minute, got %d requests", n)
	}
	if len(r.Folders()) != 5 {
		t.Fatal("cached")
	}
}
