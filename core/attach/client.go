package attach

import (
	"slices"
	"strings"
)

// Client is an AI app, as far as it matters for what it can open.
type Client string

const (
	AnyClient  Client = ""
	ClaudeChat Client = "claude_chat" // Claude on the web, desktop and phone, but not Claude Code
)

// cannotOpen lists the files that are not sent, because the app loses them
// without telling the AI, which might then guess. Everything else is sent. The
// apps change, so remove an entry once a test shows that it works.
//
// Claude: the model takes no audio, and users report that files in tool results
// fail the whole call or are dropped (anthropics/claude-ai-mcp#1086).
var cannotOpen = map[Client][]format{
	ClaudeChat: {voiceFile, pdfFile, docxFile, xlsxFile, pptxFile},
}

// ClientOf recognises an app by the name it gives when it connects.
func ClientOf(name string) Client {
	n := strings.NewReplacer(" ", "", "-", "", "_", "").Replace(strings.ToLower(name))
	if strings.Contains(n, "claude") && !strings.Contains(n, "claudecode") {
		return ClaudeChat
	}
	return AnyClient
}

func (c Client) check(k format) error {
	if !slices.Contains(cannotOpen[c], k) {
		return nil
	}
	if k == voiceFile {
		return &Error{ClientUnsupported, "This AI app can't play voice messages. Tell the user; they can listen to it in Telegram."}
	}
	return &Error{ClientUnsupported, "This AI app can't open " + strings.ToUpper(k.ext[1:]) + " files from a tool. Tell the user; they can open it in Telegram or upload it to this conversation."}
}
