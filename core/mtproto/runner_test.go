package mtproto

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gotd/td/tgerr"
)

func TestSubmitPasswordWaitsForVerdict(t *testing.T) {
	r := NewRunner(RunnerOptions{})
	go func() {
		pw, err := r.waitPassword(context.Background())
		if err != nil || pw != "hunter2" {
			t.Errorf("got %q %v", pw, err)
		}
		time.Sleep(50 * time.Millisecond) // the SRP check would run here
		r.answerPassword(tgerr.New(400, "PASSWORD_HASH_INVALID"))
	}()
	waitPhase(t, r, PhasePassword)
	start := time.Now()
	if err := r.SubmitPassword(context.Background(), "hunter2"); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("SubmitPassword must return the check result, got %v", err)
	}
	if time.Since(start) < 50*time.Millisecond {
		t.Fatal("SubmitPassword returned before the password was checked")
	}
}

func TestCancelLoginLeavesPasswordStep(t *testing.T) {
	r := NewRunner(RunnerOptions{})
	done := make(chan error, 1)
	go func() { _, err := r.waitPassword(context.Background()); done <- err }()
	waitPhase(t, r, PhasePassword)
	if err := r.CancelLogin(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrLoginCancelled) {
			t.Fatalf("got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("password step did not end")
	}
	if err := NewRunner(RunnerOptions{}).CancelLogin(); err == nil {
		t.Fatal("cancel outside the password step must fail loudly")
	}
}

func waitPhase(t *testing.T, r *Runner, p Phase) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if r.Status().Phase == p {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("phase %s never reached", p)
}
