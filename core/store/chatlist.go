package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
)

// ChatList is what Telegram says about the chats of an account.
type ChatList struct {
	Chats []Chat
	// Moved are groups that became supergroups, old id to new id.
	Moved map[int64]int64
	// Gone are groups and channels that the account is no longer in.
	Gone []int64
	// Held are supergroups that may be the upgrade of a group whose place in the
	// rules matters (see MayHaveMoved), until Telegram says which group they were.
	// Then they are Released.
	Held, Released []int64
	// Kinds are the kinds of known chats that are not in Chats.
	Kinds map[int64]string
	// Complete: Chats has every chat there is.
	Complete bool
	// NotListed is how many more chats there are. nil: this list can't tell.
	NotListed *int
}

// UpsertChats saves chats without the rest of a ChatList.
func (s *Store) UpsertChats(ctx context.Context, chats []Chat) error {
	return s.SaveChatList(ctx, ChatList{Chats: chats})
}

// SaveChatList saves the latest chat list: it inserts or refreshes the chats,
// removes those that are gone, then applies the sync rules (a new chat a rule
// covers is synced right away). A chat that is just missing stays, but loses its
// TopMsgID: the value of an older list would claim that nothing new arrived.
func (s *Store) SaveChatList(ctx context.Context, l ChatList) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// First, so that no rule opens the new id of a group that is excluded.
	if err := moveGroups(ctx, tx, l.Moved); err != nil {
		return err
	}
	if err := removeChats(ctx, tx, l.Gone); err != nil {
		return err
	}
	for id, kind := range l.Kinds {
		if _, err := tx.ExecContext(ctx, `UPDATE chats SET kind = ?, bot = ifnull(bot, 0) WHERE id = ?`, kind, id); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE chats SET top_msg_id = 0 WHERE top_msg_id != 0`); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO chats(id, kind, bot, title, username, access_hash, unread_count, last_message_at, top_msg_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET kind=excluded.kind, bot=excluded.bot, title=excluded.title, username=excluded.username,
			access_hash=excluded.access_hash, unread_count=excluded.unread_count, last_message_at=excluded.last_message_at,
			top_msg_id=excluded.top_msg_id`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, c := range l.Chats {
		if c.ID == 0 || !validKind(c.Kind) {
			return fmt.Errorf("store: invalid chat %d/%q", c.ID, c.Kind)
		}
		if c.ID == TelegramServiceNotificationsUserID {
			continue
		}
		if _, err := stmt.ExecContext(ctx, c.ID, c.Kind, c.Bot, c.Title, c.Username, c.AccessHash, c.UnreadCount, unix(c.LastMessageAt), c.TopMsgID); err != nil {
			return err
		}
	}
	for held, ids := range map[int][]int64{0: l.Released, 1: l.Held} { // no chat is in both
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `UPDATE chats SET held = ? WHERE id = ?`, held, id); err != nil {
				return err
			}
		}
	}
	if l.NotListed != nil {
		if _, err := tx.ExecContext(ctx, `INSERT INTO counters(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, CounterChatsNotListed, *l.NotListed); err != nil {
			return err
		}
	}
	if err := applyRules(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// RemoveChats forgets groups and channels that the account is no longer in,
// with their messages. What the rules say about them stays, for the case that
// the user comes back. Private chats are never removed.
func (s *Store) RemoveChats(ctx context.Context, ids []int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := removeChats(ctx, tx, ids); err != nil {
		return err
	}
	return tx.Commit()
}

func removeChats(ctx context.Context, tx *sql.Tx, ids []int64) error {
	for _, id := range ids {
		if id >= 0 {
			continue
		}
		before, err := queryIDs(ctx, tx, `SELECT old_id FROM moved_groups WHERE new_id = ?`, id)
		if err != nil {
			return err
		}
		for _, id := range append(before, id) {
			if err := dropChat(ctx, tx, id); err != nil {
				return err
			}
		}
	}
	return nil
}

func dropChat(ctx context.Context, tx *sql.Tx, id int64) error {
	for _, q := range []string{
		`DELETE FROM messages WHERE chat_id = ?`,
		`DELETE FROM cursors WHERE chat_id = ?`,
		`DELETE FROM chats WHERE id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return err
		}
	}
	return nil
}

// supergroups and channels have ids from here down, groups those above it.
const channelIDs = -1_000_000_000_000

func isSupergroup(id int64) bool { return id <= channelIDs }

// IsSupergroup reports whether a chat may have been a group with another ID.
func (c Chat) IsSupergroup() bool { return c.Kind == KindGroup && isSupergroup(c.ID) }

// IsBasicGroup reports whether id is that of a group that is no supergroup.
func IsBasicGroup(id int64) bool { return id < 0 && !isSupergroup(id) }

// Moved returns the groups that became supergroups, old id to new id.
func (s *Store) Moved(ctx context.Context) (map[int64]int64, error) {
	return movedGroups(ctx, s.db)
}

