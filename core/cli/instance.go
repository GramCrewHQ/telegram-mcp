package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/daemon"
	"github.com/GramCrewHQ/telegram-mcp/core/engine"
	"github.com/GramCrewHQ/telegram-mcp/core/mcp"
	"github.com/GramCrewHQ/telegram-mcp/core/mtproto"
	"github.com/GramCrewHQ/telegram-mcp/core/safety"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
	"github.com/GramCrewHQ/telegram-mcp/core/vault"
)

// runTelegram is engine.Options.RunTelegram; tests replace it to stay offline.
var runTelegram func(context.Context, *mtproto.Runner) error

func keyring() vault.Keyring {
	if dir := os.Getenv(EnvKeyringDir); dir != "" {
		return vault.FileKeyring{Dir: dir} // explicit opt-in for servers and containers
	}
	return vault.OSKeyring{}
}

// connect loads the settings and finds the running instance; a nil client
// means there is none and the command works on its own.
func connect(ctx context.Context) (*config.Config, *daemon.Client, error) {
	cfg, err := loadConfig()
	if err != nil {
		return nil, nil, err
	}
	d, err := daemon.Discover(ctx, cfg.Dir())
	if errors.Is(err, daemon.ErrNotRunning) {
		return cfg, nil, nil
	}
	if err != nil {
		return nil, nil, repair(err)
	}
	return cfg, d, nil
}

func repair(err error) error { return fmt.Errorf("%w. Restart GramCrew to repair it", err) }

// withIndex works on one account's chats: through the running instance, or
// in this process while it is the only one. Even reading needs that, since
// opening an index can migrate it.
func withIndex(selector string, remote func(context.Context, *daemon.Client, config.Account) error, local func(context.Context, config.Account, *store.Store) error) error {
	ctx := context.Background()
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		cfg, d, err := connect(ctx)
		if err != nil {
			return err
		}
		if d != nil {
			a, err := engine.PickAccount(cfg.Accounts(), selector)
			if err != nil {
				return err
			}
			return remote(ctx, d, a)
		}
		a, st, release, err := engine.OpenIndex(cfg, selector)
		if errors.Is(err, daemon.ErrRunning) && time.Now().Before(deadline) {
			continue // it is starting, stopping or slow to answer
		}
		if err != nil {
			return busy(err)
		}
		defer release()
		return local(ctx, a, st)
	}
}

// busy adds what to do when somebody else has the data dir or the port.
func busy(err error) error {
	if errors.Is(err, daemon.ErrRunning) || errors.Is(err, mcp.ErrPortInUse) {
		return fmt.Errorf("%w. Quit it first (the desktop app or `gramcrew serve`)", err)
	}
	return err
}

// host is the instance `gramcrew mcp` talks to: the running one, or this
// process itself for as long as nobody else is there.
type host struct {
	patience time.Duration // how long to wait for an instance that is starting or stopping
	overrides
	warn func(error) // tells the user, without stopping

	mu       sync.Mutex
	eng      *engine.Engine
	yieldEnd time.Time // leave the data dir to the program that asked for it until then
}

const (
	hostPatience = 15 * time.Second
	yieldGrace   = 5 * time.Second
)

func newHost(patience time.Duration) *host { return &host{patience: patience} }

