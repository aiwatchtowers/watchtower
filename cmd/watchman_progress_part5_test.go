package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/watchmangoal"
)

// TestWatchmanProgressJSON_CarriesPart5Fields: `watchman progress --json`
// carries what Part 5 of the plan (#3950) adds to the progress.
func TestWatchmanProgressJSON_CarriesPart5Fields(t *testing.T) {
	wb, _ := watchmanFixture(t)
	prev := watchmanProgressClock
	watchmanProgressClock = func() time.Time { return time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { watchmanProgressClock = prev })
	root, task := goalTarget(t, wb), plainTarget(t, wb)
	var path string
	d := openAgentsTestMain(t, &path)
	_, err := d.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, root, task)
	require.NoError(t, err)
	session, _ := armSession(t, wb, "claude", root, false)
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, agent_session_id, folder_path, target_id)
		VALUES (?, 'claude', 'Cache', 'part5-agent', '/tmp/acme', ?)`, wb, task)
	require.NoError(t, err)
	agent, err := res.LastInsertId()
	require.NoError(t, err)
	id, err := d.InsertSessionMessage(t.Context(), db.SessionMessage{WorkbenchID: wb, Kind: "message", Text: "run the tests",
		ToSessionID: sql.NullInt64{Int64: agent, Valid: true}, GoalTargetID: sql.NullInt64{Int64: root, Valid: true}})
	require.NoError(t, err)
	require.NoError(t, d.SetSessionMessageHold(t.Context(), id, "agent_busy"))
	_, err = d.Exec(`UPDATE session_messages SET created_at = '2026-12-10T08:50:00Z' WHERE id = ?`, id)
	require.NoError(t, err)

	// A line to the goal's own session is the progress's, not a task's.
	rootLine, err := d.InsertSessionMessage(t.Context(), db.SessionMessage{WorkbenchID: wb, Kind: "message", Text: "open the PR",
		ToSessionID: sql.NullInt64{Int64: session, Valid: true}, GoalTargetID: sql.NullInt64{Int64: root, Valid: true}})
	require.NoError(t, err)
	require.NoError(t, d.SetSessionMessageHold(t.Context(), rootLine, "agent_busy"))
	_, err = d.Exec(`UPDATE session_messages SET created_at = '2026-12-10T08:55:00Z' WHERE id = ?`, rootLine)
	require.NoError(t, err)

	var criterion int64
	require.NoError(t, d.QueryRow(`SELECT id FROM watchman_criteria WHERE target_id = ?`, root).Scan(&criterion))
	_, err = d.Exec(`INSERT INTO watchman_criterion_tasks (criterion_id, target_id) VALUES (?, ?)`, criterion, task)
	require.NoError(t, err)

	elsewhere := plainTarget(t, wb)
	_, err = d.Exec(`INSERT INTO terminal_session_targets (session_id, target_id, first_at, last_at, status_at)
		VALUES (?, ?, '2026-12-10T08:00:00Z', '2026-12-10T08:00:00Z', '2026-12-10T08:00:00Z')`, agent, elsewhere)
	require.NoError(t, err)

	out, err := progressCLI(t, "--workbench", strconv.FormatInt(wb, 10), "--session", strconv.FormatInt(session, 10), "--json")
	require.NoError(t, err, out)
	var r struct {
		Progress struct {
			Criteria      json.RawMessage              `json:"criteria"`
			HeldByRewrite *bool                        `json:"held_by_rewrite"`
			Items         []map[string]json.RawMessage `json:"items"`
			RootLine      json.RawMessage              `json:"root_line"`
			Elsewhere     []map[string]any             `json:"elsewhere"`
		} `json:"progress"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &r))
	require.Len(t, r.Progress.Elsewhere, 1)
	group := r.Progress.Elsewhere[0]
	assert.EqualValues(t, elsewhere, group["target_id"])
	assert.EqualValues(t, 1, group["open_leaves"])
	assert.Equal(t, false, group["clean"], "the goal has a task of its own")
	assert.NotEmpty(t, group["title"])
	require.Len(t, r.Progress.Items, 1)
	want, err := json.Marshal(map[string]any{"message_id": id, "session_id": agent, "state": "queued", "reason": "agent_busy", "queued_at": "2026-12-10T08:50:00Z"})
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(r.Progress.Items[0]["line"]))
	want, err = json.Marshal(map[string]any{"message_id": rootLine, "session_id": session, "state": "queued", "reason": "agent_busy", "queued_at": "2026-12-10T08:55:00Z"})
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(r.Progress.RootLine))
	for _, key := range []string{"now_since", "stalled", "long_call", "stalled_since", "restarted_at"} {
		assert.NotContains(t, r.Progress.Items[0], key)
	}

	want, err = json.Marshal([]map[string]any{{"id": criterion, "tasks": 1, "merged": 0, "waits_for": []int64{task},
		"uncheckable": false, "judged_after_merge": false}})
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(r.Progress.Criteria))
	require.NotNil(t, r.Progress.HeldByRewrite)
	assert.False(t, *r.Progress.HeldByRewrite)

	t.Run("a stalled session and a long call", progressCarriesTheLongCall)
}

