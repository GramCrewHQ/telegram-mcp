// Package diag keeps a small local debug log (~/.gramcrew/gramcrew.log) so a
// problem on a user's computer can be diagnosed from one copied text.
//
// Callers log states and error codes only, never passwords, tokens or session
// keys. As a backstop every line is scrubbed: registered secrets and any long
// hex or base64 run are replaced before the line reaches the disk.
package diag

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

// MaxBytes caps the log on disk: the current file plus one rotated file.
const MaxBytes = 2 << 20

// Log is an append-only, size-capped log file. A nil *Log discards everything.
type Log struct {
	mu      sync.Mutex
	path    string
	max     int64
	now     func() time.Time
	f       *os.File
	size    int64
	secrets []string
}

// Open appends to path, keeping at most max bytes across path and path.1.
func Open(path string, max int64, now func() time.Time) (*Log, error) {
	if max <= 0 || now == nil {
		return nil, fmt.Errorf("diag: invalid options for %s", path)
	}
	l := &Log{path: path, max: max, now: now}
	if err := l.openLocked(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *Log) openLocked() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	l.f, l.size = f, info.Size()
	return nil
}

// Path is the log file.
func (l *Log) Path() string { return l.path }

// Redact registers a secret (such as the MCP token) that must never be written.
func (l *Log) Redact(secret string) {
	if l == nil || len(secret) < 4 {
		return
	}
	l.mu.Lock()
	l.secrets = append(l.secrets, secret)
	l.mu.Unlock()
}

// longRun matches values that look like keys, tokens or hashes; urls and
// ids catch addresses (which may carry credentials) and user or chat ids.
var (
	longRun = regexp.MustCompile(`[A-Fa-f0-9]{32,}|[A-Za-z0-9+/_=-]{40,}`)
	urls    = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://\S+`)
	ids     = regexp.MustCompile(`\d{6,}`)
)

// Printf writes one timestamped line. Write errors are ignored on purpose:
// the debug log must never take the app down.
func (l *Log) Printf(format string, args ...any) {
	if l == nil {
		return
	}
	msg := fmt.Sprintf(format, args...)
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.secrets {
		msg = strings.ReplaceAll(msg, s, "[redacted]")
	}
	msg = urls.ReplaceAllString(msg, "[url]")
	msg = longRun.ReplaceAllString(msg, "[redacted]")
	msg = ids.ReplaceAllString(msg, "[n]")
	msg = strings.ReplaceAll(strings.TrimRight(msg, "\n"), "\n", " | ")
	line := l.now().Format(time.RFC3339) + " " + msg + "\n"
	if l.f == nil {
		return
	}
	if l.size+int64(len(line)) > l.max/2 {
		_ = l.f.Close()
		l.f = nil
		_ = os.Rename(l.path, l.path+".1")
		if l.openLocked() != nil {
			return
		}
	}
	n, _ := io.WriteString(l.f, line)
	l.size += int64(n)
}

// Tail returns up to n bytes from the end of the log (older file first).
func (l *Log) Tail(n int64) (string, error) {
	if l == nil {
		return "", nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []byte
	for _, p := range []string{l.path + ".1", l.path} {
		b, err := os.ReadFile(p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		out = append(out, b...)
	}
	if int64(len(out)) > n {
		out = out[int64(len(out))-n:]
		if i := strings.IndexByte(string(out), '\n'); i >= 0 {
			out = out[i+1:] // start at a whole line
		}
	}
	return string(out), nil
}

// Close closes the file; later writes are dropped.
func (l *Log) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}
