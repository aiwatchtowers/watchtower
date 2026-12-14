package db

import (
	"context"
	"database/sql"
	"strconv"
	"testing"
	"time"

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

// longChain writes n rows into conv, each the child of the one before, in
// one transaction: a chat longer than SQLite's trigger depth (1000), which
// a cascade through parent_id would walk one level per row.
func longChain(t *testing.T, d *DB, conv int64, n int) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id)
		WITH RECURSIVE k(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM k WHERE i < ?)
		SELECT ?, 'user', 'x', 1, '' FROM k`, n, conv)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE chat_messages SET parent_id = (SELECT MAX(p.id) FROM chat_messages p
		WHERE p.conversation_id = chat_messages.conversation_id AND p.id < chat_messages.id) WHERE conversation_id = ?`, conv)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = (SELECT MAX(id) FROM chat_messages WHERE conversation_id = ?) WHERE id = ?`, conv, conv)
	require.NoError(t, err)
}

// TestChatDelete_ChainLongerThanTheTriggerDepth: deleting a Watchman chat
// whose rows chain deeper than SQLite's trigger depth goes through, for a
// goal chat (DeleteTarget) and a raw conversation delete: the chat's rows
// are detached before the cascade (migration 00236's trigger).
func TestChatDelete_ChainLongerThanTheTriggerDepth(t *testing.T) {
	d := openTestDB(t)
	conv := insertChatConversation(t, d, OrchestratorContextType, "7")
	longChain(t, d, conv, 1100)
	_, err := d.Exec(`DELETE FROM chat_conversations WHERE id = ?`, conv)
	require.NoError(t, err)
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, conv).Scan(&n))
	assert.Zero(t, n)

	target, err := d.CreateTarget(Target{Text: "goal", Level: "day", PeriodStart: "2026-12-10", PeriodEnd: "2026-12-10",
		Status: "todo", Priority: "medium", Ownership: "mine", SourceType: "manual"})
	require.NoError(t, err)
	goal := insertChatConversation(t, d, WatchmanGoalContextType, strconv.FormatInt(target, 10))
	longChain(t, d, goal, 1100)
	require.NoError(t, d.DeleteTarget(int(target)))
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, goal).Scan(&n))
	assert.Zero(t, n, "the goal chat went with its target")
}

// TestLinkChatRowTx_ChainsRowsAnOlderBinaryLeftUnlinked: rows newer than
// the leaf with no parent (an older binary wrote them) are chained under
// the leaf first, in id order, and the new row hangs under the newest.
func TestLinkChatRowTx_ChainsRowsAnOlderBinaryLeftUnlinked(t *testing.T) {
	d := openTestDB(t)
	conv := insertChatConversation(t, d, WatchmanGoalContextType, "7")
	leaf := insertLinkedMessage(t, d, conv, nil, "user", "q")
	var strays []int64
	for _, text := range []string{"old binary a", "old binary b"} {
		res, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'assistant', ?, 1, '')`, conv, text)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		strays = append(strays, id)
	}
	before, err := d.ActiveChatPath(conv)
	require.NoError(t, err)
	assert.Equal(t, []int64{leaf, strays[0], strays[1]}, pathIDs(t, before), "readers see the tail as the link will write it")
	retried, err := ChatPathTx(context.Background(), d, conv, strays[0])
	require.NoError(t, err)
	under, err := ChatLeafUnderTx(context.Background(), d, conv, retried.Anchor())
	require.NoError(t, err)
	assert.True(t, under, "a Retry of a tail row is on the effective branch")
	next := insertLinkedMessage(t, d, conv, nil, "user", "new")
	assert.Equal(t, leaf, parentOf(t, d, strays[0]).Int64)
	assert.Equal(t, strays[0], parentOf(t, d, strays[1]).Int64)
	assert.Equal(t, strays[1], parentOf(t, d, next).Int64)
	assert.Equal(t, next, leafOf(t, d, conv).Int64)
	path, err := d.ActiveChatPath(conv)
	require.NoError(t, err)
	assert.Equal(t, []int64{leaf, strays[0], strays[1], next}, pathIDs(t, path))
}

