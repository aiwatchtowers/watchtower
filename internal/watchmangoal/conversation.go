package watchmangoal

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// conversationContext is chat_conversations.context_type of a goal's chat;
// context_id is the target id.
const conversationContext = "watchman_goal"

// ConversationFor is targetID's Watchman chat, created (titled with the
// target's text) when there is none.
func ConversationFor(tx *sql.Tx, targetID int64) (convID int64, err error) {
	ref := strconv.FormatInt(targetID, 10)
	err = tx.QueryRow(`SELECT id FROM chat_conversations WHERE context_type = ? AND context_id = ?
		ORDER BY updated_at DESC, id DESC LIMIT 1`, conversationContext, ref).Scan(&convID)
	if errors.Is(err, sql.ErrNoRows) {
		now := float64(time.Now().UnixNano()) / 1e9
		err = tx.QueryRow(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
			SELECT text, ?, ?, ?, ? FROM targets WHERE id = ? RETURNING id`,
			conversationContext, ref, now, now, targetID).Scan(&convID)
	}
	if err != nil {
		return 0, fmt.Errorf("opening the Watchman chat of target %d: %w", targetID, err)
	}
	return convID, nil
}
