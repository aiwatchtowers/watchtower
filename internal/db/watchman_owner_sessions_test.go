package db

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ownerNow(t *testing.T, d *DB, id int64) *OwnerSessionNow {
	t.Helper()
	n, err := d.OwnerSessionNow(context.Background(), id)
	require.NoError(t, err)
	return n
}

func armAt(t *testing.T, d *DB, scope string, ref int64, at time.Time) {
	t.Helper()
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: scope, RefID: ref, ArmedAt: at, ArmedBy: "desktop"}))
}

func TestOwnerSessionNow_PlaceAndHandOver(t *testing.T) {
	d := openTestDB(t)
	assert.Nil(t, ownerNow(t, d, 7), "no such session")
	wmTestWorkbench(t, d, 1)
	wmTarget(t, d, 1, nil)
	wmTarget(t, d, 2, 1)
	wmTarget(t, d, 3, 2)
	plantGoal(t, d, 1)
	plantGoal(t, d, 3)
	wmSession(t, d, 7, 1, "claude", 3, false)
	wmSession(t, d, 8, 1, "claude", nil, false)
	_, err := d.Exec(`UPDATE terminal_sessions SET parent_session_id = 7 WHERE id = 8`)
	require.NoError(t, err)

	n := ownerNow(t, d, 7)
	assert.Equal(t, OwnerSession{SessionID: 7, WorkbenchID: 1, Title: "acme", TargetID: 3, GoalTargets: []int64{3, 1}}, n.OwnerSession)
	assert.Zero(t, n.Since, "not handed over")

	armAt(t, d, "session", 7, ownerLinesNow.Add(time.Hour))
	assert.Equal(t, ownerLinesNow.Add(time.Hour), ownerNow(t, d, 7).Since)
	assert.Equal(t, ownerLinesNow.Add(time.Hour), ownerNow(t, d, 8).Since, "through its parent")
	armAt(t, d, "target", 1, ownerLinesNow)
	for _, id := range []int64{7, 8} {
		assert.Equal(t, ownerLinesNow, ownerNow(t, d, id).Since, "the earliest of the two")
	}
	assert.EqualValues(t, 7, ownerNow(t, d, 8).ParentSessionID)

	_, err = d.Exec(`UPDATE terminal_sessions SET finished_at = '2026-12-31T10:00:00.000Z' WHERE id = 7`)
	require.NoError(t, err)
	assert.Equal(t, ownerLinesNow, ownerNow(t, d, 7).Since, "a finished session stays covered")

	_, err = d.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-31T10:00:00Z' WHERE id = 7`)
	require.NoError(t, err)
	n = ownerNow(t, d, 7)
	assert.Zero(t, n.Since)
	assert.True(t, n.Ran)
	assert.Equal(t, []int64{3, 1}, n.GoalTargets)
}

func TestOwnerSessionNow_Ran(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmSession(t, d, 7, 1, "claude", nil, false)
	assert.False(t, ownerNow(t, d, 7).Ran)
	for _, set := range []string{
		`agent_state = 'waiting'`, `agent_turn_end = 10`, `launch_gen = 1`, `finish_summary = 'done'`, `finished_at = '2026-12-31T10:00:00.000Z'`,
	} {
		_, err := d.Exec(`UPDATE terminal_sessions SET agent_state = NULL, agent_turn_end = NULL, launch_gen = 0, finish_summary = '', finished_at = NULL`)
		require.NoError(t, err)
		_, err = d.Exec(`UPDATE terminal_sessions SET ` + set)
		require.NoError(t, err)
		assert.True(t, ownerNow(t, d, 7).Ran, set)
	}
	for state, working := range map[string]bool{"working": true, "approval": true, "waiting": false} {
		_, err := d.Exec(`UPDATE terminal_sessions SET agent_state = ?, agent_state_at = '2026-12-31T10:00:00.500Z'`, state)
		require.NoError(t, err)
		n := ownerNow(t, d, 7)
		assert.Equal(t, working, n.Working, state)
		assert.Equal(t, time.Date(2026, 12, 31, 10, 0, 0, 5e8, time.UTC), n.StateAt)
	}
}

func TestOwnerSaveStates(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	for id := int64(7); id <= 9; id++ {
		wmSession(t, d, id, 1, "claude", nil, id == 8)
	}
	armAt(t, d, "session", 7, ownerLinesNow.Add(-time.Hour))
	armAt(t, d, "session", 8, ownerLinesNow)
	_, err := d.Exec(`UPDATE terminal_sessions SET agent_state = 'working', agent_state_at = '2026-12-31T10:00:00.000Z', agent_session_id = 'c1' WHERE id = 7`)
	require.NoError(t, err)
	s := ownerSession(7, 0, "c1:10")
	s.Conversations["c1"] = OwnerConversation{Cursor: "c1:10", ReadAt: ownerLinesNow}
	s.Since = ownerLinesNow
	saveOwner(t, d, s, nil)

	got, err := d.OwnerSaveStates(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []OwnerSaveState{
		{SessionID: 7, Current: "c1", Working: true, StateAt: time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC), SavedAt: ownerLinesNow, Unfinished: true,
			HandedOver: ownerLinesNow.Add(-time.Hour), Since: ownerLinesNow},
		{SessionID: 8, Current: "sid-8ns", FinishedAt: time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC), HandedOver: ownerLinesNow},
	}, got, "9 is not covered")
}
