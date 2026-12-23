package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestStatusCloudHint(t *testing.T) {
	t.Setenv("GRAMCREW_HOME", t.TempDir())
	const hint = "For 24/7 access from a phone or the web, see https://gramcrew.com"
	if out := run(t, "status"); !strings.HasSuffix(out, "\n"+hint+"\n") || strings.Count(out, hint) != 1 {
		t.Errorf("unexpected status output %q", out)
	}
	if out := run(t, "status", "--json"); !json.Valid([]byte(out)) || strings.Contains(out, hint) {
		t.Errorf("unexpected JSON output %q", out)
	}
}
