package chatstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"watchtower/internal/db"
)

// SelectEmbeddedBranch shows messageID's branch of the Watchman goal chat
// conv (#3014 D5b): the chat's leaf moves to the newest leaf under it, in
// one write transaction, as SelectBranch does for a main chat. Never
// refused during a turn: a running reply writes its own row by id, so it
// keeps streaming on the branch it started on, and the next turn hangs under
// the leaf it reads at its start. ErrConversationGone for a gone chat;
// ErrNotFound for any chat but a goal chat (a main chat keeps SelectBranch,
// the console and Inbox Tune have no branches here) or a message of another
// chat. Callers: the tower's chat.select_branch (the Mac) and the hub's
// tune_branch_select (the phone).
func (s *Store) SelectEmbeddedBranch(ctx context.Context, conv, messageID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("selecting chat branch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := selectEmbeddedBranchTx(ctx, tx, conv, messageID); err != nil {
		return err
	}
	return tx.Commit()
}

// selectEmbeddedBranchTx is SelectEmbeddedBranch inside tx.
func selectEmbeddedBranchTx(ctx context.Context, tx *sql.Tx, conv, messageID int64) error {
	contextType, err := contextTypeTx(tx, conv)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConversationGone
	}
	if err != nil {
		return err
	}
	if contextType != db.WatchmanGoalContextType {
		return ErrNotFound
	}
	var found bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM chat_messages WHERE id = ? AND conversation_id = ?)`,
		messageID, conv).Scan(&found); err != nil {
		return fmt.Errorf("selecting chat branch: %w", err)
	}
	if !found {
		return ErrNotFound
	}
	// An older binary's unlinked tail is chained first, as the next link
	// would chain it, so the subtree below reads the tree the path rule
	// reads.
	if err := db.ChainChatTailTx(ctx, tx, conv); err != nil {
		return err
	}
	all, err := loadMessagesTx(tx, conv)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`,
		newestLeaf(all, messageID), conv); err != nil {
		return fmt.Errorf("selecting chat branch: %w", err)
	}
	return nil
}
