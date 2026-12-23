package mcp

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// Sign-out wipes the local data; a tool call still running for the old
// account must not write anything (activity, counters, events) after that.
func TestResetStopsInFlightCallsBeforeTheWipe(t *testing.T) {
	started := make(chan struct{})
	var returned, wroteAfterWipe atomic.Bool
	var wiped atomic.Bool
	slow := func(ctx context.Context, _ json.RawMessage) (string, error) {
		close(started)
		select {
		case <-ctx.Done(): // cancelled by Reset
		case <-time.After(5 * time.Second):
		}
		noteSummary(ctx, "Read the old account's chat")
		if wiped.Load() {
			wroteAfterWipe.Store(true)
		}
		returned.Store(true)
		return "", ctx.Err()
	}
	s, err := NewServer("t", "0", "", []ToolDef{{Name: "slow"}}, map[string]Handler{"slow": textTool(slow)})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.HTTPHandler("tok"))
	defer ts.Close()
	done := make(chan struct{})
	go func() { rpc(t, ts.URL+"/mcp", "", toolCall("slow", map[string]any{})); close(done) }()
	<-started

	begin := time.Now()
	s.Reset(func() {
		if !returned.Load() {
			t.Error("the wipe ran while a call for the old account was still running")
		}
		wiped.Store(true)
	})
	if time.Since(begin) > 2*time.Second {
		t.Fatal("Reset must cancel running calls, not wait them out")
	}
	<-done
	if wroteAfterWipe.Load() {
		t.Fatal("a call wrote after the wipe")
	}
	if n := len(s.Activity().List()); n != 0 {
		t.Fatalf("the old account's calls must not survive sign-out: %+v", s.Activity().List())
	}
	// The next call works normally.
	ok := func(ctx context.Context, _ json.RawMessage) (string, error) { return "fine", ctx.Err() }
	s.handlers["slow"] = textTool(ok)
	rpc(t, ts.URL+"/mcp", "", toolCall("slow", map[string]any{}))
	if l := s.Activity().List(); len(l) != 1 || l[0].Status != StatusOK {
		t.Fatalf("calls after sign-out run with a live context: %+v", l)
	}
}
