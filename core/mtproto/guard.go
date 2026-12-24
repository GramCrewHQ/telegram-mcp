// Package mtproto wraps gotd/td with GramCrew's safety rails:
//
//   - Guard: read receipts, view counters and every "send" style call are
//     rejected locally, before any byte goes to Telegram.
//     So is every request about the chat with Telegram's login codes, and every
//     download but profile photos and the attachment an AI asked for.
//   - RateLimit: 2 requests a second with bursts of up to 3 (token bucket).
//   - FloodWait: honours FLOOD_WAIT with bounded retries. A call that an AI
//     waits for (WithFastFailFloodWait) gets a long wait back at once.
//   - Pace: the state of both, one per account, kept across connections. After
//     a FLOOD_WAIT no request of the account leaves until it is over. All
//     accounts of the process share one more limit.
//
// Profile photo downloads marked WithOwnPacing skip RateLimit and FloodWait:
// their caller paces them itself. The shared limit and a FLOOD_WAIT of the
// account hold for them too.
package mtproto

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/GramCrewHQ/telegram-mcp/core/attach"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// ErrForbiddenReadReceipt is returned for any call that would mark messages
// as read or bump view counters. GramCrew never clears unread badges.
var ErrForbiddenReadReceipt = errors.New("gramcrew: blocked locally: this request would mark messages as read")

// ErrForbiddenWrite is returned for any call that would send or change
// anything on the user's behalf. GramCrew only saves drafts.
var ErrForbiddenWrite = errors.New("gramcrew: blocked locally: only drafts can be written")

// ErrForbiddenFile is returned for a download that nobody asked for.
var ErrForbiddenFile = errors.New("gramcrew: blocked locally: only profile photos and a requested attachment can be downloaded")

// The policy is an allow-list by verb, so new Telegram methods are blocked
// until reviewed: only reads (get*/search*/check*/resolve*), the session
// plumbing gotd itself needs, and messages.saveDraft may pass.
// Middlewares see each API call before gotd wraps it: invokeWithLayer and
// initConnection are added per connection below the chain, so they never
// reach this policy (see gotd telegram/internal/manager/conn.go).
var allowedNamespaces = map[string]bool{"help": true, "updates": true, "langpack": true}

// allowedAuth is every auth.* call that signing in (QR code or phone code)
// and the session need. The rest is blocked, also when it looks like a read:
// it would sign out other devices, approve someone else's sign-in, create a
// Telegram account (auth.signUp) or start a sign-in this app doesn't offer.
var allowedAuth = map[string]bool{
	"auth.exportLoginToken":    true, // QR code, and the check after a scan
	"auth.importLoginToken":    true, // QR sign-in of an account on another DC
	"auth.sendCode":            true, // phone sign-in: Telegram sends a code to the user
	"auth.signIn":              true, // phone sign-in: check that code
	"auth.cancelCode":          true, // phone sign-in given up: the code stops working
	"auth.checkPassword":       true, // 2FA password
	"auth.exportAuthorization": true, // use another DC, such as for photos
	"auth.importAuthorization": true, // gotd sends it below this guard today
	"auth.bindTempAuthKey":     true, // same, and only with PFS on
	"auth.logOut":              true,
}

var readVerbs = []string{"get", "search", "check", "resolve"}

// sideEffectReads look like reads but act on the user's behalf (they press
// a bot button or send a query to a bot).
var sideEffectReads = map[string]bool{"messages.getBotCallbackAnswer": true, "messages.getInlineBotResults": true}

// unscopedReads return messages without naming one chat in Peer, so check can't
// tell whether they reach the chat with the login codes. GramCrew needs none of
// them. (messages.getDialogs is needed; Gateway.Dialogs drops that chat.)
var unscopedReads = map[string]bool{
	"messages.searchGlobal": true, "messages.getMessages": true,
	"messages.getPeerDialogs": true, "messages.getPinnedDialogs": true,
}

// readReceiptActions mark things as read/seen; everything else not allowed is
// treated as a write.
var readReceiptPrefixes = []string{"read", "incrementStoryViews", "viewSponsored"}

var typeNames = tg.TypesMap()

// MethodName returns "namespace.method" for a TL request (or "").
func MethodName(input bin.Encoder) string {
	obj, ok := input.(interface{ TypeID() uint32 })
	if !ok {
		return ""
	}
	name, _, _ := strings.Cut(typeNames[obj.TypeID()], "#")
	return name
}

// check classifies a request; nil means it may go to Telegram.
func check(input bin.Encoder) error {
	name := MethodName(input)
	if name == "" {
		return fmt.Errorf("gramcrew: blocked locally: unidentifiable request %T", input)
	}
	if v, ok := input.(*tg.MessagesGetMessagesViewsRequest); ok && v.Increment {
		return fmt.Errorf("%w (%s increment)", ErrForbiddenReadReceipt, name)
	}
	if r, ok := input.(interface{ GetPeer() tg.InputPeerClass }); ok && isServicePeer(r.GetPeer()) {
		return fmt.Errorf("%w (%s)", store.ErrServiceNotifications, name)
	}
	if unscopedReads[name] {
		return fmt.Errorf("%w (%s reads across chats)", store.ErrServiceNotifications, name)
	}
	return Policy(name)
}

