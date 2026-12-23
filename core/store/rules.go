package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// SyncRules decide which chats GramCrew may read. A chat matched by a rule
// is synced unless the user excluded it; any other chat only if the user
// included it by hand. The exclusion always wins.
type SyncRules struct {
	// AutoAllDMs syncs every private chat (kind user).
	AutoAllDMs bool `json:"auto_all_dms"`
	// AutoAllGroups syncs every group and supergroup (never channels).
	AutoAllGroups bool `json:"auto_all_groups"`
	// AutoFolderIDs syncs the chats of these Telegram folders (dialog filter
	// ids), channels excepted.
	AutoFolderIDs []int `json:"auto_folder_ids"`
	// ManualIncludeIDs are chats no rule covers that the user switched on.
	ManualIncludeIDs []int64 `json:"manual_include_ids"`
	// ManualExcludeIDs are chats a rule covers that the user switched off.
	ManualExcludeIDs []int64 `json:"manual_exclude_ids"`
}

// Why a chat is (or is not) synced, for the chat list.
const (
	SourceAuto     = "auto"     // matched by a rule
	SourceExcluded = "excluded" // matched by a rule, switched off by the user
	SourceManual   = "manual"   // switched on by the user
	SourceNone     = "none"
)

// MaxAutoBackfill is how many rule-matched chats (the most recently active)
// have their history fetched. The others only collect messages that arrive
// live, so switching on "All DMs" never fires hundreds of history requests.
const MaxAutoBackfill = 30

// RulesActive reports whether any automatic rule is on.
func (r SyncRules) RulesActive() bool {
	return r.AutoAllDMs || r.AutoAllGroups || len(r.AutoFolderIDs) > 0
}

func (r SyncRules) normalized() SyncRules {
	r.AutoFolderIDs = sortedUnique(r.AutoFolderIDs)
	r.ManualIncludeIDs = without(sortedUnique(r.ManualIncludeIDs), TelegramServiceNotificationsUserID)
	r.ManualExcludeIDs = without(sortedUnique(r.ManualExcludeIDs), TelegramServiceNotificationsUserID)
	return r
}

func sortedUnique[T int | int64](in []T) []T {
	out := append([]T{}, in...)
	slices.Sort(out)
	return slices.Compact(out)
}

// matched is the one place that decides whether a rule covers a chat.
func (r SyncRules) matched(kind string, folders map[int]bool) bool {
	switch {
	case r.AutoAllDMs && kind == KindUser:
		return true
	case r.AutoAllGroups && kind == KindGroup:
		return true
	case kind == KindChannel:
		return false
	}
	for _, f := range r.AutoFolderIDs {
		if folders[f] {
			return true
		}
	}
	return false
}

// source applies the rules to one chat.
func (r SyncRules) source(id int64, kind string, folders map[int]bool) string {
	if id == TelegramServiceNotificationsUserID {
		return SourceNone
	}
	if r.matched(kind, folders) {
		if slices.Contains(r.ManualExcludeIDs, id) {
			return SourceExcluded
		}
		return SourceAuto
	}
	if slices.Contains(r.ManualIncludeIDs, id) {
		return SourceManual
	}
	return SourceNone
}

func syncs(source string) bool { return source == SourceAuto || source == SourceManual }

// SyncRules returns the saved rules.
func (s *Store) SyncRules(ctx context.Context) (SyncRules, error) {
	return loadRules(ctx, s.db)
}

type querier interface {
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

func loadRules(ctx context.Context, q querier) (SyncRules, error) {
	var raw string
	err := q.QueryRowContext(ctx, `SELECT rules FROM sync_rules WHERE id = 1`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return SyncRules{}.normalized(), nil
	}
	if err != nil {
		return SyncRules{}, err
	}
	var r SyncRules
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return SyncRules{}, fmt.Errorf("store: corrupt sync rules: %w", err)
	}
	return r.normalized(), nil
}

// SetSyncRules replaces every rule and list, then applies them.
func (s *Store) SetSyncRules(ctx context.Context, r SyncRules) (SyncRules, error) {
	return s.editRules(ctx, func(tx *sql.Tx, old *SyncRules) error {
		if slices.Contains(r.ManualIncludeIDs, TelegramServiceNotificationsUserID) {
			return ErrServiceNotifications
		}
		*old = r
		return nil
	})
}

// SetAutoRules changes the automatic rules and keeps the manual lists.
func (s *Store) SetAutoRules(ctx context.Context, allDMs, allGroups bool, folderIDs []int) (SyncRules, error) {
	return s.editRules(ctx, func(tx *sql.Tx, r *SyncRules) error {
		r.AutoAllDMs, r.AutoAllGroups, r.AutoFolderIDs = allDMs, allGroups, folderIDs
		return nil
	})
}

