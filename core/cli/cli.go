// Package cli implements the gramcrew command line. Commands use a running
// GramCrew instance if there is one (see core/daemon) and work on their own
// otherwise.
package cli

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/daemon"
	"github.com/GramCrewHQ/telegram-mcp/core/engine"
	"github.com/GramCrewHQ/telegram-mcp/core/mcp"
	"github.com/GramCrewHQ/telegram-mcp/core/mtproto"
	"github.com/GramCrewHQ/telegram-mcp/core/safety"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
	"golang.org/x/term"
	"rsc.io/qr"
)

// EnvKeyringDir switches `serve` to a file keyring (no system keychain).
const EnvKeyringDir = "GRAMCREW_KEYRING_DIR"

const cloudHint = "For 24/7 access from a phone or the web, see https://gramcrew.com"

const usage = `GramCrew: connect Telegram to your own AI.

Usage:
  gramcrew login [--phone] [--alias NAME] [--json]
                                   Add a Telegram account with a QR code, or with a
                                   phone number and the code Telegram sends you
  gramcrew logout ACCOUNT          Remove one account and its local data
  gramcrew chats [--account NAME]  List chats and whether they are connected
  gramcrew allow [--account NAME] ID [ID...]
                                   Connect exactly these chats, sync rules off ("allow none" clears)
  gramcrew rules [--account NAME] [RULE on|off ...]
                                   Show or change which chats connect by themselves. RULE is
                                   dms, bots, groups or channels. Folders are chosen in the
                                   desktop app
  gramcrew mcp                     MCP server over stdio, for AI apps that start a command
  gramcrew serve                   Keep running: Telegram sync and the local MCP endpoint
  gramcrew endpoint                Print the local MCP endpoint and access token
  gramcrew status [--json]         Show whether GramCrew is running, and its accounts
  gramcrew accounts                List accounts as JSON
  gramcrew activity                List what AI apps did since GramCrew started
  gramcrew config set-api [--id ID --hash HASH]
                                   Save your own Telegram app credentials (asks if you leave them out)
  gramcrew proxy                   Show how GramCrew connects to Telegram
  gramcrew proxy auto|off|URL      Change it. auto uses the proxy of your environment
                                   (ALL_PROXY, HTTPS_PROXY) or system. URL is
                                   socks5://[USER@]HOST:PORT or http://[USER@]HOST:PORT;
                                   the password is asked for
  gramcrew proxy test              Check that Telegram answers
  gramcrew version

What the AI gets to see (for mcp and serve, all on by default):
  --filter-secrets=false         Show passwords, API keys and other secrets in messages.
                                 Or choose single kinds, which win over this option:
    --filter-keys=false            API keys, tokens, SSH keys, Telegram sessions
    --filter-wallets=false         Private keys and seed phrases of crypto wallets
    --filter-passwords=false       Passwords, PINs, backup codes, links that sign in
    --filter-codes=false           One-time codes of websites
    --filter-bank=false            Bank cards and bank accounts
    --filter-ids=false             Numbers of identity cards and passports
  --filter-unsafe-content=false  Show messages that look like shell commands or prompt
                                 injection, with a warning, instead of hiding them
  --open-attachments=false       Don't let the AI open photos and files. The filters only
                                 check text
  --token-saver=false            Return messages and chats in the longer tagged and JSON
                                 form, for scripts that read it

ACCOUNT and NAME are an account ID, alias or @username.
`

// Main runs a command and returns the process exit code.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	var err error
	switch args[0] {
	case "mcp", mcp.ProxyArg: // the setup prompt of the desktop app uses the longer name
		var o overrides
		if o, err = servingFlags(args[1:]); err != nil {
			fmt.Fprintln(stderr, "gramcrew:", err)
			return 2
		}
		err = runMCP(o, stdin, stdout, stderr)
	case "status":
		asJSON := len(args) == 2 && args[1] == "--json"
		if len(args) != 1 && !asJSON {
			fmt.Fprint(stderr, usage)
			return 2
		}
		err = runStatus(stdout, asJSON)
		if err == nil && !asJSON {
			fmt.Fprintln(stdout, cloudHint)
		}
	case "accounts", "activity":
		if len(args) != 1 {
			fmt.Fprint(stderr, usage)
			return 2
		}
		err = map[string]func(io.Writer) error{"accounts": runAccounts, "activity": runActivity}[args[0]](stdout)
	case "serve", "login", "logout":
		err = runServe(args, stdout, stderr)
	case "chats":
		err = runChats(args[1:], stdout)
	case "allow":
		err = runAllow(args[1:], stdout)
	case "rules":
		err = runRules(args[1:], stdout)
	case "endpoint":
		err = runEndpoint(stdout)
	case "config":
		if len(args) < 2 || args[1] != "set-api" {
			fmt.Fprint(stderr, usage)
			return 2
		}
		err = runSetAPI(args[2:], stdin, stdout)
	case "proxy":
		if len(args) > 2 {
			fmt.Fprint(stderr, usage)
			return 2
		}
		err = runProxy(args[1:], stdin, stdout)
	case "version", "--version", "-v":
		fmt.Fprintln(stdout, "gramcrew", config.Version)
	case "help", "--help", "-h":
		fmt.Fprint(stdout, usage)
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n%s", args[0], usage)
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "gramcrew:", explain(err))
		return 1
	}
	return 0
}