func movedGroups(ctx context.Context, q interface {
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
}) (map[int64]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT old_id, new_id FROM moved_groups`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var from, to int64
		if err := rows.Scan(&from, &to); err != nil {
			return nil, err
		}
		out[from] = to
	}
	return out, rows.Err()
}

func queryIDs(ctx context.Context, tx *sql.Tx, q string, args ...any) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// MoveGroups records groups that became supergroups (old id to new id). What
// the user decided about the old one holds for the new one from then on.
func (s *Store) MoveGroups(ctx context.Context, moved map[int64]int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := moveGroups(ctx, tx, moved); err != nil {
		return err
	}
	if err := applyRules(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// AddOrigin records which group a supergroup was, and makes that group a chat of
// its own that is readable if the supergroup is. Without it there is nowhere to
// read the messages from before the upgrade if the chat list never had the group. It
// returns ErrNotFound if the supergroup is not connected any more.
func (s *Store) AddOrigin(ctx context.Context, group int64, supergroup Chat) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// First of all a write, so that nobody can disconnect it from here on.
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO chats(id, kind, bot, title) VALUES (?, ?, 0, ?)`, group, KindGroup, supergroup.Title); err != nil {
		return err
	}
	var connected bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM chats WHERE id = ? AND `+syncedSQL+`)`, supergroup.ID).Scan(&connected); err != nil {
		return err
	}
	if !connected {
		return ErrNotFound
	}
	if err := moveGroups(ctx, tx, map[int64]int64{group: supergroup.ID}); err != nil {
		return err
	}
	if err := applyRules(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Origin returns the group that a supergroup was, 0 if none is known.
func (s *Store) Origin(ctx context.Context, supergroup int64) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT old_id FROM moved_groups WHERE new_id = ?`, supergroup).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// moveGroups hands a choice on once: later the user may change it. If there is
// one about the new id already, that is the later one and stays.
func moveGroups(ctx context.Context, tx *sql.Tx, moved map[int64]int64) error {
	if len(moved) == 0 {
		return nil
	}
	r, err := loadRules(ctx, tx)
	if err != nil {
		return err
	}
	changed := false
	for from, to := range moved {
		if !IsBasicGroup(from) || !isSupergroup(to) {
			return fmt.Errorf("store: group %d can't become %d", from, to)
		}
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO moved_groups(old_id, new_id) VALUES (?, ?)`, from, to)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		changed = true
		if _, err := tx.ExecContext(ctx, `UPDATE chats SET unread_count = 0 WHERE id = ?`, from); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE chats SET held = 0 WHERE id = ?`, to); err != nil {
			return err
		}
		decided := slices.Contains(r.ManualIncludeIDs, to) || slices.Contains(r.ManualExcludeIDs, to)
		if slices.Contains(r.ManualIncludeIDs, from) {
			r.ManualIncludeIDs = without(r.ManualIncludeIDs, from)
			if !decided {
				r.ManualIncludeIDs = append(r.ManualIncludeIDs, to)
			}
		}
		if slices.Contains(r.ManualExcludeIDs, from) {
			r.ManualExcludeIDs = without(r.ManualExcludeIDs, from)
			if !decided {
				r.ManualExcludeIDs = append(r.ManualExcludeIDs, to)
			}
		}
	}
	if !changed {
		return nil
	}
	return saveRules(ctx, tx, r, nil)
}

// followMoves replaces old ids of upgraded groups in the manual lists. They get
// there when an older version, which has both groups in its list, changes the
// rules. A group it excluded stays excluded; opening the old one, which gets no
// messages any more, doesn't open the new one.
func (r *SyncRules) followMoves(moved map[int64]int64) {
	for _, id := range slices.Clone(r.ManualExcludeIDs) {
		if to, ok := moved[id]; ok {
			r.ManualExcludeIDs = append(without(r.ManualExcludeIDs, id), to)
			r.ManualIncludeIDs = without(r.ManualIncludeIDs, to)
		}
	}
	r.ManualIncludeIDs = slices.DeleteFunc(r.ManualIncludeIDs, func(id int64) bool { return moved[id] != 0 })
}

// MayHaveMoved returns the groups whose upgrade would matter: those the user
// chose one by one, and with a folder rule every one, because the folder may name
// or leave out any of them. moved and basic are the upgrades and groups known.
func (r SyncRules) MayHaveMoved(moved map[int64]int64, basic []int64) []int64 {
	ids := slices.Concat(r.ManualExcludeIDs, r.ManualIncludeIDs)
	if len(r.AutoFolderIDs) > 0 {
		ids = append(ids, basic...)
	}
	return slices.DeleteFunc(sortedUnique(ids), func(id int64) bool { return !IsBasicGroup(id) || moved[id] != 0 })
}

// mayBeUpgrade reports whether a supergroup that is new here may be one of those
// groups, under its new id.
func mayBeUpgrade(ctx context.Context, tx *sql.Tx, id int64) (bool, error) {
	r, err := loadRules(ctx, tx)
	if err != nil {
		return false, err
	}
	moved, err := movedGroups(ctx, tx)
	if err != nil {
		return false, err
	}
	for _, to := range moved {
		if to == id {
			return false, nil
		}
	}
	basic, err := queryIDs(ctx, tx, `SELECT id FROM chats WHERE id < 0 AND id > ?`, channelIDs)
	return len(r.MayHaveMoved(moved, basic)) > 0, err
}
