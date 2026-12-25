package mtproto

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/gotd/td/tg"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// peerInfo is what the chat list screen needs about a dialog beyond
// store.Chat: its profile photo and the facts Telegram folders filter on.
// Kept in memory only, refreshed with every chat list.
type peerInfo struct {
	input    tg.InputPeerClass
	kind     string
	photo    PhotoRef
	contact  bool
	bot      bool
	archived bool
	muted    bool
	unread   bool
	// recent: among the first of the last chat list, so the four above are
	// right. The others are from an earlier, longer list.
	recent bool
}

// recentDialogs is how many chats every sync round reads. The rest of a long
// list is read once a day (see Syncer.MaxAllDialogs).
const recentDialogs = 300

// PhotoRef identifies a chat's current small profile photo. ID 0 means the
// chat has none (show initials).
type PhotoRef struct {
	ID       int64
	DC       int
	Stripped []byte // tiny inline preview, no request needed
}

func userPhoto(p tg.UserProfilePhotoClass) PhotoRef {
	if ph, ok := p.(*tg.UserProfilePhoto); ok {
		return PhotoRef{ID: ph.PhotoID, DC: ph.DCID, Stripped: ph.StrippedThumb}
	}
	return PhotoRef{}
}

func chatPhoto(p tg.ChatPhotoClass) PhotoRef {
	if ph, ok := p.(*tg.ChatPhoto); ok {
		return PhotoRef{ID: ph.PhotoID, DC: ph.DCID, Stripped: ph.StrippedThumb}
	}
	return PhotoRef{}
}

// info describes the peer of a dialog (ok is false if the entity is missing).
func (e entities) info(p tg.PeerClass) (peerInfo, bool) {
	c, ok := e.chat(p)
	if !ok {
		return peerInfo{}, false
	}
	in, err := InputPeer(c)
	if err != nil {
		return peerInfo{}, false
	}
	pi := peerInfo{input: in, kind: c.Kind}
	switch pp := p.(type) {
	case *tg.PeerUser:
		u := e.users[pp.UserID]
		pi.photo, pi.contact, pi.bot = userPhoto(u.Photo), u.Contact || u.Self, u.Bot
	case *tg.PeerChat:
		pi.photo = chatPhoto(e.chats[pp.ChatID].Photo)
	case *tg.PeerChannel:
		pi.photo = chatPhoto(e.channels[pp.ChannelID].Photo)
	}
	return pi, true
}

// forgetPeers drops chats that are gone.
func (g *Gateway) forgetPeers(ids []int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	left := maps.Clone(g.peers)
	for _, id := range ids {
		delete(left, id)
	}
	g.peers = left
}

// rememberPeers adds the chats of a list to those of earlier ones.
func (g *Gateway) rememberPeers(peers map[int64]peerInfo) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.peers == nil {
		g.peers = map[int64]peerInfo{}
	}
	all := maps.Clone(g.peers) // FolderMembers may be reading the old one
	for id, p := range all {
		p.recent = false
		all[id] = p
	}
	maps.Copy(all, peers)
	g.peers, g.peersLoaded = all, true
}

// inherit takes over the chats that an earlier connection of the same account
// has read.
func (g *Gateway) inherit(old *Gateway) {
	old.mu.Lock()
	peers, self := old.peers, old.selfID
	old.mu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	if self == g.selfID {
		g.peers = maps.Clone(peers)
	}
}

// PeersLoaded reports whether the chat list was read in this session
// (folder members can only be worked out after that).
func (g *Gateway) PeersLoaded() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.peersLoaded
}

// SetSelf records the signed-in account (its photo is "self").
func (g *Gateway) SetSelf(u *tg.User) {
	if u == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.selfID = u.ID
	g.self = peerInfo{input: &tg.InputPeerSelf{}, kind: "user", photo: userPhoto(u.Photo), contact: true}
}

// SelfID is the signed-in account's user id (0 before SetSelf).
func (g *Gateway) SelfID() int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.selfID
}

// ErrUnknownPeer means the chat was not in the last chat list.
var ErrUnknownPeer = errors.New("mtproto: chat not in the chat list yet")

// ErrNoPhoto means the chat has no profile photo.
var ErrNoPhoto = errors.New("mtproto: no profile photo")

func (g *Gateway) peer(id int64, self bool) (peerInfo, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if self {
		return g.self, g.self.input != nil
	}
	p, ok := g.peers[id]
	return p, ok
}

// PhotoRef returns a chat's current photo (self: the signed-in account).
func (g *Gateway) PhotoRef(id int64, self bool) (PhotoRef, error) {
	p, ok := g.peer(id, self)
	if !ok {
		return PhotoRef{}, ErrUnknownPeer
	}
	return p.photo, nil
}

// MaxPhotoBytes bounds one profile photo download (small photos are 160×160
// JPEGs of a few KB; Telegram requires limit to divide 1 MiB).
const MaxPhotoBytes = 1 << 20

// DownloadPhoto fetches the small (160×160) profile photo of a chat with one
// upload.getFile, on the file DC's invoker (fileDC: gotd's cached pool for
// that DC, which follows FILE_MIGRATE and wraps the client's middlewares) or
// on the main API in tests. The guard always applies; the shared limiter and
// flood-wait retries too, unless ctx is marked WithOwnPacing.
func (g *Gateway) DownloadPhoto(ctx context.Context, id int64, self bool) ([]byte, error) {
	p, ok := g.peer(id, self)
	if !ok {
		return nil, ErrUnknownPeer
	}
	if p.photo.ID == 0 {
		return nil, ErrNoPhoto
	}
	api := g.api
	if g.fileDC != nil && p.photo.DC > 0 {
		inv, err := g.fileDC(ctx, p.photo.DC)
		if err != nil {
			return nil, err
		}
		api = tg.NewClient(inv)
	}
	res, err := api.UploadGetFile(ctx, &tg.UploadGetFileRequest{
		Location: &tg.InputPeerPhotoFileLocation{Peer: p.input, PhotoID: p.photo.ID},
		Limit:    MaxPhotoBytes,
	})
	if err != nil {
		return nil, err
	}
	f, ok := res.(*tg.UploadFile)
	if !ok {
		return nil, fmt.Errorf("mtproto: unexpected file answer %T", res)
	}
	if len(f.Bytes) == 0 {
		return nil, ErrNoPhoto
	}
	return f.Bytes, nil
}

