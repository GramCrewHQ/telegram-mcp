package mtproto

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// All accounts use the same app ID, which Telegram limits too. One or two busy
// accounts never notice this limit; five that catch up at once do.
const (
	processInterval = time.Second / 6
	processBurst    = 8
)

var processLimit = limitAll(processInterval, processBurst, time.Now, RealSleep)

// Pace is how fast one account may ask Telegram, and until when it may not ask
// at all. It outlives connections: a reconnect must not start with a full
// bucket, or knock again while Telegram has the account wait.
type Pace struct {
	cooldown *cooldown
	chain    []telegram.Middleware
}

// NewPace returns the pace of an account that made no request yet.
func NewPace() *Pace { return newPace(time.Now, RealSleep, processLimit) }

func newPace(now func() time.Time, sleep SleepFunc, shared telegram.Middleware) *Pace {
	c := &cooldown{now: now}
	return &Pace{cooldown: c, chain: []telegram.Middleware{
		Guard(), // first: blocked calls never wait
		FloodWait(3, 5*time.Minute, sleep),
		before(c.check), // don't queue only to be refused
		RateLimit(requestInterval, requestBurst, now, sleep),
		shared,
		c.middleware(), // checks again: the wait may have begun while a request queued
	}}
}

// Middlewares is the production chain. Every connection of the account uses it.
func (p *Pace) Middlewares() []telegram.Middleware { return p.chain }

// Inherit takes over a FLOOD_WAIT from an earlier Pace of the same account.
func (p *Pace) Inherit(old *Pace) { p.cooldown.extend(old.cooldown.left()) }

// cooldown is the FLOOD_WAIT that all requests of an account share.
type cooldown struct {
	now   func() time.Time
	mu    sync.Mutex
	until time.Time
}

// extend makes the cooldown last for d from now, unless it is longer already.
func (c *cooldown) extend(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if until := c.now().Add(d); until.After(c.until) {
		c.until = until
	}
}

func (c *cooldown) left() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return max(c.until.Sub(c.now()), 0)
}

// signIn calls are about a phone number, a code or a session, not about the
// account. A number that has to wait for a day must not block the QR code, and
// signing out must always be possible. (interactive calls belong here too.)
var signIn = map[string]bool{"auth.exportLoginToken": true, "auth.importLoginToken": true, "auth.logOut": true}

// isSelfCheck reports whether a request asks who is signed in. Every connection
// begins with it, and without the answer no message can come in.
func isSelfCheck(input bin.Encoder) bool {
	r, ok := input.(*tg.UsersGetUsersRequest)
	if !ok || len(r.ID) != 1 {
		return false
	}
	_, self := r.ID[0].(*tg.InputUserSelf)
	return self
}

// outside reports whether a request has no part in the cooldown.
func outside(input bin.Encoder) bool {
	name := MethodName(input)
	return interactive[name] || signIn[name]
}

// check refuses a request during the cooldown with the FLOOD_WAIT that Telegram
// would answer.
func (c *cooldown) check(_ context.Context, input bin.Encoder) error {
	left := c.left()
	if left == 0 || outside(input) || isSelfCheck(input) {
		return nil
	}
	// Whoever waits for it adds floodMargin again.
	seconds := max((left-floodMargin+time.Second-1)/time.Second, 1)
	return tgerr.New(420, fmt.Sprintf("%s_%d", tgerr.ErrFloodWait, seconds))
}

// middleware checks each request and begins a cooldown when Telegram asks for it.
func (c *cooldown) middleware() telegram.Middleware {
	return telegram.MiddlewareFunc(func(next tg.Invoker) telegram.InvokeFunc {
		return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
			if err := c.check(ctx, input); err != nil {
				return err
			}
			err := next.Invoke(ctx, input, output)
			if d, ok := tgerr.AsFloodWait(err); ok && !outside(input) {
				c.extend(d + floodMargin)
			}
			return err
		}
	})
}
