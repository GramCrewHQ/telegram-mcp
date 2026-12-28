package mcp

import (
	"encoding/json"
	"hash/crc32"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/attach"
	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/safety"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
	"github.com/GramCrewHQ/telegram-mcp/core/waiting"
)

type sample struct {
	chat     int64
	title    string
	messages []store.Message
}

// samples are the made-up chats of testdata/chats.json, 30 messages each. A message there is its sender ("me": the user) and its text; without text it is a photo.
func samples(t *testing.T) map[string]sample {
	t.Helper()
	raw, err := os.ReadFile("testdata/chats.json")
	if err != nil {
		t.Fatal(err)
	}
	var chats map[string]struct {
		Private  bool
		Messages [][2]string
	}
	if err := json.Unmarshal(raw, &chats); err != nil {
		t.Fatal(err)
	}
	out := map[string]sample{}
	for name, c := range chats {
		s := sample{chat: club, title: "Sample " + name}
		if c.Private {
			s.chat = 1
		}
		date := now.Add(-20 * time.Hour)
		for i, m := range c.Messages {
			switch { // people write in bursts
			case i%7 == 0:
				date = date.Add(25 * time.Minute)
			case i%3 == 0:
				date = date.Add(170 * time.Second)
			default:
				date = date.Add(25 * time.Second)
			}
			msg := store.Message{ChatID: s.chat, ID: 101 + i, SenderID: int64(crc32.ChecksumIEEE([]byte(m[0]))), SenderName: m[0], Date: date, Text: m[1], Waiting: &waiting.Message{}}
			if m[0] == "me" {
				msg.SenderID, msg.SenderName, msg.Outgoing = 0, "Me", true
			}
			if m[1] == "" {
				msg.Text, msg.Attachment = "[attachment]", &attach.Info{Kind: "photo", MIME: "image/jpeg", Size: int64(60_000 + 1234*i)}
			}
			s.messages = append(s.messages, msg)
		}
		out[name] = s
	}
	return out
}

// estimate is roughly what current tokenizers count. The README has the numbers of a real one.
func estimate(text string) float64 {
	ascii, other := 0, 0
	for _, r := range text {
		if r < 128 {
			ascii++
		} else {
			other++
		}
	}
	return math.Ceil(float64(ascii)/3.6 + float64(other)*0.95)
}

// Set GRAMCREW_SAMPLES_OUT to a directory to get both forms of every answer as files, for counting them with a tokenizer.
func TestCompactTextIsShorter(t *testing.T) {
	dir := os.Getenv("GRAMCREW_SAMPLES_OUT")
	all := samples(t)
	names := slices.Sorted(maps.Keys(all))
	_, st, _ := setup(t)
	var chats []store.Chat
	var ids []int64
	for i, name := range names {
		s, kind := all[name], store.KindGroup
		id := int64(-1000000000100 - i)
		switch {
		case s.chat > 0:
			id, kind = int64(100+i), store.KindUser
		case strings.HasPrefix(name, "channel"):
			kind = store.KindChannel
		}
		chats, ids = append(chats, store.Chat{ID: id, Kind: kind, Title: s.title, UnreadCount: 3 * i}), append(ids, id)
		for j := range s.messages {
			s.messages[j].ChatID = id
		}
	}
	if err := st.UpsertChats(t.Context(), chats); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSelected(t.Context(), ids); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		msgs := all[name].messages
		if _, err := st.SaveHistory(t.Context(), 0, msgs[0].ChatID, 0, store.Part{Messages: msgs, Top: msgs[len(msgs)-1].ID}); err != nil {
			t.Fatal(err)
		}
	}
	s := saving(t, safety.DefaultFilters(), Account{Info: config.Account{ID: 1, Alias: "Work", Username: "worker", Enabled: true}, Store: st})
	type question struct {
		name, tool string
		args       map[string]any
	}
	questions := []question{
		{"search", "search_messages", map[string]any{"query": "the", "limit": 50}},
		{"daily brief", "get_daily_brief", map[string]any{}},
		{"chat list", "list_connected_chats", map[string]any{}},
	}
	for i, name := range names {
		questions = append(questions, question{name, "get_chat_thread", map[string]any{"chat_id": ids[i], "limit": 30}})
	}
	for _, q := range questions {
		args, _ := json.Marshal(q.args)
		full, err := s.CallTool(t.Context(), q.tool, args)
		if err != nil {
			t.Fatal(err)
		}
		short := ask(t, s, q.tool, q.args)
		share := 1 - estimate(short)/estimate(full)
		t.Logf("%-24s %2.0f%% shorter", q.name, 100*share)
		if share < 0.2 {
			t.Errorf("%s: only %.0f%%", q.name, 100*share)
		}
		if dir != "" {
			for form, text := range map[string]string{"full": full, "short": short} {
				if err := os.WriteFile(filepath.Join(dir, strings.ReplaceAll(q.name, " ", "-")+"."+form+".txt"), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}
