package cli

import (
	"bytes"
	"database/sql"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GramCrewHQ/telegram-mcp/core/engine"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
	"github.com/GramCrewHQ/telegram-mcp/core/vault"
)

func TestUsageAndVersion(t *testing.T) {
	var out, errb bytes.Buffer
	if code := Main(nil, nil, &out, &errb); code != 2 || !strings.Contains(errb.String(), "gramcrew mcp ") {
		t.Fatalf("%d %s", code, errb.String())
	}
	out.Reset()
	if code := Main([]string{"version"}, nil, &out, &errb); code != 0 || !strings.HasPrefix(out.String(), "gramcrew ") {
		t.Fatal(out.String())
	}
	if code := Main([]string{"bogus"}, nil, &out, &errb); code != 2 {
		t.Fatal(code)
	}
}

func TestChatsAndAllow(t *testing.T) {
	t.Setenv("GRAMCREW_HOME", t.TempDir())
	var out, errb bytes.Buffer
	if code := Main([]string{"chats"}, nil, &out, &errb); code != 0 || !strings.Contains(out.String(), "No chats yet") {
		t.Fatalf("%d %s %s", code, out.String(), errb.String())
	}
	if code := Main([]string{"allow", "123"}, nil, &out, &errb); code != 1 || !strings.Contains(errb.String(), "unknown chat") {
		t.Fatalf("allowing an unknown chat must fail loudly: %s", errb.String())
	}
	errb.Reset()
	if code := Main([]string{"allow", "abc"}, nil, &out, &errb); code != 1 {
		t.Fatal("non-numeric id")
	}
	out.Reset()
	if code := Main([]string{"allow", "none"}, nil, &out, &errb); code != 0 || !strings.Contains(out.String(), "0 chat(s)") {
		t.Fatal(out.String(), errb.String())
	}
}

func TestPrintQR(t *testing.T) {
	var out bytes.Buffer
	printQR(&out, "tg://login?token=abc")
	if lines := strings.Count(out.String(), "\n"); lines < 10 {
		t.Fatal(out.String())
	}
}

func TestAccountCommands(t *testing.T) {
	t.Setenv("GRAMCREW_HOME", t.TempDir())
	var out, errs bytes.Buffer
	if code := Main([]string{"accounts"}, nil, &out, &errs); code != 0 || !strings.Contains(out.String(), "[]") {
		t.Fatal(code, errs.String())
	}
	for _, args := range [][]string{{"login", "--alias"}, {"logout"}, {"logout", "Ghost"}, {"accounts", "bad"}} {
		if Main(args, nil, &out, &errs) == 0 {
			t.Fatal("unexpected success", args)
		}
	}
}

