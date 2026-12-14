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
		if p.Valid {
			if p.Int64, err = chainUnlinkedTx(tx, conv, p.Int64, id); err != nil {
				return err
			}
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

// chainUnlinkedTx chains the rows of conv between leaf and id that have no
// parent and are newer than every linked row (an older binary appended them
// with no link) under leaf, in id order, and answers the newest of them, the
// row id then hangs under (leaf when there is none). A root a retention sweep
// re-rooted, or a branch's root (parent 0), is older than some linked row and
// stays a root.
func chainUnlinkedTx(tx *sql.Tx, conv, leaf, id int64) (int64, error) {
	strays, err := unlinkedRowsTx(tx, conv, leaf, id)
	if err != nil {
		return 0, fmt.Errorf("reading the unlinked rows of chat %d: %w", conv, err)
	}
	for _, s := range strays {
		if _, err := tx.Exec(`UPDATE chat_messages SET parent_id = ? WHERE id = ?`, leaf, s); err != nil {
			return 0, fmt.Errorf("linking message %d: %w", s, err)
		}
		leaf = s
	}
	return leaf, nil
}

// unlinkedRowsTx answers chainUnlinkedTx's rows, oldest first.
func unlinkedRowsTx(tx *sql.Tx, conv, leaf, id int64) ([]int64, error) {
	rows, err := tx.Query(`SELECT id FROM chat_messages WHERE conversation_id = ? AND parent_id IS NULL
		AND id > ? AND id < ?
		AND id > COALESCE((SELECT MAX(id) FROM chat_messages WHERE conversation_id = ? AND parent_id IS NOT NULL), 0)
		ORDER BY id`, conv, leaf, id, conv)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var strays []int64
	for rows.Next() {
		var s int64
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		strays = append(strays, s)
	}
	return strays, rows.Err()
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
// itself when it is not 0 (a Retry's rerun owner), else the chat's leaf. A
// leaf that names a row gone from the chat gives way to the chat's newest row,
// the row LinkChatRowTx would link the next one under. 0 when the leaf is
// NULL (a flat chat, a cleared one) or the chat has no rows, and the replay
// then reads every row, as ActiveChatPath falls back.
func ChatPathEndTx(ctx context.Context, q Querier, conv, from int64) (int64, error) {
	if from != 0 {
		return from, nil
	}
	var end sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT CASE
			WHEN c.active_leaf_message_id IS NULL THEN NULL
			WHEN EXISTS (SELECT 1 FROM chat_messages m WHERE m.id = c.active_leaf_message_id AND m.conversation_id = c.id)
				THEN c.active_leaf_message_id
			ELSE (SELECT MAX(m.id) FROM chat_messages m WHERE m.conversation_id = c.id)
		END FROM chat_conversations c WHERE c.id = ?`, conv).Scan(&end)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("reading the leaf of chat %d: %w", conv, err)
	}
	return end.Int64, nil
}

// ChatLeafUnderTx says whether conversation conv's current leaf (as
// ChatPathEndTx reads it) is anchor or a descendant of it: the check a turn's
// start makes against the row its compose walked from (#3014 D3b). A note
// written under the leaf meanwhile keeps it under; a branch the owner picked
// meanwhile, a cleared chat or a gone anchor does not. A chat with no leaf
// (flat rows of an older binary) has no branch to leave: the anchor need only
// still be in it, as a Retry's reply hangs under its owner.
func ChatLeafUnderTx(ctx context.Context, q Querier, conv, anchor int64) (bool, error) {
	leaf, err := ChatPathEndTx(ctx, q, conv, 0)
	if err != nil {
		return false, err
	}
	var under bool
	if leaf == 0 {
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM chat_messages WHERE id = ? AND conversation_id = ?)`,
			anchor, conv).Scan(&under); err != nil {
			return false, fmt.Errorf("reading the anchor of chat %d: %w", conv, err)
		}
		return under, nil
	}
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM chat_messages m WHERE m.id = ? AND `+OnChatPathSQL+`)`,
		anchor, leaf, conv).Scan(&under); err != nil {
		return false, fmt.Errorf("reading the branch of chat %d: %w", conv, err)
	}
	return under, nil
}