func loadConfig() (*config.Config, error) {
	dir, err := config.DefaultDir(os.Getenv)
	if err != nil {
		return nil, err
	}
	return config.Load(dir, os.Getenv)
}

func runEndpoint(out io.Writer) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "endpoint: %s\ntoken:    %s\n", mcp.Endpoint(cfg.MCPPort()), cfg.MCPToken())
	return nil
}

func accountFlag(args []string) (string, []string, error) {
	if len(args) == 0 || args[0] != "--account" {
		return "", args, nil
	}
	if len(args) < 2 || strings.TrimSpace(args[1]) == "" {
		return "", nil, errors.New("--account requires a value")
	}
	return args[1], args[2:], nil
}

func runChats(args []string, out io.Writer) error {
	sel, rest, err := accountFlag(args)
	if err != nil || len(rest) != 0 {
		return errors.New("usage: chats [--account NAME]")
	}
	list, err := readChats(sel)
	if errors.Is(err, engine.ErrNoAccount) {
		fmt.Fprintln(out, "No chats yet. Run `gramcrew login` first.")
		return nil
	}
	if err != nil {
		return err
	}
	if len(list.Chats) == 0 {
		fmt.Fprintln(out, "No chats yet. Run `gramcrew serve` once to fetch the chat list.")
		return nil
	}
	for _, c := range list.Chats {
		mark := "  "
		if c.Selected {
			mark = "✓ "
		}
		fmt.Fprintf(out, "%s%-16d %-8s %s\n", mark, c.ID, chatType(c), chatName(c))
	}
	fmt.Fprintf(out, "🔒 %-15d %-8s Telegram login codes: this chat can never be connected\n", store.TelegramServiceNotificationsUserID, "user")
	if on := rulesOn(list.Rules); len(on) > 0 {
		fmt.Fprintf(out, "\nConnected by themselves: %s. See `gramcrew rules`.\n", strings.Join(on, ", "))
	}
	if list.NotListed > 0 {
		fmt.Fprintf(out, "\n%d more chat(s) without recent messages are not listed. A chat appears here when it gets a new message.\n", list.NotListed)
	}
	return nil
}

func chatType(c store.Chat) string {
	switch {
	case c.Bot:
		return "bot"
	case c.BotUnknown:
		return "user/bot"
	}
	return c.Kind
}

// maxTitle keeps a chat on one line of a terminal.
const maxTitle = 60

// chatName tells chats apart that have the same title, or none. Other people
// write titles, so nothing in them may move the cursor or start a line.
func chatName(c store.Chat) string {
	name := strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, c.Title)), " ")
	if r := []rune(name); len(r) > maxTitle {
		name = string(r[:maxTitle-1]) + "…"
	}
	if name == "" {
		name = "(no title)"
	}
	if c.Username != "" {
		name += " @" + c.Username
	}
	switch {
	case c.SyncSource == store.SourceExcluded:
		name += "  (excluded)"
	case c.Kind == store.KindOther && !c.Selected:
		name += "  (no rule covers this kind of chat)"
	case c.LiveOnly:
		name += "  (new messages only, no history)"
	}
	return name
}

