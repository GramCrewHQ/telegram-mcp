package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/engine"
	"github.com/GramCrewHQ/telegram-mcp/core/mcp"
)

const testHash = "0123456789abcdef0123456789abcdef"

// withoutCredentials is home without api_id and api_hash.
func withoutCredentials(t *testing.T) (dir string) {
	t.Helper()
	dir = home(t)
	t.Setenv(config.EnvAPIID, "")
	t.Setenv(config.EnvAPIHash, "")
	settings := readSettings(t, dir)
	delete(settings, "api_id")
	delete(settings, "api_hash")
	raw, _ := json.Marshal(settings)
	if err := os.WriteFile(filepath.Join(dir, config.FileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func readSettings(t *testing.T, dir string) (m map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, config.FileName))
	if err != nil || json.Unmarshal(raw, &m) != nil {
		t.Fatal(err)
	}
	return m
}

func wantGuide(t *testing.T, what, text string) {
	t.Helper()
	for _, want := range []string{"1. Use the GramCrew desktop app", "2. Use GramCrew Cloud", "3. Use the CLI on its own",
		"https://app.gramcrew.com", "https://mcp.gramcrew.com/mcp", "OAuth", "no Telegram API keys needed", "your own Telegram API credentials",
		"https://gramcrew.com", "https://my.telegram.org", "API development tools",
		"gramcrew config set-api --id", config.EnvAPIID, config.EnvAPIHash} {
		if !strings.Contains(text, want) {
			t.Fatalf("%s: no %q in:\n%s", what, want, text)
		}
	}
}

func TestCredentialsGuideIsTechnical(t *testing.T) {
	for _, phrase := range []string{"$", "/mo", "free", "tier", "discount", "pricing", "upgrade", "buy now", "limited time", "subscribe", "save up to", "—"} {
		if strings.Contains(strings.ToLower(credentialsGuide), phrase) {
			t.Errorf("unexpected %q in credentials guide", phrase)
		}
	}
}

func TestMissingCredentialsShowAllThreeOptions(t *testing.T) {
	dialed := offline(t)
	dir := withoutCredentials(t)
	for _, args := range [][]string{{"login"}, {"login", "--alias", "Work"}, {"serve"}} {
		var out, errs bytes.Buffer
		if code := Main(args, nil, &out, &errs); code != 1 || out.Len() != 0 {
			t.Fatal(args, code, out.String(), errs.String())
		}
		wantGuide(t, args[0], errs.String())
	}

	// `mcp` answers the AI app, and says it once on stderr for its log.
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}` + "\n" + `{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n")
	var out, errs bytes.Buffer
	if code := Main([]string{"mcp"}, in, &out, &errs); code != 0 {
		t.Fatal(code, errs.String())
	}
	var reply struct{ Error struct{ Message string } }
	dec := json.NewDecoder(&out)
	for range 2 {
		if err := dec.Decode(&reply); err != nil {
			t.Fatal(err)
		}
		wantGuide(t, "mcp reply", reply.Error.Message)
	}
	wantGuide(t, "mcp stderr", errs.String())
	if n := strings.Count(errs.String(), "https://gramcrew.com"); n != 1 {
		t.Fatalf("the guide was printed %d times", n)
	}
	if dialed() != 0 {
		t.Fatal("connected without credentials")
	}

	// Commands that only read local data keep working, and so does removal.
	run(t, "status")
	run(t, "chats")
	run(t, "allow", "1")
	if out := run(t, "logout", "Work"); !strings.Contains(out, `"telegram_signed_out":false`) {
		t.Fatal(out)
	}
	if list := readSettings(t, dir)["accounts"].([]any); len(list) != 0 {
		t.Fatal(list)
	}
}

// The desktop app has its own credentials; commands that go through it need none.
func TestARunningInstanceNeedsNoLocalCredentials(t *testing.T) {
	dialed := offline(t)
	withoutCredentials(t)
	t.Setenv(config.EnvAPIID, "1")
	t.Setenv(config.EnvAPIHash, testHash)
	startEngine(t, engine.Serve)
	t.Setenv(config.EnvAPIID, "")
	t.Setenv(config.EnvAPIHash, "")

	for _, args := range [][]string{{"status"}, {"accounts"}, {"chats"}, {"allow", "1"}, {"activity"}} {
		run(t, args...)
	}
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_connected_chats","arguments":{}}}` + "\n")
	var out, errs bytes.Buffer
	if code := Main([]string{"mcp"}, in, &out, &errs); code != 0 || !strings.Contains(out.String(), "Alice") || errs.Len() != 0 {
		t.Fatal(code, out.String(), errs.String())
	}
	if code := Main([]string{"login"}, nil, &out, &errs); code != 1 || !strings.Contains(errs.String(), "another GramCrew instance is running") {
		t.Fatal(code, errs.String())
	}
	if dialed() != 1 {
		t.Fatalf("%d connections", dialed())
	}
}

func TestConfigSetAPI(t *testing.T) {
	offline(t)
	dir := withoutCredentials(t)
	path := filepath.Join(dir, config.FileName)
	settings := readSettings(t, dir)
	settings["update_channel"] = "nightly" // belongs to the desktop app
	raw, _ := json.Marshal(settings)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--id", "abc", "--hash", "short"}, {"--id", "5", "--hash", "short"}, {"--id", "abc", "--hash", testHash}, {"--id", "0", "--hash", testHash},
		{"--id", "5"}, {"--hash", testHash}, {"--id", "5", "--hash", testHash, "extra"}, {"--bogus"}, {}, // no terminal to ask on
	} {
		var out, errs bytes.Buffer
		if code := Main(append([]string{"config", "set-api"}, args...), strings.NewReader(""), &out, &errs); code != 1 || errs.Len() == 0 || strings.Contains(errs.String(), testHash) {
			t.Fatal(args, code, out.String(), errs.String())
		}
		if after, _ := os.ReadFile(path); !bytes.Equal(raw, after) {
			t.Fatalf("%v changed config.json", args)
		}
	}
	for _, args := range [][]string{{"config"}, {"config", "bogus"}} {
		if code := Main(args, nil, io.Discard, io.Discard); code != 2 {
			t.Fatal(args, code)
		}
	}

	if out := run(t, "config", "set-api", "--id", "12345", "--hash", testHash); !strings.Contains(out, "Saved") || strings.Contains(out, testHash) || strings.Contains(out, "take precedence") {
		t.Fatal(out)
	}
	settings["api_id"], settings["api_hash"] = float64(12345), testHash
	got := readSettings(t, dir)
	if a := got["accounts"].([]any); len(a) != 1 || a[0].(map[string]any)["alias"] != "Work" {
		t.Fatal(a)
	}
	delete(got, "accounts") // rewritten with every field spelled out
	delete(settings, "accounts")
	if !reflect.DeepEqual(got, settings) {
		t.Fatalf("want %v\ngot  %v", settings, got)
	}
	h := newHost(hostPatience) // `mcp` works now
	defer h.stop()
	if _, err := h.resolve(t.Context()); err != nil {
		t.Fatal(err)
	}

	t.Setenv(config.EnvAPIID, "1")
	t.Setenv(config.EnvAPIHash, "x")
	h.stop()
	if out := run(t, "config", "set-api", "--id=6", "--hash="+testHash); !strings.Contains(out, "take precedence") {
		t.Fatal(out)
	}
}

