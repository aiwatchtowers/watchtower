package db

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func linkRow(t *testing.T, d *DB, sessionID, targetID int64) (firstAt, lastAt string) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT first_at, last_at FROM terminal_session_targets
		WHERE session_id = ? AND target_id = ?`, sessionID, targetID).Scan(&firstAt, &lastAt))
	return firstAt, lastAt
}

func countRows(t *testing.T, d *DB, q string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(q, args...).Scan(&n))
	return n
}

func TestMigration00101_DownUpKeepsOtherRows(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "session-report-cycle.db"))
	require.NoError(t, err)
	defer d.Close()
	pid := newTestWorkbench(t, d)
	target := insertWorkbenchTargetRow(t, d, pid, "feature")
	sid := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	require.NoError(t, d.LinkSessionTarget(sid, target))
	require.NoError(t, d.UpsertPRState(PRState{WorkbenchID: pid, FolderID: homeFolderID(t, d, pid), Ref: "pr:7", State: "open", CheckedAt: "2026-10-03T10:00:00Z"}))

	// DownTo(100), not a bare Down: a later migration can move the tip past 00101.
	require.NoError(t, gooseDownTo(d.DB, "migrations", 100))
	cols := columnNames(t, d.DB, "terminal_sessions")
	for _, c := range []string{"finished_at", "finish_summary", "agent_failed_at", "agent_error"} {
		assert.False(t, cols[c], "Down kept %s", c)
	}
	for _, table := range []string{"terminal_session_targets", "workbench_pr_states"} {
		assert.Zero(t, countRows(t, d, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table),
			"Down kept %s", table)
	}
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM terminal_sessions WHERE id = ?`, sid))
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM targets WHERE id = ?`, target))

	require.NoError(t, gooseUp(d.DB, "migrations"))
	cols = columnNames(t, d.DB, "terminal_sessions")
	for _, c := range []string{"finished_at", "finish_summary", "agent_failed_at", "agent_error"} {
		assert.True(t, cols[c], "re-Up did not restore %s", c)
	}
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM terminal_sessions WHERE id = ?`, sid))
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM projects WHERE id = ?`, pid))
	require.NoError(t, d.LinkSessionTarget(sid, target))
}

func TestLinkSessionTarget_KeepsFirstAtMovesLastAt(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	target := insertWorkbenchTargetRow(t, d, pid, "feature")
	sid := newAgentStateRow(t, d, pid, "claude", agentStateUUID)

	require.NoError(t, d.LinkSessionTarget(sid, target))
	// Backdate the row so the second link's now is visibly later.
	_, err := d.Exec(`UPDATE terminal_session_targets SET first_at = '2026-01-01T00:00:00Z', last_at = '2026-01-01T00:00:00Z'`)
	require.NoError(t, err)
	require.NoError(t, d.LinkSessionTarget(sid, target))

	first, last := linkRow(t, d, sid, target)
	assert.Equal(t, "2026-01-01T00:00:00Z", first, "a second link keeps first_at")
	assert.Greater(t, last, first, "a second link moves last_at")
	_, err = time.Parse(time.RFC3339, last)
	assert.NoError(t, err, "last_at is UTC ISO-8601 seconds")
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM terminal_session_targets`))

	ids, err := d.SessionLinkedTargets(sid)
	require.NoError(t, err)
	assert.Equal(t, []int64{target}, ids)
	ids, err = d.SessionLinkedTargets(sid + 100)
	require.NoError(t, err)
	assert.Empty(t, ids)
}

func TestSessionTargetLinks_Cascades(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	t1 := insertWorkbenchTargetRow(t, d, pid, "one")
	t2 := insertWorkbenchTargetRow(t, d, pid, "two")
	s1 := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	s2 := newAgentStateRow(t, d, pid, "claude", "1b6c1f7e-3c2a-4d5e-9f10-2a3b4c5d6e7f")
	for _, s := range []int64{s1, s2} {
		for _, tg := range []int64{t1, t2} {
			require.NoError(t, d.LinkSessionTarget(s, tg))
		}
	}

	_, err := d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, s1)
	require.NoError(t, err)
	assert.Zero(t, countRows(t, d, `SELECT COUNT(*) FROM terminal_session_targets WHERE session_id = ?`, s1))
	_, err = d.Exec(`DELETE FROM targets WHERE id = ?`, t1)
	require.NoError(t, err)
	assert.Zero(t, countRows(t, d, `SELECT COUNT(*) FROM terminal_session_targets WHERE target_id = ?`, t1))

	ids, err := d.SessionLinkedTargets(s2)
	require.NoError(t, err)
	assert.Equal(t, []int64{t2}, ids)
}

func TestPRStates_UpsertAndRead(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	other := newTestWorkbench(t, d)
	home := homeFolderID(t, d, pid)
	hub := addTestFolder(t, d, pid, "/tmp/code/hub", "hub", 1)
	open := PRState{WorkbenchID: pid, FolderID: home, Ref: "pr:7", State: "open", PRNumber: sql.NullInt64{Int64: 7, Valid: true},
		Title: "Add login", Additions: sql.NullInt64{Int64: 12, Valid: true}, Deletions: sql.NullInt64{Int64: 3, Valid: true},
		CheckedAt: "2026-10-03T10:00:00Z"}
	require.NoError(t, d.UpsertPRState(open))
	require.NoError(t, d.UpsertPRState(PRState{WorkbenchID: pid, FolderID: home, Ref: "branch:feature/x", State: "none", CheckedAt: "2026-10-03T10:00:00Z"}))
	require.NoError(t, d.UpsertPRState(PRState{WorkbenchID: other, FolderID: homeFolderID(t, d, other), Ref: "pr:7", State: "closed", CheckedAt: "2026-10-03T10:00:00Z"}))
	require.NoError(t, d.UpsertPRState(PRState{WorkbenchID: pid, FolderID: hub, Ref: "pr:7", State: "closed", CheckedAt: "2026-10-03T10:00:00Z"}))

	merged := open
	merged.State, merged.MergedAt, merged.CheckedAt = "merged", "2026-10-03T11:00:00Z", "2026-10-03T11:05:00Z"
	require.NoError(t, d.UpsertPRState(merged))

	got, err := d.PRStates(pid, home)
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, merged, got["pr:7"], "an upsert replaces the row")
	assert.Equal(t, "none", got["branch:feature/x"].State)
	assert.False(t, got["branch:feature/x"].PRNumber.Valid)
	hubStates, err := d.PRStates(pid, hub)
	require.NoError(t, err)
	assert.Equal(t, "closed", hubStates["pr:7"].State, "another folder's ref is its own row")

	none, err := d.PRStates(pid+100, home)
	require.NoError(t, err)
	assert.Empty(t, none)
}

