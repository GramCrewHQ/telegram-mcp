package mtproto

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/crypto"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// reply encodes v into the output of a fake Telegram call.
func reply(out bin.Decoder, v bin.Encoder) error {
	var b bin.Buffer
	if err := v.Encode(&b); err != nil {
		return err
	}
	return out.Decode(&b)
}

// srpParams are the 2FA parameters account.getPassword returns (from gotd's tests).
func srpParams() *tg.AccountPassword {
	h := func(s string) []byte {
		b, err := hex.DecodeString(s)
		if err != nil {
			panic(err)
		}
		return b
	}
	algo := &tg.PasswordKdfAlgoSHA256SHA256PBKDF2HMACSHA512iter100000SHA256ModPow{
		Salt1: h("4D11FB6BEC38F9D2546BB0F61E4F1C99A1BC0DB8F0D5F35B1291B37B213123D7ED48F3C6794D495B"),
		Salt2: h("A1B181AAFE88188680AE32860D60BB01"),
		G:     3,
		P: h("C71CAEB9C6B1C9048E6C522F70F13F73980D40238E3E21C14934D037563D930F" +
			"48198A0AA7C14058229493D22530F4DBFA336F6E0AC925139543AED44CCE7C37" +
			"20FD51F69458705AC68CD4FE6B6B13ABDC9746512969328454F18FAF8C595F64" +
			"2477FE96BB2A941D5BCD1D4AC8CC49880708FA9B378E3C4F3A9060BEE67CF9A4" +
			"A4A695811051907E162753B56B0F6B410DBA74D8A84B2A14B3144E0EF1284754" +
			"FD17ED950D5965B4B9DD46582DB1178D169C6BC465B0D6FF9CA3928FEF5B9AE4" +
			"E418FC15E83EBEA0F87FA9FF5EED70050DED2849F47BF959D956850CE929851F" +
			"0D8115F635B105EE2E4E15D04B2454BF6F4FADF034B10403119CD8E3B92FCC5B"),
	}
	p := &tg.AccountPassword{HasPassword: true, NewAlgo: algo, NewSecureAlgo: &tg.SecurePasswordKdfAlgoPBKDF2HMACSHA512iter100000{}, SRPID: 1, SRPB: h("02")}
	p.SetCurrentAlgo(algo)
	return p
}

// gotd reports a wrong 2FA password as auth.ErrPasswordInvalid, not as
// the raw PASSWORD_HASH_INVALID RPC error. It must reach the password form as
// "wrong password", never as "Can't reach Telegram".
func TestWrongPasswordFromGotdIsNotAConnectionError(t *testing.T) {
	ctx := context.Background()
	telegram := &recorder{reply: func(in bin.Encoder, out bin.Decoder) error {
		switch in.(type) {
		case *tg.AccountGetPasswordRequest:
			return reply(out, srpParams())
		case *tg.AuthCheckPasswordRequest:
			return tgerr.New(400, "PASSWORD_HASH_INVALID")
		}
		return fmt.Errorf("unexpected %T", in)
	}}
	api := tg.NewClient(Chain(telegram, Guard()))
	_, gotdErr := auth.NewClient(api, crypto.DefaultRand(), 1, "hash").Password(ctx, "wrong")
	if gotdErr == nil {
		t.Fatal("fake Telegram rejected the password")
	}
	if msg := friendlyError(gotdErr); strings.Contains(msg, "reach Telegram") {
		t.Errorf("a wrong password is shown as a connection problem: %q", msg)
	}

	r := NewRunner(RunnerOptions{})
	go func() {
		if _, err := r.waitPassword(ctx); err == nil {
			r.answerPassword(gotdErr)
		}
	}()
	waitPhase(t, r, PhasePassword)
	if got := r.SubmitPassword(ctx, "wrong"); !errors.Is(got, ErrWrongPassword) {
		t.Errorf("SubmitPassword = %v, want ErrWrongPassword", got)
	}
}
