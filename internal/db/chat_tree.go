package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ChatBranches says whether an embedded chat of contextType is a tree like
// the main chat (parent_id + active_leaf_message_id): the two Watchman chats,
// a goal chat and the project console (#3014 D1b). Every other embedded chat
// stays a flat thread. One list, beside chatstore.TakesFiles.
func ChatBranches(contextType string) bool {
	return contextType == WatchmanGoalContextType || contextType == OrchestratorContextType
}

// LinkChatRowTx links row id of conversation conv into the chat's tree, in
// the transaction that inserted it: its parent_id becomes *parent (0 = a
// root), or with a nil parent the chat's current leaf, and the leaf moves to
// id. A leaf that is NULL or names a row gone from the chat (a clear, the
// retention sweep) gives way to the chat's newest earlier row, as migration
// 00235 chains a flat chat. A no-op for any chat ChatBranches does not name:
// the main chat links its rows itself (chatstore's insertMessageTx), the other
// embedded chats stay flat. Every writer of a Watchman chat's rows calls it
// (TestChatMessageInserts_AllLink).
func LinkChatRowTx(tx *sql.Tx, conv, id int64, parent *int64) error {
	var contextType sql.NullString
	err := tx.QueryRow(`SELECT context_type FROM chat_conversations WHERE id = ?`, conv).Scan(&contextType)
	if err != nil {
		return fmt.Errorf("reading chat %d to link message %d: %w", conv, id, err)
	}
	if !ChatBranches(contextType.String) {
		return nil
	}
	var p sql.NullInt64
	switch {
	case parent == nil:
		err = tx.QueryRow(`SELECT COALESCE(
				(SELECT m.id FROM chat_conversations c JOIN chat_messages m
					ON m.id = c.active_leaf_message_id AND m.conversation_id = c.id
					WHERE c.id = ? AND m.id < ?),
				(SELECT MAX(id) FROM chat_messages WHERE conversation_id = ? AND id < ?))`,
			conv, id, conv, id).Scan(&p)
		if err != nil {
			return fmt.Errorf("reading the leaf of chat %d: %w", conv, err)
		}
	case *parent != 0:
		var ok bool
		if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM chat_messages WHERE id = ? AND conversation_id = ? AND id < ?)`,
			*parent, conv, id).Scan(&ok); err != nil {
			return fmt.Errorf("reading the parent of message %d: %w", id, err)
		}
		if !ok {
			return fmt.Errorf("linking message %d: parent %d is no earlier message of chat %d", id, *parent, conv)
		}
		p = sql.NullInt64{Int64: *parent, Valid: true}
	}
	res, err := tx.Exec(`UPDATE chat_messages SET parent_id = ? WHERE id = ? AND conversation_id = ?`, p, id, conv)
	if err != nil {
		return fmt.Errorf("linking message %d: %w", id, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("linking message %d: %w", id, err)
	} else if n != 1 {
		return fmt.Errorf("linking message %d: not a message of chat %d", id, conv)
	}
	if _, err := tx.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, id, conv); err != nil {
		return fmt.Errorf("moving the leaf of chat %d: %w", conv, err)
	}
	return nil
}

// OnChatPathSQL is a condition on chat_messages m: m is on the parent chain
// from a row to its root. Its two arguments are that row's id and its
// conversation's id. The walk only climbs to smaller ids (a parent is always
// older), so a cycle cannot loop and the path's id order is its root-first
// order.
const OnChatPathSQL = `m.id IN (WITH RECURSIVE chat_path(id, parent_id) AS (
		SELECT id, parent_id FROM chat_messages WHERE id = ? AND conversation_id = ?
		UNION ALL
		SELECT p.id, p.parent_id FROM chat_messages p JOIN chat_path ON p.id = chat_path.parent_id AND p.id < chat_path.id
	) SELECT id FROM chat_path)`

// ChatPathFrom is the thread from conversation conv's root to messageID,
// root first: the parent chain ActiveChatPath walks from the leaf, started
// at a given row. A row that is not conv's gives no rows.
func (db *DB) ChatPathFrom(conv, messageID int64) ([]ChatMessage, error) {
	rows, err := db.Query(`SELECT `+chatMessageColumns+` FROM chat_messages m
		WHERE m.conversation_id = ? AND `+OnChatPathSQL+` ORDER BY m.id`, conv, messageID, conv)
	if err != nil {
		return nil, fmt.Errorf("reading the path of conversation %d to message %d: %w", conv, messageID, err)
	}
	return scanChatMessages(rows)
}

// ChatPathEndTx is the row a replay of conversation conv walks from: from
// itself when it is not 0 (the turn's own owner row), else the chat's leaf.
// 0 when there is none — a NULL leaf (a flat chat) or one whose row is gone —
// and the replay then reads every row, as ActiveChatPath falls back.
func ChatPathEndTx(ctx context.Context, q Querier, conv, from int64) (int64, error) {
	if from != 0 {
		return from, nil
	}
	var leaf int64
	err := q.QueryRowContext(ctx, `SELECT m.id FROM chat_conversations c JOIN chat_messages m
		ON m.id = c.active_leaf_message_id AND m.conversation_id = c.id WHERE c.id = ?`, conv).Scan(&leaf)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("reading the leaf of chat %d: %w", conv, err)
	}
	return leaf, nil
}
