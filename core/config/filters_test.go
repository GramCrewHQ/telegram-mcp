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
	yes, no := true, false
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
		"flags switching on": {`{"mcp_token":"t","filter_secrets":false,"filter_unsafe_content":false}`, nil, FilterOverrides{&yes, &yes}, safety.Filters{Secrets: true, UnsafeContent: true}},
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
	for _, name := range []string{EnvFilterSecrets, EnvFilterUnsafeContent} {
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
