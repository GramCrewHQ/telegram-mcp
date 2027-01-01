package config

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/safety"
)

func TestFilterPrecedence(t *testing.T) {
	yes, no, all := true, false, safety.DefaultFilters()
	for name, c := range map[string]struct {
		file  string
		env   map[string]string
		flags FilterOverrides
		want  safety.Filters
	}{
		"default":            {`{"mcp_token":"t"}`, nil, FilterOverrides{}, safety.Filters{Secrets: true, UnsafeContent: true}},
		"null is unset":      {`{"mcp_token":"t","filter_secrets":null}`, nil, FilterOverrides{}, safety.Filters{Secrets: true, UnsafeContent: true}},
		"file":               {`{"mcp_token":"t","filter_secrets":false}`, nil, FilterOverrides{}, safety.Filters{UnsafeContent: true}},
		"other file key":     {`{"mcp_token":"t","filter_unsafe_content":false}`, nil, FilterOverrides{}, safety.Filters{Secrets: true}},
		"environment":        {`{"mcp_token":"t","filter_secrets":false}`, map[string]string{EnvFilterSecrets: "true", EnvFilterUnsafeContent: "0"}, FilterOverrides{}, safety.Filters{Secrets: true}},
		"flags":              {`{"mcp_token":"t"}`, map[string]string{EnvFilterSecrets: "true", EnvFilterUnsafeContent: "false"}, FilterOverrides{Secrets: &no}, safety.Filters{}},
		"flags switching on": {`{"mcp_token":"t","filter_secrets":false,"filter_unsafe_content":false}`, nil, FilterOverrides{Secrets: &yes, UnsafeContent: &yes}, safety.Filters{Secrets: true, UnsafeContent: true}},

		"one kind":                  {`{"mcp_token":"t","filter_bank":false}`, nil, FilterOverrides{}, all.WithKinds(safety.AllKinds &^ safety.Bank)},
		"all kinds":                 {`{"mcp_token":"t","filter_keys":false,"filter_wallets":false,"filter_passwords":false,"filter_codes":false,"filter_bank":false,"filter_ids":false}`, nil, FilterOverrides{}, safety.Filters{UnsafeContent: true}},
		"kind over all":             {`{"mcp_token":"t","filter_secrets":false,"filter_ids":true}`, nil, FilterOverrides{}, all.WithKinds(safety.IDs)},
		"kind over all, reversed":   {`{"mcp_token":"t","filter_secrets":true,"filter_ids":false}`, nil, FilterOverrides{}, all.WithKinds(safety.AllKinds &^ safety.IDs)},
		"all over kind in the file": {`{"mcp_token":"t","filter_codes":true}`, map[string]string{EnvFilterSecrets: "false"}, FilterOverrides{}, safety.Filters{UnsafeContent: true}},
		"all on over the file":      {`{"mcp_token":"t","filter_codes":false}`, nil, FilterOverrides{Secrets: &yes}, all},
		"kind in the environment":   {`{"mcp_token":"t","filter_secrets":false}`, map[string]string{"GRAMCREW_FILTER_WALLETS": "true"}, FilterOverrides{}, all.WithKinds(safety.Wallets)},
		"kind in the flags":         {`{"mcp_token":"t"}`, map[string]string{"GRAMCREW_FILTER_KEYS": "false", "GRAMCREW_FILTER_IDS": "false"}, FilterOverrides{On: safety.Keys, Off: safety.Codes}, all.WithKinds(safety.AllKinds &^ safety.IDs &^ safety.Codes)},
		"three places":              {`{"mcp_token":"t","filter_bank":false}`, map[string]string{EnvFilterSecrets: "false"}, FilterOverrides{On: safety.Passwords}, all.WithKinds(safety.Passwords)},
	} {
		_, dir := loadBody(t, c.file)
		cfg, err := Load(dir, env(c.env))
		if err != nil {
			t.Fatal(name, err)
		}
		cfg.OverrideFilters(c.flags)
		if got := cfg.Filters(); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
		if err := cfg.Reload(); err != nil || cfg.Filters() != c.want {
			t.Errorf("%s: changed by Reload: %v %+v", name, err, cfg.Filters())
		}
	}
}

