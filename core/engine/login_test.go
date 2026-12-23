package engine

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/mtproto"
	"github.com/GramCrewHQ/telegram-mcp/core/vault"
)

// fakeTelegram answers the calls of a QR + 2FA sign-in and the first sync.
// It sits below the real guard, so a blocked call never reaches it.
type fakeTelegram struct {
	mu         sync.Mutex
	scanned    bool
	signedIn   bool
	checks     int
	calls      []string
	unexpected []string
	// loseAnswer: the right password is accepted, but the reply is lost.
	loseAnswer bool
	// friend is a private chat whose history fails to load (not an RPC error).
	friend bool
	// statusLost: after a lost password reply, users.getUsers gets no answer either.
	statusLost bool
	// lateReject: the right password is accepted, but the reply is a rejection
	// (the request was sent twice and the first one already signed in).
	lateReject string
	// revoked: the session was ended from another device.
	revoked bool
	// noPassword: a phone code alone signs in.
	noPassword bool
}

const friendID = 4321 // short on purpose: no digit-count filter may be what hides it

func (f *fakeTelegram) Invoke(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
	name := mtproto.MethodName(in)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name)
	me := &tg.User{ID: 7, Self: true, FirstName: "Alex", LastName: "Rivera", AccessHash: 1}
	if f.revoked {
		return tgerr.New(401, "SESSION_REVOKED")
	}
	switch name {
	case "users.getUsers":
		if f.statusLost && f.checks >= 3 { // only after the (lost) right password
			return io.ErrUnexpectedEOF
		}
		if !f.signedIn {
			return tgerr.New(401, "AUTH_KEY_UNREGISTERED")
		}
		return encodeReply(out, &tg.UserClassVector{Elems: []tg.UserClass{me}})
	case "auth.logOut":
		return encodeReply(out, &tg.AuthLoggedOut{})
	case "auth.exportLoginToken":
		if f.scanned {
			return tgerr.New(401, "SESSION_PASSWORD_NEEDED")
		}
		return encodeReply(out, &tg.AuthLoginToken{Token: []byte("qr-token"), Expires: int(time.Now().Add(time.Minute).Unix())})
	case "auth.sendCode":
		return encodeReply(out, &tg.AuthSentCode{Type: &tg.AuthSentCodeTypeApp{Length: 5}, PhoneCodeHash: "phone-hash-secret"})
	case "auth.cancelCode":
		return encodeReply(out, &tg.BoolTrue{})
	case "auth.signIn":
		if f.noPassword {
			f.signedIn = true
			return encodeReply(out, &tg.AuthAuthorization{User: me})
		}
		return tgerr.New(401, "SESSION_PASSWORD_NEEDED")
	case "account.getPassword":
		return encodeReply(out, srpParams())
	case "auth.checkPassword":
		f.checks++
		switch f.checks {
		case 1:
			return tgerr.New(400, "PASSWORD_HASH_INVALID")
		case 2:
			return tgerr.New(420, "FLOOD_WAIT_30")
		}
		f.signedIn = true
		if f.loseAnswer {
			return io.ErrUnexpectedEOF
		}
		if f.lateReject != "" {
			return tgerr.New(400, f.lateReject)
		}
		return encodeReply(out, &tg.AuthAuthorization{User: me})
	case "messages.getDialogs":
		if !f.friend {
			return encodeReply(out, &tg.MessagesDialogs{})
		}
		peer := &tg.PeerUser{UserID: friendID}
		return encodeReply(out, &tg.MessagesDialogs{
			Dialogs:  []tg.DialogClass{&tg.Dialog{Peer: peer, TopMessage: 1}},
			Messages: []tg.MessageClass{&tg.Message{ID: 1, PeerID: peer, Date: int(time.Now().Unix()), Message: "hi"}},
			Users:    []tg.UserClass{&tg.User{ID: friendID, AccessHash: 5, FirstName: "Maya"}},
		})
	case "updates.getDifference":
		return encodeReply(out, &tg.UpdatesDifferenceEmpty{Date: 1, Seq: 1})
	case "messages.getHistory":
		if f.friend {
			return errors.New("history reply could not be decoded")
		}
	case "updates.getState":
		return encodeReply(out, &tg.UpdatesState{Pts: 1, Qts: 1, Date: 1, Seq: 1})
	}
	f.unexpected = append(f.unexpected, name)
	return fmt.Errorf("fake Telegram: unexpected %s", name)
}