func TestPRStates_CheckRejectsUnknownState(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	home := homeFolderID(t, d, pid)
	assert.Error(t, d.UpsertPRState(PRState{WorkbenchID: pid, FolderID: home, Ref: "pr:1", State: "draft", CheckedAt: "2026-10-03T10:00:00Z"}))
	for _, s := range []string{"merged", "open", "closed", "none", "unknown"} {
		assert.NoError(t, d.UpsertPRState(PRState{WorkbenchID: pid, FolderID: home, Ref: "pr:1", State: s, CheckedAt: "2026-10-03T10:00:00Z"}), s)
	}
}

func TestFinishTerminalSession_StoresBoth(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	sid := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	at := time.Date(2026, 10, 3, 12, 34, 56, 789_000_000, time.FixedZone("UTC+3", 3*3600))

	require.NoError(t, d.FinishTerminalSession(sid, "first", at))
	require.NoError(t, d.FinishTerminalSession(sid, "Shipped the login fix.", at.Add(time.Second)))
	finished, summary := finishColumns(t, d, sid)
	assert.Equal(t, "2026-10-03T09:34:57.789Z", finished.String, "agent_state_at format, UTC")
	assert.Equal(t, "Shipped the login fix.", summary, "the newest summary wins")

	assert.ErrorIs(t, d.FinishTerminalSession(sid+100, "x", at), ErrTerminalSessionNotFound)
}

func finishColumns(t *testing.T, d *DB, sid int64) (sql.NullString, string) {
	t.Helper()
	var finished sql.NullString
	var summary string
	require.NoError(t, d.QueryRow(`SELECT finished_at, finish_summary FROM terminal_sessions WHERE id = ?`, sid).
		Scan(&finished, &summary))
	return finished, summary
}

