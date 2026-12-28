package mtproto

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cenkalti/backoff/v4"
	"github.com/gotd/td/crypto"
	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// Phase is the login/connection phase shown in the UI.
type Phase string

// Phases.
const (
	PhaseConnecting  Phase = "connecting"
	PhaseLoggedOut   Phase = "logged_out" // connected, waiting for the user to start a sign-in
	PhaseQR          Phase = "qr"
	PhaseSendingCode Phase = "sending_code" // asking Telegram to send a code to a phone number
	PhaseCode        Phase = "code"         // waiting for that code (see Status.PhoneCode)
	PhaseVerifying   Phase = "verifying"    // QR code scanned (or code or password accepted), Telegram is finishing the sign-in
	PhasePassword    Phase = "password"
	PhaseReady       Phase = "ready"
	PhaseOffline     Phase = "offline"
)

// Status is a snapshot of the runner.
type Status struct {
	LoginFailed bool  `json:"login_failed,omitempty"`
	Phase       Phase `json:"phase"`
	// QRURL is the login link "tg://login?token=..." (base64url). Show it as a
	// QR code, or open it as a link on a phone: Telegram then asks to confirm
	// the sign-in. A new one replaces it about every 30 seconds.
	QRURL     string    `json:"qr_url,omitempty"`
	QRExpires time.Time `json:"qr_expires,omitempty"`
	// PhoneCode is set in PhaseCode only. Don't change what it points to.
	PhoneCode *PhoneCode `json:"phone_code,omitempty"`
	Error     string     `json:"error,omitempty"`
	// ErrorCode is the Class constant that goes with Error, for translation.
	ErrorCode string    `json:"error_code,omitempty"`
	Account   string    `json:"account,omitempty"`
	Username  string    `json:"username,omitempty"`
	LastSync  time.Time `json:"last_sync,omitempty"`
	Syncing   bool      `json:"syncing"`
	// CatchingUp is a sync round started because the computer woke up.
	CatchingUp bool `json:"catching_up"`
	// SyncDone / SyncTotal count the allowlisted chats of the running round.
	SyncDone  int `json:"sync_done"`
	SyncTotal int `json:"sync_total"`
	// SyncPaused: no messages are fetched or indexed until resumed.
	SyncPaused bool `json:"sync_paused"`
}

// RunnerOptions configures a Runner.
type RunnerOptions struct {
	APIID      int
	APIHash    string
	AppVersion string
	Session    session.Storage
	Store      *store.Store
	// AccountID pins restored sessions. Bind promotes a QR session before
	// the first gateway, update or sync can touch any account data.
	AccountID  int64
	RevokeOnly bool
	Bind       func(id int64, name, username, masked string) (*store.Store, error)
	Jitter     func() time.Duration
	// ExceptIDs lists the accounts signed in on this computer, read for every
	// new QR code: Telegram then refuses to sign one of them in twice. An
	// account that has to sign in again must not be listed. Optional.
	ExceptIDs func() []int64
	// SyncEvery is the background top-up period for allowlisted chats.
	SyncEvery time.Duration
	// Log receives one line per connection/login event for the local debug
	// log (states and error codes only, never the password). Optional.
	Log func(format string, args ...any)
	// Lookback is how far the first sync of a chat goes back (optional,
	// read at every round; Backfill when it returns 0).
	Lookback func() time.Duration
	// Paused starts the runner with sync paused (see SetPaused).
	Paused bool
	// Pace is the one of the account's previous runner (see Runner.Pace), so a
	// FLOOD_WAIT is not forgotten. nil: a new one.
	Pace *Pace
	// ResetAccount deletes everything local of the previous account when a
	// different one signs in (store.NeedsWipe). Defaults to Store.WipeAll;
	// the app also stops running AI calls and drops cached photos.
	ResetAccount func(ctx context.Context) error
	// OnPhase fires after every phase change (read it with Status), so the
	// screen follows a sign-in at once instead of on its next poll. It must
	// not block. Optional.
	OnPhase func()
	// OnError receives the class (ErrorClass, or ClassQRExpired) of
	// every connection, sign-in and sync error. While Telegram stays out of
	// reach for the same reason, that is reported once. Optional.
	OnError func(class string)
	// Dial opens the connections to Telegram, for a proxy (netproxy.Dialer).
	// nil connects directly.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// Runner owns the Telegram connection: login, live updates and sync loop.
type Runner struct {
	opts RunnerOptions

	mu        sync.Mutex
	st        Status
	gw        *Gateway
	syncer    *Syncer
	last      *Syncer // of the latest connection, also when it ended
	folders   []Folder
	filters   *tg.MessagesDialogFilters // raw, so members follow the chat list
	foldersAt time.Time
	foldersMu sync.Mutex // held while the members are saved
	fileDC    func(ctx context.Context, dc int) (tg.Invoker, error)

	qrTimeout   time.Duration
	codeTimeout time.Duration
	loginReq    chan struct{}
	phoneReq    chan phoneRequest // a number to sign in with
	codeReq     chan phoneRequest // the code Telegram sent to it
	phoneBusy   bool              // one of those two is on its way or being answered
	pwCh        chan pwRequest
	cancelReq   chan struct{}
	pwResult    chan error // reply channel of the password being checked
	pwBusy      bool       // a password is on its way or being checked
	syncReq     chan struct{}
	retryReq    chan struct{}
	drop        context.CancelFunc // ends the connection of this moment
	redial      bool               // Reconnect asked for a new connection
	late        bool               // Reconnect waits for the end of a sign-in
	lost        bool               // the error in st is about the connection
	// resync asks the sync loop to forget the cursors before its next round.
	resync atomic.Bool
}

type pwRequest struct {
	pw  string
	res chan error
}

var ErrBindFailed = errors.New("could not save this account; please scan again")
var errReauthenticate = errors.New("Telegram signed this device out; please scan again")

// errConnectionLost: a password or code check got no answer, and neither did
// the question whether it signed in. Run has to reconnect.
var errConnectionLost = errors.New("connection lost while signing in")

// ErrLoginCancelled ends the password or code step.
var ErrLoginCancelled = errors.New("login cancelled")

// ErrNotReady is returned for actions that need a logged-in session.
var ErrNotReady = errors.New("telegram is not connected yet")

// qrLoginTimeout is how long an unscanned QR code keeps refreshing (a new
// token about every 30 seconds). Then the user has to ask for a new one.
const qrLoginTimeout = 3 * time.Minute

// loginStatusTimeout bounds the "is it signed in?" question after a failed
// password or code check, while the form is waiting.
const loginStatusTimeout = 15 * time.Second

// NewRunner creates a runner; call Run to start it.
func NewRunner(o RunnerOptions) *Runner {
	if o.Jitter == nil {
		o.Jitter = func() time.Duration { return rand.N(3 * time.Second) }
	}
	if o.SyncEvery == 0 {
		o.SyncEvery = 2 * time.Minute
	}
	if o.Log == nil {
		o.Log = func(string, ...any) {}
	}
	if o.ResetAccount == nil {
		o.ResetAccount = func(ctx context.Context) error { return o.Store.WipeAll(ctx) }
	}
	if o.Pace == nil {
		o.Pace = NewPace()
	}
	if o.OnPhase == nil {
		o.OnPhase = func() {}
	}
	if o.OnError == nil {
		o.OnError = func(string) {}
	}
	return &Runner{
		opts:        o,
		st:          Status{Phase: PhaseConnecting, SyncPaused: o.Paused},
		qrTimeout:   qrLoginTimeout,
		codeTimeout: phoneCodeTimeout,
		phoneReq:    make(chan phoneRequest, 1),
		codeReq:     make(chan phoneRequest, 1),
		loginReq:    make(chan struct{}, 1),
		pwCh:        make(chan pwRequest),
		cancelReq:   make(chan struct{}, 1),
		syncReq:     make(chan struct{}, 1),
		retryReq:    make(chan struct{}, 1),
	}
}

// Pace is shared by all connections of this runner.
func (r *Runner) Pace() *Pace { return r.opts.Pace }

// Status returns the current status.
func (r *Runner) Status() Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.st
}

