package db

import (
	"database/sql"
	"fmt"
	"time"
)

// RecordRememberOutcome records what the `remember:` line of owner message
// messageID came to (instruction_chat_outcomes): one of db.RememberOutcome's
// values, or chatstore's empty, not_owner_text, or failed. lineID is the
// instruction_chat_lines row of an added outcome (0 = none, stored NULL). A
// second record for the same message replaces the first. Written by a
// composed Tune turn's own process (`ai query --persist --compose
// inbox_tuning`), after its start commit and before `started`.
func (db *DB) RecordRememberOutcome(messageID, conversationID int64, outcome string, lineID int64, now time.Time) error {
	_, err := db.Exec(`INSERT INTO instruction_chat_outcomes (message_id, conversation_id, outcome, line_id, added_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(message_id) DO UPDATE SET conversation_id = excluded.conversation_id, outcome = excluded.outcome,
			line_id = excluded.line_id, added_at = excluded.added_at`,
		messageID, conversationID, outcome, sql.NullInt64{Int64: lineID, Valid: lineID != 0}, instructionStamp(now))
	if err != nil {
		return fmt.Errorf("recording the remember outcome of message %d: %w", messageID, err)
	}
	return nil
}
