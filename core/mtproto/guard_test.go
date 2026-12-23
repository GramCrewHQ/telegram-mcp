package mtproto

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// recorder is a fake network: it records every request that reaches it.
type recorder struct {
	mu    sync.Mutex
	calls []uint32
	reply func(input bin.Encoder, output bin.Decoder) error
}

func (r *recorder) Invoke(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
	r.mu.Lock()
	if o, ok := input.(interface{ TypeID() uint32 }); ok {
		r.calls = append(r.calls, o.TypeID())
	}
	r.mu.Unlock()
	if r.reply != nil {
		return r.reply(input, output)
	}
	return nil
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func TestGuardBlocksReadReceiptsBeforeNetwork(t *testing.T) {
	net := &recorder{}
	api := tg.NewClient(Chain(net, Guard()))
	ctx := context.Background()
	peer := &tg.InputPeerUser{UserID: 1, AccessHash: 2}
	ch := &tg.InputChannel{ChannelID: 3, AccessHash: 4}

	calls := map[string]func() error{
		"messages.readHistory": func() error {
			_, err := api.MessagesReadHistory(ctx, &tg.MessagesReadHistoryRequest{Peer: peer, MaxID: 10})
			return err
		},
		"channels.readHistory": func() error {
			_, err := api.ChannelsReadHistory(ctx, &tg.ChannelsReadHistoryRequest{Channel: ch, MaxID: 10})
			return err
		},
		"messages.readMessageContents": func() error {
			_, err := api.MessagesReadMessageContents(ctx, []int{1})
			return err
		},
		"channels.readMessageContents": func() error {
			_, err := api.ChannelsReadMessageContents(ctx, &tg.ChannelsReadMessageContentsRequest{Channel: ch, ID: []int{1}})
			return err
		},
		"messages.getMessagesViews(increment)": func() error {
			_, err := api.MessagesGetMessagesViews(ctx, &tg.MessagesGetMessagesViewsRequest{Peer: peer, ID: []int{1}, Increment: true})
			return err
		},
		"messages.readMentions": func() error {
			_, err := api.MessagesReadMentions(ctx, &tg.MessagesReadMentionsRequest{Peer: peer})
			return err
		},
		"messages.readReactions": func() error {
			_, err := api.MessagesReadReactions(ctx, &tg.MessagesReadReactionsRequest{Peer: peer})
			return err
		},
		"stories.readStories": func() error {
			_, err := api.StoriesReadStories(ctx, &tg.StoriesReadStoriesRequest{Peer: peer, MaxID: 1})
			return err
		},
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, ErrForbiddenReadReceipt) {
			t.Errorf("%s: want ErrForbiddenReadReceipt, got %v", name, err)
		}
	}
	if net.count() != 0 {
		t.Fatalf("blocked requests reached the network: %d", net.count())
	}
}

func TestGuardBlocksSending(t *testing.T) {
	net := &recorder{}
	api := tg.NewClient(Chain(net, Guard()))
	ctx := context.Background()
	peer := &tg.InputPeerUser{UserID: 1, AccessHash: 2}
	_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{Peer: peer, Message: "hi", RandomID: 1})
	if !errors.Is(err, ErrForbiddenWrite) {
		t.Fatalf("sendMessage: %v", err)
	}
	_, err = api.MessagesSetTyping(ctx, &tg.MessagesSetTypingRequest{Peer: peer, Action: &tg.SendMessageTypingAction{}})
	if !errors.Is(err, ErrForbiddenWrite) {
		t.Fatalf("setTyping: %v", err)
	}
	if net.count() != 0 {
		t.Fatal("blocked write reached the network")
	}
}

func TestGuardAllowsSafeCalls(t *testing.T) {
	net := &recorder{}
	api := tg.NewClient(Chain(net, Guard()))
	ctx := context.Background()
	peer := &tg.InputPeerUser{UserID: 1, AccessHash: 2}
	if _, err := api.MessagesSaveDraft(ctx, &tg.MessagesSaveDraftRequest{Peer: peer, Message: "draft"}); err != nil {
		t.Fatal(err)
	}
	// Views without increment are a plain read.
	_, _ = api.MessagesGetMessagesViews(ctx, &tg.MessagesGetMessagesViewsRequest{Peer: peer, ID: []int{1}})
	if net.count() != 2 {
		t.Fatalf("safe calls must pass through, got %d", net.count())
	}
}

