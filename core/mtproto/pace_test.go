package mtproto

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/GramCrewHQ/telegram-mcp/core/attach"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

var paceChat = store.Chat{ID: 42, Kind: store.KindUser, AccessHash: 7}

// noLimit stands in for the limit that all accounts share.
func noLimit() telegram.Middleware { return limitAll(0, 1, time.Now, RealSleep) }

// floods answers the first len(replies) requests with these errors.
func floods(replies ...string) *recorder {
	return &recorder{reply: func(_ bin.Encoder, out bin.Decoder) error {
		if len(replies) > 0 {
			err := tgerr.New(420, replies[0])
			replies = replies[1:]
			return err
		}
		if b, ok := out.(*tg.BoolBox); ok {
			b.Bool = &tg.BoolTrue{}
		}
		return nil
	}}
}

func wantRetryAfter(t *testing.T, err error, want time.Duration) {
	t.Helper()
	var limited interface{ RetryAfter() time.Duration }
	if !errors.As(err, &limited) || limited.RetryAfter() != want {
		t.Fatalf("want an error to retry after %v, got %v", want, err)
	}
	if _, ok := tgerr.AsFloodWait(err); !ok {
		t.Fatalf("still a FLOOD_WAIT for everybody else: %v", err)
	}
}

func history(ctx context.Context, net tg.Invoker, p *Pace) error {
	_, err := tg.NewClient(Chain(net, p.Middlewares()...)).MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: &tg.InputPeerSelf{}})
	return err
}

// One FLOOD_WAIT stops every request of the account, also on its next
// connection, and none of another account.
func TestFloodWaitIsSharedByTheAccountAcrossConnections(t *testing.T) {
	ctx := context.Background()
	clk := &fakeClock{now: time.Unix(1000, 0)}
	a, b := newPace(clk.Now, clk.Sleep, noLimit()), newPace(clk.Now, clk.Sleep, noLimit())
	net := floods("FLOOD_WAIT_60")
	draft := func(p *Pace) error {
		return NewGateway(tg.NewClient(Chain(net, p.Middlewares()...))).SaveDraft(ctx, paceChat, "hi")
	}
	wantRetryAfter(t, draft(a), 61*time.Second)
	// A new chain is what a new connection gets.
	wantRetryAfter(t, draft(a), 61*time.Second)
	_ = clk.Sleep(ctx, 20*time.Second)
	clk.slept = nil
	wantRetryAfter(t, draft(a), 41*time.Second)
	gw := NewGateway(tg.NewClient(Chain(net, a.Middlewares()...)))
	_, err := gw.ReadAttachment(ctx, paceChat, 5, attach.Options{})
	wantRetryAfter(t, err, 41*time.Second)
	if net.count() != 1 || len(clk.slept) != 0 {
		t.Fatalf("%d requests, slept %v", net.count(), clk.slept)
	}
	if err := draft(b); err != nil || net.count() != 2 {
		t.Fatalf("the other account: %v, %d requests", err, net.count())
	}
	_ = clk.Sleep(ctx, 41*time.Second)
	if err := draft(a); err != nil || net.count() != 3 {
		t.Fatalf("after the wait: %v, %d requests", err, net.count())
	}
}

// Syncing waits like before, and only then asks Telegram again.
func TestSyncWaitsOutTheCooldown(t *testing.T) {
	ctx := context.Background()
	clk := &fakeClock{now: time.Unix(1000, 0)}
	p := newPace(clk.Now, clk.Sleep, noLimit())
	net := floods("FLOOD_WAIT_60")
	if err := history(ctx, net, p); err != nil || net.count() != 2 || clk.Now().Sub(time.Unix(1000, 0)) != 61*time.Second {
		t.Fatalf("%v, %d requests until %v", err, net.count(), clk.Now())
	}
	// Over the limit of five minutes it gives up at once, and so does the next.
	net = floods("FLOOD_WAIT_301")
	for range 2 {
		clk.slept = nil
		if _, flood := tgerr.AsFloodWait(history(ctx, net, p)); !flood || net.count() != 1 || len(clk.slept) != 0 {
			t.Fatalf("%d requests, slept %v", net.count(), clk.slept)
		}
	}
	// A shorter wait never ends a longer one.
	p.cooldown.extend(time.Second)
	if left := p.cooldown.left(); left != 302*time.Second {
		t.Fatal(left)
	}
}