func (h *host) resolve(ctx context.Context) (mcp.Target, error) {
	begin := time.Now()
	for {
		cfg, err := loadConfig() // accounts may have been added since the last start
		if err != nil {
			return mcp.Target{}, err
		}
		h.apply(cfg)
		form := cfg.TakeTokenSaver() // for this connection, see mcp.TokenSaverHeader
		d, found := daemon.Discover(ctx, cfg.Dir())
		if found == nil {
			st, err := d.Status(ctx)
			if err == nil {
				err = h.check(cfg, form, st)
			} else if cfg.ForcedFilters() == (config.FilterOverrides{}) && cfg.ForcedOpenAttachments() == nil && cfg.OpenAttachments() && (form == nil || !*form) {
				// Nothing was asked for that could be ignored.
				if h.warn != nil && cfg.Filters() != (safety.Filters{}) {
					h.warn(errUnknownFilters)
				}
				err = nil
			}
			if err != nil {
				return mcp.Target{}, err
			}
			url, token := d.MCP()
			// If this command keeps files closed, they stay closed for it, whatever is changed there later.
			forced := cfg.ForcedOpenAttachments()
			return mcp.Target{Endpoint: url, Token: token, TokenSaver: form, FilesClosed: forced != nil && !*forced}, nil
		}
		// daemon.json is only a hint. The lock decides whether this process
		// may open Telegram: with a free lock, a damaged file is a leftover
		// and gets replaced.
		switch err = h.start(ctx, cfg); {
		case err == nil:
			continue
		case errors.Is(err, mcp.ErrPortInUse):
			// An app version without daemon.json; it takes the MCP token.
			if err := h.check(cfg, form, daemon.Status{}); err != nil {
				return mcp.Target{}, err
			}
			return mcp.Target{Endpoint: mcp.Endpoint(cfg.MCPPort()), Token: cfg.MCPToken()}, nil
		case !errors.Is(err, daemon.ErrRunning) || time.Since(begin) > h.patience:
			return mcp.Target{}, err
		case !errors.Is(found, daemon.ErrNotRunning) && time.Since(begin) > time.Second:
			// Not a handover: a live instance next to a wrong daemon.json.
			return mcp.Target{}, repair(found)
		}
		select {
		case <-ctx.Done():
			return mcp.Target{}, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Messages come from the running instance, and so do the filters.
var (
	// errOtherFilters: options given to this process would silently do nothing.
	errOtherFilters = errors.New("the running GramCrew instance uses other filter settings than this command was given. Change them there, or quit it first (the desktop app or `gramcrew serve`)")
	// errNoFilters: the settings are the defaults or from config.json. The
	// instance keeps working as it always did, but the user has to know.
	errNoFilters = errors.New("the running GramCrew instance is too old to hide secrets and unsafe messages from the AI. Update it, or quit it so that this version takes over (the desktop app or `gramcrew serve`)")
	// The same for photos and files.
	errOtherAttachments = errors.New("the running GramCrew instance doesn't let an AI open photos and files. Change that there, or quit it first (the desktop app or `gramcrew serve`)")
	errNoAttachments    = errors.New("the running GramCrew instance is too old to keep photos and files closed to the AI. Update it, or quit it so that this version takes over (the desktop app or `gramcrew serve`)")

	errUnknownFilters = errors.New("the running GramCrew instance did not say whether it hides secrets and unsafe messages from the AI. If this keeps happening, restart it")
)

var errNoTokenSaver = errors.New("the running GramCrew instance is too old for the token saver. Update it, or quit it so that this version takes over (the desktop app or `gramcrew serve`)")

// check compares what the running instance reports with the settings of this
// process. A setting is nil in st if the instance is too old to have it. Without a
// token saver it always gives the long form. form is what this command asks for.
func (h *host) check(cfg *config.Config, form *bool, st daemon.Status) error {
	if form != nil && *form && st.TokenSaver == nil {
		return errNoTokenSaver
	}
	if err := checkAttachments(cfg, st.OpenAttachments); err != nil {
		return err
	}
	return h.checkFilters(cfg, st.Filters, st.FilterKinds)
}

// checkAttachments refuses an instance that is too old for the setting (nil) if
// files have to stay closed: it opens them. That is always a choice of the user, so a
// warning isn't enough. A newer one can also keep them closed for one connection.
func checkAttachments(cfg *config.Config, running *bool) error {
	forced := cfg.ForcedOpenAttachments()
	switch {
	case running == nil && !cfg.OpenAttachments():
		return errNoAttachments
	case running != nil && !*running && forced != nil && *forced:
		return errOtherAttachments
	}
	return nil
}

// checkFilters compares the filters of the running instance (nil: it has
// none) with the settings of this process.
func (h *host) checkFilters(cfg *config.Config, running *safety.Filters, kinds []string) error {
	if running == nil {
		if cfg.Filters() == (safety.Filters{}) {
			return nil
		}
		if !cfg.ForcedFilters().Agree(safety.Filters{}) {
			return errNoFilters
		}
		if h.warn != nil {
			h.warn(errNoFilters)
		}
		return nil
	}
	forced, now := cfg.ForcedFilters(), *running
	if kinds != nil {
		now = now.WithKinds(safety.KindsNamed(kinds...))
	} else if forced.On|forced.Off != 0 { // it can't switch a single kind
		return errOtherFilters
	}
	if !forced.Agree(now) {
		return errOtherFilters
	}
	return nil
}

// start makes this process the instance.
func (h *host) start(ctx context.Context, cfg *config.Config) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.eng != nil || time.Now().Before(h.yieldEnd) {
		return daemon.ErrRunning
	}
	var e *engine.Engine
	e, err := engine.New(engine.Options{Config: cfg, Keyring: keyring(), Mode: engine.Temporary, RunTelegram: runTelegram, OnYield: func() { h.yield(e) }})
	if err != nil {
		return err
	}
	if err := e.Start(ctx); err != nil {
		e.Shutdown()
		return err
	}
	h.eng = e
	return nil
}

func (h *host) yield(e *engine.Engine) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.yieldEnd = time.Now().Add(yieldGrace)
	e.Shutdown()
	h.eng = nil
}

func (h *host) stop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.eng != nil {
		h.eng.Shutdown()
		h.eng = nil
	}
}