// unlinkedMessage inserts a row the way an older binary does: no parent, the
// leaf untouched.
func unlinkedMessage(t *testing.T, d *DB, conv int64, role, text string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, ?, ?, 1, '')`, conv, role, text)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

// TestChatPathTx_DanglingLeaf: a leaf whose row is gone falls back to the
// newest linked row, and rows an older binary appended with no link are
// replayed whole after it (question and answer, not the answer alone); the
// next link writes that same path. A NULL leaf with no rows ends at 0.
func TestChatPathTx_DanglingLeaf(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	conv := insertChatConversation(t, d, WatchmanGoalContextType, "7")
	insertLinkedMessage(t, d, conv, nil, "user", "q")
	a := insertLinkedMessage(t, d, conv, nil, "assistant", "a")
	_, err := d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = 99999 WHERE id = ?`, conv)
	require.NoError(t, err)
	p, err := ChatPathTx(ctx, d, conv, 0)
	require.NoError(t, err)
	assert.Equal(t, a, p.End)

	_, err = d.Exec(`DELETE FROM chat_messages WHERE conversation_id = ?`, conv)
	require.NoError(t, err)
	q := unlinkedMessage(t, d, conv, "user", "q2")
	a = unlinkedMessage(t, d, conv, "assistant", "a2")
	p, err = ChatPathTx(ctx, d, conv, 0)
	require.NoError(t, err)
	assert.Equal(t, a, p.End)
	path, err := d.ActiveChatPath(conv)
	require.NoError(t, err)
	assert.Equal(t, []int64{q, a}, pathIDs(t, path))
	next := insertLinkedMessage(t, d, conv, nil, "user", "next")
	path, err = d.ActiveChatPath(conv)
	require.NoError(t, err)
	assert.Equal(t, []int64{q, a, next}, pathIDs(t, path), "the link writes the path the readers saw")

	_, err = d.Exec(`DELETE FROM chat_messages WHERE conversation_id = ?`, conv)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = NULL WHERE id = ?`, conv)
	require.NoError(t, err)
	p, err = ChatPathTx(ctx, d, conv, 0)
	require.NoError(t, err)
	assert.Zero(t, p.End)
}

// TestChatLeafUnderTx: the leaf is under the anchor when it is the anchor
// or a descendant of it; another branch, a gone anchor or a chat with no
// rows is not.
func TestChatLeafUnderTx(t *testing.T) {
	d := openTestDB(t)
	conv := insertChatConversation(t, d, WatchmanGoalContextType, "7")
	owner := insertLinkedMessage(t, d, conv, nil, "user", "q")
	reply := insertLinkedMessage(t, d, conv, nil, "assistant", "a")
	under := func() bool {
		t.Helper()
		ok, err := ChatLeafUnderTx(context.Background(), d, conv, ChatAnchor{Row: owner})
		require.NoError(t, err)
		return ok
	}
	assert.True(t, under(), "the leaf is the anchor's reply")
	insertLinkedMessage(t, d, conv, nil, "system", "note")
	assert.True(t, under(), "a note under the reply keeps it under")
	root := int64(0)
	insertLinkedMessage(t, d, conv, &root, "user", "elsewhere")
	assert.False(t, under(), "another branch")
	_, err := d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, reply, conv)
	require.NoError(t, err)
	assert.True(t, under())
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = NULL WHERE id = ?`, conv)
	require.NoError(t, err)
	assert.True(t, under(), "a chat with no leaf: the anchor is still in it, and the turn's rows hang under it or start a root")
	_, err = d.Exec(`DELETE FROM chat_messages WHERE conversation_id = ?`, conv)
	require.NoError(t, err)
	assert.False(t, under(), "a cleared chat")
}

