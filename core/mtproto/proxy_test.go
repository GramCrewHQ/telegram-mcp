package mtproto

import (
	"context"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/mt"
	"github.com/gotd/td/proto"
	"github.com/gotd/td/session"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/gotd/td/transport"

	"github.com/GramCrewHQ/telegram-mcp/core/netproxy"
	"github.com/GramCrewHQ/telegram-mcp/core/netproxy/proxytest"
)

// dataCentre answers the first question of a connection, like Telegram does.
func dataCentre(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		l := transport.Intermediate.Codec
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				codec := l()
				if codec.ReadHeader(c) != nil {
					return
				}
				var b bin.Buffer
				var in proto.UnencryptedMessage
				var q mt.ReqPqMultiRequest
				if codec.Read(c, &b) != nil || in.Decode(&b) != nil || q.Decode(&bin.Buffer{Buf: in.MessageData}) != nil {
					return
				}
				b.Reset()
				_ = (&mt.ResPQ{Nonce: q.Nonce, Pq: []byte{1, 2, 3}}).Encode(&b)
				out := proto.UnencryptedMessage{MessageID: int64(proto.NewMessageID(time.Now(), proto.MessageServerResponse)), MessageData: b.Copy()}
				b.Reset()
				_ = out.Encode(&b)
				_ = codec.Write(c, &b)
				_, _ = io.Copy(io.Discard, c)
			}()
		}
	}()
	return ln.Addr().String()
}

func through(settings func() netproxy.Settings) func(context.Context, string, string) (net.Conn, error) {
	d := &netproxy.Dialer{Settings: settings, Getenv: func(string) string { return "" },
		System: func(context.Context) (netproxy.System, error) { return netproxy.System{}, nil }}
	return d.DialContext
}

func using(p *proxytest.Proxy) netproxy.Settings {
	return netproxy.Settings{Mode: netproxy.Manual, Type: p.Type, Host: p.Host, Port: p.Port}
}

