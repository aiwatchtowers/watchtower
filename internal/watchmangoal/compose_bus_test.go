package watchmangoal

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentbus"
)

// Only a turn with tools is told which tool reads the unread posts.
func TestCompose_ChannelToolNamedOnlyWithTools(t *testing.T) {
	d, wb := board(t)
	conv := goalChat(t, d, newTarget(t, d, wb, 0))
	with, _, _ := composed(t, d, conv, "t1", "Hi", true)
	assert.Contains(t, with, "read_goal_channel")
	without, _, _ := composed(t, d, conv, "t1", "Hi", false)
	assert.NotContains(t, without, "read_goal_channel")
	assert.Contains(t, without, "channel_unread counts")
}

// The data block counts the goal's unread posts without reading them, and
// names at most maxChatClaims claims of its own workbench.
func TestGoalData_ChannelUnreadAndClaims(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	child := newTarget(t, d, wb, goal)
	session := newSession(t, d, wb, "claude", child)
	conv := goalChat(t, d, goal)

	_, prompt, data := composed(t, d, conv, "t1", "Hi", false)
	assert.Zero(t, data.ChannelUnread)
	assert.Contains(t, prompt, `"claims":[]`)

	for _, ch := range []string{"bench", fmt.Sprintf("target:%d", goal), fmt.Sprintf("target:%d", child), fmt.Sprintf("target:%d", newTarget(t, d, wb, 0)), "group:ui"} {
		_, err := agentbus.Post(context.Background(), d, wb, session, agentbus.Channel{Name: ch}, "note")
		require.NoError(t, err)
	}
	other, err := d.CreateWorkbench("tools", t.TempDir())
	require.NoError(t, err)
	exec(t, d, `INSERT INTO session_claims (workbench_id, key, session_id) VALUES (?, 'a-foreign', ?)`, other, session)
	for i := range 25 {
		exec(t, d, `INSERT INTO session_claims (workbench_id, key, session_id) VALUES (?, ?, ?)`, wb, fmt.Sprintf("file:%02d", i), session)
	}
	for range 2 { // composing a turn moves no cursor
		_, prompt, data = composed(t, d, conv, "t1", "Hi", false)
		assert.Equal(t, 3, data.ChannelUnread)
	}
	assert.Contains(t, prompt, `"channel_unread":3`)
	require.Len(t, data.Claims, 20)
	assert.Equal(t, goalClaim{Key: "file:00", Holder: fmt.Sprintf("#%d “New session”", session)}, data.Claims[0])
	assert.Equal(t, 5, data.ClaimsNotShown)
}
