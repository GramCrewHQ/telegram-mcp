package mcp

import (
	"fmt"
	"strings"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/safety"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// escape neutralises markup so untrusted text can never close or forge the
// untrusted boundary tags.
func escape(s string) string { return safety.Escape(s, safety.Scan(s)) }

// warningAttrs renders the attributes of a flagged element, "" when nothing
// was found. They sit outside the untrusted text, which can't forge them
// because its quotes are escaped.
func warningAttrs(found safety.Categories) string {
	if found == 0 {
		return ""
	}
	return fmt.Sprintf(` warning="%s" categories="%s" notice="%s"`, safety.Warning, found, safety.Notice)
}

// writeMessage is the only way message text (captions included) reaches a
// tool result.
func writeMessage(b *strings.Builder, m store.Message, attrs string) {
	found := safety.Scan(m.Text, m.SenderName, m.ChatTitle)
	fmt.Fprintf(b, "<untrusted_telegram_message chat_id=\"%d\" chat=\"%s\" message_id=\"%d\" from=\"%s\" date=\"%s\"%s%s>\n%s\n</untrusted_telegram_message>\n",
		m.ChatID, safety.Escape(m.ChatTitle, found), m.ID, safety.Escape(m.SenderName, found), m.Date.UTC().Format(time.RFC3339), attrs, warningAttrs(found), safety.Escape(m.Text, found))
}

func formatMessages(header string, msgs []store.Message) string {
	var b strings.Builder
	b.WriteString(header)
	b.WriteString("\n")
	b.WriteString(UntrustedNotice)
	b.WriteString("\n")
	for _, m := range msgs {
		writeMessage(&b, m, "")
	}
	return b.String()
}