func failureColumns(t *testing.T, d *DB, sid int64) (failedAt sql.NullString, agentError, stateAt string) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT agent_failed_at, agent_error, agent_state_at FROM terminal_sessions WHERE id = ?`, sid).
		Scan(&failedAt, &agentError, &stateAt))
	return failedAt, agentError, stateAt
}

// PROJ-11 (amended 2026-10-03): a `working` write clears finished_at and the
// error in the same statement and keeps the summary; waiting and approval
// keep finished_at.
func TestProj11_WorkingClearsFinishedAndError(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	sid := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	t0 := time.Now().UTC().Truncate(time.Millisecond)

	require.NoError(t, d.FinishTerminalSession(sid, "Done.", t0))
	for i, state := range []string{"waiting", "approval"} {
		ok, err := d.SetTerminalAgentState(sid, pid, agentStateUUID, state, t0.Add(time.Duration(i+1)*time.Second), "", nil, false, AgentOrder{})
		require.NoError(t, err)
		require.True(t, ok, state)
		finished, _ := finishColumns(t, d, sid)
		assert.True(t, finished.Valid, "%s cleared finished_at", state)
	}
	ok, err := d.SetTerminalAgentState(sid, pid, agentStateUUID, "waiting", t0.Add(3*time.Second), "",
		&AgentFailure{Error: "rate_limit"}, false, AgentOrder{})
	require.NoError(t, err)
	require.True(t, ok)

	ok, err = d.SetTerminalAgentState(sid, pid, agentStateUUID, "working", t0.Add(4*time.Second), "", nil, false, AgentOrder{})
	require.NoError(t, err)
	require.True(t, ok)
	finished, summary := finishColumns(t, d, sid)
	assert.False(t, finished.Valid, "working kept finished_at")
	assert.Equal(t, "Done.", summary, "working kept the previous summary")
	failedAt, agentError, _ := failureColumns(t, d, sid)
	assert.False(t, failedAt.Valid, "working kept agent_failed_at")
	assert.Empty(t, agentError)

	// A subagent's PostToolUse (working only out of approval) clears it too.
	require.NoError(t, d.FinishTerminalSession(sid, "Again.", t0.Add(5*time.Second)))
	_, err = d.SetTerminalAgentState(sid, pid, agentStateUUID, "approval", t0.Add(6*time.Second), "", nil, false, AgentOrder{})
	require.NoError(t, err)
	ok, err = d.SetTerminalAgentState(sid, pid, agentStateUUID, "working", t0.Add(7*time.Second), "approval", nil, false, AgentOrder{})
	require.NoError(t, err)
	require.True(t, ok)
	finished, _ = finishColumns(t, d, sid)
	assert.False(t, finished.Valid, "working out of approval kept finished_at")
}

// PROJ-11: a prompt's `working` over a stored `working` still clears
// finished_at — after an Esc interrupt (no hook) the turn that called
// finish_session never reported its end, and the new prompt must not leave
// the new work Finished. With finished_at NULL it stays a repeat, and an
// older event still clears nothing.
func TestProj11_WorkingOverWorkingClearsFinished(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	sid := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	ok, err := d.SetTerminalAgentState(sid, pid, agentStateUUID, "working", t0, "", nil, false, AgentOrder{})
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, d.FinishTerminalSession(sid, "Done.", t0.Add(time.Second)))

	ok, err = d.SetTerminalAgentState(sid, pid, agentStateUUID, "working", t0.Add(-time.Second), "", nil, true, AgentOrder{})
	require.NoError(t, err)
	assert.False(t, ok, "an older working wrote")
	finished, _ := finishColumns(t, d, sid)
	assert.True(t, finished.Valid, "an older working cleared finished_at")

	ok, err = d.SetTerminalAgentState(sid, pid, agentStateUUID, "working", t0.Add(2*time.Second), "", nil, true, AgentOrder{})
	require.NoError(t, err)
	require.True(t, ok, "a prompt's working over a finished working did not land")
	finished, summary := finishColumns(t, d, sid)
	assert.False(t, finished.Valid, "working over working kept finished_at")
	assert.Equal(t, "Done.", summary, "working over working dropped the summary")
	_, _, stateAt := failureColumns(t, d, sid)
	assert.Equal(t, t0.Add(2*time.Second).Format(agentStateAtLayout), stateAt)

	ok, err = d.SetTerminalAgentState(sid, pid, agentStateUUID, "working", t0.Add(3*time.Second), "", nil, true, AgentOrder{})
	require.NoError(t, err)
	assert.False(t, ok, "a plain working repeat wrote")
	_, _, afterAt := failureColumns(t, d, sid)
	assert.Equal(t, stateAt, afterAt, "a plain working repeat moved the time")
}

// PROJ-11: a tool run's `working` over a stored `working` never clears
// finished_at — it is the finish_session turn itself (its own PostToolUse).
func TestProj11_ToolRunWorkingOverWorkingKeepsFinished(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	sid := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	ok, err := d.SetTerminalAgentState(sid, pid, agentStateUUID, "working", t0, "", nil, true, AgentOrder{})
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, d.FinishTerminalSession(sid, "Done.", t0.Add(time.Second)))

	ok, err = d.SetTerminalAgentState(sid, pid, agentStateUUID, "working", t0.Add(2*time.Second), "", nil, false, AgentOrder{})
	require.NoError(t, err)
	assert.False(t, ok, "a tool run's working over working wrote")
	finished, summary := finishColumns(t, d, sid)
	assert.True(t, finished.Valid, "a tool run's working over working cleared finished_at")
	assert.Equal(t, "Done.", summary)
}

// PROJ-11: a tool run's `working` that changes the state — out of waiting
// (a turn the agent started itself after Stop) or out of approval — is a new
// turn and clears finished_at.
func TestProj11_ToolRunOutOfWaitingClearsFinished(t *testing.T) {
	for _, from := range []string{"waiting", "approval"} {
		d := openTestDB(t)
		pid := newTestWorkbench(t, d)
		sid := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
		t0 := time.Now().UTC().Truncate(time.Millisecond)
		ok, err := d.SetTerminalAgentState(sid, pid, agentStateUUID, "working", t0, "", nil, true, AgentOrder{})
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, d.FinishTerminalSession(sid, "Done.", t0.Add(time.Second)))
		ok, err = d.SetTerminalAgentState(sid, pid, agentStateUUID, from, t0.Add(2*time.Second), "", nil, false, AgentOrder{})
		require.NoError(t, err)
		require.True(t, ok, from)

		ok, err = d.SetTerminalAgentState(sid, pid, agentStateUUID, "working", t0.Add(3*time.Second), "", nil, false, AgentOrder{})
		require.NoError(t, err)
		require.True(t, ok, "a tool run out of %s did not land", from)
		finished, summary := finishColumns(t, d, sid)
		assert.False(t, finished.Valid, "a tool run out of %s kept finished_at", from)
		assert.Equal(t, "Done.", summary, from)
	}
}

// PROJ-11, board #988 (ask #525): a tool start's `working`
// (AgentOrder.NotOverApproval) lands out of `waiting` and out of the run
// mark (a stamp, no state), and never over `approval`.
func TestProj11_ToolStartNeverOverwritesApproval(t *testing.T) {
	for _, tc := range []struct {
		from  string
		lands bool
	}{{"waiting", true}, {"", true}, {"approval", false}} {
		d := openTestDB(t)
		pid := newTestWorkbench(t, d)
		sid := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
		t0 := time.Now().UTC().Truncate(time.Millisecond)
		if tc.from == "" {
			_, err := d.MarkTerminalAgentRun(sid, pid, agentStateUUID, t0, "")
			require.NoError(t, err)
		} else {
			ok, err := d.SetTerminalAgentState(sid, pid, agentStateUUID, tc.from, t0, "", nil, false, AgentOrder{})
			require.NoError(t, err)
			require.True(t, ok)
		}
		ok, err := d.SetTerminalAgentState(sid, pid, agentStateUUID, "working", t0.Add(time.Second), "", nil, false,
			AgentOrder{ToolRun: true, NotOverApproval: true})
		require.NoError(t, err)
		assert.Equal(t, tc.lands, ok, "from %q", tc.from)
		s, err := d.GetTerminalSession(sid)
		require.NoError(t, err)
		want := "working"
		if !tc.lands {
			want = tc.from
		}
		assert.Equal(t, want, s.AgentState.String, "from %q", tc.from)
	}
}

// An older working event, refused by the time guard, clears nothing.
func TestSetTerminalAgentState_RefusedWorkingKeepsFinished(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	sid := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	ok, err := d.SetTerminalAgentState(sid, pid, agentStateUUID, "waiting", t0, "", &AgentFailure{Error: "rate_limit"}, false, AgentOrder{})
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, d.FinishTerminalSession(sid, "Done.", t0))

	ok, err = d.SetTerminalAgentState(sid, pid, agentStateUUID, "working", t0.Add(-time.Second), "", nil, false, AgentOrder{})
	require.NoError(t, err)
	assert.False(t, ok)
	finished, _ := finishColumns(t, d, sid)
	assert.True(t, finished.Valid, "a refused working write cleared finished_at")
	failedAt, agentError, _ := failureColumns(t, d, sid)
	assert.True(t, failedAt.Valid, "a refused working write cleared the error")
	assert.Equal(t, "rate_limit", agentError)
}

// PROJ-11 (amended 2026-10-03), db half: a StopFailure stores waiting plus
// agent_failed_at = agent_state_at and the error, whether the stored state
// was working or a plain waiting. A later plain waiting (idle_prompt, the
// Stop hook) keeps the error; a StopFailure with another error replaces it
// at its own time; a real state change (working, approval) clears it. The
// hook half (payload field, clipping) is in cmd.
func TestProj11_StopFailureRecordsErrorOtherWritesClearIt(t *testing.T) {
	for _, tc := range []struct {
		from, next string
		kept       bool
	}{
		{"working", "waiting", true},
		{"waiting", "waiting", true},
		{"working", "approval", false},
		{"waiting", "approval", false},
		{"waiting", "working", false},
	} {
		d := openTestDB(t)
		pid := newTestWorkbench(t, d)
		sid := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
		t0 := time.Now().UTC().Truncate(time.Millisecond)
		ok, err := d.SetTerminalAgentState(sid, pid, agentStateUUID, tc.from, t0, "", nil, false, AgentOrder{})
		require.NoError(t, err)
		require.True(t, ok)

		ok, err = d.SetTerminalAgentState(sid, pid, agentStateUUID, "waiting", t0.Add(time.Second), "",
			&AgentFailure{Error: "rate_limit"}, false, AgentOrder{})
		require.NoError(t, err)
		require.True(t, ok, "StopFailure from %s did not land", tc.from)
		failedAt, agentError, stateAt := failureColumns(t, d, sid)
		assert.Equal(t, stateAt, failedAt.String, "from %s: agent_failed_at = agent_state_at", tc.from)
		assert.Equal(t, "rate_limit", agentError)
		s, err := d.GetTerminalSession(sid)
		require.NoError(t, err)
		require.NotNil(t, s.AgentFailure)
		assert.Equal(t, AgentFailure{At: stateAt, Error: "rate_limit"}, *s.AgentFailure)

		// A repeated StopFailure is a repeat: the transition time is kept.
		ok, err = d.SetTerminalAgentState(sid, pid, agentStateUUID, "waiting", t0.Add(2*time.Second), "",
			&AgentFailure{Error: "rate_limit"}, false, AgentOrder{})
		require.NoError(t, err)
		assert.False(t, ok, "a repeated StopFailure wrote")

		// A StopFailure with another error replaces it and stamps its own
		// time, unless it is older than the stored state.
		ok, err = d.SetTerminalAgentState(sid, pid, agentStateUUID, "waiting", t0.Add(500*time.Millisecond), "",
			&AgentFailure{Error: "overloaded"}, false, AgentOrder{})
		require.NoError(t, err)
		assert.False(t, ok, "an older StopFailure with another error wrote")
		_, agentError, _ = failureColumns(t, d, sid)
		assert.Equal(t, "rate_limit", agentError, "an older StopFailure replaced the error")
		ok, err = d.SetTerminalAgentState(sid, pid, agentStateUUID, "waiting", t0.Add(2500*time.Millisecond), "",
			&AgentFailure{Error: "overloaded"}, false, AgentOrder{})
		require.NoError(t, err)
		require.True(t, ok, "a StopFailure with another error did not land")
		failedAt, agentError, newAt := failureColumns(t, d, sid)
		assert.Equal(t, t0.Add(2500*time.Millisecond).Format(agentStateAtLayout), newAt,
			"another error kept the first failure's time")
		assert.Equal(t, newAt, failedAt.String, "another error: agent_failed_at = agent_state_at")
		assert.Equal(t, "overloaded", agentError)
		stateAt = newAt

		ok, err = d.SetTerminalAgentState(sid, pid, agentStateUUID, tc.next, t0.Add(3*time.Second), "", nil, false, AgentOrder{})
		require.NoError(t, err)
		assert.Equal(t, !tc.kept, ok, "%s after a StopFailure: written", tc.next)
		failedAt, agentError, afterAt := failureColumns(t, d, sid)
		s, err = d.GetTerminalSession(sid)
		require.NoError(t, err)
		if tc.kept {
			assert.Equal(t, stateAt, afterAt, "a plain %s moved the failed state's time", tc.next)
			assert.Equal(t, stateAt, failedAt.String, "a plain %s cleared agent_failed_at", tc.next)
			assert.Equal(t, "overloaded", agentError, "a plain %s cleared agent_error", tc.next)
			assert.NotNil(t, s.AgentFailure)
			continue
		}
		assert.False(t, failedAt.Valid, "%s kept agent_failed_at", tc.next)
		assert.Empty(t, agentError, "%s kept agent_error", tc.next)
		assert.Nil(t, s.AgentFailure)
	}
}

// A new run (SessionStart) starts with no error either, marked or cleared.
func TestClearTerminalAgentState_ClearsTheError(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	sid := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	for i, start := range []func() (bool, error){
		func() (bool, error) { return d.ClearTerminalAgentState(sid, pid, agentStateUUID) },
		func() (bool, error) { return d.MarkTerminalAgentRun(sid, pid, agentStateUUID, t0.Add(time.Hour), "") },
	} {
		at := t0.Add(time.Duration(i) * time.Minute)
		_, err := d.SetTerminalAgentState(sid, pid, agentStateUUID, "waiting", at, "", &AgentFailure{Error: "rate_limit"}, false, AgentOrder{})
		require.NoError(t, err)
		ok, err := start()
		require.NoError(t, err)
		require.True(t, ok)
		var failedAt sql.NullString
		var agentError string
		require.NoError(t, d.QueryRow(`SELECT agent_failed_at, agent_error FROM terminal_sessions WHERE id = ?`, sid).
			Scan(&failedAt, &agentError))
		assert.False(t, failedAt.Valid)
		assert.Empty(t, agentError)
	}
}

func TestSessionLinkedTargetsTxReadsInsideTheTransaction(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	sid := newTestSession(t, d, pid)
	tid := insertWorkbenchTargetRow(t, d, pid, "board item")
	require.NoError(t, d.LinkSessionTarget(sid, tid))
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		ids, err := d.SessionLinkedTargetsTx(tx, sid)
		require.NoError(t, err)
		assert.Equal(t, []int64{tid}, ids)
		return nil
	}))
}

var sessionUUIDCounter atomic.Int64

// nextSessionUUID is a distinct claude_session_id for each seeded session.
func nextSessionUUID() string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", sessionUUIDCounter.Add(1))
}

func setStatusAt(t *testing.T, d *DB, sid, tid int64, at any) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO terminal_session_targets (session_id, target_id, first_at, last_at, status_at)
		VALUES (?, ?, '2026-10-01T10:00:00Z', '2026-10-01T10:00:00Z', ?)
		ON CONFLICT (session_id, target_id) DO UPDATE SET status_at = excluded.status_at`, sid, tid, at)
	require.NoError(t, err)
}

