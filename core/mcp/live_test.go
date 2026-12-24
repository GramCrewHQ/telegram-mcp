package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/attach"
	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/safety"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

type draftFunc func(ctx context.Context, text string) error

func (f draftFunc) SaveDraft(ctx context.Context, _ store.Chat, text string) error {
	return f(ctx, text)
}

type fileFunc func(ctx context.Context, id int) (attach.Result, error)

func (f fileFunc) ReadAttachment(ctx context.Context, _ store.Chat, id int, _ attach.Options) (attach.Result, error) {
	return f(ctx, id)
}

func file(size int) attach.Result {
	return attach.Result{Content: []attach.Content{attach.Text("head"), {Type: "image", Data: make([]byte, size)}}}
}

// live is a server with two accounts that have the same chats and a clock.
type live struct {
	*Server
	st      *store.Store
	clock   atomic.Pointer[time.Time]
	filters safety.Filters
}

func (l *live) pass(d time.Duration) { n := l.clock.Load().Add(d); l.clock.Store(&n) }

func liveServer(t *testing.T, d Drafter, f AttachmentReader) *live {
	t.Helper()
	_, st, _ := setup(t)
	if err := st.SetSelected(context.Background(), []int64{1, -1000000000002}); err != nil {
		t.Fatal(err)
	}
	l := &live{st: st, filters: safety.DefaultFilters()}
	start := now
	l.clock.Store(&start)
	var list []Account
	for i, name := range []string{"Work", "Home"} {
		list = append(list, Account{Info: config.Account{ID: int64(i + 1), Alias: name, Enabled: true}, Store: st,
			Drafter: func() (Drafter, error) { return d, nil }, Attachments: func() (AttachmentReader, error) { return f, nil }})
	}
	s, err := NewCoreServer("test", Deps{Accounts: func() []Account { return list }, Now: func() time.Time { return *l.clock.Load() }, Filters: func() safety.Filters { return l.filters }})
	if err != nil {
		t.Fatal(err)
	}
	l.Server = s
	return l
}

func draftArgs(account string, chat int64, text string) map[string]any {
	return map[string]any{"account": account, "chat_id": chat, "text": text}
}

func fileArgs(account string, id int) map[string]any {
	return map[string]any{"account": account, "chat_id": 1, "message_id": id}
}

func wantRefused(t *testing.T, text string, isErr bool, seconds int) {
	t.Helper()
	if !isErr || !strings.HasPrefix(text, "RATE_LIMITED: ") || !strings.Contains(text, fmt.Sprintf("retry_after_seconds=%d", seconds)) || !strings.Contains(text, "Stop") {
		t.Fatalf("want a refusal for %d seconds, got %v %s", seconds, isErr, text)
	}
}

func TestLocalToolsHaveNoLimit(t *testing.T) {
	l := liveServer(t, nil, nil)
	fill(t, l.st, store.Message{Text: "quote"})
	for tool, args := range map[string]map[string]any{
		"list_accounts": {}, "list_connected_chats": {}, "get_daily_brief": {},
		"search_messages": {"query": "quote"}, "get_chat_thread": {"chat_id": 1, "account": "Work"},
	} {
		for i := range 100 {
			if text, isErr := call(t, l.Server, tool, args); isErr {
				t.Fatalf("%s, call %d: %s", tool, i+1, text)
			}
		}
	}
}

func TestSameDraftIsSavedOnce(t *testing.T) {
	var saved []string
	var fail error
	l := liveServer(t, draftFunc(func(_ context.Context, text string) error { saved = append(saved, text); return fail }), nil)
	save := func(args map[string]any, want int) string {
		t.Helper()
		text, isErr := call(t, l.Server, "draft_reply", args)
		if isErr != (fail != nil) || len(saved) != want {
			t.Fatalf("%d saved, want %d: %s", len(saved), want, text)
		}
		return text
	}
	save(draftArgs("Work", 1, "hi"), 1)
	if text := save(draftArgs("Work", 1, " hi "), 1); !strings.Contains(text, `"draft_saved":true`) || !strings.Contains(text, "already") {
		t.Error(text)
	}
	save(draftArgs("Home", 1, "hi"), 2)              // another account
	save(draftArgs("Work", -1000000000002, "hi"), 3) // another chat
	save(draftArgs("Work", 1, "hello"), 4)
	save(draftArgs("Work", 1, "hi"), 5) // "hello" is in the chat now
	l.pass(draftRepeat - time.Millisecond)
	save(draftArgs("Work", 1, "hi"), 5)
	l.pass(time.Millisecond)
	save(draftArgs("Work", 1, "hi"), 6) // the user may have changed it
	if n, err := l.st.Counter(context.Background(), store.CounterDraftsSaved); err != nil || n != 6 {
		t.Errorf("%d drafts counted: %v", n, err)
	}
	fail = errors.New("offline")
	save(draftArgs("Work", 1, "new"), 7)
	fail = nil
	save(draftArgs("Work", 1, "new"), 8) // the first try failed
}