// Only the auth.* calls of QR and phone code sign-in, the 2FA password, DC transfer and
// sign-out reach Telegram; every other one is blocked, including methods a
// later gotd adds.
func TestGuardAuthMethods(t *testing.T) {
	allowed := map[string]bool{
		"auth.exportLoginToken": true, "auth.importLoginToken": true, "auth.checkPassword": true,
		"auth.sendCode": true, "auth.signIn": true, "auth.cancelCode": true,
		"auth.exportAuthorization": true, "auth.importAuthorization": true,
		"auth.bindTempAuthKey": true, "auth.logOut": true,
	}
	seen := map[string]bool{}
	for _, ctor := range tg.TypesConstructorMap() {
		obj := ctor()
		name := MethodName(obj)
		if !strings.HasPrefix(name, "auth.") || !strings.HasSuffix(fmt.Sprintf("%T", obj), "Request") {
			continue
		}
		seen[name] = true
		net := &recorder{}
		err := Chain(net, Guard()).Invoke(context.Background(), obj, nil)
		if allowed[name] {
			if err != nil || net.count() != 1 {
				t.Errorf("%s must pass: err=%v, %d sent", name, err, net.count())
			}
		} else if !errors.Is(err, ErrForbiddenWrite) || net.count() != 0 {
			t.Errorf("%s must be blocked: err=%v, %d sent", name, err, net.count())
		}
	}
	for name := range allowed {
		if !seen[name] {
			t.Errorf("%s is not a Telegram method", name)
		}
	}
	// By name, so a rename in gotd can't drop them from the loop unnoticed.
	// The check* ones look like reads.
	for _, name := range []string{
		"auth.resetAuthorizations", "auth.dropTempAuthKeys", "auth.importBotAuthorization", "auth.acceptLoginToken",
		"auth.signUp", "auth.resendCode", "auth.requestFirebaseSms", "auth.reportMissingCode", "auth.recoverPassword", "auth.requestPasswordRecovery",
		"auth.importWebTokenAuthorization", "auth.resetLoginEmail", "auth.checkRecoveryPassword", "auth.checkPaidAuth", "auth.unknown",
	} {
		if err := Policy(name); !errors.Is(err, ErrForbiddenWrite) {
			t.Errorf("%s must be blocked: %v", name, err)
		}
	}
}

type fakeClock struct {
	mu    sync.Mutex
	now   time.Time
	slept []time.Duration
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.slept = append(c.slept, d)
	c.now = c.now.Add(d)
	return ctx.Err()
}

func TestRateLimitOneRequestPerSecond(t *testing.T) {
	clk := &fakeClock{now: time.Unix(1000, 0)}
	net := &recorder{}
	api := tg.NewClient(Chain(net, RateLimit(time.Second, 1, clk.Now, clk.Sleep)))
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		_, _ = api.MessagesSaveDraft(ctx, &tg.MessagesSaveDraftRequest{Peer: &tg.InputPeerSelf{}, Message: "x"})
	}
	if got := clk.Now().Sub(time.Unix(1000, 0)); got < 2*time.Second {
		t.Fatalf("3 requests must span >= 2s, spanned %v (sleeps %v)", got, clk.slept)
	}
	if net.count() != 3 {
		t.Fatal("all requests should eventually pass")
	}
}

