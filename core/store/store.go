// Package store is the local, single-file SQLite index (WAL + FTS5).
//
// Only chats the sync rules allow (see SyncRules: the user's rules and the
// chats they switched on or off) may hold messages. The result is kept in
// chats.selected and checked inside the SQL statements themselves, so a
// caller bug cannot index or return messages from any other chat.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite" // pure-Go SQLite driver (no CGo)

	"github.com/GramCrewHQ/telegram-mcp/core/attach"
	"github.com/GramCrewHQ/telegram-mcp/core/waiting"
)

// Chat kinds.
const (
	KindUser    = "user"    // a person or a bot, see Chat.Bot
	KindGroup   = "group"   // a group, supergroup, broadcast group or forum
	KindChannel = "channel" // a broadcast channel
	// KindOther is anything else, such as the direct messages of a channel. No
	// rule covers it: the user opens these chats one by one.
	KindOther = "other"
)

// Search limits.
const (
	DefaultLimit   = 20
	MaxLimit       = 50
	maxQueryRunes  = 256
	maxQueryTokens = 8
)

// ErrNotFound is returned when a chat does not exist or is not selected.
var ErrNotFound = errors.New("store: not found")

// ErrIndexReset means the cursors were reset (ResetCursors, ClearIndex) after
// the work being saved began: its result is dropped.
var ErrIndexReset = errors.New("store: index reset meanwhile")

// Chat is a Telegram dialog known locally.
type Chat struct {
	ID   int64  `json:"id"` // marked peer id (user > 0, group < 0, channel <= -1e12)
	Kind string `json:"kind"`
	Bot  bool   `json:"bot,omitempty"` // a private chat with a bot
	// BotUnknown: a private chat, and no chat list has said yet whether with a
	// person or a bot (an index from before 0.3.0). It takes both rules.
	BotUnknown bool   `json:"bot_unknown,omitempty"`
	Title      string `json:"title"`
	Username   string `json:"username,omitempty"`
	AccessHash int64  `json:"-"`
	Selected   bool   `json:"selected"`
	// SyncSource says why: auto, excluded, manual or none (see SyncRules).
	SyncSource    string    `json:"sync_source"`
	UnreadCount   int       `json:"unread_count"`
	LastMessageAt time.Time `json:"last_message_at"`
	// Synced is true once the chat's history has been fetched at least once.
	Synced bool `json:"synced"`
	// LiveOnly: a rule-matched chat past the most recent ones (see LiveOnly);
	// only messages arriving live are kept. Coverage says since when.
	LiveOnly bool `json:"live_only,omitempty"`
	// MovedTo is the supergroup that this group became. The chat only holds the
	// messages from before, and is readable if the supergroup is.
	MovedTo int64 `json:"moved_to,omitempty"`
	// TopMsgID is the newest message id the latest chat list gave for the
	// chat; 0 when that list did not include it (see UpsertChats).
	TopMsgID int `json:"-"`
	// Behind: the latest chat list has messages newer than the fetched history, or a
	// request for them has only got a part so far (see Scan).
	Behind bool `json:"-"`
	// Held: a new supergroup that may be the upgrade of another group. No rule
	// opens it until Telegram says where it comes from (see ChatList.Held).
	Held bool `json:"-"`
}

// NoText is the text of a message that has only an attachment.
const NoText = "[attachment]"

// Message is a stored Telegram message.
type Message struct {
	ChatID     int64     `json:"chat_id"`
	ID         int       `json:"id"`
	SenderID   int64     `json:"sender_id,omitempty"`
	SenderName string    `json:"sender_name,omitempty"`
	Date       time.Time `json:"date"`
	Text       string    `json:"text"`
	Outgoing   bool      `json:"outgoing,omitempty"`
	ChatTitle  string    `json:"chat_title,omitempty"` // filled on reads
	// Attachment says what file came with the message. The file is not stored.
	Attachment *attach.Info `json:"attachment,omitempty"`
	// Waiting is what core/waiting needs of the message. Only InsertMessages and
	// SaveHistory look at it, and WaitingIn gives it back. nil: not known.
	Waiting *waiting.Message `json:"-"`
}