// checkFile lets a download pass if it is a profile photo or the attachment
// that ctx was made for.
func checkFile(ctx context.Context, input bin.Encoder) error {
	r, ok := input.(*tg.UploadGetFileRequest)
	if !ok {
		return nil
	}
	if _, photo := r.Location.(*tg.InputPeerPhotoFileLocation); photo || attach.MayDownload(ctx, r) {
		return nil
	}
	return fmt.Errorf("%w (%T)", ErrForbiddenFile, r.Location)
}

// isServicePeer reports whether a request is about the chat that holds
// Telegram's login codes.
func isServicePeer(p tg.InputPeerClass) bool {
	switch v := p.(type) {
	case *tg.InputPeerUser:
		return MarkUser(v.UserID) == store.TelegramServiceNotificationsUserID
	case *tg.InputPeerUserFromMessage:
		return MarkUser(v.UserID) == store.TelegramServiceNotificationsUserID
	}
	return false
}

// Policy decides for a method name such as "messages.readHistory".
func Policy(name string) error {
	ns, action, ok := strings.Cut(name, ".")
	if !ok {
		action, ns = name, ""
	}
	switch {
	case allowedNamespaces[ns], allowedAuth[name]:
		return nil
	case ns == "auth":
		return fmt.Errorf("%w (%s)", ErrForbiddenWrite, name)
	case name == "messages.saveDraft":
		return nil
	case ns == "upload" && strings.HasPrefix(action, "get"):
		if name == "upload.getFile" { // checkFile decides which file
			return nil
		}
		return fmt.Errorf("%w (%s)", ErrForbiddenFile, name)
	case sideEffectReads[name]:
		return fmt.Errorf("%w (%s)", ErrForbiddenWrite, name)
	}
	for _, p := range readReceiptPrefixes {
		if strings.HasPrefix(action, p) {
			return fmt.Errorf("%w (%s)", ErrForbiddenReadReceipt, name)
		}
	}
	for _, v := range readVerbs {
		if strings.HasPrefix(action, v) && len(action) > len(v) && unicode.IsUpper(rune(action[len(v)])) {
			return nil
		}
	}
	return fmt.Errorf("%w (%s)", ErrForbiddenWrite, name)
}

// Guard rejects read receipts, writes and unasked downloads before they reach the network.
func Guard() telegram.Middleware {
	return telegram.MiddlewareFunc(func(next tg.Invoker) telegram.InvokeFunc {
		return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
			if err := check(input); err != nil {
				return err
			}
			if err := checkFile(ctx, input); err != nil {
				return err
			}
			return next.Invoke(ctx, input, output)
		}
	})
}

// SleepFunc waits for d or until ctx is done.
type SleepFunc func(ctx context.Context, d time.Duration) error

// RealSleep is the production SleepFunc.
func RealSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

type ownPacingKey struct{}

// WithOwnPacing marks ctx for a caller that paces its own profile photo
// downloads (a few workers, a token bucket and a global FLOOD_WAIT back-off). upload.getFile requests made with it skip RateLimit
// and FloodWait and call wait (if not nil) instead, right before the request
// leaves: after a cold file DC pool has connected, so a FLOOD_WAIT that
// arrived meanwhile still holds it. Every other method keeps both
// middlewares, and Guard always runs.
func WithOwnPacing(ctx context.Context, wait func(context.Context) error) context.Context {
	if wait == nil {
		wait = func(context.Context) error { return nil }
	}
	return context.WithValue(ctx, ownPacingKey{}, wait)
}

// HasOwnPacing reports whether ctx was marked WithOwnPacing.
func HasOwnPacing(ctx context.Context) bool {
	_, ok := ctx.Value(ownPacingKey{}).(func(context.Context) error)
	return ok
}

// WaitOwnPacing runs the wait given to WithOwnPacing (nil if unmarked).
func WaitOwnPacing(ctx context.Context) error {
	if wait, ok := ctx.Value(ownPacingKey{}).(func(context.Context) error); ok {
		return wait(ctx)
	}
	return nil
}

// ownPacing reports whether a request is a self-paced photo download.
func ownPacing(ctx context.Context, input bin.Encoder) bool {
	return HasOwnPacing(ctx) && MethodName(input) == "upload.getFile"
}

// Production pace of everything but profile photos: 2 requests a second on
// average, up to 3 at once after a quiet spell (a sync round that finds nothing
// new is three or four requests).
const (
	requestInterval = 500 * time.Millisecond
	requestBurst    = 3
)

