package mtproto

import (
	"context"
	"errors"
	"math/rand/v2"
	"runtime"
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
	"golang.org/x/net/proxy"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// Phase is the login/connection phase shown in the UI.
type Phase string

// Phases.
const (
	PhaseConnecting Phase = "connecting"
	PhaseLoggedOut  Phase = "logged_out" // connected, waiting for the user to start QR login
	PhaseQR         Phase = "qr"
	PhaseVerifying  Phase = "verifying" // code scanned (or password accepted), Telegram is finishing the sign-in
	PhasePassword   Phase = "password"
	PhaseReady      Phase = "ready"
	PhaseOffline    Phase = "offline"
)

// Status is a snapshot of the runner.
type Status struct {
	LoginFailed bool      `json:"login_failed,omitempty"`
	Phase       Phase     `json:"phase"`
	QRURL       string    `json:"qr_url,omitempty"`
	QRExpires   time.Time `json:"qr_expires,omitempty"`
	Error       string    `json:"error,omitempty"`
	Account     string    `json:"account,omitempty"`
	Username    string    `json:"username,omitempty"`
	LastSync    time.Time `json:"last_sync,omitempty"`
	Syncing     bool      `json:"syncing"`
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
	// ResetAccount deletes everything local of the previous account when a
	// different one signs in (store.NeedsWipe). Defaults to Store.WipeAll;
	// the app also stops running AI calls and drops cached photos.
	ResetAccount func(ctx context.Context) error
	// OnPhase fires after every phase change (read it with Status), so the
	// screen follows a sign-in at once instead of on its next poll. It must
	// not block. Optional.
	OnPhase func()
	// OnError receives the class (ErrorClass, or ClassQRExpired) of
	// every connection, sign-in and sync error. Optional.
	OnError func(class string)
}

// Runner owns the Telegram connection: login, live updates and sync loop.
type Runner struct {
	opts RunnerOptions

	mu        sync.Mutex
	st        Status
	gw        *Gateway
	syncer    *Syncer
	folders   []Folder
	filters   *tg.MessagesDialogFilters // raw, so members follow the chat list
	foldersAt time.Time
	fileDC    func(ctx context.Context, dc int) (tg.Invoker, error)

	qrTimeout time.Duration
	loginReq  chan struct{}
	pwCh      chan pwRequest
	cancelReq chan struct{}
	pwResult  chan error // reply channel of the password being checked
	syncReq   chan struct{}
	retryReq  chan struct{}
	// resync asks the sync loop to forget the cursors before its next round.
	resync atomic.Bool
}

type pwRequest struct {
	pw  string
	res chan error
}

var ErrBindFailed = errors.New("could not save this account; please scan again")
var errReauthenticate = errors.New("Telegram signed this device out; please scan again")

// ErrLoginCancelled ends the password step and returns to the QR code.
var ErrLoginCancelled = errors.New("login cancelled")

// ErrNotReady is returned for actions that need a logged-in session.
var ErrNotReady = errors.New("telegram is not connected yet")

// qrLoginTimeout is how long an unscanned QR code keeps refreshing (a new
// token about every 30 seconds). Then the user has to ask for a new one.
const qrLoginTimeout = 3 * time.Minute

// passwordStatusTimeout bounds the "is it signed in?" question after a failed
// password check, while the form is waiting.
const passwordStatusTimeout = 15 * time.Second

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
	if o.OnPhase == nil {
		o.OnPhase = func() {}
	}
	if o.OnError == nil {
		o.OnError = func(string) {}
	}
	return &Runner{
		opts:      o,
		st:        Status{Phase: PhaseConnecting, SyncPaused: o.Paused},
		qrTimeout: qrLoginTimeout,
		loginReq:  make(chan struct{}, 1),
		pwCh:      make(chan pwRequest),
		cancelReq: make(chan struct{}, 1),
		syncReq:   make(chan struct{}, 1),
		retryReq:  make(chan struct{}, 1),
	}
}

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
func (r *Runner) LoadFolders(ctx context.Context) ([]Folder, error) {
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
	folders := gw.FolderMembers(filters)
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
		members := map[int][]int64{}
		for _, f := range folders {
			members[f.ID] = f.ChatIDs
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
	if r.Status().Phase != PhasePassword {
		return errors.New("no password is being requested right now")
	}
	req := pwRequest{pw: pw, res: make(chan error, 1)}
	select {
	case r.pwCh <- req:
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(5 * time.Second):
		return errors.New("login flow is not waiting for a password")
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

// CancelLogin leaves the password step and goes back to the QR code.
func (r *Runner) CancelLogin() error {
	if r.Status().Phase != PhasePassword {
		return errors.New("there is no password step to cancel")
	}
	select {
	case r.cancelReq <- struct{}{}:
	default:
	}
	return nil
}

// answerPassword hands the outcome of the password check, as the form
// should show it, to the waiting SubmitPassword.
func (r *Runner) answerPassword(err error) {
	r.mu.Lock()
	res := r.pwResult
	r.pwResult = nil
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

// waitRetry sleeps d before the next reconnect, or less if Retry is pressed.
func (r *Runner) waitRetry(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
	case <-r.retryReq:
	}
	return nil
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
// scan, and there someone is waiting: no extra delay.
func (r *Runner) reconnectJitter() time.Duration {
	switch r.Status().Phase {
	case PhaseQR, PhaseVerifying, PhasePassword:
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

	// A gotd Client runs once (a second Run returns ErrAlreadyStarted), so
	// every reconnect gets a new one over the same session storage.
	newClient := func() *telegram.Client {
		return telegram.NewClient(r.opts.APIID, r.opts.APIHash, telegram.Options{
			ReconnectionBackoff: func() backoff.BackOff { return reconnectBackoff(r.reconnectJitter) },
			SessionStorage:      r.opts.Session,
			UpdateHandler:       dispatcher,
			Middlewares:         Middlewares(),
			// Honours ALL_PROXY (socks5://host:port) and NO_PROXY, like gotd's
			// OptionsFromEnvironment; without them it dials directly.
			Resolver: dcs.Plain(dcs.PlainOptions{Dial: proxy.Dial}),
			Device: telegram.DeviceConfig{
				DeviceModel:   "GramCrew Local",
				SystemVersion: runtime.GOOS,
				AppVersion:    r.opts.AppVersion,
			},
		})
	}

	backoff := 2 * time.Second
	for {
		r.update(func(s *Status) { s.Phase = PhaseConnecting })
		client := newClient()
		err := client.Run(ctx, func(ctx context.Context) error {
			backoff = 2 * time.Second
			r.mu.Lock()
			r.fileDC = client.FileDC // profile photos live on their own DCs
			r.mu.Unlock()
			return r.Session(ctx, client.API(), client.MigrateTo, loggedIn)
		})
		r.mu.Lock()
		r.gw, r.syncer, r.fileDC = nil, nil, nil
		r.mu.Unlock()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if r.opts.RevokeOnly || errors.Is(err, ErrBindFailed) || r.Status().LoginFailed {
			return err
		}
		r.opts.OnError(ErrorClass(err))
		if r.opts.AccountID != 0 && (errors.Is(err, errReauthenticate) || signedOut(err)) {
			return r.reauthenticate()
		}
		r.opts.Log("telegram: connection ended [%s], retrying in %s", logError(err), backoff)
		r.update(func(s *Status) { s.Phase, s.Error = PhaseOffline, friendlyError(err) })
		if err := r.waitRetry(ctx, backoff+r.opts.Jitter()); err != nil {
			return err
		}
		backoff = min(backoff*2, time.Minute)
	}
}

// handleMessage stores a pushed message. A chat seen for the first time (a
// new DM or group) is added first so the sync rules decide about it; the
// store drops messages of chats they do not allow.
func (r *Runner) handleMessage(ctx context.Context, e tg.Entities, mc tg.MessageClass) error {
	r.mu.Lock()
	ready := r.gw != nil || (r.opts.Bind == nil && r.opts.AccountID == 0)
	r.mu.Unlock()
	if !ready || r.paused() {
		return nil // paused: nothing new is indexed (Resume catches up)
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

// signedOut reports whether Telegram ended this session (for example from
// another device): only a new sign-in helps.
func signedOut(err error) bool {
	return tgerr.Is(err, "AUTH_KEY_UNREGISTERED", "AUTH_KEY_INVALID", "SESSION_REVOKED", "SESSION_EXPIRED")
}

func (r *Runner) reauthenticate() error {
	r.update(func(st *Status) { *st = Status{Phase: PhaseLoggedOut, Error: errReauthenticate.Error()} })
	return errReauthenticate
}

// Session runs one connection's worth of work over api: sign in if needed
// (QR code, then the 2FA password), then keep the index in sync until ctx
// ends. Run calls it inside client.Run; tests call it with a fake Telegram
// behind the real guard.
func (r *Runner) Session(ctx context.Context, api *tg.Client, migrate func(ctx context.Context, dcID int) error, loggedIn qrlogin.LoggedIn) error {
	a := auth.NewClient(api, crypto.DefaultRand(), r.opts.APIID, r.opts.APIHash)
	st, err := a.Status(ctx)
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
		if st, err = a.Status(ctx); err != nil {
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
		masked := ""
		if phone := st.User.Phone; len(phone) > 2 {
			masked = "••••" + phone[len(phone)-2:]
		}
		stg, err := r.opts.Bind(st.User.ID, accountName(st.User), st.User.Username, masked)
		if err != nil {
			// Only this temporary authorization is revoked. Never retry Bind on
			// the same authorization after a failed registry or storage commit.
			revoke, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			msg := ErrBindFailed.Error()
			if NewGateway(api).LogOut(revoke) != nil {
				msg += " Check Telegram → Devices for an unconfirmed sign-out."
			}
			cancel()
			r.update(func(st *Status) { *st = Status{Phase: PhaseLoggedOut, Error: msg, LoginFailed: true} })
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
	gw.fileDC = r.fileDC
	r.gw, r.syncer = gw, syncer
	r.st = Status{Phase: PhaseReady, Account: accountName(st.User), Username: st.User.Username, LastSync: lastSync, SyncPaused: r.st.SyncPaused}
	r.mu.Unlock()
	r.opts.Log("telegram: phase=%s", PhaseReady)
	r.opts.OnPhase()
	err = r.syncLoop(ctx, syncer)
	if r.opts.AccountID != 0 && signedOut(err) {
		return r.reauthenticate()
	}
	return err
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

// verifying shows that the code was scanned; the sign-in is not done yet.
func (r *Runner) verifying() {
	r.update(func(s *Status) {
		if s.Phase == PhaseQR || s.Phase == PhaseLoggedOut {
			s.Phase, s.QRURL, s.Error = PhaseVerifying, "", ""
		}
	})
}

// watchScan passes the "code was scanned" signal on to the sign-in and shows
// it right away: finishing takes a few round trips, and a whole new connection
// when the account lives in another data centre. stop returns once the watcher
// can no longer change the phase.
func (r *Runner) watchScan(loggedIn qrlogin.LoggedIn) (scanned qrlogin.LoggedIn, stop func()) {
	out := make(chan struct{}, 1)
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-loggedIn:
			r.verifying()
			out <- struct{}{}
		case <-quit:
		}
	}()
	return out, func() { close(quit); <-done }
}

func (r *Runner) login(ctx context.Context, api *tg.Client, a *auth.Client, migrate func(ctx context.Context, dcID int) error, loggedIn qrlogin.LoggedIn) error {
	for {
		r.update(func(s *Status) { s.Phase, s.QRURL = PhaseLoggedOut, "" })
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.loginReq:
		}
		// No Password option: SESSION_PASSWORD_NEEDED comes back here and the
		// password step below owns every attempt (no time limit while typing).
		opts := qrlogin.Options{}
		if migrate != nil {
			opts.Migrate = func(ctx context.Context, dcID int) error {
				r.verifying() // a token refresh can see the scan before the signal does
				return migrate(ctx, dcID)
			}
		}
		qr := qrlogin.NewQR(api, r.opts.APIID, r.opts.APIHash, opts)
		var except []int64
		if r.opts.ExceptIDs != nil {
			except = r.opts.ExceptIDs()
		}
		qrCtx, cancel := context.WithTimeout(ctx, r.qrTimeout)
		select { // drop a signal left over from an earlier code
		case <-loggedIn:
		default:
		}
		scanned, stopWatch := r.watchScan(loggedIn)
		_, err := qr.Auth(qrCtx, scanned, func(ctx context.Context, token qrlogin.Token) error {
			r.update(func(s *Status) {
				if s.Phase != PhaseVerifying { // already scanned: no code again
					s.Phase, s.QRURL, s.QRExpires, s.Error = PhaseQR, token.URL(), token.Expires(), ""
				}
			})
			return nil
		}, except...)
		expired := errors.Is(qrCtx.Err(), context.DeadlineExceeded)
		cancel()
		stopWatch()
		if tgerr.Is(err, "SESSION_PASSWORD_NEEDED") {
			r.opts.Log("telegram: QR code accepted, 2FA password required")
			expired = false
			if err = r.passwordStep(ctx, a); err != nil && isNetwork(err) {
				return err // the connection is gone: Run reconnects with a new client
			}
		}
		switch {
		case err == nil:
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, ErrLoginCancelled):
			r.opts.Log("telegram: password step cancelled, back to the QR code")
			r.update(func(s *Status) { s.Error = "" })
			continue
		}
		r.opts.Log("telegram: sign-in failed [%s]", logError(err))
		msg, code := friendlyError(err), ErrorClass(err)
		if expired {
			msg, code = "The QR code expired. Please try again.", ClassQRExpired
		}
		r.opts.OnError(code)
		r.update(func(s *Status) { s.Error = msg })
	}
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
		_, err = a.Password(ctx, pw)
		if _, flood := tgerr.AsFloodWait(err); err != nil && !flood && ctx.Err() == nil {
			// Telegram may have accepted the password all the same: the answer
			// can be lost on the way back, and gotd sends the check again when
			// the connection drops before it was acknowledged. The second copy
			// is then rejected like a wrong password, so only the session
			// itself tells whether it is signed in.
			sctx, cancel := context.WithTimeout(ctx, passwordStatusTimeout)
			st, serr := a.Status(sctx)
			cancel()
			switch {
			case serr != nil && isNetwork(err):
				// No answer to either: leave so Run reconnects.
				r.opts.Log("telegram: 2FA answer lost [%s], status unknown [%s]", logError(err), logError(serr))
				r.answerPassword(err)
				return err
			case serr != nil:
				// Rejected, but maybe signed in: don't call the password wrong.
				// The form stays open and the next try asks again.
				r.opts.Log("telegram: 2FA check failed [%s], status unknown [%s]", logError(err), logError(serr))
				err = serr
			case st.Authorized:
				r.opts.Log("telegram: 2FA check failed [%s], but the session is signed in", logError(err))
				err = nil
			}
		}
		if err == nil {
			// Leave the password form before SubmitPassword returns: no stale
			// "didn't work" while the session finishes signing in.
			r.update(func(s *Status) { s.Phase, s.Error = PhaseVerifying, "" })
			r.answerPassword(nil)
			return nil
		}
		r.opts.Log("telegram: 2FA password check failed [%s]", logError(err))
		r.opts.OnError(ErrorClass(err))
		gone := ctx.Err() != nil || loginGone(err)
		if !gone { // the form shows the message as soon as SubmitPassword returns
			r.update(func(s *Status) { s.Error = passwordAnswer(err).Error() })
		}
		r.answerPassword(err)
		if gone {
			return err
		}
	}
}

func (r *Runner) waitPassword(ctx context.Context) (string, error) {
	select { // drop a cancel left over from an earlier attempt
	case <-r.cancelReq:
	default:
	}
	r.update(func(s *Status) { s.Phase, s.QRURL = PhasePassword, "" })
	select {
	case req := <-r.pwCh:
		r.mu.Lock()
		r.pwResult = req.res
		r.st.Error = "" // the last try's message says nothing about this one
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
		_, err = r.LoadFolders(ctx)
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
			s.Error = friendlyError(err)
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
