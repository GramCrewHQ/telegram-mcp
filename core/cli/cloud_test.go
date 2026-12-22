package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestStatusCloudHint(t *testing.T) {
	t.Setenv("GRAMCREW_HOME", t.TempDir())
	const hint = "Need Telegram on your phone while your laptop is closed? Early Bird Cloud: https://gramcrew.com"
	if out := run(t, "status"); !strings.HasSuffix(out, "\n"+hint+"\n") || strings.Count(out, hint) != 1 {
		t.Errorf("unexpected status output %q", out)
	}
	if out := run(t, "status", "--json"); !json.Valid([]byte(out)) || strings.Contains(out, hint) {
		t.Errorf("unexpected JSON output %q", out)
	}
}