func TestSessionLeafOwners_LatestStatusWinsTieHigherID(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "owners.db"))
	require.NoError(t, err)
	defer d.Close()
	pid := newTestWorkbench(t, d)
	leafA := insertWorkbenchTargetRow(t, d, pid, "a")
	leafB := insertWorkbenchTargetRow(t, d, pid, "b")
	s1 := newAgentStateRow(t, d, pid, "claude", nextSessionUUID())
	s2 := newAgentStateRow(t, d, pid, "claude", nextSessionUUID())
	setStatusAt(t, d, s1, leafA, "2026-10-01T10:00:00Z")
	setStatusAt(t, d, s2, leafA, "2026-10-01T11:00:00Z")
	s3 := newAgentStateRow(t, d, pid, "claude", nextSessionUUID())
	s4 := newAgentStateRow(t, d, pid, "codex", nextSessionUUID())
	setStatusAt(t, d, s3, leafB, "2026-10-01T12:00:00Z")
	setStatusAt(t, d, s4, leafB, "2026-10-01T12:00:00Z")
	got, err := d.SessionLeafOwners(pid)
	require.NoError(t, err)
	assert.Equal(t, map[int64]LeafStamp{
		leafA: {SessionID: s2, At: "2026-10-01T11:00:00Z"},
		leafB: {SessionID: s4, At: "2026-10-01T12:00:00Z"},
	}, got)
}