func (r *Runner) update(f func(*Status)) {
	r.mu.Lock()
	before := r.st
	f(&r.st)
	if r.st.Phase != PhaseCode {
		r.st.PhoneCode = nil
	}
	if r.st.Error == "" {
		r.st.ErrorCode = ""
	}
	after := r.st
	r.mu.Unlock()
	if after.Phase != before.Phase {
		r.opts.Log("telegram: phase=%s", after.Phase) // errors are logged where they happen, by code
		r.opts.OnPhase()
	}
}

// Gateway returns the API gateway once logged in.
func (r *Runner) Gateway() (*Gateway, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gw == nil {
		return nil, ErrNotReady
	}
	return r.gw, nil
}

// Before is Gateway.Before. A chat that the account turns out not to be in is
// removed at once: the next request could find it in the index.
func (r *Runner) Before(ctx context.Context, c store.Chat, before, limit int) (store.Page, error) {
	gw, err := r.Gateway()
	if err != nil {
		return store.Page{}, err
	}
	page, err := gw.Before(ctx, c, before, limit)
	if errors.Is(err, ErrNotInChat) {
		err = errors.Join(err, r.forget(context.WithoutCancel(ctx), c.ID))
	}
	return page, err
}

// Syncer returns the sync engine once logged in.
func (r *Runner) Syncer() (*Syncer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.syncer == nil {
		return nil, ErrNotReady
	}
	return r.syncer, nil
}

// Folders returns the chat folders loaded last (see LoadFolders). Never nil.
func (r *Runner) Folders() []Folder {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Folder{}, r.folders...)
}

// FoldersMaxAge is how long loaded chat folders are reused.
const FoldersMaxAge = time.Minute

// LoadFolders returns the user's Telegram chat folders, asking Telegram
// (one messages.getDialogFilters) at most once per FoldersMaxAge. The members
// are worked out again on every call, so folders loaded before the chat list
// fill in once it arrives. Only the chat list screen asks, so syncing never
// pays for it. A failed request is retried on the next call. Never nil.
//
// A group may have become a supergroup since the last sync round, and then a
// folder names one or the other. So this call doesn't change which basic groups a
// folder with a sync rule has. The next round does, after it looked for upgrades.
func (r *Runner) LoadFolders(ctx context.Context) ([]Folder, error) { return r.loadFolders(ctx, nil) }

// loadFolders is LoadFolders. round is the Syncer that has just read the chat
// list, or nil.
func (r *Runner) loadFolders(ctx context.Context, round *Syncer) ([]Folder, error) {
	r.mu.Lock()
	gw, filters := r.gw, r.filters
	fresh := filters != nil && time.Since(r.foldersAt) < FoldersMaxAge
	cached := append([]Folder{}, r.folders...)
	r.mu.Unlock()
	if gw == nil {
		return cached, ErrNotReady
	}
	if !fresh {
		res, err := gw.FolderFilters(ctx)
		if err != nil {
			r.opts.Log("telegram: chat folders not loaded [%s]", logError(err))
			return cached, err
		}
		filters = res
	}
	r.foldersMu.Lock() // members build on those before
	defer r.foldersMu.Unlock()
	var moved map[int64]int64
	if r.opts.Store != nil {
		var err error
		if moved, err = r.opts.Store.Moved(ctx); err != nil {
			return cached, err
		}
	}
	folders := gw.FolderMembers(filters, moved)
	r.mu.Lock()
	stale := r.gw != gw // the connection (maybe the account) changed meanwhile
	r.mu.Unlock()
	if stale {
		return cached, ErrNotReady
	}
	if r.opts.Store != nil && gw.PeersLoaded() {
		// Recorded for the folder sync rules. Before the chat list is read
		// the members are unknown, and an empty list would drop every chat
		// a folder rule covers.
		rules, err := r.opts.Store.SyncRules(ctx)
		if err != nil {
			return cached, err
		}
		members := map[int][]int64{}
		for _, f := range folders {
			before, err := r.opts.Store.FolderChatIDs(ctx, f.ID)
			if err != nil {
				return cached, err
			}
			switch {
			case round != nil:
				members[f.ID] = round.settle(f.ChatIDs, before)
			case slices.Contains(rules.AutoFolderIDs, f.ID):
				members[f.ID] = keep(f.ChatIDs, before, false, store.IsBasicGroup)
			default: // nothing reads by it
				members[f.ID] = f.ChatIDs
			}
		}
		if err := r.opts.Store.SetFolderMembers(ctx, members); err != nil {
			r.opts.Log("telegram: folder members not saved [%s]", logError(err))
			return append([]Folder{}, folders...), err
		}
	}
	r.mu.Lock()
	if !fresh {
		r.filters, r.foldersAt = filters, time.Now()
	}
	r.folders = folders
	r.mu.Unlock()
	return append([]Folder{}, folders...), nil
}