// tokenBucket returns a function that waits for a turn: up to burst at once,
// refilled by one every interval. Callers share it. A caller that had to wait
// asks again when it wakes, so late wakers (the computer slept) don't all go at
// once and one that gave up takes no turn.
func tokenBucket(interval time.Duration, burst int, now func() time.Time, sleep SleepFunc) func(context.Context) error {
	var (
		mu sync.Mutex
		// full is when the bucket is full again: each request moves it one
		// interval on, and may leave up to burst-1 intervals before it.
		full time.Time
	)
	return func(ctx context.Context) error {
		for {
			mu.Lock()
			n := now()
			if full.Before(n) {
				full = n
			}
			wait := full.Sub(n) - time.Duration(burst-1)*interval
			if wait <= 0 {
				full = full.Add(interval)
			}
			mu.Unlock()
			if wait <= 0 {
				return nil
			}
			if err := sleep(ctx, wait); err != nil {
				return err
			}
		}
	}
}

// before runs check ahead of every request; an error stops the request.
func before(check func(ctx context.Context, input bin.Encoder) error) telegram.Middleware {
	return telegram.MiddlewareFunc(func(next tg.Invoker) telegram.InvokeFunc {
		return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
			if err := check(ctx, input); err != nil {
				return err
			}
			return next.Invoke(ctx, input, output)
		}
	})
}

// RateLimit is the token bucket of one account. Self-paced photo downloads take
// no turn; their own wait runs instead.
func RateLimit(interval time.Duration, burst int, now func() time.Time, sleep SleepFunc) telegram.Middleware {
	turn := tokenBucket(interval, burst, now, sleep)
	return before(func(ctx context.Context, input bin.Encoder) error {
		if ownPacing(ctx, input) {
			return WaitOwnPacing(ctx)
		}
		return turn(ctx)
	})
}

// limitAll is a token bucket for every request, photo downloads included.
func limitAll(interval time.Duration, burst int, now func() time.Time, sleep SleepFunc) telegram.Middleware {
	turn := tokenBucket(interval, burst, now, sleep)
	return before(func(ctx context.Context, _ bin.Encoder) error { return turn(ctx) })
}

// interactive calls answer a person waiting at a sign-in form: their
// FLOOD_WAIT goes straight back (the form says how long to wait) instead of
// being slept on, and a spent SRP answer is never sent twice.
var interactive = map[string]bool{
	"account.getPassword": true, "auth.checkPassword": true,
	"auth.sendCode": true, "auth.signIn": true, "auth.cancelCode": true,
}

// floodMargin is added to every wait that Telegram asks for.
const floodMargin = time.Second

type fastFailKey struct{}

// WithFastFailFloodWait marks ctx for a call that somebody waits for: FloodWait
// sits out waits up to limit only. A longer one, or one that would end after
// the deadline of ctx, comes back at once as a *RetryLaterError.
func WithFastFailFloodWait(ctx context.Context, limit time.Duration) context.Context {
	return context.WithValue(ctx, fastFailKey{}, limit)
}

// RetryLaterError is the FLOOD_WAIT of a call marked WithFastFailFloodWait.
type RetryLaterError struct {
	after time.Duration
	err   error
}

func (e *RetryLaterError) Error() string { return e.err.Error() }
func (e *RetryLaterError) Unwrap() error { return e.err }

// RetryAfter is how long to wait before the next try.
func (e *RetryLaterError) RetryAfter() time.Duration { return e.after }

// FloodWait retries FLOOD_WAIT errors up to maxRetries times, as long as the
// requested wait is at most maxWait. Longer waits, and every wait of an
// interactive call or a self-paced photo download, are returned to the caller.
func FloodWait(maxRetries int, maxWait time.Duration, sleep SleepFunc) telegram.Middleware {
	return telegram.MiddlewareFunc(func(next tg.Invoker) telegram.InvokeFunc {
		return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
			if interactive[MethodName(input)] || ownPacing(ctx, input) {
				return next.Invoke(ctx, input, output)
			}
			limit, fastFail := ctx.Value(fastFailKey{}).(time.Duration)
			for attempt := 0; ; attempt++ {
				err := next.Invoke(ctx, input, output)
				d, ok := tgerr.AsFloodWait(err)
				if !ok {
					return err
				}
				wait := d + floodMargin
				giveUp := attempt >= maxRetries || d > maxWait
				if fastFail {
					deadline, set := ctx.Deadline()
					if giveUp || d > limit || set && wait >= time.Until(deadline) {
						return &RetryLaterError{wait, err}
					}
				}
				if giveUp {
					return err
				}
				if err := sleep(ctx, wait); err != nil {
					return err
				}
			}
		}
	})
}

// Chain applies middlewares to invoker; the first middleware is outermost.
func Chain(invoker tg.Invoker, mws ...telegram.Middleware) tg.Invoker {
	for i := len(mws) - 1; i >= 0; i-- {
		invoker = mws[i].Handle(invoker)
	}
	return invoker
}
