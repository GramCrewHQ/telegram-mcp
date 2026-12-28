package config

import (
	"strings"
	"testing"
)

func TestOpenAttachmentsPrecedence(t *testing.T) {
	yes, no := true, false
	for name, c := range map[string]struct {
		file, env string
		flag      *bool
		want      bool
	}{
		"default":       {`{"mcp_token":"t"}`, "", nil, true},
		"null is unset": {`{"mcp_token":"t","open_attachments":null}`, "", nil, true},
		"file":          {`{"mcp_token":"t","open_attachments":false}`, "", nil, false},
		"environment":   {`{"mcp_token":"t","open_attachments":true}`, "false", nil, false},
		"flag":          {`{"mcp_token":"t"}`, "true", &no, false},
		"flag, on":      {`{"mcp_token":"t","open_attachments":false}`, "0", &yes, true},
	} {
		_, dir := loadBody(t, c.file)
		cfg, err := Load(dir, env(map[string]string{EnvOpenAttachments: c.env}))
		if err != nil {
			t.Fatal(name, err)
		}
		cfg.OverrideOpenAttachments(c.flag)
		if cfg.OpenAttachments() != c.want {
			t.Errorf("%s: %t", name, !c.want)
		}
		if forced := cfg.ForcedOpenAttachments(); (forced != nil) != (c.env != "" || c.flag != nil) || forced != nil && *forced != c.want {
			t.Errorf("%s: forced %v", name, forced)
		}
		if err := cfg.Reload(); err != nil || cfg.OpenAttachments() != c.want {
			t.Errorf("%s: changed by Reload: %v", name, err)
		}
	}
	// A typo must not open files that the user wants to keep closed.
	if _, err := Load(t.TempDir(), env(map[string]string{EnvOpenAttachments: "off"})); err == nil || !strings.Contains(err.Error(), EnvOpenAttachments) {
		t.Error(err)
	}
}

func TestSetOpenAttachmentsIsSavedAndKeepsTheRest(t *testing.T) {
	c, dir := loadBody(t, `{"mcp_token":"tok","filter_secrets":false,"locale":"de"}`)
	if m := readJSON(t, dir); m["open_attachments"] != nil {
		t.Errorf("a default was written: %v", m)
	}
	if err := c.SetOpenAttachments(false); err != nil || c.OpenAttachments() {
		t.Fatal(err)
	}
	if m := readJSON(t, dir); m["open_attachments"] != false || m["filter_secrets"] != false || m["locale"] != "de" {
		t.Errorf("%v", m)
	}
	// What the process was started with wins, and can't be changed from outside.
	off := false
	c.OverrideOpenAttachments(&off)
	off = true
	*c.ForcedOpenAttachments() = true
	if err := c.SetOpenAttachments(true); err != nil || c.OpenAttachments() {
		t.Error("changed from outside", err)
	}
	c.OverrideOpenAttachments(nil)
	if !c.OpenAttachments() {
		t.Error("the choice was not saved")
	}
}
