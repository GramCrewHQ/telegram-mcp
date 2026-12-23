package mtproto

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// Made up: a number nobody can own, and secrets that must never be shown.
const (
	testPhone = "+99900112233"
	testHash  = "hash-secret"
	testCode  = "48151"
)

// phoneTelegram answers a phone sign-in. It sits below the real guard.
type phoneTelegram struct {
	mu       sync.Mutex
	calls    []string
	signedIn bool
	sent     tg.AuthSentCodeClass
	sendErr  error
	// sendCode and signIn block until these are closed (if set).
	holdSend, holdSignIn chan struct{}
	signIn               []func(*tg.AuthSignInRequest) (tg.AuthAuthorizationClass, error)
	statusErr            error
	password             func() error
	lastSignIn           *tg.AuthSignInRequest
	cancelled            chan *tg.AuthCancelCodeRequest
}

var testUser = &tg.User{ID: 7, Self: true, FirstName: "Alex", AccessHash: 1, Phone: "99900112233"}

func newPhoneTelegram() *phoneTelegram {
	return &phoneTelegram{
		sent:      &tg.AuthSentCode{Type: &tg.AuthSentCodeTypeApp{Length: 5}, PhoneCodeHash: testHash},
		cancelled: make(chan *tg.AuthCancelCodeRequest, 5),
	}
}

func accept(*tg.AuthSignInRequest) (tg.AuthAuthorizationClass, error) {
	return &tg.AuthAuthorization{User: testUser}, nil
}

func reject(code int, msg string) func(*tg.AuthSignInRequest) (tg.AuthAuthorizationClass, error) {
	return func(*tg.AuthSignInRequest) (tg.AuthAuthorizationClass, error) { return nil, tgerr.New(code, msg) }
}