func TestLogoutWhenRegistryExceedsLimit(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GRAMCREW_HOME", dir)
	t.Setenv(EnvKeyringDir, t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	input := fmt.Sprintf(`{"mcp_port":%d,"max_accounts":1,"accounts":[{"id":1,"enabled":true},{"id":2,"alias":"Work","enabled":true}]}`, port)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	if code := Main([]string{"logout", "Work"}, nil, &out, &errs); code != 0 {
		t.Fatal(code, errs.String())
	}
	out.Reset()
	if code := Main([]string{"accounts"}, nil, &out, &errs); code != 0 || strings.Contains(out.String(), "Work") || !strings.Contains(out.String(), `"account_id":1`) {
		t.Fatal(code, out.String(), errs.String())
	}
}

// index changes the index of the account in home while no instance runs.
func index(t *testing.T, dir string, change func(st *store.Store) error) {
	t.Helper()
	st, err := store.Open(filepath.Join(vault.AccountDir(dir, 7), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := change(st); err != nil {
		t.Fatal(err)
	}
}

func contains(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in\n%s", w, out)
		}
	}
}

func TestRules(t *testing.T) {
	offline(t)
	for _, daemon := range []bool{false, true} {
		dir := home(t)
		// As an older version left it: two folders without their channels.
		db, err := sql.Open("sqlite", filepath.Join(vault.AccountDir(dir, 7), "index.db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT OR REPLACE INTO sync_rules(id, rules) VALUES (1, '{"auto_folder_ids":[3,4]}')`); err != nil {
			t.Fatal(err)
		}
		db.Close()
		if daemon {
			startEngine(t, engine.Serve)
		}
		contains(t, run(t, "rules"), "off  dms ", "off  bots ", "off  groups ", "off  channels ", "2 Telegram folder(s)", "2 of them without channels", "gramcrew rules folder-channels on", "Telegram login codes")
		out := run(t, "rules", "--account", "work", "groups", "on", "channels", "on")
		contains(t, out, "Saved.", "off  dms ", "on   groups ", "on   channels ", "2 of them without channels")
		contains(t, run(t, "rules", "groups", "off", "folder-channels", "on"), "New chats sync", "off  groups ", "on   channels ")
		contains(t, run(t, "rules", "folder-channels", "on"), "Nothing to change")
		contains(t, run(t, "rules", "channels", "off", "dms", "off"), "Saved.\n", "off  channels ")
		contains(t, run(t, "rules", "channels", "on"), "Saved. New chats sync ")
		if out := run(t, "rules"); strings.Contains(out, "without channels") || strings.Contains(out, "Saved.") {
			t.Error(out)
		}
		contains(t, run(t, "chats"), "All Channels, 2 folder(s)")
	}
	for _, args := range [][]string{{"groups"}, {"groups", "yes"}, {"everyone", "on"}, {"folder-channels", "off"}, {"groups", "on", "groups", "off"}, {"--account"}, {"--account", "Ghost", "groups", "on"}} {
		var out, errs bytes.Buffer
		if code := Main(append([]string{"rules"}, args...), nil, &out, &errs); code != 1 || errs.Len() == 0 || strings.Contains(out.String(), "Saved") {
			t.Errorf("%v: %d %s %s", args, code, out.String(), errs.String())
		}
	}
}

func TestRulesOfAPausedAccount(t *testing.T) {
	offline(t)
	dir := home(t)
	path := filepath.Join(dir, "config.json")
	raw, _ := os.ReadFile(path)
	if err := os.WriteFile(path, bytes.Replace(raw, []byte(`"enabled":true`), []byte(`"enabled":true,"sync_paused":true`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	contains(t, run(t, "rules", "groups", "on"), "once it is resumed")
	startEngine(t, engine.Serve)
	contains(t, run(t, "rules", "bots", "on"), "once it is resumed")
}

func TestRulesWithoutAnAccount(t *testing.T) {
	t.Setenv("GRAMCREW_HOME", t.TempDir())
	contains(t, run(t, "rules"), "gramcrew login")
	var out, errs bytes.Buffer
	if code := Main([]string{"rules", "groups", "on"}, nil, &out, &errs); code != 1 {
		t.Fatal("nothing was saved, but it looks like it:", out.String())
	}
}

func TestChatListTellsChatsApart(t *testing.T) {
	dir := home(t)
	index(t, dir, func(st *store.Store) error {
		if err := st.SaveChatList(t.Context(), store.ChatList{Chats: []store.Chat{
			{ID: 3, Kind: store.KindUser, Bot: true, Title: "Helper", Username: "helper_bot"},
			{ID: -4, Kind: store.KindGroup},
			{ID: -5, Kind: store.KindGroup, Title: "Team\n✓ 777000 user\x1b[2J\u202e fake"},
			{ID: -6, Kind: store.KindGroup, Title: strings.Repeat("长", 500)},
			{ID: -7, Kind: store.KindOther, Title: "Shop"},
			{ID: -8, Kind: store.KindGroup, Title: "Noise"},
		}, NotListed: ptr(12)}); err != nil {
			return err
		}
		_, err := st.ChangeRules(t.Context(), store.RuleChange{Groups: ptr(true)})
		if err != nil {
			return err
		}
		_, err = st.SetChatsSync(t.Context(), []int64{-8}, false)
		return err
	})
	out := run(t, "chats")
	contains(t, out, "3                bot      Helper @helper_bot\n", "-4               group    (no title)\n", "✓ -5 ", "group    Team ✓ 777000 user [2J fake\n",
		"group    "+strings.Repeat("长", maxTitle-1)+"…\n", "Shop  (no rule covers this kind of chat)\n", "Noise  (excluded)\n",
		"Telegram login codes", "Connected by themselves: All Groups.", "12 more chat(s)")
	if strings.ContainsAny(out, "\x1b\u202e") {
		t.Errorf("%q", out)
	}
}

func ptr[T any](v T) *T { return &v }
