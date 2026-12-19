package chatstore

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// newKeyedGoalChat is a Watchman goal chat, the only chat whose turns are
// keyed (BeginOrchestratorTurn) since the project console went (#3058).
func newKeyedGoalChat(t *testing.T, d *db.DB) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, '7', 1, 1)`, db.WatchmanGoalContextType)
	require.NoError(t, err)
	conv, err := res.LastInsertId()
	require.NoError(t, err)
	return conv
}

// TestOrchestratorTurn_KeyOutlivesClear: BeginOrchestratorTurn records the
// turn key and its access with the owner's row, in one transaction; the key
// stays when the messages go (Clear), so a resend is still found.
func TestOrchestratorTurn_KeyOutlivesClear(t *testing.T) {
	d, s, _ := newStore(t)
	conv := newKeyedGoalChat(t, d)
	access := db.OrchestratorTurnAccess{Origin: "phone", Grants: `{"typing":true}`, SentAt: "2026-12-10T11:58:00Z"}

	text := "stop the billing session"
	et, err := s.BeginOrchestratorTurnWithFiles(context.Background(), conv, &text, "hub-k1", "", access, nil)
	require.NoError(t, err)
	rec, found, err := db.OrchestratorTurn(d, conv, "hub-k1")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, db.OrchestratorTurnRecord{OwnerMessageID: et.OwnerID, Access: access}, rec)

	_, err = d.Exec(`DELETE FROM chat_messages WHERE conversation_id = ?`, conv)
	require.NoError(t, err)
	_, found, err = db.OrchestratorTurn(d, conv, "hub-k1")
	require.NoError(t, err)
	assert.True(t, found, "Clear keeps the key")

	other := newEmbeddedConversation(t, d)
	_, err = s.BeginOrchestratorTurnWithFiles(context.Background(), other, &text, "hub-k2", "", access, nil)
	require.ErrorIs(t, err, ErrNotConsole)
	assert.Equal(t, [][]any{{1.0}}, rowsOf(t, d, `SELECT COUNT(*) FROM orchestrator_turns`), "only goal chats record keys")
}

// TestEmbedded_RetiredConsoleStartsNoTurn: an old project console chat stays
// readable, but no new turn starts in it (#3058): a plain embedded turn, with
// or without files, and a keyed one are refused before any row is written.
func TestEmbedded_RetiredConsoleStartsNoTurn(t *testing.T) {
	d, s, _ := newStore(t)
	res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('old console', ?, '7', 1, 1)`, db.OrchestratorContextType)
	require.NoError(t, err)
	conv, err := res.LastInsertId()
	require.NoError(t, err)
	text := "stop the billing session"
	ctx := context.Background()

	_, err = s.BeginEmbedded(ctx, conv, &text, "t1", "")
	require.ErrorIs(t, err, ErrConsoleRetired)
	_, err = s.BeginEmbedded(ctx, conv, nil, "t2", "")
	require.ErrorIs(t, err, ErrConsoleRetired, "a Retry too")
	_, err = s.BeginEmbeddedWithFiles(ctx, conv, &text, "t3", "", nil)
	require.ErrorIs(t, err, ErrConsoleRetired)
	_, err = s.BeginOrchestratorTurn(ctx, conv, &text, "t4", "", db.OrchestratorTurnAccess{Origin: "mac"})
	require.ErrorIs(t, err, ErrConsoleRetired)
	assert.Equal(t, [][]any{{0.0}}, rowsOf(t, d, `SELECT COUNT(*) FROM chat_messages`))
	assert.Equal(t, [][]any{{0.0}}, rowsOf(t, d, `SELECT COUNT(*) FROM orchestrator_turns`))
}
