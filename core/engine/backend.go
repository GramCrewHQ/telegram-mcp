package engine

import (
	"context"
	"errors"

	"github.com/GramCrewHQ/telegram-mcp/core/accounts"
	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/daemon"
	"github.com/GramCrewHQ/telegram-mcp/core/mcp"
	"github.com/GramCrewHQ/telegram-mcp/core/safety"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// ErrNoAccount means nobody is signed in.
var ErrNoAccount = errors.New("no account connected")

// PickAccount resolves an account selector (ID, alias or @username) to one
// enabled account; "" is the only enabled one. It never guesses.
func PickAccount(list []config.Account, selector string) (config.Account, error) {
	var found []config.Account
	for _, a := range list {
		if a.Enabled && (selector == "" || a.Matches(selector)) {
			found = append(found, a)
		}
	}
	switch {
	case len(found) == 1:
		return found[0], nil
	case len(found) > 1 && selector == "":
		return config.Account{}, errors.New("multiple accounts: specify --account NAME")
	case len(found) > 1:
		return config.Account{}, errors.New("ambiguous account: specify its ID")
	case selector != "":
		return config.Account{}, errors.New("unknown account")
	}
	return config.Account{}, ErrNoAccount
}

// OpenIndex opens one account's index for a program that runs no Engine. It
// follows the rules of Start: the data dir and the port must be free, and the
// index must belong to the account. Call release when done.
func OpenIndex(cfg *config.Config, selector string) (a config.Account, st *store.Store, release func(), err error) {
	claim, port, err := own(cfg, daemon.TryClaim)
	release = func() {
		if st != nil {
			_ = st.Close()
		}
		if port != nil {
			_ = port.Close()
		}
		if claim != nil {
			_ = claim.Close()
		}
	}
	if err == nil {
		if a, err = PickAccount(cfg.Accounts(), selector); err == nil {
			st, err = accounts.New(cfg).Open(a.ID)
		}
	}
	if err != nil {
		release()
		return a, nil, nil, err
	}
	return a, st, release, nil
}

// SetCredentials saves the user's own Telegram app credentials in dir. It
// follows the rules of Start: a running instance keeps the settings in memory
// and would write the old ones back.
func SetCredentials(ctx context.Context, dir string, getenv func(string) string, id int, hash string) error {
	claim, err := daemon.Claim(ctx, dir)
	if err != nil {
		return err
	}
	defer claim.Close()
	cfg, err := config.Open(dir, getenv)
	if err != nil {
		return err
	}
	port, err := mcp.Listen(cfg.MCPPort())
	if err != nil {
		return err
	}
	defer port.Close()
	return cfg.SetCredentials(id, hash)
}

// ReadChats is what the CLI shows about one account's chats, whether it reads
// the index itself or asks the daemon.
func ReadChats(ctx context.Context, a config.Account, st *store.Store) (daemon.Chats, error) {
	rules, err := st.SyncRules(ctx)
	if err != nil {
		return daemon.Chats{}, err
	}
	chats, err := st.ListChats(ctx)
	if err != nil {
		return daemon.Chats{}, err
	}
	more, err := st.Counter(ctx, store.CounterChatsNotListed)
	return daemon.Chats{Account: mcp.Identity{ID: a.ID, Alias: a.Alias, Username: a.Username}, Rules: rules, Chats: chats, NotListed: more}, err
}

// backend answers the daemon API.
type backend struct{ e *Engine }

func (b backend) Accounts(ctx context.Context) ([]mcp.AccountSummary, error) {
	return mcp.Summaries(ctx, b.e.Accounts())
}

// Filters implements daemon.FilterReporter.
func (b backend) Filters() safety.Filters { return b.e.cfg.Filters() }

// TokenSaver implements daemon.TokenSaverReporter.
func (b backend) TokenSaver() bool { return b.e.cfg.TokenSaver() }

func (b backend) Activity() []mcp.Activity { return b.e.mcp.Activity().List() }

// open pins one account's index until release is called.
func (b backend) open(selector string) (config.Account, *store.Store, func(), error) {
	a, err := PickAccount(b.e.cfg.Accounts(), selector)
	if err != nil {
		return a, nil, nil, err
	}
	run, err := b.e.manager.Get(a.ID)
	if err != nil {
		return a, nil, nil, err
	}
	if run.Store == nil {
		return a, nil, nil, errors.New("account index unavailable")
	}
	release, err := run.Acquire()
	return a, run.Store, release, err
}

func (b backend) Chats(ctx context.Context, selector string) (daemon.Chats, error) {
	a, st, release, err := b.open(selector)
	if err != nil {
		return daemon.Chats{}, err
	}
	defer release()
	return ReadChats(ctx, a, st)
}

func (b backend) SetSelected(ctx context.Context, selector string, ids []int64) error {
	a, st, release, err := b.open(selector)
	if err != nil {
		return err
	}
	defer release()
	if err := st.SetSelected(ctx, ids); err != nil {
		return err
	}
	b.sync(a.ID)
	return nil
}

// ChangeRules implements daemon.RuleChanger.
func (b backend) ChangeRules(ctx context.Context, selector string, c store.RuleChange) (store.SyncRules, error) {
	a, st, release, err := b.open(selector)
	if err != nil {
		return store.SyncRules{}, err
	}
	defer release()
	rules, err := st.ChangeRules(ctx, c)
	if err == nil {
		b.sync(a.ID)
	}
	return rules, err
}

// sync fetches chats that were just connected.
func (b backend) sync(id int64) {
	if run, err := b.e.manager.Get(id); err == nil && run.Runner != nil {
		run.Runner.RequestSync()
	}
}