// A running instance keeps the settings in memory and would undo the change.
func TestConfigSetAPIRefusesNextToARunningInstance(t *testing.T) {
	offline(t)
	dir := home(t)
	before := readSettings(t, dir)
	set := []string{"config", "set-api", "--id", "5", "--hash", testHash}
	refused := func(want string) {
		t.Helper()
		var errs bytes.Buffer
		if code := Main(set, nil, io.Discard, &errs); code != 1 || !strings.Contains(errs.String(), want) {
			t.Fatal(code, errs.String())
		}
		if !reflect.DeepEqual(before, readSettings(t, dir)) {
			t.Fatal("config.json changed")
		}
	}
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := mcp.Listen(cfg.MCPPort()) // an app version that knows no lock
	if err != nil {
		t.Fatal(err)
	}
	refused("port is already in use")
	_ = ln.Close()
	startEngine(t, engine.Serve)
	refused("another GramCrew instance is running")
}

func TestConfigSetAPIRepairsHalfACredential(t *testing.T) {
	dir := withoutCredentials(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0") // a fixed port may be taken by a connection of another program
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	if err := os.WriteFile(filepath.Join(dir, config.FileName), fmt.Appendf(nil, `{"api_id":5,"mcp_token":"tok","mcp_port":%d}`, port), 0o600); err != nil {
		t.Fatal(err)
	}
	run(t, "config", "set-api", "--id", "7", "--hash", testHash)
	if cfg, err := loadConfig(); err != nil || cfg.APIID() != 7 {
		t.Fatal(err)
	}
}

func TestAskCredentialsRepeatsAQuestionUntilItFits(t *testing.T) {
	var out bytes.Buffer
	secrets := []string{"short", testHash}
	secret := func() (string, error) {
		if len(secrets) == 0 {
			return "", io.EOF
		}
		s := secrets[0]
		secrets = secrets[1:]
		return s, nil
	}
	id, hash, err := askCredentials(strings.NewReader("abc\n 12345 \n"), &out, secret)
	if err != nil || id != 12345 || hash != testHash {
		t.Fatal(id, err)
	}
	if s := out.String(); strings.Count(s, "api_id:") != 2 || strings.Count(s, "api_hash (hidden):") != 2 || strings.Contains(s, testHash) || !strings.Contains(s, "https://my.telegram.org") {
		t.Fatal(s)
	}
	for _, in := range []string{"", "12345\n"} {
		if _, _, err := askCredentials(strings.NewReader(in), io.Discard, secret); !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
			t.Fatal("input that ends early must fail:", err)
		}
	}
}
