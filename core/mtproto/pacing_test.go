package mtproto

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// Profile photos have their own pacer (4 workers, 6 req/s,
// global FLOOD_WAIT back-off), so a photo request it marks skips the
// shared limiter and the sleeping flood-wait retry. Nothing else may.
func TestOwnPacingOnlyFreesMarkedPhotoDownloads(t *testing.T) {
	ctx := context.Background()
	paced := WithOwnPacing(ctx, nil)
	photo := &tg.UploadGetFileRequest{Location: &tg.InputPeerPhotoFileLocation{Peer: &tg.InputPeerSelf{}, PhotoID: 1}, Limit: MaxPhotoBytes}

	clk := &fakeClock{now: time.Unix(1000, 0)}
	net := &recorder{}
	api := tg.NewClient(Chain(net, pacedChain(clk)...))
	for i := 0; i < 5; i++ {
		_, _ = api.UploadGetFile(paced, photo)
	}
	if got := clk.Now().Sub(time.Unix(1000, 0)); got != 0 {
		t.Fatalf("marked photo downloads must not wait for the shared limiter, waited %v", got)
	}

	// Unmarked photo downloads, and marked history reads, keep the 1 req/s limit.
	for i := 0; i < 3; i++ {
		_, _ = api.UploadGetFile(ctx, photo)
	}
	if got := clk.Now().Sub(time.Unix(1000, 0)); got < 2*time.Second {
		t.Fatalf("unmarked getFile must stay at 1 req/s, spanned %v", got)
	}
	start := clk.Now()
	for i := 0; i < 3; i++ {
		_, _ = api.MessagesGetHistory(paced, &tg.MessagesGetHistoryRequest{Peer: &tg.InputPeerSelf{}})
	}
	if got := clk.Now().Sub(start); got < 2*time.Second {
		t.Fatalf("the marker must not free messages.getHistory from 1 req/s, spanned %v", got)
	}
}

func TestOwnPacingReturnsFloodWaitToThePacer(t *testing.T) {
	photo := &tg.UploadGetFileRequest{Location: &tg.InputPeerPhotoFileLocation{Peer: &tg.InputPeerSelf{}, PhotoID: 1}, Limit: MaxPhotoBytes}
	clk := &fakeClock{now: time.Unix(1000, 0)}
	net := &recorder{reply: func(bin.Encoder, bin.Decoder) error { return tgerr.New(420, "FLOOD_WAIT_7") }}
	api := tg.NewClient(Chain(net, pacedChain(clk)...))
	_, err := api.UploadGetFile(WithOwnPacing(context.Background(), nil), photo)
	if d, ok := tgerr.AsFloodWait(err); !ok || d != 7*time.Second || net.count() != 1 || len(clk.slept) != 0 {
		t.Fatalf("FLOOD_WAIT goes straight back to the avatar pacer: err=%v calls=%d sleeps=%v", err, net.count(), clk.slept)
	}
	// The guard still runs first: a marked write is blocked locally.
	_, err = api.MessagesSendMessage(WithOwnPacing(context.Background(), nil), &tg.MessagesSendMessageRequest{Peer: &tg.InputPeerSelf{}, Message: "x", RandomID: 1})
	if err == nil || net.count() != 1 {
		t.Fatalf("marked writes are still blocked: %v", err)
	}
}

// pacedChain is the production chain on a fake clock, at 1 req/s without a
// burst so a request that skips the limiter stands out.
func pacedChain(clk *fakeClock) []telegram.Middleware {
	return []telegram.Middleware{Guard(), FloodWait(3, 5*time.Minute, clk.Sleep), RateLimit(time.Second, 1, clk.Now, clk.Sleep)}
}

// The pacer's wait runs right before a marked photo request leaves (after any
// file DC connect), and an error from it stops the request.
func TestOwnPacingWaitRunsBeforeTheRequest(t *testing.T) {
	photo := &tg.UploadGetFileRequest{Location: &tg.InputPeerPhotoFileLocation{Peer: &tg.InputPeerSelf{}, PhotoID: 1}, Limit: MaxPhotoBytes}
	clk := &fakeClock{now: time.Unix(1000, 0)}
	net := &recorder{}
	api := tg.NewClient(Chain(net, pacedChain(clk)...))
	calls := 0
	paused := errors.New("paused")
	_, err := api.UploadGetFile(WithOwnPacing(context.Background(), func(context.Context) error {
		calls++
		if net.count() != 0 {
			t.Fatal("the wait runs before the request")
		}
		return paused
	}), photo)
	if !errors.Is(err, paused) || calls != 1 || net.count() != 0 {
		t.Fatalf("err=%v calls=%d sent=%d", err, calls, net.count())
	}
}