// SetChatsSync switches chats on or off. For a chat a rule covers that
// means taking it off (or putting it on) the exclude list; for any other
// chat, the include list.
func (s *Store) SetChatsSync(ctx context.Context, ids []int64, on bool) (SyncRules, error) {
	return s.editRules(ctx, func(tx *sql.Tx, r *SyncRules) error {
		folders, err := folderMap(ctx, tx)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if id == TelegramServiceNotificationsUserID {
				if on {
					return ErrServiceNotifications
				}
				continue // never on
			}
			var kind string
			err := tx.QueryRowContext(ctx, `SELECT kind FROM chats WHERE id = ?`, id).Scan(&kind)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("store: unknown chat %d", id)
			}
			if err != nil {
				return err
			}
			matched := r.matched(kind, folders[id])
			switch {
			case matched && on:
				r.ManualExcludeIDs = without(r.ManualExcludeIDs, id)
			case matched && !on:
				r.ManualExcludeIDs = append(r.ManualExcludeIDs, id)
				r.ManualIncludeIDs = without(r.ManualIncludeIDs, id)
			case on:
				r.ManualIncludeIDs = append(r.ManualIncludeIDs, id)
				r.ManualExcludeIDs = without(r.ManualExcludeIDs, id)
			default:
				r.ManualIncludeIDs = without(r.ManualIncludeIDs, id)
			}
		}
		return nil
	})
}

func without(ids []int64, id int64) []int64 {
	return slices.DeleteFunc(ids, func(v int64) bool { return v == id })
}

// SetSelected makes ids the exact allowlist: every rule off, ids included
// by hand (the CLI's `allow`). Unknown chats are rejected.
func (s *Store) SetSelected(ctx context.Context, ids []int64) error {
	_, err := s.editRules(ctx, func(tx *sql.Tx, r *SyncRules) error {
		for _, id := range ids {
			if id == TelegramServiceNotificationsUserID {
				return ErrServiceNotifications
			}
			var one int
			if err := tx.QueryRowContext(ctx, `SELECT 1 FROM chats WHERE id = ?`, id).Scan(&one); err != nil {
				return fmt.Errorf("store: unknown chat %d", id)
			}
		}
		*r = SyncRules{ManualIncludeIDs: ids}
		return nil
	})
	return err
}

func (s *Store) editRules(ctx context.Context, edit func(tx *sql.Tx, r *SyncRules) error) (SyncRules, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SyncRules{}, err
	}
	defer func() { _ = tx.Rollback() }()
	r, err := loadRules(ctx, tx)
	if err != nil {
		return SyncRules{}, err
	}
	if err := edit(tx, &r); err != nil {
		return SyncRules{}, err
	}
	r = r.normalized()
	for _, f := range r.AutoFolderIDs {
		if f <= 0 {
			return SyncRules{}, fmt.Errorf("store: invalid folder id %d", f)
		}
	}
	if err := saveRules(ctx, tx, r); err != nil {
		return SyncRules{}, err
	}
	if err := applyRules(ctx, tx); err != nil {
		return SyncRules{}, err
	}
	return r, tx.Commit()
}

func saveRules(ctx context.Context, tx *sql.Tx, r SyncRules) error {
	b, err := json.Marshal(r.normalized())
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO sync_rules(id, rules) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET rules = excluded.rules`, string(b))
	return err
}

// folderMap returns, per chat, the folders it belongs to.
func folderMap(ctx context.Context, tx *sql.Tx) (map[int64]map[int]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT folder_id, chat_id FROM folder_chats`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]map[int]bool{}
	for rows.Next() {
		var f int
		var id int64
		if err := rows.Scan(&f, &id); err != nil {
			return nil, err
		}
		if out[id] == nil {
			out[id] = map[int]bool{}
		}
		out[id][f] = true
	}
	return out, rows.Err()
}

