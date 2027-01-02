// Package config loads GramCrew settings.
//
// Telegram app credentials (api_id / api_hash) resolve in this order:
// environment (GRAMCREW_TELEGRAM_API_ID / GRAMCREW_TELEGRAM_API_HASH) >
// ~/.gramcrew/config.json > values injected at build time via -ldflags by
// apps built on this package. Without any of them ResolveCredentials returns
// ErrMissingCredentials. Only SetCredentials writes them to config.json.
package config

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/filelock"
	"github.com/GramCrewHQ/telegram-mcp/core/netproxy"
	"github.com/GramCrewHQ/telegram-mcp/core/vault"
)

// Version is the version, set at build time with
// -ldflags "-X github.com/GramCrewHQ/telegram-mcp/core/config.Version=0.1.0".
var Version = "0.7.0-dev"

// Environment variables.
const (
	EnvAPIID   = "GRAMCREW_TELEGRAM_API_ID"
	EnvAPIHash = "GRAMCREW_TELEGRAM_API_HASH"
	EnvHome    = "GRAMCREW_HOME"
)

// FileName is the config file inside the data dir.
const FileName = "config.json"

// DefaultMCPPort is the local MCP endpoint port.
const DefaultMCPPort = 47821

// Credential sources.
const (
	SourceEnv   = "env"
	SourceFile  = "file"
	SourceBuild = "build"
)

// ErrMissingCredentials: no api_id and api_hash are configured anywhere.
var ErrMissingCredentials = errors.New("no Telegram app credentials (api_id and api_hash) are set")

// Credentials identify the app to Telegram.
type Credentials struct {
	APIID   int
	APIHash string
	Source  string // SourceEnv, SourceFile or SourceBuild
}

// Build-time credentials for apps built on this package. The gramcrew CLI is
// released without any. Set with:
//
//	-ldflags "-X github.com/GramCrewHQ/telegram-mcp/core/config.BuildAPIID=... -X ...BuildAPIHash=..."
var (
	BuildAPIID   string
	BuildAPIHash string
	// BuildAPIHashMasked is the hash as release builds carry it: "mask.data"
	// in hex: a random mask and the hash XORed with it. It keeps the hash out of
	// `strings`, nothing more: anyone with the app can work it out. It wins
	// over BuildAPIHash.
	BuildAPIHashMasked string
)

// buildHash returns the build-time api hash ("" if there is none).
func buildHash() (string, error) {
	if BuildAPIHashMasked == "" {
		return BuildAPIHash, nil
	}
	m, d, _ := strings.Cut(BuildAPIHashMasked, ".")
	mask, err1 := hex.DecodeString(m)
	data, err2 := hex.DecodeString(d)
	if err1 != nil || err2 != nil || len(data) == 0 || len(mask) != len(data) {
		return "", errors.New("config: build-time api hash is damaged")
	}
	subtle.XORBytes(data, data, mask)
	return string(data), nil
}

// file holds the settings the kernel owns. Everything else in config.json
// belongs to the app built on top of it and is kept as it is (see extra).
type file struct {
	APIID       int       `json:"api_id,omitempty"`
	APIHash     string    `json:"api_hash,omitempty"`
	MCPPort     int       `json:"mcp_port,omitempty"`
	MCPToken    string    `json:"mcp_token"`
	Accounts    []Account `json:"accounts"`
	MaxAccounts int       `json:"max_accounts,omitempty"`
	HistoryDays int       `json:"history_days,omitempty"`

	FilterSecrets       *bool `json:"filter_secrets,omitempty"` // nil: on, see Filters
	FilterUnsafeContent *bool `json:"filter_unsafe_content,omitempty"`
	FilterKeys          *bool `json:"filter_keys,omitempty"` // nil: as filter_secrets, see safety.Kinds
	FilterWallets       *bool `json:"filter_wallets,omitempty"`
	FilterPasswords     *bool `json:"filter_passwords,omitempty"`
	FilterCodes         *bool `json:"filter_codes,omitempty"`
	FilterBank          *bool `json:"filter_bank,omitempty"`
	FilterIDs           *bool `json:"filter_ids,omitempty"`
	OpenAttachments     *bool `json:"open_attachments,omitempty"`
	TokenSaver          *bool `json:"token_saver,omitempty"` // nil: on, see TokenSaver

	Proxy *netproxy.Settings `json:"proxy,omitempty"` // nil: automatic

	extra map[string]json.RawMessage
}

