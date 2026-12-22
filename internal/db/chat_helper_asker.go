package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ChatCaller is who in a chat made a tool call.
type ChatCaller struct {
	// Known: the chat's stored steps hold the call.
	Known bool
	// HelperStepID is the call's chat_turn_helper_events row, 0 for a call of
	// the chat itself.
	HelperStepID int64
	// HelperDescription is the helper's, as its model wrote it.
	HelperDescription string
}

// ChatCaller finds the call toolUseID among the steps conversationID's
// answers stored: a helper's, or the chat's own. The zero value is a call
// they do not hold, or not yet.
func (db *DB) ChatCaller(ctx context.Context, conversationID int64, toolUseID string) (ChatCaller, error) {
	c := ChatCaller{Known: true}
	err := db.QueryRowContext(ctx, `SELECT step, description FROM (
	SELECT e.id AS step, h.description AS description, 0 AS own
	FROM chat_turn_helper_events e
	JOIN chat_turn_helpers h ON h.id = e.helper_id
	JOIN chat_messages m ON m.id = h.message_id
	WHERE m.conversation_id = ?1 AND e.kind = 'tool' AND e.event_key = ?2
	UNION ALL
	SELECT 0, '', 1
	FROM chat_turn_steps s
	JOIN chat_messages m ON m.id = s.message_id
	WHERE m.conversation_id = ?1 AND s.tool_id = ?2 AND s.name <> ''
) ORDER BY own, step DESC LIMIT 1`, conversationID, toolUseID).Scan(&c.HelperStepID, &c.HelperDescription)
	if errors.Is(err, sql.ErrNoRows) {
		return ChatCaller{}, nil
	}
	if err != nil {
		return ChatCaller{}, fmt.Errorf("finding who made a chat's call: %w", err)
	}
	return c, nil
}

// MarkChatHelperStepWaiting shows the helper step stepID as waiting for the
// owner. Only an open step of a running helper waits, so whatever ends either
// wins, before this write or after it.
func (db *DB) MarkChatHelperStepWaiting(ctx context.Context, stepID int64) error {
	if _, err := db.ExecContext(ctx, `UPDATE chat_turn_helper_events SET waiting = 1
WHERE id = ? AND kind = 'tool' AND ended_at IS NULL
AND helper_id IN (SELECT id FROM chat_turn_helpers WHERE status = 'running')`, stepID); err != nil {
		return fmt.Errorf("marking a helper's step as waiting: %w", err)
	}
	return nil
}
