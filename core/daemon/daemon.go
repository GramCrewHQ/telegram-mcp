// Package daemon lets several GramCrew programs share one data directory
// without opening Telegram or the index twice.
//
// One program at a time owns the directory (Claim holds an OS file lock on
// daemon.lock, released by the system even after a crash). The owner serves a
// small HTTP API on loopback and announces it in daemon.json, which holds the
// address and a random token for this run. Everyone else calls Discover and
// uses that API; ErrNotRunning tells them to work on their own.
package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/filelock"
	"github.com/GramCrewHQ/telegram-mcp/core/vault"
)

// Files inside the data dir.
const (
	FileName = "daemon.json"
	lockName = "daemon.lock"
)

const (
	// ProbeTimeout bounds how long Discover waits for the daemon to answer.
	ProbeTimeout = 300 * time.Millisecond
	// claimPatience is how long Claim waits for an owner that is starting,
	// stopping or stepping aside.
	claimPatience = 10 * time.Second
	drainTimeout  = 2 * time.Second
)

var (
	// ErrNotRunning: nobody serves this data dir; work standalone.
	ErrNotRunning = errors.New("no GramCrew instance is running")
	// ErrRunning: another program owns this data dir.
	ErrRunning = errors.New("another GramCrew instance is running")
	// ErrUnauthorized: the daemon refused the token in daemon.json.
	ErrUnauthorized = errors.New("the running GramCrew instance rejected the token in " + FileName)
	// ErrUntrusted: daemon.json is damaged, or not something GramCrew wrote.
	ErrUntrusted = errors.New(FileName + " can't be trusted")
)

// Info is the content of daemon.json.
type Info struct {
	PID       int       `json:"pid"`
	Addr      string    `json:"addr"`  // loopback IP and port
	Token     string    `json:"token"` // 32 random bytes in hex, new on every start
	Version   string    `json:"version"`
	StartedAt time.Time `json:"started_at"`
}

func (i Info) validate() error {
	switch token, err := hex.DecodeString(i.Token); {
	case err != nil || len(token) != 32:
		return errors.New("malformed token")
	case i.PID <= 0:
		return errors.New("malformed pid")
	}
	return checkLoopback(i.Addr, false)
}

// checkLoopback accepts literal loopback addresses only: a name could
// resolve to another machine.
func checkLoopback(addr string, anyPort bool) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("malformed address %q", addr)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsLoopback() {
		return fmt.Errorf("%q is not a loopback address", host)
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 && !anyPort {
		return fmt.Errorf("malformed port %q", port)
	}
	return nil
}

func readInfo(dir string) (Info, error) {
	f, err := os.Open(filepath.Join(dir, FileName))
	if os.IsNotExist(err) {
		return Info{}, ErrNotRunning
	}
	if err != nil {
		return Info{}, err
	}
	defer f.Close()
	if err := checkPrivate(f); err != nil {
		return Info{}, fmt.Errorf("%w: %v", ErrUntrusted, err)
	}
	var i Info
	if err := json.NewDecoder(f).Decode(&i); err != nil {
		return Info{}, fmt.Errorf("%w: it is not valid JSON", ErrUntrusted)
	}
	if err := i.validate(); err != nil {
		return Info{}, fmt.Errorf("%w: %v", ErrUntrusted, err)
	}
	return i, nil
}

// Instance is the ownership of a data dir.
type Instance struct {
	dir  string
	lock *os.File

	mu        sync.Mutex
	srv       *http.Server
	published bool
	closed    bool
}

// TryClaim takes ownership of dir, or returns ErrRunning at once.
func TryClaim(dir string) (*Instance, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, lockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	// A concurrent Discover holds the lock for an instant; look again.
	ok := false
	for try := 0; try < 4 && !ok; try++ {
		if try > 0 {
			time.Sleep(10 * time.Millisecond)
		}
		if ok, err = filelock.Try(f, true); err != nil {
			break
		}
	}
	if err != nil || !ok {
		_ = f.Close()
		if err != nil {
			return nil, fmt.Errorf("could not lock %s: %w", dir, err)
		}
		return nil, ErrRunning
	}
	// Whatever is left in daemon.json belongs to an owner that crashed.
	_ = os.Remove(filepath.Join(dir, FileName))
	return &Instance{dir: dir, lock: f}, nil
}