// kernelKeys are the JSON names in file.
var kernelKeys = func() map[string]bool {
	keys := map[string]bool{}
	for f := range reflect.TypeFor[file]().Fields() {
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" {
			keys[name] = true
		}
	}
	return keys
}()

func (f *file) UnmarshalJSON(raw []byte) error {
	type plain file // without this method
	p := plain(*f)
	if err := json.Unmarshal(raw, &p); err != nil {
		return err
	}
	all := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &all); err != nil {
		return err
	}
	for k := range all {
		if kernelKeys[strings.ToLower(k)] { // encoding/json ignores case too
			delete(all, k)
		}
	}
	p.extra = all
	*f = file(p)
	return nil
}

func (f file) MarshalJSON() ([]byte, error) {
	type plain file
	raw, err := json.Marshal(plain(f))
	if err != nil {
		return nil, err
	}
	all := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	for k, v := range f.extra {
		all[k] = v
	}
	return json.Marshal(all)
}

// Config is the effective configuration.
type Config struct {
	dir    string
	getenv func(string) string

	env FilterOverrides // set by the environment

	mu             sync.Mutex
	flags          FilterOverrides // set by OverrideFilters
	envTokenSaver  *bool           // set by the environment
	flagTokenSaver *bool           // set by OverrideTokenSaver

	envOpenAttachments, flagOpenAttachments *bool // as above

	f     file
	creds Credentials // zero while none are set
}

// DefaultDir returns $GRAMCREW_HOME or ~/.gramcrew.
func DefaultDir(getenv func(string) string) (string, error) {
	if d := getenv(EnvHome); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".gramcrew"), nil
}

// Load reads dir/config.json (creating it with a fresh MCP token if needed)
// and the credentials. Having none is not an error here, because a command
// that uses a running instance needs none; malformed ones are.
func Load(dir string, getenv func(string) string) (*Config, error) {
	c, err := Open(dir, getenv)
	if err != nil {
		return nil, err
	}
	if c.creds, err = c.resolve(); err != nil && !errors.Is(err, ErrMissingCredentials) {
		return nil, err
	}
	return c, nil
}

