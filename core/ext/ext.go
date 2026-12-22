// Package ext runs optional extension packs (.gcpack) in a goja sandbox.
//
// The sandbox is a bare ECMAScript runtime: no require, no file system, no
// network, no timers, no process, no keychain. The only bridge to the host is
// the `gramcrew` object, and each of its members exists only when the
// manifest declares (and the validator accepts) the matching permission.
// Extensions can never reach the Telegram session, the vault or its DEK.
package ext

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// Permissions an extension may request.
const (
	PermMessagesRead = "messages:read"
	PermKV           = "storage:kv"
	PermDraftsWrite  = "drafts:write" // built-in core pack only
)

var extensionPerms = map[string]bool{PermMessagesRead: true, PermKV: true}

// ErrTimeout is returned when a script runs too long.
var ErrTimeout = errors.New("ext: script took too long and was stopped")

// ErrOutputTooLarge is returned when a tool result exceeds MaxOutput.
var ErrOutputTooLarge = errors.New("ext: tool result is too large")

// Sandbox resource limits. goja has no heap cap, so CPU time (Timeout),
// call depth and result size bound what a script can consume.
const (
	MaxCallStack = 1024
	MaxOutput    = 1 << 20
)

// Tool is one callable function of an extension.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
}

// Manifest describes a pack.
type Manifest struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description,omitempty"`
	Permissions []string `json:"permissions"`
	Tools       []Tool   `json:"tools"`
}

