package mcp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func fixed(endpoint, token string) Resolve {
	return func(context.Context) (Target, error) { return Target{Endpoint: endpoint, Token: token}, nil }
}

// The instance behind the proxy can change while an AI app keeps running:
// the desktop app opens, or the process that held Telegram ends.
func TestProxyMovesToTheNextInstance(t *testing.T) {
	first, _, _ := setup(t)
	second, _, _ := setup(t)
	one, two := httptest.NewServer(first.HTTPHandler("one")), httptest.NewServer(second.HTTPHandler("two"))
	defer two.Close()
	targets := []Target{{Endpoint: one.URL + "/mcp", Token: "one"}, {Endpoint: two.URL + "/mcp", Token: "two"}}
	asked := 0
	resolve := func(context.Context) (Target, error) { asked++; return targets[min(asked, 2)-1], nil }

	in, feed := io.Pipe()
	answers, out := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- RunProxy(t.Context(), in, out, resolve, one.Client()) }()
	ask := func(line string) string {
		_, _ = io.WriteString(feed, line+"\n")
		buf := make([]byte, 64<<10)
		n, _ := answers.Read(buf)
		return string(buf[:n])
	}
	if got := ask(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"Claude"}}}`); !strings.Contains(got, `"id":1`) {
		t.Fatal(got)
	}
	one.Close()
	if got := ask(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_accounts","arguments":{}}}`); !strings.Contains(got, `"id":2`) || !strings.Contains(got, `"isError":false`) {
		t.Fatal(got)
	}
	if asked != 2 {
		t.Fatalf("resolved %d times", asked)
	}
	// The new instance logs the call under the AI's own name.
	if log := second.Activity().List(); len(log) != 1 || log[0].ClientName != "Claude" {
		t.Fatalf("%+v", log)
	}
	_ = feed.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestProxyReportsAFailedStart(t *testing.T) {
	var out bytes.Buffer
	resolve := func(context.Context) (Target, error) { return Target{}, errors.New("keychain locked") }
	in := strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" + `{"jsonrpc":"2.0","id":3,"method":"ping"}` + "\n")
	if err := RunProxy(context.Background(), in, &out, resolve, nil); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); strings.Count(s, "\n") != 1 || !strings.Contains(s, `"id":3`) || !strings.Contains(s, "keychain locked") {
		t.Fatal(s)
	}
}

// SIGTERM must end the process even if the AI app keeps stdin open.
func TestProxyStopsWithItsContext(t *testing.T) {
	in, feed := io.Pipe()
	defer feed.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RunProxy(ctx, in, io.Discard, fixed("http://127.0.0.1:1/mcp", "x"), nil) }()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting for stdin")
	}
}