func TestProbe(t *testing.T) {
	hangsUp, err := net.Listen("tcp", "127.0.0.1:0") // what a proxy looks like that lost its own way out
	if err != nil {
		t.Fatal(err)
	}
	defer hangsUp.Close()
	go func() {
		for {
			c, err := hangsUp.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	good, lost, refuses := proxytest.Start(t, "socks5", dataCentre(t)), proxytest.Start(t, "http", hangsUp.Addr().String()), proxytest.Start(t, "http", "")
	for name, c := range map[string]struct {
		p    *proxytest.Proxy
		want string
	}{"works": {good, ""}, "leads nowhere": {lost, ClassNetwork}, "refuses": {refuses, string(netproxy.Refused)}} {
		code, text := ProbeResult(Probe(t.Context(), through(func() netproxy.Settings { return using(c.p) })))
		if code != c.want || (text == "") != (code == "") || strings.Contains(text, "127.0.0.1") {
			t.Errorf("%s: %q %q", name, code, text)
		}
	}
	if got := good.Targets(); len(got) == 0 || !strings.HasSuffix(got[0], ":443") {
		t.Errorf("the proxy was asked for %v", got)
	}
}

// A dead proxy is on the screen within seconds, instead of "connecting" for
// ever, and a repaired setting is used at once.
func TestADeadProxyIsShownAndAChangeReconnects(t *testing.T) {
	good := proxytest.Start(t, "socks5", dataCentre(t))
	dead := proxytest.Start(t, "http", "")
	var mu sync.Mutex
	now := using(dead)
	var classes []string
	var phases []Phase
	var r *Runner
	r = NewRunner(RunnerOptions{
		APIID: 1, APIHash: "x", Session: &session.StorageMemory{}, Store: newStore(t), Jitter: func() time.Duration { return 0 },
		Dial:    through(func() netproxy.Settings { mu.Lock(); defer mu.Unlock(); return now }),
		OnError: func(c string) { mu.Lock(); defer mu.Unlock(); classes = append(classes, c) },
		OnPhase: func() { p := r.Status().Phase; mu.Lock(); defer mu.Unlock(); phases = append(phases, p) },
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	defer func() { cancel(); <-done }()

	waitPhase(t, r, PhaseOffline)
	if st := r.Status(); st.ErrorCode != string(netproxy.Refused) || st.Error == "" || strings.Contains(st.Error, "127.0.0.1") {
		t.Fatalf("%+v", st)
	}
	tries := len(dead.Targets())
	for deadline := time.Now().Add(10 * time.Second); len(dead.Targets()) < tries+4; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("it stopped trying")
		}
	}
	mu.Lock()
	if !slices.Equal(classes, []string{string(netproxy.Refused)}) || !slices.Equal(phases, []Phase{PhaseOffline}) {
		t.Fatalf("the same problem was reported again: %v %v", classes, phases)
	}
	now = using(good)
	mu.Unlock()
	begin := time.Now()
	r.Reconnect()
	for len(good.Targets()) == 0 {
		if time.Since(begin) > 3*time.Second {
			t.Fatal("the new proxy is not used")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A sign-in that waits for a code or a password would be lost.
func TestReconnectLeavesASignInAlone(t *testing.T) {
	r := NewRunner(RunnerOptions{})
	dropped := 0
	r.drop = func() { dropped++ }
	for _, p := range []Phase{PhaseSendingCode, PhaseCode, PhaseVerifying, PhasePassword} {
		r.st.Phase = p
		r.Reconnect()
		if r.giveUp(true, 1000) != (p == PhaseVerifying) { // nobody has to type anything there
			t.Errorf("%s: wrong patience", p)
		}
	}
	if dropped != 0 {
		t.Fatal("a sign-in was dropped")
	}
	// Once the sign-in is over, one way or the other, the new proxy is used.
	r.st.Phase = PhaseReady
	r.lateReconnect()
	r.lateReconnect()
	if dropped != 1 {
		t.Fatalf("dropped %d times after the sign-in", dropped)
	}
	dropped = 0
	for _, p := range []Phase{PhaseReady, PhaseQR, PhaseLoggedOut, PhaseConnecting} {
		r.st.Phase = p
		r.Reconnect()
	}
	if dropped != 4 || !r.redial {
		t.Fatal(dropped)
	}
	if len(r.retryReq) != 0 {
		t.Fatal("the next wait, for another problem, would be skipped")
	}
	r.drop = nil // waiting for the next try
	r.Reconnect()
	if pressed, err := r.waitRetry(t.Context(), time.Hour); !pressed || err != nil {
		t.Fatal(pressed, err)
	}
	for _, p := range []Phase{PhaseConnecting, PhaseOffline, PhaseVerifying} { // connected, but Telegram said nothing yet
		if r.st.Phase = p; !r.giveUp(true, laterTries) {
			t.Errorf("%s: tries for ever", p)
		}
	}
	r.st.Phase = PhaseReady
	if r.giveUp(true, laterTries-1) || !r.giveUp(true, laterTries) || r.giveUp(false, firstTries-1) || !r.giveUp(false, firstTries) {
		t.Fatal("wrong patience")
	}
}

// The screen asks for a QR code by itself only if no error is left over.
func TestAConnectionClearsItsOwnErrorOnly(t *testing.T) {
	r := NewRunner(RunnerOptions{})
	r.st = Status{Phase: PhaseOffline, Error: "Can’t reach the proxy.", ErrorCode: string(netproxy.Unreachable)}
	r.lost = true
	r.connected()
	if st := r.Status(); st.Error != "" || st.ErrorCode != "" {
		t.Fatalf("%+v", st)
	}
	r.st = Status{Phase: PhaseLoggedOut, Error: "The QR code expired. Please try again.", ErrorCode: ClassQRExpired}
	r.connected()
	if st := r.Status(); st.ErrorCode != ClassQRExpired {
		t.Fatalf("%+v", st)
	}
}

func TestACancelledProbeEndsAtOnce(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	p := proxytest.Start(t, "socks5", silent.Addr().String())
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(300*time.Millisecond, cancel)
	begin := time.Now()
	if err := Probe(ctx, through(func() netproxy.Settings { return using(p) })); err == nil || time.Since(begin) > 3*time.Second {
		t.Fatal(err, time.Since(begin))
	}
}

// loginNet is a Telegram that knows nobody and answers the request for a QR
// code only if it is told to.
type loginNet func(in bin.Encoder) (silent bool)

func (silent loginNet) Invoke(ctx context.Context, in bin.Encoder, _ bin.Decoder) error {
	if silent(in) {
		<-ctx.Done()
		return ctx.Err()
	}
	return tgerr.New(401, "AUTH_KEY_UNREGISTERED")
}

// A new proxy while the first QR code is on its way: the code is asked for
// again over the new connection, because the screen only waits for it.
func TestAReconnectAsksForTheQRCodeAgain(t *testing.T) {
	asked := make(chan struct{}, 9)
	r := NewRunner(RunnerOptions{Store: newStore(t)})
	session := func() (context.CancelFunc, chan error) {
		ctx, cancel := context.WithCancel(t.Context())
		r.mu.Lock()
		r.drop, r.redial = cancel, false
		r.mu.Unlock()
		done := make(chan error, 1)
		net := loginNet(func(in bin.Encoder) bool {
			_, qr := in.(*tg.AuthExportLoginTokenRequest)
			if qr {
				asked <- struct{}{}
			}
			return qr
		})
		go func() { done <- r.Session(ctx, tg.NewClient(net), nil, make(chan struct{})) }()
		return cancel, done
	}
	wait := func(what string) {
		t.Helper()
		select {
		case <-asked:
		case <-time.After(5 * time.Second):
			t.Fatal(what)
		}
	}
	_, done := session()
	r.StartLogin()
	wait("no QR code asked for")
	r.Reconnect()
	<-done
	cancel, done := session()
	wait("the new connection doesn't ask for the QR code")
	cancel() // quitting is no reason to ask again
	<-done
	if len(r.loginReq) != 0 {
		t.Fatal("asked again after the end")
	}
}

func TestASilentTelegramIsNotWaitedForWithoutAnEnd(t *testing.T) {
	defer func(d time.Duration) { statusTimeout = d }(statusTimeout)
	statusTimeout = 50 * time.Millisecond
	r := NewRunner(RunnerOptions{Store: newStore(t)})
	begin := time.Now()
	err := r.Session(t.Context(), tg.NewClient(loginNet(func(bin.Encoder) bool { return true })), nil, nil)
	if !isNetwork(err) || time.Since(begin) > 5*time.Second {
		t.Fatal(err, time.Since(begin))
	}
}

type floodNet struct{}

func (floodNet) Invoke(context.Context, bin.Encoder, bin.Decoder) error {
	return tgerr.New(420, "FLOOD_WAIT_120")
}

// Run waits as long as Telegram said only if it is told so.
func TestTheLimitOfTheFirstQuestionKeepsAFloodWait(t *testing.T) {
	defer func(d time.Duration) { statusTimeout = d }(statusTimeout)
	statusTimeout = 50 * time.Millisecond
	r := NewRunner(RunnerOptions{Store: newStore(t)})
	wait := func(ctx context.Context, _ time.Duration) error { <-ctx.Done(); return ctx.Err() }
	net := Chain(floodNet{}, FloodWait(3, 5*time.Minute, wait))
	err := r.Session(t.Context(), tg.NewClient(net), nil, nil)
	if d, ok := tgerr.AsFloodWait(err); !ok || d != 2*time.Minute {
		t.Fatal(err)
	}
}
