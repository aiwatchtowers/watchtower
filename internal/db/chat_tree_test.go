package db

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// insertLinkedMessage inserts a flat row into conv and links it through
// LinkChatRowTx in the same transaction, as every Watchman writer does.
func insertLinkedMessage(t *testing.T, d *DB, conv int64, parent *int64, role, text string) int64 {
	t.Helper()
	tx, err := d.Begin()
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, ?, ?, 1, '')`,
		conv, role, text)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	require.NoError(t, LinkChatRowTx(tx, conv, id, parent))
	require.NoError(t, tx.Commit())
	return id
}

func parentOf(t *testing.T, d *DB, id int64) sql.NullInt64 {
	t.Helper()
	var p sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT parent_id FROM chat_messages WHERE id = ?`, id).Scan(&p))
	return p
}

func leafOf(t *testing.T, d *DB, conv int64) sql.NullInt64 {
	t.Helper()
	var l sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT active_leaf_message_id FROM chat_conversations WHERE id = ?`, conv).Scan(&l))
	return l
}

func pathIDs(t *testing.T, path []ChatMessage) []int64 {
	t.Helper()
	ids := []int64{}
	for _, m := range path {
		ids = append(ids, m.ID)
	}
	return ids
}

// TestLinkChatRowTx_LinksUnderTheLeafAndMovesIt: in both Watchman chats a
// nil parent hangs the row under the current leaf, an explicit one makes a
// sibling (0: a root sibling), and every link moves the leaf to the row. A
// leaf whose row is gone gives way to the chat's newest earlier row.
func TestLinkChatRowTx_LinksUnderTheLeafAndMovesIt(t *testing.T) {
	d := openTestDB(t)
	for _, contextType := range []string{WatchmanGoalContextType, OrchestratorContextType} {
		t.Run(contextType, func(t *testing.T) {
			conv := insertChatConversation(t, d, contextType, "7")
			first := insertLinkedMessage(t, d, conv, nil, "user", "one")
			assert.False(t, parentOf(t, d, first).Valid, "the first row is a root")
			assert.Equal(t, first, leafOf(t, d, conv).Int64)

			reply := insertLinkedMessage(t, d, conv, nil, "assistant", "two")
			assert.Equal(t, first, parentOf(t, d, reply).Int64)
			assert.Equal(t, reply, leafOf(t, d, conv).Int64)

			sibling := insertLinkedMessage(t, d, conv, &first, "assistant", "two again")
			assert.Equal(t, first, parentOf(t, d, sibling).Int64, "an explicit parent: a sibling of the first reply")
			assert.Equal(t, sibling, leafOf(t, d, conv).Int64)

			root := int64(0)
			rootSibling := insertLinkedMessage(t, d, conv, &root, "user", "one, edited")
			assert.False(t, parentOf(t, d, rootSibling).Valid, "parent 0: a root sibling")
			assert.Equal(t, rootSibling, leafOf(t, d, conv).Int64)

			_, err := d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = 99999 WHERE id = ?`, conv)
			require.NoError(t, err)
			next := insertLinkedMessage(t, d, conv, nil, "assistant", "after a lost leaf")
			assert.Equal(t, rootSibling, parentOf(t, d, next).Int64, "a gone leaf: the newest earlier row")
			assert.Equal(t, next, leafOf(t, d, conv).Int64)

			other := insertChatConversation(t, d, contextType, "8")
			foreign := insertLinkedMessage(t, d, other, nil, "user", "elsewhere")
			tx, err := d.Begin()
			require.NoError(t, err)
			defer func() { _ = tx.Rollback() }()
			res, err := tx.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'user', 'x', 1, '')`, conv)
			require.NoError(t, err)
			id, err := res.LastInsertId()
			require.NoError(t, err)
			require.Error(t, LinkChatRowTx(tx, conv, id, &foreign), "a parent of another chat is refused")
		})
	}
}

// TestLinkChatRowTx_NoOpOnOtherChats: a main chat (it links its own rows)
// and every other embedded chat stay as they are: no parent, no leaf.
func TestLinkChatRowTx_NoOpOnOtherChats(t *testing.T) {
	d := openTestDB(t)
	for _, contextType := range []string{"", "meeting", "inbox_tune", "track"} {
		conv := insertChatConversation(t, d, contextType, "1")
		if contextType == "" {
			_, err := d.Exec(`UPDATE chat_conversations SET context_type = NULL, context_id = NULL WHERE id = ?`, conv)
			require.NoError(t, err)
		}
		a := insertLinkedMessage(t, d, conv, nil, "user", "one")
		b := insertLinkedMessage(t, d, conv, nil, "assistant", "two")
		assert.False(t, parentOf(t, d, a).Valid, contextType)
		assert.False(t, parentOf(t, d, b).Valid, contextType)
		assert.False(t, leafOf(t, d, conv).Valid, contextType)
	}
	assert.False(t, ChatBranches(""))
	assert.False(t, ChatBranches("meeting"))
	assert.True(t, ChatBranches(WatchmanGoalContextType))
	assert.True(t, ChatBranches(OrchestratorContextType))
}

// TestChatPathFrom_RootToTheRow: the walk starts at the given row, not at
// the leaf, and runs root first; ActiveChatPath is the same walk from the
// leaf. A row of another chat gives nothing.
func TestChatPathFrom_RootToTheRow(t *testing.T) {
	d := openTestDB(t)
	conv := insertChatConversation(t, d, WatchmanGoalContextType, "7")
	owner := insertLinkedMessage(t, d, conv, nil, "user", "q")
	replyA := insertLinkedMessage(t, d, conv, nil, "assistant", "a")
	followA := insertLinkedMessage(t, d, conv, nil, "user", "more")
	replyB := insertLinkedMessage(t, d, conv, &owner, "assistant", "b")

	path, err := d.ChatPathFrom(conv, followA)
	require.NoError(t, err)
	assert.Equal(t, []int64{owner, replyA, followA}, pathIDs(t, path), "the branch the leaf left")

	path, err = d.ChatPathFrom(conv, replyB)
	require.NoError(t, err)
	assert.Equal(t, []int64{owner, replyB}, pathIDs(t, path))

	active, err := d.ActiveChatPath(conv)
	require.NoError(t, err)
	assert.Equal(t, pathIDs(t, path), pathIDs(t, active), "ActiveChatPath walks from the leaf")

	other := insertChatConversation(t, d, WatchmanGoalContextType, "8")
	path, err = d.ChatPathFrom(other, replyB)
	require.NoError(t, err)
	assert.Empty(t, path)
}