func hold(ctx context.Context, ch chan struct{}) error {
	if ch == nil {
		return nil
	}
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *phoneTelegram) Invoke(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
	f.mu.Lock()
	f.calls = append(f.calls, MethodName(in))
	holdSend, holdSignIn := f.holdSend, f.holdSignIn
	f.mu.Unlock()
	switch in.(type) {
	case *tg.AuthSendCodeRequest:
		if err := hold(ctx, holdSend); err != nil {
			return err
		}
	case *tg.AuthSignInRequest:
		if err := hold(ctx, holdSignIn); err != nil {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch req := in.(type) {
	case *tg.UsersGetUsersRequest:
		if f.signedIn {
			return respond(&tg.UserClassVector{Elems: []tg.UserClass{testUser}}, out)
		}
		if f.statusErr != nil && slices.Contains(f.calls, "auth.signIn") {
			return f.statusErr
		}
		return tgerr.New(401, "AUTH_KEY_UNREGISTERED")
	case *tg.AuthSendCodeRequest:
		if f.sendErr != nil {
			return f.sendErr
		}
		return respond(f.sent, out)
	case *tg.AuthSignInRequest:
		f.lastSignIn = req
		if len(f.signIn) == 0 { // every further code is wrong
			return tgerr.New(400, "PHONE_CODE_INVALID")
		}
		next := f.signIn[0]
		f.signIn = f.signIn[1:]
		res, err := next(req)
		if err != nil {
			return err
		}
		if _, ok := res.(*tg.AuthAuthorization); ok {
			f.signedIn = true
		}
		return respond(res, out)
	case *tg.AuthCancelCodeRequest:
		f.cancelled <- req
		return respond(&tg.BoolTrue{}, out)
	case *tg.AuthExportLoginTokenRequest:
		return respond(&tg.AuthLoginToken{Token: []byte{0xfb, 0xff, 0xfe}, Expires: int(time.Now().Add(30 * time.Second).Unix())}, out)
	case *tg.AccountGetPasswordRequest:
		return respond(srpParams(), out)
	case *tg.AuthCheckPasswordRequest:
		if f.password != nil {
			if err := f.password(); err != nil {
				return err
			}
		}
		f.signedIn = true
		return respond(&tg.AuthAuthorization{User: testUser}, out)
	case *tg.AuthLogOutRequest:
		f.signedIn = false
		return respond(&tg.AuthLoggedOut{}, out)
	case *tg.MessagesGetDialogsRequest:
		return respond(&tg.MessagesDialogs{}, out)
	case *tg.UpdatesGetStateRequest:
		return respond(&tg.UpdatesState{Pts: 1, Qts: 1, Date: 1, Seq: 1}, out)
	}
	return fmt.Errorf("unexpected %s", MethodName(in))
}

func (f *phoneTelegram) count(name string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == name {
			n++
		}
	}
	return n
}

type phoneRun struct {
	*Runner
	t    *testing.T
	done chan error
	stop context.CancelFunc
	mu   sync.Mutex
	log  strings.Builder
	errs []string
}

// startPhone runs a session over f, behind the real guard, up to logged_out.
// When the test ends, nothing it logged may hold a secret.
func startPhone(t *testing.T, f *phoneTelegram, set func(*RunnerOptions, *Runner)) *phoneRun {
	t.Helper()
	p := &phoneRun{t: t, done: make(chan error, 1)}
	o := RunnerOptions{
		APIHash: "api-hash-secret",
		Store:   newStore(t),
		Log: func(format string, args ...any) {
			p.mu.Lock()
			fmt.Fprintf(&p.log, format+"\n", args...)
			p.mu.Unlock()
		},
		OnError: func(c string) { p.mu.Lock(); p.errs = append(p.errs, c); p.mu.Unlock() },
	}
	if set != nil {
		set(&o, nil)
	}
	p.Runner = NewRunner(o)
	if set != nil {
		set(&o, p.Runner)
	}
	noSleep := func(ctx context.Context, d time.Duration) error {
		t.Errorf("slept %v while someone waits at the form", d)
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.stop = cancel
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		p.done <- p.Session(ctx, tg.NewClient(Chain(f, Guard(), FloodWait(3, time.Minute, noSleep))), nil, make(chan struct{}, 1))
	}()
	t.Cleanup(func() {
		cancel()
		<-ended
		p.mu.Lock()
		defer p.mu.Unlock()
		holdsNoSecret(t, "log", p.log.String()+strings.Join(p.errs, " "))
	})
	waitPhase(t, p.Runner, PhaseLoggedOut)
	return p
}

func holdsNoSecret(t *testing.T, what, text string) {
	t.Helper()
	for _, secret := range []string{testPhone, testPhone[1:], testHash, testCode, "pw-secret", "api-hash-secret"} {
		if strings.Contains(text, secret) {
			t.Errorf("%s holds %q:\n%s", what, secret, text)
		}
	}
}

func (p *phoneRun) sendCode() PhoneCode {
	p.t.Helper()
	info, err := p.StartPhoneLogin(p.t.Context(), testPhone, nil)
	if err != nil {
		p.t.Fatal(err)
	}
	return info
}

func wantCode(t *testing.T, err error, code string) *LoginError {
	t.Helper()
	var le *LoginError
	if !errors.As(err, &le) || le.Code != code {
		t.Fatalf("got %#v, want code %s", err, code)
	}
	holdsNoSecret(t, "error", le.Error())
	return le
}

func TestNormalizePhone(t *testing.T) {
	for in, want := range map[string]string{
		"+99900112233":                   "+99900112233",
		" +999 (001) 12-23.3 ":           "+99900112233",
		"\u202a+999\u00a000112233\u202c": "+99900112233",
		"+888 0123 4567":                 "+88801234567",
		"99900112233":                    "", // no country code: don't guess
		"0099900112233":                  "",
		"+0123456789":                    "",
		"+12345":                         "",
		"+1234567890123456":              "",
		"+9990011223x":                   "",
		"+٩٩٩٠٠١١٢٢٣٣":                   "",
		"++99900112233":                  "",
		"+":                              "",
		"":                               "",
	} {
		got, err := NormalizePhone(in)
		if got != want || (want == "") != (err != nil) {
			t.Errorf("NormalizePhone(%q) = %q, %v; want %q", in, got, err, want)
		}
		if err != nil {
			wantCode(t, err, ClassPhoneInvalid)
		}
	}
}

func TestPhoneLoginSignsIn(t *testing.T) {
	f := newPhoneTelegram()
	f.signIn = append(f.signIn, reject(400, "PHONE_CODE_INVALID"), accept)
	p := startPhone(t, f, nil)
	info := p.sendCode()
	if info.PhoneMasked != "••••33" || info.Channel != ChannelApp || info.Length != 5 || time.Until(info.ExpiresAt) < 3*time.Minute || time.Until(info.ExpiresAt) > 5*time.Minute {
		t.Fatalf("%+v", info)
	}
	st := p.Status()
	if st.Phase != PhaseCode || st.PhoneCode == nil || *st.PhoneCode != info {
		t.Fatalf("%+v", st)
	}
	raw, _ := json.Marshal(st)
	holdsNoSecret(t, "status", string(raw))

	// Not even sent: it can't be right, and Telegram counts the tries.
	for _, bad := range []string{"", "123", "123456", "12a45"} {
		_, err := p.SubmitCode(t.Context(), bad)
		wantCode(t, err, ClassCodeInvalid)
	}
	if f.count("auth.signIn") != 0 {
		t.Fatal("an impossible code reached Telegram")
	}
	_, err := p.SubmitCode(t.Context(), "00000")
	wantCode(t, err, ClassCodeInvalid)
	if st := p.Status(); st.Phase != PhaseCode || st.ErrorCode != ClassCodeInvalid || st.Error == "" || st.PhoneCode == nil {
		t.Fatalf("a wrong code keeps the form open: %+v", st)
	}
	next, err := p.SubmitCode(t.Context(), " 481-51 ")
	if err != nil || next != PhaseVerifying {
		t.Fatal(next, err)
	}
	st = waitStatus(t, p.Runner, "ready", func(s Status) bool { return s.Phase == PhaseReady })
	if st.PhoneCode != nil || st.Error != "" || st.ErrorCode != "" {
		t.Fatalf("%+v", st)
	}
	f.mu.Lock()
	in := f.lastSignIn
	f.mu.Unlock()
	if in.PhoneNumber != testPhone || in.PhoneCodeHash != testHash || in.PhoneCode != testCode {
		t.Fatalf("%+v", in)
	}
	if f.count("auth.sendCode") != 1 || f.count("auth.cancelCode") != 0 {
		t.Fatal(f.calls)
	}
}

func TestPhoneLoginContinuesWithThePassword(t *testing.T) {
	f := newPhoneTelegram()
	f.signIn = append(f.signIn, reject(401, "SESSION_PASSWORD_NEEDED"))
	tries := 0
	f.password = func() error {
		if tries++; tries == 1 {
			return tgerr.New(400, "PASSWORD_HASH_INVALID")
		}
		return nil
	}
	p := startPhone(t, f, nil)
	p.sendCode()
	next, err := p.SubmitCode(t.Context(), testCode)
	if err != nil || next != PhasePassword || p.Status().Phase != PhasePassword {
		t.Fatal(next, err, p.Status())
	}
	if d := p.reconnectJitter(); d != 0 {
		t.Fatalf("someone is waiting, but a reconnect sleeps %v", d)
	}
	if err := p.SubmitPassword(t.Context(), "pw-secret"); !errors.Is(err, ErrWrongPassword) {
		t.Fatal(err)
	}
	if st := p.Status(); st.Phase != PhasePassword || st.ErrorCode != Class2FABadPassword {
		t.Fatalf("%+v", st)
	}
	if err := p.SubmitPassword(t.Context(), "pw-secret"); err != nil {
		t.Fatal(err)
	}
	waitPhase(t, p.Runner, PhaseReady)
}

// A cancel pressed right after the password form appears must not get lost.
func TestCancelRightAfterCodeLeavesThePasswordStep(t *testing.T) {
	for range 20 {
		f := newPhoneTelegram()
		f.signIn = append(f.signIn, reject(401, "SESSION_PASSWORD_NEEDED"))
		p := startPhone(t, f, nil)
		p.sendCode()
		if _, err := p.SubmitCode(t.Context(), testCode); err != nil {
			t.Fatal(err)
		}
		if err := p.CancelLogin(); err != nil {
			t.Fatal(err)
		}
		waitPhase(t, p.Runner, PhaseLoggedOut)
	}
}

func TestSendCodeErrorsAreStructured(t *testing.T) {
	for _, tc := range []struct {
		err        error
		code       string
		retryAfter int
	}{
		{tgerr.New(400, "PHONE_NUMBER_INVALID"), ClassPhoneInvalid, 0},
		{tgerr.New(400, "PHONE_NUMBER_BANNED"), ClassPhoneBanned, 0},
		{tgerr.New(400, "PHONE_NUMBER_FLOOD"), ClassPhoneFlood, 0},
		{tgerr.New(406, "PHONE_PASSWORD_FLOOD"), ClassPhoneFlood, 0},
		{tgerr.New(400, "PHONE_NUMBER_UNOCCUPIED"), ClassSignUpRequired, 0},
		{tgerr.New(400, "API_ID_PUBLISHED_FLOOD"), ClassAppIDFlood, 0},
		{tgerr.New(400, "API_ID_INVALID"), ClassAppIDInvalid, 0},
		{tgerr.New(420, "FLOOD_WAIT_77"), ClassFloodWait, 77},
		{tgerr.New(500, "AUTH_RESTART"), ClassTelegramServer, 0},
		{tgerr.New(406, "UPDATE_APP_TO_LOGIN"), ClassTelegramRequest, 0},
		{io.ErrUnexpectedEOF, ClassNetwork, 0},
		{errors.New("odd answer about " + testPhone), ClassInternal, 0},
	} {
		t.Run(tc.code, func(t *testing.T) {
			f := newPhoneTelegram()
			f.sendErr = tc.err
			p := startPhone(t, f, nil)
			_, err := p.StartPhoneLogin(t.Context(), testPhone, nil)
			le := wantCode(t, err, tc.code)
			if le.RetryAfter != tc.retryAfter || le.Message == "" || strings.Contains(le.Message, "etrying") || strings.Contains(le.Message, "scan") {
				t.Fatalf("%+v", le)
			}
			if st := p.Status(); st.Phase != PhaseLoggedOut || st.ErrorCode != tc.code || st.Error != le.Message {
				t.Fatalf("%+v", st)
			}
			f.mu.Lock()
			f.sendErr = nil
			f.mu.Unlock()
			p.sendCode() // at once: nothing is left in the way
		})
	}
}

func TestSignInErrors(t *testing.T) {
	signUp := func(*tg.AuthSignInRequest) (tg.AuthAuthorizationClass, error) {
		return &tg.AuthAuthorizationSignUpRequired{}, nil
	}
	for _, tc := range []struct {
		name  string
		reply func(*tg.AuthSignInRequest) (tg.AuthAuthorizationClass, error)
		code  string
		phase Phase
	}{
		{"invalid", reject(400, "PHONE_CODE_INVALID"), ClassCodeInvalid, PhaseCode},
		{"flood", reject(420, "FLOOD_WAIT_30"), ClassFloodWait, PhaseCode},
		{"server", reject(500, "SIGN_IN_FAILED"), ClassTelegramServer, PhaseCode},
		{"restart", reject(500, "AUTH_RESTART"), ClassTelegramServer, PhaseLoggedOut},
		{"expired", reject(400, "PHONE_CODE_EXPIRED"), ClassCodeExpired, PhaseLoggedOut},
		{"banned", reject(400, "PHONE_NUMBER_BANNED"), ClassPhoneBanned, PhaseLoggedOut},
		{"unoccupied", reject(400, "PHONE_NUMBER_UNOCCUPIED"), ClassSignUpRequired, PhaseLoggedOut},
		{"sign up", signUp, ClassSignUpRequired, PhaseLoggedOut},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPhoneTelegram()
			f.signIn = append(f.signIn, tc.reply, accept)
			p := startPhone(t, f, nil)
			p.sendCode()
			_, err := p.SubmitCode(t.Context(), testCode)
			le := wantCode(t, err, tc.code)
			if st := p.Status(); st.Phase != tc.phase || st.ErrorCode != tc.code || st.Error != le.Message {
				t.Fatalf("%+v", st)
			}
			if tc.phase != PhaseCode {
				_, err = p.SubmitCode(t.Context(), testCode)
				wantCode(t, err, ClassNoCodeStep)
				p.sendCode()
			}
			if _, err := p.SubmitCode(t.Context(), testCode); err != nil {
				t.Fatal(err)
			}
			waitPhase(t, p.Runner, PhaseReady)
			if f.count("auth.signUp") != 0 {
				t.Fatal("auth.signUp was called")
			}
		})
	}
}

