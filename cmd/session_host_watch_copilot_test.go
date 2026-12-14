package cmd

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness/copilot"
	"watchtower/internal/sessionagent"
)

// A Copilot turn the owner cancels fires no hook (capture 1.0.125, row
// 0.4): its end is the `abort` line of events.jsonl, which the session
// host's pull reads (copilot.LastTurn) and writes as the hooks' Interrupt
// through recordCodexPull's state path. Writers of the row's agent_state:
// the Copilot hooks (Task C2) and this pull; the pull writes only over
// `working` and only when the abort is newer than the row's last state
// change, so a later hook always wins.

const copilotSession = "00000000-0000-4000-8000-000000000100"

// copilotPull is a session row whose state was stamped at
// stateAt, the pull reader swapped in for the session agent Task C2
// registers, and the turn the reader takes from a transcript ending in an
// abort at 2026-01-01T00:00:15Z.
func copilotPull(t *testing.T, state string, stateAt time.Time) (*db.DB, db.CodexWatchRow, func() error) {
	t.Helper()
	database := writeActionsConfig(t)
	pid, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	// The terminal_sessions row is a codex one: copilot becomes an agent
	// kind (agentkind) with its session agent in Task C2, and the state
	// write takes only agent kinds. The pull row below names copilot, so
	// its reader is Copilot's.
	row := codexRowIn(t, database, pid, copilotSession)
	ok, err := database.SetTerminalAgentState(row, pid, copilotSession, state, stateAt, "", nil, false, db.AgentOrder{})
	require.NoError(t, err)
	require.True(t, ok)

	orig := pullerOf
	pullerOf = func(kind string) (sessionagent.Puller, bool) {
		if kind == string(copilot.ID) {
			return copilot.NewPuller(), true
		}
		return orig(kind)
	}
	t.Cleanup(func() { pullerOf = orig })

	home := t.TempDir()
	dir := filepath.Join(home, "session-state", copilotSession)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	src, err := os.ReadFile(filepath.Join("..", "internal", "harness", "copilot", "testdata", "feed", "session.jsonl"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), src, 0o600))

	pull := db.CodexWatchRow{ID: row, WorkbenchID: pid, Kind: string(copilot.ID), SessionID: copilotSession}
	record := func() error {
		p, ok := pullerOf(pull.Kind)
		require.True(t, ok)
		path, ok := p.Locate(home, copilotSession, "")
		require.True(t, ok)
		turn, err := p.LastTurn(path)
		require.NoError(t, err)
		require.True(t, turn.Aborted)
		return recordCodexPull(database, pull, turn)
	}
	return database, pull, record
}

var copilotAbortAt = time.Date(2026, 1, 1, 0, 0, 15, 0, time.UTC)

// TestCopilotStatusIdleAfterAbort: a working Copilot row whose transcript
// ends in an abort becomes waiting, stamped with the abort's time, through
// the hooks' state path; a second pull of the same abort writes nothing.
func TestCopilotStatusIdleAfterAbort(t *testing.T) {
	database, pull, record := copilotPull(t, agentStateWorking, copilotAbortAt.Add(-time.Minute))
	writes := countStateWrites(t, database, pull.ID)
	require.NoError(t, record())
	s := codexRow(t, database, pull.ID)
	assert.Equal(t, agentStateWaiting, s.AgentState.String)
	assert.Nil(t, s.AgentFailure)
	assert.True(t, copilotAbortAt.Equal(s.AgentStateAt), "agent_state_at = %v", s.AgentStateAt)
	assert.Equal(t, 1, writes())

	require.NoError(t, record())
	assert.Equal(t, 1, writes(), "the same abort again")
}

// TestCopilotAbortOlderThanHookLoses: a hook that wrote the row after the
// abort (a new prompt's working, or an approval) wins: the pull of the
// older abort writes nothing.
func TestCopilotAbortOlderThanHookLoses(t *testing.T) {
	for _, state := range []string{agentStateWorking, agentStateApproval} {
		t.Run(state, func(t *testing.T) {
			database, pull, record := copilotPull(t, state, copilotAbortAt.Add(time.Second))
			writes := countStateWrites(t, database, pull.ID)
			require.NoError(t, record())
			assert.Equal(t, state, codexRow(t, database, pull.ID).AgentState.String)
			assert.Zero(t, writes())
		})
	}
}

// TestCopilotAbortLeavesApproval: the pull ends only a working turn. An
// abort under a pending permission prompt (Esc in the dialog, capture row
// 0.4's second sequence) leaves an approval row as it is, like the Codex
// pull, which replaces approval only with a corroborated failed turn.
func TestCopilotAbortLeavesApproval(t *testing.T) {
	database, pull, record := copilotPull(t, agentStateApproval, copilotAbortAt.Add(-time.Minute))
	writes := countStateWrites(t, database, pull.ID)
	require.NoError(t, record())
	assert.Equal(t, agentStateApproval, codexRow(t, database, pull.ID).AgentState.String)
	assert.Zero(t, writes())
}
