package chatstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"watchtower/internal/db"
	"watchtower/internal/tower/api"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func parentIDOf(t *testing.T, d *db.DB, id int64) sql.NullInt64 {
	t.Helper()
	var p sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT parent_id FROM chat_messages WHERE id = ?`, id).Scan(&p))
	return p
}

func leafIDOf(t *testing.T, d *db.DB, conv int64) sql.NullInt64 {
	t.Helper()
	var l sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT active_leaf_message_id FROM chat_conversations WHERE id = ?`, conv).Scan(&l))
	return l
}

// TestEmbeddedTurn_LinksTheTurnIntoTheTree: in both Watchman chats a send's
// owner row hangs under the leaf and its reply under the owner, the leaf
// following each; a Retry's reply is a sibling of the reply it reruns, under
// that reply's owner (#3014 D1b). A meeting chat stays flat.
func TestEmbeddedTurn_LinksTheTurnIntoTheTree(t *testing.T) {
	ctx := context.Background()
	for name, begin := range map[string]func(s *Store, conv int64, text *string, turn string, retryOf int64) (*EmbeddedTurn, error){
		db.WatchmanGoalContextType: func(s *Store, conv int64, text *string, turn string, _ int64) (*EmbeddedTurn, error) {
			return s.BeginEmbedded(ctx, conv, text, turn, "claude")
		},
		db.OrchestratorContextType: func(s *Store, conv int64, text *string, turn string, retryOf int64) (*EmbeddedTurn, error) {
			return s.BeginOrchestratorTurnWithFiles(ctx, conv, text, turn, "claude", consoleAccess, retryOf, nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			d, s, _ := newStore(t)
			var conv int64
			if name == db.OrchestratorContextType {
				conv = newConsole(t, d)
			} else {
				conv, _ = goalChatWithFile(t, d)
			}
			first, second := "first", "second"
			one, err := begin(s, conv, &first, "t1", 0)
			require.NoError(t, err)
			assert.False(t, parentIDOf(t, d, one.OwnerID).Valid, "the first owner row is a root")
			assert.Equal(t, one.OwnerID, parentIDOf(t, d, one.MessageID).Int64)
			assert.Equal(t, one.MessageID, leafIDOf(t, d, conv).Int64)
			require.NoError(t, one.Finalize("complete", nil))

			two, err := begin(s, conv, &second, "t2", 0)
			require.NoError(t, err)
			assert.Equal(t, one.MessageID, parentIDOf(t, d, two.OwnerID).Int64, "a send hangs under the leaf")
			assert.Equal(t, two.OwnerID, parentIDOf(t, d, two.MessageID).Int64)
			require.NoError(t, two.Finalize("error", nil))

			retry, err := begin(s, conv, nil, "t3", two.MessageID)
			require.NoError(t, err)
			assert.Equal(t, two.OwnerID, parentIDOf(t, d, retry.MessageID).Int64, "a Retry's reply is a sibling under the same owner")
			assert.Equal(t, retry.MessageID, leafIDOf(t, d, conv).Int64)

			path, err := d.ActiveChatPath(conv)
			require.NoError(t, err)
			ids := []int64{}
			for _, m := range path {
				ids = append(ids, m.ID)
			}
			assert.Equal(t, []int64{one.OwnerID, one.MessageID, two.OwnerID, retry.MessageID}, ids)
		})
	}

	t.Run("meeting", func(t *testing.T) {
		d, s, _ := newStore(t)
		res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at) VALUES ('', 'meeting', '1', 1, 1)`)
		require.NoError(t, err)
		conv, err := res.LastInsertId()
		require.NoError(t, err)
		text := "hi"
		et, err := s.BeginEmbedded(ctx, conv, &text, "t1", "")
		require.NoError(t, err)
		assert.False(t, parentIDOf(t, d, et.OwnerID).Valid)
		assert.False(t, parentIDOf(t, d, et.MessageID).Valid)
		assert.False(t, leafIDOf(t, d, conv).Valid)
	})
}

// TestChatMessageAppend_LinksUnderTheLeaf: chat.message_append's note joins
// a Watchman chat's tree under the leaf and becomes the leaf; in any other
// embedded chat it stays flat.
func TestChatMessageAppend_LinksUnderTheLeaf(t *testing.T) {
	tw, d, _ := chatTower(t)
	for _, contextType := range []string{db.WatchmanGoalContextType, db.OrchestratorContextType, "meeting"} {
		res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at) VALUES ('', ?, '1', 1, 1)`, contextType)
		require.NoError(t, err)
		conv, err := res.LastInsertId()
		require.NoError(t, err)
		var ids []int64
		for i := range 2 {
			params, err := json.Marshal(map[string]any{"conversation_id": conv, "role": "system", "text": "note"})
			require.NoError(t, err)
			resp := callChat(t, tw, "chat.message.append", contextType+string(rune('a'+i)), params, "socket")
			require.Equal(t, api.StatusOK, resp.Status, "refusal %+v", resp.Refusal)
			var out api.ChatMessageAppendResponse
			require.NoError(t, json.Unmarshal(resp.Result, &out))
			ids = append(ids, out.MessageID)
		}
		if contextType == "meeting" {
			assert.False(t, parentIDOf(t, d, ids[1]).Valid)
			assert.False(t, leafIDOf(t, d, conv).Valid)
			continue
		}
		assert.False(t, parentIDOf(t, d, ids[0]).Valid, contextType)
		assert.Equal(t, ids[0], parentIDOf(t, d, ids[1]).Int64, contextType)
		assert.Equal(t, ids[1], leafIDOf(t, d, conv).Int64, contextType)
	}
}