// SetPaused pauses or resumes syncing. While paused nothing is fetched and
// pushed messages are dropped; resuming starts a catch-up right away.
func (r *Runner) SetPaused(paused bool) {
	r.update(func(s *Status) { s.SyncPaused = paused })
	r.opts.Log("telegram: sync paused=%t", paused)
	if !paused {
		r.RequestSync()
	}
}

func (r *Runner) paused() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.st.SyncPaused
}

// StartLogin asks the runner to show a QR code.
func (r *Runner) StartLogin() {
	select {
	case r.loginReq <- struct{}{}:
	default:
	}
}

// SubmitPassword hands the 2FA password to the waiting login flow and
// returns once Telegram has accepted (nil) or rejected it.
func (r *Runner) SubmitPassword(ctx context.Context, pw string) error {
	r.mu.Lock()
	asked, busy := r.st.Phase == PhasePassword, r.pwBusy
	if asked && !busy {
		r.pwBusy = true
	}
	r.mu.Unlock()
	switch {
	case !asked:
		return errors.New("no password is being requested right now")
	case busy: // refused, not queued: a double click must not spend two tries
		return errLoginBusy
	}
	notTaken := func(err error) error {
		r.mu.Lock()
		r.pwBusy = false
		r.mu.Unlock()
		return err
	}
	req := pwRequest{pw: pw, res: make(chan error, 1)}
	select {
	case r.pwCh <- req:
	case <-ctx.Done():
		return notTaken(ctx.Err())
	case <-time.After(5 * time.Second):
		return notTaken(errors.New("login flow is not waiting for a password"))
	}
	select {
	case err := <-req.res:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(2 * time.Minute):
		return errors.New("Telegram did not answer in time; please try again")
	}
}

// CancelLogin leaves the password or phone code step and goes back to
// PhaseLoggedOut. A code that is no longer needed is cancelled at Telegram.
// If Telegram accepts the password or code at the same moment, that session is
// signed out again and the runner ends with LoginFailed.
func (r *Runner) CancelLogin() error {
	r.mu.Lock() // one step with finishLogin: an accepted cancel is never lost
	defer r.mu.Unlock()
	switch r.st.Phase {
	case PhasePassword, PhaseSendingCode, PhaseCode:
	default:
		return errors.New("there is no sign-in step to cancel")
	}
	select {
	case r.cancelReq <- struct{}{}:
	default:
	}
	return nil
}

// finishLogin moves an accepted sign-in on to PhaseVerifying, where it can't be
// cancelled any more. It returns errLateCancel if CancelLogin came first.
func (r *Runner) finishLogin() (err error) {
	r.update(func(s *Status) {
		select {
		case <-r.cancelReq:
			err = errLateCancel
		default:
		}
		s.Phase, s.QRURL, s.Error = PhaseVerifying, "", ""
	})
	return err
}

// answerPassword hands the outcome of the password check, as the form
// should show it, to the waiting SubmitPassword.
func (r *Runner) answerPassword(err error) {
	r.mu.Lock()
	res := r.pwResult
	r.pwResult = nil
	if res != nil {
		r.pwBusy = false
	}
	r.mu.Unlock()
	if res != nil {
		res <- passwordAnswer(err)
	}
}

// RequestSync triggers an immediate catch-up; while offline it reconnects
// now instead of waiting out the back-off.
func (r *Runner) RequestSync() {
	reqs := []chan struct{}{r.syncReq}
	if r.Status().Phase == PhaseOffline {
		reqs = append(reqs, r.retryReq)
	}
	for _, ch := range reqs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// Resync reads every allowlisted chat again from the start (after the
// history window changed). The cursors are reset inside the sync loop, so a
// round already running can't write an old cursor back afterwards.
func (r *Runner) Resync() {
	r.resync.Store(true)
	r.RequestSync()
}

// Reconnect connects again at once, for a changed proxy. A sign-in that waits
// for a code or a password would have to start over, so it is finished first.
func (r *Runner) Reconnect() {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch r.st.Phase {
	case PhaseSendingCode, PhaseCode, PhaseVerifying, PhasePassword:
		r.late = true
		return
	}
	r.late, r.redial = false, true
	if r.drop != nil {
		r.drop()
		return
	}
	select { // waiting for the next try
	case r.retryReq <- struct{}{}:
	default:
	}
}

// lateReconnect is the Reconnect that a sign-in held up.
func (r *Runner) lateReconnect() {
	r.mu.Lock()
	late := r.late
	r.mu.Unlock()
	if late {
		r.Reconnect()
	}
}

// connected drops the error of the attempts before, which is about the
// connection. One about the sign-in stays: the user has to see it.
func (r *Runner) connected() {
	r.update(func(s *Status) {
		if r.lost {
			s.Error, s.ErrorCode, r.lost = "", "", false
		}
	})
}

// waitRetry sleeps d before the next reconnect, or less if Retry is pressed.
func (r *Runner) waitRetry(ctx context.Context, d time.Duration) (pressed bool, err error) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-t.C:
		return false, nil
	case <-r.retryReq:
		return true, nil
	}
}

// gotd can reconnect internally without returning from Client.Run. Keep
// its normal exponential retry policy and stagger those retries as well.
type staggered struct {
	backoff.BackOff
	jitter func() time.Duration
}