// Open is Load without looking at the credentials, for replacing them with
// SetCredentials even if the current ones are malformed.
func Open(dir string, getenv func(string) string) (*Config, error) {
	env, err := filtersFromEnv(getenv)
	if err != nil {
		return nil, err
	}
	saver, err := switchFromEnv(getenv, EnvTokenSaver)
	if err != nil {
		return nil, err
	}
	open, err := switchFromEnv(getenv, EnvOpenAttachments)
	if err != nil {
		return nil, err
	}
	c := &Config{dir: dir, getenv: getenv, env: env, envTokenSaver: saver, envOpenAttachments: open, f: file{Accounts: []Account{}}}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := c.read(); err != nil {
		return nil, err
	}
	if c.f.MCPToken == "" {
		if err := c.createToken(); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// ResolveCredentials returns the effective credentials, or
// ErrMissingCredentials.
func (c *Config) ResolveCredentials() (Credentials, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.resolve()
}

func (c *Config) resolve() (Credentials, error) {
	envID, envHash := c.getenv(EnvAPIID), c.getenv(EnvAPIHash)
	switch {
	case envID != "" || envHash != "":
		if envID == "" || envHash == "" {
			return Credentials{}, fmt.Errorf("config: set both %s and %s", EnvAPIID, EnvAPIHash)
		}
		id, err := ParseAPIID(envID)
		if err != nil {
			return Credentials{}, fmt.Errorf("config: %s: %w", EnvAPIID, err)
		}
		return Credentials{id, envHash, SourceEnv}, nil
	case c.f.APIID != 0 || c.f.APIHash != "":
		if c.f.APIID <= 0 || c.f.APIHash == "" {
			return Credentials{}, fmt.Errorf("config: set both api_id and api_hash in %s", filepath.Join(c.dir, FileName))
		}
		return Credentials{c.f.APIID, c.f.APIHash, SourceFile}, nil
	case BuildAPIID != "" || BuildAPIHash != "" || BuildAPIHashMasked != "":
		hash, err := buildHash()
		if err != nil {
			return Credentials{}, err
		}
		if BuildAPIID == "" || hash == "" {
			return Credentials{}, errors.New("config: build-time api id and hash must be set together")
		}
		id, err := ParseAPIID(BuildAPIID)
		if err != nil {
			return Credentials{}, fmt.Errorf("config: build-time: %w", err)
		}
		return Credentials{id, hash, SourceBuild}, nil
	}
	return Credentials{}, ErrMissingCredentials
}

// ParseAPIID reads an api_id, which Telegram defines as a positive int32.
func ParseAPIID(s string) (int, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(s), 10, 32)
	if err != nil || id <= 0 {
		return 0, errors.New("api_id must be a positive number")
	}
	return int(id), nil
}

// ParseAPIHash checks an api_hash and returns it in lower case.
func ParseAPIHash(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if raw, err := hex.DecodeString(s); err != nil || len(raw) != 16 {
		return "", errors.New("api_hash must be 32 hexadecimal characters") // without the value: it is a secret
	}
	return s, nil
}

// SetCredentials saves the user's own credentials in config.json. Those in
// the environment still win.
func (c *Config) SetCredentials(id int, hash string) error {
	id, err := ParseAPIID(strconv.Itoa(id))
	if err != nil {
		return err
	}
	if hash, err = ParseAPIHash(hash); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.setLocked(func(f *file) { f.APIID, f.APIHash = id, hash }); err != nil {
		return err
	}
	c.creds, _ = c.resolve()
	return nil
}

func (c *Config) read() error {
	path := filepath.Join(c.dir, FileName)
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err == nil {
		if err := json.Unmarshal(raw, &c.f); err != nil {
			return fmt.Errorf("config: %s is not valid JSON: %w", path, err)
		}
	}
	return validateAccounts(c.f.Accounts, c.f.MaxAccounts)
}

// createToken saves the first MCP token. Several first commands may run at
// once, so one creates it and the others read it.
func (c *Config) createToken() error {
	f, err := os.OpenFile(filepath.Join(c.dir, "config.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close() // releases the lock
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		ok, err := filelock.Try(f, true)
		if err != nil {
			return fmt.Errorf("config: could not lock %s: %w", c.dir, err)
		}
		if ok {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("config: another program keeps %s locked", c.dir)
		}
	}
	if err := c.read(); err != nil || c.f.MCPToken != "" {
		return err
	}
	if c.f.MCPToken, err = newToken(rand.Reader); err != nil {
		return err
	}
	return c.saveLocked()
}

// Reload reads config.json again. Another GramCrew program may have changed
// it before this one took over the data dir.
func (c *Config) Reload() error {
	c.mu.Lock() // before reading, or a setting saved meanwhile would be undone
	defer c.mu.Unlock()
	fresh, err := Load(c.dir, c.getenv)
	if err != nil {
		return err
	}
	c.f, c.creds = fresh.f, fresh.creds
	return nil
}

func newToken(r io.Reader) (string, error) {
	b := make([]byte, 32)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Dir is the data directory.
func (c *Config) Dir() string { return c.dir }

// Getenv reads the environment this configuration was loaded with.
func (c *Config) Getenv(name string) string { return c.getenv(name) }

// APIID returns the effective api_id, 0 if there is none.
func (c *Config) APIID() int { c.mu.Lock(); defer c.mu.Unlock(); return c.creds.APIID }

// APIHash returns the effective api_hash, "" if there is none.
func (c *Config) APIHash() string { c.mu.Lock(); defer c.mu.Unlock(); return c.creds.APIHash }

// CredentialSource is env, file or build, "" if there are no credentials.
func (c *Config) CredentialSource() string { c.mu.Lock(); defer c.mu.Unlock(); return c.creds.Source }

// MCPPort returns the local MCP port.
func (c *Config) MCPPort() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.f.MCPPort == 0 {
		return DefaultMCPPort
	}
	return c.f.MCPPort
}

// MCPToken returns the local bearer token.
func (c *Config) MCPToken() string { c.mu.Lock(); defer c.mu.Unlock(); return c.f.MCPToken }

// Extra decodes a setting owned by the app built on the kernel into v. It
// reports whether the key is set; err says that its value has another type.
func (c *Config) Extra(key string, v any) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	raw, ok := c.f.extra[key]
	if !ok {
		return false, nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return true, fmt.Errorf("config: %s: %w", key, err)
	}
	return true, nil
}

// SetExtra saves settings owned by the app built on the kernel, all in one
// write; a nil value removes its key. The kernel's own keys are refused.
func (c *Config) SetExtra(values map[string]any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	extra := maps.Clone(c.f.extra)
	if extra == nil {
		extra = map[string]json.RawMessage{}
	}
	for k, v := range values {
		if k == "" || kernelKeys[strings.ToLower(k)] {
			return fmt.Errorf("config: %q is not an app setting", k)
		}
		if v == nil {
			delete(extra, k)
			continue
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("config: %s: %w", k, err)
		}
		extra[k] = raw
	}
	return c.setLocked(func(f *file) { f.extra = extra })
}

// HistoryChoices are the look-back windows offered for a chat's first sync.
var HistoryChoices = []int{7, 14, 30}

// DefaultHistoryDays is the first-sync look-back unless the user picks another.
const DefaultHistoryDays = 7

// HistoryDays is how many days the first sync of a chat goes back.
func (c *Config) HistoryDays() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, d := range HistoryChoices {
		if c.f.HistoryDays == d {
			return d
		}
	}
	return DefaultHistoryDays
}

