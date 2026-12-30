package chatstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"watchtower/internal/db"
)

// ErrTooManyTaken refuses a message when limit messages wait in its chat
// already.
var ErrTooManyTaken = errors.New("chatstore: too many messages wait in this chat")

// TakeTurn stores t, a phone's message to a Watchman goal chat, as waiting
// (chat_taken_turns) with the model pick it was sent with: routing, which
// also becomes the chat's pick, or the chat's own pick when the send had
// none. Nothing is written when it is refused: ErrTooManyTaken with limit
// messages waiting, ErrAttachmentMissing for a file that is not pending in the
// chat, ErrConversationGone when the chat is gone.
func TakeTurn(ctx context.Context, d *db.DB, t db.TakenTurn, routing *Routing, limit int) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("taking a message: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var provider, model sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT provider, model FROM chat_conversations WHERE id = ?`, t.ConversationID).Scan(&provider, &model)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConversationGone
	}
	if err != nil {
		return fmt.Errorf("taking a message: %w", err)
	}
	var waiting int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM chat_taken_turns WHERE conversation_id = ? AND error = ''`,
		t.ConversationID).Scan(&waiting); err != nil {
		return fmt.Errorf("taking a message: %w", err)
	}
	if waiting >= limit {
		return ErrTooManyTaken
	}
	if _, err := pendingAttachmentsTx(tx, t.ConversationID, t.AttachmentIDs); err != nil {
		return err
	}
	t.Provider, t.Model = provider.String, model.String
	if routing != nil {
		t.Provider, t.Model = routing.Provider, routing.Model
		if routing.Automatic {
			t.Provider, t.Model = "", ""
		}
		if err := SetEmbeddedModel(tx, t.ConversationID, t.Provider, t.Model); err != nil {
			return err
		}
	}
	if err := db.InsertTakenTurn(ctx, tx, t); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("taking a message: %w", err)
	}
	return nil
}
