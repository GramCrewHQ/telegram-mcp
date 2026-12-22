package mtproto

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// Only a connection problem may read "Can't reach Telegram".
func TestFriendlyErrorSaysWhatHappened(t *testing.T) {
	dial := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	cases := []struct {
		err  error
		want string
		code string
	}{
		{fmt.Errorf("dial: %w", dial), "Can’t reach Telegram right now", "NETWORK"},
		{context.DeadlineExceeded, "Can’t reach Telegram right now", "NETWORK"},
		{fmt.Errorf("check password: %w", auth.ErrPasswordInvalid), "That password didn't work", "PASSWORD_HASH_INVALID"},
		{tgerr.New(400, "API_ID_PUBLISHED_FLOOD"), "API_ID_PUBLISHED_FLOOD", "API_ID_PUBLISHED_FLOOD"},
		{tgerr.New(400, "SRP_ID_INVALID"), "Telegram returned an error: SRP_ID_INVALID.", "SRP_ID_INVALID"},
		{tgerr.New(500, "INTERNAL_SERVER_ERROR"), "Telegram is having trouble right now (INTERNAL_SERVER_ERROR)", "INTERNAL_SERVER_ERROR"},
		{tgerr.New(401, "AUTH_KEY_UNREGISTERED"), "signed out", "AUTH_KEY_UNREGISTERED"},
		{tgerr.New(420, "FLOOD_WAIT_90"), "Retrying in 2 minutes.", "FLOOD_WAIT"},
		{fmt.Errorf("%w (messages.sendMessage)", ErrForbiddenWrite), "safety guard stopped a request", "BLOCKED_BY_GUARD"},
		{&fs.PathError{Op: "open", Path: "session", Err: syscall.EACCES}, "Something went wrong: open session: permission denied.", "INTERNAL"},
		{errors.New("unexpected type *tg.AuthLoginToken"), "Something went wrong: unexpected type", "INTERNAL"},
	}
	for _, c := range cases {
		got := friendlyError(c.err)
		if !strings.Contains(got, c.want) {
			t.Errorf("%v: got %q, want it to contain %q", c.err, got, c.want)
		}
		if c.code != "NETWORK" && strings.Contains(got, "reach Telegram") {
			t.Errorf("%v is not a connection problem: %q", c.err, got)
		}
		if code := errorCode(c.err); code != c.code {
			t.Errorf("%v: code %s, want %s", c.err, code, c.code)
		}
	}
	if long := friendlyError(errors.New(strings.Repeat("x", 500))); len([]rune(long)) > 200 {
		t.Errorf("details must stay short: %d runes", len([]rune(long)))
	}
}

func TestPasswordAnswer(t *testing.T) {
	if err := passwordAnswer(auth.ErrPasswordInvalid); !errors.Is(err, ErrWrongPassword) {
		t.Fatal(err)
	}
	if err := passwordAnswer(tgerr.New(420, "FLOOD_WAIT_7")); err == nil || err.Error() != "Too many attempts. Please wait 7 seconds, then try again." {
		t.Fatal(err)
	}
	if err := passwordAnswer(nil); err != nil {
		t.Fatal(err)
	}
	// The form waits for the user, so no answer may promise automatic retries.
	for _, e := range []error{context.DeadlineExceeded, tgerr.New(500, "INTERNAL_SERVER_ERROR"), tgerr.New(-503, "Timeout")} {
		if got := passwordAnswer(e).Error(); strings.Contains(got, "keep retrying") || !strings.HasSuffix(got, "Please try again.") {
			t.Errorf("%v: %q", e, got)
		}
	}
	for d, want := range map[time.Duration]string{time.Second: "1 second", 61 * time.Second: "2 minutes", time.Hour: "60 minutes", 3601 * time.Second: "2 hours"} {
		if got := waitText(d); got != want {
			t.Errorf("waitText(%v) = %q, want %q", d, got, want)
		}
	}
}

// A 2FA check is answered to the person at the form at once: no silent
// FLOOD_WAIT sleep and no second SRP answer.
func TestFloodWaitDoesNotRetryPasswordChecks(t *testing.T) {
	clk := &fakeClock{}
	net := &recorder{reply: func(in bin.Encoder, out bin.Decoder) error { return tgerr.New(420, "FLOOD_WAIT_5") }}
	api := tg.NewClient(Chain(net, FloodWait(3, time.Minute, clk.Sleep)))
	_, err := api.AuthCheckPassword(context.Background(), &tg.InputCheckPasswordSRP{SRPID: 1})
	if _, ok := tgerr.AsFloodWait(err); !ok || net.count() != 1 || len(clk.slept) != 0 {
		t.Fatalf("err=%v calls=%d sleeps=%v", err, net.count(), clk.slept)
	}
}

// The debug log gets codes, never ids or addresses.
func TestLogErrorKeepsOnlyCodes(t *testing.T) {
	cases := map[error]string{
		tgerr.New(420, "FLOOD_WAIT_30"):                                                               "FLOOD_WAIT_30 (420)",
		tgerr.New(400, "PASSWORD_HASH_INVALID"):                                                       "PASSWORD_HASH_INVALID (400)",
		fmt.Errorf("check password: %w", auth.ErrPasswordInvalid):                                     "PASSWORD_HASH_INVALID",
		fmt.Errorf("sync 4321: GET https://user:pw@mirror.example/x?key=abc: %w", errors.New("boom")): "INTERNAL",
		fmt.Errorf("sync 4321: %w", &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}):    "NETWORK",
	}
	for err, want := range cases {
		if got := logError(err); got != want {
			t.Errorf("logError(%v) = %q, want %q", err, got, want)
		}
	}
}
