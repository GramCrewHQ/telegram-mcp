package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/attach"
)

// draft_reply, read_attachment and get_chat_thread with before_id are the only
// calls that ask Telegram for something. An AI that calls them in a loop would get
// the account limited, and with it the app ID that everybody shares. The others
// read the local index and have no limit.
const (
	draftsPerMinute = 15              // per account
	draftRepeat     = 5 * time.Second // the same draft again is not sent
	draftTimeout    = 30 * time.Second

	filesPerMinute = 20               // per account
	filesAtOnce    = 2                // per account
	fileTimeout    = 55 * time.Second // 10 MB take a while; many AI apps give up after 60 s

	pagesPerMinute = 30 // per account, one request each
	pageTimeout    = 30 * time.Second

	fileKept  = 5 * time.Minute // how long a file is answered from memory
	keptFiles = 32
	keptBytes = 32 << 20
)

// liveCalls guards the calls that reach Telegram.
type liveCalls struct {
	now                                    func() time.Time
	draftTimeout, fileTimeout, pageTimeout time.Duration

	mu      sync.Mutex
	slots   map[int64]chan struct{} // downloads of each account
	drafts  window
	files   window
	pages   window
	chats   map[chatKey]*lastDraft
	loading map[fileKey]chan struct{} // closed when the download ended
	cache   fileCache
}

func newLiveCalls(now func() time.Time) *liveCalls {
	return &liveCalls{
		now: now, draftTimeout: draftTimeout, fileTimeout: fileTimeout, pageTimeout: pageTimeout,
		slots:  map[int64]chan struct{}{},
		drafts: window{max: draftsPerMinute}, files: window{max: filesPerMinute}, pages: window{max: pagesPerMinute},
		chats: map[chatKey]*lastDraft{}, loading: map[fileKey]chan struct{}{},
	}
}

// window allows max calls in any minute, for each account.
type window struct {
	max   int
	calls map[int64][]time.Time
}

// wait is how long until the next call is allowed (0: now).
func (w *window) wait(account int64, now time.Time) time.Duration {
	calls := w.calls[account]
	for len(calls) > 0 && now.Sub(calls[0]) >= time.Minute {
		calls = calls[1:]
	}
	if w.calls == nil {
		w.calls = map[int64][]time.Time{}
	}
	w.calls[account] = calls
	if len(calls) < w.max {
		return 0
	}
	return time.Minute - now.Sub(calls[0])
}

// take counts a call, or returns how long it has to wait.
func (w *window) take(account int64, now time.Time) time.Duration {
	wait := w.wait(account, now)
	if wait == 0 {
		w.calls[account] = append(w.calls[account], now)
	}
	return wait
}

type chatKey struct{ account, chat int64 }

// lastDraft is what was put into a chat's input box last.
type lastDraft struct {
	text   string
	at     time.Time
	saving chan struct{} // closed when Telegram answered, nil after that
}

