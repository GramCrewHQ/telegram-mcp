package engine

import (
	"strings"
	"testing"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// On by default, and a change applies to the next call.
func TestChangedOpenAttachmentsAppliesToTheNextCall(t *testing.T) {
	s, _ := newService(t)
	register(t, s, 1)
	st := entry(t, s, 1).Store
	if err := st.UpsertChats(t.Context(), []store.Chat{{ID: 5, Kind: store.KindUser, Title: "Ann"}}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSelected(t.Context(), []int64{5}); err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		out := string(s.MCP().Handle(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read_attachment","arguments":{"chat_id":5,"message_id":1}}}`)))
		if closed := strings.Contains(out, "ATTACHMENTS_OFF"); closed == want {
			t.Errorf("closed: %t %s", closed, out)
		}
		if got := (backend{s}).OpenAttachments(); got != want {
			t.Errorf("reported: %t", got)
		}
	}
	check(true)
	for _, on := range []bool{false, true} {
		if err := s.cfg.SetOpenAttachments(on); err != nil {
			t.Fatal(err)
		}
		check(on)
	}
}