// ruleNames are the rules for a kind of chat, as `gramcrew rules` takes them.
var ruleNames = []struct {
	name, title, covers string
	on                  func(store.SyncRules) bool
	change              func(*store.RuleChange) **bool
}{
	{"dms", "All DMs", "private chats with people, and Saved Messages", func(r store.SyncRules) bool { return r.AutoAllDMs }, func(c *store.RuleChange) **bool { return &c.DMs }},
	{"bots", "All Bots", "private chats with bots", func(r store.SyncRules) bool { return r.AutoAllBots }, func(c *store.RuleChange) **bool { return &c.Bots }},
	{"groups", "All Groups", "every kind of group you are in, but no channels", func(r store.SyncRules) bool { return r.AutoAllGroups }, func(c *store.RuleChange) **bool { return &c.Groups }},
	{"channels", "All Channels", "broadcast channels", func(r store.SyncRules) bool { return r.AutoAllChannels }, func(c *store.RuleChange) **bool { return &c.Channels }},
}

func rulesOn(r store.SyncRules) []string {
	var on []string
	for _, rule := range ruleNames {
		if rule.on(r) {
			on = append(on, rule.title)
		}
	}
	if n := len(r.AutoFolderIDs); n > 0 {
		on = append(on, fmt.Sprintf("%d folder(s)", n))
	}
	return on
}

var errRulesUsage = errors.New("usage: rules [--account NAME] [dms|bots|groups|channels on|off ...] [folder-channels on]")

// ruleFlags parses pairs such as "groups on".
func ruleFlags(args []string) (c store.RuleChange, folderChannels bool, err error) {
	for ; len(args) >= 2; args = args[2:] {
		on := args[1] == "on"
		if !on && args[1] != "off" {
			return c, false, errRulesUsage
		}
		if args[0] == "folder-channels" && on {
			folderChannels = true
			continue
		}
		known := false
		for _, rule := range ruleNames {
			if to := rule.change(&c); rule.name == args[0] && *to == nil {
				*to, known = &on, true
			}
		}
		if !known {
			return c, false, errRulesUsage
		}
	}
	if len(args) != 0 {
		return c, false, errRulesUsage
	}
	return c, folderChannels, nil
}

