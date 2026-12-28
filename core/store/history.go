package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/waiting"
)

// about is the column "waiting" of a message: what the other columns don't say of
// a waiting.Message. A message without any of it is "{}". "" means that nobody
// knows, because an older version stored it.
type about struct {
	Bot       bool  `json:"bot,omitempty"`
	Mentioned bool  `json:"mentioned,omitempty"`
	People    int   `json:"people,omitempty"`
	ReplyTo   int   `json:"reply_to,omitempty"`
	Elsewhere bool  `json:"elsewhere,omitempty"`
	Topic     int   `json:"topic,omitempty"`
	Album     int64 `json:"album,omitempty"`
	Reacted   bool  `json:"reacted,omitempty"`
}

func aboutOf(m *waiting.Message) (string, error) {
	if m == nil {
		return "", nil
	}
	b, err := json.Marshal(about{m.Bot, m.Mentioned, m.People, m.ReplyTo, m.Elsewhere, m.Topic, m.Album, m.Reacted})
	return string(b), err
}

// Waits is what core/waiting looks at in one chat.
type Waits struct {
	// Messages are those since the time asked for, and the older ones that they answer.
	Messages []waiting.Message
	// Known is how many since then say whom they are for, and Unknown how many don't.
	Known, Unknown int
	// Covered: no message since then is missing up to the last history request.
	Covered bool
}

// WaitingIn reads the messages of an allowlisted chat since a time, however many
// they are, without their texts.
func (s *Store) WaitingIn(ctx context.Context, chatID int64, since time.Time) (Waits, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true}) // a sync round can't change it in between
	if err != nil {
		return Waits{}, err
	}
	defer func() { _ = tx.Rollback() }()
	var w Waits
	here, answered := map[int]bool{}, map[int]bool{}
	read := func(where string, args ...any) error {
		rows, err := tx.QueryContext(ctx, `SELECT m.msg_id, m.date, m.outgoing, m.sender_id, m.text != ?, m.waiting
			FROM messages m JOIN chats c ON c.id = m.chat_id AND `+syncedSQL+` WHERE m.chat_id = ? AND `+where, append([]any{NoText, chatID}, args...)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m waiting.Message
			var raw string
			if err := rows.Scan(&m.ID, &m.Date, &m.Out, &m.From, &m.Text, &raw); err != nil {
				return err
			}
			if raw == "" {
				w.Unknown++
			} else {
				var a about
				if err := json.Unmarshal([]byte(raw), &a); err != nil {
					return err
				}
				m.Bot, m.Mentioned, m.People, m.ReplyTo = a.Bot, a.Mentioned, a.People, a.ReplyTo
				m.Elsewhere, m.Topic, m.Album, m.Reacted = a.Elsewhere, a.Topic, a.Album, a.Reacted
				w.Known++
			}
			here[m.ID] = true
			if m.ReplyTo != 0 {
				answered[m.ReplyTo] = true
			}
			w.Messages = append(w.Messages, m)
		}
		return rows.Err()
	}
	if err := read(`m.date >= ?`, unix(since)); err != nil {
		return Waits{}, err
	}
	var older []any
	for id := range answered {
		if !here[id] {
			older = append(older, id)
		}
	}
	known, unknown := w.Known, w.Unknown // of the older ones it doesn't matter
	for ids := range slices.Chunk(older, 500) {
		if err := read(`m.msg_id IN (?`+strings.Repeat(`, ?`, len(ids)-1)+`)`, ids...); err != nil {
			return Waits{}, err
		}
	}
	w.Known, w.Unknown = known, unknown
	top, from, err := covered(ctx, tx, chatID)
	if err != nil {
		return Waits{}, err
	}
	// The chat list can already show a newer message that nobody has asked for.
	var listed int
	var open bool // see scanPrefix
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT top_msg_id FROM chats WHERE id = ?1), 0), EXISTS (SELECT 1 FROM meta WHERE key = '`+scanPrefix+`' || ?1)`, chatID).Scan(&listed, &open); err != nil {
		return Waits{}, err
	}
	// Messages that arrived since the last request. Only the IDs of a supergroup have
	// no gaps, so only there they can show that nothing is missing between.
	var live, last int
	if err := tx.QueryRowContext(ctx, `SELECT count(*), COALESCE(max(msg_id), 0) FROM messages WHERE chat_id = ? AND msg_id > ?`, chatID, top).Scan(&live, &last); err != nil {
		return Waits{}, err
	}
	w.Covered = !open && from.Valid && from.Int64 <= unix(since) && listed <= max(top, last) && (live == 0 || isSupergroup(chatID) && last-top == live)
	return w, nil
}

// covered returns the cursor of a chat and the time from which on nothing before
// that is missing: 0 if the whole chat is here, NULL if nobody knows.
func covered(ctx context.Context, q querier, chatID int64) (top int, from sql.NullInt64, err error) {
	err = q.QueryRowContext(ctx, `SELECT top_msg_id, covered_from FROM cursors WHERE chat_id = ?`, chatID).Scan(&top, &from)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return top, from, err
}

// Messages returns those of an allowlisted chat with these IDs, in any order.
func (s *Store) Messages(ctx context.Context, chatID int64, ids []int) ([]Message, error) {
	if len(ids) == 0 {
		return []Message{}, nil
	}
	args := []any{chatID}
	for _, id := range ids {
		args = append(args, id)
	}
	return s.queryMessages(ctx, msgSelect+` WHERE m.chat_id = ? AND m.msg_id IN (?`+strings.Repeat(`, ?`, len(ids)-1)+`)`, args...)
}

// ErrNotInChat means that the account is not in the group or channel.
var ErrNotInChat = errors.New("not in this chat any more")

// Page is some messages of a chat, newest first, and how it goes on before them.
type Page struct {
	Messages []Message
	// Next is the message before which the next page begins, 0 if this is the last.
	Next int
	// Group is the group that this supergroup was, if the page shows it. The messages
	// from before the upgrade are there.
	Group int64
}

// Before returns the messages of an allowlisted chat with an ID lower than before,
// newest first and at most limit (see ClampLimit), as far as none between them is
// missing in the index. All: there is no older one in Telegram either.
func (s *Store) Before(ctx context.Context, chatID int64, before, limit int) (msgs []Message, all bool, err error) {
	if chatID == TelegramServiceNotificationsUserID {
		return nil, false, ErrServiceNotifications
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true}) // see WaitingIn
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()
	top, from, err := covered(ctx, tx, chatID)
	if err != nil || !from.Valid || before > top+1 {
		return nil, false, err // between the last request and a live message there may be more
	}
	limit = ClampLimit(limit)
	msgs, err = collect(ctx, tx, 0, nil, msgSelect+` WHERE m.chat_id = ? AND m.msg_id < ? AND m.date >= ? ORDER BY m.msg_id DESC LIMIT ?`, chatID, before, from.Int64, limit)
	return msgs, from.Int64 == 0 && len(msgs) < limit, err
}
