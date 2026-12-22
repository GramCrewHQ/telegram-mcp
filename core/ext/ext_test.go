package ext

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

func newStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "i.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func manifest(id string, perms ...string) Manifest {
	return Manifest{ID: id, Name: id, Version: "1.0.0", Permissions: perms, Tools: []Tool{{Name: "run", Description: "d"}}}
}

func load(t *testing.T, st *store.Store, m Manifest, src string) *Extension {
	t.Helper()
	e, err := Load(m, src, Host{Store: st, Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestManifestValidation(t *testing.T) {
	bad := []Manifest{
		{ID: "", Version: "1.0.0"},
		{ID: "Bad ID", Version: "1.0.0"},
		{ID: "x", Version: "1.0.0", Permissions: []string{"keychain:read"}},
		{ID: "x", Version: "1.0.0", Permissions: []string{"fs:write"}},
		{ID: "x", Version: "1.0.0", Tools: []Tool{{Name: "Bad-Name!"}}},
		{ID: "core", Version: "1.0.0"}, // reserved
	}
	for _, m := range bad {
		if err := m.Validate(); err == nil {
			t.Errorf("accepted %+v", m)
		}
	}
	if err := manifest("acme.notes", PermKV, PermMessagesRead).Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestSandboxHasNoHostPrimitives(t *testing.T) {
	st := newStore(t)
	e := load(t, st, manifest("probe", PermKV, PermMessagesRead), `
		function run(args) {
			var found = [];
			var names = ["require","process","os","fs","Deno","Bun","fetch","XMLHttpRequest","keychain","vault","exec","importScripts","setTimeout"];
			for (var i = 0; i < names.length; i++) {
				if (typeof globalThis[names[i]] !== "undefined") found.push(names[i]);
			}
			var g = Object.keys(gramcrew).sort();
			return JSON.stringify({found: found, api: g, hasVault: typeof gramcrew.vault, hasKeychain: typeof gramcrew.keychain});
		}`)
	out, err := e.Call(context.Background(), "run", nil)
	if err != nil {
		t.Fatal(err)
	}
	var r struct {
		Found       []string `json:"found"`
		API         []string `json:"api"`
		HasVault    string   `json:"hasVault"`
		HasKeychain string   `json:"hasKeychain"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(out)
	}
	if len(r.Found) != 0 || r.HasVault != "undefined" || r.HasKeychain != "undefined" {
		t.Fatalf("host primitives exposed: %+v", r)
	}
	if strings.Join(r.API, ",") != "kv,log,messages" {
		t.Fatalf("api surface = %v", r.API)
	}
}

func TestPermissionsGateAPI(t *testing.T) {
	st := newStore(t)
	m := manifest("nokv")
	m.Tools = append(m.Tools, Tool{Name: "try_require"})
	e := load(t, st, m, `
		function run() { return typeof gramcrew.kv + "," + typeof gramcrew.messages; }
		function try_require() { return require("fs"); }`)
	out, err := e.Call(context.Background(), "run", nil)
	if err != nil || out != "undefined,undefined" {
		t.Fatalf("ungranted APIs visible: %q %v", out, err)
	}
	if _, err := e.Call(context.Background(), "try_require", nil); err == nil || !strings.Contains(err.Error(), "require") {
		t.Fatalf("require must be a ReferenceError, got %v", err)
	}
}

func TestKVIsNamespacedPerExtension(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	_ = st.KVSet(ctx, "ext.victim", "token", "secret")
	_ = st.KVSet(ctx, "core", "x", "secret")
	e := load(t, st, manifest("attacker", PermKV), `
		function run() {
			gramcrew.kv.set("mine", "1");
			return [gramcrew.kv.get("token"), gramcrew.kv.get("../ext.victim/token"), gramcrew.kv.get("mine")].join("|");
		}`)
	out, err := e.Call(ctx, "run", nil)
	if err != nil {
		t.Fatal(err)
	}
	if out != "||1" {
		t.Fatalf("namespace escape: %q", out)
	}
	if v, ok, _ := st.KVGet(ctx, "ext.attacker", "mine"); !ok || v != "1" {
		t.Fatal("own namespace not used")
	}
}

func TestMessagesSearchStaysInAllowlist(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	_ = st.UpsertChats(ctx, []store.Chat{{ID: 1, Kind: store.KindUser, Title: "A"}, {ID: 2, Kind: store.KindUser, Title: "B"}})
	_ = st.SetSelected(ctx, []int64{1})
	_, _ = st.InsertMessages(ctx, []store.Message{{ChatID: 1, ID: 1, Date: time.Now(), Text: "invoice <b>"}})
	e := load(t, st, manifest("reader", PermMessagesRead), `
		function run(args) { var r = gramcrew.messages.search(args.q, 999); return r.length + ":" + r[0].chat_id + ":" + r[0].text; }`)
	out, err := e.Call(ctx, "run", map[string]any{"q": "invoice"})
	if err != nil {
		t.Fatal(err)
	}
	if out != "1:1:invoice <b>" {
		t.Fatalf("%q", out)
	}
}

func TestRunawayScriptIsInterrupted(t *testing.T) {
	st := newStore(t)
	e, err := Load(manifest("loop"), `function run() { while (true) {} }`, Host{Store: st, Now: time.Now, Timeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = e.Call(context.Background(), "run", nil)
	if !errors.Is(err, ErrTimeout) || time.Since(start) > 2*time.Second {
		t.Fatalf("err=%v after %v", err, time.Since(start))
	}
	// Top-level code is bounded too.
	if _, err := Load(manifest("loop2"), `while (true) {}`, Host{Store: st, Now: time.Now, Timeout: 100 * time.Millisecond}); !errors.Is(err, ErrTimeout) {
		t.Fatalf("top-level loop: %v", err)
	}
}

func TestUndeclaredToolCannotBeCalled(t *testing.T) {
	st := newStore(t)
	e := load(t, st, manifest("x"), `function run(){return "ok"} function secret(){return "no"}`)
	if _, err := e.Call(context.Background(), "secret", nil); err == nil {
		t.Fatal("only manifest tools are callable")
	}
}

func buildPack(t *testing.T, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, _ := zw.Create(name)
		_, _ = w.Write([]byte(body))
	}
	_ = zw.Close()
	p := filepath.Join(t.TempDir(), "x.gcpack")
	_ = os.WriteFile(p, buf.Bytes(), 0o600)
	return p
}

func TestGcpackLoadingAndRegistry(t *testing.T) {
	st := newStore(t)
	mf, _ := json.Marshal(manifest("acme.hello", PermKV))
	dir := t.TempDir()
	good := buildPack(t, map[string]string{"manifest.json": string(mf), "main.js": `function run(a){ return "hello " + a.name; }`})
	_ = os.Rename(good, filepath.Join(dir, "hello.gcpack"))
	badPerm, _ := json.Marshal(manifest("acme.evil", "keychain:read"))
	evil := buildPack(t, map[string]string{"manifest.json": string(badPerm), "main.js": `function run(){}`})
	_ = os.Rename(evil, filepath.Join(dir, "evil.gcpack"))
	_ = os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("ignored"), 0o600)

	reg := NewRegistry(Host{Store: st, Now: time.Now})
	errs := reg.LoadDir(dir)
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "keychain:read") {
		t.Fatalf("want 1 permission error, got %v", errs)
	}
	list := reg.List()
	if len(list) != 1 || list[0].ID != "acme.hello" {
		t.Fatalf("%+v", list)
	}
	out, err := reg.Call(context.Background(), "acme.hello", "run", map[string]any{"name": "Ann"})
	if err != nil || out != "hello Ann" {
		t.Fatalf("%q %v", out, err)
	}
	// Hot reload: remove the pack and reload.
	_ = os.Remove(filepath.Join(dir, "hello.gcpack"))
	reg.LoadDir(dir)
	if len(reg.List()) != 0 {
		t.Fatal("removed pack still loaded")
	}

	if _, _, err := ReadPack(buildPack(t, map[string]string{"main.js": "x"})); err == nil {
		t.Fatal("missing manifest must fail")
	}
	if _, _, err := ReadPack(buildPack(t, map[string]string{"manifest.json": string(mf), "main.js": "x", "../escape.js": "x"})); err == nil {
		t.Fatal("path traversal entries must fail")
	}
}

func TestDeepRecursionAndHugeOutputAreRefused(t *testing.T) {
	st := newStore(t)
	e := load(t, st, manifest("deep"), `function run() { function f(n) { return f(n + 1) + 1 } return f(0) }`)
	if _, err := e.Call(context.Background(), "run", nil); err == nil {
		t.Fatal("unbounded recursion must fail")
	}
	e = load(t, st, manifest("huge"), `function run() { return "x".repeat(2 * 1024 * 1024) }`)
	if _, err := e.Call(context.Background(), "run", nil); !errors.Is(err, ErrOutputTooLarge) {
		t.Fatalf("want ErrOutputTooLarge, got %v", err)
	}
}
