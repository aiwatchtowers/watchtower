package db

import (
	"context"
	"database/sql"
	"fmt"
	"math"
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
// id. It first chains the rows an older binary appended with no link
// (chatTreeTx's tail) under the chat's base, so the tree it writes is the
// effective path every reader already sees (ChatPathTx); a leaf that is NULL
// or names a row gone from the chat (a clear, the retention sweep) gives way
// to the newest linked row. A no-op for any chat ChatBranches does not name:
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
	tree, err := chatTreeTx(context.Background(), tx, conv, id)
	if err != nil {
		return fmt.Errorf("reading the tree of chat %d to link message %d: %w", conv, id, err)
	}
	last, err := chainUnlinkedTx(tx, conv, tree)
	if err != nil {
		return err
	}
	var p sql.NullInt64
	switch {
	case parent == nil:
		p = sql.NullInt64{Int64: last, Valid: last != 0}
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

// chatTree is where a Watchman chat's effective path ends (chatTreeTx).
type chatTree struct {
	// base is the chat's leaf when it names a row of the chat, else its
	// newest linked row (a clear, a retention sweep), 0 when it has none.
	base int64
	// tailAbove and tailEnd bound the unlinked tail: the rows with no parent
	// newer than base and than every linked row, which an older binary
	// appended with no link. Readers and LinkChatRowTx alike count them as
	// chained under base in id order. tailEnd 0: no tail.
	tailAbove, tailEnd int64
}

// chatTreeTx reads conv's tree from its rows older than below (0 = all). A
// re-rooted retention survivor or a branch's root has a linked row newer than
// it (its child, written in the same transaction), so it is never tail.
func chatTreeTx(ctx context.Context, q Querier, conv, below int64) (t chatTree, err error) {
	if below == 0 {
		below = math.MaxInt64
	}
	var leaf, linked int64
	if err := q.QueryRowContext(ctx, `SELECT
			COALESCE((SELECT m.id FROM chat_conversations c JOIN chat_messages m
				ON m.id = c.active_leaf_message_id AND m.conversation_id = c.id WHERE c.id = ? AND m.id < ?), 0),
			COALESCE((SELECT MAX(id) FROM chat_messages WHERE conversation_id = ? AND parent_id IS NOT NULL AND id < ?), 0)`,
		conv, below, conv, below).Scan(&leaf, &linked); err != nil {
		return t, fmt.Errorf("reading the leaf of chat %d: %w", conv, err)
	}
	t.base = leaf
	if t.base == 0 {
		t.base = linked
	}
	t.tailAbove = max(t.base, linked)
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM chat_messages
		WHERE conversation_id = ? AND parent_id IS NULL AND id > ? AND id < ?`, conv, t.tailAbove, below).Scan(&t.tailEnd); err != nil {
		return t, fmt.Errorf("reading the unlinked rows of chat %d: %w", conv, err)
	}
	return t, nil
}

// chainUnlinkedTx writes t's tail into the tree: each tail row's parent is
// the one before it, the first's is t.base (none when 0). It answers the row
// a new row then hangs under: the tail's newest, else t.base.
func chainUnlinkedTx(tx *sql.Tx, conv int64, t chatTree) (int64, error) {
	if t.tailEnd == 0 {
		return t.base, nil
	}
	strays, err := unlinkedRowsTx(tx, conv, t)
	if err != nil {
		return 0, fmt.Errorf("reading the unlinked rows of chat %d: %w", conv, err)
	}
	last := t.base
	for _, s := range strays {
		if last != 0 {
			if _, err := tx.Exec(`UPDATE chat_messages SET parent_id = ? WHERE id = ?`, last, s); err != nil {
				return 0, fmt.Errorf("linking message %d: %w", s, err)
			}
		}
		last = s
	}
	return last, nil
}

// unlinkedRowsTx answers t's tail rows, oldest first.
func unlinkedRowsTx(tx *sql.Tx, conv int64, t chatTree) ([]int64, error) {
	rows, err := tx.Query(`SELECT id FROM chat_messages WHERE conversation_id = ? AND parent_id IS NULL
		AND id > ? AND id <= ? ORDER BY id`, conv, t.tailAbove, t.tailEnd)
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

// ChatPath is a Watchman chat's effective path to a row: the rows a replay
// reads, the same rows LinkChatRowTx's next write leaves on that row's
// parent chain (#3014 D3b). End is the row it ends at; 0 when the chat has no
// rows.
type ChatPath struct {
	End                             int64
	conv, chain, tailAbove, tailEnd int64
}

// ChatPathTx is conv's effective path to from, or with from 0 to the chat's
// effective leaf: the newest row of the unlinked tail (chatTreeTx), else the
// base. A path that ends in the tail is the base's parent chain plus the tail
// up to its end.
func ChatPathTx(ctx context.Context, q Querier, conv, from int64) (ChatPath, error) {
	t, err := chatTreeTx(ctx, q, conv, 0)
	if err != nil {
		return ChatPath{}, err
	}
	p := ChatPath{End: from, conv: conv}
	if p.End == 0 {
		p.End = t.tailEnd
		if p.End == 0 {
			p.End = t.base
		}
	}
	p.chain = p.End
	if t.tailEnd != 0 && p.End > t.tailAbove && p.End <= t.tailEnd {
		p.chain, p.tailAbove, p.tailEnd = t.base, t.tailAbove, p.End
	}
	return p, nil
}

// OnPathSQL is a condition on chat_messages m: m is on p, with its arguments.
func (p ChatPath) OnPathSQL() (string, []any) {
	if p.tailEnd == 0 {
		return OnChatPathSQL, []any{p.chain, p.conv}
	}
	return `(` + OnChatPathSQL + ` OR (m.conversation_id = ? AND m.parent_id IS NULL AND m.id > ? AND m.id <= ?))`,
		[]any{p.chain, p.conv, p.conv, p.tailAbove, p.tailEnd}
}

// ChatLeafUnderTx says whether conversation conv's effective leaf
// (ChatPathTx) is anchor or a descendant of it: the check a turn's start makes
// against the row its compose walked from (#3014 D3b). A note written under
// the leaf meanwhile, or rows an older binary appended, keep it under; a
// branch the owner picked meanwhile, a cleared chat or a gone anchor does not.
func ChatLeafUnderTx(ctx context.Context, q Querier, conv, anchor int64) (bool, error) {
	p, err := ChatPathTx(ctx, q, conv, 0)
	if err != nil || p.End == 0 {
		return false, err
	}
	on, args := p.OnPathSQL()
	var under bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM chat_messages m WHERE m.id = ? AND `+on+`)`,
		append([]any{anchor}, args...)...).Scan(&under); err != nil {
		return false, fmt.Errorf("reading the branch of chat %d: %w", conv, err)
	}
	return under, nil
}
