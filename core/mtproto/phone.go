package mtproto

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// CodeChannel is where Telegram sent a sign-in code.
type CodeChannel string

// Channels a code can be typed in from. Any other way to prove the number
// needs an official Telegram app.
const (
	ChannelApp      CodeChannel = "app" // a message from Telegram in the user's other devices
	ChannelSMS      CodeChannel = "sms"
	ChannelCall     CodeChannel = "call"
	ChannelFragment CodeChannel = "fragment" // fragment.com, for anonymous numbers
	ChannelEmail    CodeChannel = "email"    // the account's login email
)

// PhoneCode describes the code Telegram sent. It holds neither the full
// number nor the phone_code_hash: the hash never leaves the sign-in.
type PhoneCode struct {
	PhoneMasked string      `json:"phone_masked"`
	Channel     CodeChannel `json:"channel"`
	Length      int         `json:"length"` // digits to ask for
	// ExpiresAt is when this sign-in gives up waiting for the code.
	ExpiresAt time.Time `json:"expires_at"`
}

// LoginError is a failed step of a phone sign-in. Code is one of the Class
// constants and stays stable, so an interface can translate it. Message is
// plain English and never holds the number, the code or the password.
type LoginError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// RetryAfter is how many seconds to wait (ClassFloodWait only).
	RetryAfter int `json:"retry_after,omitempty"`
}

func (e *LoginError) Error() string { return e.Message }

var (
	errPhoneInvalid = &LoginError{Code: ClassPhoneInvalid, Message: "Please enter your full phone number with the country code, starting with +."}
	errCodeFormat   = &LoginError{Code: ClassCodeInvalid, Message: "Please enter the code exactly as Telegram sent it (digits only)."}
	errCodeExpired  = &LoginError{Code: ClassCodeExpired, Message: "The code expired. Please request a new one."}
	errSignUp       = &LoginError{Code: ClassSignUpRequired, Message: "This number has no Telegram account yet. Create one in the Telegram app first, then sign in here."}
	errDelivery     = &LoginError{Code: ClassCodeUnsupported, Message: "Telegram can't send this app a code for that number. Please sign in with the QR code instead."}
	errLoginBusy    = &LoginError{Code: ClassLoginBusy, Message: "A sign-in step is already in progress."}
	errNoCodeStep   = &LoginError{Code: ClassNoCodeStep, Message: "No code is being requested right now. Please request a new one."}
	errLateCancel   = &LoginError{Code: ClassLoginCancelled, Message: "The sign-in was cancelled."} // but Telegram had accepted it
	errConnected    = &LoginError{Code: ClassAlreadyConnected, Message: "This Telegram account is already connected."}
)

const (
	// phoneCodeTimeout is how long a sign-in waits for the right code.
	phoneCodeTimeout = 5 * time.Minute
	// phoneQueueTimeout bounds the wait for a connection that can send the
	// code. A request that gave up is never sent later.
	phoneQueueTimeout = 30 * time.Second
	// loginCallTimeout bounds one auth.sendCode, auth.signIn or password check,
	// a move to the account's data centre included.
	loginCallTimeout = time.Minute
	// cancelCodeTimeout bounds the best-effort auth.cancelCode.
	cancelCodeTimeout = 3 * time.Second
	// abandonTimeout bounds AbandonLogin.
	abandonTimeout = cancelCodeTimeout + 500*time.Millisecond
	// defaultCodeLength is used when Telegram doesn't say.
	defaultCodeLength = 5
)

// phoneStep is the result of StartPhoneLogin or SubmitCode.
type phoneStep struct {
	code  PhoneCode
	phase Phase
	err   error
}

type phoneRequest struct {
	value string // the number, or the code
	taken func() // called once the number is used (optional)
	res   chan phoneStep
}

// NormalizePhone returns phone as "+" and digits (E.164). It drops spaces and
// the usual separators and refuses a number without its country code.
func NormalizePhone(phone string) (string, error) {
	digits, plus := strings.CutPrefix(stripSeparators(phone), "+")
	if !plus || len(digits) < 7 || len(digits) > 15 || digits[0] == '0' || !allDigits(digits) {
		return "", errPhoneInvalid
	}
	return "+" + digits, nil
}

