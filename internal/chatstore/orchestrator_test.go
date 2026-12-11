package chatstore

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tower/api"
)

// TestEnsureOrchestratorChat_Once: one console chat per workbench — a second
// Ensure, or chat.new without Reuse, finds the first; project_id stays NULL;
// a gone or malformed workbench creates nothing.
func TestEnsureOrchestratorChat_Once(t *testing.T) {
	tw, d, _ := chatTower(t)
	wb, err := d.CreateWorkbench("acme-web", t.TempDir())
	require.NoError(t, err)

	tx, err := d.Begin()
	require.NoError(t, err)
	first, err := EnsureOrchestratorChatTx(tx, wb, 1)
	require.NoError(t, err)
	again, err := EnsureOrchestratorChatTx(tx, wb, 2)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	assert.Equal(t, first, again)

	call := func(req, id string) api.Response {
		params, err := json.Marshal(map[string]any{"context": map[string]any{
			"type": db.OrchestratorContextType, "id": id, "title": "Console"}})
		require.NoError(t, err)
		return callChat(t, tw, "chat.new", req, params, "socket")
	}
	resp := call("r1", strconv.FormatInt(wb, 10))
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	var got api.ChatNewResponse
	require.NoError(t, json.Unmarshal(resp.Result, &got))
	assert.Equal(t, first, got.ConversationID)

	gone := call("r2", strconv.FormatInt(wb+100, 10))
	require.NotNil(t, gone.Refusal)
	assert.Equal(t, api.CodeNotFound, gone.Refusal.Code)
	for i, bad := range []string{"x", "0", "-1", "01"} {
		r := call("r-bad-"+strconv.Itoa(i), bad)
		require.NotNil(t, r.Refusal, bad)
		assert.Equal(t, api.CodeUnsupported, r.Refusal.Code, bad)
	}
	assert.Equal(t, [][]any{{1.0, nil}}, rowsOf(t, d, `SELECT COUNT(*), MAX(project_id) FROM chat_conversations`))
}

// TestOrchestratorTurn_KeyOutlivesClear: BeginEmbedded on a console chat
// records the turn key with the owner's row, in one transaction; the key
// stays when the messages go (Clear), so a resend is still found.
func TestOrchestratorTurn_KeyOutlivesClear(t *testing.T) {
	d, s, _ := newStore(t)
	wb, err := d.CreateWorkbench("acme-web", t.TempDir())
	require.NoError(t, err)
	tx, err := d.Begin()
	require.NoError(t, err)
	conv, err := EnsureOrchestratorChatTx(tx, wb, 1)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	text := "stop the billing session"
	et, err := s.BeginEmbedded(context.Background(), conv, &text, "hub-k1", "")
	require.NoError(t, err)
	owner, found, err := db.OrchestratorTurn(d, conv, "hub-k1")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, et.OwnerID, owner)

	_, err = d.Exec(`DELETE FROM chat_messages WHERE conversation_id = ?`, conv)
	require.NoError(t, err)
	_, found, err = db.OrchestratorTurn(d, conv, "hub-k1")
	require.NoError(t, err)
	assert.True(t, found, "Clear keeps the key")

	_, err = s.BeginEmbedded(context.Background(), conv, nil, "hidden", "")
	require.NoError(t, err)
	_, found, err = db.OrchestratorTurn(d, conv, "hidden")
	require.NoError(t, err)
	assert.False(t, found, "a turn without an owner row records no key")

	other := newEmbeddedConversation(t, d)
	_, err = s.BeginEmbedded(context.Background(), other, &text, "hub-k1", "")
	require.NoError(t, err)
	assert.Equal(t, [][]any{{1.0}}, rowsOf(t, d, `SELECT COUNT(*) FROM orchestrator_turns`), "only console chats record keys")
}
