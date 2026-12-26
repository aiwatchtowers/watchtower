package chatstore

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// commentBranches is a question with two finished answers: A made "Plan A"
// v1 (and v2 "Plan A2"), B, its sibling, made v3 "Plan B".
type commentBranches struct {
	d       *db.DB
	s       *Store
	conv    int64
	answerA int64
	answerB int64
}

func newCommentBranches(t *testing.T) commentBranches {
	t.Helper()
	d, s, _ := newStore(t)
	conv := newConversation(t, d)
	st := send(t, s, conv, "q")
	require.NoError(t, s.Turn(st).Finalize(StatusComplete, nil))
	res, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, status, created_at, parent_id)
		VALUES (?, 'assistant', 'other', 'complete', 1, ?)`, conv, st.UserMessageID)
	require.NoError(t, err)
	b, err := res.LastInsertId()
	require.NoError(t, err)
	x := commentBranches{d: d, s: s, conv: conv, answerA: st.AssistantMessageID, answerB: b}
	for _, v := range []struct {
		message int64
		version int
		title   string
	}{{x.answerA, 1, "Plan A"}, {x.answerA, 2, "Plan A2"}, {x.answerB, 3, "Plan B"}} {
		_, err := d.Exec(`INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, title, content, created_at)
			VALUES (?, ?, 'plan', ?, 'document', ?, 'Step one.', 1)`, conv, v.message, v.version, v.title)
		require.NoError(t, err)
	}
	return x
}

func (x commentBranches) show(t *testing.T, leaf int64) {
	t.Helper()
	_, err := x.d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, leaf, x.conv)
	require.NoError(t, err)
}

func (x commentBranches) comment(t *testing.T, version int) int64 {
	t.Helper()
	res, err := x.d.Exec(`INSERT INTO chat_artifact_comments (conversation_id, artifact_key, artifact_version, body, anchor_quote, created_at)
		VALUES (?, 'plan', ?, 'shorter', 'Step one.', 2)`, x.conv, version)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func (x commentBranches) send(ids ...int64) (Started, error) {
	return x.s.Start(context.Background(), StartRequest{ConversationID: x.conv, Mode: ModeSend, TurnID: "turn-comments", ArtifactCommentIDs: ids})
}

// TestCommentMessage_CurrentVersionOnBranch: the message that sends the
// comments names the version the owner looks at, not a sibling answer's
// higher one.
func TestCommentMessage_CurrentVersionOnBranch(t *testing.T) {
	x := newCommentBranches(t)
	x.show(t, x.answerA)
	st, err := x.send(x.comment(t, 1))
	require.NoError(t, err)
	want := ComposeArtifactComments("Plan A2", "plan", 2, []CommentItem{{Quote: "Step one.", Body: "shorter"}})
	m, ok := message(t, x.d, st.UserMessageID)
	require.True(t, ok)
	assert.Equal(t, want, m.Text)
}

// TestArtifactComments_HiddenBranchNotSent: the branch changed between the
// panel's read and the send. A comment on the hidden answer's version, alone
// or beside a visible one, refuses the whole start: nothing is written and
// every comment stays open, to go out once its answer is shown again.
func TestArtifactComments_HiddenBranchNotSent(t *testing.T) {
	x := newCommentBranches(t)
	x.show(t, x.answerB)
	hidden, shown := x.comment(t, 1), x.comment(t, 3)
	count := func(query string) (n int) {
		require.NoError(t, x.d.QueryRow(query, x.conv).Scan(&n))
		return n
	}
	const messages = `SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`
	const open = `SELECT COUNT(*) FROM chat_artifact_comments WHERE conversation_id = ? AND status = 'open' AND sent_at IS NULL`
	before := count(messages)
	for name, ids := range map[string][]int64{"alone": {hidden}, "with a visible one": {shown, hidden}} {
		_, err := x.send(ids...)
		require.ErrorIs(t, err, ErrInvalid, name)
		assert.Equal(t, before, count(messages), name)
		assert.Equal(t, 2, count(open), name)
	}

	x.show(t, x.answerA)
	_, err := x.send(hidden)
	require.NoError(t, err, "sent once its answer is shown again")
}
