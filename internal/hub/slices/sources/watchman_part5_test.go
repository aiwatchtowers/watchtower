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
	"watchtower/internal/watchmangoal"
)

// TestWatchmanProgressSlice_CarriesPart5Fields: what Part 5 of the plan
// (#3950) adds to the progress reaches the phone, and a task without it says
// nothing.
func TestWatchmanProgressSlice_CarriesPart5Fields(t *testing.T) {
	r := newWatchmanRig(t)
	r.setGoal(0, "Done")
	r.arm("session", r.session, armedAt, "desktop")
	task, agent := r.task("Write the parser")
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

	assert.Nil(t, r.record().Progress.Items[0].NowSince)
	started, parked := r.now.Add(-150*time.Minute), r.now
	r.doing[agent] = watchmangoal.Activity{Tool: "Bash", Since: started, Known: true}
	r.changed("watchman_long_calls", func() {
		exec(t, r.d, `INSERT INTO watchman_long_calls (session_id, call_started_at, card_at) VALUES (?, ?, ?)`,
			agent, db.WatchmanLongCallTime(started), db.WatchmanLongCallTime(r.now))
	})
	r.changed("watchman_stalls", func() {
		require.NoError(t, r.d.UpsertWatchmanStall(db.WatchmanStallRow{SessionID: agent, StoppedAt: started, ParkedAt: &parked}))
	})
	r.now = r.now.Add(nowReadEvery)
	for _, what := range []string{"read", "out of the cache"} {
		it := r.record().Progress.Items[0]
		require.NotNil(t, it.NowSince, what)
		assert.True(t, it.NowSince.Equal(started), what)
		assert.False(t, it.Stalled, "parked once, works again: %s", what)
		assert.Nil(t, it.StalledSince, what)
		assert.True(t, it.LongCall, what)
	}
	// The agent died and started again: the log still has the call open, and the
	// cache does not hide that it is no run's.
	r.changed("terminal_sessions", func() {
		exec(t, r.d, `UPDATE terminal_sessions SET agent_state = 'waiting' WHERE id = ?`, agent)
	})
	for what, runs := range map[string]map[int64]time.Time{
		"no run": {}, "a later run": {agent: started.Add(time.Second)},
	} {
		live := r.runs
		r.runs = func() map[int64]time.Time { return runs }
		it := r.record().Progress.Items[0]
		assert.True(t, it.Stalled, what)
		assert.Nil(t, it.NowSince, what)
		require.NotNil(t, it.StalledSince, what)
		assert.True(t, it.StalledSince.Equal(started), what)
		assert.Nil(t, it.RestartedAt, "%s: never restarted", what)
		r.runs = live
	}
	assert.False(t, r.record().Progress.Items[0].Stalled, "the live run's call")
	delete(r.doing, agent)
	r.changed("terminal_sessions", func() {
		exec(t, r.d, `UPDATE terminal_sessions SET agent_state = 'waiting' WHERE id = ?`, agent)
	})
	r.now = r.now.Add(nowReadEvery)
	it := r.record().Progress.Items[0]
	assert.True(t, it.Stalled)
	assert.Nil(t, it.NowSince)

	restarted := r.now.Add(-3 * time.Hour).Truncate(time.Second)
	exec(t, r.d, `INSERT INTO watchman_starts (target_id, cause, session_id, started_at, ok, replaces_session_id) VALUES (?, 'restart', ?, ?, 1, 77)`,
		task, agent, restarted.UTC().Format(time.RFC3339))
	it = r.record().Progress.Items[0]
	require.NotNil(t, it.RestartedAt)
	assert.True(t, it.RestartedAt.Equal(restarted))

	assert.Nil(t, r.record().Progress.RootLine)
	r.changed("session_messages", func() {
		root, err := r.d.InsertSessionMessage(context.Background(), db.SessionMessage{WorkbenchID: r.bench, Kind: "message", Text: "go on",
			ToSessionID: sql.NullInt64{Int64: r.session, Valid: true}, GoalTargetID: sql.NullInt64{Int64: r.target, Valid: true}})
		require.NoError(t, err)
		require.NoError(t, r.d.FailQueuedSessionMessage(context.Background(), root, "not_running"))
	})
	line = r.record().Progress.RootLine
	require.NotNil(t, line)
	assert.Equal(t, []any{r.session, "failed", "not_running"}, []any{line.SessionID, line.State, line.Reason})

	var criterion int64
	require.NoError(t, r.d.QueryRow(`SELECT id FROM watchman_criteria WHERE target_id = ?`, r.target).Scan(&criterion))
	none := watchmanCriterionProgress{ID: criterion, WaitsFor: []int64{}, WaitsForNumbers: []int{}}
	assert.Equal(t, []watchmanCriterionProgress{none}, r.record().Progress.Criteria)
	assert.False(t, r.record().Progress.HeldByRewrite)
	r.changed("watchman_criterion_tasks", func() {
		exec(t, r.d, `INSERT INTO watchman_criterion_tasks (criterion_id, target_id) VALUES (?, ?)`, criterion, task)
	})
	assert.Equal(t, []watchmanCriterionProgress{{ID: criterion, Tasks: 1, WaitsFor: []int64{task}, WaitsForNumbers: []int{1}}}, r.record().Progress.Criteria)
	r.changed("targets", func() { exec(t, r.d, `UPDATE targets SET status = 'done' WHERE id = ?`, task) })
	r.changed("watchman_criteria", func() {
		exec(t, r.d, `UPDATE watchman_criteria SET uncheckable = 1, judged_at = '2099-01-01T00:00:00Z' WHERE id = ?`, criterion)
	})
	r.changed("watchman_goals", func() {
		exec(t, r.d, `UPDATE watchman_goals SET judge_due_at = NULL, plan_finished = 1 WHERE target_id = ?`, r.target)
	})
	assert.Equal(t, []watchmanCriterionProgress{{ID: criterion, Tasks: 1, Merged: 1, WaitsFor: []int64{}, Uncheckable: true, JudgedAfterMerge: true, WaitsForNumbers: []int{}}},
		r.record().Progress.Criteria)
	assert.True(t, r.record().Progress.HeldByRewrite)

	assert.Contains(t, ChangeTables["session_messages"], hubslices.KindChatFeed, "the card of a line shows its state")

	assert.Equal(t, []watchmanElsewhere{}, r.record().Progress.Elsewhere, "none is a list, not null")
	group := db.SeedTestWorkbenchTarget(t, r.d, r.bench, sql.NullInt64{}, "Export pipeline")
	db.SeedTestWorkbenchTarget(t, r.d, r.bench, sql.NullInt64{Int64: group, Valid: true}, "Write the export")
	r.changed("terminal_session_targets", func() {
		exec(t, r.d, `INSERT INTO terminal_session_targets (session_id, target_id, first_at, last_at, status_at)
			VALUES (?, ?, '2026-12-09T11:00:00Z', '2026-12-09T11:00:00Z', '2026-12-09T11:00:00Z')`, r.session, group)
	})
	assert.Equal(t, []watchmanElsewhere{{TargetID: group, Title: "Export pipeline", OpenLeaves: 1}}, r.record().Progress.Elsewhere,
		"not clean: the goal has a task of its own")
}