func runMCP(o overrides, in io.Reader, out, errs io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	h := newHost(hostPatience)
	h.overrides = o
	warned := false
	h.warn = func(err error) {
		if !warned {
			warned = true
			fmt.Fprintln(errs, "gramcrew: warning:", err)
		}
	}
	defer h.stop()
	told := false
	resolve := func(ctx context.Context) (mcp.Target, error) {
		t, err := h.resolve(ctx)
		if errors.Is(err, config.ErrMissingCredentials) {
			err = explain(err) // the AI app shows it, or only keeps stderr
			if !told {
				told = true
				fmt.Fprintln(errs, "gramcrew:", err)
			}
		}
		return t, err
	}
	return mcp.RunProxy(ctx, in, out, resolve, daemon.LocalHTTPClient(2*time.Minute))
}

// accountRow is one line of `gramcrew accounts`.
type accountRow struct {
	mcp.Identity
	Status string `json:"status"`
	Paused bool   `json:"sync_paused"`
}

// listAccounts returns the running instance (nil if none) and the accounts.
func listAccounts(ctx context.Context) (*config.Config, *daemon.Client, []accountRow, error) {
	cfg, d, err := connect(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	rows := []accountRow{}
	if d != nil {
		list, err := d.Accounts(ctx)
		for _, a := range list {
			rows = append(rows, accountRow{a.Identity, a.Status, a.SyncPaused})
		}
		return cfg, d, rows, err
	}
	if older, ok := olderAccounts(ctx, cfg); ok {
		return cfg, nil, older, nil
	}
	for _, a := range cfg.Accounts() {
		status := "offline"
		if !a.Enabled {
			status = "disabled"
		}
		rows = append(rows, accountRow{mcp.Identity{ID: a.ID, Alias: a.Alias, Username: a.Username}, status, a.SyncPaused})
	}
	return cfg, nil, rows, nil
}

// olderAccounts asks an app version without daemon.json, which answers on
// the MCP port only.
func olderAccounts(ctx context.Context, cfg *config.Config) (rows []accountRow, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	url := strings.TrimSuffix(mcp.Endpoint(cfg.MCPPort()), "/mcp") + "/accounts"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("Authorization", "Bearer "+cfg.MCPToken())
	res, err := daemon.LocalHTTPClient(0).Do(req) // ctx has the deadline
	if err != nil {
		return nil, false
	}
	defer res.Body.Close()
	ok = res.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&rows) == nil
	return rows, ok
}

func runAccounts(out io.Writer) error {
	_, _, rows, err := listAccounts(context.Background())
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(rows)
}

func runStatus(out io.Writer, asJSON bool) error {
	ctx := context.Background()
	cfg, d, rows, err := listAccounts(ctx)
	if err != nil {
		return err
	}
	var st daemon.Status
	if d != nil {
		st, err = d.Status(ctx)
		if err != nil {
			return err
		}
	}
	if asJSON {
		result := map[string]any{"version": config.Version, "running": d != nil, "endpoint": mcp.Endpoint(cfg.MCPPort()), "accounts": rows}
		if d != nil {
			result["pid"], result["instance_version"], result["started_at"] = st.PID, st.Version, st.StartedAt
		}
		return json.NewEncoder(out).Encode(result)
	}
	fmt.Fprintf(out, "GramCrew %s\n", config.Version)
	if d == nil {
		fmt.Fprintln(out, "Instance:  not running (commands work on their own)")
	} else {
		fmt.Fprintf(out, "Instance:  running (pid %d, version %s, since %s)\n", st.PID, st.Version, st.StartedAt.Local().Format("2006-01-02 15:04"))
	}
	fmt.Fprintf(out, "Endpoint:  %s\n", mcp.Endpoint(cfg.MCPPort()))
	if len(rows) == 0 {
		fmt.Fprintln(out, "Accounts:  none (run `gramcrew login`)")
		return nil
	}
	fmt.Fprintln(out, "Accounts:")
	for _, a := range rows {
		name := a.Alias
		if a.Username != "" {
			name = strings.TrimSpace(name + " @" + a.Username)
		}
		fmt.Fprintf(out, "  %-14d %-14s %s\n", a.ID, a.Status, name)
	}
	return nil
}

func runActivity(out io.Writer) error {
	ctx := context.Background()
	_, d, err := connect(ctx)
	if err != nil {
		return err
	}
	if d == nil {
		fmt.Fprintln(out, "GramCrew is not running. The activity log covers the time since it started.")
		return nil
	}
	list, err := d.Activity(ctx)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		fmt.Fprintln(out, "No AI app has used GramCrew since it started.")
	}
	for _, a := range list {
		account := a.AccountAlias
		if account == "" {
			account = a.AccountID
		}
		fmt.Fprintf(out, "%s  %-6s %-22s %-16s %-14s %s\n", a.Timestamp, a.Status, a.Tool, a.ClientName, account, a.Summary)
	}
	return nil
}
