package db

import (
	"database/sql"
	"fmt"
	"time"
)

// WatchmanHandoverChatKey is the client_key of the line a hand-over writes
// into the goal's chat; armedAt is the armed_at of the session's arming row,
// so each hand-over has one line.
func WatchmanHandoverChatKey(armedAt time.Time) string {
	return fmt.Sprintf("%shandover:%d", WatchmanChatKeyPrefix, armedAt.UnixNano())
}

// InsertWatchmanChatNoteTx adds one finished assistant message that belongs to
// no turn to conversation conv; key (under WatchmanChatKeyPrefix) marks it as
// Watchman's own note and keeps a second one with the same key out (inserted
// false). A note written hangs under the chat's leaf and becomes it (#3014
// D1b); a skipped one moves nothing (its LastInsertId would name a stale row).
func InsertWatchmanChatNoteTx(tx *sql.Tx, conv int64, text, key string) (inserted bool, err error) {
	res, err := tx.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, client_key)
		VALUES (?, 'assistant', ?, ?, '', ?) ON CONFLICT DO NOTHING`,
		conv, text, float64(time.Now().UnixNano())/1e9, key)
	if err != nil {
		return false, fmt.Errorf("writing to the Watchman chat: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return false, err
	}
	if err := LinkChatRowTx(tx, conv, id, nil); err != nil {
		return false, fmt.Errorf("linking the Watchman chat's note: %w", err)
	}
	return true, nil
}