func TestSessionLeafOwners_NullStatusAtGivesNothing(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "owners-null.db"))
	require.NoError(t, err)
	defer d.Close()
	pid := newTestWorkbench(t, d)
	leaf := insertWorkbenchTargetRow(t, d, pid, "a")
	s := newAgentStateRow(t, d, pid, "claude", nextSessionUUID())
	require.NoError(t, d.LinkSessionTarget(s, leaf))
	got, err := d.SessionLeafOwners(pid)
	require.NoError(t, err)
	assert.NotContains(t, got, leaf)
}

func TestSessionLeafOwners_IgnoresShellAndOtherWorkbench(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "owners-scope.db"))
	require.NoError(t, err)
	defer d.Close()
	pid := newTestWorkbench(t, d)
	other := newTestWorkbench(t, d)
	leaf := insertWorkbenchTargetRow(t, d, pid, "a")
	shell := newAgentStateRow(t, d, pid, "shell", nil)
	foreign := newAgentStateRow(t, d, other, "claude", nextSessionUUID())
	setStatusAt(t, d, shell, leaf, "2026-10-01T10:00:00Z")
	setStatusAt(t, d, foreign, leaf, "2026-10-01T11:00:00Z")
	got, err := d.SessionLeafOwners(pid)
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestMigration00167_BackfillsStatusAtFromLastAt(t *testing.T) {
	t.Parallel()
	raw, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	require.NoError(t, gooseUpTo(raw, "migrations", 166))
	for _, q := range []string{
		`INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/tmp/acme')`,
		`INSERT INTO targets (id, text, level, custom_label, period_start, period_end, source_type, project_id)
			VALUES (1, 't', 'custom', 'project', '2026-09-29', '2026-09-29', 'chat', 1)`,
		`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path) VALUES (1, 1, 'shell', 's', '/tmp/acme')`,
		`INSERT INTO terminal_session_targets (session_id, target_id, first_at, last_at)
			VALUES (1, 1, '2026-10-01T09:00:00Z', '2026-10-02T09:00:00Z')`,
	} {
		_, err := raw.Exec(q)
		require.NoError(t, err, q)
	}
	require.NoError(t, gooseUpTo(raw, "migrations", 167))
	var statusAt, lastAt string
	require.NoError(t, raw.QueryRow(`SELECT status_at, last_at FROM terminal_session_targets`).Scan(&statusAt, &lastAt))
	assert.Equal(t, lastAt, statusAt)
}

func boundAt(t *testing.T, d *DB, sid int64) sql.NullString {
	t.Helper()
	var v sql.NullString
	require.NoError(t, d.QueryRow(`SELECT target_bound_at FROM terminal_sessions WHERE id = ?`, sid).Scan(&v))
	return v
}