func convRows(t *testing.T, d *db.DB, conv int64) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, conv).Scan(&n))
	return n
}

// TestEmbeddedTurn_RefusesALeafOffTheComposedBranch: a start whose compose
// walked from a row the leaf is no longer under (another branch picked
// between the compose and the start) is ErrBranchMoved and writes nothing;
// a note written under the leaf meanwhile keeps the turn going (#3014 D3b).
func TestEmbeddedTurn_RefusesALeafOffTheComposedBranch(t *testing.T) {
	ctx := context.Background()
	d, s, _ := newStore(t)
	conv, _ := goalChatWithFile(t, d)
	first := "first"
	one, err := s.BeginEmbedded(ctx, conv, &first, "t1", "claude")
	require.NoError(t, err)
	require.NoError(t, one.Finalize("complete", nil))

	_, err = d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, parent_id) VALUES (?, 'system', 'note', 1, '', ?)`,
		conv, one.MessageID)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = (SELECT MAX(id) FROM chat_messages) WHERE id = ?`, conv)
	require.NoError(t, err)
	anchored := New(d, db.ChatLeaseHub, "hub-1", WithTreeAnchor(db.ChatAnchor{Row: one.MessageID}))
	second := "second"
	two, err := anchored.BeginEmbedded(ctx, conv, &second, "t2", "claude")
	require.NoError(t, err, "a note under the leaf keeps the composed branch")
	require.NoError(t, two.Finalize("complete", nil))

	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, one.MessageID, conv)
	require.NoError(t, err)
	before := convRows(t, d, conv)
	moved := New(d, db.ChatLeaseHub, "hub-1", WithTreeAnchor(db.ChatAnchor{Row: two.MessageID}))
	third := "third"
	_, err = moved.BeginEmbedded(ctx, conv, &third, "t3", "claude")
	require.ErrorIs(t, err, ErrBranchMoved)
	assert.Equal(t, before, convRows(t, d, conv), "nothing was written")
	assert.Equal(t, one.MessageID, leafIDOf(t, d, conv).Int64, "the leaf stays where it was picked")
}

// TestConsoleRetry_OwnerGoneIsNothingToResend: a console Retry whose turn's
// owner message the retention sweep took (the reply stayed, re-rooted) is
// refused with ErrNothingToResend and writes nothing, at the start and in
// RetryOwner alike.
func TestConsoleRetry_OwnerGoneIsNothingToResend(t *testing.T) {
	ctx := context.Background()
	d, s, _ := newStore(t)
	conv := newConsole(t, d)
	text := "first"
	one, err := s.BeginOrchestratorTurnWithFiles(ctx, conv, &text, "t1", "claude", consoleAccess, 0, nil)
	require.NoError(t, err)
	require.NoError(t, one.Finalize("error", nil))
	owner, err := RetryOwner(ctx, d, conv, one.MessageID)
	require.NoError(t, err)
	assert.Equal(t, one.OwnerID, owner)

	_, err = d.Exec(`UPDATE chat_messages SET parent_id = NULL WHERE id = ?`, one.MessageID)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM chat_messages WHERE id = ?`, one.OwnerID)
	require.NoError(t, err)
	before := convRows(t, d, conv)
	_, err = RetryOwner(ctx, d, conv, one.MessageID)
	require.ErrorIs(t, err, ErrNothingToResend)
	_, err = s.BeginOrchestratorTurnWithFiles(ctx, conv, nil, "t2", "claude", consoleAccess, one.MessageID, nil)
	require.ErrorIs(t, err, ErrNothingToResend)
	assert.Equal(t, before, convRows(t, d, conv), "nothing was written")
	var keys int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM orchestrator_turns WHERE turn_id = 't2'`).Scan(&keys))
	assert.Zero(t, keys, "the turn key rolled back")
}
