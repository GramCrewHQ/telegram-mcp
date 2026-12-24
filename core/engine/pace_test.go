package engine

import (
	"context"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/GramCrewHQ/telegram-mcp/core/mtproto"
)

// flooded makes one request with the pace of an account, for which Telegram
// asks to wait an hour, and reports whether it got there.
func flooded(t *testing.T, s *Engine, id int64) (sent bool) {
	t.Helper()
	net := invoker(func(context.Context, bin.Encoder, bin.Decoder) error {
		sent = true
		return tgerr.New(420, "FLOOD_WAIT_3600")
	})
	api := tg.NewClient(mtproto.Chain(net, entry(t, s, id).Runner.Pace().Middlewares()...))
	if _, err := api.HelpGetConfig(t.Context()); err == nil {
		t.Fatal("no FLOOD_WAIT")
	}
	return sent
}

type invoker func(context.Context, bin.Encoder, bin.Decoder) error

func (f invoker) Invoke(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
	return f(ctx, in, out)
}

// Neither a pause nor a new sign-in makes the account forget its FLOOD_WAIT.
func TestFloodWaitOutlivesTheConnection(t *testing.T) {
	s, _ := newService(t)
	register(t, s, 1)
	register(t, s, 2)
	if !flooded(t, s, 1) || flooded(t, s, 1) {
		t.Fatal("one request, then none")
	}
	for _, paused := range []bool{true, false} {
		if err := s.SetAccountPaused(1, paused); err != nil {
			t.Fatal(err)
		}
		if flooded(t, s, 1) {
			t.Fatalf("forgotten with paused=%t", paused)
		}
	}
	register(t, s, 1)
	if flooded(t, s, 1) {
		t.Fatal("forgotten after a new sign-in")
	}
	if !flooded(t, s, 2) {
		t.Fatal("the other account waits too")
	}
}
