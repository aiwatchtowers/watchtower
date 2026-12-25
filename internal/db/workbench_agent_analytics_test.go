package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Decision D (ask #507): codex rollouts attach to the workbench's codex rows.
func TestDB_CodexSessionsResolveTerminalIDs(t *testing.T) {
	d := openTestDB(t)
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	insert := func(project int64, kind string, sid, path any) int64 {
		t.Helper()
		res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, agent_transcript_path)
			VALUES (?, ?, 't', '/w', ?, ?)`, project, kind, sid, path)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	cx := insert(wb, "codex", "cx-1", "/r/rollout-x-cx-1.jsonl")
	cx2 := insert(wb, "codex", "cx-2", nil)
	insert(wb, "codex", "cx-1", nil)  // a second row resuming cx-1: listed once
	insert(wb, "codex", nil, nil)     // never started: no session id
	insert(wb, "claude", "cl-1", nil) // a Claude row
	insert(other, "codex", "cx-9", nil)

	ids, err := d.CodexTerminalSessionIDs([]string{"cx-1", "cl-1", "cx-9", "nope"})
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"cx-1": cx, "cx-9": ids["cx-9"]}, ids, "a Claude row never resolves as codex")
	assert.NotZero(t, ids["cx-9"])

	// A /clear moves cx2's tab to a new conversation: the old one stays listed
	// and resolvable through the ledger, without the new one's stored path.
	_, err = d.Exec(`UPDATE terminal_sessions SET agent_session_id = 'cx-3', agent_transcript_path = '/r/rollout-x-cx-3.jsonl' WHERE id = ?`, cx2)
	require.NoError(t, err)
	rows, err := d.WorkbenchCodexSessions(wb)
	require.NoError(t, err)
	assert.Equal(t, []CodexAnalyticsRow{
		{ID: cx, SessionID: "cx-1", TranscriptPath: "/r/rollout-x-cx-1.jsonl"},
		{ID: cx2, SessionID: "cx-2"},
		{ID: cx2, SessionID: "cx-3", TranscriptPath: "/r/rollout-x-cx-3.jsonl"},
	}, rows)
	ids, err = d.CodexTerminalSessionIDs([]string{"cx-2", "cx-3"})
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"cx-2": cx2, "cx-3": cx2}, ids)
}

// The generic queries of an agent whose module imports its own logs: only
// the rows of that kind on that workbench, one per agent session id.
func TestDB_AgentSessionsByKind(t *testing.T) {
	d := openTestDB(t)
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	insert := func(project int64, kind string, sid, path any) int64 {
		t.Helper()
		res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, agent_transcript_path)
			VALUES (?, ?, 't', '/w', ?, ?)`, project, kind, sid, path)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	a1 := insert(wb, "agent-x", "s-1", "/h/s-1/log.jsonl")
	insert(wb, "agent-x", "s-1", nil) // a resume of s-1: listed once
	insert(wb, "agent-y", "s-2", nil) // another agent's row
	o := insert(other, "agent-x", "s-9", nil)

	rows, err := d.WorkbenchAgentSessions(wb, "agent-x")
	require.NoError(t, err)
	assert.Equal(t, []AgentAnalyticsRow{{ID: a1, SessionID: "s-1", TranscriptPath: "/h/s-1/log.jsonl"}}, rows)

	ids, err := d.AgentTerminalSessionIDs("agent-x", []string{"s-1", "s-2", "s-9", "nope"})
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"s-1": a1, "s-9": o}, ids, "a row of another kind never resolves")
}