// Store wraps the SQLite database.
type Store struct {
	db *sql.DB
}

const settingsSchema = `
CREATE TABLE IF NOT EXISTS settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

const schema = settingsSchema + `
CREATE TABLE IF NOT EXISTS chats (
	id INTEGER PRIMARY KEY,
	kind TEXT NOT NULL,
	title TEXT NOT NULL,
	username TEXT NOT NULL DEFAULT '',
	access_hash INTEGER NOT NULL DEFAULT 0,
	selected INTEGER NOT NULL DEFAULT 0,
	unread_count INTEGER NOT NULL DEFAULT 0,
	last_message_at INTEGER NOT NULL DEFAULT 0,
	sync_source TEXT NOT NULL DEFAULT 'none',
	top_msg_id INTEGER NOT NULL DEFAULT 0,
	bot INTEGER,
	held INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS moved_groups (
	old_id INTEGER PRIMARY KEY,
	new_id INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS messages (
	rowid INTEGER PRIMARY KEY,
	chat_id INTEGER NOT NULL,
	msg_id INTEGER NOT NULL,
	sender_id INTEGER NOT NULL DEFAULT 0,
	sender_name TEXT NOT NULL DEFAULT '',
	date INTEGER NOT NULL,
	text TEXT NOT NULL,
	outgoing INTEGER NOT NULL DEFAULT 0,
	attachment TEXT NOT NULL DEFAULT '',
	waiting TEXT NOT NULL DEFAULT '',
	UNIQUE(chat_id, msg_id)
);
CREATE INDEX IF NOT EXISTS messages_chat_date ON messages(chat_id, date DESC);
CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
	text, sender_name, content='messages', content_rowid='rowid', tokenize='trigram'
);
CREATE TRIGGER IF NOT EXISTS messages_ai AFTER INSERT ON messages BEGIN
	INSERT INTO messages_fts(rowid, text, sender_name) VALUES (new.rowid, new.text, new.sender_name);
END;
CREATE TRIGGER IF NOT EXISTS messages_ad AFTER DELETE ON messages BEGIN
	INSERT INTO messages_fts(messages_fts, rowid, text, sender_name) VALUES ('delete', old.rowid, old.text, old.sender_name);
END;
CREATE TABLE IF NOT EXISTS cursors (
	chat_id INTEGER PRIMARY KEY,
	top_msg_id INTEGER NOT NULL,
	covered_from INTEGER
);
CREATE TABLE IF NOT EXISTS meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TRIGGER IF NOT EXISTS scan_off AFTER UPDATE OF selected ON chats WHEN old.selected = 1 AND new.selected = 0 BEGIN
	DELETE FROM meta WHERE key = '` + scanPrefix + `' || old.id;
END;
CREATE TRIGGER IF NOT EXISTS scan_gone AFTER DELETE ON chats BEGIN
	DELETE FROM meta WHERE key = '` + scanPrefix + `' || old.id;
END;
CREATE TABLE IF NOT EXISTS counters (
	key TEXT PRIMARY KEY,
	value INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS sync_rules (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	rules TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS account (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	user_id INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS folder_chats (
	folder_id INTEGER NOT NULL,
	chat_id INTEGER NOT NULL,
	PRIMARY KEY(folder_id, chat_id)
);
CREATE TABLE IF NOT EXISTS ext_kv (
	namespace TEXT NOT NULL,
	key TEXT NOT NULL,
	value TEXT NOT NULL,
	PRIMARY KEY(namespace, key)
);
`

// Open opens (or creates) the database at path.
func Open(path string) (*Store, error) {
	s, err := open(path, schema)
	if err != nil {
		return nil, err
	}
	if err := addColumn(s.db, "chats", "top_msg_id", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("store: migrate chats: %w", err)
	}
	// NULL until the next chat list says whether it is a bot.
	if err := addColumn(s.db, "chats", "bot", `INTEGER`); err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("store: migrate chats: %w", err)
	}
	if err := addColumn(s.db, "chats", "held", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("store: migrate chats: %w", err)
	}
	// UseWindow has the chats read once more to fill it in.
	if err := addColumn(s.db, "messages", "attachment", `TEXT NOT NULL DEFAULT ''`); err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("store: migrate messages: %w", err)
	}
	// The same goes for this one. "" is not "nobody was mentioned": see about.
	if err := addColumn(s.db, "messages", "waiting", `TEXT NOT NULL DEFAULT ''`); err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("store: migrate messages: %w", err)
	}
	if err := addColumn(s.db, "cursors", "covered_from", `INTEGER`); err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("store: migrate cursors: %w", err)
	}
	if err := migrateRules(s.db); err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("store: migrate sync rules: %w", err)
	}
	if err := purgeServiceNotifications(s.db); err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("store: remove service notifications: %w", err)
	}
	return s, nil
}

// addColumn adds a column to an index written before the column existed.
func addColumn(db *sql.DB, table, column, decl string) error {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&n); err != nil || n > 0 {
		return err
	}
	_, err := db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + decl)
	return err
}

// OpenSettings opens installation settings without creating a shared chat index.
func OpenSettings(path string) (*Store, error) {
	return open(path, settingsSchema)
}

func open(path, schema string) (*Store, error) {
	if path == "" {
		return nil, errors.New("store: empty path")
	}
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open: %w", err)
	}
	db.SetMaxOpenConns(1) // single writer; keeps FTS triggers and WAL simple
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: migrate: %w", err)
	}
	return &Store{db: db}, nil
}

// closeWait bounds how long Close waits for somebody who still reads.
const closeWait = 10 * time.Second

// Close closes the database and its file. sql.DB.Close leaves a connection that
// is in use open, and Windows doesn't delete an open file: so take the only
// connection first.
func (s *Store) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), closeWait)
	defer cancel()
	last, busy := s.db.Conn(ctx)
	err := s.db.Close()
	if busy == nil {
		_ = last.Close() // now this closes the file
	}
	return err
}

func validKind(k string) bool {
	return k == KindUser || k == KindGroup || k == KindChannel || k == KindOther
}

const chatCols = `id, kind, ifnull(bot, 0), bot IS NULL AND kind = '` + KindUser + `', title, username, access_hash, selected, sync_source, unread_count, last_message_at, top_msg_id,
	EXISTS (SELECT 1 FROM cursors WHERE cursors.chat_id = chats.id), ifnull((SELECT new_id FROM moved_groups WHERE old_id = chats.id), 0),
	top_msg_id > ifnull((SELECT cursors.top_msg_id FROM cursors WHERE cursors.chat_id = chats.id), 0) OR EXISTS (SELECT 1 FROM meta WHERE key = '` + scanPrefix + `' || chats.id), held`

func scanChat(sc interface{ Scan(...any) error }) (Chat, error) {
	var c Chat
	var sel int
	var last int64
	err := sc.Scan(&c.ID, &c.Kind, &c.Bot, &c.BotUnknown, &c.Title, &c.Username, &c.AccessHash, &sel, &c.SyncSource, &c.UnreadCount, &last, &c.TopMsgID, &c.Synced, &c.MovedTo, &c.Behind, &c.Held)
	c.Selected = sel == 1
	c.LastMessageAt = fromUnix(last)
	return c, err
}

func (s *Store) queryChats(ctx context.Context, where string, args ...any) ([]Chat, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+chatCols+` FROM chats `+where+` ORDER BY last_message_at DESC, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Chat{}
	for rows.Next() {
		c, err := scanChat(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListChats returns every known chat (selected or not, but never Telegram's
// service notifications), newest activity first, with LiveOnly filled in. A
// group that became a supergroup is not listed: the supergroup decides for both.
func (s *Store) ListChats(ctx context.Context) ([]Chat, error) {
	return s.chatsWithCoverage(ctx, "WHERE "+notServiceSQL+" AND id NOT IN (SELECT old_id FROM moved_groups)")
}

// SelectedChats returns only allowlisted chats, with LiveOnly filled in. Never nil.
func (s *Store) SelectedChats(ctx context.Context) ([]Chat, error) {
	return s.chatsWithCoverage(ctx, "WHERE "+syncedSQL)
}

func (s *Store) chatsWithCoverage(ctx context.Context, where string) ([]Chat, error) {
	chats, err := s.queryChats(ctx, where)
	if err != nil {
		return nil, err
	}
	live := LiveOnly(chats)
	for i := range chats {
		chats[i].LiveOnly = live[chats[i].ID]
	}
	return chats, nil
}

// Partial reports whether messages may be missing that a rule-matched chat has
// in Telegram: its history is not kept up to date, or has yet to be fetched.
func (c Chat) Partial() bool {
	return c.MovedTo == 0 && (c.LiveOnly || c.Selected && c.SyncSource == SourceAuto && (!c.Synced || c.Behind))
}

// Coverage says how complete the messages of a chat are.
type Coverage struct {
	Partial bool // see Chat.Partial
	// Since is the oldest message there is of a partial chat (zero: none yet).
	Since time.Time
}

// Coverage returns the zero value for a chat whose history is fetched.
func (s *Store) Coverage(ctx context.Context, id int64) (Coverage, error) {
	chats, err := s.SelectedChats(ctx)
	if err != nil || !slices.ContainsFunc(chats, func(c Chat) bool { return c.ID == id && c.Partial() }) {
		return Coverage{}, err
	}
	var first int64
	err = s.db.QueryRowContext(ctx, `SELECT ifnull(min(date), 0) FROM messages WHERE chat_id = ?`, id).Scan(&first)
	return Coverage{true, fromUnix(first)}, err
}

// SelectedChat returns an allowlisted chat or ErrNotFound.
func (s *Store) SelectedChat(ctx context.Context, id int64) (Chat, error) {
	if id == TelegramServiceNotificationsUserID {
		return Chat{}, ErrServiceNotifications
	}
	c, err := scanChat(s.db.QueryRowContext(ctx, `SELECT `+chatCols+` FROM chats WHERE id = ? AND `+syncedSQL, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Chat{}, ErrNotFound
	}
	return c, err
}

// InsertMessages stores messages of allowlisted chats; others are dropped.
// Returns how many new rows were written.
func (s *Store) InsertMessages(ctx context.Context, msgs []Message) (int, error) {
	if len(msgs) == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	n, err := insertMessages(ctx, tx, msgs)
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// insertMessages keeps a message that is already there, but adds what an older
// version didn't store, and takes the latest word on whether it still waits for an
// answer: the user may have reacted to it meanwhile. Such a row counts as written.
func insertMessages(ctx context.Context, tx *sql.Tx, msgs []Message) (int, error) {
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO messages(chat_id, msg_id, sender_id, sender_name, date, text, outgoing, attachment, waiting)
		SELECT ?, ?, ?, ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM chats WHERE id = ? AND `+syncedSQL+`)
		ON CONFLICT(chat_id, msg_id) DO UPDATE SET
			attachment = CASE messages.attachment WHEN '' THEN excluded.attachment ELSE messages.attachment END,
			waiting = CASE excluded.waiting WHEN '' THEN messages.waiting ELSE excluded.waiting END
		WHERE messages.attachment = '' AND excluded.attachment != '' OR excluded.waiting NOT IN ('', messages.waiting)`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	n := 0
	for _, m := range msgs {
		attachment := ""
		if m.Attachment != nil {
			b, err := json.Marshal(m.Attachment)
			if err != nil {
				return 0, err
			}
			attachment = string(b)
		}
		about, err := aboutOf(m.Waiting)
		if err != nil {
			return 0, err
		}
		res, err := stmt.ExecContext(ctx, m.ChatID, m.ID, m.SenderID, m.SenderName, unix(m.Date), m.Text, boolInt(m.Outgoing), attachment, about, m.ChatID)
		if err != nil {
			return 0, err
		}
		k, _ := res.RowsAffected()
		n += int(k)
	}
	return n, nil
}

// Scan is how far a chat was read by a history request that isn't finished. Until it is,
// the cursor stays, and the chat is Behind, whatever the chat list shows.
type Scan struct {
	Top    int `json:"top"`    // the highest message ID seen: the cursor afterwards
	Before int `json:"before"` // it goes on before this message; 0: there is none
	Posts  int `json:"posts"`  // how many messages it had so far
}

// scanPrefix begins the keys in meta of the scans. They go with the cursors. If a chat is
// disconnected or removed, triggers see to that: an older version, which doesn't know the
// scans, can do it too, and then the first messages of the scan are not here any more.
const (
	scanPrefix = "scan:"
	noScans    = `DELETE FROM meta WHERE key GLOB '` + scanPrefix + `*'`
)

// Scan returns the unfinished scan of a chat.
func (s *Store) Scan(ctx context.Context, chatID int64) (Scan, error) {
	return scanOf(ctx, s.db, chatID)
}

func scanOf(ctx context.Context, q querier, chatID int64) (sc Scan, err error) {
	var raw string
	err = q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = '`+scanPrefix+`' || ?`, chatID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return Scan{}, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(raw), &sc)
	}
	return sc, err
}

// Part is the answer to a history request for the messages after a cursor.
type Part struct {
	Messages []Message
	// Top is the highest message ID seen: the new cursor.
	Top int
	// Covered is the time from which on nothing is missing between the cursor and Top,
	// zero if nothing is missing at all. If the cursor was 0, that is the whole chat.
	Covered time.Time
	// Next is not 0 if there is more, before this message.
	Next int
	// Scan is what the request went on with, if it did not begin with the newest message.
	Scan Scan
}

// SaveHistory stores the answer to a history request that started at cursor
// from: the messages and the new cursor or scan together, so neither ever stands
// for messages that are not here. Returns how many rows are new.
//
// It saves nothing if the cursors were reset since resets was read (see
// Resets; ErrIndexReset), or if the cursor or the scan is another one by now: the chat
// was switched off and on during the request, and the next round reads it again.
func (s *Store) SaveHistory(ctx context.Context, resets int, chatID int64, from int, p Part) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := checkResets(ctx, tx, resets); err != nil {
		return 0, err
	}
	if cur, err := cursor(ctx, tx, chatID); err != nil || cur != from {
		return 0, err
	}
	if now, err := scanOf(ctx, tx, chatID); err != nil || now != p.Scan {
		return 0, err
	}
	n, err := insertMessages(ctx, tx, p.Messages)
	if err != nil {
		return 0, err
	}
	top := max(p.Top, p.Scan.Top)
	if p.Next != 0 {
		raw, err := json.Marshal(Scan{Top: top, Before: p.Next, Posts: p.Scan.Posts + len(p.Messages)})
		if err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO meta(key, value) SELECT '`+scanPrefix+`' || id, ? FROM chats WHERE id = ? AND `+syncedSQL, string(raw), chatID); err != nil {
			return 0, err
		}
		return n, tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = '`+scanPrefix+`' || ?`, chatID); err != nil {
		return 0, err
	}
	if top > 0 {
		if _, err := tx.ExecContext(ctx, setCursorSQL, chatID, top, chatID); err != nil {
			return 0, err
		}
		// An older gap doesn't matter behind a newer one, and stays without one.
		if _, err := tx.ExecContext(ctx, `UPDATE cursors SET covered_from = ?1 WHERE chat_id = ?2 AND (?1 > 0 OR ?3 = 0)`, unix(p.Covered), chatID, from); err != nil {
			return 0, err
		}
	}
	return n, tx.Commit()
}

var msgSelect = `SELECT m.chat_id, m.msg_id, m.sender_id, m.sender_name, m.date, m.text, m.outgoing, m.attachment, c.title
	FROM messages m JOIN chats c ON c.id = m.chat_id AND ` + syncedSQL

func (s *Store) queryMessages(ctx context.Context, q string, args ...any) ([]Message, error) {
	return collect(ctx, s.db, 0, nil, q, args...)
}

// collect reads the messages keep accepts (nil: all) until it has limit of
// them (0: no limit).
func collect(ctx context.Context, db querier, limit int, keep func(Message) bool, q string, args ...any) ([]Message, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Message{}
	for rows.Next() {
		var m Message
		var date int64
		var outgoing int
		var attachment string
		if err := rows.Scan(&m.ChatID, &m.ID, &m.SenderID, &m.SenderName, &date, &m.Text, &outgoing, &attachment, &m.ChatTitle); err != nil {
			return nil, err
		}
		if attachment != "" {
			if err := json.Unmarshal([]byte(attachment), &m.Attachment); err != nil {
				return nil, fmt.Errorf("store: attachment of message %d: %w", m.ID, err)
			}
		}
		m.Date = fromUnix(date)
		m.Outgoing = outgoing == 1
		if keep != nil && !keep(m) {
			continue
		}
		if out = append(out, m); len(out) == limit {
			break
		}
	}
	return out, rows.Err()
}

// ClampLimit forces limit into [1, MaxLimit]; 0 or negative means default.
func ClampLimit(limit int) int {
	switch {
	case limit <= 0:
		return DefaultLimit
	case limit > MaxLimit:
		return MaxLimit
	}
	return limit
}

// Recent returns messages since t (newest first). chatID 0 means all
// allowlisted chats.
func (s *Store) Recent(ctx context.Context, chatID int64, since time.Time, limit int) ([]Message, error) {
	if chatID == TelegramServiceNotificationsUserID {
		return nil, ErrServiceNotifications
	}
	q := msgSelect + ` WHERE m.date >= ?`
	args := []any{unix(since)}
	if chatID != 0 {
		q += ` AND m.chat_id = ?`
		args = append(args, chatID)
	}
	q += ` ORDER BY m.date DESC, m.msg_id DESC LIMIT ?`
	args = append(args, ClampLimit(limit))
	return s.queryMessages(ctx, q, args...)
}

var ErrEmptyQuery = errors.New("store: empty search query")

// Search runs a full-text search over allowlisted chats. User input is never
// interpreted as FTS5 syntax: every token is quoted. Tokens shorter than the
// trigram size fall back to an escaped LIKE filter (useful for 2-char CJK words).
func (s *Store) Search(ctx context.Context, query string, chatID int64, limit int) ([]Message, error) {
	return s.SearchFunc(ctx, query, chatID, limit, nil)
}

// SearchFunc is Search for the messages that keep accepts, up to limit of
// them. nil accepts all.
func (s *Store) SearchFunc(ctx context.Context, query string, chatID int64, limit int, keep func(Message) bool) ([]Message, error) {
	if chatID == TelegramServiceNotificationsUserID {
		return nil, ErrServiceNotifications
	}
	tokens := SearchWords(query)
	if len(tokens) == 0 {
		return nil, ErrEmptyQuery
	}
	q := msgSelect + ` WHERE 1=1`
	var args []any
	var fts []string
	for _, t := range tokens {
		if InIndex(t) {
			fts = append(fts, `"`+strings.ReplaceAll(t, `"`, `""`)+`"`)
			continue
		}
		q += ` AND m.text LIKE ? ESCAPE '\'`
		args = append(args, "%"+likeEscape(t)+"%")
	}
	if len(fts) > 0 {
		q += ` AND m.rowid IN (SELECT rowid FROM messages_fts WHERE messages_fts MATCH ?)`
		args = append(args, strings.Join(fts, " "))
	}
	if chatID != 0 {
		q += ` AND m.chat_id = ?`
		args = append(args, chatID)
	}
	limit = ClampLimit(limit)
	q += ` ORDER BY m.date DESC, m.msg_id DESC`
	out, err := s.queryMessages(ctx, q+` LIMIT ?`, append(slices.Clone(args), limit)...)
	if err != nil || keep == nil || !slices.ContainsFunc(out, func(m Message) bool { return !keep(m) }) {
		return out, err
	}
	// Rare: look further back to fill the places of those left out.
	return collect(ctx, s.db, limit, keep, q, args...)
}

// SearchWords are the words of q that Search looks for; it ignores the rest of
// a very long query.
func SearchWords(q string) []string {
	if utf8.RuneCountInString(q) > maxQueryRunes {
		q = string([]rune(q)[:maxQueryRunes])
	}
	fields := strings.Fields(q)
	if len(fields) > maxQueryTokens {
		fields = fields[:maxQueryTokens]
	}
	return fields
}

// InIndex reports whether Search looks for word in the index, which has the text
// and the name of the sender. Words of one or two characters are not in it, and
// Search looks for them in the text only.
func InIndex(word string) bool { return utf8.RuneCountInString(word) >= 3 }

var likeSpecial = regexp.MustCompile(`[\\%_]`)

func likeEscape(s string) string { return likeSpecial.ReplaceAllString(s, `\$0`) }

// Cursor returns the highest message id already synced for a chat (0 if none).
func (s *Store) Cursor(ctx context.Context, chatID int64) (int, error) {
	return cursor(ctx, s.db, chatID)
}

func cursor(ctx context.Context, q querier, chatID int64) (int, error) {
	var top int
	err := q.QueryRowContext(ctx, `SELECT top_msg_id FROM cursors WHERE chat_id = ?`, chatID).Scan(&top)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return top, err
}

var setCursorSQL = `INSERT INTO cursors(chat_id, top_msg_id)
		SELECT ?, ? WHERE EXISTS (SELECT 1 FROM chats WHERE id = ? AND ` + syncedSQL + `)
		ON CONFLICT(chat_id) DO UPDATE SET top_msg_id = max(top_msg_id, excluded.top_msg_id)`

// SetCursor records progress for an allowlisted chat (never moves backwards).
func (s *Store) SetCursor(ctx context.Context, chatID int64, top int) error {
	_, err := s.db.ExecContext(ctx, setCursorSQL, chatID, top, chatID)
	return err
}

// ResetCursors forgets how far every chat was synced, so the next sync
// fetches each allowlisted chat's history again (for a longer look-back).
// Messages already stored stay; refetched ones are deduplicated.
func (s *Store) ResetCursors(ctx context.Context) error {
	return s.reset(ctx, `DELETE FROM cursors`, noScans)
}

const metaWindow = "sync.window"

// indexed is part of the recorded window and stands for what is kept of a
// message. An index that an older version wrote, also in between, lacks some of
// it, so its chats are read again. Change it when messages get another field.
const indexed = " +attachments +waiting"

// UseWindow records the history window the cursors are read with and forgets
// them if it was another one, or not recorded yet (an older version may have
// missed a change), so every chat is read again. Only the sync loop may
// call it, between requests.
func (s *Store) UseWindow(ctx context.Context, d time.Duration) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var old string
	err = tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, metaWindow).Scan(&old)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	want := d.String() + indexed
	if old == want {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM cursors`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, noScans); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, setMetaSQL, metaWindow, want); err != nil {
		return err
	}
	return tx.Commit()
}

// counterResets counts the cursor resets. It is saved, so a sync round that
// was running then is told apart from a later one even across a restart.
const counterResets = "index_resets"

// Resets is how often the cursors were reset. A sync round reads it before
// the cursors and passes it to SaveHistory and SaveSynced.
func (s *Store) Resets(ctx context.Context) (int, error) { return counter(ctx, s.db, counterResets) }

func checkResets(ctx context.Context, tx *sql.Tx, want int) error {
	n, err := counter(ctx, tx, counterResets)
	if err == nil && n != want {
		err = ErrIndexReset
	}
	return err
}

// reset runs the deletes and counts the reset, all or nothing.
func (s *Store) reset(ctx context.Context, deletes ...string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, q := range deletes {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, incrSQL, counterResets); err != nil {
		return err
	}
	return tx.Commit()
}

// SaveSynced stores the time of a finished round under a meta key, unless the
// cursors were reset during it (ErrIndexReset).
func (s *Store) SaveSynced(ctx context.Context, resets int, key, value string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := checkResets(ctx, tx, resets); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, setMetaSQL, key, value); err != nil {
		return err
	}
	return tx.Commit()
}

// Counters.
const (
	// CounterDraftsSaved counts drafts the AI saved (shown on the overview).
	CounterDraftsSaved = "drafts_saved"
	// CounterChatsNotListed is how many more chats Telegram has than ListChats.
	CounterChatsNotListed = "chats_not_listed"
)

const incrSQL = `INSERT INTO counters(key, value) VALUES (?, 1)
		ON CONFLICT(key) DO UPDATE SET value = value + 1`

// Incr adds one to a counter. Counters survive ClearIndex; WipeAll resets them.
func (s *Store) Incr(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, incrSQL, key)
	return err
}

// Counter returns a counter's value (0 if never incremented).
func (s *Store) Counter(ctx context.Context, key string) (int, error) {
	return counter(ctx, s.db, key)
}

func counter(ctx context.Context, q querier, key string) (int, error) {
	var v int
	err := q.QueryRowContext(ctx, `SELECT value FROM counters WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return v, err
}

// Meta returns an internal key ("" if unset).
func (s *Store) Meta(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

const setMetaSQL = `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`

// SetMeta stores an internal key.
func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, setMetaSQL, key, value)
	return err
}

// Setting returns an app setting ("" if unset). Settings belong to this
// computer, not to an account: ClearIndex and WipeAll keep them.
func (s *Store) Setting(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetSetting saves an app setting.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	if key == "" {
		return errors.New("store: empty setting key")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// ClearIndex deletes all indexed messages, cursors and sync state, keeping the
// chat list and the allowlist.
func (s *Store) ClearIndex(ctx context.Context) error {
	if err := s.reset(ctx, `DELETE FROM messages`, `DELETE FROM cursors`, `DELETE FROM meta`, `INSERT INTO messages_fts(messages_fts) VALUES ('rebuild')`); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `VACUUM`)
	return err
}

// WipeAll deletes every local row (chats, sync rules, folders, messages,
// sync state and extension data). Used when the user signs out.
func (s *Store) WipeAll(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{`DELETE FROM messages`, `DELETE FROM cursors`, `DELETE FROM meta`, `DELETE FROM chats`, `DELETE FROM ext_kv`, `DELETE FROM counters`,
		`DELETE FROM folder_chats`, `DELETE FROM moved_groups`, `DELETE FROM sync_rules`, `DELETE FROM account`, `INSERT INTO messages_fts(messages_fts) VALUES ('rebuild')`} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	if err := saveRules(ctx, tx, SyncRules{}, nil); err != nil { // the next account starts with every rule off
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// VACUUM cannot run inside a transaction; it reclaims the freed pages.
	_, err = s.db.ExecContext(ctx, `VACUUM`)
	return err
}

// Stats summarises the index.
type Stats struct {
	SelectedChats int `json:"selected_chats"`
	// SyncedChats: synced chats whose history was fetched (see Chat.Synced),
	// plus live-only ones (nothing to fetch).
	SyncedChats int `json:"synced_chats"`
	Messages    int `json:"messages"`
}

// Stats returns counts for the status bar. A live-only chat counts as
// synced: it collects new messages and has no history to fetch.
func (s *Store) Stats(ctx context.Context) (Stats, error) {
	var st Stats
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM messages`).Scan(&st.Messages); err != nil {
		return st, err
	}
	sel, err := s.SelectedChats(ctx)
	if err != nil {
		return st, err
	}
	live := LiveOnly(sel)
	st.SelectedChats = len(sel)
	for _, c := range sel {
		if c.Synced || live[c.ID] {
			st.SyncedChats++
		}
	}
	return st, nil
}

var nsPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// ErrBadNamespace rejects malformed extension namespaces.
var ErrBadNamespace = errors.New("store: invalid namespace")

// KVGet reads an extension value; ok is false when absent.
func (s *Store) KVGet(ctx context.Context, ns, key string) (string, bool, error) {
	if !nsPattern.MatchString(ns) {
		return "", false, ErrBadNamespace
	}
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM ext_kv WHERE namespace = ? AND key = ?`, ns, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return v, err == nil, err
}

// KVSet writes an extension value inside its namespace.
func (s *Store) KVSet(ctx context.Context, ns, key, value string) error {
	if !nsPattern.MatchString(ns) {
		return ErrBadNamespace
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO ext_kv(namespace, key, value) VALUES (?, ?, ?)
		ON CONFLICT(namespace, key) DO UPDATE SET value = excluded.value`, ns, key, value)
	return err
}

func unix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func fromUnix(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.Unix(v, 0).UTC()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