// draft runs save, one at a time per chat. It reports repeated instead if the
// same text was saved there moments ago and nothing else since.
func (l *liveCalls) draft(ctx context.Context, key chatKey, text string, save func() error) (repeated bool, err error) {
	for {
		l.mu.Lock()
		now := l.now()
		for k, d := range l.chats {
			if d.saving == nil && now.Sub(d.at) >= draftRepeat {
				delete(l.chats, k)
			}
		}
		last := l.chats[key]
		if last != nil && last.saving != nil {
			wait, saving := l.drafts.wait(key.account, now), last.saving
			same := last.text == text
			l.mu.Unlock()
			if wait > 0 && !same {
				return false, &limitError{"draft_reply", wait}
			}
			select {
			case <-saving:
				continue
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
		if last != nil && last.text == text {
			l.mu.Unlock()
			return true, nil
		}
		if wait := l.drafts.take(key.account, now); wait > 0 {
			l.mu.Unlock()
			return false, &limitError{"draft_reply", wait}
		}
		mine := &lastDraft{text: text, saving: make(chan struct{})}
		l.chats[key] = mine
		l.mu.Unlock()

		saved := false
		defer func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			close(mine.saving)
			mine.saving, mine.at = nil, l.now()
			if !saved { // or nobody knows
				delete(l.chats, key)
			}
		}()
		err := save()
		saved = err == nil
		return false, err
	}
}

// page counts a request for older messages, or refuses it.
func (l *liveCalls) page(account int64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if wait := l.pages.take(account, l.now()); wait > 0 {
		return &limitError{"get_chat_thread", wait}
	}
	return nil
}

// fileKey names an answer of read_attachment. The options belong to it: they
// decide what an app gets, and which text the filters leave in it.
type fileKey struct {
	account, chat int64
	message       int
	options       attach.Options
}

// file returns the content from memory, or runs load and keeps what it returns.
// The caller may change the blocks, but not the data they point to.
func (l *liveCalls) file(ctx context.Context, key fileKey, load func() ([]attach.Content, error)) ([]attach.Content, error) {
	for {
		l.mu.Lock()
		now := l.now()
		l.cache.expire(now)
		if content := l.cache.get(key, now); content != nil {
			l.mu.Unlock()
			return slices.Clone(content), nil
		}
		if loading := l.loading[key]; loading != nil {
			l.mu.Unlock()
			select {
			case <-loading:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if wait := l.files.take(key.account, now); wait > 0 {
			l.mu.Unlock()
			return nil, &limitError{"read_attachment", wait}
		}
		done := make(chan struct{})
		l.loading[key] = done
		slots := l.slots[key.account]
		if slots == nil {
			slots = make(chan struct{}, filesAtOnce)
			l.slots[key.account] = slots
		}
		l.mu.Unlock()

		var content []attach.Content
		defer func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			delete(l.loading, key)
			close(done)
			if content != nil {
				l.cache.put(key, content, l.now())
				time.AfterFunc(fileKept, l.expire) // also when nobody calls again
			}
		}()
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		loaded, err := load()
		if err != nil {
			return nil, err
		}
		content = loaded
		return slices.Clone(content), nil
	}
}

func (l *liveCalls) expire() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cache.expire(l.now())
}

// forget drops the texts and files of an account that match. Its limits stay.
func (l *liveCalls) forget(match func(account int64) bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, d := range l.chats {
		if d.saving == nil && match(k.account) {
			delete(l.chats, k)
		}
	}
	l.cache.remove(func(f keptFile) bool { return match(f.key.account) })
}

type keptFile struct {
	key     fileKey
	content []attach.Content
	size    int
	at      time.Time
}

// fileCache keeps the files that were read last, in memory only.
type fileCache struct {
	items []keptFile // the one used last comes last
	bytes int
}

func (c *fileCache) remove(match func(keptFile) bool) {
	c.items = slices.DeleteFunc(c.items, func(f keptFile) bool {
		if !match(f) {
			return false
		}
		c.bytes -= f.size
		return true
	})
}

func (c *fileCache) expire(now time.Time) {
	c.remove(func(f keptFile) bool { return now.Sub(f.at) >= fileKept })
}

func (c *fileCache) get(key fileKey, now time.Time) []attach.Content {
	i := slices.IndexFunc(c.items, func(f keptFile) bool { return f.key == key && now.Sub(f.at) < fileKept })
	if i < 0 {
		return nil
	}
	f := c.items[i]
	c.items = append(slices.Delete(c.items, i, i+1), f)
	return f.content
}

func (c *fileCache) put(key fileKey, content []attach.Content, now time.Time) {
	c.remove(func(f keptFile) bool { return f.key == key })
	size := 0
	for _, b := range content {
		size += len(b.Text) + len(b.Data)
		if b.Resource != nil {
			size += len(b.Resource.Blob)
		}
	}
	if size > keptBytes {
		return
	}
	for len(c.items) >= keptFiles || c.bytes+size > keptBytes {
		c.bytes -= c.items[0].size
		c.items = slices.Delete(c.items, 0, 1)
	}
	c.items = append(c.items, keptFile{key, content, size, now})
	c.bytes += size
}

// limitError refuses a call over the limit of GramCrew itself.
type limitError struct {
	tool string
	wait time.Duration
}

func (e *limitError) Error() string {
	return rateLimited("Too many "+e.tool+" calls in one minute. GramCrew limits them to protect the Telegram account.", e.wait)
}

func rateLimited(why string, wait time.Duration) string {
	seconds := int64((wait + time.Second - 1) / time.Second)
	return fmt.Sprintf("RATE_LIMITED: %s Stop calling this tool in a loop. Wait at least %d seconds before you try again, or tell the user. retry_after_seconds=%d", why, seconds, seconds)
}

// liveError is what the AI is told if it called too often or has to wait. nil:
// it is another kind of error.
func liveError(ctx context.Context, err error) error {
	var limited *limitError
	var later interface{ RetryAfter() time.Duration } // mtproto.RetryLaterError
	switch {
	case errors.As(err, &limited):
		return limited
	case errors.As(err, &later):
		return errors.New(rateLimited("Telegram asked this account to slow down.", later.RetryAfter()))
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return errors.New("TIMEOUT: Telegram did not answer in time. Stop calling this tool in a loop. Try again once at most, then tell the user.")
	}
	return nil
}