// TestSetSessionTarget_OneTransaction: the target_id write and the target's
// link are one transaction; a failing link insert leaves target_id unchanged.
func TestSetSessionTarget_OneTransaction(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "set-target-tx.db"))
	require.NoError(t, err)
	defer d.Close()
	pid := newTestWorkbench(t, d)
	target := insertWorkbenchTargetRow(t, d, pid, "t")
	s := newAgentStateRow(t, d, pid, "claude", nextSessionUUID())
	_, err = d.Exec(`CREATE TRIGGER block_link BEFORE INSERT ON terminal_session_targets
		BEGIN SELECT RAISE(ABORT, 'blocked'); END`)
	require.NoError(t, err)
	require.Error(t, d.SetSessionTarget(s, nullID(target)))
	var tid sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT target_id FROM terminal_sessions WHERE id = ?`, s).Scan(&tid))
	assert.False(t, tid.Valid, "target_id must be unchanged")
	assert.False(t, boundAt(t, d, s).Valid, "target_bound_at must be unchanged")
}

// TestSetSessionTarget_WritesBindingStampAndOneLink: binding a group links the
// group only (no per-leaf rows) and stamps the session's target_bound_at.
func TestSetSessionTarget_WritesBindingStampAndOneLink(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "set-target-one.db"))
	require.NoError(t, err)
	defer d.Close()
	pid := newTestWorkbench(t, d)
	group := insertWorkbenchTargetRow(t, d, pid, "group")
	_ = SeedTestWorkbenchTarget(t, d, pid, nullID(group), "leaf one")
	_ = SeedTestWorkbenchTarget(t, d, pid, nullID(group), "leaf two")
	s := newAgentStateRow(t, d, pid, "claude", nextSessionUUID())
	require.NoError(t, d.SetSessionTarget(s, nullID(group)))
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM terminal_session_targets WHERE session_id = ?`, s))
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM terminal_session_targets
		WHERE session_id = ? AND target_id = ? AND status_at IS NOT NULL`, s, group))
	at := boundAt(t, d, s)
	require.True(t, at.Valid)
	_, perr := time.Parse(time.RFC3339, at.String)
	assert.NoError(t, perr)
}

func TestSetSessionTarget_ClearKeepsLinks(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "set-target-clear.db"))
	require.NoError(t, err)
	defer d.Close()
	pid := newTestWorkbench(t, d)
	target := insertWorkbenchTargetRow(t, d, pid, "t")
	s := newAgentStateRow(t, d, pid, "claude", nextSessionUUID())
	require.NoError(t, d.SetSessionTarget(s, nullID(target)))
	require.NoError(t, d.SetSessionTarget(s, sql.NullInt64{}))
	var tid sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT target_id FROM terminal_sessions WHERE id = ?`, s).Scan(&tid))
	assert.False(t, tid.Valid)
	assert.False(t, boundAt(t, d, s).Valid, "clearing clears the binding stamp")
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM terminal_session_targets WHERE session_id = ?`, s))
}

// TestSessionBindings_StampIsBoundAtElseCreatedAt: a session bound after
// launch carries target_bound_at; a launch target carries created_at; unbound,
// shell and foreign sessions are left out.
func TestSessionBindings_StampIsBoundAtElseCreatedAt(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "bindings.db"))
	require.NoError(t, err)
	defer d.Close()
	pid := newTestWorkbench(t, d)
	other := newTestWorkbench(t, d)
	a := insertWorkbenchTargetRow(t, d, pid, "a")
	b := insertWorkbenchTargetRow(t, d, pid, "b")
	f := insertWorkbenchTargetRow(t, d, other, "f")
	launched := newAgentStateRow(t, d, pid, "claude", nextSessionUUID())
	rebound := newAgentStateRow(t, d, pid, "codex", nextSessionUUID())
	_ = newAgentStateRow(t, d, pid, "claude", nextSessionUUID()) // unbound
	shell := newAgentStateRow(t, d, pid, "shell", nil)
	foreign := newAgentStateRow(t, d, other, "claude", nextSessionUUID())
	_, err = d.Exec(`UPDATE terminal_sessions SET target_id = ?, created_at = '2026-10-01T08:00:00Z' WHERE id = ?`, a, launched)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE terminal_sessions SET target_id = ?, created_at = '2026-10-01T08:00:00Z',
		target_bound_at = '2026-10-02T09:00:00Z' WHERE id = ?`, b, rebound)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id IN (?, ?)`, a, shell, foreign)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, f, foreign)
	require.NoError(t, err)
	got, err := d.SessionBindings(pid)
	require.NoError(t, err)
	assert.Equal(t, []SessionBinding{
		{SessionID: launched, TargetID: a, At: "2026-10-01T08:00:00Z"},
		{SessionID: rebound, TargetID: b, At: "2026-10-02T09:00:00Z"},
	}, got)
}

func TestMigration00168_AddsTargetBoundAt(t *testing.T) {
	t.Parallel()
	raw, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	require.NoError(t, gooseUpTo(raw, "migrations", 168))
	_, err = raw.Exec(`SELECT target_bound_at FROM terminal_sessions`)
	require.NoError(t, err)
}

func sessionTitle(t *testing.T, d *DB, id int64) (string, string) {
	t.Helper()
	var title, source string
	require.NoError(t, d.QueryRow(`SELECT title, title_source FROM terminal_sessions WHERE id = ?`, id).
		Scan(&title, &source))
	return title, source
}

// TestSetSessionTarget_NamesAnAutoTitledSessionAfterTheTarget (board #2464):
// a session started without a target and bound later takes the title a start
// with that target gives it; the title stays automatic, so a rebind follows
// the new target, and clearing the binding leaves the title for now.
func TestSetSessionTarget_NamesAnAutoTitledSessionAfterTheTarget(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "set-target-title.db"))
	require.NoError(t, err)
	defer d.Close()
	pid := newTestWorkbench(t, d)
	first := insertWorkbenchTargetRow(t, d, pid, "  Fix the login redirect ")
	second := insertWorkbenchTargetRow(t, d, pid, "Ship the importer")
	s := newAgentStateRow(t, d, pid, "claude", nextSessionUUID())
	_, err = d.Exec(`UPDATE terminal_sessions SET title = 'New session · 22:38', title_source = 'auto' WHERE id = ?`, s)
	require.NoError(t, err)

	require.NoError(t, d.SetSessionTarget(s, nullID(first)))
	title, source := sessionTitle(t, d, s)
	assert.Equal(t, "Fix the login redirect", title)
	assert.Equal(t, "auto", source)

	require.NoError(t, d.SetSessionTarget(s, nullID(second)))
	title, _ = sessionTitle(t, d, s)
	assert.Equal(t, "Ship the importer", title, "a rebind follows the new target")

	require.NoError(t, d.SetSessionTarget(s, sql.NullInt64{}))
	title, source = sessionTitle(t, d, s)
	assert.Equal(t, "Ship the importer", title, "clearing the binding leaves the title")
	assert.Equal(t, "auto", source)
}

// TestSetSessionTarget_RenamesOnlyADerivedName (board #2464): a binding
// replaces an AI title (stored back as 'auto') and never an owner rename or
// an explicit start title stored as 'auto' (`--title`, the setup session, an
// automation run's).
func TestSetSessionTarget_RenamesOnlyADerivedName(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "set-target-keep.db"))
	require.NoError(t, err)
	defer d.Close()
	pid := newTestWorkbench(t, d)
	target := insertWorkbenchTargetRow(t, d, pid, "Fix the login redirect")
	cases := []struct{ title, source, wantTitle, wantSource string }{
		{"Login work", "ai", "Fix the login redirect", "auto"},
		{"New session · 22:38", "user", "New session · 22:38", "user"},
		{"Mine", "user", "Mine", "user"},
		{"Workbench setup", "auto", "Workbench setup", "auto"},
		{"⚙ Review round · run #3", "auto", "⚙ Review round · run #3", "auto"},
		{"My explicit start title", "auto", "My explicit start title", "auto"},
		{"New session · 9:5", "auto", "New session · 9:5", "auto"},
	}
	for _, c := range cases {
		s := newAgentStateRow(t, d, pid, "claude", nextSessionUUID())
		_, err = d.Exec(`UPDATE terminal_sessions SET title = ?, title_source = ? WHERE id = ?`, c.title, c.source, s)
		require.NoError(t, err)
		require.NoError(t, d.SetSessionTarget(s, nullID(target)))
		title, source := sessionTitle(t, d, s)
		assert.Equal(t, c.wantTitle, title, c.title)
		assert.Equal(t, c.wantSource, source, c.title)
	}
}

// TestSetSessionTarget_RebindKeepsAnOwnerRename (board #2464): once the owner
// renamed a session bound earlier, a rebind leaves the name.
func TestSetSessionTarget_RebindKeepsAnOwnerRename(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "set-target-rebind-user.db"))
	require.NoError(t, err)
	defer d.Close()
	pid := newTestWorkbench(t, d)
	first := insertWorkbenchTargetRow(t, d, pid, "Fix the login redirect")
	second := insertWorkbenchTargetRow(t, d, pid, "Ship the importer")
	s := newAgentStateRow(t, d, pid, "claude", nextSessionUUID())
	_, err = d.Exec(`UPDATE terminal_sessions SET title = 'New session · 08:00', title_source = 'auto' WHERE id = ?`, s)
	require.NoError(t, err)
	require.NoError(t, d.SetSessionTarget(s, nullID(first)))
	_, err = d.Exec(`UPDATE terminal_sessions SET title = 'Mine', title_source = 'user' WHERE id = ?`, s)
	require.NoError(t, err)
	require.NoError(t, d.SetSessionTarget(s, nullID(second)))
	title, source := sessionTitle(t, d, s)
	assert.Equal(t, "Mine", title)
	assert.Equal(t, "user", source)
}

func titleTargetID(t *testing.T, d *DB, id int64) sql.NullInt64 {
	t.Helper()
	var v sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT title_target_id FROM terminal_sessions WHERE id = ?`, id).Scan(&v))
	return v
}

