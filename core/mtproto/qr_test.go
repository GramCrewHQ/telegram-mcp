package mtproto

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// An unscanned QR code stops refreshing after a few minutes and waits for the
// user, and every code tells Telegram which accounts are signed in here.
func TestUnscannedQRStopsAndNamesSignedInAccounts(t *testing.T) {
	if qrLoginTimeout < 2*time.Minute || qrLoginTimeout > 3*time.Minute {
		t.Fatalf("an unscanned code refreshes for %v", qrLoginTimeout)
	}
	var mu sync.Mutex
	var except [][]int64
	exports := func() [][]int64 {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(except)
	}
	net := &recorder{reply: func(in bin.Encoder, out bin.Decoder) error {
		switch req := in.(type) {
		case *tg.UsersGetUsersRequest:
			return tgerr.New(401, "AUTH_KEY_UNREGISTERED")
		case *tg.AuthExportLoginTokenRequest:
			mu.Lock()
			except = append(except, req.ExceptIDs)
			mu.Unlock()
			return respond(&tg.AuthLoginToken{Token: []byte("t"), Expires: int(time.Now().Add(30 * time.Second).Unix())}, out)
		}
		return fmt.Errorf("unexpected %s", MethodName(in))
	}}
	signedIn := []int64{11, 22}
	r := NewRunner(RunnerOptions{Store: newStore(t), ExceptIDs: func() []int64 { return signedIn }})
	r.qrTimeout = 50 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = r.Session(ctx, tg.NewClient(Chain(net, Guard())), nil, make(chan struct{}))
	}()
	defer func() { cancel(); <-done }()

	r.StartLogin()
	waitStatus(t, r, "expired", func(s Status) bool {
		return s.Phase == PhaseLoggedOut && strings.Contains(s.Error, "expired") && s.QRURL == ""
	})
	time.Sleep(3 * r.qrTimeout)
	if got := exports(); len(got) != 1 || !slices.Equal(got[0], []int64{11, 22}) {
		t.Fatalf("one code, naming the signed-in accounts: %v", got)
	}
	signedIn = []int64{11} // read again for every new code
	r.StartLogin()
	waitStatus(t, r, "a second code", func(Status) bool { return len(exports()) == 2 })
	if got := exports(); !slices.Equal(got[1], []int64{11}) {
		t.Fatalf("%v", got)
	}
}