// The production limiter: 3 requests at once, then 2 a second; an idle
// spell refills the burst but never more than that.
func TestRateLimitBurstThenSteady(t *testing.T) {
	start := time.Unix(1000, 0)
	clk := &fakeClock{now: start}
	var sent []time.Duration
	net := &recorder{reply: func(bin.Encoder, bin.Decoder) error { sent = append(sent, clk.Now().Sub(start)); return nil }}
	api := tg.NewClient(Chain(net, RateLimit(requestInterval, requestBurst, clk.Now, clk.Sleep)))
	call := func(n int) {
		for i := 0; i < n; i++ {
			_, _ = api.MessagesGetHistory(context.Background(), &tg.MessagesGetHistoryRequest{Peer: &tg.InputPeerSelf{}})
		}
	}
	call(6)
	_ = clk.Sleep(context.Background(), time.Hour)
	call(4)
	ms := func(v int) time.Duration { return time.Duration(v) * time.Millisecond }
	idle := time.Hour + ms(1500)
	want := []time.Duration{0, 0, 0, ms(500), ms(1000), ms(1500), idle, idle, idle, idle + ms(500)}
	if !slices.Equal(sent, want) {
		t.Fatalf("sent at %v\nwant    %v", sent, want)
	}
}

// sendTimes runs n callers at once through the production limiter (in fake
// time) and returns when each request left.
func sendTimes(n int, sleep SleepFunc) []time.Duration {
	start := time.Now()
	var mu sync.Mutex
	var sent []time.Duration
	net := &recorder{reply: func(bin.Encoder, bin.Decoder) error {
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, time.Since(start))
		return nil
	}}
	api := tg.NewClient(Chain(net, RateLimit(requestInterval, requestBurst, time.Now, sleep)))
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Go(func() {
			_, _ = api.MessagesGetHistory(context.Background(), &tg.MessagesGetHistoryRequest{Peer: &tg.InputPeerSelf{}})
		})
	}
	wg.Wait()
	return sent
}

// Callers at the same moment share one bucket.
func TestRateLimitSharedByConcurrentCallers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sent := sendTimes(20, RealSleep)
		for i, at := range sent {
			if want := time.Duration(max(0, i-requestBurst+1)) * requestInterval; at != want {
				t.Fatalf("request %d left at %v, want %v (%v)", i, at, want, sent)
			}
		}
		if len(sent) != 20 {
			t.Fatalf("%d sent", len(sent))
		}
	})
}

// Waiters that wake late (the computer slept) do not all go at once.
func TestRateLimitLateWakeKeepsTheBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		wake := time.Now().Add(time.Hour)
		sent := sendTimes(10, func(ctx context.Context, d time.Duration) error {
			return RealSleep(ctx, max(d, time.Until(wake)))
		})
		for i := requestBurst; i < len(sent); i++ {
			if sent[i]-sent[i-requestBurst] < requestInterval {
				t.Fatalf("more than %d at once: %v", requestBurst, sent)
			}
		}
	})
}

// A caller that gives up while waiting takes no turn.
func TestRateLimitCancelledWaiterTakesNoTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		api := tg.NewClient(Chain(&recorder{}, RateLimit(requestInterval, 1, time.Now, RealSleep)))
		call := func(ctx context.Context) {
			_, _ = api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: &tg.InputPeerSelf{}})
		}
		call(context.Background())
		gone, cancel := context.WithCancel(context.Background())
		cancel()
		for i := 0; i < 5; i++ {
			call(gone)
		}
		call(context.Background())
		if got := time.Since(start); got != requestInterval {
			t.Fatalf("waited %v behind callers that had left", got)
		}
	})
}