// stripSeparators drops what people and phone books put between digits,
// including the invisible direction marks that come with a pasted number.
func stripSeparators(s string) string {
	return strings.Map(func(c rune) rune {
		if unicode.IsSpace(c) || unicode.Is(unicode.Cf, c) || unicode.Is(unicode.Pd, c) || strings.ContainsRune("().", c) {
			return -1
		}
		return c
	}, s)
}

func allDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// maskPhone keeps the last two digits.
func maskPhone(phone string) string {
	if len(phone) <= 2 {
		return ""
	}
	return "••••" + phone[len(phone)-2:]
}

// StartPhoneLogin asks Telegram for a sign-in code and returns once it was
// sent. phone is in E.164 form. A QR code nobody scanned yet makes way for it.
// taken (optional) is called when this number, and not a QR code or another
// number, becomes the sign-in. Errors are *LoginError, unless ctx ended first.
func (r *Runner) StartPhoneLogin(ctx context.Context, phone string, taken func()) (PhoneCode, error) {
	phone, err := NormalizePhone(phone)
	if err != nil {
		return PhoneCode{}, err
	}
	res, err := r.phoneCall(ctx, r.phoneReq, phoneRequest{value: phone, taken: taken}, func(p Phase) error {
		switch p {
		case PhaseConnecting, PhaseOffline, PhaseLoggedOut, PhaseQR:
			return nil
		}
		return errLoginBusy
	})
	return res.code, err
}

// SubmitCode checks the code from Telegram. On success it returns the next
// phase: PhasePassword when the account has two-step verification (continue
// with SubmitPassword), PhaseVerifying when the sign-in is being finished.
// After a wrong code the form stays open (PhaseCode) for another try. Errors
// are *LoginError, unless ctx ended first.
func (r *Runner) SubmitCode(ctx context.Context, code string) (Phase, error) {
	code = stripSeparators(code)
	want := defaultCodeLength
	if info := r.Status().PhoneCode; info != nil {
		want = info.Length
	}
	if !allDigits(code) || len(code) != want {
		return "", errCodeFormat
	}
	res, err := r.phoneCall(ctx, r.codeReq, phoneRequest{value: code}, func(p Phase) error {
		if p != PhaseCode {
			return errNoCodeStep
		}
		return nil
	})
	return res.phase, err
}

// phoneCall queues one request for the sign-in and waits for its result. A
// second request is refused, not queued: a double click must not ask for two
// codes or spend two tries. Phase check and queueing are one step, so the
// sign-in can't leave the phase in between and strand the request.
func (r *Runner) phoneCall(ctx context.Context, ch chan phoneRequest, req phoneRequest, allowed func(Phase) error) (phoneStep, error) {
	req.res = make(chan phoneStep, 1)
	r.mu.Lock()
	err := allowed(r.st.Phase)
	if err == nil && (r.phoneBusy || r.st.LoginFailed) { // LoginFailed: this runner ended
		err = errLoginBusy
	}
	if err != nil {
		r.mu.Unlock()
		return phoneStep{}, err
	}
	r.phoneBusy = true
	ch <- req // never blocks: phoneBusy means the buffer is empty
	offline := r.st.Phase == PhaseOffline
	r.mu.Unlock()
	if offline { // someone is waiting: reconnect now
		select {
		case r.retryReq <- struct{}{}:
		default:
		}
	}
	t := time.NewTimer(phoneQueueTimeout)
	defer t.Stop()
	for {
		select {
		case res := <-req.res:
			return res, res.err
		case <-ctx.Done():
			r.withdraw(ch, req)
			return phoneStep{}, ctx.Err()
		case <-t.C:
			if r.withdraw(ch, req) {
				if st := r.Status(); st.Phase == PhaseOffline && strings.HasPrefix(st.ErrorCode, "PROXY_") {
					return phoneStep{}, &LoginError{Code: st.ErrorCode, Message: st.Error}
				}
				return phoneStep{}, asLoginError(context.DeadlineExceeded)
			} // else it is being worked on, and that always ends with an answer
		}
	}
}