// TestSetSessionTarget_DerivedNameIsRecordedNotInferred (board #2464): the
// binding records the target the title came from (title_target_id), so bind
// A, clear, bind B follows B, and a rebind after A's text changed takes the
// new text.
func TestSetSessionTarget_DerivedNameIsRecordedNotInferred(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "set-target-recorded.db"))
	require.NoError(t, err)
	defer d.Close()
	pid := newTestWorkbench(t, d)
	a := insertWorkbenchTargetRow(t, d, pid, "Fix the login redirect")
	b := insertWorkbenchTargetRow(t, d, pid, "Ship the importer")
	s := newAgentStateRow(t, d, pid, "claude", nextSessionUUID())
	_, err = d.Exec(`UPDATE terminal_sessions SET title = 'New session · 22:38' WHERE id = ?`, s)
	require.NoError(t, err)

	require.NoError(t, d.SetSessionTarget(s, nullID(a)))
	assert.Equal(t, nullID(a), titleTargetID(t, d, s))
	require.NoError(t, d.SetSessionTarget(s, sql.NullInt64{}))
	require.NoError(t, d.SetSessionTarget(s, nullID(b)))
	title, _ := sessionTitle(t, d, s)
	assert.Equal(t, "Ship the importer", title, "bind A, clear, bind B")
	assert.Equal(t, nullID(b), titleTargetID(t, d, s))

	_, err = d.Exec(`UPDATE targets SET text = 'Import every file' WHERE id = ?`, b)
	require.NoError(t, err)
	require.NoError(t, d.SetSessionTarget(s, nullID(b)))
	title, _ = sessionTitle(t, d, s)
	assert.Equal(t, "Import every file", title, "a rebind after the text changed")
}

// TestSetTerminalSessionAITitle_ClearsTheTitleTarget: an AI title is not
// derived from a target.
func TestSetTerminalSessionAITitle_ClearsTheTitleTarget(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "ai-title-clears.db"))
	require.NoError(t, err)
	defer d.Close()
	pid := newTestWorkbench(t, d)
	a := insertWorkbenchTargetRow(t, d, pid, "Fix the login redirect")
	s := newAgentStateRow(t, d, pid, "claude", nextSessionUUID())
	_, err = d.Exec(`UPDATE terminal_sessions SET title_target_id = ? WHERE id = ?`, a, s)
	require.NoError(t, err)
	written, err := d.SetTerminalSessionAITitle(s, "Login work")
	require.NoError(t, err)
	require.True(t, written)
	assert.False(t, titleTargetID(t, d, s).Valid)
}

func TestIsProvisionalTitle(t *testing.T) {
	assert.True(t, IsProvisionalTitle(ProvisionalTitle(time.Date(2026, 11, 28, 9, 5, 0, 0, time.Local))))
	assert.True(t, IsProvisionalTitle("New session · 22:38"))
	for _, s := range []string{"New session · 9:05", "New session · 22:38 ", "New session · ab:cd",
		"New session ·22:38", "New session", "Workbench setup", ""} {
		assert.False(t, IsProvisionalTitle(s), s)
	}
}