func TestFloodWaitRetriesThenGivesUp(t *testing.T) {
	clk := &fakeClock{now: time.Unix(1000, 0)}
	fails := 2
	net := &recorder{reply: func(bin.Encoder, bin.Decoder) error {
		if fails > 0 {
			fails--
			return tgerr.New(420, "FLOOD_WAIT_7")
		}
		return nil
	}}
	api := tg.NewClient(Chain(net, FloodWait(3, time.Minute, clk.Sleep)))
	ctx := context.Background()
	if _, err := api.MessagesSaveDraft(ctx, &tg.MessagesSaveDraftRequest{Peer: &tg.InputPeerSelf{}, Message: "x"}); err != nil {
		t.Fatalf("should succeed after waiting: %v", err)
	}
	if net.count() != 3 || len(clk.slept) != 2 || clk.slept[0] < 7*time.Second {
		t.Fatalf("calls=%d sleeps=%v", net.count(), clk.slept)
	}

	// A wait longer than the cap is returned immediately, not slept on.
	net2 := &recorder{reply: func(bin.Encoder, bin.Decoder) error { return tgerr.New(420, "FLOOD_WAIT_3600") }}
	clk2 := &fakeClock{}
	api2 := tg.NewClient(Chain(net2, FloodWait(3, time.Minute, clk2.Sleep)))
	_, err := api2.MessagesSaveDraft(ctx, &tg.MessagesSaveDraftRequest{Peer: &tg.InputPeerSelf{}, Message: "x"})
	if _, ok := tgerr.AsFloodWait(err); !ok || len(clk2.slept) != 0 || net2.count() != 1 {
		t.Fatalf("err=%v sleeps=%v calls=%d", err, clk2.slept, net2.count())
	}
}

// Every Telegram method is classified; only reads, session plumbing and
// saveDraft may pass, and every read/send/edit/delete verb is blocked.
func TestPolicyCoversEveryTelegramMethod(t *testing.T) {
	allowed := 0
	for id, ctor := range tg.TypesConstructorMap() {
		obj := ctor()
		if !strings.HasSuffix(fmt.Sprintf("%T", obj), "Request") {
			continue
		}
		name := MethodName(obj)
		if name == "" {
			t.Fatalf("no name for %#x", id)
		}
		_, action, _ := strings.Cut(name, ".")
		err := check(obj)
		switch {
		case strings.HasPrefix(name, "auth."):
			// TestGuardAuthMethods
		case strings.HasPrefix(action, "read") && !strings.HasPrefix(name, "help."):
			if !errors.Is(err, ErrForbiddenReadReceipt) {
				t.Errorf("%s: want read-receipt block, got %v", name, err)
			}
		case regexp.MustCompile(`^(send|forward|edit|delete|setTyping|markDialogUnread|report|join|leave|update|toggle|vote|install|upload)`).MatchString(action) &&
			!strings.HasPrefix(name, "help.") && !strings.HasPrefix(name, "updates.") && !strings.HasPrefix(name, "langpack."):
			if !errors.Is(err, ErrForbiddenWrite) {
				t.Errorf("%s: want write block, got %v", name, err)
			}
		}
		if err == nil {
			allowed++
		}
	}
	for _, name := range []string{
		"messages.getDialogs", "messages.getHistory", "messages.saveDraft", "updates.getState", "updates.getDifference",
		"auth.exportLoginToken", "auth.importLoginToken", "auth.checkPassword", "auth.logOut", "auth.exportAuthorization",
		"auth.sendCode", "auth.signIn", "auth.cancelCode",
		"auth.importAuthorization", "account.getPassword", "users.getUsers", "help.getConfig",
		// The rest of QR + 2FA + DC migration + sync.
		"help.getNearestDc", "account.getAuthorizations", "messages.getDialogFilters", "channels.getChannels",
		"updates.getChannelDifference", "auth.bindTempAuthKey", "help.getAppConfig",
	} {
		if err := Policy(name); err != nil {
			t.Errorf("%s must be allowed: %v", name, err)
		}
	}
	for _, name := range []string{"messages.sendMessage", "messages.sendEncrypted", "messages.sendScheduledMessages", "messages.sendPaidReaction",
		"stories.sendStory", "stories.sendReaction", "account.updateStatus", "messages.getdialogs", "messages.settings", "contacts.block", "messages.getBotCallbackAnswer", "messages.getInlineBotResults"} {
		if err := Policy(name); err == nil {
			t.Errorf("%s must be blocked", name)
		}
	}
	for _, name := range []string{"feed.readFeed", "messages.readPollVotes", "stories.incrementStoryViews", "messages.viewSponsoredMessage"} {
		if err := Policy(name); !errors.Is(err, ErrForbiddenReadReceipt) {
			t.Errorf("%s must be a read-receipt block: %v", name, err)
		}
	}
	t.Logf("%d methods allowed", allowed)
}