// withdraw takes a request back that the sign-in did not pick up.
func (r *Runner) withdraw(ch chan phoneRequest, req phoneRequest) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case got := <-ch:
		if got.res == req.res {
			r.phoneBusy = false
			return true
		}
		ch <- got // a later request of someone else
	default:
	}
	return false
}

// refuse answers a request that was queued just before the sign-in moved on.
func (r *Runner) refuse(ch chan phoneRequest, err *LoginError) {
	select {
	case req := <-ch:
		r.answerPhone(&req, phoneStep{err: err}, func(*Status) {})
	default:
	}
}

// answerPhone shows the outcome of a step and then hands it to the waiting
// call (if there is one), so the caller never reads an older status.
func (r *Runner) answerPhone(req *phoneRequest, res phoneStep, show func(*Status)) {
	r.update(func(s *Status) {
		if req.res != nil {
			r.phoneBusy = false
		}
		show(s)
	})
	if req.res != nil {
		req.res <- res
		req.res = nil
	}
}

// claimPhone starts a phone sign-in unless a scanned QR code was first.
func (r *Runner) claimPhone() (ok bool) {
	r.update(func(s *Status) {
		if s.Phase == PhaseLoggedOut || s.Phase == PhaseQR {
			s.Phase, s.QRURL, s.Error = PhaseSendingCode, "", ""
			ok = true
		}
	})
	return ok
}

// phoneLogin runs one phone sign-in: send the code, check what the user
// types, then the 2FA password if the account has one. req is answered by the
// caller if it returns an error.
func (r *Runner) phoneLogin(ctx context.Context, api *tg.Client, a *auth.Client, req *phoneRequest) error {
	phone := req.value
	if req.taken != nil {
		req.taken()
	}
	info, hash, err := r.sendCode(ctx, api, a, phone)
	if err == nil && hash == "" { // Telegram signed in without a code
		err = r.finishLogin()
		r.answerPhone(req, phoneStep{code: info, phase: PhaseVerifying, err: err}, func(*Status) {})
	}
	if err != nil || hash == "" {
		return err
	}
	r.opts.Log("telegram: sign-in code sent [%s]", info.Channel)
	expire := time.NewTimer(r.codeTimeout)
	defer expire.Stop()
	info.ExpiresAt = time.Now().Add(r.codeTimeout)
	r.answerPhone(req, phoneStep{code: info, phase: PhaseCode}, func(s *Status) { s.Phase, s.PhoneCode = PhaseCode, &info })
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.cancelReq:
			cancelCode(ctx, api, phone, hash)
			return ErrLoginCancelled
		case <-expire.C:
			cancelCode(ctx, api, phone, hash)
			return errCodeExpired
		case *req = <-r.codeReq:
		}
		r.update(func(s *Status) { s.Error = "" }) // the last try's message
		err := r.signIn(ctx, api, a, phone, hash, req.value, info.Channel)
		switch {
		case err == nil:
			err = r.finishLogin()
			r.answerPhone(req, phoneStep{phase: PhaseVerifying, err: err}, func(*Status) {})
			return err
		case tgerr.Is(err, "SESSION_PASSWORD_NEEDED"):
			r.opts.Log("telegram: code accepted, 2FA password required")
			r.answerPhone(req, phoneStep{phase: PhasePassword}, func(s *Status) { s.Phase = PhasePassword })
			return r.passwordStep(ctx, a)
		case ctx.Err() != nil || errors.Is(err, errConnectionLost) || !codeRetryable(err):
			if errors.Is(err, errSignUp) {
				cancelCode(ctx, api, phone, hash)
			}
			return err
		}
		r.opts.Log("telegram: sign-in code check failed [%s]", logPhoneError(err))
		r.opts.OnError(ErrorClass(err))
		le := asLoginError(err)
		r.answerPhone(req, phoneStep{err: le}, func(s *Status) { s.Error, s.ErrorCode = le.Message, le.Code })
	}
}

