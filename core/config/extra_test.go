package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// desktopConfig is a config.json as the desktop app writes it. The kernel
// owns some of these keys; the rest belong to the app and must survive.
const desktopConfig = `{
  "api_id": 222,
  "api_hash": "0123456789abcdef0123456789abcdef",
  "mcp_port": 47999,
  "mcp_token": "tok",
  "auto_check_updates": false,
  "lock_version": true,
  "update_channel": "nightly",
  "keep_in_tray": false,
  "launch_at_login": true,
  "accounts": [{"id": 7, "alias": "Work", "color": "blue", "username": "alex", "display_name": "Alex",
    "phone_masked": "+1 *** 00", "enabled": true, "sync_paused": true, "order": 3, "created_at": "2026-12-21T00:00:00Z"}],
  "max_accounts": 3,
  "history_days": 14,
  "locale": "pt-BR",
  "last_seen_version": "0.1.8",
  "last_updated_date": "2026-12-21",
  "dismissed_update_version": "0.1.9",
  "dismissed_update_date": "2026-12-21",
  "added_by_a_newer_version": {"nested": [1, 2.50, "x"]}
}`

func readJSON(t *testing.T, dir string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func loadBody(t *testing.T, body string) (*Config, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(dir, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	return c, dir
}

func TestDesktopConfigSurvivesAKernelWrite(t *testing.T) {
	c, dir := loadBody(t, desktopConfig)
	before := readJSON(t, dir)
	if c.APIID() != 222 || c.MCPPort() != 47999 || c.MCPToken() != "tok" || c.MaxAccounts() != 3 || c.HistoryDays() != 14 ||
		len(c.Accounts()) != 1 || c.Accounts()[0].Alias != "Work" {
		t.Fatalf("kernel fields: %+v", c.f)
	}
	if err := c.SetHistoryDays(30); err != nil {
		t.Fatal(err)
	}
	before["history_days"] = float64(30)
	if after := readJSON(t, dir); !reflect.DeepEqual(before, after) {
		t.Fatalf("a kernel write changed other settings:\nbefore %v\nafter  %v", before, after)
	}
}

func TestExtraSettingsBelongToTheEmbeddingApp(t *testing.T) {
	c, dir := loadBody(t, desktopConfig)
	var tray bool
	if ok, err := c.Extra("keep_in_tray", &tray); !ok || err != nil || tray {
		t.Fatalf("%t %v %t", ok, err, tray)
	}
	if ok, err := c.Extra("unset", &tray); ok || err != nil {
		t.Fatalf("an unset key: %t %v", ok, err)
	}
	if ok, err := c.Extra("locale", &tray); !ok || err == nil {
		t.Fatalf("a value of another type must be reported: %t %v", ok, err)
	}
	// Several keys land in one write; nil removes a key.
	if err := c.SetExtra(map[string]any{"keep_in_tray": true, "locale": nil}); err != nil {
		t.Fatal(err)
	}
	again, err := Load(dir, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := again.Extra("keep_in_tray", &tray); !ok || err != nil || !tray {
		t.Fatalf("not saved: %t %v %t", ok, err, tray)
	}
	if ok, _ := again.Extra("locale", new(string)); ok {
		t.Fatal("a removed key came back")
	}
	for _, key := range []string{"mcp_token", "accounts", "api_hash", "", "MCP_Token"} {
		if err := c.SetExtra(map[string]any{key: "x"}); err == nil {
			t.Fatalf("%q is not an app setting", key)
		}
	}
}

// An odd value in a key the kernel does not own never stops it from starting.
func TestUnknownKeysNeverStopTheKernel(t *testing.T) {
	c, dir := loadBody(t, `{"mcp_token":"tok","update_channel":42,"locale":["x"]}`)
	if err := c.SetHistoryDays(14); err != nil {
		t.Fatal(err)
	}
	if m := readJSON(t, dir); m["update_channel"] != float64(42) {
		t.Fatalf("%v", m)
	}
}

func TestHistoryDaysAndPersistence(t *testing.T) {
	c, dir := loadBody(t, `{"mcp_token":"tok","history_days":9}`)
	if c.HistoryDays() != DefaultHistoryDays {
		t.Fatalf("an odd value falls back to the default, got %d", c.HistoryDays())
	}
	for _, bad := range []int{0, 1, 8, 365, -7} {
		if err := c.SetHistoryDays(bad); err == nil {
			t.Fatalf("history %d must be refused", bad)
		}
	}
	if err := c.SetHistoryDays(30); err != nil {
		t.Fatal(err)
	}
	if err := c.SetAccounts([]Account{{ID: 1, Enabled: true, SyncPaused: true}}); err != nil {
		t.Fatal(err)
	}
	again, err := Load(dir, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if again.HistoryDays() != 30 || len(again.Accounts()) != 1 || !again.Accounts()[0].SyncPaused || again.MCPToken() != "tok" {
		t.Fatalf("not persisted: %+v", again.f)
	}
}

func TestAFailedSaveChangesNothing(t *testing.T) {
	c, dir := loadBody(t, desktopConfig)
	if err := os.Chmod(dir, 0o500); err != nil { // the disk refuses the write
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err := c.SetHistoryDays(30); err == nil {
		t.Skip("running with permissions that ignore the read-only dir")
	}
	_ = c.SetAccounts(nil)
	_ = c.SetExtra(map[string]any{"locale": "ar"})
	var l string
	if _, err := c.Extra("locale", &l); err != nil || l != "pt-BR" || c.HistoryDays() != 14 || len(c.Accounts()) != 1 {
		t.Fatal("a setting that wasn't saved must not take effect either")
	}
}