func TestDraftsAMinute(t *testing.T) {
	n := 0
	l := liveServer(t, draftFunc(func(context.Context, string) error { n++; return nil }), nil)
	for i := range draftsPerMinute {
		if text, isErr := call(t, l.Server, "draft_reply", draftArgs("Work", 1, fmt.Sprint("draft ", i))); isErr {
			t.Fatal(text)
		}
		l.pass(time.Second)
	}
	text, isErr := call(t, l.Server, "draft_reply", draftArgs("Work", 1, "one more"))
	wantRefused(t, text, isErr, 45)
	if n != draftsPerMinute {
		t.Fatalf("%d saved", n)
	}
	if text, isErr := call(t, l.Server, "draft_reply", draftArgs("Home", 1, "one more")); isErr {
		t.Fatal(text)
	}
	l.pass(45 * time.Second) // only the first is a minute old
	if text, isErr := call(t, l.Server, "draft_reply", draftArgs("Work", 1, "one more")); isErr {
		t.Fatal(text)
	}
	text, isErr = call(t, l.Server, "draft_reply", draftArgs("Work", 1, "and another"))
	wantRefused(t, text, isErr, 1)
}

// parallel makes n calls at once and returns how many were errors.
func (l *live) parallel(t *testing.T, n int, tool string, args func(i int) map[string]any) int {
	var wg sync.WaitGroup
	var failed atomic.Int32
	for i := range n {
		wg.Go(func() {
			if _, isErr := call(t, l.Server, tool, args(i)); isErr {
				failed.Add(1)
			}
		})
	}
	wg.Wait()
	return int(failed.Load())
}

func TestParallelCallsAreNoWayAround(t *testing.T) {
	var drafts, files, running, most atomic.Int32
	l := liveServer(t, draftFunc(func(context.Context, string) error { drafts.Add(1); time.Sleep(time.Millisecond); return nil }),
		fileFunc(func(context.Context, int) (attach.Result, error) {
			files.Add(1)
			n := running.Add(1)
			for old := most.Load(); n > old && !most.CompareAndSwap(old, n); old = most.Load() {
			}
			time.Sleep(5 * time.Millisecond)
			running.Add(-1)
			return file(1), nil
		}))
	if failed := l.parallel(t, 40, "draft_reply", func(int) map[string]any { return draftArgs("Work", 1, "same") }); failed != 0 || drafts.Load() != 1 {
		t.Errorf("the same draft: %d saved, %d failed", drafts.Load(), failed)
	}
	if failed := l.parallel(t, 40, "draft_reply", func(i int) map[string]any { return draftArgs("Home", 1, fmt.Sprint(i)) }); failed != 40-draftsPerMinute || drafts.Load() != 1+draftsPerMinute {
		t.Errorf("many drafts: %d saved, %d failed", drafts.Load(), failed)
	}
	if failed := l.parallel(t, 40, "read_attachment", func(int) map[string]any { return fileArgs("Work", 1) }); failed != 0 || files.Load() != 1 {
		t.Errorf("the same file: read %d times, %d failed", files.Load(), failed)
	}
	if failed := l.parallel(t, 40, "read_attachment", func(i int) map[string]any { return fileArgs("Home", i+1) }); failed != 40-filesPerMinute || files.Load() != 1+filesPerMinute {
		t.Errorf("many files: read %d, %d failed", files.Load(), failed)
	}
	if most.Load() != filesAtOnce {
		t.Errorf("%d downloads at once", most.Load())
	}
}

// Slow downloads of one account don't keep another one waiting, which may only
// have to hear that Telegram wants it to slow down.
func TestDownloadsOfOneAccountDoNotBlockAnother(t *testing.T) {
	started, release := make(chan struct{}, filesAtOnce), make(chan struct{})
	l := liveServer(t, nil, fileFunc(func(_ context.Context, id int) (attach.Result, error) {
		if id == 99 {
			return attach.Result{}, slowDown{errors.New("rpc error")}
		}
		started <- struct{}{}
		<-release
		return file(1), nil
	}))
	l.live.fileTimeout = time.Second
	var wg sync.WaitGroup
	for i := range filesAtOnce {
		wg.Go(func() { call(t, l.Server, "read_attachment", fileArgs("Work", i+1)) })
		<-started
	}
	text, isErr := call(t, l.Server, "read_attachment", fileArgs("Home", 99))
	close(release)
	wg.Wait()
	wantRefused(t, text, isErr, 61)
}

