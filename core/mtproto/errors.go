package mtproto

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/gotd/td/pool"
	"github.com/gotd/td/rpc"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tgerr"

	"github.com/GramCrewHQ/telegram-mcp/core/netproxy"
)

// ErrWrongPassword is returned by SubmitPassword for a rejected password.
var ErrWrongPassword = errors.New("That password didn't work. Please try again.")

func blockedByGuard(err error) bool {
	return errors.Is(err, ErrForbiddenReadReceipt) || errors.Is(err, ErrForbiddenWrite) || errors.Is(err, ErrForbiddenFile)
}

// friendlyError turns an error into one short sentence for the UI. Only a
// connection problem says "Can't reach Telegram"; an answer from Telegram
// names its error code and anything else carries a short technical detail,
// so a screenshot (or the debug log) is enough to tell what went wrong.
func friendlyError(err error) string {
	if err == nil {
		return ""
	}
	if d, ok := tgerr.AsFloodWait(err); ok {
		return "Telegram asked us to slow down. Retrying in " + waitText(d) + "."
	}
	switch {
	case blockedByGuard(err):
		return "GramCrew's safety guard stopped a request (" + detail(err) + ")."
	case errors.Is(err, auth.ErrPasswordInvalid), tgerr.Is(err, "PASSWORD_HASH_INVALID"):
		return ErrWrongPassword.Error()
	case tgerr.Is(err, "API_ID_INVALID"):
		return "Your Telegram app credentials (api_id / api_hash) were rejected."
	case tgerr.Is(err, "API_ID_PUBLISHED_FLOOD"):
		return "Telegram is limiting this app ID right now (API_ID_PUBLISHED_FLOOD). Please try again later."
	case tgerr.Is(err, "AUTH_KEY_UNREGISTERED", "AUTH_KEY_INVALID", "SESSION_REVOKED", "SESSION_EXPIRED", "USER_DEACTIVATED"):
		return "This device was signed out from Telegram. Please scan again."
	}
	if e, ok := tgerr.As(err); ok {
		if e.Code >= 500 || e.Code < 0 {
			return "Telegram is having trouble right now (" + e.Type + "). We’ll keep retrying."
		}
		return "Telegram returned an error: " + e.Type + "."
	}
	if p := proxyProblem(err); p != nil {
		return p.Error()
	}
	if isNetwork(err) {
		return "Can’t reach Telegram right now. We’ll keep retrying."
	}
	return "Something went wrong: " + detail(err) + "."
}

// errorCode classifies err for the debug log: the Telegram error type, or
// PASSWORD_HASH_INVALID, BLOCKED_BY_GUARD, NETWORK or INTERNAL.
func errorCode(err error) string {
	var le *LoginError
	switch {
	case err == nil:
		return "OK"
	case errors.As(err, &le):
		return le.Code
	case errors.Is(err, auth.ErrPasswordInvalid):
		return "PASSWORD_HASH_INVALID"
	case blockedByGuard(err):
		return "BLOCKED_BY_GUARD"
	}
	if e, ok := tgerr.As(err); ok {
		return e.Type
	}
	if p := proxyProblem(err); p != nil {
		return string(p.Reason)
	}
	if isNetwork(err) {
		return "NETWORK"
	}
	return "INTERNAL"
}

