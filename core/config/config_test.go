package config

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

const testHash = "0123456789abcdef0123456789abcdef"

func TestNoCredentialsIsAnErrorNotATestApp(t *testing.T) {
	c, err := Load(t.TempDir(), env(nil))
	if err != nil {
		t.Fatal("commands that use a running instance need the settings without credentials:", err)
	}
	if got, err := c.ResolveCredentials(); !errors.Is(err, ErrMissingCredentials) || got != (Credentials{}) {
		t.Fatalf("want ErrMissingCredentials, got %d (%s) %v", got.APIID, got.Source, err)
	}
	if c.APIID() != 0 || c.APIHash() != "" || c.CredentialSource() != "" {
		t.Fatalf("got %d (%s)", c.APIID(), c.CredentialSource())
	}
	if c.MCPPort() != DefaultMCPPort {
		t.Fatalf("port %d", c.MCPPort())
	}
	if len(c.MCPToken()) != 64 {
		t.Fatalf("bearer token must be generated (64 hex chars), got %q", c.MCPToken())
	}
}

// Apps built on the kernel inject their own credentials with -ldflags.
func TestBuildCredentialsResolve(t *testing.T) {
	BuildAPIID, BuildAPIHash = "111", testHash
	defer func() { BuildAPIID, BuildAPIHash = "", "" }()
	c, err := Load(t.TempDir(), env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.ResolveCredentials(); err != nil || got != (Credentials{111, testHash, SourceBuild}) {
		t.Fatalf("%d (%s) %v", got.APIID, got.Source, err)
	}
}

func TestSetCredentialsKeepsEverythingElse(t *testing.T) {
	c, dir := loadBody(t, desktopConfig)
	path := filepath.Join(dir, FileName)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	want := readJSON(t, dir)
	if err := c.SetCredentials(333, strings.ToUpper(testHash)); err != nil {
		t.Fatal(err)
	}
	want["api_id"], want["api_hash"] = float64(333), testHash
	if got := readJSON(t, dir); !reflect.DeepEqual(got, want) {
		t.Fatalf("other settings changed:\nwant %v\ngot  %v", want, got)
	}
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("config.json must be 0600: %v %v", err, info)
	}
	if got, err := c.ResolveCredentials(); err != nil || got != (Credentials{333, testHash, SourceFile}) {
		t.Fatalf("not in effect: %d (%s) %v", got.APIID, got.Source, err)
	}
}

func TestSetCredentialsRefusesBadValues(t *testing.T) {
	c, dir := loadBody(t, desktopConfig)
	before, _ := os.ReadFile(filepath.Join(dir, FileName))
	for _, bad := range []Credentials{{APIID: 0, APIHash: testHash}, {APIID: -1, APIHash: testHash}, {APIID: 5, APIHash: "short"},
		{APIID: 5, APIHash: strings.Repeat("g", 32)}, {APIID: 5, APIHash: testHash + "00"}, {APIID: 5}} {
		if err := c.SetCredentials(bad.APIID, bad.APIHash); err == nil {
			t.Fatalf("%+v must be refused", bad)
		}
	}
	for _, bad := range []string{"", "abc", "0", "-3", "1.5", "4294967297"} { // Telegram's api_id is an int32
		if _, err := ParseAPIID(bad); err == nil {
			t.Fatalf("api_id %q must be refused", bad)
		}
	}
	if after, _ := os.ReadFile(filepath.Join(dir, FileName)); !bytes.Equal(before, after) || c.APIID() != 222 {
		t.Fatal("a refused value changed the settings")
	}
}

func TestSetCredentialsDoesNotOverrideTheEnvironment(t *testing.T) {
	dir := t.TempDir()
	c, err := Load(dir, env(map[string]string{EnvAPIID: "9", EnvAPIHash: "fromenv"}))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetCredentials(333, testHash); err != nil {
		t.Fatal(err)
	}
	if c.APIID() != 9 || c.CredentialSource() != SourceEnv {
		t.Fatalf("%d (%s)", c.APIID(), c.CredentialSource())
	}
	if c, err = Load(dir, env(nil)); err != nil || c.APIID() != 333 {
		t.Fatal("not saved", err)
	}
}