// codeRetryable reports whether the same code request still stands after err.
func codeRetryable(err error) bool {
	switch ErrorClass(err) {
	case ClassCodeInvalid, ClassFloodWait, ClassNetwork:
		return true
	case ClassTelegramServer:
		return !tgerr.Is(err, "AUTH_RESTART")
	}
	return false
}

// sendCode asks for a code. CancelLogin interrupts it. An empty hash without
// an error means that no code is needed.
func (r *Runner) sendCode(ctx context.Context, api *tg.Client, a *auth.Client, phone string) (info PhoneCode, hash string, err error) {
	info.PhoneMasked = maskPhone(phone)
	var sent tg.AuthSentCodeClass
	cancelled, err := r.interruptible(ctx, func(ctx context.Context) (err error) {
		sent, err = a.SendCode(ctx, phone, auth.SendCodeOptions{})
		return err
	})
	if err != nil {
		if cancelled {
			err = ErrLoginCancelled
		}
		return info, "", err
	}
	switch s := sent.(type) {
	case *tg.AuthSentCode:
		hash = s.PhoneCodeHash
		info.Channel, info.Length = codeChannel(s.Type)
	case *tg.AuthSentCodeSuccess:
		if err := authorized(s.Authorization); err != nil || !cancelled {
			return info, "", err
		}
		return info, "", errLateCancel
	case *tg.AuthSentCodePaymentRequired:
		hash = s.PhoneCodeHash // no channel: cancelled below
	}
	if hash != "" && info.Channel != "" && !cancelled {
		return info, hash, nil
	}
	if hash != "" {
		cancelCode(ctx, api, phone, hash)
	}
	if cancelled {
		return info, "", ErrLoginCancelled
	}
	return info, "", errDelivery
}

// interruptible runs one request that CancelLogin may cut short.
func (r *Runner) interruptible(ctx context.Context, f func(context.Context) error) (cancelled bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, loginCallTimeout)
	defer cancel()
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-r.cancelReq:
			cancelled = true
			cancel()
		case <-stop:
		}
	}()
	err = f(ctx)
	close(stop)
	<-done
	return cancelled, err
}

// codeChannel names a delivery and the number of digits; "" if this app
// can't use it.
func codeChannel(t tg.AuthSentCodeTypeClass) (ch CodeChannel, length int) {
	switch t := t.(type) {
	case *tg.AuthSentCodeTypeApp:
		ch, length = ChannelApp, t.Length
	case *tg.AuthSentCodeTypeSMS:
		ch, length = ChannelSMS, t.Length
	case *tg.AuthSentCodeTypeCall:
		ch, length = ChannelCall, t.Length
	case *tg.AuthSentCodeTypeFragmentSMS:
		ch, length = ChannelFragment, t.Length
	case *tg.AuthSentCodeTypeEmailCode:
		ch, length = ChannelEmail, t.Length
	}
	if length <= 0 {
		length = defaultCodeLength
	}
	return ch, length
}

// signIn checks one code.
func (r *Runner) signIn(ctx context.Context, api *tg.Client, a *auth.Client, phone, hash, code string, ch CodeChannel) error {
	in := &tg.AuthSignInRequest{PhoneNumber: phone, PhoneCodeHash: hash}
	if ch == ChannelEmail {
		in.SetEmailVerification(&tg.EmailVerificationCode{Code: code})
	} else {
		in.SetPhoneCode(code)
	}
	sctx, cancel := context.WithTimeout(ctx, loginCallTimeout)
	res, err := api.AuthSignIn(sctx, in)
	cancel()
	if err == nil {
		return authorized(res)
	}
	if tgerr.Is(err, "SESSION_PASSWORD_NEEDED") {
		return err
	}
	return r.settle(ctx, a, "code", err)
}