// Error classes reported through RunnerOptions.OnError: a fixed vocabulary
// with no text and no ids in it. A problem with the proxy is a netproxy.Reason.
const (
	ClassFloodWait       = "FLOOD_WAIT"
	Class2FABadPassword  = "2FA_BAD_PASSWORD"
	ClassQRExpired       = "QR_EXPIRED"
	ClassNetwork         = "NETWORK_ERROR"
	ClassSessionRevoked  = "SESSION_REVOKED"
	ClassTelegramServer  = "TELEGRAM_SERVER_ERROR"
	ClassTelegramRequest = "TELEGRAM_REQUEST_ERROR"
	ClassBlockedByGuard  = "BLOCKED_BY_GUARD"
	ClassInternal        = "INTERNAL"

	// Phone sign-in. The first group are Telegram's own names.
	ClassPhoneInvalid   = "PHONE_NUMBER_INVALID"
	ClassPhoneBanned    = "PHONE_NUMBER_BANNED"
	ClassPhoneFlood     = "PHONE_NUMBER_FLOOD"
	ClassCodeInvalid    = "PHONE_CODE_INVALID"
	ClassCodeExpired    = "PHONE_CODE_EXPIRED"
	ClassPasswordNeeded = "SESSION_PASSWORD_NEEDED"
	ClassAppIDFlood     = "API_ID_PUBLISHED_FLOOD"
	ClassAppIDInvalid   = "API_ID_INVALID"

	ClassSignUpRequired   = "SIGN_UP_REQUIRED"      // the number has no Telegram account
	ClassCodeUnsupported  = "CODE_UNSUPPORTED"      // Telegram offers this number no code that can be typed in here
	ClassNoCodeStep       = "NO_CODE_REQUESTED"     // SubmitCode without a code to wait for
	ClassLoginBusy        = "LOGIN_IN_PROGRESS"     // another step is still running
	ClassLoginCancelled   = "LOGIN_CANCELLED"       // CancelLogin, or the app is closing
	ClassAlreadyConnected = "ACCOUNT_ALREADY_ADDED" // signed in here already; the new session was signed out
	ClassBindFailed       = "ACCOUNT_NOT_SAVED"
)

// telegramClass maps Telegram's sign-in errors to their class.
var telegramClass = map[string]string{
	"PHONE_NUMBER_INVALID":    ClassPhoneInvalid,
	"PHONE_NUMBER_BANNED":     ClassPhoneBanned,
	"PHONE_NUMBER_FLOOD":      ClassPhoneFlood,
	"PHONE_PASSWORD_FLOOD":    ClassPhoneFlood,
	"PHONE_CODE_INVALID":      ClassCodeInvalid,
	"PHONE_CODE_EMPTY":        ClassCodeInvalid,
	"CODE_INVALID":            ClassCodeInvalid,
	"PHONE_CODE_EXPIRED":      ClassCodeExpired,
	"PHONE_CODE_HASH_EMPTY":   ClassCodeExpired,
	"EMAIL_VERIFY_EXPIRED":    ClassCodeExpired,
	"PHONE_NUMBER_UNOCCUPIED": ClassSignUpRequired,
	"SESSION_PASSWORD_NEEDED": ClassPasswordNeeded,
	"API_ID_PUBLISHED_FLOOD":  ClassAppIDFlood,
	"API_ID_INVALID":          ClassAppIDInvalid,
}

// ErrorClass maps err to one of the classes above.
func ErrorClass(err error) string {
	var le *LoginError
	if errors.As(err, &le) {
		return le.Code
	}
	if _, ok := tgerr.AsFloodWait(err); ok {
		return ClassFloodWait
	}
	switch {
	case errors.Is(err, auth.ErrPasswordInvalid), tgerr.Is(err, "PASSWORD_HASH_INVALID"):
		return Class2FABadPassword
	case blockedByGuard(err):
		return ClassBlockedByGuard
	case errors.Is(err, errReauthenticate), tgerr.Is(err, "AUTH_KEY_UNREGISTERED", "AUTH_KEY_INVALID", "SESSION_REVOKED", "SESSION_EXPIRED", "USER_DEACTIVATED"):
		return ClassSessionRevoked
	case errors.Is(err, ErrLoginCancelled):
		return ClassLoginCancelled
	case errors.Is(err, ErrBindFailed):
		return ClassBindFailed
	}
	if e, ok := tgerr.As(err); ok {
		if class := telegramClass[e.Type]; class != "" {
			return class
		}
		if e.Code >= 500 || e.Code < 0 {
			return ClassTelegramServer
		}
		return ClassTelegramRequest
	}
	if p := proxyProblem(err); p != nil {
		return string(p.Reason)
	}
	if isNetwork(err) {
		return ClassNetwork
	}
	return ClassInternal
}