func (b staggered) NextBackOff() time.Duration {
	d := b.BackOff.NextBackOff()
	if d == backoff.Stop {
		return d
	}
	return d + b.jitter()
}

// Failed attempts in a row before gotd's own reconnecting is stopped and Run
// tells the user what is wrong.
const (
	firstTries = 2 // the client has not reached Telegram yet
	laterTries = 6 // about 10 seconds, if every attempt fails at once
)

// limited stops the retries when giveUp says so. gotd resets it with every
// connection that works.
type limited struct {
	backoff.BackOff
	fails  int
	giveUp func(fails int) bool
}

func (b *limited) NextBackOff() time.Duration {
	if b.fails++; b.giveUp(b.fails) {
		return backoff.Stop
	}
	return b.BackOff.NextBackOff()
}

func (b *limited) Reset() {
	b.fails = 0
	b.BackOff.Reset()
}

// giveUp ends gotd's retries, which go on for ever and tell nobody. A sign-in
// that waits for the user keeps them: a new client would lose it.
func (r *Runner) giveUp(reached bool, fails int) bool {
	if !reached {
		return fails >= firstTries
	}
	switch r.Status().Phase {
	case PhaseSendingCode, PhaseCode, PhasePassword:
		return false
	}
	return fails >= laterTries
}

func reconnectBackoff(jitter func() time.Duration) backoff.BackOff {
	b := backoff.NewExponentialBackOff()
	b.MaxElapsedTime = 0
	b.MaxInterval = 5 * time.Second
	b.InitialInterval = 100 * time.Millisecond
	b.Reset()
	return staggered{b, jitter}
}

// reconnectJitter spreads the reconnects of several accounts out. gotd also
// reconnects to move a sign-in to the account's own data centre right after the
// scan or before it sends a code, and there someone is waiting: no extra delay.
func (r *Runner) reconnectJitter() time.Duration {
	switch r.Status().Phase {
	case PhaseQR, PhaseSendingCode, PhaseCode, PhaseVerifying, PhasePassword:
		return 0
	}
	return r.opts.Jitter()
}

// Run connects and keeps reconnecting until ctx is cancelled.
func (r *Runner) Run(ctx context.Context) error {
	dispatcher := tg.NewUpdateDispatcher()
	loggedIn := qrlogin.OnLoginToken(dispatcher)
	dispatcher.OnNewMessage(func(ctx context.Context, e tg.Entities, u *tg.UpdateNewMessage) error {
		return r.handleMessage(ctx, e, u.Message)
	})
	dispatcher.OnNewChannelMessage(func(ctx context.Context, e tg.Entities, u *tg.UpdateNewChannelMessage) error {
		return r.handleMessage(ctx, e, u.Message)
	})

	dispatcher.OnChannel(func(ctx context.Context, e tg.Entities, u *tg.UpdateChannel) error {
		return r.channelChanged(ctx, e, u.ChannelID)
	})

	// A gotd Client runs once (a second Run returns ErrAlreadyStarted), so
	// every reconnect gets a new one over the same session storage.
	newClient := func(reached *atomic.Bool) *telegram.Client {
		return telegram.NewClient(r.opts.APIID, r.opts.APIHash, telegram.Options{
			ReconnectionBackoff: func() backoff.BackOff {
				return &limited{BackOff: reconnectBackoff(r.reconnectJitter), giveUp: func(fails int) bool { return r.giveUp(reached.Load(), fails) }}
			},
			SessionStorage: r.opts.Session,
			UpdateHandler:  dispatcher,
			Middlewares:    r.opts.Pace.Middlewares(),
			Resolver:       dcs.Plain(dcs.PlainOptions{Dial: r.opts.Dial}),
			Device: telegram.DeviceConfig{
				DeviceModel:   "GramCrew Local",
				SystemVersion: runtime.GOOS,
				AppVersion:    r.opts.AppVersion,
			},
		})
	}

	backoff := 2 * time.Second
	unreached := "" // the reason Telegram was out of reach the last time
	for {
		if unreached == "" {
			r.update(func(s *Status) { s.Phase = PhaseConnecting })
		} // else the screen keeps saying what is wrong until that changes
		var reached atomic.Bool
		client := newClient(&reached)
		attempt, drop := context.WithCancel(ctx)
		r.mu.Lock()
		r.drop, r.redial, r.late = drop, false, false
		r.mu.Unlock()
		err := client.Run(attempt, func(ctx context.Context) error {
			reached.Store(true)
			r.connected()
			unreached = ""
			backoff = 2 * time.Second
			r.mu.Lock()
			r.fileDC = client.FileDC // profile photos live on their own DCs
			r.mu.Unlock()
			return r.Session(ctx, client.API(), client.MigrateTo, loggedIn)
		})
		drop()
		r.mu.Lock()
		r.gw, r.syncer, r.fileDC, r.drop = nil, nil, nil, nil
		redial := r.redial
		r.mu.Unlock()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if r.opts.RevokeOnly || errors.Is(err, ErrBindFailed) || r.Status().LoginFailed {
			return err
		}
		if r.opts.AccountID != 0 && (errors.Is(err, errReauthenticate) || signedOut(err)) {
			r.opts.OnError(ErrorClass(err))
			return r.reauthenticate()
		}
		if redial {
			r.opts.Log("telegram: connecting again")
			unreached, backoff = "", 2*time.Second
			r.connected() // what was wrong with the old proxy
			r.update(func(s *Status) { s.Phase, s.QRURL = PhaseConnecting, "" })
			continue
		}
		class := ErrorClass(err)
		wait := backoff
		if d, ok := tgerr.AsFloodWait(err); ok { // Telegram said when
			wait = max(wait, d+floodMargin)
		}
		if !reached.Load() && isNetwork(err) {
			wait = min(wait, unreachedWait)
		}
		if reached.Load() || class != unreached {
			r.opts.OnError(class)
			r.opts.Log("telegram: connection ended [%s], retrying in %s", logError(err), wait)
		}
		if !reached.Load() {
			unreached = class
		}
		r.update(func(s *Status) {
			s.Phase, s.QRURL, s.Error, s.ErrorCode = PhaseOffline, "", friendlyError(err), class
			r.lost = !reached.Load() || isNetwork(err)
		})
		pressed, err := r.waitRetry(ctx, wait+r.opts.Jitter())
		if err != nil {
			return err
		}
		if pressed {
			unreached = "" // show that something happens
			r.mu.Lock()
			changed := r.redial
			r.mu.Unlock()
			if changed {
				r.connected()
				backoff = 2 * time.Second
				continue
			}
		}
		backoff = min(backoff*2, time.Minute)
	}
}