func TestMalformedFilterSettingsAreRefused(t *testing.T) {
	for _, name := range []string{EnvFilterSecrets, EnvFilterUnsafeContent, EnvFilterKind("bank")} {
		if _, err := Load(t.TempDir(), env(map[string]string{name: "off"})); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, dir := loadBody(t, `{"mcp_token":"t"}`)
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(`{"mcp_token":"t","filter_secrets":"false"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, env(nil)); err == nil {
		t.Error("a string is not a switch")
	}
}

func TestSetFiltersIsSavedAndKeepsTheRest(t *testing.T) {
	c, dir := loadBody(t, `{"mcp_token":"tok","locale":"de"}`)
	if m := readJSON(t, dir); m["filter_secrets"] != nil {
		t.Errorf("a default was written: %v", m)
	}
	if err := c.SetFilters(safety.Filters{UnsafeContent: true}); err != nil {
		t.Fatal(err)
	}
	if got := c.Filters(); got != (safety.Filters{UnsafeContent: true}) {
		t.Errorf("not applied: %+v", got)
	}
	if m := readJSON(t, dir); m["filter_secrets"] != false || m["filter_unsafe_content"] != true || m["locale"] != "de" {
		t.Errorf("%v", m)
	}
	if err := c.SetExtra(map[string]any{"filter_secrets": true}); err == nil {
		t.Error("the filters belong to the kernel")
	}
	// What the process was started with wins, and the choice is kept for later.
	on := true
	c.OverrideFilters(FilterOverrides{Secrets: &on})
	if !c.Filters().Secrets || c.ForcedFilters().Secrets == nil || c.ForcedFilters().UnsafeContent != nil {
		t.Errorf("%+v %+v", c.Filters(), c.ForcedFilters())
	}
}

func TestSetFiltersWithKinds(t *testing.T) {
	c, dir := loadBody(t, `{"mcp_token":"tok"}`)
	for _, kinds := range []safety.Kinds{safety.AllKinds &^ safety.Bank, safety.Codes | safety.IDs, 0, safety.AllKinds} {
		want := safety.DefaultFilters().WithKinds(kinds)
		if err := c.SetFilters(want); err != nil {
			t.Fatal(err)
		}
		again, err := Load(dir, env(nil))
		if err != nil {
			t.Fatal(err)
		}
		if c.Filters() != want || again.Filters() != want {
			t.Errorf("%v: %+v %+v", kinds.Names(), c.Filters(), again.Filters())
		}
		// What an older version makes of it: it hides too much rather than too little.
		m := readJSON(t, dir)
		if m["filter_secrets"] != (kinds != 0) {
			t.Errorf("%v: %v", kinds.Names(), m)
		}
		for _, name := range safety.AllKinds.Names() {
			if on, written := m["filter_"+name]; written && on != false || written != (kinds != 0 && kinds&safety.KindsNamed(name) == 0) {
				t.Errorf("%v: %v", kinds.Names(), m)
			}
		}
	}
	// Off in one way or the other is the same.
	if err := c.SetFilters(safety.Filters{Secrets: true, Off: safety.AllKinds}); err != nil || c.Filters() != (safety.Filters{}) {
		t.Errorf("%v %+v", err, c.Filters())
	}
}

func TestEveryKindHasItsSetting(t *testing.T) {
	for _, name := range safety.AllKinds.Names() {
		c, _ := loadBody(t, `{"mcp_token":"t","filter_`+name+`":false}`)
		if want := safety.DefaultFilters().WithKinds(safety.AllKinds &^ safety.KindsNamed(name)); c.Filters() != want {
			t.Errorf("%s: %+v", name, c.Filters())
		}
		if err := c.SetExtra(map[string]any{"filter_" + name: true}); err == nil {
			t.Errorf("%s belongs to the kernel", name)
		}
	}
}

func TestOverridesAreCopied(t *testing.T) {
	c, _ := loadBody(t, `{"mcp_token":"t"}`)
	on := true
	c.OverrideFilters(FilterOverrides{Secrets: &on})
	on = false
	*c.ForcedFilters().Secrets = false
	if !c.Filters().Secrets {
		t.Error("changed from outside")
	}
}

func TestReloadKeepsASettingSavedMeanwhile(t *testing.T) {
	_, dir := loadBody(t, `{"mcp_token":"t"}`)
	reading, saving := make(chan struct{}), make(chan struct{})
	var pause atomic.Bool
	c, err := Load(dir, func(name string) string {
		if name == EnvAPIID && pause.CompareAndSwap(true, false) { // config.json has been read
			close(reading)
			select {
			case <-saving:
			case <-time.After(200 * time.Millisecond): // saving waits for Reload, as it should
			}
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	pause.Store(true)
	done := make(chan error)
	go func() { done <- c.Reload() }()
	<-reading
	if err := c.SetFilters(safety.Filters{Secrets: true}); err != nil {
		t.Fatal(err)
	}
	close(saving)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := c.Filters(); got != (safety.Filters{Secrets: true}) {
		t.Errorf("the saved setting was undone: %+v", got)
	}
}
