package db

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentActionsOfTurn: only the rows of that conversation's turn, oldest
// first; the read inside a transaction sees that transaction's own row.
func TestAgentActionsOfTurn(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	for _, r := range []AgentAction{
		{ConversationID: 1, TurnID: "a", Tool: "stop_session"},
		{ConversationID: 1, TurnID: "b", Tool: "message_session"},
		{ConversationID: 2, TurnID: "a", Tool: "answer_ask"},
		{ConversationID: 1, TurnID: "a", Tool: "restart_session"},
	} {
		r.ArgsJSON = `{}`
		_, err := d.InsertAgentAction(r)
		require.NoError(t, err)
	}
	names := func(rows []AgentAction) (out []string) {
		for _, r := range rows {
			out = append(out, r.Tool)
		}
		return out
	}
	rows, err := d.AgentActionsOfTurn(ctx, 1, "a")
	require.NoError(t, err)
	assert.Equal(t, []string{"stop_session", "restart_session"}, names(rows))

	own := AgentAction{ConversationID: 1, TurnID: "a", Tool: "close_session", ArgsJSON: `{}`}
	_, err = d.InsertAgentAction(own, func(tx *sql.Tx, _ int64) error {
		rows, err := AgentActionsOfTurnTx(ctx, tx, 1, "a")
		assert.Equal(t, []string{"stop_session", "restart_session", "close_session"}, names(rows))
		return err
	})
	require.NoError(t, err)
}