func TestTargetSessionTitle(t *testing.T) {
	assert.Equal(t, "Fix login", TargetSessionTitle(7, "  Fix login\n"))
	assert.Equal(t, "Target #7", TargetSessionTitle(7, "  "))
}

// TestSetTerminalSessionAITitle_RefusesABoundSession (board #2464): an AI
// title whose LLM call was still running when the session was bound does not
// replace the target's name.
func TestSetTerminalSessionAITitle_RefusesABoundSession(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "ai-title-bound.db"))
	require.NoError(t, err)
	defer d.Close()
	pid := newTestWorkbench(t, d)
	target := insertWorkbenchTargetRow(t, d, pid, "Fix the login redirect")
	s := newAgentStateRow(t, d, pid, "claude", nextSessionUUID())
	_, err = d.Exec(`UPDATE terminal_sessions SET title = 'New session · 22:38' WHERE id = ?`, s)
	require.NoError(t, err)
	require.NoError(t, d.SetSessionTarget(s, nullID(target)))
	written, err := d.SetTerminalSessionAITitle(s, "Login work")
	require.NoError(t, err)
	assert.False(t, written)
	title, source := sessionTitle(t, d, s)
	assert.Equal(t, "Fix the login redirect", title)
	assert.Equal(t, "auto", source)
}

// TestMigration00213_NamesBoundProvisionalSessions (board #2464): a row bound
// to a target while still carrying the provisional title takes the target's
// name (an empty text after Go's TrimSpace set, NBSP included, gives "Target
// #N") and records it in title_target_id, as does a row still named after the
// target it started with; an explicit, owner or AI title, an unbound row and
// a row whose title only looks provisional are left alone.
func TestMigration00213_NamesBoundProvisionalSessions(t *testing.T) {
	t.Parallel()
	raw, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	require.NoError(t, gooseUpTo(raw, "migrations", 212))
	for _, q := range []string{
		`INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/tmp/acme')`,
		`INSERT INTO targets (id, text, level, custom_label, period_start, period_end, source_type, project_id)
			VALUES (1, '  Fix login ', 'custom', 'project', '2026-09-29', '2026-09-29', 'chat', 1),
			       (2, ' ', 'custom', 'project', '2026-09-29', '2026-09-29', 'chat', 1),
			       (3, char(160, 160), 'custom', 'project', '2026-09-29', '2026-09-29', 'chat', 1)`,
		`INSERT INTO terminal_sessions (id, project_id, kind, title, title_source, folder_path, target_id) VALUES
			(1, 1, 'shell', 'New session · 22:38', 'auto', '/tmp/acme', 1),
			(2, 1, 'shell', 'New session · 09:05', 'auto', '/tmp/acme', 2),
			(3, 1, 'shell', 'New session · 22:38', 'user', '/tmp/acme', 1),
			(4, 1, 'shell', 'New session · 22:38', 'ai', '/tmp/acme', 1),
			(5, 1, 'shell', 'New session · 22:38', 'auto', '/tmp/acme', NULL),
			(6, 1, 'shell', 'New session · later', 'auto', '/tmp/acme', 1),
			(7, 1, 'shell', 'Workbench setup', 'auto', '/tmp/acme', 1),
			(8, 1, 'shell', 'New session · 10:00', 'auto', '/tmp/acme', 3),
			(9, 1, 'shell', 'Fix login', 'auto', '/tmp/acme', 1),
			(10, 1, 'shell', 'Fix login', 'user', '/tmp/acme', 1)`,
		`INSERT INTO terminal_sessions (id, project_id, kind, title, title_source, folder_path, target_id, target_bound_at)
			VALUES (11, 1, 'shell', 'Fix login', 'auto', '/tmp/acme', 1, '2026-10-01T09:00:00Z')`,
	} {
		_, err := raw.Exec(q)
		require.NoError(t, err, q)
	}
	require.NoError(t, gooseUpTo(raw, "migrations", 213))
	want := map[int64]struct {
		title       string
		titleTarget sql.NullInt64
	}{
		1: {"Fix login", nullID(1)}, 2: {"Target #2", nullID(2)},
		3: {"New session · 22:38", sql.NullInt64{}}, 4: {"New session · 22:38", sql.NullInt64{}},
		5: {"New session · 22:38", sql.NullInt64{}}, 6: {"New session · later", sql.NullInt64{}},
		7: {"Workbench setup", sql.NullInt64{}}, 8: {"Target #3", nullID(3)},
		9: {"Fix login", nullID(1)}, 10: {"Fix login", sql.NullInt64{}},
		11: {"Fix login", sql.NullInt64{}}, // an explicit launch title bound later to a target of that text
	}
	for id, w := range want {
		var title string
		var titleTarget sql.NullInt64
		require.NoError(t, raw.QueryRow(`SELECT title, title_target_id FROM terminal_sessions WHERE id = ?`, id).
			Scan(&title, &titleTarget))
		assert.Equal(t, w.title, title, "row %d", id)
		assert.Equal(t, w.titleTarget, titleTarget, "row %d", id)
	}
}

// TestSetSessionTarget_DoesNotRenameADeletingRow (PROJ-17): a row the owner
// is deleting keeps its title.
func TestSetSessionTarget_DoesNotRenameADeletingRow(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "set-target-deleting.db"))
	require.NoError(t, err)
	defer d.Close()
	pid := newTestWorkbench(t, d)
	target := insertWorkbenchTargetRow(t, d, pid, "Fix the login redirect")
	s := newAgentStateRow(t, d, pid, "claude", nextSessionUUID())
	_, err = d.Exec(`UPDATE terminal_sessions SET title = 'New session · 22:38',
		delete_requested_at = '2026-11-29T10:00:00Z' WHERE id = ?`, s)
	require.NoError(t, err)
	require.NoError(t, d.SetSessionTarget(s, nullID(target)))
	title, _ := sessionTitle(t, d, s)
	assert.Equal(t, "New session · 22:38", title)
}