// SetHistoryDays saves the look-back; only HistoryChoices are accepted.
func (c *Config) SetHistoryDays(days int) error {
	ok := false
	for _, d := range HistoryChoices {
		ok = ok || d == days
	}
	if !ok {
		return fmt.Errorf("config: history must be one of %v days, got %d", HistoryChoices, days)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.setLocked(func(f *file) { f.HistoryDays = days })
}

// Proxy is how the user wants to connect. It holds no password.
func (c *Config) Proxy() netproxy.Settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.f.Proxy == nil {
		return netproxy.Settings{Mode: netproxy.Auto}
	}
	return *c.f.Proxy
}

// SetProxy saves how to connect; engine.SetProxy also keeps the password.
func (c *Config) SetProxy(s netproxy.Settings) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.setLocked(func(f *file) { f.Proxy = &s })
}

// Save persists the file-backed settings.
func (c *Config) Save() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.saveLocked()
}

func (c *Config) saveLocked() error { return c.write(c.f) }

// setLocked applies change to a copy and keeps it only once it is on disk:
// a setting that couldn't be saved doesn't take effect either.
func (c *Config) setLocked(change func(f *file)) error {
	next := c.f
	change(&next)
	if err := c.write(next); err != nil {
		return err
	}
	c.f = next
	return nil
}

func (c *Config) write(f file) error {
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return vault.WriteFileAtomic(filepath.Join(c.dir, FileName), append(b, '\n'), 0o600)
}
