package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/GramCrewHQ/telegram-mcp/core/mtproto"
)

func TestLoginFlags(t *testing.T) {
	for _, tc := range []struct {
		args          string
		alias         string
		phone, asJSON bool
		bad           bool
	}{
		{args: ""},
		{args: "--json", asJSON: true},
		{args: "--alias Work --json", alias: "Work", asJSON: true},
		{args: "--phone", phone: true},
		{args: "--phone --alias Work --json", alias: "Work", phone: true, asJSON: true},
		{args: "--alias Work --phone", alias: "Work", phone: true},
		{args: "--alias", bad: true},
		{args: "--alias --phone", bad: true},
		{args: "--phone +99900112233", bad: true}, // would stay in the shell history
		{args: "Work", bad: true},
	} {
		alias, phone, asJSON, err := loginFlags(strings.Fields(tc.args))
		if (err != nil) != tc.bad || alias != tc.alias || phone != tc.phone || asJSON != tc.asJSON {
			t.Errorf("%q: %q %v %v %v", tc.args, alias, phone, asJSON, err)
		}
	}
}

type invoker func(in bin.Encoder, out bin.Decoder) error

func (f invoker) Invoke(_ context.Context, in bin.Encoder, out bin.Decoder) error { return f(in, out) }

// login --phone asks for the number and the code, repeats after a wrong one
// and explains a number without an account.
func TestLoginByPhonePrompts(t *testing.T) {
	home(t)
	reply := func(v bin.Encoder, out bin.Decoder) error {
		var b bin.Buffer
		if err := v.Encode(&b); err != nil {
			return err
		}
		return out.Decode(&b)
	}
	var codes []string
	released := make(chan struct{}, 5)
	fake := invoker(func(in bin.Encoder, out bin.Decoder) error {
		switch req := in.(type) {
		case *tg.UsersGetUsersRequest:
			return tgerr.New(401, "AUTH_KEY_UNREGISTERED")
		case *tg.AuthSendCodeRequest:
			return reply(&tg.AuthSentCode{Type: &tg.AuthSentCodeTypeSMS{Length: 5}, PhoneCodeHash: "h"}, out)
		case *tg.AuthCancelCodeRequest:
			released <- struct{}{}
			return reply(&tg.BoolTrue{}, out)
		case *tg.AuthSignInRequest:
			if codes = append(codes, req.PhoneCode); len(codes) == 1 {
				return tgerr.New(400, "PHONE_CODE_INVALID")
			}
			return reply(&tg.AuthAuthorizationSignUpRequired{}, out)
		}
		return fmt.Errorf("unexpected %s", mtproto.MethodName(in))
	})
	oldRun, oldLines := runTelegram, lines
	t.Cleanup(func() { runTelegram, lines = oldRun, oldLines })
	runTelegram = func(ctx context.Context, r *mtproto.Runner) error {
		return r.Session(ctx, tg.NewClient(mtproto.Chain(fake, mtproto.Guard())), nil, nil)
	}
	lines = bufio.NewReader(strings.NewReader("+999 0011 2233\n11111\n22222\n"))
	var out, errs bytes.Buffer
	if code := Main([]string{"login", "--phone"}, nil, &out, &errs); code != 1 {
		t.Fatal(code, out.String())
	}
	if text := out.String(); !strings.Contains(text, "by SMS") || !strings.Contains(text, "That code didn't work") || strings.Contains(text, "QR") {
		t.Fatal(text)
	}
	if !strings.Contains(errs.String(), "no Telegram account yet") || strings.Join(codes, " ") != "11111 22222" {
		t.Fatal(errs.String(), codes)
	}

	// The input ends before the code: Telegram still hears that it is unused.
	for len(released) > 0 {
		<-released
	}
	lines = bufio.NewReader(strings.NewReader("+999 0011 2233\n"))
	if code := Main([]string{"login", "--phone"}, nil, &out, &errs); code != 1 || len(released) != 1 {
		t.Fatal(code, len(released), errs.String())
	}
}

// A prompt ends when its answer is no longer needed or on Ctrl+C.
func TestPromptEndsWithItsStep(t *testing.T) {
	old := lines
	t.Cleanup(func() { lines = old })
	for _, stop := range []bool{false, true} {
		in, w := io.Pipe()
		lines = bufio.NewReader(in)
		ctx, cancel := context.WithCancel(t.Context())
		if stop {
			cancel()
		}
		if _, err := readLine(ctx, func() bool { return false }); err == nil || errors.Is(err, errPromptOver) == stop {
			t.Fatal(stop, err)
		}
		cancel()
		_ = w.Close()
	}
}
