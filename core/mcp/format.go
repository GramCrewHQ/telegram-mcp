package mcp

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/safety"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// escape neutralises markup so untrusted text can never close or forge the
// untrusted boundary tags.
func escape(s string) string { return safety.Escape(s, safety.Scan(s)) }

// noticeFor tells the AI how to treat flagged content.
func noticeFor(hidden bool) string {
	if hidden {
		return safety.HiddenNotice
	}
	return safety.Notice
}

// safetyAttrs renders what the checks found in the texts of an element, ""
// when that is nothing. The attributes sit outside the untrusted text, which
// can't forge them because its quotes are escaped.
func safetyAttrs(parts ...safety.Filtered) (found safety.Categories, attrs string) {
	hidden, secrets := false, 0
	for _, p := range parts {
		found |= p.Found
		hidden = hidden || p.Hidden
		secrets += p.Secrets
	}
	if found != 0 {
		attrs = fmt.Sprintf(` warning="%s" categories="%s" notice="%s"`, safety.Warning, found, noticeFor(hidden))
	}
	if secrets > 0 {
		attrs += fmt.Sprintf(` secrets_redacted="%d"`, secrets)
	}
	return found, attrs
}

// writeMessage is the only way message text (captions included) reaches a
// tool result.
func writeMessage(b *strings.Builder, f safety.Filters, m store.Message, attrs string) {
	text, from, chat := f.Apply(m.Text), f.Apply(m.SenderName), f.Apply(m.ChatTitle)
	var file safety.Filtered
	if m.Attachment != nil {
		file = m.Attachment.FilterName(f)
	}
	found, checks := safetyAttrs(text, from, chat, file)
	if m.Attachment != nil {
		attrs += " " + m.Attachment.Attributes(file.Escape(found))
	}
	fmt.Fprintf(b, "<untrusted_telegram_message chat_id=\"%d\" chat=\"%s\" message_id=\"%d\" from=\"%s\" date=\"%s\"%s%s>\n%s\n</untrusted_telegram_message>\n",
		m.ChatID, chat.Escape(found), m.ID, from.Escape(found), m.Date.UTC().Format(time.RFC3339), attrs, checks, text.Escape(found))
}

func formatMessages(f safety.Filters, header string, msgs []store.Message) string {
	var b strings.Builder
	b.WriteString(header)
	b.WriteString("\n")
	b.WriteString(UntrustedNotice)
	b.WriteString("\n")
	for _, m := range msgs {
		writeMessage(&b, f, m, "")
	}
	return b.String()
}

// searchable keeps the hits whose words are still there without the secrets.
// Otherwise an AI could spell a secret out by searching for its beginnings.
func searchable(f safety.Filters, query string) func(store.Message) bool {
	if f.Kinds() == 0 {
		return nil
	}
	words := store.SearchWords(query)
	only := f.OnlySecrets() // also behind a text that is hidden as a whole
	return func(m store.Message) bool {
		r, from := only.Apply(m.Text), only.Apply(m.SenderName)
		if r.Secrets+from.Secrets == 0 {
			return true
		}
		// A word must not reach across a placeholder or match one. Like the search,
		// short words are only looked for in the text: one that the name has would
		// keep a message that was found by a secret.
		visible := func(s string) string {
			return strings.ToLower(strings.ReplaceAll(s, safety.SecretPlaceholder, "\x00"))
		}
		text, name := visible(r.Text), visible(from.Text)
		return !slices.ContainsFunc(words, func(w string) bool {
			short := !store.InIndex(w)
			w = strings.ToLower(w)
			return !strings.Contains(text, w) && (short || !strings.Contains(name, w))
		})
	}
}
