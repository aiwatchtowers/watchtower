package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #2986: the goal chat's session tools are seeded execute on the watchman
// surface; an owner's earlier row survives, and Down removes only rows still
// at execute.
func TestSeed00233_InsertOrIgnore(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, 232)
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
	}
	assert.Equal(t, want, trust())

	require.NoError(t, gooseDown(raw, "migrations"))
	assert.Equal(t, map[string]string{"message_session": "ask"}, trust(), "Down keeps the owner's ask")
}

// With no earlier watchman rows, all six tools are seeded execute (dropping
// one from the seed fails here, which the override case cannot catch).
func TestSeed00233_SeedsAllSixOnFreshState(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, 232)

	applyNextMigration(t, raw)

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
	assert.Equal(t, map[string]string{
		"message_session": "execute", "stop_session": "execute", "restart_session": "execute",
		"start_project_session": "execute", "answer_ask": "execute", "close_session": "execute",
	}, got)
}