// unreachedWait is the longest wait between two tries while the network or the
// proxy is down, so GramCrew is back soon after it.
const unreachedWait = 15 * time.Second

// handleMessage stores a pushed message. A chat seen for the first time (a
// new DM or group) is added first so the sync rules decide about it; the
// store drops messages of chats they do not allow.
func (r *Runner) handleMessage(ctx context.Context, e tg.Entities, mc tg.MessageClass) error {
	r.mu.Lock()
	ready := r.gw != nil || (r.opts.Bind == nil && r.opts.AccountID == 0)
	r.mu.Unlock()
	if !ready {
		return nil
	}
	// Also while paused: a rule must not open the new id of a group the user
	// excluded, and the messages of the new group may come first afterwards.
	if moved := MovedByUpdate(e, mc); len(moved) > 0 {
		if err := r.opts.Store.MoveGroups(ctx, moved); err != nil {
			return err
		}
		r.RequestSync()
	}
	if m, ok := mc.(interface{ GetPeerID() tg.PeerClass }); ok && goneByUpdate(e, m.GetPeerID()) {
		return r.forget(ctx, peerID(m.GetPeerID()))
	}
	if r.paused() {
		return nil // nothing new is indexed (Resume catches up)
	}
	m, ok := MessageFromUpdate(e, mc)
	if !ok {
		return nil
	}
	if c, ok := ChatFromUpdate(e, mc); ok {
		added, err := r.opts.Store.EnsureChat(ctx, c)
		if err != nil {
			return err
		}
		if added {
			// Read the chat list again soon: it brings the chat's photo,
			// folders and a full access hash.
			r.RequestSync()
		}
	}
	_, err := r.opts.Store.InsertMessages(ctx, []store.Message{m})
	return err
}

// channelChanged removes a channel or supergroup that the account left, and has
// it looked up at once if the update doesn't say. Telegram also sends one for a
// new title.
func (r *Runner) channelChanged(ctx context.Context, e tg.Entities, id int64) error {
	s, err := r.Syncer()
	if err != nil {
		return nil // no account yet: the first round reads the chat list
	}
	if c := e.Channels[id]; c != nil && !c.Min {
		if left(c) {
			return r.forget(ctx, MarkChannel(id))
		}
		return nil
	}
	s.Recheck(MarkChannel(id))
	r.RequestSync()
	return nil
}

// forget removes a chat that the account is not in, also while sync is paused.
func (r *Runner) forget(ctx context.Context, id int64) error {
	if s, err := r.Syncer(); err == nil {
		return s.Forget(ctx, id)
	}
	return r.opts.Store.RemoveChats(ctx, []int64{id})
}

// signedOut reports whether Telegram ended this session (for example from
// another device): only a new sign-in helps.
func signedOut(err error) bool {
	return tgerr.Is(err, "AUTH_KEY_UNREGISTERED", "AUTH_KEY_INVALID", "SESSION_REVOKED", "SESSION_EXPIRED")
}

func (r *Runner) reauthenticate() error {
	r.update(func(st *Status) {
		*st = Status{Phase: PhaseLoggedOut, Error: errReauthenticate.Error(), ErrorCode: ClassSessionRevoked}
	})
	return errReauthenticate
}

// statusTimeout bounds the first question of a connection. The library asks it
// again after every reconnect, also if each connection breaks before the answer.
var statusTimeout = time.Minute

func whoAmI(ctx context.Context, a *auth.Client) (*auth.Status, error) {
	ctx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	// A FLOOD_WAIT that lasts longer comes back at once, so Run waits it out.
	return a.Status(WithFastFailFloodWait(ctx, statusTimeout))
}