// applyRules works out every chat's source and selection from the rules,
// then drops the messages and cursors of chats that are no longer synced.
// Every change to the rules, the chats or the folders runs it in the same
// transaction, so `selected` (which every read and write checks in SQL)
// always matches the rules.
func applyRules(ctx context.Context, tx *sql.Tx) error {
	r, err := loadRules(ctx, tx)
	if err != nil {
		return err
	}
	folders, err := folderMap(ctx, tx)
	if err != nil {
		return err
	}
	type row struct {
		id   int64
		kind string
		src  string
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, kind, sync_source FROM chats`)
	if err != nil {
		return err
	}
	var changed []row
	for rows.Next() {
		var c row
		if err := rows.Scan(&c.id, &c.kind, &c.src); err != nil {
			rows.Close()
			return err
		}
		if src := r.source(c.id, c.kind, folders[c.id]); src != c.src {
			c.src = src
			changed = append(changed, c)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range changed {
		if _, err := tx.ExecContext(ctx, `UPDATE chats SET sync_source = ?, selected = ? WHERE id = ?`, c.src, boolInt(syncs(c.src)), c.id); err != nil {
			return err
		}
	}
	if len(changed) == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE chat_id NOT IN (SELECT id FROM chats WHERE `+syncedSQL+`)`); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM cursors WHERE chat_id NOT IN (SELECT id FROM chats WHERE `+syncedSQL+`)`)
	return err
}

// SetFolderMembers records which chats each Telegram folder holds (all
// folders at once; a folder left out is gone) and applies the rules.
func (s *Store) SetFolderMembers(ctx context.Context, members map[int][]int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM folder_chats`); err != nil {
		return err
	}
	for f, ids := range members {
		for _, id := range ids {
			if id == TelegramServiceNotificationsUserID {
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO folder_chats(folder_id, chat_id) VALUES (?, ?)`, f, id); err != nil {
				return err
			}
		}
	}
	if err := applyRules(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// FolderChatIDs returns the recorded members of a folder.
func (s *Store) FolderChatIDs(ctx context.Context, folder int) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT chat_id FROM folder_chats WHERE folder_id = ? ORDER BY chat_id`, folder)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// EnsureChat adds a chat first seen in a live update (a new DM or group) and
// applies the rules to it, so its messages are kept if a rule covers it.
// A chat already known is left as it is. Reports whether it was added.
func (s *Store) EnsureChat(ctx context.Context, c Chat) (bool, error) {
	if c.ID == 0 || !validKind(c.Kind) {
		return false, fmt.Errorf("store: invalid chat %d/%q", c.ID, c.Kind)
	}
	if c.ID == TelegramServiceNotificationsUserID {
		return false, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO chats(id, kind, title, username, access_hash, last_message_at) VALUES (?, ?, ?, ?, ?, ?)`,
		c.ID, c.Kind, c.Title, c.Username, c.AccessHash, unix(c.LastMessageAt))
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	if err := applyRules(ctx, tx); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// BackfillPlan picks, from the synced chats (newest activity first, as
// SelectedChats returns them), the ones whose history is fetched: every
// chat included by hand and the MaxAutoBackfill most recent rule-matched
// chats.
func BackfillPlan(selected []Chat) []Chat {
	live := LiveOnly(selected)
	out := []Chat{}
	for _, c := range selected {
		if !live[c.ID] {
			out = append(out, c)
		}
	}
	return out
}

// LiveOnly returns the synced rule-matched chats past the first
// MaxAutoBackfill (newest activity first): no history is fetched for them,
// only messages that arrive while GramCrew runs.
func LiveOnly(chats []Chat) map[int64]bool {
	out := map[int64]bool{}
	n := 0
	for _, c := range chats {
		if !c.Selected || c.SyncSource != SourceAuto {
			continue
		}
		if n++; n > MaxAutoBackfill {
			out[c.ID] = true
		}
	}
	return out
}

// migrateRules brings an index from before sync rules up to date: the
// column and tables are added, and the chats ticked so far become manual
// includes with every rule off.
func migrateRules(db *sql.DB) error {
	if err := addColumn(db, "chats", "sync_source", `TEXT NOT NULL DEFAULT 'none'`); err != nil {
		return err
	}
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sync_rules`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM chats WHERE selected = 1`)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := saveRules(ctx, tx, SyncRules{ManualIncludeIDs: ids}); err != nil {
		return err
	}
	if err := applyRules(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// NeedsWipe reports whether the index must be wiped before userID uses it:
// it belongs to another account (whose session ended without a local
// sign-out), or it has no recorded owner (written before owners were) and
// the user had to sign in again, so it may be anyone's. An index without an
// owner on a session that was still signed in stays.
func (s *Store) NeedsWipe(ctx context.Context, userID int64, freshLogin bool) (bool, error) {
	if userID == 0 {
		return false, errors.New("store: no account id")
	}
	var owner int64
	err := s.db.QueryRowContext(ctx, `SELECT user_id FROM account WHERE id = 1`).Scan(&owner)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if owner != 0 {
		return owner != userID, nil
	}
	if !freshLogin {
		return false, nil
	}
	var chats int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM chats`).Scan(&chats); err != nil {
		return false, err
	}
	return chats > 0, nil
}

// SetAccount records which Telegram account the index belongs to.
func (s *Store) SetAccount(ctx context.Context, userID int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO account(id, user_id) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET user_id = excluded.user_id`, userID)
	return err
}
