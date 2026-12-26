package chatstore

import (
	"context"
	"testing"

	"watchtower/internal/db"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// goalTurn sends text as a goal chat turn and finishes its reply.
func goalTurn(t *testing.T, s *Store, conv int64, text, turn string) *EmbeddedTurn {
	t.Helper()
	et, err := s.BeginEmbeddedWithFiles(context.Background(), conv, &text, turn, "claude", nil)
	require.NoError(t, err)
	require.NoError(t, et.Finalize("complete", nil))
	return et
}

// regenerated regenerates reply in conv and finishes the new reply.
func regenerated(t *testing.T, d *db.DB, conv, reply int64, turn string) *EmbeddedTurn {
	t.Helper()
	ctx := context.Background()
	form := TurnForm{RegenerateOf: reply}
	from, anchor, err := FormStart(ctx, d, conv, form, nil, 0)
	require.NoError(t, err)
	re := New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(form, from), WithTreeAnchor(anchor))
	et, err := re.BeginEmbeddedWithFiles(ctx, conv, nil, turn, "claude", nil)
	require.NoError(t, err)
	require.NoError(t, et.Finalize("complete", nil))
	return et
}

// TestSelectEmbeddedBranch_MovesTheLeafToTheNewestUnder: a select moves a
// goal chat's leaf to the newest leaf under the picked message (#3014
// D5b), so the path reads that branch; the next turn hangs under it.
func TestSelectEmbeddedBranch_MovesTheLeafToTheNewestUnder(t *testing.T) {
	ctx := context.Background()
	d, s, _ := newStore(t)
	conv, _ := goalChatWithFile(t, d)
	one := goalTurn(t, s, conv, "first", "t1")
	re := regenerated(t, d, conv, one.MessageID, "t2")
	two := goalTurn(t, s, conv, "second", "t3")
	require.Equal(t, []int64{one.OwnerID, re.MessageID, two.OwnerID, two.MessageID}, pathIDs(t, d, conv))

	require.NoError(t, s.SelectEmbeddedBranch(ctx, conv, one.MessageID))
	assert.Equal(t, one.MessageID, leafIDOf(t, d, conv).Int64, "a leaf is its own newest leaf")
	assert.Equal(t, []int64{one.OwnerID, one.MessageID}, pathIDs(t, d, conv))

	require.NoError(t, s.SelectEmbeddedBranch(ctx, conv, re.MessageID))
	assert.Equal(t, two.MessageID, leafIDOf(t, d, conv).Int64, "the newest leaf under the regenerated reply")

	require.NoError(t, s.SelectEmbeddedBranch(ctx, conv, one.MessageID))
	next := goalTurn(t, s, conv, "third", "t4")
	assert.Equal(t, one.MessageID, parentIDOf(t, d, next.OwnerID).Int64, "the next turn hangs under the selected leaf")

	require.NoError(t, s.SelectEmbeddedBranch(ctx, conv, one.OwnerID))
	assert.Equal(t, next.MessageID, leafIDOf(t, d, conv).Int64, "the newest leaf of the whole subtree")

	// A repeat is a no-op: a select is a set.
	require.NoError(t, s.SelectEmbeddedBranch(ctx, conv, one.OwnerID))
	assert.Equal(t, next.MessageID, leafIDOf(t, d, conv).Int64)
}

