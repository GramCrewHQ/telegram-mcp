package mtproto

import (
	"testing"
	"time"

	"github.com/gotd/td/tg"
)

func TestWakeReconnectJitter(t *testing.T) {
	r := NewRunner(RunnerOptions{})
	for range 100 {
		if d := r.opts.Jitter(); d < 0 || d > 3*time.Second {
			t.Fatal(d)
		}
	}
	b := reconnectBackoff(func() time.Duration { return 2 * time.Second })
	b.Reset()
	if d := b.NextBackOff(); d < 2*time.Second {
		t.Fatal("missing reconnect jitter")
	}
}

func TestPinnedRunnerIgnoresPushBeforeVerification(t *testing.T) {
	st := newStore(t)
	r := NewRunner(RunnerOptions{Store: st, AccountID: 45})
	e := updateWith([]tg.UserClass{&tg.User{ID: 42, FirstName: "New", AccessHash: 7}}, nil)
	m := &tg.Message{ID: 1, PeerID: &tg.PeerUser{UserID: 42}, FromID: &tg.PeerUser{UserID: 42}, Date: 1, Message: "test"}
	if err := r.handleMessage(t.Context(), e, m); err != nil {
		t.Fatal(err)
	}
	if rows, err := st.ListChats(t.Context()); err != nil || len(rows) > 0 {
		t.Fatal("pre-verification push accepted")
	}
}