// Like the 2FA password: gotd may send auth.signIn twice, or its answer gets
// lost. Only the session tells whether the code was accepted.
func TestLostOrRepeatedSignInStillSignsIn(t *testing.T) {
	for name, late := range map[string]error{"repeated": tgerr.New(400, "PHONE_CODE_EXPIRED"), "lost": io.ErrUnexpectedEOF} {
		t.Run(name, func(t *testing.T) {
			f := newPhoneTelegram()
			f.signIn = append(f.signIn, func(*tg.AuthSignInRequest) (tg.AuthAuthorizationClass, error) {
				f.signedIn = true
				return nil, late
			})
			p := startPhone(t, f, nil)
			p.sendCode()
			if next, err := p.SubmitCode(t.Context(), testCode); err != nil || next != PhaseVerifying {
				t.Fatal(next, err)
			}
			waitPhase(t, p.Runner, PhaseReady)
		})
	}
}

func TestLostSignInAndStatusEndsTheSession(t *testing.T) {
	f := newPhoneTelegram()
	f.statusErr = io.ErrUnexpectedEOF
	f.signIn = append(f.signIn, func(*tg.AuthSignInRequest) (tg.AuthAuthorizationClass, error) { return nil, io.ErrUnexpectedEOF })
	p := startPhone(t, f, nil)
	p.sendCode()
	_, err := p.SubmitCode(t.Context(), testCode)
	wantCode(t, err, ClassNetwork)
	select {
	case err := <-p.done:
		p.done <- err
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the session kept waiting instead of reconnecting")
	}
}

