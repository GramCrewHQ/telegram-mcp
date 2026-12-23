package engine

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/mtproto"
)

// A made-up number that nobody can own.
const testPhone = "+99900112233"

func loginCode(err error) string {
	var le *mtproto.LoginError
	if errors.As(err, &le) {
		return le.Code
	}
	return ""
}

// Number, code, 2FA password, first sync: the account is stored like one that
// scanned the QR code, and nothing typed in is written anywhere.
func TestPhoneLoginEndToEnd(t *testing.T) {
	fake := &fakeTelegram{checks: 2}
	s, _, _, _ := offlineEngine(t, fake)
	if _, err := s.StartPhoneLogin("Work", "0123"); loginCode(err) != mtproto.ClassPhoneInvalid {
		t.Fatal(err)
	}
	if s.pending.started {
		t.Fatal("an impossible number started a sign-in")
	}
	info, err := s.StartPhoneLogin("Work", testPhone)
	if err != nil || info.Channel != mtproto.ChannelApp || info.PhoneMasked != "••••33" {
		t.Fatal(info, err)
	}
	if err := s.StartAddAccount(""); loginCode(err) != mtproto.ClassLoginBusy {
		t.Fatal("a QR code next to the phone code:", err)
	}
	if next, err := s.SubmitCode("48151"); err != nil || next != mtproto.PhasePassword {
		t.Fatal(next, err)
	}
	if err := s.SubmitPassword("pw-right-secret"); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, s, "first sync done", func(st mtproto.Status) bool {
		return st.Phase == mtproto.PhaseReady && !st.LastSync.IsZero()
	})
	list := s.cfg.Accounts()
	if len(list) != 1 || list[0].ID != 7 || list[0].Alias != "Work" {
		t.Fatalf("%+v", list)
	}
	if data, err := s.vault.Account(7).SessionStorage().LoadSession(t.Context()); err != nil || string(data) != "fake-session" {
		t.Fatal("session not stored", err)
	}
	if len(fake.unexpected) > 0 {
		t.Fatal(fake.unexpected)
	}
	for _, name := range []string{LogFileName, config.FileName} {
		raw, err := os.ReadFile(filepath.Join(s.cfg.Dir(), name))
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{testPhone[1:], "48151", "phone-hash-secret", "pw-right-secret"} {
			if strings.Contains(string(raw), secret) {
				t.Errorf("%s holds %q", name, secret)
			}
		}
	}
}

// Closing the sign-in window tells Telegram that the code is not needed.
func TestCancelAddAccountReleasesTheCode(t *testing.T) {
	fake := &fakeTelegram{}
	s, _, _, _ := offlineEngine(t, fake)
	if _, err := s.StartPhoneLogin("", testPhone); err != nil {
		t.Fatal(err)
	}
	if err := s.CancelAddAccount(); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if !slices.Contains(fake.calls, "auth.cancelCode") {
		t.Fatal(fake.calls)
	}
}

// Signing in to an account that is live here already leaves it alone.
func TestPhoneLoginOfALiveAccountKeepsIt(t *testing.T) {
	fake := &fakeTelegram{noPassword: true}
	s, _, done, _ := offlineEngine(t, fake)
	if _, err := s.StartPhoneLogin("Work", testPhone); err != nil {
		t.Fatal(err)
	}
	if next, err := s.SubmitCode("48151"); err != nil || next != mtproto.PhaseVerifying {
		t.Fatal(next, err)
	}
	waitStatus(t, s, "ready", func(st mtproto.Status) bool { return st.Phase == mtproto.PhaseReady && !st.LastSync.IsZero() })
	first, _ := s.manager.Get(7)

	fake.mu.Lock()
	fake.signedIn = false // the second connection starts signed out
	fake.mu.Unlock()
	if _, err := s.StartPhoneLogin("Again", testPhone); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SubmitCode("48151"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; loginCode(err) != mtproto.ClassAlreadyConnected {
		t.Fatal(err)
	}
	if st := s.AddAccountStatus().Telegram; !st.LoginFailed || st.ErrorCode != mtproto.ClassAlreadyConnected {
		t.Fatalf("%+v", st)
	}
	now, _ := s.manager.Get(7)
	if now.Runner != first.Runner || now.Context.Err() != nil || now.Alias != "Work" {
		t.Fatal("the live account was touched")
	}
	fake.mu.Lock()
	revoked := slices.Contains(fake.calls, "auth.logOut")
	fake.mu.Unlock()
	if !revoked {
		t.Fatal("the second session stays signed in at Telegram")
	}
}

// Quitting while the code is awaited cancels it before disconnecting.
func TestShutdownReleasesTheCode(t *testing.T) {
	fake := &fakeTelegram{}
	s, _, _, _ := offlineEngine(t, fake)
	if _, err := s.StartPhoneLogin("", testPhone); err != nil {
		t.Fatal(err)
	}
	s.Shutdown()
	if !slices.Contains(fake.calls, "auth.cancelCode") {
		t.Fatal(fake.calls)
	}
	if _, err := s.StartPhoneLogin("", testPhone); !errors.Is(err, mtproto.ErrNotReady) {
		t.Fatal(err)
	}
}

// A refused second number must not rename the sign-in under way.
func TestRefusedNumberKeepsTheAlias(t *testing.T) {
	s, _ := newService(t) // stays in PhaseConnecting
	first := make(chan error, 1)
	go func() { _, err := s.StartPhoneLogin("First", testPhone); first <- err }()
	for started := false; !started; time.Sleep(5 * time.Millisecond) {
		s.lifecycle.Lock()
		started = s.pending != nil && s.pending.started
		s.lifecycle.Unlock()
	}
	time.Sleep(50 * time.Millisecond) // the first number is queued now
	if _, err := s.StartPhoneLogin("Second", testPhone); loginCode(err) != mtproto.ClassLoginBusy {
		t.Fatal(err)
	}
	if alias := s.pending.alias.Load(); alias != nil {
		t.Fatalf("named %q before any number was used", *alias)
	}
	if err := s.CancelAddAccount(); err != nil {
		t.Fatal(err)
	}
	if err := <-first; err == nil {
		t.Fatal("no code was sent")
	}
}