func progressCarriesTheLongCall(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	root, task := plainTarget(t, fx.wb), plainTarget(t, fx.wb)
	lead, _ := armSession(t, fx.wb, "claude", root, false)
	_, err := fx.database.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, root, task)
	require.NoError(t, err)
	_, err = fx.database.Exec(`UPDATE terminal_sessions SET target_id = ?, agent_state = 'working' WHERE id = ?`, task, fx.session)
	require.NoError(t, err)
	fx.transcript(t, "conv-1", feedUser("u1", "go"), feedToolUse("a2", "toolu_b", "Bash", map[string]any{"command": "make lint"}))
	started := time.Date(2026, 10, 1, 10, 0, 9, 0, time.UTC) // feedToolUse's
	_, err = fx.database.Exec(`INSERT INTO watchman_long_calls (session_id, call_started_at, card_at) VALUES (?, ?, ?)`,
		fx.session, db.WatchmanLongCallTime(started), db.WatchmanLongCallTime(started.Add(2*time.Hour)))
	require.NoError(t, err)
	parked := started.Add(3 * time.Hour)
	require.NoError(t, fx.database.UpsertWatchmanStall(db.WatchmanStallRow{SessionID: fx.session, StoppedAt: started, ParkedAt: &parked}))
	// The restart that placed this session counts; a later one that failed
	// does not.
	restarted := started.Add(-time.Hour)
	for at, failed := range map[time.Time]int{restarted: 0, restarted.Add(time.Minute): 1} {
		_, err = fx.database.Exec(`INSERT INTO watchman_starts (target_id, cause, session_id, started_at, failed) VALUES (?, 'restart', ?, ?, ?)`,
			root, fx.session, at.Format(time.RFC3339), failed)
		require.NoError(t, err)
	}

	item := func() watchmangoal.TaskProgress {
		t.Helper()
		out, err := progressCLI(t, "--workbench", strconv.FormatInt(fx.wb, 10), "--session", strconv.FormatInt(lead, 10), "--json")
		require.NoError(t, err, out)
		assert.NotContains(t, out, "make lint")
		var r watchmanProgressJSON
		require.NoError(t, json.Unmarshal([]byte(out), &r))
		require.Len(t, r.Progress.Items, 1)
		return r.Progress.Items[0]
	}
	var runs map[int64]time.Time
	var hostErr error
	prev := watchmanProgressRuns
	watchmanProgressRuns = func(context.Context, *config.Config) (map[int64]time.Time, error) { return runs, hostErr }
	t.Cleanup(func() { watchmanProgressRuns = prev })

	// A call no live run has open is a dead agent's: the parked stall stands.
	setState := func(state string) {
		t.Helper()
		_, err := fx.database.Exec(`UPDATE terminal_sessions SET agent_state = ? WHERE id = ?`, state, fx.session)
		require.NoError(t, err)
	}
	setState("waiting")
	for what, set := range map[string]func(){
		"no run":                  func() { runs, hostErr = map[int64]time.Time{}, nil },
		"a later run":             func() { runs, hostErr = map[int64]time.Time{fx.session: started.Add(time.Minute)}, nil },
		"the host did not answer": func() { runs, hostErr = nil, errors.New("host down") },
	} {
		set()
		it := item()
		assert.True(t, it.Stalled, what)
		assert.True(t, it.NowSince.IsZero(), what)
		assert.True(t, it.StalledSince.Equal(started), "%s: %v", what, it.StalledSince)
		assert.True(t, it.RestartedAt.Equal(restarted), "%s: %v", what, it.RestartedAt)
	}
	runs, hostErr = map[int64]time.Time{fx.session: started.Add(-time.Minute)}, nil
	assert.False(t, item().Stalled, "its own call")
	setState("working")

	it := item()
	assert.True(t, it.NowSince.Equal(started), "%v", it.NowSince)
	assert.False(t, it.Stalled, "parked once, works again")
	assert.True(t, it.LongCall)
	assert.True(t, it.StalledSince.IsZero(), "a task that works has neither")
	assert.True(t, it.RestartedAt.IsZero())

	fx.transcript(t, "conv-1", feedUser("u1", "go"))
	_, err = fx.database.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting' WHERE id = ?`, fx.session)
	require.NoError(t, err)
	it = item()
	assert.True(t, it.Stalled)
	assert.True(t, it.NowSince.IsZero())
	assert.False(t, it.LongCall)
}
