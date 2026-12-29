package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ClearSessionConversation takes everything of the conversation off the row,
// and only of the conversation and the launch it was asked about.
func TestClearSessionConversation(t *testing.T) {
	d := openTestDB(t)
	wbID := newTestWorkbench(t, d)
	const id = "00000000-0000-4000-8000-0000000000a1"
	insert := func() int64 {
		res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, launch_gen, agent_session_id,
			agent_transcript_path, agent_turn_end, agent_tool_run, agent_background, agent_background_at, agent_background_shells,
			chat_question, chat_question_at, agent_turns, start_notice)
			VALUES (?, 'agy', 'T', '/tmp/acme', 3, ?, '/tmp/acme/t.jsonl', 5, 1, 1, '2026-12-01T00:00:00Z', '[]', 'q',
				'2026-12-01T00:00:00Z', '{}', 'Placed.')`, wbID, id)
		require.NoError(t, err)
		row, err := res.LastInsertId()
		require.NoError(t, err)
		return row
	}
	left := func(row int64) (n int) {
		require.NoError(t, d.QueryRow(`SELECT (agent_session_id IS NOT NULL) + (agent_transcript_path IS NOT NULL)
			+ (agent_turn_end IS NOT NULL) + (agent_tool_run != 0) + (agent_background IS NOT NULL)
			+ (agent_background_at IS NOT NULL) + (agent_background_shells IS NOT NULL) + (chat_question IS NOT NULL)
			+ (chat_question_at IS NOT NULL) + (agent_turns IS NOT NULL)
			FROM terminal_sessions WHERE id = ? AND start_notice = 'Placed.' AND launch_gen = 3`, row).Scan(&n))
		return n
	}
	row, other := insert(), insert()
	require.Equal(t, 10, left(row))
	for name, l := range map[string]SessionLaunch{
		"an earlier launch":    {Gen: 2, Conversation: id},
		"another conversation": {Gen: 3, Conversation: "00000000-0000-4000-8000-0000000000a2"},
		"none":                 {Gen: 3},
	} {
		cleared, err := d.ClearSessionConversation(t.Context(), row, l)
		require.NoError(t, err)
		assert.False(t, cleared, name)
		assert.Equal(t, 10, left(row), name)
	}
	cleared, err := d.ClearSessionConversation(t.Context(), row, SessionLaunch{Gen: 3, Conversation: id})
	require.NoError(t, err)
	assert.True(t, cleared)
	assert.Zero(t, left(row))
	assert.Equal(t, 10, left(other))
	cleared, err = d.ClearSessionConversation(t.Context(), row, SessionLaunch{Gen: 3, Conversation: id})
	require.NoError(t, err)
	assert.False(t, cleared, "there is nothing left to clear")
}
