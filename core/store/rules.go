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
// included it by hand. The exclusion always wins. No rule matches a chat of
// KindOther, and nothing opens Telegram's service notifications.
type SyncRules struct {
	// AutoAllDMs syncs every private chat with a person, Saved Messages too.
	AutoAllDMs bool `json:"auto_all_dms"`
	// AutoAllBots syncs every private chat with a bot.
	AutoAllBots bool `json:"auto_all_bots"`
	// AutoAllGroups syncs every group and supergroup.
	AutoAllGroups bool `json:"auto_all_groups"`
	// AutoAllChannels syncs every broadcast channel.
	AutoAllChannels bool `json:"auto_all_channels"`
	// AutoFolderIDs syncs the chats of these Telegram folders (dialog filter
	// ids), channels and bots included.
	AutoFolderIDs []int `json:"auto_folder_ids"`
	// FoldersWithoutChannels are those of AutoFolderIDs that the user chose
	// when a folder did not bring its channels yet. ChangeRules adds them.
	FoldersWithoutChannels []int `json:"folders_without_channels"`
	// ManualIncludeIDs are chats no rule covers that the user switched on.
	ManualIncludeIDs []int64 `json:"manual_include_ids"`
	// ManualExcludeIDs are chats a rule covers that the user switched off.
	ManualExcludeIDs []int64 `json:"manual_exclude_ids"`
}

