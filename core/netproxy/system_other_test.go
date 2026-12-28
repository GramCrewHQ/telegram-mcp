//go:build !darwin && !windows

package netproxy

import (
	"os"
	"path/filepath"
	"testing"
)

// Only a computer without the settings of GNOME has no proxy to read. Anything
// else that goes wrong may hide one.
func TestOnlyMissingGNOMESettingsMeanNoProxy(t *testing.T) {
	for name, c := range map[string]struct {
		script string
		bad    bool
		host   string
	}{
		"a proxy":              {`echo "org.gnome.system.proxy mode 'manual'"; echo "org.gnome.system.proxy.socks host 'proxy.test'"; echo "org.gnome.system.proxy.socks port 1080"`, false, "proxy.test"},
		"off":                  {`echo "org.gnome.system.proxy mode 'none'"`, false, ""},
		"no such settings":     {`[ "$LC_ALL" = C ] || exit 7; echo 'No such schema "org.gnome.system.proxy"' >&2; exit 1`, false, ""},
		"no settings at all":   {`echo 'No schemas installed' >&2; exit 1`, false, ""},
		"another error":        {`echo 'Failed to read' >&2; exit 1`, true, ""},
		"killed":               {`kill -9 $$`, true, ""},
		"an answer cut short":  {`echo "org.gnome.system.proxy.socks host 'proxy.test'"`, true, ""},
		"no answer whatsoever": {`exit 0`, true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "gsettings"), []byte("#!/bin/sh\n"+c.script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			s, err := readSystem(t.Context())
			if (err != nil) != c.bad || s.Host != c.host {
				t.Fatalf("%+v, %v", s, err)
			}
		})
	}
	t.Setenv("PATH", t.TempDir())
	if s, err := readSystem(t.Context()); err != nil || s.Host != "" {
		t.Fatalf("without GNOME: %+v, %v", s, err)
	}
}
