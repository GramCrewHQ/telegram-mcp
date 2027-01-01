package mcp

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
	"unicode/utf8"
)

// What an AI app shows of a tool and how it decides whether to ask the user first. Without readOnlyHint it takes a tool for one that writes.
func TestToolsListHasTitlesHintsAndStatusText(t *testing.T) {
	type display struct {
		title                                        string
		readOnly, destructive, idempotent, openWorld bool
		invoking, invoked                            string
	}
	want := map[string]display{
		"list_accounts":        {"List Telegram accounts", true, false, true, false, "Checking Telegram accounts…", "Telegram accounts listed"},
		"list_connected_chats": {"List connected chats", true, false, true, false, "Checking connected chats…", "Connected chats listed"},
		"get_daily_brief":      {"Get daily brief", true, false, true, false, "Preparing daily Telegram brief…", "Daily Telegram brief ready"},
		"search_messages":      {"Search messages", true, false, true, false, "Searching Telegram messages…", "Telegram messages searched"},
		"get_chat_thread":      {"Read chat thread", true, false, true, false, "Reading Telegram chat…", "Telegram chat read"},
		"read_attachment":      {"Open a photo or file", true, false, true, false, "Opening Telegram attachment…", "Telegram attachment opened"},
		"draft_reply":          {"Save draft", false, true, true, true, "Saving Telegram draft…", "Telegram draft saved"},
	}
	list := twoAccounts(t)
	for saver, on := range map[string]func() bool{"not set": nil, "off": func() bool { return false }, "on": func() bool { return true }} {
		t.Run("token saver "+saver, func(t *testing.T) {
			s, err := NewCoreServer("test", Deps{Accounts: func() []Account { return list }, Now: func() time.Time { return now }, TokenSaver: on})
			if err != nil {
				t.Fatal(err)
			}
			// Maps and not ToolDef: a hint that is false has to be in the JSON, too.
			var answer struct {
				Result struct {
					Tools []map[string]any `json:"tools"`
				} `json:"result"`
			}
			if err := json.Unmarshal(s.Handle(t.Context(), []byte(goldenCalls[1])), &answer); err != nil {
				t.Fatal(err)
			}
			if len(answer.Result.Tools) != len(want) {
				t.Fatalf("%d tools, want %d", len(answer.Result.Tools), len(want))
			}
			seen := map[string]bool{}
			for _, tool := range answer.Result.Tools {
				name, _ := tool["name"].(string)
				w, ok := want[name]
				if !ok || seen[name] {
					t.Errorf("unexpected tool %q", name)
					continue
				}
				seen[name] = true
				if tool["title"] != w.title {
					t.Errorf("%s: title %v, want %q", name, tool["title"], w.title)
				}
				annotations := map[string]any{
					"title": w.title, "readOnlyHint": w.readOnly, "destructiveHint": w.destructive,
					"idempotentHint": w.idempotent, "openWorldHint": w.openWorld,
				}
				if !reflect.DeepEqual(tool["annotations"], annotations) {
					t.Errorf("%s: annotations %v, want %v", name, tool["annotations"], annotations)
				}
				meta := map[string]any{"openai/toolInvocation/invoking": w.invoking, "openai/toolInvocation/invoked": w.invoked}
				if !reflect.DeepEqual(tool["_meta"], meta) {
					t.Errorf("%s: _meta %v, want %v", name, tool["_meta"], meta)
				}
				for key, text := range meta {
					if n := utf8.RuneCountInString(text.(string)); n > 64 { // the limit of ChatGPT
						t.Errorf("%s: %s has %d characters", name, key, n)
					}
				}
			}
		})
	}
}

func TestToolDefLeavesOutWhatIsNotSet(t *testing.T) {
	raw, err := json.Marshal(ToolDef{Name: "x", InputSchema: json.RawMessage(`{}`)})
	if err != nil || string(raw) != `{"name":"x","description":"","inputSchema":{}}` {
		t.Fatal(err, string(raw))
	}
}
