package mcp

import (
	"fmt"
	"strings"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

// escape neutralises markup so message text can never close or forge the
// untrusted boundary tags.
func escape(s string) string { return escaper.Replace(s) }

func writeMessage(b *strings.Builder, m store.Message, attrs string) {
	fmt.Fprintf(b, "<untrusted_telegram_message chat_id=\"%d\" chat=\"%s\" message_id=\"%d\" from=\"%s\" date=\"%s\"%s>\n%s\n</untrusted_telegram_message>\n",
		m.ChatID, escape(m.ChatTitle), m.ID, escape(m.SenderName), m.Date.UTC().Format(time.RFC3339), attrs, escape(m.Text))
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
