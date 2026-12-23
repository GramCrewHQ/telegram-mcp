package mtproto

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"

	"github.com/GramCrewHQ/telegram-mcp/core/attach"
	"github.com/GramCrewHQ/telegram-mcp/core/safety"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// Only profile photos and the file that read_attachment was asked for can be
// downloaded, and nothing else in upload.* passes.
func TestGuardLetsNoOtherFileThrough(t *testing.T) {
	net := &recorder{}
	api := tg.NewClient(Chain(net, Guard()))
	ctx := context.Background()
	for _, l := range []tg.InputFileLocationClass{
		nil, &tg.InputDocumentFileLocation{ID: 1}, &tg.InputPhotoFileLocation{ID: 1}, &tg.InputFileLocation{}, &tg.InputEncryptedFileLocation{},
		&tg.InputSecureFileLocation{}, &tg.InputTakeoutFileLocation{}, &tg.InputPhotoLegacyFileLocation{}, &tg.InputStickerSetThumb{}, &tg.InputGroupCallStream{},
	} {
		if _, err := api.UploadGetFile(ctx, &tg.UploadGetFileRequest{Location: l, Limit: 4096}); !errors.Is(err, ErrForbiddenFile) {
			t.Errorf("%T: %v", l, err)
		}
	}
	for _, name := range []string{"upload.getWebFile", "upload.getCdnFile", "upload.getCdnFileHashes", "upload.getFileHashes"} {
		if err := Policy(name); !errors.Is(err, ErrForbiddenFile) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if net.count() != 0 {
		t.Fatalf("%d request(s) reached Telegram", net.count())
	}
	if _, err := api.UploadGetFile(ctx, &tg.UploadGetFileRequest{Location: &tg.InputPeerPhotoFileLocation{Peer: &tg.InputPeerSelf{}, PhotoID: 1}}); err != nil || net.count() != 1 {
		t.Errorf("profile photo: %v", err)
	}
	// It tells whether a private chat is protected. A plain read.
	if err := Policy("users.getFullUser"); err != nil {
		t.Error(err)
	}
}

// The whole way through the production guard: which requests a read needs, on
// which data center, and that none of them marks anything as read.
func TestReadAttachmentThroughTheGuard(t *testing.T) {
	voice := append([]byte("OggS\x00"), make([]byte, 2<<20)...)
	doc := &tg.MessageMediaDocument{Voice: true}
	doc.SetDocument(&tg.Document{ID: 7, AccessHash: 8, DCID: 4, MimeType: "audio/ogg", Size: int64(len(voice)), Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeAudio{Voice: true, Duration: 60}}})
	m := &tg.Message{ID: 30, PeerID: &tg.PeerUser{UserID: 5}, MediaUnread: true}
	m.SetMedia(doc)
	var asked []string
	net := &recorder{reply: func(in bin.Encoder, out bin.Decoder) error {
		asked = append(asked, MethodName(in))
		switch r := in.(type) {
		case *tg.MessagesGetHistoryRequest:
			return respond(&tg.MessagesMessages{Messages: []tg.MessageClass{m}}, out)
		case *tg.UsersGetFullUserRequest:
			return respond(&tg.UsersUserFull{FullUser: tg.UserFull{ID: 5}}, out)
		case *tg.UploadGetFileRequest:
			rest := voice[min(int(r.Offset), len(voice)):]
			return respond(&tg.UploadFile{Type: &tg.StorageFileUnknown{}, Bytes: rest[:min(len(rest), r.Limit)]}, out)
		}
		return errors.New("unexpected request")
	}}
	clk := &fakeClock{now: time.Unix(1000, 0)}
	mws := []telegram.Middleware{Guard(), FloodWait(3, time.Minute, clk.Sleep), RateLimit(time.Second, 1, clk.Now, clk.Sleep)}
	gw := NewGateway(tg.NewClient(Chain(net, mws...)))
	var dcs []int
	gw.fileDC = func(ctx context.Context, dc int) (tg.Invoker, error) {
		dcs = append(dcs, dc)
		return Chain(net, mws...), nil
	}
	r, err := gw.ReadAttachment(context.Background(), store.Chat{ID: 5, Kind: store.KindUser, AccessHash: 6}, 30, attach.Options{Filters: safety.DefaultFilters()})
	if err != nil || len(r.Content) != 2 || !bytes.Equal(r.Content[1].Data, voice) {
		t.Fatalf("%v, %d blocks", err, len(r.Content))
	}
	if want := []string{"messages.getHistory", "users.getFullUser", "upload.getFile", "upload.getFile", "upload.getFile"}; !slices.Equal(asked, want) || fmt.Sprint(dcs) != "[4]" {
		t.Errorf("asked %v on %v", asked, dcs)
	}
	if spent := clk.Now().Sub(time.Unix(1000, 0)); spent < 4*time.Second {
		t.Errorf("5 requests in %v: the limiter was skipped", spent)
	}
	if _, err := gw.ReadAttachment(context.Background(), store.Chat{ID: 777000, Kind: store.KindUser}, 30, attach.Options{}); err == nil || len(asked) != 5 {
		t.Errorf("service chat: %v", err)
	}
}

func TestMessagesCarryTheirAttachment(t *testing.T) {
	media := &tg.MessageMediaDocument{}
	media.SetDocument(&tg.Document{MimeType: "application/pdf", Size: 9, Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: "Q3.pdf"}}})
	for text, want := range map[string]string{"": "[attachment]", "the quote": "the quote"} {
		m := &tg.Message{ID: 1, PeerID: &tg.PeerUser{UserID: 1}, Message: text}
		m.SetMedia(media)
		got, ok := MessageFromUpdate(tg.Entities{}, m)
		if !ok || got.Text != want || got.Attachment == nil || *got.Attachment != (attach.Info{Kind: "file", Name: "Q3.pdf", MIME: "application/pdf", Size: 9}) {
			t.Errorf("%q: %+v", text, got)
		}
	}
}