// TestOrchestratorRetention_ChainLongerThanTheTriggerDepth: the console
// retention sweep deletes an old chain deeper than SQLite's trigger depth
// (00235 chains old rows to each other): it detaches the old rows first, and
// the rows that stay are re-rooted as before.
func TestOrchestratorRetention_ChainLongerThanTheTriggerDepth(t *testing.T) {
	d := openTestDB(t)
	conv := insertChatConversation(t, d, OrchestratorContextType, "7")
	longChain(t, d, conv, 1100)
	now := time.Now()
	var kept []int64
	for _, text := range []string{"q", "a"} {
		res, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, parent_id)
			VALUES (?, 'user', ?, ?, 'k', (SELECT MAX(id) FROM chat_messages WHERE conversation_id = ?))`,
			conv, text, float64(now.UnixNano())/1e9, conv)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		kept = append(kept, id)
	}
	n, err := d.DeleteOrchestratorHistoryBefore(context.Background(), now.Add(-time.Hour))
	require.NoError(t, err)
	assert.EqualValues(t, 1100, n)
	rows, err := d.Query(`SELECT id, parent_id FROM chat_messages WHERE conversation_id = ? ORDER BY id`, conv)
	require.NoError(t, err)
	defer rows.Close()
	var got [][2]any
	for rows.Next() {
		var id int64
		var parent sql.NullInt64
		require.NoError(t, rows.Scan(&id, &parent))
		got = append(got, [2]any{id, parent})
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, [][2]any{{kept[0], sql.NullInt64{}}, {kept[1], sql.NullInt64{Int64: kept[0], Valid: true}}}, got)
	path, err := d.ActiveChatPath(conv)
	require.NoError(t, err)
	require.Len(t, path, 2)
	assert.Equal(t, []int64{kept[0], kept[1]}, []int64{path[0].ID, path[1].ID}, "the survivors read as one path")
}

// TestChatLeafUnderTx_TailBase: an anchor in an older binary's unlinked tail
// holds while the tail hangs under the base the compose walked — as it was,
// or chained there by a link — and not once the owner picks another branch,
// though the tail itself still contains the anchor.
func TestChatLeafUnderTx_TailBase(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	conv := insertChatConversation(t, d, WatchmanGoalContextType, "7")
	q := insertLinkedMessage(t, d, conv, nil, "user", "q")
	a := insertLinkedMessage(t, d, conv, nil, "assistant", "a")
	other := insertLinkedMessage(t, d, conv, &q, "assistant", "other answer")
	setLeaf := func(id int64) {
		t.Helper()
		_, err := d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, id, conv)
		require.NoError(t, err)
	}
	setLeaf(a)
	first := unlinkedMessage(t, d, conv, "user", "tail question")
	last := unlinkedMessage(t, d, conv, "assistant", "tail answer")
	p, err := ChatPathTx(ctx, d, conv, 0)
	require.NoError(t, err)
	anchor := p.Anchor()
	require.Equal(t, ChatAnchor{Row: last, Base: a, First: first}, anchor)
	under := func() bool {
		t.Helper()
		ok, err := ChatLeafUnderTx(ctx, d, conv, anchor)
		require.NoError(t, err)
		return ok
	}
	assert.True(t, under(), "the chat reads as the compose read it")

	setLeaf(other)
	assert.False(t, under(), "another branch picked: the tail now follows it")
	setLeaf(a)
	assert.True(t, under())

	// A link (a note) chains the tail under the base and hangs below it.
	insertLinkedMessage(t, d, conv, nil, "system", "note")
	assert.True(t, under(), "the tail chained under the same base")
	setLeaf(other)
	assert.False(t, under(), "chained, then another branch picked")
}

// TestOrchestratorRetention_SiblingRootsAreNotATail: the sweep deletes a
// question and keeps its two newer replies, now roots. With A picked, B is a
// root on purpose, not an older binary's unlinked tail: the path is [A] and
// the next send links under A. A row an older binary appends after the sweep
// is still a tail and still chained.
func TestOrchestratorRetention_SiblingRootsAreNotATail(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	conv := insertChatConversation(t, d, OrchestratorContextType, "7")
	question := insertLinkedMessage(t, d, conv, nil, "user", "q")
	_, err := d.Exec(`UPDATE chat_messages SET created_at = 1 WHERE id = ?`, question)
	require.NoError(t, err)
	now := float64(time.Now().UnixNano()) / 1e9
	var replies []int64
	for _, text := range []string{"reply A", "reply B"} {
		id := insertLinkedMessage(t, d, conv, &question, "assistant", text)
		_, err := d.Exec(`UPDATE chat_messages SET created_at = ? WHERE id = ?`, now, id)
		require.NoError(t, err)
		replies = append(replies, id)
	}
	n, err := d.DeleteOrchestratorHistoryBefore(ctx, time.Now().Add(-time.Hour))
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, replies[0], conv)
	require.NoError(t, err)
	pathIDs := func() []int64 {
		t.Helper()
		msgs, err := d.ActiveChatPath(conv)
		require.NoError(t, err)
		var ids []int64
		for _, m := range msgs {
			ids = append(ids, m.ID)
		}
		return ids
	}
	assert.Equal(t, []int64{replies[0]}, pathIDs(), "B is another root, not a tail after A")
	next := insertLinkedMessage(t, d, conv, nil, "user", "next")
	assert.Equal(t, []int64{replies[0], next}, pathIDs(), "the next send links under A only")
	var bParent sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT parent_id FROM chat_messages WHERE id = ?`, replies[1]).Scan(&bParent))
	assert.False(t, bParent.Valid, "B stays a root")

	legacy := unlinkedMessage(t, d, conv, "user", "older binary's append")
	assert.Equal(t, []int64{replies[0], next, legacy}, pathIDs(), "a real append after the sweep is still a tail")
	after := insertLinkedMessage(t, d, conv, nil, "assistant", "answer")
	var legacyParent, afterParent int64
	require.NoError(t, d.QueryRow(`SELECT parent_id FROM chat_messages WHERE id = ?`, legacy).Scan(&legacyParent))
	require.NoError(t, d.QueryRow(`SELECT parent_id FROM chat_messages WHERE id = ?`, after).Scan(&afterParent))
	assert.Equal(t, next, legacyParent, "the append is chained under the path")
	assert.Equal(t, legacy, afterParent)
}