// Session runs one connection's worth of work over api: sign in if needed
// (QR code or phone code, then the 2FA password), then keep the index in sync until ctx
// ends. Run calls it inside client.Run; tests call it with a fake Telegram
// behind the real guard.
func (r *Runner) Session(ctx context.Context, api *tg.Client, migrate func(ctx context.Context, dcID int) error, loggedIn qrlogin.LoggedIn) error {
	a := auth.NewClient(api, crypto.DefaultRand(), r.opts.APIID, r.opts.APIHash)
	st, err := whoAmI(ctx, a)
	if err != nil {
		return err
	}
	fresh := !st.Authorized
	if fresh && r.opts.AccountID != 0 {
		return r.reauthenticate()
	}
	if !st.Authorized {
		if err := r.login(ctx, api, a, migrate, loggedIn); err != nil {
			return err
		}
		r.opts.Log("telegram: signed in")
		if st, err = whoAmI(ctx, a); err != nil {
			return err
		}
		if !st.Authorized {
			return errors.New("telegram: signed in, but Telegram does not know this session yet")
		}
	}
	if st.User == nil || st.User.ID <= 0 {
		return errors.New("Telegram account identity unavailable")
	}
	if r.opts.AccountID != 0 && r.opts.AccountID != st.User.ID {
		return r.reauthenticate()
	}
	if r.opts.RevokeOnly {
		if r.opts.AccountID <= 0 {
			return errors.New("missing account for logout")
		}
		return NewGateway(api).LogOut(ctx)
	}
	if r.opts.Bind != nil {
		// Telegram refuses the QR code for an account that is signed in here
		// already. A phone code has no such check, and binding it would leave
		// the live session behind as a second device, so refuse it here (also
		// after a reconnect, when nobody knows how it was signed in).
		if r.opts.ExceptIDs != nil && slices.Contains(r.opts.ExceptIDs(), st.User.ID) {
			r.dropLogin(ctx, api, errConnected.Message, errConnected.Code)
			return errConnected
		}
		stg, err := r.opts.Bind(st.User.ID, accountName(st.User), st.User.Username, maskPhone(st.User.Phone))
		if err != nil {
			// Only this temporary authorization is revoked. Never retry Bind on
			// the same authorization after a failed registry or storage commit.
			r.dropLogin(ctx, api, ErrBindFailed.Error(), ClassBindFailed)
			return errors.Join(ErrBindFailed, err)
		}
		r.mu.Lock()
		r.opts.Store, r.opts.AccountID, r.opts.Bind = stg, st.User.ID, nil
		r.mu.Unlock()
	} else if r.opts.AccountID == 0 {
		if err := r.claimAccount(ctx, st.User.ID, fresh); err != nil {
			return err
		}
	}
	lastSync, err := r.savedLastSync(ctx) // after claimAccount: never another account's
	if err != nil {
		return err
	}
	gw := NewGateway(api)
	gw.SetSelf(st.User)
	syncer := NewSyncer(gw, r.opts.Store)
	syncer.Lookback = r.opts.Lookback
	syncer.Progress = func(done, total int) {
		r.update(func(s *Status) { s.SyncDone, s.SyncTotal = done, total })
	}
	r.mu.Lock()
	if r.last != nil { // after a reconnect, the long chat list isn't read again
		if old, ok := r.last.API.(*Gateway); ok && old.SelfID() == gw.SelfID() {
			gw.inherit(old)
			r.last.mu.Lock()
			syncer.longDue = r.last.longDue
			r.last.mu.Unlock()
		}
	}
	gw.fileDC = r.fileDC
	r.gw, r.syncer, r.last = gw, syncer, syncer
	r.st = Status{Phase: PhaseReady, Account: accountName(st.User), Username: st.User.Username, LastSync: lastSync, SyncPaused: r.st.SyncPaused}
	r.mu.Unlock()
	r.refuse(r.phoneReq, errLoginBusy) // queued while connecting
	r.opts.Log("telegram: phase=%s", PhaseReady)
	r.opts.OnPhase()
	r.lateReconnect()
	err = r.syncLoop(ctx, syncer)
	if r.opts.AccountID != 0 && signedOut(err) {
		return r.reauthenticate()
	}
	return err
}

// dropLogin signs a finished sign-in out again and ends this runner.
func (r *Runner) dropLogin(ctx context.Context, api *tg.Client, msg, code string) {
	revoke, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if NewGateway(api).LogOut(revoke) != nil {
		msg += " Check Telegram → Devices for an unconfirmed sign-out."
	}
	r.update(func(st *Status) {
		*st = Status{Phase: PhaseLoggedOut, Error: msg, ErrorCode: code, LoginFailed: true}
	})
	r.refuse(r.phoneReq, errLoginBusy)
}

// claimAccount makes the index userID's. If it may hold another account's
// data (store.NeedsWipe), that is deleted first, folder definitions cached
// for the old account included, so rules like "All DMs" never carry over.
func (r *Runner) claimAccount(ctx context.Context, userID int64, fresh bool) error {
	wipe, err := r.opts.Store.NeedsWipe(ctx, userID, fresh)
	if err != nil {
		return err
	}
	if wipe {
		r.mu.Lock()
		r.filters, r.folders, r.foldersAt = nil, nil, time.Time{}
		r.mu.Unlock()
		if err := r.opts.ResetAccount(ctx); err != nil {
			return err
		}
		r.opts.Log("telegram: signed in with an account this index does not belong to; its local data was removed")
	}
	return r.opts.Store.SetAccount(ctx, userID)
}

// verifying shows that the code was scanned; the sign-in is not done yet. It
// is false if a phone number took over before.
func (r *Runner) verifying() (ok bool) {
	r.update(func(s *Status) {
		if s.Phase == PhaseQR || s.Phase == PhaseLoggedOut {
			s.Phase, s.QRURL, s.Error = PhaseVerifying, "", ""
		}
		ok = s.Phase == PhaseVerifying
	})
	return ok
}

// watchScan passes the "code was scanned" signal on to the sign-in and shows
// it right away: finishing takes a few round trips, and a whole new connection
// when the account lives in another data centre. A phone number submitted
// before that ends the QR code through cancelQR. stop returns that request, or
// nil, once the watcher can no longer change the phase.
func (r *Runner) watchScan(loggedIn qrlogin.LoggedIn, cancelQR context.CancelFunc) (scanned qrlogin.LoggedIn, stop func() *phoneRequest) {
	out := make(chan struct{}, 1)
	quit, done := make(chan struct{}), make(chan struct{})
	var phone *phoneRequest
	go func() {
		defer close(done)
		for {
			select {
			case <-loggedIn:
				r.verifying()
				out <- struct{}{}
				loggedIn = nil
			case req := <-r.phoneReq:
				if r.claimPhone() {
					phone = &req
					cancelQR()
					return
				}
				r.answerPhone(&req, phoneStep{err: errLoginBusy}, func(*Status) {})
			case <-quit:
				return
			}
		}
	}()
	return out, func() *phoneRequest { close(quit); <-done; return phone }
}