// logError is err for the debug log, from a fixed vocabulary only: the
// Telegram error type and code, or one of errorCode's classes. Error text is
// never logged, since wrapped errors can carry chat ids or addresses.
func logError(err error) string {
	if e, ok := tgerr.As(err); ok {
		if e.Argument != 0 {
			return fmt.Sprintf("%s_%d (%d)", e.Type, e.Argument, e.Code)
		}
		return fmt.Sprintf("%s (%d)", e.Type, e.Code)
	}
	return errorCode(err)
}

// passwordAnswer is what the password form shows for the result of a check:
// nil when Telegram accepted it, ErrWrongPassword for a wrong password, and a
// plain sentence otherwise (the form stays open for another try).
func passwordAnswer(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, errLateCancel) {
		return errLateCancel
	}
	if d, ok := tgerr.AsFloodWait(err); ok {
		return fmt.Errorf("Too many attempts. Please wait %s, then try again.", waitText(d))
	}
	switch {
	case errors.Is(err, auth.ErrPasswordInvalid), tgerr.Is(err, "PASSWORD_HASH_INVALID"):
		return ErrWrongPassword
	case tgerr.Is(err, "SRP_ID_INVALID", "SRP_PASSWORD_CHANGED"):
		return errors.New("Telegram asked for a fresh check. Please enter your password again.")
	}
	// The form waits for the next try, so nothing here says "we'll keep retrying".
	if e, ok := tgerr.As(err); ok && (e.Code >= 500 || e.Code < 0) {
		return errors.New("Telegram is having trouble right now (" + e.Type + "). Please try again.")
	}
	if p := proxyProblem(err); p != nil {
		return errors.New(p.Error())
	}
	if isNetwork(err) {
		return errors.New("Couldn’t reach Telegram to check the password. Please try again.")
	}
	return errors.New(friendlyError(err))
}

// loginGone reports that the pending sign-in can no longer be completed with
// a password (Telegram dropped it): the user has to scan a new QR code.
func loginGone(err error) bool {
	return tgerr.IsCode(err, 401)
}

// proxyProblem is the problem with the user's proxy in err, or nil.
func proxyProblem(err error) *netproxy.Error {
	p, _ := errors.AsType[*netproxy.Error](err)
	return p
}

func isNetwork(err error) bool {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return false // a local file problem, not the network
	}
	var ne net.Error
	return errors.As(err, &ne) || proxyProblem(err) != nil ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ETIMEDOUT) ||
		errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, pool.ErrConnDead) || errors.Is(err, rpc.ErrEngineClosed) || errors.Is(err, rpc.ErrResultLost)
}

// waitText renders a wait as "30 seconds", "5 minutes" or "2 hours" (rounded up).
func waitText(d time.Duration) string {
	unit := func(n int64, name string) string {
		if n == 1 {
			return "1 " + name
		}
		return fmt.Sprintf("%d %ss", n, name)
	}
	switch {
	case d <= time.Minute:
		return unit(max(int64((d+time.Second-1)/time.Second), 1), "second")
	case d <= time.Hour:
		return unit(int64((d+time.Minute-1)/time.Minute), "minute")
	}
	return unit(int64((d+time.Hour-1)/time.Hour), "hour")
}

// detail is a short, single-line form of err for the UI.
func detail(err error) string {
	s := err.Error()
	const maxRunes = 160
	if utf8.RuneCountInString(s) > maxRunes {
		r := []rune(s)
		s = string(r[:maxRunes]) + "…"
	}
	return s
}

// LogError is logError for other packages' debug lines (codes only).
func LogError(err error) string { return logError(err) }