// Claim is TryClaim for programs that are meant to stay (the desktop app,
// `gramcrew serve`): it asks a temporary owner to step aside and waits for
// one that is starting or stopping.
func Claim(ctx context.Context, dir string) (*Instance, error) {
	ctx, cancel := context.WithTimeout(ctx, claimPatience)
	defer cancel()
	for {
		i, err := TryClaim(dir)
		if !errors.Is(err, ErrRunning) {
			return i, err
		}
		if c, derr := Discover(ctx, dir); derr == nil {
			if stays, yerr := c.yield(ctx); yerr == nil && stays {
				return nil, fmt.Errorf("%w (pid %d)", ErrRunning, c.info.PID)
			}
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// held reports whether some program owns dir.
func held(dir string) (bool, error) {
	f, err := os.OpenFile(filepath.Join(dir, lockName), os.O_RDWR, 0)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close() // releases the lock
	free, err := filelock.Try(f, false)
	return !free, err
}

// Options configures the API of an owner.
type Options struct {
	Version string
	// Addr is where to listen: loopback only, a free port by default.
	Addr string
	// MCPEndpoint is the address AI clients are configured with (for Status).
	MCPEndpoint string
	Backend     Backend
	// MCP builds the handler for /mcp, protected by token
	// (mcp.Server.HTTPHandler).
	MCP func(token string) http.Handler
	// OnYield makes this a temporary owner: it is called once when a program
	// that is meant to stay wants the data dir, and must end in Close.
	OnYield func()
}

// Serve starts the API and announces it in daemon.json.
func (i *Instance) Serve(o Options) error {
	if o.Backend == nil || o.MCP == nil {
		return errors.New("daemon: a backend and an MCP handler are required")
	}
	if o.Addr == "" {
		o.Addr = "127.0.0.1:0"
	}
	if err := checkLoopback(o.Addr, true); err != nil {
		return fmt.Errorf("daemon: %w", err)
	}
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		return err
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.closed || i.srv != nil {
		return errors.New("daemon: already serving or closed")
	}
	ln, err := net.Listen("tcp", o.Addr)
	if err != nil {
		return err
	}
	info := Info{PID: os.Getpid(), Addr: ln.Addr().String(), Token: hex.EncodeToString(token), Version: o.Version, StartedAt: time.Now().UTC()}
	raw, err := json.MarshalIndent(info, "", "  ")
	if err == nil {
		err = vault.WriteFileAtomic(filepath.Join(i.dir, FileName), append(raw, '\n'), 0o600)
	}
	if err != nil {
		_ = ln.Close()
		return err
	}
	i.srv = &http.Server{Handler: handler(info, o), ReadHeaderTimeout: 5 * time.Second}
	i.published = true
	go func(srv *http.Server) { _ = srv.Serve(ln) }(i.srv)
	return nil
}

// Unpublish removes daemon.json and stops the API after the requests in
// progress, but keeps ownership: the caller closes Telegram and the index
// before Close lets the next owner in.
func (i *Instance) Unpublish() {
	i.mu.Lock()
	srv, published := i.srv, i.published
	i.published = false
	i.mu.Unlock()
	if !published {
		return
	}
	_ = os.Remove(filepath.Join(i.dir, FileName))
	ctx, cancel := context.WithTimeout(context.Background(), drainTimeout)
	defer cancel()
	if srv.Shutdown(ctx) != nil {
		_ = srv.Close()
	}
}

// Close gives up ownership. It is safe to call more than once.
func (i *Instance) Close() error {
	i.Unpublish()
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.closed {
		return nil
	}
	i.closed = true
	return i.lock.Close() // closing the file releases the lock
}