// login signs in with a QR code or a phone number, whichever the user starts,
// until one succeeds.
func (r *Runner) login(ctx context.Context, api *tg.Client, a *auth.Client, migrate func(ctx context.Context, dcID int) error, loggedIn qrlogin.LoggedIn) (err error) {
	for {
		r.update(func(s *Status) { s.Phase, s.QRURL = PhaseLoggedOut, "" })
		if r.lateReconnect(); ctx.Err() != nil {
			return ctx.Err() // a QR code that is already asked for waits for the new connection
		}
		var phone *phoneRequest
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.loginReq:
		case req := <-r.phoneReq:
			phone = &req
		}
		select { // drop a cancel left over from an earlier attempt
		case <-r.cancelReq:
		default:
		}
		expired := false
		if phone != nil {
			r.claimPhone()
		} else {
			phone, expired, err = r.qrLogin(ctx, api, a, migrate, loggedIn)
		}
		if phone != nil {
			select { // the number is the latest choice: no QR code after it
			case <-r.loginReq:
			default:
			}
			err = r.phoneLogin(ctx, api, a, phone)
			if err != nil && !errors.Is(err, errLateCancel) {
				if ctx.Err() != nil {
					err = ctx.Err()
				}
				le := asLoginError(err)
				r.answerPhone(phone, phoneStep{err: le}, func(s *Status) {
					s.Phase, s.Error, s.ErrorCode = PhaseLoggedOut, le.Message, le.Code
					if le.Code == ClassLoginCancelled {
						s.Error = ""
					}
				})
				r.refuse(r.codeReq, le)
			}
		}
		switch {
		case err == nil:
			r.verifying() // a QR sign-in can finish without a scan signal
			r.refuse(r.phoneReq, errLoginBusy)
			return nil
		case errors.Is(err, errLateCancel):
			r.opts.Log("telegram: sign-in cancelled after it was accepted, signing out")
			r.dropLogin(ctx, api, errLateCancel.Message, errLateCancel.Code)
			if phone != nil {
				r.answerPhone(phone, phoneStep{err: errLateCancel}, func(*Status) {})
			}
			return err
		case ctx.Err() != nil:
			r.mu.Lock()
			if r.redial && phone == nil {
				r.StartLogin() // the QR code comes back over the new connection
			}
			r.mu.Unlock()
			return ctx.Err()
		case errors.Is(err, errConnectionLost):
			return err // Run reconnects with a new client
		case errors.Is(err, ErrLoginCancelled):
			r.opts.Log("telegram: sign-in step cancelled")
			r.update(func(s *Status) { s.Error = "" })
			continue
		}
		msg, code, detail := friendlyError(err), ErrorClass(err), logError(err)
		switch {
		case phone != nil:
			msg, detail = asLoginError(err).Message, logPhoneError(err)
		case expired:
			msg, code = "The QR code expired. Please try again.", ClassQRExpired
		}
		r.opts.Log("telegram: sign-in failed [%s]", detail)
		r.opts.OnError(code)
		r.update(func(s *Status) { s.Error, s.ErrorCode = msg, code })
	}
}

// qrLogin shows a QR code until it is scanned (then asks for the 2FA password
// if there is one), expires, or a phone number takes over.
func (r *Runner) qrLogin(ctx context.Context, api *tg.Client, a *auth.Client, migrate func(ctx context.Context, dcID int) error, loggedIn qrlogin.LoggedIn) (phone *phoneRequest, expired bool, err error) {
	// No Password option: SESSION_PASSWORD_NEEDED comes back here and the
	// password step below owns every attempt (no time limit while typing).
	opts := qrlogin.Options{}
	if migrate != nil {
		opts.Migrate = func(ctx context.Context, dcID int) error {
			// A token refresh can see the scan before the signal does.
			if !r.verifying() {
				return context.Canceled // don't move the phone sign-in's connection
			}
			return migrate(ctx, dcID)
		}
	}
	qr := qrlogin.NewQR(api, r.opts.APIID, r.opts.APIHash, opts)
	var except []int64
	if r.opts.ExceptIDs != nil {
		except = r.opts.ExceptIDs()
	}
	qrCtx, cancel := context.WithTimeout(ctx, r.qrTimeout)
	defer cancel()
	select { // drop a signal left over from an earlier code
	case <-loggedIn:
	default:
	}
	scanned, stopWatch := r.watchScan(loggedIn, cancel)
	_, err = qr.Auth(qrCtx, scanned, func(ctx context.Context, token qrlogin.Token) error {
		r.update(func(s *Status) {
			if s.Phase == PhaseLoggedOut || s.Phase == PhaseQR { // else scanned, or a phone number took over
				s.Phase, s.QRURL, s.QRExpires, s.Error = PhaseQR, token.URL(), token.Expires(), ""
			}
		})
		return nil
	}, except...)
	expired = errors.Is(qrCtx.Err(), context.DeadlineExceeded)
	phone = stopWatch()
	password := tgerr.Is(err, "SESSION_PASSWORD_NEEDED")
	if phone != nil {
		if err != nil && !password {
			return phone, false, nil
		}
		// The scan went through at the last moment: finish that sign-in.
		r.answerPhone(phone, phoneStep{err: errLoginBusy}, func(s *Status) { s.Phase = PhaseVerifying })
	}
	if password {
		r.opts.Log("telegram: QR code accepted, 2FA password required")
		r.verifying() // from here on no number is taken; answer one that just came in
		r.refuse(r.phoneReq, errLoginBusy)
		return nil, false, r.passwordStep(ctx, a)
	}
	return nil, expired, err
}

// passwordStep asks for the 2FA password until Telegram accepts it. A wrong
// password, a flood wait or a passing error keeps the form open with a
// message for another try; only Back, shutdown or a sign-in that Telegram
// dropped ends it.
func (r *Runner) passwordStep(ctx context.Context, a *auth.Client) error {
	for {
		pw, err := r.waitPassword(ctx)
		if err != nil {
			return err
		}
		pctx, cancel := context.WithTimeout(ctx, loginCallTimeout)
		_, err = a.Password(pctx, pw)
		cancel()
		if err != nil {
			if err = r.settle(ctx, a, "2FA", err); errors.Is(err, errConnectionLost) {
				r.answerPassword(err)
				return err
			}
		}
		if err == nil {
			// Leave the password form before SubmitPassword returns: no stale
			// "didn't work" while the session finishes signing in.
			err = r.finishLogin()
			r.answerPassword(err)
			return err
		}
		r.opts.Log("telegram: 2FA password check failed [%s]", logError(err))
		r.opts.OnError(ErrorClass(err))
		gone := ctx.Err() != nil || loginGone(err)
		if !gone { // the form shows the message as soon as SubmitPassword returns
			r.update(func(s *Status) { s.Error, s.ErrorCode = passwordAnswer(err).Error(), ErrorClass(err) })
		}
		r.answerPassword(err)
		if gone {
			return err
		}
	}
}

