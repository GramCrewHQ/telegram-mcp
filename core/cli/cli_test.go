package cli

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUsageAndVersion(t *testing.T) {
	var out, errb bytes.Buffer
	if code := Main(nil, nil, &out, &errb); code != 2 || !strings.Contains(errb.String(), "gramcrew mcp ") {
		t.Fatalf("%d %s", code, errb.String())
	}
	out.Reset()
	if code := Main([]string{"version"}, nil, &out, &errb); code != 0 || !strings.HasPrefix(out.String(), "gramcrew ") {
		t.Fatal(out.String())
	}
	if code := Main([]string{"bogus"}, nil, &out, &errb); code != 2 {
		t.Fatal(code)
	}
}

func TestChatsAndAllow(t *testing.T) {
	t.Setenv("GRAMCREW_HOME", t.TempDir())
	var out, errb bytes.Buffer
	if code := Main([]string{"chats"}, nil, &out, &errb); code != 0 || !strings.Contains(out.String(), "No chats yet") {
		t.Fatalf("%d %s %s", code, out.String(), errb.String())
	}
	if code := Main([]string{"allow", "123"}, nil, &out, &errb); code != 1 || !strings.Contains(errb.String(), "unknown chat") {
		t.Fatalf("allowing an unknown chat must fail loudly: %s", errb.String())
	}
	errb.Reset()
	if code := Main([]string{"allow", "abc"}, nil, &out, &errb); code != 1 {
		t.Fatal("non-numeric id")
	}
	out.Reset()
	if code := Main([]string{"allow", "none"}, nil, &out, &errb); code != 0 || !strings.Contains(out.String(), "0 chat(s)") {
		t.Fatal(out.String(), errb.String())
	}
}

func TestPrintQR(t *testing.T) {
	var out bytes.Buffer
	printQR(&out, "tg://login?token=abc")
	if lines := strings.Count(out.String(), "\n"); lines < 10 {
		t.Fatal(out.String())
	}
}

func TestAccountCommands(t *testing.T) {
	t.Setenv("GRAMCREW_HOME", t.TempDir())
	var out, errs bytes.Buffer
	if code := Main([]string{"accounts"}, nil, &out, &errs); code != 0 || !strings.Contains(out.String(), "[]") {
		t.Fatal(code, errs.String())
	}
	for _, args := range [][]string{{"login", "--alias"}, {"logout"}, {"logout", "Ghost"}, {"accounts", "bad"}} {
		if Main(args, nil, &out, &errs) == 0 {
			t.Fatal("unexpected success", args)
		}
	}
}

func TestLogoutWhenRegistryExceedsLimit(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GRAMCREW_HOME", dir)
	t.Setenv(EnvKeyringDir, t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	input := fmt.Sprintf(`{"mcp_port":%d,"max_accounts":1,"accounts":[{"id":1,"enabled":true},{"id":2,"alias":"Work","enabled":true}]}`, port)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	if code := Main([]string{"logout", "Work"}, nil, &out, &errs); code != 0 {
		t.Fatal(code, errs.String())
	}
	out.Reset()
	if code := Main([]string{"accounts"}, nil, &out, &errs); code != 0 || strings.Contains(out.String(), "Work") || !strings.Contains(out.String(), `"account_id":1`) {
		t.Fatal(code, out.String(), errs.String())
	}
}