func (f *fakeTelegram) scan() {
	f.mu.Lock()
	f.scanned = true
	f.mu.Unlock()
}

func encodeReply(out bin.Decoder, v bin.Encoder) error {
	var b bin.Buffer
	if err := v.Encode(&b); err != nil {
		return err
	}
	return out.Decode(&b)
}

// srpParams are valid 2FA parameters for account.getPassword (from gotd's tests).
func srpParams() *tg.AccountPassword {
	h := func(s string) []byte { b, _ := hex.DecodeString(s); return b }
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

func waitStatus(t *testing.T, s *Engine, what string, ok func(mtproto.Status) bool) mtproto.Status {
	t.Helper()
	for range 500 {
		if st := s.TelegramStatus(); ok(st) {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("never reached: %s (last %+v)", what, s.TelegramStatus())
	return mtproto.Status{}
}

const testToken = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// signIn runs an Engine over fake Telegram (behind the real guard) up to the
// 2FA password form. The channel reports when the Telegram session ends.
func signIn(t *testing.T, fake *fakeTelegram) (*Engine, <-chan error) {
	t.Helper()
	s, loggedIn, sessionDone, phases := offlineEngine(t, fake)
	if err := s.StartAddAccount(""); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, s, "QR code", func(st mtproto.Status) bool { return st.Phase == mtproto.PhaseQR && st.QRURL != "" })
	fake.scan()
	loggedIn <- struct{}{}
	waitStatus(t, s, "password form", func(st mtproto.Status) bool { return st.Phase == mtproto.PhasePassword })
	if n := phases.Load(); n < 3 { // logged out, QR code (and verifying), password form
		t.Fatalf("OnPhase fired %d times", n)
	}
	return s, sessionDone
}

// offlineEngine is an Engine over fake Telegram that waits for a sign-in.
func offlineEngine(t *testing.T, fake *fakeTelegram) (*Engine, chan<- struct{}, <-chan error, *atomic.Int32) {
	t.Helper()
	token := testToken
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, config.FileName), []byte(fmt.Sprintf(`{"mcp_port": %d, "mcp_token": %q, "api_id": 1, "api_hash": "test"}`, freePort(t), token)), 0o600)
	cfg, err := config.Load(dir, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	loggedIn := make(chan struct{}, 1)
	slept := make(chan time.Duration, 10)
	sessionDone := make(chan error, 3)
	run := func(ctx context.Context, r *mtproto.Runner) error {
		noSleep := func(ctx context.Context, d time.Duration) error { slept <- d; return ctx.Err() }
		api := tg.NewClient(mtproto.Chain(fake, mtproto.Guard(), mtproto.FloodWait(3, 5*time.Minute, noSleep)))
		err := r.Session(ctx, api, nil, loggedIn)
		sessionDone <- err
		return err
	}
	var phases atomic.Int32
	s, err := New(Options{Config: cfg, Keyring: vault.NewMemoryKeyring(), RunTelegram: run, OnPhase: func() { phases.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Shutdown)
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		select {
		case d := <-slept:
			t.Errorf("a password check must not be retried silently (slept %v)", d)
		default:
		}
	})

	waitStatus(t, s, "logged out", func(st mtproto.Status) bool { return st.Phase == mtproto.PhaseLoggedOut })
	// The fake transport bypasses gotd's pre-auth session write.
	if err := s.pending.session.StoreSession(context.Background(), []byte("fake-session")); err != nil {
		t.Fatal(err)
	}
	return s, loggedIn, sessionDone, &phases
}

// QR scan → SESSION_PASSWORD_NEEDED → wrong password → FLOOD_WAIT →
// right password → first sync, through the real guard and the app service.
// A wrong password or a flood wait keeps the password form open with a clear
// message; nothing is reported as "Can't reach Telegram".
func TestTwoStepLoginRetriesInPlace(t *testing.T) {
	fake := &fakeTelegram{}
	s, _ := signIn(t, fake)
	token := testToken

	const wrong, flooded, right = "pw-first-secret", "pw-second-secret", "pw-right-secret"
	fake.mu.Lock()
	before := len(fake.calls)
	fake.mu.Unlock()
	err := s.SubmitPassword(wrong)
	fake.mu.Lock()
	afterWrong := strings.Join(fake.calls[before:], " ")
	fake.mu.Unlock()
	// A rejection is confirmed with the session once (it may be the answer to
	// a resend of a password that already signed in, item 255).
	if afterWrong != "account.getPassword auth.checkPassword users.getUsers" {
		t.Fatalf("one check, then one look at the session: %s", afterWrong)
	}
	if !errors.Is(err, mtproto.ErrWrongPassword) {
		t.Fatalf("wrong password: got %v", err)
	}
	st := s.TelegramStatus()
	if st.Phase != mtproto.PhasePassword || !strings.Contains(st.Error, "didn't work") {
		t.Fatalf("wrong password must keep the form open with a clear message: %+v", st)
	}

	err = s.SubmitPassword(flooded)
	if err == nil || !strings.Contains(err.Error(), "Too many attempts") || !strings.Contains(err.Error(), "30 seconds") {
		t.Fatalf("flood wait: got %v", err)
	}
	if st := s.TelegramStatus(); st.Phase != mtproto.PhasePassword {
		t.Fatalf("flood wait must keep the form open: %+v", st)
	}

	if err := s.SubmitPassword(right); err != nil {
		t.Fatalf("right password: %v", err)
	}
	if st := s.TelegramStatus(); st.Error != "" || st.Phase == mtproto.PhasePassword {
		t.Fatalf("the password form must be gone once the password is accepted: %+v", st)
	}
	ready := waitStatus(t, s, "first sync done", func(st mtproto.Status) bool {
		return st.Phase == mtproto.PhaseReady && !st.LastSync.IsZero() && !st.Syncing
	})
	if ready.Error != "" || ready.Account != "Alex Rivera" {
		t.Fatalf("after sign-in: %+v", ready)
	}

	fake.mu.Lock()
	calls, unexpected := strings.Join(fake.calls, " "), fake.unexpected
	fake.mu.Unlock()
	if len(unexpected) > 0 {
		t.Fatalf("unexpected Telegram calls: %v", unexpected)
	}
	for _, m := range []string{"auth.exportLoginToken", "account.getPassword", "auth.checkPassword", "users.getUsers", "messages.getDialogs", "updates.getState"} {
		if !strings.Contains(calls, m) {
			t.Errorf("%s never reached Telegram (guard?): %s", m, calls)
		}
	}

	// The debug log explains what happened without any secret in it.
	logText, err := s.Log().Tail(64 << 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"PASSWORD_HASH_INVALID", "FLOOD_WAIT", "signed in"} {
		if !strings.Contains(logText, want) {
			t.Errorf("debug log lacks %q:\n%s", want, logText)
		}
	}
	for _, secret := range []string{wrong, flooded, right, token, "qr-token", "cXItdG9rZW4"} {
		if strings.Contains(logText, secret) {
			t.Errorf("debug log leaks %q", secret)
		}
	}
}

// If the reply to a right password is lost, the session is already signed
// in: the next step must not ask for the password again.
func TestLostPasswordReplyStillSignsIn(t *testing.T) {
	fake := &fakeTelegram{loseAnswer: true, checks: 2}
	s, _ := signIn(t, fake)
	if err := s.SubmitPassword("pw-right-secret"); err != nil {
		t.Fatalf("lost reply after Telegram accepted the password: %v", err)
	}
	waitStatus(t, s, "signed in", func(st mtproto.Status) bool { return st.Phase == mtproto.PhaseReady })
}

// Item 255: gotd sends auth.checkPassword again when the connection drops
// before the acknowledgement. The first copy may have signed in already, and
// the second is then rejected: that must not read as a wrong password.
func TestRejectedResendOfAcceptedPasswordSignsIn(t *testing.T) {
	for _, code := range []string{"PASSWORD_HASH_INVALID", "SRP_ID_INVALID"} {
		t.Run(code, func(t *testing.T) {
			fake := &fakeTelegram{lateReject: code, checks: 2}
			s, _ := signIn(t, fake)
			if err := s.SubmitPassword("pw-right-secret"); err != nil {
				t.Fatalf("signed in, but the form says: %v", err)
			}
			if st := s.TelegramStatus(); st.Error != "" {
				t.Fatalf("signed in, but the status says: %+v", st)
			}
			waitStatus(t, s, "signed in", func(st mtproto.Status) bool { return st.Phase == mtproto.PhaseReady })
		})
	}
}

// A new try clears the last one's message at once: a status read while the
// password is being checked must not carry the old "didn't work" (item 255).
func TestNewPasswordTryClearsTheOldError(t *testing.T) {
	fake := &fakeTelegram{}
	s, _ := signIn(t, fake)
	if err := s.SubmitPassword("pw-first-secret"); !errors.Is(err, mtproto.ErrWrongPassword) {
		t.Fatalf("got %v", err)
	}
	fake.mu.Lock() // the next check hangs until the lock is released
	fake.checks = 2
	done := make(chan error, 1)
	go func() { done <- s.SubmitPassword("pw-right-secret") }()
	cleared := false
	for i := 0; i < 200 && !cleared; i++ {
		st := s.TelegramStatus()
		cleared = st.Phase == mtproto.PhasePassword && st.Error == ""
		time.Sleep(5 * time.Millisecond)
	}
	fake.mu.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !cleared {
		t.Fatal("the old error stayed while the new password was checked")
	}
}

// The debug log never holds chat ids or names, whatever the error text says.
func TestDebugLogHoldsNoIDs(t *testing.T) {
	fake := &fakeTelegram{checks: 2, friend: true}
	s, _ := signIn(t, fake)
	if err := s.SubmitPassword("pw-right-secret"); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, s, "first sync", func(st mtproto.Status) bool { return st.Phase == mtproto.PhaseReady && !st.LastSync.IsZero() })
	if err := (backend{s}).SetSelected(t.Context(), "", []int64{friendID}); err != nil {
		t.Fatal(err)
	}
	var text string
	for range 300 {
		if text, _ = s.Log().Tail(64 << 10); strings.Contains(text, "sync failed") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(text, "sync failed [INTERNAL") {
		t.Fatalf("log lacks the failure:\n%s", text)
	}
	if regexp.MustCompile(fmt.Sprintf(`\b%d\b`, friendID)).MatchString(text) || strings.Contains(text, "Maya") {
		t.Errorf("log leaks the chat:\n%s", text)
	}
}

// If the password reply and the follow-up status check both get no answer,
// the connection is gone: the session must end so Run reconnects, instead of
// waiting on the sign-in screen.
func TestLostReplyAndStatusEndsTheSession(t *testing.T) {
	fake := &fakeTelegram{loseAnswer: true, statusLost: true, checks: 2}
	s, done := signIn(t, fake)
	if err := s.SubmitPassword("pw-right-secret"); err == nil {
		t.Fatal("an unconfirmed password check must not report success")
	}
	select {
	case err := <-done:
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("session ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("the session kept waiting (phase %s) instead of reconnecting", s.TelegramStatus().Phase)
	}
}
