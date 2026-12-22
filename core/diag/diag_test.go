package diag

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixed() time.Time { return time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC) }

func TestLogScrubsSecretsAndStaysSmall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gramcrew.log")
	l, err := Open(path, 4096, fixed)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.Redact("hunter2-token")
	l.Printf("auth: Bearer %s failed", "hunter2-token")
	l.Printf("key %s", strings.Repeat("ab", 40))
	l.Printf("session %s", strings.Repeat("QUJD", 15))
	l.Printf("2FA: rpc error code 400: PASSWORD_HASH_INVALID\nsecond line")
	l.Printf("update: GET https://user:pw@mirror.example/latest.json?key=abc failed; sync 123456789: boom")
	got, err := l.Tail(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"hunter2-token", strings.Repeat("ab", 40), strings.Repeat("QUJD", 15), "mirror.example", "key=abc", "123456789"} {
		if strings.Contains(got, leak) {
			t.Fatalf("log leaks %q:\n%s", leak, got)
		}
	}
	if !strings.Contains(got, "2026-12-21T09:00:00Z 2FA: rpc error code 400: PASSWORD_HASH_INVALID | second line\n") {
		t.Fatalf("unexpected log:\n%s", got)
	}

	for i := 0; i < 500; i++ {
		l.Printf("line %d %s", i, strings.Repeat("x", 30))
	}
	size := func(p string) int64 {
		info, err := os.Stat(p)
		if err != nil {
			return 0
		}
		return info.Size()
	}
	if total := size(path) + size(path+".1"); total > 4096 {
		t.Fatalf("log uses %d bytes, cap is 4096", total)
	}
	tail, _ := l.Tail(100)
	if !strings.HasSuffix(tail, "line 499 "+strings.Repeat("x", 30)+"\n") || !strings.HasPrefix(tail, "2026") {
		t.Fatalf("tail must end with the newest whole lines: %q", tail)
	}
}

func TestNilLogIsSilent(t *testing.T) {
	var l *Log
	l.Printf("nothing %d", 1)
	if s, err := l.Tail(10); s != "" || err != nil {
		t.Fatal(s, err)
	}
}