func TestCodeDelivery(t *testing.T) {
	sent := func(ty tg.AuthSentCodeTypeClass) tg.AuthSentCodeClass {
		return &tg.AuthSentCode{Type: ty, PhoneCodeHash: testHash}
	}
	for _, tc := range []struct {
		sent tg.AuthSentCodeClass
		ch   CodeChannel
		n    int
	}{
		{sent(&tg.AuthSentCodeTypeSMS{Length: 6}), ChannelSMS, 6},
		{sent(&tg.AuthSentCodeTypeCall{Length: 5}), ChannelCall, 5},
		{sent(&tg.AuthSentCodeTypeFragmentSMS{URL: "https://fragment.example/" + testPhone, Length: 5}), ChannelFragment, 5},
		{sent(&tg.AuthSentCodeTypeEmailCode{EmailPattern: "a**@example.com", Length: 6}), ChannelEmail, 6},
		{sent(&tg.AuthSentCodeTypeApp{}), ChannelApp, 5},
	} {
		f := newPhoneTelegram()
		f.sent, f.signIn = tc.sent, append(f.signIn, accept)
		p := startPhone(t, f, nil)
		if info := p.sendCode(); info.Channel != tc.ch || info.Length != tc.n {
			t.Fatalf("%+v", info)
		}
		code := strings.Repeat("7", tc.n)
		if _, err := p.SubmitCode(t.Context(), code); err != nil {
			t.Fatal(tc.ch, err)
		}
		f.mu.Lock()
		got := f.lastSignIn.PhoneCode
		if tc.ch == ChannelEmail {
			v, _ := f.lastSignIn.GetEmailVerification()
			got = v.(*tg.EmailVerificationCode).Code
		}
		f.mu.Unlock()
		if got != code {
			t.Fatalf("%s: sent %q", tc.ch, got)
		}
	}
	for _, s := range []tg.AuthSentCodeClass{
		sent(&tg.AuthSentCodeTypeFlashCall{Pattern: "*"}),
		sent(&tg.AuthSentCodeTypeMissedCall{Prefix: "1", Length: 4}),
		sent(&tg.AuthSentCodeTypeFirebaseSMS{Length: 5}),
		sent(&tg.AuthSentCodeTypeSetUpEmailRequired{}),
		sent(&tg.AuthSentCodeTypeSMSWord{}),
		&tg.AuthSentCodePaymentRequired{PhoneCodeHash: testHash},
	} {
		f := newPhoneTelegram()
		f.sent = s
		p := startPhone(t, f, nil)
		_, err := p.StartPhoneLogin(t.Context(), testPhone, nil)
		wantCode(t, err, ClassCodeUnsupported)
		f.wantCancelled(t)
	}
}