// authorized is nil for a finished sign-in. A number without an account is
// refused: this app never calls auth.signUp.
func authorized(res tg.AuthAuthorizationClass) error {
	switch res.(type) {
	case *tg.AuthAuthorization:
		return nil
	case *tg.AuthAuthorizationSignUpRequired:
		return errSignUp
	}
	return fmt.Errorf("unexpected sign-in answer %T", res)
}

// cancelCode tells Telegram that the code won't be used. Best effort: the
// code expires by itself.
func cancelCode(ctx context.Context, api *tg.Client, phone, hash string) {
	ctx, cancel := context.WithTimeout(ctx, cancelCodeTimeout)
	defer cancel()
	_, _ = api.AuthCancelCode(ctx, &tg.AuthCancelCodeRequest{PhoneNumber: phone, PhoneCodeHash: hash})
}

// AbandonLogin cancels a sign-in and gives Telegram a moment to hear about it:
// an unused code is cancelled, and a session that was accepted meanwhile is
// signed out. Refuse Bind from then on and call this before stopping the
// runner. It returns at once if no code or password step is open.
func (r *Runner) AbandonLogin() {
	waiting := func() bool {
		switch r.Status().Phase {
		case PhaseSendingCode, PhaseCode, PhasePassword, PhaseVerifying:
			return true
		}
		return false
	}
	_ = r.CancelLogin() // refused in PhaseVerifying: there Bind refuses it
	for end := time.Now().Add(abandonTimeout); waiting() && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
}

// logPhoneError is logError for a request that carried the number or the code.
// It leaves out anything an answer could have echoed: numbers, and names that
// are not plain capital letters.
func logPhoneError(err error) string {
	e, ok := tgerr.As(err)
	if !ok {
		return errorCode(err)
	}
	if d, flood := tgerr.AsFloodWait(err); flood {
		return fmt.Sprintf("FLOOD_WAIT_%d (%d)", int(d/time.Second), e.Code)
	}
	name := e.Type
	if strings.Trim(name, "ABCDEFGHIJKLMNOPQRSTUVWXYZ_") != "" {
		name = ErrorClass(err)
	}
	return fmt.Sprintf("%s (%d)", name, e.Code)
}

// asLoginError is what the phone form shows for err.
func asLoginError(err error) *LoginError {
	var le *LoginError
	if errors.As(err, &le) {
		return le
	}
	if errors.Is(err, context.Canceled) {
		err = ErrLoginCancelled // the app is closing
	}
	le = &LoginError{Code: ErrorClass(err)}
	switch le.Code {
	case ClassFloodWait:
		d, _ := tgerr.AsFloodWait(err)
		le.RetryAfter = int((d + time.Second - 1) / time.Second)
		le.Message = "Too many attempts. Please wait " + waitText(d) + ", then try again."
	case ClassPhoneInvalid:
		le.Message = "Telegram doesn't recognise this phone number. Please check it, including the country code."
	case ClassPhoneBanned:
		le.Message = "Telegram has banned this phone number."
	case ClassPhoneFlood:
		le.Message = "Too many codes were requested for this number. Please try again later."
	case ClassCodeInvalid:
		le.Message = "That code didn't work. Please check it and try again."
	case ClassCodeExpired:
		return errCodeExpired
	case ClassSignUpRequired:
		return errSignUp
	case ClassPasswordNeeded:
		le.Message = "This account needs its two-step verification password."
	case ClassLoginCancelled:
		le.Message = "The sign-in was cancelled."
	case ClassSessionRevoked:
		le.Message = "This sign-in is no longer valid. Please start again."
	case ClassTelegramServer:
		le.Message = "Telegram is having trouble right now. Please try again."
	case ClassNetwork:
		le.Message = "Couldn’t reach Telegram. Please try again."
	case ClassTelegramRequest:
		le.Message = "Telegram refused this sign-in. Please try again, or use the QR code."
	case ClassInternal: // no details: they are not from a fixed vocabulary
		le.Message = "Something went wrong. Please try again."
	default:
		le.Message = friendlyError(err)
	}
	return le
}
