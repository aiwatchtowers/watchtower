package sources

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	hubslices "watchtower/internal/hub/slices"
)

// TestWatchmanProgressSlice_CarriesPart5Fields: what Part 5 of the plan
// (#3950) adds to the progress reaches the phone, and a task without it says
// nothing.
func TestWatchmanProgressSlice_CarriesPart5Fields(t *testing.T) {
	r := newWatchmanRig(t)
	r.setGoal(0, "Done")
	r.arm("session", r.session, armedAt, "desktop")
	_, agent := r.task("Write the parser")
	require.Len(t, r.record().Progress.Items, 1)
	assert.Nil(t, r.record().Progress.Items[0].Line)

	var id int64
	r.changed("session_messages", func() {
		var err error
		id, err = r.d.InsertSessionMessage(context.Background(), db.SessionMessage{WorkbenchID: r.bench, Kind: "message", Text: "run the tests",
			ToSessionID: sql.NullInt64{Int64: agent, Valid: true}, GoalTargetID: sql.NullInt64{Int64: r.target, Valid: true}})
		require.NoError(t, err)
		require.NoError(t, r.d.SetSessionMessageHold(context.Background(), id, "agent_busy"))
		exec(t, r.d, `UPDATE session_messages SET created_at = '2026-12-09T11:50:00Z' WHERE id = ?`, id)
	})
	line := r.record().Progress.Items[0].Line
	require.NotNil(t, line)
	assert.Equal(t, []any{id, agent, "queued", "agent_busy"}, []any{line.MessageID, line.SessionID, line.State, line.Reason})
	assert.True(t, line.QueuedAt.Equal(time.Date(2026, 12, 9, 11, 50, 0, 0, time.UTC)))

	assert.Contains(t, ChangeTables["session_messages"], hubslices.KindChatFeed, "the card of a line shows its state")
}