// Folder is one of the user's Telegram chat folders.
type Folder struct {
	ID      int     `json:"id"`
	Title   string  `json:"title"`
	ChatIDs []int64 `json:"chat_ids"`
}

// Folders reads the user's chat folders (messages.getDialogFilters) and
// works out which known chats belong to each (see FolderMembers).
func (g *Gateway) Folders(ctx context.Context) ([]Folder, error) {
	res, err := g.FolderFilters(ctx)
	if err != nil {
		return nil, err
	}
	return g.FolderMembers(res, nil), nil
}

// FolderFilters asks Telegram for the folder definitions.
func (g *Gateway) FolderFilters(ctx context.Context) (*tg.MessagesDialogFilters, error) {
	return g.api.MessagesGetDialogFilters(ctx)
}

// FolderMembers works out which known chats (from the last Dialogs) belong
// to each folder, the way Telegram does: pinned and included chats always,
// excluded chats never, otherwise the chat types the folder lists minus
// muted, read or archived chats if it says so. That last part is only known of
// the most recent chats, so such a folder has no others. A folder can still name
// a group by its id from before an upgrade: moved has old id to new id. No network.
func (g *Gateway) FolderMembers(res *tg.MessagesDialogFilters, moved map[int64]int64) []Folder {
	g.mu.Lock()
	peers, selfID := g.peers, g.selfID
	g.mu.Unlock()
	out := []Folder{}
	for _, fc := range res.Filters {
		// ChatIDs come from a map: sort them below for a stable answer.
		var (
			f            Folder
			pinned, incl []tg.InputPeerClass
			excl         []tg.InputPeerClass
			df           *tg.DialogFilter
		)
		switch v := fc.(type) {
		case *tg.DialogFilter:
			f = Folder{ID: v.ID, Title: strings.TrimSpace(v.Title.Text)}
			pinned, incl, excl, df = v.PinnedPeers, v.IncludePeers, v.ExcludePeers, v
		case *tg.DialogFilterChatlist:
			f = Folder{ID: v.ID, Title: strings.TrimSpace(v.Title.Text)}
			pinned, incl = v.PinnedPeers, v.IncludePeers
		default: // the built-in "All chats"
			continue
		}
		if f.Title == "" {
			f.Title = fmt.Sprintf("Folder %d", f.ID)
		}
		named := func(list []tg.InputPeerClass) map[int64]bool {
			ids := map[int64]bool{}
			for _, p := range list {
				id := inputPeerID(p, selfID)
				if to, ok := moved[id]; ok {
					id = to
				}
				if id != 0 && id != store.TelegramServiceNotificationsUserID {
					ids[id] = true
				}
			}
			return ids
		}
		in, excluded := named(slices.Concat(pinned, incl)), named(excl)
		f.ChatIDs = []int64{}
		for _, to := range moved { // named in the folder, but not in a chat list yet
			if _, known := peers[to]; in[to] && !known {
				f.ChatIDs = append(f.ChatIDs, to)
			}
		}
		for id, p := range peers {
			if to, ok := moved[id]; ok {
				// The old group stands for the new one until that is listed.
				if _, known := peers[to]; known || in[to] {
					continue
				}
				id = to
			}
			if in[id] || (!excluded[id] && df != nil && matches(df, p)) {
				f.ChatIDs = append(f.ChatIDs, id)
			}
		}
		slices.Sort(f.ChatIDs)
		f.ChatIDs = slices.Compact(f.ChatIDs)
		out = append(out, f)
	}
	return out
}

func matches(f *tg.DialogFilter, p peerInfo) bool {
	typeOK := false
	switch p.kind {
	case "user":
		typeOK = (p.bot && f.Bots) || (!p.bot && p.contact && f.Contacts) || (!p.bot && !p.contact && f.NonContacts)
	case "group":
		typeOK = f.Groups
	case "channel":
		typeOK = f.Broadcasts
	}
	if !typeOK {
		return false
	}
	if (f.ExcludeMuted || f.ExcludeRead || f.ExcludeArchived) && !p.recent {
		return false
	}
	return !(f.ExcludeMuted && p.muted) && !(f.ExcludeRead && !p.unread) && !(f.ExcludeArchived && p.archived)
}

func inputPeerID(p tg.InputPeerClass, selfID int64) int64 {
	switch v := p.(type) {
	case *tg.InputPeerUser:
		return MarkUser(v.UserID)
	case *tg.InputPeerChat:
		return MarkChat(v.ChatID)
	case *tg.InputPeerChannel:
		return MarkChannel(v.ChannelID)
	case *tg.InputPeerSelf:
		return selfID
	}
	return 0
}

func dialogInfo(e entities, d *tg.Dialog, now time.Time) (peerInfo, bool) {
	pi, ok := e.info(d.Peer)
	if !ok {
		return pi, false
	}
	pi.archived = d.FolderID == 1
	pi.muted = d.NotifySettings.MuteUntil > int(now.Unix())
	pi.unread = d.UnreadCount > 0 || d.UnreadMark
	return pi, true
}