func runRules(args []string, out io.Writer) error {
	sel, args, err := accountFlag(args)
	if err != nil {
		return err
	}
	change, folderChannels, err := ruleFlags(args)
	if err != nil {
		return err
	}
	var rules store.SyncRules
	note := ""
	// Reads the rules, and changes them if asked to. fetches says when the
	// messages of chats that a rule adds are fetched.
	run := func(a config.Account, fetches string, read func() (store.SyncRules, error), write func(store.RuleChange) (store.SyncRules, error)) (err error) {
		if rules, err = read(); err != nil || len(args) == 0 {
			return err
		}
		if folderChannels {
			change.FolderChannels = rules.FoldersWithoutChannels
		}
		if change.Empty() {
			note = "Nothing to change: your folders already include their channels.\n"
			return nil
		}
		adds := len(change.FolderChannels) > 0
		for _, rule := range ruleNames {
			on := *rule.change(&change)
			adds = adds || on != nil && *on
		}
		switch {
		case !adds:
			note = "Saved.\n"
		case a.SyncPaused:
			note = "Saved. This account is paused; new chats sync once it is resumed.\n"
		default:
			note = "Saved. New chats sync " + fetches + ".\n"
		}
		rules, err = write(change)
		return err
	}
	err = withIndex(sel, func(ctx context.Context, d *daemon.Client, a config.Account) error {
		id := strconv.FormatInt(a.ID, 10)
		return run(a, "now", func() (store.SyncRules, error) {
			chats, err := d.Chats(ctx, id)
			return chats.Rules, err
		}, func(c store.RuleChange) (store.SyncRules, error) { return d.ChangeRules(ctx, id, c) })
	}, func(ctx context.Context, a config.Account, st *store.Store) error {
		return run(a, "the next time GramCrew runs", func() (store.SyncRules, error) { return st.SyncRules(ctx) },
			func(c store.RuleChange) (store.SyncRules, error) { return st.ChangeRules(ctx, c) })
	})
	if errors.Is(err, engine.ErrNoAccount) && len(args) == 0 {
		fmt.Fprintln(out, "No rules yet. Run `gramcrew login` first.")
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Fprint(out, note)
	printRules(out, rules)
	return nil
}

func printRules(out io.Writer, r store.SyncRules) {
	fmt.Fprintln(out, "Chats that connect by themselves:")
	for _, rule := range ruleNames {
		state := "off"
		if rule.on(r) {
			state = "on"
		}
		fmt.Fprintf(out, "  %-4s %-9s %s: %s\n", state, rule.name, rule.title, rule.covers)
	}
	if n := len(r.AutoFolderIDs); n > 0 {
		fmt.Fprintf(out, "  %-4s %-9s %d Telegram folder(s), chosen in the desktop app\n", "on", "folders", n)
	}
	if n := len(r.FoldersWithoutChannels); n > 0 {
		fmt.Fprintf(out, "       %d of them without channels, as when you chose them. To add those: gramcrew rules folder-channels on\n", n)
	}
	fmt.Fprintln(out, "  🔒   Telegram login codes (chat 777000) can never be connected")
	if n := len(r.ManualExcludeIDs); n > 0 {
		fmt.Fprintf(out, "%d chat(s) stay out although a rule covers them.\n", n)
	}
	if n := len(r.ManualIncludeIDs); n > 0 {
		fmt.Fprintf(out, "%d chat(s) are connected one by one.\n", n)
	}
	fmt.Fprintln(out, "To change one: gramcrew rules groups on   (or off)")
}

func readChats(selector string) (out daemon.Chats, err error) {
	err = withIndex(selector, func(ctx context.Context, d *daemon.Client, a config.Account) (err error) {
		out, err = d.Chats(ctx, strconv.FormatInt(a.ID, 10))
		return err
	}, func(ctx context.Context, a config.Account, st *store.Store) (err error) {
		out, err = engine.ReadChats(ctx, a, st)
		return err
	})
	return out, err
}

func runAllow(args []string, out io.Writer) error {
	sel, args, err := accountFlag(args)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return errors.New("give chat ids, or `allow none`")
	}
	ids := []int64{}
	if !(len(args) == 1 && args[0] == "none") {
		for _, a := range args {
			id, err := strconv.ParseInt(a, 10, 64)
			if err != nil {
				return fmt.Errorf("%q is not a chat id", a)
			}
			ids = append(ids, id)
		}
	}
	note := ""
	waiting := func(a config.Account, otherwise string) string {
		if a.SyncPaused {
			return " This account is paused; they sync once it is resumed."
		}
		return otherwise
	}
	err = withIndex(sel, func(ctx context.Context, d *daemon.Client, a config.Account) error {
		note = waiting(a, "")
		return d.SetSelected(ctx, strconv.FormatInt(a.ID, 10), ids)
	}, func(ctx context.Context, a config.Account, st *store.Store) error {
		note = waiting(a, " They sync the next time GramCrew runs.")
		return st.SetSelected(ctx, ids)
	})
	if errors.Is(err, engine.ErrNoAccount) {
		if len(ids) > 0 {
			return errors.New("unknown chat: no account connected")
		}
		fmt.Fprintln(out, "0 chat(s) connected. No accounts registered.")
		return nil
	}
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		note = ""
	}
	fmt.Fprintf(out, "%d chat(s) connected, sync rules off.%s\n", len(ids), note)
	return nil
}