func TestLiveCallSitsOutAShortFloodWait(t *testing.T) {
	clk := &fakeClock{now: time.Unix(1000, 0)}
	net := floods("FLOOD_WAIT_15")
	gw := NewGateway(tg.NewClient(Chain(net, newPace(clk.Now, clk.Sleep, noLimit()).Middlewares()...)))
	if err := gw.SaveDraft(context.Background(), paceChat, "hi"); err != nil || net.count() != 2 || clk.Now().Sub(time.Unix(1000, 0)) != 16*time.Second {
		t.Fatalf("%v, %d requests until %v", err, net.count(), clk.Now())
	}
	net = floods("FLOOD_WAIT_16")
	gw = NewGateway(tg.NewClient(Chain(net, newPace(clk.Now, clk.Sleep, noLimit()).Middlewares()...)))
	wantRetryAfter(t, gw.SaveDraft(context.Background(), paceChat, "hi"), 17*time.Second)
}

// A wait that can't end before the caller's deadline is not begun: the caller
// learns how long to wait instead of a bare timeout.
func TestLiveCallDoesNotWaitPastItsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		gw := NewGateway(tg.NewClient(Chain(floods("FLOOD_WAIT_10"), newPace(time.Now, RealSleep, noLimit()).Middlewares()...)))
		wantRetryAfter(t, gw.SaveDraft(ctx, paceChat, "hi"), 11*time.Second)
		if spent := time.Since(start); spent != 0 {
			t.Fatalf("waited %v", spent)
		}
	})
}

// A sign-in is about a phone number or a code, not about the account. It must
// neither stop the account nor be stopped, and signing out always goes through.
func TestSignInHasNoPartInTheCooldown(t *testing.T) {
	ctx := context.Background()
	clk := &fakeClock{now: time.Unix(1000, 0)}
	p := newPace(clk.Now, clk.Sleep, noLimit())
	net := floods("FLOOD_WAIT_86400")
	api := tg.NewClient(Chain(net, p.Middlewares()...))
	if _, err := api.AuthSendCode(ctx, &tg.AuthSendCodeRequest{}); err == nil || p.cooldown.left() != 0 {
		t.Fatal(err, p.cooldown.left())
	}
	p.cooldown.extend(time.Hour)
	before := net.count()
	_, _ = api.AuthExportLoginToken(ctx, &tg.AuthExportLoginTokenRequest{})
	_, _ = api.AuthLogOut(ctx)
	// Asked once per connection: who is signed in. Without the answer there is
	// no connection to receive messages on.
	_, _ = api.UsersGetUsers(ctx, []tg.InputUserClass{&tg.InputUserSelf{}})
	if net.count() != before+3 {
		t.Fatalf("%d of 3 went through", net.count()-before)
	}
	if _, err := api.UsersGetUsers(ctx, []tg.InputUserClass{&tg.InputUser{UserID: 5}}); err == nil || net.count() != before+3 {
		t.Fatal("any other request waits")
	}
}

// Photo downloads with their own pace stop too, and their pacer is told.
func TestOwnPacingKeepsToTheCooldown(t *testing.T) {
	clk := &fakeClock{now: time.Unix(1000, 0)}
	p := newPace(clk.Now, clk.Sleep, noLimit())
	net := floods("FLOOD_WAIT_60")
	api := tg.NewClient(Chain(net, p.Middlewares()...))
	photo := &tg.UploadGetFileRequest{Location: &tg.InputPeerPhotoFileLocation{Peer: &tg.InputPeerSelf{}, PhotoID: 1}, Limit: MaxPhotoBytes}
	for range 2 {
		_, err := api.UploadGetFile(WithOwnPacing(context.Background(), nil), photo)
		if d, ok := tgerr.AsFloodWait(err); !ok || d != time.Minute || net.count() != 1 || len(clk.slept) != 0 {
			t.Fatalf("%v, %d requests, slept %v", err, net.count(), clk.slept)
		}
	}
}