// TestOrchestratorRetention_ChainsAnOlderBinarysTailFirst: a tail an older
// binary left unlinked is chained before the sweep freezes its roots, so it
// stays on the path instead of turning into stray roots.
func TestOrchestratorRetention_ChainsAnOlderBinarysTailFirst(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	conv := insertChatConversation(t, d, OrchestratorContextType, "7")
	insertLinkedMessage(t, d, conv, nil, "user", "old")
	kept := insertLinkedMessage(t, d, conv, nil, "assistant", "kept")
	tail := unlinkedMessage(t, d, conv, "user", "tail")
	now := float64(time.Now().UnixNano()) / 1e9
	_, err := d.Exec(`UPDATE chat_messages SET created_at = ? WHERE id IN (?, ?)`, now, kept, tail)
	require.NoError(t, err)
	n, err := d.DeleteOrchestratorHistoryBefore(ctx, time.Now().Add(-time.Hour))
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	msgs, err := d.ActiveChatPath(conv)
	require.NoError(t, err)
	var ids []int64
	for _, m := range msgs {
		ids = append(ids, m.ID)
	}
	assert.Equal(t, []int64{kept, tail}, ids)
}

// TestChatLeafUnderTx_UnlinkedChatChainedByANote: in a chat an older binary
// left wholly unlinked, the compose's anchor has no base. A note linked
// meanwhile chains the rows as one path from the first, a root as before,
// and the turn still starts; a branch picked meanwhile refuses it.
func TestChatLeafUnderTx_UnlinkedChatChainedByANote(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	conv := insertChatConversation(t, d, WatchmanGoalContextType, "7")
	first := unlinkedMessage(t, d, conv, "user", "q")
	last := unlinkedMessage(t, d, conv, "assistant", "a")
	p, err := ChatPathTx(ctx, d, conv, 0)
	require.NoError(t, err)
	anchor := p.Anchor()
	require.Equal(t, ChatAnchor{Row: last, First: first}, anchor)
	under := func() bool {
		t.Helper()
		ok, err := ChatLeafUnderTx(ctx, d, conv, anchor)
		require.NoError(t, err)
		return ok
	}
	assert.True(t, under(), "the chat reads as the compose read it")

	note := insertLinkedMessage(t, d, conv, nil, "system", "note")
	require.False(t, parentOf(t, d, first).Valid, "the first row stays the root")
	assert.True(t, under(), "a note extended the same path")

	other := insertLinkedMessage(t, d, conv, &first, "assistant", "other answer")
	assert.False(t, under(), "another branch under the first row")
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, note, conv)
	require.NoError(t, err)
	assert.True(t, under())
	root := int64(0)
	insertLinkedMessage(t, d, conv, &root, "user", "elsewhere")
	assert.False(t, under(), "another root")
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, other, conv)
	require.NoError(t, err)
	assert.False(t, under())
}

// replayIDs is the rows a compose replays of conv's effective path (the
// path ChatPathTx gives and OnPathSQL selects, as watchmangoal.chatHistory
// and orchestrator.history read it).
func replayIDs(t *testing.T, d *DB, conv int64) []int64 {
	t.Helper()
	p, err := ChatPathTx(context.Background(), d, conv, 0)
	require.NoError(t, err)
	if p.End == 0 {
		return []int64{}
	}
	on, args := p.OnPathSQL()
	rows, err := d.Query(`SELECT m.id FROM chat_messages m WHERE m.conversation_id = ? AND `+on+` ORDER BY m.id`,
		append([]any{conv}, args...)...)
	require.NoError(t, err)
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		require.NoError(t, rows.Scan(&id))
		ids = append(ids, id)
	}
	require.NoError(t, rows.Err())
	return ids
}