// UnmarshalJSON also reads rules written before AutoAllBots existed. All DMs
// covered the bots then, and folders left channels out.
func (r *SyncRules) UnmarshalJSON(b []byte) error {
	type Plain SyncRules
	v := struct {
		Plain
		Bots *bool `json:"auto_all_bots"`
	}{}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*r = SyncRules(v.Plain)
	if v.Bots != nil {
		r.AutoAllBots = *v.Bots
	} else {
		r.AutoAllBots, r.FoldersWithoutChannels = r.AutoAllDMs, slices.Clone(r.AutoFolderIDs)
	}
	return nil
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

// MaxChannelBackfill is the same for channels. They have places of their own:
// they post so much that they would take all of those of groups and people.
const MaxChannelBackfill = 10

// RulesActive reports whether any automatic rule is on.
func (r SyncRules) RulesActive() bool {
	return r.AutoAllDMs || r.AutoAllBots || r.AutoAllGroups || r.AutoAllChannels || len(r.AutoFolderIDs) > 0
}

func (r SyncRules) normalized() SyncRules {
	r.AutoFolderIDs = sortedUnique(r.AutoFolderIDs)
	r.FoldersWithoutChannels = slices.DeleteFunc(sortedUnique(r.FoldersWithoutChannels), func(f int) bool { return !slices.Contains(r.AutoFolderIDs, f) })
	r.ManualIncludeIDs = without(sortedUnique(r.ManualIncludeIDs), TelegramServiceNotificationsUserID)
	r.ManualExcludeIDs = without(sortedUnique(r.ManualExcludeIDs), TelegramServiceNotificationsUserID)
	return r
}

func sortedUnique[T int | int64](in []T) []T {
	out := append([]T{}, in...)
	slices.Sort(out)
	return slices.Compact(out)
}

// facts are what the rules go by, as Telegram says it.
type facts struct {
	id   int64
	kind string
	bot  sql.NullBool // of a private chat; not valid: nobody knows yet
	// folders the chat belongs to.
	folders map[int]bool
	held    bool // see Chat.Held
}

// matched is the one place that decides whether a rule covers a chat.
func (r SyncRules) matched(c facts) bool {
	if c.id == TelegramServiceNotificationsUserID {
		return false
	}
	switch c.kind {
	case KindUser:
		// Without knowing which of the two it is, it takes both rules.
		maybePerson, maybeBot := !c.bot.Valid || !c.bot.Bool, !c.bot.Valid || c.bot.Bool
		if (r.AutoAllDMs || !maybePerson) && (r.AutoAllBots || !maybeBot) {
			return true
		}
	case KindGroup:
		if r.AutoAllGroups {
			return true
		}
	case KindChannel:
		if r.AutoAllChannels {
			return true
		}
	default:
		return false
	}
	for _, f := range r.AutoFolderIDs {
		if c.folders[f] && (c.kind != KindChannel || !slices.Contains(r.FoldersWithoutChannels, f)) {
			return true
		}
	}
	return false
}

// source applies the rules to one chat.
func (r SyncRules) source(c facts) string {
	if c.id == TelegramServiceNotificationsUserID {
		return SourceNone
	}
	if r.matched(c) {
		if c.held || slices.Contains(r.ManualExcludeIDs, c.id) {
			return SourceExcluded
		}
		return SourceAuto
	}
	if slices.Contains(r.ManualIncludeIDs, c.id) {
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
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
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
	var saved struct {
		Now *SyncRules `json:"now"` // see saveRules
	}
	if err := json.Unmarshal([]byte(raw), &saved); err != nil {
		return SyncRules{}, fmt.Errorf("store: corrupt sync rules: %w", err)
	}
	if saved.Now != nil {
		return saved.Now.normalized(), nil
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

// SetAutoRules changes the automatic rules to those of auto and keeps the
// manual lists. A folder that is new in it brings its channels. One that was
// chosen before stays as it is, whatever auto.FoldersWithoutChannels says.
func (s *Store) SetAutoRules(ctx context.Context, auto SyncRules) (SyncRules, error) {
	return s.editRules(ctx, func(tx *sql.Tx, r *SyncRules) error {
		auto.FoldersWithoutChannels = r.FoldersWithoutChannels
		auto.ManualIncludeIDs, auto.ManualExcludeIDs = r.ManualIncludeIDs, r.ManualExcludeIDs
		*r = auto
		return nil
	})
}

// RuleChange switches single rules. What is nil stays as it is.
type RuleChange struct {
	DMs      *bool `json:"dms,omitempty"`
	Bots     *bool `json:"bots,omitempty"`
	Groups   *bool `json:"groups,omitempty"`
	Channels *bool `json:"channels,omitempty"`
	// Folders switches single folders (dialog filter ids) on or off. One that
	// was off brings its channels.
	Folders map[int]bool `json:"folders,omitempty"`
	// FolderChannels are chosen folders whose channels are to be read, too
	// (see SyncRules.FoldersWithoutChannels).
	FolderChannels []int `json:"folder_channels,omitempty"`
}

// Empty reports whether c changes nothing.
func (c RuleChange) Empty() bool {
	return c.DMs == nil && c.Bots == nil && c.Groups == nil && c.Channels == nil && len(c.Folders) == 0 && len(c.FolderChannels) == 0
}

// ChangeRules applies c and returns the rules after it.
func (s *Store) ChangeRules(ctx context.Context, c RuleChange) (SyncRules, error) {
	return s.editRules(ctx, func(tx *sql.Tx, r *SyncRules) error {
		for to, on := range map[*bool]*bool{&r.AutoAllDMs: c.DMs, &r.AutoAllBots: c.Bots, &r.AutoAllGroups: c.Groups, &r.AutoAllChannels: c.Channels} {
			if on != nil {
				*to = *on
			}
		}
		for f, on := range c.Folders {
			if f <= 0 {
				return fmt.Errorf("store: invalid folder id %d", f)
			}
			r.AutoFolderIDs = slices.DeleteFunc(r.AutoFolderIDs, func(id int) bool { return id == f })
			if on {
				r.AutoFolderIDs = append(r.AutoFolderIDs, f)
			}
		}
		for _, f := range c.FolderChannels {
			if !slices.Contains(r.AutoFolderIDs, f) {
				return fmt.Errorf("store: folder %d is not connected", f)
			}
		}
		r.FoldersWithoutChannels = slices.DeleteFunc(r.FoldersWithoutChannels, func(f int) bool { return slices.Contains(c.FolderChannels, f) })
		return nil
	})
}

// SetChatsSync switches chats on or off. For a chat a rule covers that
// means taking it off (or putting it on) the exclude list; for any other
// chat, the include list.
func (s *Store) SetChatsSync(ctx context.Context, ids []int64, on bool) (SyncRules, error) {
	return s.editRules(ctx, func(tx *sql.Tx, r *SyncRules) error {
		moved, err := movedGroups(ctx, tx)
		if err != nil {
			return err
		}
		folders, err := folderMap(ctx, tx, moved)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if to, ok := moved[id]; ok {
				id = to
			}
			if id == TelegramServiceNotificationsUserID {
				if on {
					return ErrServiceNotifications
				}
				continue // never on
			}
			c := facts{id: id, folders: folders[id]}
			err := tx.QueryRowContext(ctx, `SELECT kind, bot FROM chats WHERE id = ?`, id).Scan(&c.kind, &c.bot)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("store: unknown chat %d", id)
			}
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE chats SET held = 0 WHERE id = ?`, id); err != nil { // the user decided
				return err
			}
			matched := r.matched(c)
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
		moved, err := movedGroups(ctx, tx)
		if err != nil {
			return err
		}
		ids := slices.Clone(ids)
		for i, id := range ids {
			if to, ok := moved[id]; ok {
				ids[i] = to
			}
			if id == TelegramServiceNotificationsUserID {
				return ErrServiceNotifications
			}
			res, err := tx.ExecContext(ctx, `UPDATE chats SET held = 0 WHERE id = ?`, id)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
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
	// Writing first takes the write lock, so this waits for a change that is
	// being made elsewhere. A transaction that has read before it writes can't
	// wait: SQLite refuses it.
	if _, err := tx.ExecContext(ctx, `UPDATE sync_rules SET rules = rules WHERE id = 1`); err != nil {
		return SyncRules{}, err
	}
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
	if err := saveRules(ctx, tx, r, nil); err != nil {
		return SyncRules{}, err
	}
	if err := applyRules(ctx, tx); err != nil {
		return SyncRules{}, err
	}
	return r, tx.Commit()
}

// saveRules writes the rules under "now". Next to it are the fields that a
// version before AutoAllBots reads, in a form that opens no more there than the
// rules do here: auto_all_dms, which covers bots for it, is on only if both are,
// and none of the closed chats is left to its rules. applyRules, which has to run
// before the transaction ends, knows which chats those are.
//
// When such a version changes the rules, it drops "now". What it can't express,
// for example All Channels, is then off.
func saveRules(ctx context.Context, tx *sql.Tx, r SyncRules, closed []int64) error {
	r = r.normalized()
	b, err := json.Marshal(struct {
		DMs     bool      `json:"auto_all_dms"`
		Groups  bool      `json:"auto_all_groups"`
		Folders []int     `json:"auto_folder_ids"`
		Include []int64   `json:"manual_include_ids"`
		Exclude []int64   `json:"manual_exclude_ids"`
		Now     SyncRules `json:"now"`
	}{
		r.AutoAllDMs && r.AutoAllBots, r.AutoAllGroups, r.AutoFolderIDs,
		slices.DeleteFunc(slices.Clone(r.ManualIncludeIDs), func(id int64) bool { return slices.Contains(closed, id) || slices.Contains(r.ManualExcludeIDs, id) }),
		sortedUnique(slices.Concat(r.ManualExcludeIDs, closed)), r,
	})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO sync_rules(id, rules) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET rules = excluded.rules WHERE rules != excluded.rules`, string(b))
	return err
}

// opensBefore reports whether a version before AutoAllBots may read a chat by
// its rules, or because it is in the include list.
func (r SyncRules) opensBefore(row int64, c facts) bool {
	inFolder := slices.ContainsFunc(r.AutoFolderIDs, func(f int) bool { return c.folders[f] })
	switch c.kind {
	case KindUser:
		inFolder = inFolder || r.AutoAllDMs && r.AutoAllBots
	case KindGroup:
		inFolder = inFolder || r.AutoAllGroups
	case KindOther:
		// It takes the direct messages of a channel for a group, and works out
		// the folders with that.
		inFolder = r.AutoAllGroups || len(r.AutoFolderIDs) > 0
	default:
		inFolder = false
	}
	return inFolder || slices.Contains(r.ManualIncludeIDs, row)
}

// folderMap returns, per chat, the folders it belongs to. A folder that names a
// group by the id from before its upgrade holds the supergroup.
func folderMap(ctx context.Context, tx *sql.Tx, moved map[int64]int64) (map[int64]map[int]bool, error) {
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
		if to, ok := moved[id]; ok {
			id = to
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
	moved, err := movedGroups(ctx, tx)
	if err != nil {
		return err
	}
	r.followMoves(moved)
	folders, err := folderMap(ctx, tx, moved)
	if err != nil {
		return err
	}
	type row struct {
		id  int64
		src string
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, kind, bot, sync_source, held FROM chats`)
	if err != nil {
		return err
	}
	var changed []row
	closed := []int64{} // see saveRules
	for rows.Next() {
		var id int64
		var c facts
		var was string
		if err := rows.Scan(&id, &c.kind, &c.bot, &was, &c.held); err != nil {
			rows.Close()
			return err
		}
		// The messages from before an upgrade are readable if the group is.
		if c.id = id; moved[id] != 0 {
			c.id = moved[id]
		}
		c.folders = folders[c.id]
		src := r.source(c)
		if src != was {
			changed = append(changed, row{id, src})
		}
		if !syncs(src) && r.opensBefore(id, c) {
			closed = append(closed, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if err := saveRules(ctx, tx, r, closed); err != nil {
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
// folders at once; a folder left out is gone) and applies the rules. It leaves out
// a supergroup that is held, or that no chat list has brought yet: whether it
// belongs there is open. The next sync round adds it.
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
			if isSupergroup(id) {
				var settled bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM chats WHERE id = ?1 AND held = 0)
					OR EXISTS (SELECT 1 FROM moved_groups WHERE new_id = ?1) AND NOT EXISTS (SELECT 1 FROM chats WHERE id = ?1)`, id).Scan(&settled); err != nil {
					return err
				}
				if !settled {
					continue
				}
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
// Of a chat already known only the kind is corrected. Reports whether it was added.
//
// A new supergroup may be the upgrade of a group that the user excluded, for
// example. It is then held until the next sync round finds out.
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
	held := false
	if c.Kind == KindGroup && isSupergroup(c.ID) {
		if held, err = mayBeUpgrade(ctx, tx, c.ID); err != nil {
			return false, err
		}
	}
	res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO chats(id, kind, bot, title, username, access_hash, last_message_at, held) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.Kind, c.Bot, c.Title, c.Username, c.AccessHash, unix(c.LastMessageAt), held)
	if err != nil {
		return false, err
	}
	added, _ := res.RowsAffected()
	if added == 0 {
		res, err := tx.ExecContext(ctx, `UPDATE chats SET kind = ?1, bot = ?2 WHERE id = ?3 AND (kind != ?1 OR bot IS NOT ?2)`, c.Kind, c.Bot, c.ID)
		if err != nil {
			return false, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return false, nil
		}
	}
	if err := applyRules(ctx, tx); err != nil {
		return false, err
	}
	return added > 0, tx.Commit()
}

// BackfillPlan picks, from the synced chats (newest activity first, as
// SelectedChats returns them), the ones whose history is fetched: every chat
// included by hand, and the most recent rule-matched ones (MaxAutoBackfill, and
// MaxChannelBackfill channels). A group from before its upgrade gets no new
// messages.
func BackfillPlan(selected []Chat) []Chat {
	live := LiveOnly(selected)
	out := []Chat{}
	for _, c := range selected {
		if !live[c.ID] && c.MovedTo == 0 {
			out = append(out, c)
		}
	}
	return out
}

// LiveOnly returns the synced rule-matched chats past the first
// MaxAutoBackfill, or MaxChannelBackfill for channels (newest activity first):
// no history is fetched for them, only messages that arrive while GramCrew runs.
func LiveOnly(chats []Chat) map[int64]bool {
	out := map[int64]bool{}
	rest, channels := 0, 0
	for _, c := range chats {
		if !c.Selected || c.SyncSource != SourceAuto || c.MovedTo != 0 {
			continue
		}
		n, limit := &rest, MaxAutoBackfill
		if c.Kind == KindChannel {
			n, limit = &channels, MaxChannelBackfill
		}
		if *n++; *n > limit {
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
	if err := saveRules(ctx, tx, SyncRules{ManualIncludeIDs: ids}, nil); err != nil {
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
