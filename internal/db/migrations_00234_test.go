package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #2986: the goal chat's session tools and its three own tools (ask #2543)
// are seeded execute on the watchman surface; an owner's earlier row survives, and Down removes only rows still
// at execute.
func TestSeed00234_InsertOrIgnore(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, 233)
	tcExec(t, raw, `INSERT INTO tool_trust (tool, surface, trust) VALUES ('message_session', 'watchman', 'ask')`)

	applyNextMigration(t, raw)

	trust := func() map[string]string {
		rows, err := raw.Query(`SELECT tool, trust FROM tool_trust WHERE surface = 'watchman'`)
		require.NoError(t, err)
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var tool, tr string
			require.NoError(t, rows.Scan(&tool, &tr))
			out[tool] = tr
		}
		require.NoError(t, rows.Err())
		return out
	}
	want := map[string]string{
		"message_session": "ask", "stop_session": "execute", "restart_session": "execute",
		"start_project_session": "execute", "answer_ask": "execute", "close_session": "execute",
		"watchman_goal_set": "execute", "watchman_instruction_set": "execute", "watchman_agent_line": "execute",
	}
	assert.Equal(t, want, trust())

	require.NoError(t, gooseDown(raw, "migrations"))
	assert.Equal(t, map[string]string{"message_session": "ask"}, trust(), "Down keeps the owner's ask")
}

// TestMigration00234_SeedsNineAndDownKeepsOwnerAsk: with no earlier watchman
// rows all nine tools are seeded execute (dropping one from the seed fails
// here, which the override case cannot catch); an owner who then sets one of
// the chat's own tools to ask keeps that row through Down, which removes only
// the rows still at execute.
func TestMigration00234_SeedsNineAndDownKeepsOwnerAsk(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, 233)

	applyNextMigration(t, raw)

	trust := func() map[string]string {
		rows, err := raw.Query(`SELECT tool, trust FROM tool_trust WHERE surface = 'watchman'`)
		require.NoError(t, err)
		defer rows.Close()
		got := map[string]string{}
		for rows.Next() {
			var tool, tr string
			require.NoError(t, rows.Scan(&tool, &tr))
			got[tool] = tr
		}
		require.NoError(t, rows.Err())
		return got
	}
	assert.Equal(t, map[string]string{
		"message_session": "execute", "stop_session": "execute", "restart_session": "execute",
		"start_project_session": "execute", "answer_ask": "execute", "close_session": "execute",
		"watchman_goal_set": "execute", "watchman_instruction_set": "execute", "watchman_agent_line": "execute",
	}, trust())

	cols := func() map[string]bool {
		rows, err := raw.Query(`SELECT name FROM pragma_table_info('session_messages')`)
		require.NoError(t, err)
		defer rows.Close()
		got := map[string]bool{}
		for rows.Next() {
			var name string
			require.NoError(t, rows.Scan(&name))
			got[name] = true
		}
		require.NoError(t, rows.Err())
		return got
	}
	assert.True(t, cols()["goal_target_id"] && cols()["goal_armed"], "a goal chat's row names its goal")

	tcExec(t, raw, `UPDATE tool_trust SET trust = 'ask' WHERE tool = 'watchman_goal_set' AND surface = 'watchman'`)
	require.NoError(t, gooseDown(raw, "migrations"))
	assert.Equal(t, map[string]string{"watchman_goal_set": "ask"}, trust(), "Down keeps the owner's ask")
	assert.False(t, cols()["goal_target_id"] || cols()["goal_armed"], "Down drops the goal columns")
}