// They count for the limit of the process, and their pacer is asked once each.
func TestOwnPacingCountsForTheProcess(t *testing.T) {
	start := time.Unix(1000, 0)
	clk := &fakeClock{now: start}
	api := tg.NewClient(Chain(&recorder{}, newPace(clk.Now, clk.Sleep, limitAll(time.Second, 1, clk.Now, clk.Sleep)).Middlewares()...))
	asked := 0
	ctx := WithOwnPacing(context.Background(), func(context.Context) error { asked++; return nil })
	for range 5 {
		_, _ = api.UploadGetFile(ctx, &tg.UploadGetFileRequest{Location: &tg.InputPeerPhotoFileLocation{Peer: &tg.InputPeerSelf{}, PhotoID: 1}, Limit: MaxPhotoBytes})
	}
	if spent := clk.Now().Sub(start); asked != 5 || spent != 4*time.Second {
		t.Fatalf("asked %d times, 5 requests in %v", asked, spent)
	}
}

// A request that will be refused doesn't queue for its turn first, nor take one.
func TestCooldownRefusesBeforeTheLimits(t *testing.T) {
	clk := &fakeClock{now: time.Unix(1000, 0)}
	p := newPace(clk.Now, clk.Sleep, limitAll(time.Hour, 1, clk.Now, clk.Sleep))
	net := &recorder{}
	if err := history(context.Background(), net, p); err != nil { // the bucket is empty now
		t.Fatal(err)
	}
	p.cooldown.extend(time.Minute)
	gw := NewGateway(tg.NewClient(Chain(net, p.Middlewares()...)))
	for range 5 {
		wantRetryAfter(t, gw.SaveDraft(context.Background(), paceChat, "hi"), time.Minute)
	}
	if net.count() != 1 || len(clk.slept) != 0 {
		t.Fatalf("%d requests, slept %v", net.count(), clk.slept)
	}
}

// paced lets accounts make requests at the same time, one after another each,
// and returns when they left (in fake time).
func paced(ctx context.Context, accounts, requests int) []time.Duration {
	start := time.Now()
	var mu sync.Mutex
	var sent []time.Duration
	net := &recorder{reply: func(bin.Encoder, bin.Decoder) error {
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, time.Since(start))
		return nil
	}}
	shared := limitAll(processInterval, processBurst, time.Now, RealSleep)
	var wg sync.WaitGroup
	for range accounts {
		p := newPace(time.Now, RealSleep, shared)
		wg.Go(func() {
			for range requests {
				_ = history(ctx, net, p)
			}
		})
	}
	wg.Wait()
	return sent
}

// The accounts share one app ID, so together they stay under one limit.
func TestAccountsShareTheProcessLimit(t *testing.T) {
	// No account makes more requests than its own limit lets through at once, so
	// only the shared one decides when each of them leaves.
	synctest.Test(t, func(t *testing.T) {
		sent := paced(t.Context(), 20, requestBurst)
		if len(sent) != 20*requestBurst {
			t.Fatalf("%d sent", len(sent))
		}
		for i, at := range sent {
			if want := time.Duration(max(0, i-processBurst+1)) * processInterval; at != want {
				t.Fatalf("request %d left at %v, want %v (%v)", i, at, want, sent)
			}
		}
	})
	// With both limits at work, chance decides which account goes first and so
	// how long all of them take. It never lets more through.
	synctest.Test(t, func(t *testing.T) {
		sent := paced(t.Context(), 5, 10)
		if len(sent) != 5*10 {
			t.Fatalf("%d sent", len(sent))
		}
		for i := range sent {
			for j := i + processBurst; j < len(sent); j++ {
				if least := time.Duration(j-i-processBurst+1) * processInterval; sent[j]-sent[i] < least {
					t.Fatalf("requests %d to %d left within %v, not %v (%v)", i, j, sent[j]-sent[i], least, sent)
				}
			}
		}
	})
}

func TestRunnersKeepTheCooldownOfTheirAccount(t *testing.T) {
	old := NewRunner(RunnerOptions{})
	old.opts.Pace.cooldown.extend(time.Hour)
	if left := NewRunner(RunnerOptions{Pace: old.Pace()}).Pace().cooldown.left(); left < 59*time.Minute {
		t.Fatalf("started again: %v", left)
	}
	fresh := NewRunner(RunnerOptions{})
	if fresh.Pace().cooldown.left() != 0 {
		t.Fatal("another account waits")
	}
	fresh.Pace().Inherit(old.Pace())
	if left := fresh.Pace().cooldown.left(); left < 59*time.Minute {
		t.Fatalf("signed in again: %v", left)
	}
}
