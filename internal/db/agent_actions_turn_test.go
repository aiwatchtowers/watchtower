package db

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentActionsOfTurn: only the turn's rows, oldest first; the read inside
// a transaction sees that transaction's own row.
func TestAgentActionsOfTurn(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	for _, r := range [][2]string{{"a", "stop_session"}, {"b", "message_session"}, {"a", "restart_session"}} {
		_, err := d.InsertAgentAction(AgentAction{TurnID: r[0], Tool: r[1], ArgsJSON: `{}`})
		require.NoError(t, err)
	}
	names := func(rows []AgentAction) (out []string) {
		for _, r := range rows {
			out = append(out, r.Tool)
		}
		return out
	}
	rows, err := d.AgentActionsOfTurn(ctx, "a")
	require.NoError(t, err)
	assert.Equal(t, []string{"stop_session", "restart_session"}, names(rows))

	_, err = d.InsertAgentAction(AgentAction{TurnID: "a", Tool: "close_session", ArgsJSON: `{}`}, func(tx *sql.Tx, _ int64) error {
		rows, err := AgentActionsOfTurnTx(ctx, tx, "a")
		assert.Equal(t, []string{"stop_session", "restart_session", "close_session"}, names(rows))
		return err
	})
	require.NoError(t, err)
}