// TestOrchestratorRetention_DeletedLeafMovesToTheNewestSurvivor: the sweep
// deletes a question and the reply the owner had picked, and keeps two newer
// sibling replies, now roots. The leaf moves to the newest of them, so the
// path is not empty, the replay reads the same rows and the next send links
// under it. A picked reply the sweep keeps stays the leaf.
func TestOrchestratorRetention_DeletedLeafMovesToTheNewestSurvivor(t *testing.T) {
	seed := func(t *testing.T, d *DB) (conv, picked int64, kept []int64) {
		t.Helper()
		conv = insertChatConversation(t, d, OrchestratorContextType, "7")
		question := insertLinkedMessage(t, d, conv, nil, "user", "q")
		picked = insertLinkedMessage(t, d, conv, &question, "assistant", "picked reply")
		now := float64(time.Now().UnixNano()) / 1e9
		for _, text := range []string{"reply B", "reply C"} {
			id := insertLinkedMessage(t, d, conv, &question, "assistant", text)
			_, err := d.Exec(`UPDATE chat_messages SET created_at = ? WHERE id = ?`, now, id)
			require.NoError(t, err)
			kept = append(kept, id)
		}
		return conv, picked, kept
	}
	activeIDs := func(t *testing.T, d *DB, conv int64) []int64 {
		t.Helper()
		path, err := d.ActiveChatPath(conv)
		require.NoError(t, err)
		return pathIDs(t, path)
	}
	setLeaf := func(t *testing.T, d *DB, conv, id int64) {
		t.Helper()
		_, err := d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, id, conv)
		require.NoError(t, err)
	}

	t.Run("the picked leaf is deleted", func(t *testing.T) {
		d := openTestDB(t)
		conv, picked, kept := seed(t, d)
		setLeaf(t, d, conv, picked)
		n, err := d.DeleteOrchestratorHistoryBefore(context.Background(), time.Now().Add(-time.Hour))
		require.NoError(t, err)
		require.EqualValues(t, 2, n)
		assert.Equal(t, sql.NullInt64{Int64: kept[1], Valid: true}, leafOf(t, d, conv))
		assert.Equal(t, []int64{kept[1]}, activeIDs(t, d, conv), "the path goes on from the newest survivor")
		assert.Equal(t, activeIDs(t, d, conv), replayIDs(t, d, conv), "the replay reads the path")
		next := insertLinkedMessage(t, d, conv, nil, "user", "next")
		assert.Equal(t, sql.NullInt64{Int64: kept[1], Valid: true}, parentOf(t, d, next), "the next send links under it")
		assert.Equal(t, []int64{kept[1], next}, activeIDs(t, d, conv))
	})
	t.Run("the picked leaf stays", func(t *testing.T) {
		d := openTestDB(t)
		conv, _, kept := seed(t, d)
		setLeaf(t, d, conv, kept[0])
		_, err := d.DeleteOrchestratorHistoryBefore(context.Background(), time.Now().Add(-time.Hour))
		require.NoError(t, err)
		assert.Equal(t, sql.NullInt64{Int64: kept[0], Valid: true}, leafOf(t, d, conv), "a valid leaf is left alone")
		assert.Equal(t, []int64{kept[0]}, activeIDs(t, d, conv))
		assert.Equal(t, activeIDs(t, d, conv), replayIDs(t, d, conv))
	})
}

// TestChatLeafUnderTx_RootPickedBeforeAnUnlinkedTail: a console whose leaf is
// gone, with a root the sweep kept (at its tail_floor) and an older binary's
// unlinked tail above it. The compose read the tail alone (no base). Picking
// the kept root meanwhile puts it before the tail: the tail rows are still on
// the path, but the prompt never read the root, so the start refuses.
func TestChatLeafUnderTx_RootPickedBeforeAnUnlinkedTail(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	conv := insertChatConversation(t, d, OrchestratorContextType, "7")
	kept := unlinkedMessage(t, d, conv, "assistant", "kept root")
	_, err := d.Exec(`UPDATE chat_conversations SET tail_floor = ?, active_leaf_message_id = 99999 WHERE id = ?`, kept, conv)
	require.NoError(t, err)
	first := unlinkedMessage(t, d, conv, "user", "tail question")
	last := unlinkedMessage(t, d, conv, "assistant", "tail answer")
	p, err := ChatPathTx(ctx, d, conv, 0)
	require.NoError(t, err)
	anchor := p.Anchor()
	require.Equal(t, ChatAnchor{Row: last, First: first}, anchor)
	under := func() bool {
		t.Helper()
		ok, err := ChatLeafUnderTx(ctx, d, conv, anchor)
		require.NoError(t, err)
		return ok
	}
	assert.True(t, under(), "the chat reads as the compose read it")
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, kept, conv)
	require.NoError(t, err)
	assert.False(t, under(), "the kept root picked before the tail: branch_moved")
}
