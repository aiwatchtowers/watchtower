package db

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seedChatCalls is a chat whose answer runs two helpers at once, each with a
// call of its own, beside a call of the chat itself.
func seedChatCalls(t *testing.T, d *DB) (conv int64) {
	t.Helper()
	var message int64
	require.NoError(t, d.QueryRow(`INSERT INTO chat_conversations (created_at, updated_at) VALUES (1, 1) RETURNING id`).Scan(&conv))
	require.NoError(t, d.QueryRow(`INSERT INTO chat_messages (conversation_id, role, text, status, turn_id, created_at)
		VALUES (?, 'assistant', '', 'partial', 'turn-1', 1) RETURNING id`, conv).Scan(&message))
	_, err := d.Exec(`INSERT INTO chat_turn_steps (message_id, seq, tool_id, name, started_at)
		VALUES (?, 1, 'own', 'browser_request', 1), (?, 2, 'nameless', '', 1)`, message, message)
	require.NoError(t, err)
	for i, h := range []struct{ tool, description, call string }{
		{"h1", "Read the acme notes", "call-1"}, {"h2", "Compare the prices", "call-2"},
	} {
		var helper int64
		require.NoError(t, d.QueryRow(`INSERT INTO chat_turn_helpers (message_id, seq, tool_id, description, started_at)
			VALUES (?, ?, ?, ?, 1) RETURNING id`, message, i+1, h.tool, h.description).Scan(&helper))
		_, err := d.Exec(`INSERT INTO chat_turn_helper_events (helper_id, seq, event_key, kind, name, started_at)
			VALUES (?, 1, ?, 'tool', 'browser_request', 1), (?, 2, ?, 'text', '', 1)`, helper, h.call, helper, "line-"+h.tool)
		require.NoError(t, err)
	}
	return conv
}

func helperStepsWaiting(t *testing.T, d *DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT event_key FROM chat_turn_helper_events WHERE waiting = 1 ORDER BY id`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var key string
		require.NoError(t, rows.Scan(&key))
		out = append(out, key)
	}
	require.NoError(t, rows.Err())
	return out
}

// Only a call the chat's stored steps hold has a caller.
func TestChatCaller(t *testing.T) {
	d := OpenTestDB(t)
	conv := seedChatCalls(t, d)
	for name, tc := range map[string]struct {
		conv        int64
		call        string
		known       bool
		description string
	}{
		"the chat itself":       {conv, "own", true, ""},
		"the first helper":      {conv, "call-1", true, "Read the acme notes"},
		"the second helper":     {conv, "call-2", true, "Compare the prices"},
		"a step with no name":   {conv, "nameless", false, ""},
		"a helper's line":       {conv, "line-h1", false, ""},
		"a call not stored yet": {conv, "call-9", false, ""},
		"no id":                 {conv, "", false, ""},
		"another chat":          {conv + 1, "call-1", false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := d.ChatCaller(context.Background(), tc.conv, tc.call)
			require.NoError(t, err)
			assert.Equal(t, tc.known, got.Known)
			assert.Equal(t, tc.description, got.HelperDescription)
			assert.Equal(t, tc.description != "", got.HelperStepID != 0)
		})
	}
}

// Only an open step of a running helper waits: whoever ends it wins, before
// the mark and after it.
func TestMarkChatHelperStepWaiting(t *testing.T) {
	ctx := context.Background()
	d := OpenTestDB(t)
	conv := seedChatCalls(t, d)
	first, err := d.ChatCaller(ctx, conv, "call-1")
	require.NoError(t, err)
	require.NoError(t, d.MarkChatHelperStepWaiting(ctx, first.HelperStepID))
	assert.Equal(t, []string{"call-1"}, helperStepsWaiting(t, d))

	n, err := d.MarkChatTurnSessionLost(conv, "turn-1", time.Unix(5, 0))
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	assert.Empty(t, helperStepsWaiting(t, d), "the host stopped")
	second, err := d.ChatCaller(ctx, conv, "call-2")
	require.NoError(t, err)
	require.NoError(t, d.MarkChatHelperStepWaiting(ctx, second.HelperStepID))
	assert.Empty(t, helperStepsWaiting(t, d), "a step that ended")

	_, err = d.Exec(`UPDATE chat_turn_helper_events SET ended_at = NULL`)
	require.NoError(t, err)
	require.NoError(t, d.MarkChatHelperStepWaiting(ctx, second.HelperStepID))
	assert.Empty(t, helperStepsWaiting(t, d), "a helper that ended")
}