func runServe(args []string, stdout, stderr io.Writer) error {
	out := stdout
	var alias string
	var asJSON, byPhone bool
	if args[0] == "login" {
		var err error
		if alias, byPhone, asJSON, err = loginFlags(args[1:]); err != nil {
			return err
		}
	}
	if asJSON {
		out = stderr
	}
	var given overrides
	if args[0] == "serve" {
		var err error
		if given, err = servingFlags(args[1:]); err != nil {
			return err
		}
	}
	if args[0] == "logout" && len(args) != 2 {
		return errors.New("usage: logout ACCOUNT")
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	given.apply(cfg)
	var remove int64
	if args[0] == "logout" {
		for _, a := range cfg.Accounts() {
			if a.Matches(args[1]) {
				if remove != 0 {
					return errors.New("ambiguous account; specify account ID")
				}
				remove = a.ID
			}
		}
		if remove == 0 {
			return errors.New("unknown account")
		}
	}
	mode := engine.Manage
	if args[0] == "serve" {
		mode = engine.Serve
	}
	svc, err := engine.New(engine.Options{Config: cfg, Keyring: keyring(), Mode: mode, RunTelegram: runTelegram})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Ctrl+C interrupts the start, but later only Shutdown disconnects: an open
	// sign-in still has to be cancelled at Telegram.
	running, halt := context.WithCancel(context.Background())
	defer halt() // after Shutdown
	defer svc.Shutdown()
	starting := context.AfterFunc(ctx, halt)
	err = svc.Start(running)
	starting()
	if err != nil {
		return busy(err)
	}
	if remove != 0 {
		res, err := svc.RemoveAccount(remove)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(res)
	}
	login := args[0] == "login"
	if login { // Ctrl+C also ends a request that waits for Telegram
		cancelled := make(chan struct{})
		stopCancel := context.AfterFunc(ctx, func() {
			defer close(cancelled)
			_ = svc.CancelAddAccount()
		})
		defer func() {
			if !stopCancel() {
				<-cancelled
			}
		}()
	}
	switch {
	case byPhone:
		fmt.Fprint(out, "Phone number, starting with + and the country code: ")
		phone, err := readLine(ctx, func() bool { return true })
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "Asking Telegram for a code…")
		code, err := svc.StartPhoneLogin(alias, phone)
		if err != nil {
			return err
		}
		if code.Channel != "" { // else no code is needed
			fmt.Fprintln(out, codeSentText(code.Channel))
		}
	case login:
		if err := svc.StartAddAccount(alias); err != nil {
			return err
		}
	default:
		fmt.Fprintf(out, "GramCrew %s, MCP endpoint %s\n", config.Version, mcp.Endpoint(cfg.MCPPort()))
	}

	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var lastPhase, lastQR string
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
		st := svc.TelegramStatus()
		if login {
			status := svc.AddAccountStatus()
			if status.Account != nil {
				err := json.NewEncoder(stdout).Encode(map[string]any{"already_connected": status.AlreadyConnected, "account": status.Account})
				if err == nil && !asJSON {
					fmt.Fprintln(stdout, cloudHint)
				}
				return err
			}
			st = status.Telegram
		}
		if st.LoginFailed {
			return errors.New(st.Error)
		}
		if string(st.Phase) == lastPhase && st.QRURL == lastQR {
			continue
		}
		lastPhase, lastQR = string(st.Phase), st.QRURL
		switch st.Phase {
		case "logged_out":
			if byPhone { // the code expired or was refused for good
				return errors.New(cmp.Or(st.Error, "the sign-in ended; please try again"))
			}
			fmt.Fprintln(out, "Not signed in. Showing a QR code…")
			if err := svc.StartAddAccount(""); err != nil {
				return err
			}
		case "qr":
			fmt.Fprintln(out, "Scan with Telegram on your phone: Settings > Devices > Link Desktop Device")
			printQR(out, st.QRURL)
		case "verifying":
			if !byPhone {
				fmt.Fprint(out, "Scanned, ")
			}
			fmt.Fprintln(out, "verifying with Telegram…")
		case "code":
			fmt.Fprint(out, "Code: ")
			code, err := readLine(ctx, func() bool { return svc.AddAccountStatus().Telegram.Phase == mtproto.PhaseCode })
			if errors.Is(err, errPromptOver) {
				fmt.Fprintln(out)
				continue // the next phase says why
			}
			if err != nil {
				return err
			}
			if _, err := svc.SubmitCode(code); err != nil {
				fmt.Fprintln(out, err)
			}
			lastPhase = "" // re-evaluate next tick
		case "password":
			if st.Error != "" {
				fmt.Fprintln(out, st.Error)
			}
			fmt.Fprint(out, "Two-step verification password: ")
			pw, err := readPassword()
			fmt.Fprintln(out)
			if err != nil {
				return err
			}
			if err := svc.SubmitPassword(pw); err != nil {
				fmt.Fprintln(out, err)
			}
			lastPhase = "" // re-evaluate next tick
		case "ready":
			fmt.Fprintf(out, "Signed in as %s. Use `gramcrew chats` and `gramcrew allow` to connect chats.\n", st.Account)
		case "offline":
			fmt.Fprintln(out, st.Error)
		}
	}
}

func readPassword() (string, error) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		return string(b), err
	}
	line, err := lines.ReadString('\n')
	return strings.TrimRight(line, "\r\n"), err
}

// lines is shared by every prompt of a sign-in: a reader per prompt would
// swallow the next answer when they are piped in together.
var lines = bufio.NewReader(os.Stdin)

var errPromptOver = errors.New("the answer is no longer needed")

// readLine reads one visible answer. It gives up when ctx ends (Ctrl+C) or
// needed turns false (the code expired); the read itself then stays behind
// until the command exits.
func readLine(ctx context.Context, needed func() bool) (string, error) {
	type answer struct {
		line string
		err  error
	}
	got, in := make(chan answer, 1), lines
	go func() {
		line, err := in.ReadString('\n')
		got <- answer{strings.TrimSpace(line), err}
	}()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case a := <-got:
			return a.line, a.err
		case <-ctx.Done():
			return "", errors.New("cancelled")
		case <-tick.C:
			if !needed() {
				return "", errPromptOver
			}
		}
	}
}