// TestSelectEmbeddedBranch_ChainsAnOlderBinarysTail: rows an older binary
// wrote with no parent are chained first, so picking one of them reads the
// tree the path rule reads.
func TestSelectEmbeddedBranch_ChainsAnOlderBinarysTail(t *testing.T) {
	ctx := context.Background()
	d, s, _ := newStore(t)
	conv, _ := goalChatWithFile(t, d)
	var ids []int64
	for i, role := range []string{"user", "assistant", "user", "assistant"} {
		res, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at) VALUES (?, ?, 'x', ?)`, conv, role, i+1)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		ids = append(ids, id)
	}
	require.NoError(t, s.SelectEmbeddedBranch(ctx, conv, ids[1]))
	assert.Equal(t, ids[3], leafIDOf(t, d, conv).Int64, "the tail is one chain: its newest row is the leaf under any of it")
	assert.Equal(t, ids, pathIDs(t, d, conv))
	assert.Equal(t, ids[2], parentIDOf(t, d, ids[3]).Int64, "the tail is linked")
}

// TestSelectEmbeddedBranch_OtherChatsNotFound: only a goal chat's branch is
// selected here; a main chat (SelectBranch's), an Inbox Tune or console
// chat, and a message of another chat are ErrNotFound, a gone chat
// ErrConversationGone; nothing moves.
func TestSelectEmbeddedBranch_OtherChatsNotFound(t *testing.T) {
	ctx := context.Background()
	d, s, _ := newStore(t)
	goal, _ := goalChatWithFile(t, d)
	one := goalTurn(t, s, goal, "first", "t1")
	other, _ := goalChatWithFile(t, d)
	two := goalTurn(t, s, other, "elsewhere", "t2")

	assert.ErrorIs(t, s.SelectEmbeddedBranch(ctx, goal, two.OwnerID), ErrNotFound, "a message of another chat")
	assert.Equal(t, one.MessageID, leafIDOf(t, d, goal).Int64)
	assert.ErrorIs(t, s.SelectEmbeddedBranch(ctx, 9999, one.OwnerID), ErrConversationGone)

	main := newConversation(t, d)
	mainMsg := insertMsg(t, d, main, "user", "hi")
	assert.ErrorIs(t, s.SelectEmbeddedBranch(ctx, main, mainMsg), ErrNotFound, "a main chat")

	for _, ctxType := range []string{TuneContextType, db.OrchestratorContextType} {
		res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at) VALUES ('', ?, '1', 1, 1)`, ctxType)
		require.NoError(t, err)
		conv, err := res.LastInsertId()
		require.NoError(t, err)
		msg := insertMsg(t, d, conv, "user", "hi")
		assert.ErrorIs(t, s.SelectEmbeddedBranch(ctx, conv, msg), ErrNotFound, ctxType)
		assert.False(t, leafIDOf(t, d, conv).Valid, ctxType)
	}
}

// TestSelectEmbeddedBranch_MidTurnKeepsTheRunningReply: a select while a
// reply streams is never refused; the reply keeps writing its own row on the
// branch it started on and is there when the owner switches back. The leaf
// stays where the owner put it.
func TestSelectEmbeddedBranch_MidTurnKeepsTheRunningReply(t *testing.T) {
	ctx := context.Background()
	d, s, _ := newStore(t)
	conv, _ := goalChatWithFile(t, d)
	one := goalTurn(t, s, conv, "first", "t1")
	form := TurnForm{RegenerateOf: one.MessageID}
	from, anchor, err := FormStart(ctx, d, conv, form, nil, 0)
	require.NoError(t, err)
	running, err := New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(form, from), WithTreeAnchor(anchor)).
		BeginEmbeddedWithFiles(ctx, conv, nil, "t2", "claude", nil)
	require.NoError(t, err)
	require.NoError(t, running.Apply(deltaEv("t2", "new ")))

	require.NoError(t, s.SelectEmbeddedBranch(ctx, conv, one.MessageID), "never refused mid-turn")
	require.NoError(t, running.Apply(deltaEv("t2", "answer")))
	require.NoError(t, running.Finalize("complete", nil))

	assert.Equal(t, one.MessageID, leafIDOf(t, d, conv).Int64, "the finish does not move the leaf back")
	m, ok := message(t, d, running.MessageID)
	require.True(t, ok)
	assert.Equal(t, "new answer", m.Text)
	assert.Equal(t, "complete", m.Status)
	assert.Equal(t, one.OwnerID, parentIDOf(t, d, running.MessageID).Int64, "still on its own branch")

	require.NoError(t, s.SelectEmbeddedBranch(ctx, conv, running.MessageID))
	assert.Equal(t, []int64{one.OwnerID, running.MessageID}, pathIDs(t, d, conv), "there on switching back")
}

// insertMsg is a bare row of conv with no parent.
func insertMsg(t *testing.T, d *db.DB, conv int64, role, text string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at) VALUES (?, ?, ?, 1)`, conv, role, text)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}
