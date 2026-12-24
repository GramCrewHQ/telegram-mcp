package config

import (
	"strings"
	"testing"
)

func TestTokenSaverPrecedence(t *testing.T) {
	yes, no := true, false
	for name, c := range map[string]struct {
		file, env string
		flag      *bool
		want      bool
	}{
		"default":       {`{"mcp_token":"t"}`, "", nil, true},
		"null is unset": {`{"mcp_token":"t","token_saver":null}`, "", nil, true},
		"file":          {`{"mcp_token":"t","token_saver":false}`, "", nil, false},
		"environment":   {`{"mcp_token":"t","token_saver":false}`, "true", nil, true},
		"flag":          {`{"mcp_token":"t"}`, "true", &no, false},
		"flag, on":      {`{"mcp_token":"t","token_saver":false}`, "0", &yes, true},
	} {
		_, dir := loadBody(t, c.file)
		cfg, err := Load(dir, env(map[string]string{EnvTokenSaver: c.env}))
		if err != nil {
			t.Fatal(name, err)
		}
		cfg.OverrideTokenSaver(c.flag)
		if cfg.TokenSaver() != c.want {
			t.Errorf("%s: %t", name, !c.want)
		}
		if forced := cfg.ForcedTokenSaver(); (forced != nil) != (c.env != "" || c.flag != nil) || forced != nil && *forced != c.want {
			t.Errorf("%s: forced %v", name, forced)
		}
		if err := cfg.Reload(); err != nil || cfg.TokenSaver() != c.want {
			t.Errorf("%s: changed by Reload: %v", name, err)
		}
	}
	_, dir := loadBody(t, `{"mcp_token":"t"}`)
	cfg, err := Load(dir, env(map[string]string{EnvTokenSaver: "false"}))
	if err != nil {
		t.Fatal(err)
	}
	if on := cfg.TakeTokenSaver(); on == nil || *on || !cfg.TokenSaver() || cfg.ForcedTokenSaver() != nil {
		t.Errorf("%v, then %t", on, cfg.TokenSaver())
	}
	if _, err := Load(t.TempDir(), env(map[string]string{EnvTokenSaver: "off"})); err == nil || !strings.Contains(err.Error(), EnvTokenSaver) {
		t.Error(err)
	}
}

func TestSetTokenSaverIsSavedAndKeepsTheRest(t *testing.T) {
	c, dir := loadBody(t, `{"mcp_token":"tok","filter_secrets":false,"locale":"de"}`)
	if m := readJSON(t, dir); m["token_saver"] != nil {
		t.Errorf("a default was written: %v", m)
	}
	if err := c.SetTokenSaver(false); err != nil || c.TokenSaver() {
		t.Fatal(err)
	}
	if m := readJSON(t, dir); m["token_saver"] != false || m["filter_secrets"] != false || m["locale"] != "de" {
		t.Errorf("%v", m)
	}
	// What the process was started with wins, and can't be changed from outside.
	on := true
	c.OverrideTokenSaver(&on)
	on = false
	*c.ForcedTokenSaver() = false
	if !c.TokenSaver() {
		t.Error("changed from outside")
	}
}