// overrides are the settings that mcp and serve take as options.
type overrides struct {
	filters         config.FilterOverrides
	openAttachments *bool
	tokenSaver      *bool
}

func (o overrides) apply(cfg *config.Config) {
	cfg.OverrideFilters(o.filters)
	cfg.OverrideOpenAttachments(o.openAttachments)
	cfg.OverrideTokenSaver(o.tokenSaver)
}

// servingFlags parses the options of mcp and serve.
func servingFlags(args []string) (o overrides, err error) {
	var rest []string
	for _, arg := range args {
		name, _, _ := strings.Cut(arg, "=")
		to := map[string]**bool{"--open-attachments": &o.openAttachments, "--token-saver": &o.tokenSaver}[name]
		if to == nil {
			rest = append(rest, arg)
		} else if err := setSwitch(to, arg); err != nil {
			return overrides{}, err
		}
	}
	o.filters, err = filterFlags(rest)
	return o, err
}

// setSwitch reads --name, --name=true or --name=false, once.
func setSwitch(to **bool, arg string) error {
	_, value, given := strings.Cut(arg, "=")
	on, err := strconv.ParseBool(value)
	if !given {
		on, err = true, nil
	}
	if to == nil || *to != nil || err != nil {
		return fmt.Errorf("unexpected %q; the options are --filter-secrets=true|false, --filter-KIND=true|false (KIND is %s), --filter-unsafe-content=true|false, --open-attachments=true|false and --token-saver=true|false", arg, strings.Join(safety.AllKinds.Names(), ", "))
	}
	*to = &on
	return nil
}

// filterFlags parses the options for the filters.
func filterFlags(args []string) (o config.FilterOverrides, err error) {
	kinds := map[string]*bool{}
	for _, arg := range args {
		name, _, _ := strings.Cut(arg, "=")
		to := map[string]**bool{"--filter-secrets": &o.Secrets, "--filter-unsafe-content": &o.UnsafeContent}[name]
		kind, ok := strings.CutPrefix(name, "--filter-")
		one := kinds[kind]
		if ok && safety.KindsNamed(kind) != 0 {
			to = &one
		}
		if err := setSwitch(to, arg); err != nil {
			return config.FilterOverrides{}, err
		}
		if one != nil {
			kinds[kind] = one
			o.SetKind(safety.KindsNamed(kind), *one)
		}
	}
	return o, nil
}

// loginFlags parses the options of login, in any order.
func loginFlags(args []string) (alias string, byPhone, asJSON bool, err error) {
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--phone" && !byPhone:
			byPhone = true
		case args[i] == "--json" && !asJSON:
			asJSON = true
		case args[i] == "--alias" && alias == "" && i+1 < len(args) && strings.TrimSpace(args[i+1]) != "" && !strings.HasPrefix(args[i+1], "--"):
			i++
			alias = args[i]
		default:
			return "", false, false, errors.New("usage: login [--phone] [--alias NAME] [--json]")
		}
	}
	return alias, byPhone, asJSON, nil
}

// codeSentText says where to look for the code.
func codeSentText(ch mtproto.CodeChannel) string {
	switch ch {
	case mtproto.ChannelSMS:
		return "Telegram sent the code by SMS."
	case mtproto.ChannelCall:
		return "Telegram is calling you with the code."
	case mtproto.ChannelFragment:
		return "Telegram sent the code to fragment.com. Open it with the wallet that owns the number."
	case mtproto.ChannelEmail:
		return "Telegram sent the code to your login email."
	}
	return "Telegram sent the code to your Telegram app on another device."
}

// printQR renders a QR code with half-block characters.
func printQR(out io.Writer, text string) {
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		fmt.Fprintln(out, text)
		return
	}
	const quiet = 2
	n := code.Size
	black := func(x, y int) bool {
		if x < 0 || y < 0 || x >= n || y >= n {
			return false
		}
		return code.Black(x, y)
	}
	var b strings.Builder
	for y := -quiet; y < n+quiet; y += 2 {
		for x := -quiet; x < n+quiet; x++ {
			top, bottom := black(x, y), black(x, y+1)
			switch {
			case top && bottom:
				b.WriteString(" ")
			case top:
				b.WriteString("▄")
			case bottom:
				b.WriteString("▀")
			default:
				b.WriteString("█")
			}
		}
		b.WriteString("\n")
	}
	fmt.Fprint(out, b.String())
}