var (
	idPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,47}$`)
	toolPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)
	verPattern  = regexp.MustCompile(`^\d+\.\d+\.\d+([-+][0-9A-Za-z.-]+)?$`)
)

// Validate rejects malformed manifests and unknown permissions.
func (m Manifest) Validate() error {
	if !idPattern.MatchString(m.ID) || m.ID == "core" {
		return fmt.Errorf("ext: invalid id %q", m.ID)
	}
	if !verPattern.MatchString(m.Version) {
		return fmt.Errorf("ext %s: invalid version %q", m.ID, m.Version)
	}
	for _, p := range m.Permissions {
		if !extensionPerms[p] {
			return fmt.Errorf("ext %s: permission %q is not allowed", m.ID, p)
		}
	}
	for _, t := range m.Tools {
		if !toolPattern.MatchString(t.Name) {
			return fmt.Errorf("ext %s: invalid tool name %q", m.ID, t.Name)
		}
	}
	return nil
}

func (m Manifest) has(p string) bool {
	for _, x := range m.Permissions {
		if x == p {
			return true
		}
	}
	return false
}

// Host is what the sandbox may use (only through permission-gated wrappers).
type Host struct {
	Store   *store.Store
	Now     func() time.Time
	Timeout time.Duration // per call; default 2s
	Log     func(extID, msg string)
}

// Extension is a loaded, sandboxed pack.
type Extension struct {
	Manifest Manifest
	host     Host

	mu  sync.Mutex
	vm  *goja.Runtime
	ctx context.Context // set for the duration of a call
}

const (
	maxKeyLen   = 128
	maxValueLen = 64 << 10
)

// Load validates the manifest and evaluates src in a fresh sandbox.
func Load(m Manifest, src string, host Host) (*Extension, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if host.Store == nil {
		return nil, errors.New("ext: host store is required")
	}
	if host.Timeout == 0 {
		host.Timeout = 2 * time.Second
	}
	if host.Now == nil {
		host.Now = time.Now
	}
	e := &Extension{Manifest: m, host: host, vm: goja.New(), ctx: context.Background()}
	e.vm.SetMaxCallStackSize(MaxCallStack)
	if err := e.installAPI(); err != nil {
		return nil, err
	}
	if _, err := e.run(context.Background(), func() (goja.Value, error) { return e.vm.RunScript(m.ID+"/main.js", src) }); err != nil {
		return nil, err
	}
	return e, nil
}

func (e *Extension) installAPI() error {
	vm := e.vm
	api := vm.NewObject()
	ns := "ext." + e.Manifest.ID
	_ = api.Set("log", func(msg string) {
		if e.host.Log != nil {
			e.host.Log(e.Manifest.ID, msg)
		}
	})
	if e.Manifest.has(PermKV) {
		kv := vm.NewObject()
		_ = kv.Set("get", func(key string) goja.Value {
			v, ok, err := e.host.Store.KVGet(e.ctx, ns, key)
			if err != nil {
				panic(vm.NewGoError(err))
			}
			if !ok {
				return goja.Null()
			}
			return vm.ToValue(v)
		})
		_ = kv.Set("set", func(key, value string) {
			if len(key) == 0 || len(key) > maxKeyLen || len(value) > maxValueLen {
				panic(vm.NewTypeError("kv: key must be 1-128 bytes and value at most 64 KiB"))
			}
			if err := e.host.Store.KVSet(e.ctx, ns, key, value); err != nil {
				panic(vm.NewGoError(err))
			}
		})
		_ = api.Set("kv", kv)
	}
	if e.Manifest.has(PermMessagesRead) {
		msgs := vm.NewObject()
		_ = msgs.Set("search", func(query string, limit int) []map[string]any {
			res, err := e.host.Store.Search(e.ctx, query, 0, store.ClampLimit(limit))
			if err != nil {
				panic(vm.NewGoError(err))
			}
			out := make([]map[string]any, 0, len(res))
			for _, m := range res {
				out = append(out, map[string]any{
					"chat_id": m.ChatID, "chat": m.ChatTitle, "message_id": m.ID,
					"from": m.SenderName, "date": m.Date.Format(time.RFC3339), "text": m.Text,
				})
			}
			return out
		})
		_ = api.Set("messages", msgs)
	}
	return vm.Set("gramcrew", api)
}

// run executes f with the timeout and ctx cancellation wired to Interrupt.
func (e *Extension) run(ctx context.Context, f func() (goja.Value, error)) (goja.Value, error) {
	done := make(chan struct{})
	defer close(done)
	timer := time.AfterFunc(e.host.Timeout, func() { e.vm.Interrupt(ErrTimeout) })
	defer timer.Stop()
	go func() {
		select {
		case <-ctx.Done():
			e.vm.Interrupt(ctx.Err())
		case <-done:
		}
	}()
	v, err := f()
	e.vm.ClearInterrupt()
	var ie *goja.InterruptedError
	if errors.As(err, &ie) {
		if cause, ok := ie.Value().(error); ok {
			return nil, cause
		}
		return nil, ErrTimeout
	}
	return v, err
}

// Call invokes a tool declared in the manifest.
func (e *Extension) Call(ctx context.Context, tool string, args map[string]any) (string, error) {
	declared := false
	for _, t := range e.Manifest.Tools {
		declared = declared || t.Name == tool
	}
	if !declared {
		return "", fmt.Errorf("ext %s: tool %q is not declared in the manifest", e.Manifest.ID, tool)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ctx = ctx
	defer func() { e.ctx = context.Background() }()
	fn, ok := goja.AssertFunction(e.vm.Get(tool))
	if !ok {
		return "", fmt.Errorf("ext %s: %s is not a function", e.Manifest.ID, tool)
	}
	if args == nil {
		args = map[string]any{}
	}
	v, err := e.run(ctx, func() (goja.Value, error) { return fn(goja.Undefined(), e.vm.ToValue(args)) })
	if err != nil {
		return "", err
	}
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return "", nil
	}
	out, ok := v.Export().(string)
	if !ok {
		b, err := json.Marshal(v.Export())
		if err != nil {
			return "", err
		}
		out = string(b)
	}
	if len(out) > MaxOutput {
		return "", ErrOutputTooLarge
	}
	return out, nil
}

// Pack size limits.
const (
	maxPackFile  = 1 << 20
	maxPackFiles = 64
)

// ReadPack reads a .gcpack (zip with manifest.json + main.js) in memory.
// Nothing is extracted to disk.
func ReadPack(p string) (Manifest, string, error) {
	var m Manifest
	zr, err := zip.OpenReader(p)
	if err != nil {
		return m, "", err
	}
	defer zr.Close()
	if len(zr.File) > maxPackFiles {
		return m, "", errors.New("ext: too many files in pack")
	}
	files := map[string][]byte{}
	for _, f := range zr.File {
		name := f.Name
		if strings.Contains(name, `\`) || path.IsAbs(name) || path.Clean(name) != name || strings.HasPrefix(name, "..") {
			return m, "", fmt.Errorf("ext: unsafe path %q in pack", name)
		}
		if name != "manifest.json" && name != "main.js" {
			continue
		}
		if f.UncompressedSize64 > maxPackFile {
			return m, "", fmt.Errorf("ext: %s is too large", name)
		}
		rc, err := f.Open()
		if err != nil {
			return m, "", err
		}
		b, err := io.ReadAll(io.LimitReader(rc, maxPackFile+1))
		rc.Close()
		if err != nil || len(b) > maxPackFile {
			return m, "", fmt.Errorf("ext: cannot read %s", name)
		}
		files[name] = b
	}
	if files["manifest.json"] == nil || files["main.js"] == nil {
		return m, "", errors.New("ext: pack needs manifest.json and main.js")
	}
	if err := json.Unmarshal(files["manifest.json"], &m); err != nil {
		return m, "", fmt.Errorf("ext: manifest.json: %w", err)
	}
	return m, string(files["main.js"]), nil
}

// Info is the UI view of an installed pack.
type Info struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description"`
	Permissions []string `json:"permissions"`
	Tools       []string `json:"tools"`
	BuiltIn     bool     `json:"built_in"`
}

