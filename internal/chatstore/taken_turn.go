package chatstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"watchtower/internal/db"
)

// ErrTooManyTaken refuses a message its chat has no room for.
var ErrTooManyTaken = errors.New("chatstore: too many messages wait in this chat")

// MaxTakenTextBytes is the part of a chat's record (tune_feed) its waiting
// texts may fill, as they are encoded there: the record never cuts one and
// never leaves one out. The rest is for the chat itself.
const MaxTakenTextBytes = 400_000

// TakeTurn stores t, a phone's message to a Watchman goal chat, as waiting
// (chat_taken_turns) with the model pick it was sent with: routing, which
// also becomes the chat's pick, or the chat's own pick when the send had
// none.
//
// It is refused with ErrTooManyTaken when full, asked in the storing
// transaction, says so of the chat's messages (failed ones included). That
// transaction still stores routing as the chat's pick: the phone takes every
// busy answer as "the pick is stored". The pick's other writers are the Mac's
// chat.set_model and a send that starts at once (SetEmbeddedModel): the last
// commit wins. The other refusals write nothing: ErrAttachmentMissing for a
// file that is not pending in the chat, ErrConversationGone when the chat is
// gone.
func TakeTurn(ctx context.Context, d *db.DB, t db.TakenTurn, routing *Routing, full func(taken []db.TakenTurn) bool) error {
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
	taken, err := db.TakenTurns(ctx, tx, t.ConversationID)
	if err != nil {
		return err
	}
	if full(taken) {
		if err := tx.Commit(); err != nil { // the pick alone
			return fmt.Errorf("taking a message: %w", err)
		}
		return ErrTooManyTaken
	}
	if _, err := pendingAttachmentsTx(tx, t.ConversationID, t.AttachmentIDs); err != nil {
		return err
	}
	if err := db.InsertTakenTurn(ctx, tx, t); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("taking a message: %w", err)
	}
	return nil
}
