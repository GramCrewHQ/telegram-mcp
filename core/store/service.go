package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"github.com/GramCrewHQ/telegram-mcp/core/safety"
)

// TelegramServiceNotificationsUserID is the Telegram account that sends login
// codes and new-device alerts. Whoever reads that chat can take over the
// user's account, so no sync rule, manual include or caller can open it.
//
// It is a user, and users keep their raw positive id here (see Chat.ID). The
// ids -777000 and -1000000777000 are unrelated groups.
const TelegramServiceNotificationsUserID = safety.ServiceNotificationsUserID

// ErrServiceNotifications refuses the chat above.
var ErrServiceNotifications = errors.New("gramcrew: Telegram's service notifications (chat 777000) hold login codes and can never be connected, read or written to")

// Conditions on the chats table, part of every query that reads or stores
// chats and messages, so they hold even if a row says otherwise.
var (
	notServiceSQL = "id != " + strconv.FormatInt(TelegramServiceNotificationsUserID, 10)
	syncedSQL     = "(selected = 1 AND " + notServiceSQL + ")"
)

// purgeServiceNotifications deletes what a version without this block indexed.
// The chat's own row stays, switched off and hidden by the conditions above:
// NeedsWipe counts rows to tell whether an index was used by somebody.
func purgeServiceNotifications(db *sql.DB) error {
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, q := range []string{
		`DELETE FROM messages WHERE chat_id = ?`,
		`DELETE FROM cursors WHERE chat_id = ?`,
		`DELETE FROM folder_chats WHERE chat_id = ?`,
		`UPDATE chats SET selected = 0, sync_source = 'none', unread_count = 0 WHERE id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, TelegramServiceNotificationsUserID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
