package accounts

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/GramCrewHQ/telegram-mcp/core/config"
)

func TestLimitOverrideAndIndexOwnership(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, config.FileName), []byte(`{"max_accounts":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(dir, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	m := New(cfg)
	list := []config.Account{{ID: 1, Enabled: true}, {ID: 2, Enabled: true}}
	var limit *LimitError
	if !errors.As(m.CheckLimit(list), &limit) || limit.Limit != 1 || limit.Code != "account_limit" {
		t.Fatal("missing structured account limit")
	}
	list[0].SyncPaused = true
	if err := m.CheckLimit(list); err != nil {
		t.Fatal(err)
	}
	st, err := m.Open(2)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetAccount(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Open(2); err == nil {
		t.Fatal("accepted foreign index")
	}
}

func TestRetireCancelsAndDrainsCalls(t *testing.T) {
	r := NewRuntime(t.Context())
	release, err := r.Acquire()
	if err != nil {
		t.Fatal(err)
	}
	drained := make(chan struct{})
	go func() { r.Drain(); close(drained) }()
	<-r.Calls.Done()
	if _, err := r.Acquire(); err == nil {
		t.Fatal("accepted a call while retiring")
	}
	select {
	case <-drained:
		t.Fatal("drained while a call was in flight")
	default:
	}
	release()
	<-drained
	if r.Context.Err() != nil {
		t.Fatal("runner needed for logout")
	}
	r.Stop()
}