func TestSameFileIsReadOnce(t *testing.T) {
	n := 0
	var fail error
	l := liveServer(t, nil, fileFunc(func(context.Context, int) (attach.Result, error) { n++; return file(10), fail }))
	read := func(args map[string]any, want int) string {
		t.Helper()
		text, isErr := call(t, l.Server, "read_attachment", args)
		if isErr != (fail != nil) || n != want {
			t.Fatalf("read %d times, want %d: %s", n, want, text)
		}
		return text
	}
	first := read(fileArgs("Work", 1), 1)
	if again := read(fileArgs("Work", 1), 1); again != first || strings.Count(again, "account_id") != 1 {
		t.Errorf("%s\n%s", first, again)
	}
	read(fileArgs("Home", 1), 2)
	read(fileArgs("Work", 2), 3)
	l.filters = safety.Filters{} // what was filtered for one setting is not the answer for another
	read(fileArgs("Work", 1), 4)
	l.pass(fileKept)
	read(fileArgs("Work", 1), 5)
	l.ForgetAccount(1)
	read(fileArgs("Work", 1), 6)
	l.Reset(nil)
	read(fileArgs("Work", 1), 7)
	fail = errors.New("offline")
	read(fileArgs("Work", 9), 8)
	read(fileArgs("Work", 9), 9) // failures are not kept

	// Disconnecting a chat closes its files at once.
	if err := l.st.SetSelected(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if text, isErr := call(t, l.Server, "read_attachment", fileArgs("Work", 1)); !isErr {
		t.Error(text)
	}
}

func TestFilesAMinute(t *testing.T) {
	n := 0
	l := liveServer(t, nil, fileFunc(func(context.Context, int) (attach.Result, error) { n++; return file(1), nil }))
	for i := range filesPerMinute {
		if text, isErr := call(t, l.Server, "read_attachment", fileArgs("Work", i+1)); isErr {
			t.Fatal(text)
		}
	}
	text, isErr := call(t, l.Server, "read_attachment", fileArgs("Work", 99))
	wantRefused(t, text, isErr, 60)
	if text, isErr := call(t, l.Server, "read_attachment", fileArgs("Work", 1)); isErr || n != filesPerMinute {
		t.Fatal("a file that is still here costs nothing: ", text)
	}
}

func TestKeptFilesAreBounded(t *testing.T) {
	c := fileCache{}
	put := func(id, size int) { c.put(fileKey{message: id}, file(size).Content, now) }
	for i := range 2 * keptFiles {
		put(i, 1)
	}
	if len(c.items) != keptFiles || c.bytes > keptFiles*100 {
		t.Fatal(len(c.items), c.bytes)
	}
	if c.get(fileKey{message: 0}, now) != nil || c.get(fileKey{message: keptFiles}, now) == nil {
		t.Fatal("the one used last has to stay")
	}
	put(-1, keptBytes-1000)
	if c.bytes > keptBytes || c.get(fileKey{message: -1}, now) == nil || c.get(fileKey{message: keptFiles}, now) == nil {
		t.Fatal(len(c.items), c.bytes)
	}
	put(-2, keptBytes+1)
	if c.get(fileKey{message: -2}, now) != nil || c.get(fileKey{message: -1}, now) == nil {
		t.Fatal("too large to keep")
	}
	c.expire(now.Add(fileKept))
	if len(c.items) != 0 || c.bytes != 0 {
		t.Fatal(len(c.items), c.bytes)
	}
}

type slowDown struct{ error }

func (slowDown) RetryAfter() time.Duration { return 61 * time.Second }

func TestTelegramsWaitIsPassedOn(t *testing.T) {
	err := fmt.Errorf("wrapped: %w", slowDown{errors.New("rpc error")})
	l := liveServer(t, draftFunc(func(context.Context, string) error { return err }), fileFunc(func(context.Context, int) (attach.Result, error) { return attach.Result{}, err }))
	text, isErr := call(t, l.Server, "draft_reply", draftArgs("Work", 1, "hi"))
	wantRefused(t, text, isErr, 61)
	text, isErr = call(t, l.Server, "read_attachment", fileArgs("Work", 1))
	wantRefused(t, text, isErr, 61)
}

func TestLiveCallsEnd(t *testing.T) {
	hang := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	l := liveServer(t, draftFunc(func(ctx context.Context, _ string) error { return hang(ctx) }), fileFunc(func(ctx context.Context, _ int) (attach.Result, error) { return attach.Result{}, hang(ctx) }))
	l.live.draftTimeout, l.live.fileTimeout = 50*time.Millisecond, 50*time.Millisecond
	for tool, args := range map[string]map[string]any{"draft_reply": draftArgs("Work", 1, "hi"), "read_attachment": fileArgs("Work", 1)} {
		if text, isErr := call(t, l.Server, tool, args); !isErr || !strings.Contains(text, "did not answer in time") {
			t.Errorf("%s: %s", tool, text)
		}
	}
}