func (f *phoneTelegram) wantCancelled(t *testing.T) {
	t.Helper()
	select {
	case req := <-f.cancelled:
		if req.PhoneNumber != testPhone || req.PhoneCodeHash != testHash {
			t.Fatalf("%+v", req)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("auth.cancelCode was never sent")
	}
}

func TestCancelAndExpiryReleaseTheCode(t *testing.T) {
	t.Run("cancel", func(t *testing.T) {
		f := newPhoneTelegram()
		p := startPhone(t, f, nil)
		p.sendCode()
		if err := p.CancelLogin(); err != nil {
			t.Fatal(err)
		}
		f.wantCancelled(t)
		if st := waitStatus(t, p.Runner, "logged out", func(s Status) bool { return s.Phase == PhaseLoggedOut }); st.Error != "" || st.PhoneCode != nil {
			t.Fatalf("%+v", st)
		}
		p.sendCode()
	})
	t.Run("while sending", func(t *testing.T) {
		f := newPhoneTelegram()
		f.holdSend = make(chan struct{})
		p := startPhone(t, f, nil)
		res := make(chan error, 1)
		go func() { _, err := p.StartPhoneLogin(context.Background(), testPhone, nil); res <- err }()
		waitStatus(t, p.Runner, "sending", func(s Status) bool { return s.Phase == PhaseSendingCode && f.count("auth.sendCode") == 1 })
		_, err := p.StartPhoneLogin(t.Context(), testPhone, nil)
		wantCode(t, err, ClassLoginBusy)
		if err := p.CancelLogin(); err != nil {
			t.Fatal(err)
		}
		wantCode(t, <-res, ClassLoginCancelled)
	})
	t.Run("expiry", func(t *testing.T) {
		f := newPhoneTelegram()
		p := startPhone(t, f, func(_ *RunnerOptions, r *Runner) {
			if r != nil {
				r.codeTimeout = 30 * time.Millisecond
			}
		})
		p.sendCode()
		f.wantCancelled(t)
		waitStatus(t, p.Runner, "expired", func(s Status) bool {
			return s.Phase == PhaseLoggedOut && s.ErrorCode == ClassCodeExpired && s.PhoneCode == nil
		})
	})
	t.Run("release", func(t *testing.T) {
		f := newPhoneTelegram()
		p := startPhone(t, f, nil)
		p.AbandonLogin() // nothing to release
		p.sendCode()
		p.AbandonLogin()
		if f.count("auth.cancelCode") != 1 {
			t.Fatal("not cancelled before AbandonLogin returned")
		}
	})
}

// Submitting twice spends one try only, and closing the app answers everyone.
func TestSecondSubmitIsRefusedAndShutdownAnswers(t *testing.T) {
	f := newPhoneTelegram()
	f.holdSignIn = make(chan struct{})
	p := startPhone(t, f, nil)
	p.sendCode()
	res := make(chan error, 1)
	go func() { _, err := p.SubmitCode(context.Background(), testCode); res <- err }()
	waitStatus(t, p.Runner, "checking", func(Status) bool { return f.count("auth.signIn") == 1 })
	_, err := p.SubmitCode(t.Context(), testCode)
	wantCode(t, err, ClassLoginBusy)
	p.stop()
	select {
	case err := <-res:
		wantCode(t, err, ClassLoginCancelled)
	case <-time.After(5 * time.Second):
		t.Fatal("SubmitCode hangs after shutdown")
	}
	if n := f.count("auth.signIn"); n != 1 {
		t.Fatalf("%d tries", n)
	}
}

// A request that gave up before a connection was there is never sent later.
func TestAbandonedPhoneRequestIsWithdrawn(t *testing.T) {
	r := NewRunner(RunnerOptions{})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := r.StartPhoneLogin(ctx, testPhone, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if len(r.phoneReq) != 0 || r.phoneBusy {
		t.Fatal("the number is still queued")
	}
}

// SubmitCode racing with the expiry always gets an answer quickly.
func TestSubmitDuringExpiryNeverHangs(t *testing.T) {
	f := newPhoneTelegram()
	p := startPhone(t, f, func(_ *RunnerOptions, r *Runner) {
		if r != nil {
			r.codeTimeout = 3 * time.Millisecond
		}
	})
	for range 20 {
		p.sendCode()
		for {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			_, err := p.SubmitCode(ctx, testCode)
			cancel()
			var le *LoginError
			if !errors.As(err, &le) {
				t.Fatal(err)
			}
			if le.Code != ClassCodeInvalid {
				break
			}
		}
		f.wantCancelled(t)
		waitPhase(t, p.Runner, PhaseLoggedOut)
	}
}

// The QR code is also a link a phone can open, and a number typed in while it
// is shown takes over.
func TestQRLinkAndSwitchToPhone(t *testing.T) {
	f := newPhoneTelegram()
	f.signIn = append(f.signIn, accept)
	p := startPhone(t, f, nil)
	p.StartLogin()
	st := waitStatus(t, p.Runner, "QR", func(s Status) bool { return s.Phase == PhaseQR })
	raw, _ := json.Marshal(st)
	var out struct {
		QRURL string `json:"qr_url"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.QRURL != "tg://login?token=-__-" { // base64url of fb ff fe
		t.Fatal(err, out.QRURL)
	}
	p.sendCode()
	if st := p.Status(); st.Phase != PhaseCode || st.QRURL != "" {
		t.Fatalf("%+v", st)
	}
	if _, err := p.SubmitCode(t.Context(), testCode); err != nil {
		t.Fatal(err)
	}
	waitPhase(t, p.Runner, PhaseReady)
}

// A scanned code wins: the number must not start a second sign-in next to it.
func TestPhoneIsRefusedAfterTheScan(t *testing.T) {
	r := NewRunner(RunnerOptions{})
	r.update(func(s *Status) { s.Phase = PhaseQR })
	scan := make(chan struct{}, 1)
	scanned, stop := r.watchScan(scan, func() { t.Error("QR sign-in was cancelled") })
	scan <- struct{}{}
	<-scanned
	_, err := r.StartPhoneLogin(t.Context(), testPhone, nil)
	wantCode(t, err, ClassLoginBusy)
	if stop() != nil {
		t.Fatal("the number took over")
	}
}

// QR codes name the live accounts so that Telegram refuses them. A phone code
// can't, so the second session is signed out and the live one stays untouched.
func TestPhoneLoginOfALiveAccountIsRefused(t *testing.T) {
	f := newPhoneTelegram()
	f.signIn = append(f.signIn, accept)
	p := startPhone(t, f, func(o *RunnerOptions, _ *Runner) {
		o.ExceptIDs = func() []int64 { return []int64{7} }
		o.Bind = func(int64, string, string, string) (*store.Store, error) {
			t.Error("bound the live account again")
			return nil, errors.New("no")
		}
	})
	p.sendCode()
	if _, err := p.SubmitCode(t.Context(), testCode); err != nil {
		t.Fatal(err)
	}
	st := waitStatus(t, p.Runner, "refused", func(s Status) bool { return s.LoginFailed })
	if st.ErrorCode != ClassAlreadyConnected || f.count("auth.logOut") != 1 {
		t.Fatalf("%+v %v", st, f.calls)
	}
}

// A cancel that was accepted wins over an answer from Telegram that comes
// later: nothing is bound and the new session is signed out.
func TestCancelDuringTheCheckIsNotLost(t *testing.T) {
	for _, step := range []string{"code", "password"} {
		t.Run(step, func(t *testing.T) {
			f := newPhoneTelegram()
			gate, reached := make(chan struct{}), make(chan struct{})
			if step == "code" {
				f.signIn = append(f.signIn, func(*tg.AuthSignInRequest) (tg.AuthAuthorizationClass, error) {
					close(reached)
					<-gate
					return accept(nil)
				})
			} else {
				f.signIn = append(f.signIn, reject(401, "SESSION_PASSWORD_NEEDED"))
				f.password = func() error { close(reached); <-gate; return nil }
			}
			p := startPhone(t, f, func(o *RunnerOptions, _ *Runner) {
				o.Bind = func(int64, string, string, string) (*store.Store, error) {
					t.Error("bound a cancelled sign-in")
					return nil, errors.New("no")
				}
			})
			p.sendCode()
			res := make(chan error, 1)
			if step == "code" {
				go func() { _, err := p.SubmitCode(context.Background(), testCode); res <- err }()
			} else {
				if _, err := p.SubmitCode(t.Context(), testCode); err != nil {
					t.Fatal(err)
				}
				go func() { res <- p.SubmitPassword(context.Background(), "pw-secret") }()
			}
			<-reached
			if step == "password" {
				wantCode(t, p.SubmitPassword(t.Context(), "pw-secret"), ClassLoginBusy)
			}
			if err := p.CancelLogin(); err != nil {
				t.Fatal(err)
			}
			close(gate)
			wantCode(t, <-res, ClassLoginCancelled)
			st := waitStatus(t, p.Runner, "dropped", func(s Status) bool { return s.LoginFailed })
			if st.ErrorCode != ClassLoginCancelled || f.count("auth.logOut") != 1 {
				t.Fatalf("%+v %v", st, f.calls)
			}
		})
	}
}

// Telegram may sign in without a code, also while the user cancels.
func TestSignInWithoutACode(t *testing.T) {
	f := newPhoneTelegram()
	f.sent, f.signedIn = &tg.AuthSentCodeSuccess{Authorization: &tg.AuthAuthorization{User: testUser}}, false
	r := NewRunner(RunnerOptions{})
	info, hash, err := r.sendCode(t.Context(), tg.NewClient(f), auth.NewClient(tg.NewClient(f), nil, 1, ""), testPhone)
	if err != nil || hash != "" || info.Channel != "" {
		t.Fatal(info, hash, err)
	}
	gate := invokeFunc(func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
		if _, ok := in.(*tg.AuthSendCodeRequest); ok {
			r.cancelReq <- struct{}{}
			<-ctx.Done() // the cancel arrived, but the answer was on its way
		}
		return f.Invoke(ctx, in, out)
	})
	done := make(chan error, 1)
	go func() {
		done <- r.Session(context.Background(), tg.NewClient(Chain(gate, Guard())), nil, nil)
	}()
	_, err = r.StartPhoneLogin(t.Context(), testPhone, nil)
	wantCode(t, err, ClassLoginCancelled)
	wantCode(t, <-done, ClassLoginCancelled)
	if f.count("auth.logOut") != 1 || !r.Status().LoginFailed {
		t.Fatal(f.calls)
	}
}

type invokeFunc func(ctx context.Context, in bin.Encoder, out bin.Decoder) error

func (f invokeFunc) Invoke(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
	return f(ctx, in, out)
}

// The answer after the code is lost, so the next connection finds itself
// signed in. The account may be live here all the same.
func TestLiveAccountIsRefusedAfterAReconnect(t *testing.T) {
	f := newPhoneTelegram()
	f.signedIn = true
	r := NewRunner(RunnerOptions{
		ExceptIDs: func() []int64 { return []int64{7} },
		Bind: func(int64, string, string, string) (*store.Store, error) {
			t.Error("bound the live account again")
			return nil, errors.New("no")
		},
	})
	queued := make(chan error, 1)
	go func() { _, err := r.StartPhoneLogin(context.Background(), testPhone, nil); queued <- err }()
	for range 200 {
		if len(r.phoneReq) == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	err := r.Session(t.Context(), tg.NewClient(Chain(f, Guard())), nil, nil)
	wantCode(t, err, ClassAlreadyConnected)
	select {
	case err := <-queued: // not after its 30 seconds
		wantCode(t, err, ClassLoginBusy)
	case <-time.After(5 * time.Second):
		t.Fatal("a number queued while connecting was never answered")
	}
	if _, err := r.StartPhoneLogin(t.Context(), testPhone, nil); err == nil {
		t.Fatal("a runner that ended took a number")
	}
}

// Once a number took over, a QR refresh must not move the connection.
func TestTakeoverStopsAQRMove(t *testing.T) {
	r := NewRunner(RunnerOptions{})
	r.update(func(s *Status) { s.Phase = PhaseQR })
	if !r.claimPhone() || r.verifying() || r.Status().Phase != PhaseSendingCode {
		t.Fatalf("%+v", r.Status())
	}
	r = NewRunner(RunnerOptions{})
	r.update(func(s *Status) { s.Phase = PhaseQR })
	if !r.verifying() || !r.verifying() || r.claimPhone() {
		t.Fatalf("%+v", r.Status())
	}
}

// Telegram isn't known to echo what was sent. If it ever does, it stays out of
// the log and the messages (startPhone checks the log).
func TestEchoedInputIsNotShown(t *testing.T) {
	for _, msg := range []string{"PHONE_" + testPhone[1:] + "_BAD", "CODE_" + testCode, "BAD " + testPhone, "BAD_" + testHash} {
		f := newPhoneTelegram()
		f.signIn = append(f.signIn, reject(400, msg))
		p := startPhone(t, f, nil)
		p.sendCode()
		_, err := p.SubmitCode(t.Context(), testCode)
		wantCode(t, err, ClassTelegramRequest)
		holdsNoSecret(t, "status", p.Status().Error)
		f.mu.Lock()
		f.sendErr = tgerr.New(400, msg)
		f.mu.Unlock()
		_, err = p.StartPhoneLogin(t.Context(), testPhone, nil)
		wantCode(t, err, ClassTelegramRequest)
	}
	if got := logPhoneError(tgerr.New(406, "UPDATE_APP_TO_LOGIN")); got != "UPDATE_APP_TO_LOGIN (406)" {
		t.Fatal(got)
	}
}
