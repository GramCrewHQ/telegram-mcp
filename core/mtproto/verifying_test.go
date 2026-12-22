package mtproto

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// Item 255: between the scan and the password form lie a few round trips and,
// for an account in another data centre, a whole new connection. The screen
// hears about the scan at once, before any of that, and that reconnect does
// not wait out the jitter meant for several accounts.
func TestScanShowsVerifyingBeforeTheDataCentreMove(t *testing.T) {
	scanned := make(chan struct{}, 1)
	var mu sync.Mutex
	accepted := false
	net := &recorder{reply: func(in bin.Encoder, out bin.Decoder) error {
		switch in.(type) {
		case *tg.UsersGetUsersRequest:
			return tgerr.New(401, "AUTH_KEY_UNREGISTERED")
		case *tg.AuthExportLoginTokenRequest:
			mu.Lock()
			defer mu.Unlock()
			if accepted {
				return respond(&tg.AuthLoginTokenMigrateTo{DCID: 5, Token: []byte("m")}, out)
			}
			return respond(&tg.AuthLoginToken{Token: []byte("t"), Expires: int(time.Now().Add(30 * time.Second).Unix())}, out)
		case *tg.AuthImportLoginTokenRequest:
			return tgerr.New(401, "SESSION_PASSWORD_NEEDED")
		}
		return fmt.Errorf("unexpected %s", MethodName(in))
	}}

	var r *Runner
	var phases []Phase
	atPassword := make(chan struct{})
	r = NewRunner(RunnerOptions{
		Store:  newStore(t),
		Jitter: func() time.Duration { return 3 * time.Second },
		OnPhase: func() {
			mu.Lock()
			p := r.Status().Phase
			phases = append(phases, p)
			mu.Unlock()
			if p == PhasePassword {
				close(atPassword)
			}
		},
	})
	if r.reconnectJitter() != 3*time.Second {
		t.Fatal("reconnects outside a sign-in keep their jitter")
	}
	moving, move := make(chan int, 1), make(chan struct{})
	migrate := func(ctx context.Context, dc int) error {
		moving <- dc
		select {
		case <-move:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = r.Session(ctx, tg.NewClient(Chain(net, Guard())), migrate, scanned)
	}()
	defer func() { cancel(); <-done }()

	r.StartLogin()
	waitPhase(t, r, PhaseQR)
	mu.Lock()
	accepted = true
	mu.Unlock()
	scanned <- struct{}{}
	select {
	case dc := <-moving:
		if dc != 5 {
			t.Fatalf("moved to %d", dc)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("never moved to the account's data centre")
	}
	if st := r.Status(); st.Phase != PhaseVerifying || st.QRURL != "" {
		t.Fatalf("while moving: %+v", st)
	}
	if d := r.reconnectJitter(); d != 0 {
		t.Fatalf("someone is waiting, but the reconnect sleeps %v", d)
	}
	close(move)
	select {
	case <-atPassword:
	case <-time.After(5 * time.Second):
		t.Fatal("the password form was never announced")
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []Phase{PhaseLoggedOut, PhaseQR, PhaseVerifying, PhasePassword}; !slices.Equal(phases, want) {
		t.Fatalf("announced %v, want %v", phases, want)
	}
}