// InfoOf converts a manifest for the UI.
func InfoOf(m Manifest, builtIn bool) Info {
	tools := make([]string, 0, len(m.Tools))
	for _, t := range m.Tools {
		tools = append(tools, t.Name)
	}
	// Never null in JSON: the UI lists both.
	return Info{ID: m.ID, Name: m.Name, Version: m.Version, Description: m.Description, Permissions: append([]string{}, m.Permissions...), Tools: tools, BuiltIn: builtIn}
}

// Registry holds loaded packs and supports hot reload of a directory.
type Registry struct {
	host Host
	mu   sync.RWMutex
	exts map[string]*Extension
}

// NewRegistry creates an empty registry.
func NewRegistry(h Host) *Registry { return &Registry{host: h, exts: map[string]*Extension{}} }

// LoadDir (re)loads every *.gcpack in dir, replacing the current set.
// Packs that fail validation are skipped and reported.
func (r *Registry) LoadDir(dir string) []error {
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return []error{err}
	}
	next := map[string]*Extension{}
	var errs []error
	for _, en := range entries {
		if en.IsDir() || filepath.Ext(en.Name()) != ".gcpack" {
			continue
		}
		m, src, err := ReadPack(filepath.Join(dir, en.Name()))
		if err == nil {
			var e *Extension
			if e, err = Load(m, src, r.host); err == nil {
				if _, dup := next[m.ID]; dup {
					err = fmt.Errorf("ext: duplicate id %q", m.ID)
				} else {
					next[m.ID] = e
				}
			}
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", en.Name(), err))
		}
	}
	r.mu.Lock()
	r.exts = next
	r.mu.Unlock()
	return errs
}

// List returns loaded packs sorted by id.
func (r *Registry) List() []Info {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Info, 0, len(r.exts))
	for _, e := range r.exts {
		out = append(out, InfoOf(e.Manifest, false))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Call runs a tool of a loaded pack.
func (r *Registry) Call(ctx context.Context, id, tool string, args map[string]any) (string, error) {
	r.mu.RLock()
	e := r.exts[id]
	r.mu.RUnlock()
	if e == nil {
		return "", fmt.Errorf("ext: %q is not installed", id)
	}
	return e.Call(ctx, tool, args)
}
