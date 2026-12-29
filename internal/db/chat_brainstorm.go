package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ChatBrainstormOpen reports whether a chat's brainstorm is open: its changes
// then wait for the owner whatever trust is stored. Conversation 0 and a
// conversation with no row are not open; the caller treats an error as open.
func (db *DB) ChatBrainstormOpen(ctx context.Context, conversationID int64) (bool, error) {
	if conversationID == 0 {
		return false, nil
	}
	var open bool
	err := db.QueryRowContext(ctx, `SELECT brainstorm = 'open' FROM chat_conversations WHERE id = ?`, conversationID).Scan(&open)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the brainstorm mark of chat %d: %w", conversationID, err)
	}
	return open, nil
}