// Open lets `config set-api` repair settings that Load refuses.
func TestOpenRepairsHalfACredential(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(`{"api_id":5,"mcp_token":"t"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Open(dir, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ResolveCredentials(); err == nil || errors.Is(err, ErrMissingCredentials) {
		t.Fatalf("half a credential is a mistake, not a missing one: %v", err)
	}
	if err := c.SetCredentials(333, testHash); err != nil {
		t.Fatal(err)
	}
	if c, err = Load(dir, env(nil)); err != nil || c.APIID() != 333 || c.MCPToken() != "t" {
		t.Fatal(err)
	}
}

func TestTokenPersistsAndFileIsPrivate(t *testing.T) {
	dir := t.TempDir()
	a, _ := Load(dir, env(nil))
	b, _ := Load(dir, env(nil))
	if a.MCPToken() != b.MCPToken() {
		t.Fatal("token must persist across loads")
	}
	info, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("config.json must be 0600: %v %v", err, info)
	}
}

func TestPrecedenceEnvOverFileOverBuild(t *testing.T) {
	dir := t.TempDir()
	BuildAPIID, BuildAPIHash = "111", "buildhash"
	defer func() { BuildAPIID, BuildAPIHash = "", "" }()

	c, _ := Load(dir, env(nil))
	if c.APIID() != 111 || c.CredentialSource() != SourceBuild {
		t.Fatalf("build: %d %s", c.APIID(), c.CredentialSource())
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(`{"api_id":222,"api_hash":"0123456789abcdef0123456789abcdef","mcp_token":"t"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _ = Load(dir, env(nil))
	if c.APIID() != 222 || c.CredentialSource() != SourceFile {
		t.Fatalf("file: %d %s", c.APIID(), c.CredentialSource())
	}
	c, _ = Load(dir, env(map[string]string{EnvAPIID: "99999", EnvAPIHash: "custom"}))
	if c.APIID() != 99999 || c.APIHash() != "custom" || c.CredentialSource() != SourceEnv {
		t.Fatalf("env: %d %s", c.APIID(), c.CredentialSource())
	}
	// Env values are never written to disk.
	_ = c.Save()
	raw, _ := os.ReadFile(filepath.Join(dir, FileName))
	if bytes.Contains(raw, []byte("custom")) || bytes.Contains(raw, []byte("buildhash")) {
		t.Fatalf("env/build credentials leaked into config.json: %s", raw)
	}
}

func TestInvalidInputIsLoud(t *testing.T) {
	if _, err := Load(t.TempDir(), env(map[string]string{EnvAPIID: "abc", EnvAPIHash: "x"})); err == nil {
		t.Fatal("non-numeric api id must fail")
	}
	if _, err := Load(t.TempDir(), env(map[string]string{EnvAPIID: "1"})); err == nil {
		t.Fatal("api id without hash must fail")
	}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, FileName), []byte("{not json"), 0o600)
	if _, err := Load(dir, env(nil)); err == nil {
		t.Fatal("corrupt config must fail")
	}
}

func TestOneSidedCredentialsAreLoud(t *testing.T) {
	for _, raw := range []string{`{"api_id":5,"mcp_token":"t"}`, `{"api_hash":"abc","mcp_token":"t"}`} {
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, FileName), []byte(raw), 0o600)
		if _, err := Load(dir, env(nil)); err == nil {
			t.Fatalf("%s: half a credential must not be ignored", raw)
		}
	}
	for _, b := range [][2]string{{"111", ""}, {"", "hash"}} {
		BuildAPIID, BuildAPIHash = b[0], b[1]
		_, err := Load(t.TempDir(), env(nil))
		BuildAPIID, BuildAPIHash = "", ""
		if err == nil {
			t.Fatalf("build %v: half a credential must fail", b)
		}
	}
}

// The first commands after an install may run at the same time (an AI app
// starting `mcp` while the user types); all must end up with one token.
func TestConcurrentFirstStartsAgreeOnTheToken(t *testing.T) {
	for range 20 {
		dir := t.TempDir()
		tokens := make(chan string, 8)
		var wg sync.WaitGroup
		for range cap(tokens) {
			wg.Go(func() {
				c, err := Load(dir, env(nil))
				if err != nil {
					t.Error(err)
					return
				}
				tokens <- c.MCPToken()
			})
		}
		wg.Wait()
		close(tokens)
		first := <-tokens
		for tok := range tokens {
			if tok != first {
				t.Fatal("two commands created different tokens")
			}
		}
	}
}

// A masked build-time hash is undone; a damaged one is refused, not
// taken for a missing one.
func TestMaskedBuildHash(t *testing.T) {
	defer func() { BuildAPIID, BuildAPIHashMasked = "", "" }()
	noEnv := func(string) string { return "" }
	BuildAPIID, BuildAPIHashMasked = "111", "0f0f0f.6e6d6c" // "abc" XOR 0f0f0f
	c, err := Load(t.TempDir(), noEnv)
	if err != nil || c.APIHash() != "abc" || c.CredentialSource() != SourceBuild {
		t.Fatal("masked hash not restored", err)
	}
	for _, bad := range []string{"zz.zz", "00", "00.", ".00", "00.0011"} {
		BuildAPIHashMasked = bad
		if _, err := Load(t.TempDir(), noEnv); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}