// settle finds out what a failed check of a password or code means. Telegram
// may have accepted it all the same: the answer can be lost on the way back,
// and gotd sends the check again when the connection drops before it was
// acknowledged. The second copy is then rejected like a wrong one, so only the
// session itself tells whether it is signed in (nil).
func (r *Runner) settle(ctx context.Context, a *auth.Client, what string, err error) error {
	if _, flood := tgerr.AsFloodWait(err); flood || ctx.Err() != nil {
		return err
	}
	sctx, cancel := context.WithTimeout(ctx, loginStatusTimeout)
	defer cancel()
	st, serr := a.Status(sctx)
	switch {
	case serr != nil && isNetwork(err):
		// No answer to either: leave so Run reconnects.
		r.opts.Log("telegram: %s answer lost [%s], status unknown [%s]", what, logPhoneError(err), logPhoneError(serr))
		return fmt.Errorf("%w: %w", errConnectionLost, err)
	case serr != nil:
		// Rejected, but maybe signed in: don't call it wrong. The form stays
		// open and the next try asks again.
		r.opts.Log("telegram: %s check failed [%s], status unknown [%s]", what, logPhoneError(err), logPhoneError(serr))
		return serr
	case st.Authorized:
		r.opts.Log("telegram: %s check failed [%s], but the session is signed in", what, logPhoneError(err))
		return nil
	}
	return err
}

func (r *Runner) waitPassword(ctx context.Context) (string, error) {
	r.update(func(s *Status) { s.Phase, s.QRURL = PhasePassword, "" })
	select {
	case req := <-r.pwCh:
		r.mu.Lock()
		r.pwResult = req.res
		r.st.Error, r.st.ErrorCode = "", "" // the last try's message says nothing about this one
		r.mu.Unlock()
		return req.pw, nil
	case <-r.cancelReq:
		return "", ErrLoginCancelled
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (r *Runner) folderRulesOn(ctx context.Context) (bool, error) {
	rules, err := r.opts.Store.SyncRules(ctx)
	return len(rules.AutoFolderIDs) > 0, err
}

// syncLoop runs sync rounds until ctx ends or Telegram ends the session (gotd
// keeps the connection open then); any other failed round is tried again.
func (r *Runner) syncLoop(ctx context.Context, syncer *Syncer) error {
	syncer.Stop = r.paused
	wake := &WakeDetector{Gap: 90 * time.Second}
	wake.Tick(time.Now())
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	lastTry := time.Now()
	if err := r.syncRound(ctx, syncer, false); signedOut(err) {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.syncReq:
			lastTry = time.Now()
			if err := r.syncRound(ctx, syncer, false); signedOut(err) {
				return err
			}
		case <-tick.C:
			now := time.Now()
			if woke := wake.Tick(now); woke || now.Sub(lastTry) >= r.opts.SyncEvery {
				if woke {
					if err := RealSleep(ctx, r.opts.Jitter()); err != nil {
						return err
					}
				}
				lastTry = now
				if err := r.syncRound(ctx, syncer, woke); signedOut(err) {
					return err
				}
			}
		}
	}
}

// syncRound runs one sync round unless sync is paused. Only a round that
// finished moves LastSync; a failed one shows its error instead.
//
// Every round reads the chat list first: it says which chats have news, so
// SyncSelected asks for the history of those only.
func (r *Runner) syncRound(ctx context.Context, syncer *Syncer, woke bool) error {
	if r.paused() {
		return nil
	}
	r.update(func(s *Status) { s.Syncing, s.CatchingUp, s.SyncDone, s.SyncTotal = true, woke, 0, 0 })
	var err error
	if r.resync.Swap(false) {
		if err = r.opts.Store.ResetCursors(ctx); err != nil {
			r.resync.Store(true) // try again next round
		}
	}
	resets := 0
	if err == nil {
		resets, err = r.opts.Store.Resets(ctx)
	}
	if err == nil { // gone if the index was cleared: this is a first sync again
		var last time.Time
		if last, err = r.savedLastSync(ctx); err == nil {
			r.update(func(s *Status) { s.LastSync = last })
		}
	}
	// With a folder rule on, every round works out the folders again too
	// (their definitions at most once a minute): folders can depend on a chat
	// being muted, read or archived, and a chat that leaves one must stop
	// syncing soon. A failure fails the round (the last members stay).
	folders := false
	if err == nil {
		folders, err = r.folderRulesOn(ctx)
	}
	if err == nil {
		_, err = syncer.RefreshDialogs(ctx)
	}
	if err == nil && folders {
		_, err = r.loadFolders(ctx, syncer)
	}
	if err == nil {
		_, err = syncer.CatchUp(ctx)
	}
	now := time.Now().UTC().Truncate(time.Second) // exactly what is read back
	if err == nil {
		err = r.opts.Store.SaveSynced(ctx, resets, metaLastSync, now.Format(time.RFC3339))
	}
	if errors.Is(err, store.ErrIndexReset) { // cleared mid-round: start over
		r.RequestSync()
		err = ErrStopped
	}
	if errors.Is(err, ErrStopped) { // cut short: not synced, not failed
		r.update(func(s *Status) { s.Syncing, s.CatchingUp = false, false })
		return nil
	}
	if err != nil && ctx.Err() == nil {
		r.opts.Log("telegram: sync failed [%s]", logError(err))
		r.opts.OnError(ErrorClass(err))
	}
	r.update(func(s *Status) {
		s.Syncing, s.CatchingUp = false, false
		switch {
		case err == nil:
			s.LastSync, s.Error = now, ""
		case ctx.Err() == nil:
			s.Error, s.ErrorCode = friendlyError(err), ErrorClass(err)
		}
	})
	return err
}

// metaLastSync keeps the time of the last finished round (RFC 3339) in the
// account's index, so a restart does not look like a first sync.
const metaLastSync = "sync.last_sync"

// savedLastSync returns the saved time (zero if this index never synced). A
// damaged value reads as never synced: the next round replaces it.
func (r *Runner) savedLastSync(ctx context.Context) (time.Time, error) {
	raw, err := r.opts.Store.Meta(ctx, metaLastSync)
	if err != nil || raw == "" {
		return time.Time{}, err
	}
	at, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		r.opts.Log("telegram: saved last sync time is damaged, ignored")
		return time.Time{}, nil
	}
	return at, nil
}
