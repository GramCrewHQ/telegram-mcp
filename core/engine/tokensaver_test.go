package engine

import (
	"strings"
	"testing"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// On by default for AI clients, and a change applies to the next call.
func TestChangedTokenSaverAppliesToTheNextCall(t *testing.T) {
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
		out := string(s.MCP().Handle(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_connected_chats"}}`)))
		if got := strings.Contains(out, `"text":"1 chat: `); got != want {
			t.Errorf("short: %t %s", got, out)
		}
		if got := (backend{s}).TokenSaver(); got != want {
			t.Errorf("reported: %t", got)
		}
	}
	check(true)
	for _, on := range []bool{false, true} {
		if err := s.cfg.SetTokenSaver(on); err != nil {
			t.Fatal(err)
		}
		check(on)
	}
}
