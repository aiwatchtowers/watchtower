package cmd

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/harness/copilot"
	"watchtower/internal/sessionagent"
)

// A Copilot turn the owner cancels fires no hook (capture 1.0.125, row
// 0.4): its end is the `abort` line of events.jsonl, which the session
// host's pull reads (copilot.LastTurn) and writes as the hooks' Interrupt
// through recordCodexPull's state path. Writers of the row's agent_state:
// the Copilot hooks (Task C2) and this pull; the pull writes only over
// `working` (or `approval`: Caps.PullEndsApproval) and only when the abort
// is newer than the row's last state change, so a later hook always wins.

const copilotSession = "00000000-0000-4000-8000-000000000100"

// copilotPull is a Copilot session row whose state was stamped at
// stateAt, read through the session agent's pull reader (Watch), and the
// turn the reader takes from a transcript ending in an abort at
// 2026-01-01T00:00:15Z.
func copilotPull(t *testing.T, state string, stateAt time.Time) (*db.DB, db.CodexWatchRow, func() error) {
	t.Helper()
	database := writeActionsConfig(t)
	pid, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	row := insertHookRow(t, database, pid, string(copilot.ID))
	_, err = database.Exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, copilotSession, row)
	require.NoError(t, err)
	ok, err := database.SetTerminalAgentState(row, pid, copilotSession, state, stateAt, "", nil, false, db.AgentOrder{})
	require.NoError(t, err)
	require.True(t, ok)

	home := t.TempDir()
	t.Setenv("COPILOT_HOME", home)
	dir := filepath.Join(home, "session-state", copilotSession)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	src, err := os.ReadFile(filepath.Join("..", "internal", "harness", "copilot", "testdata", "feed", "session.jsonl"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), src, 0o600))

	pull := db.CodexWatchRow{ID: row, WorkbenchID: pid, Kind: string(copilot.ID), SessionID: copilotSession, State: state}
	record := func() error {
		p, ok := sessionagent.PullerOf(pull.Kind)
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
// abort (a new prompt's working) wins: the pull of the
// older abort writes nothing.
func TestCopilotAbortOlderThanHookLoses(t *testing.T) {
	database, pull, record := copilotPull(t, agentStateWorking, copilotAbortAt.Add(time.Second))
	writes := countStateWrites(t, database, pull.ID)
	require.NoError(t, record())
	assert.Equal(t, agentStateWorking, codexRow(t, database, pull.ID).AgentState.String)
	assert.Zero(t, writes())
}

// TestCopilotAbortClearsApproval: Esc in Copilot's permission dialog
// fires no hook, only the abort line (capture row 0.4's second sequence),
// so the pull ends an approval row too (Caps.PullEndsApproval): an abort
// newer than the approval makes it waiting, stamped with the abort's time.
// An abort older than the approval (an earlier turn's) writes nothing: the
// newer `at` wins between the hooks and the pull.
func TestCopilotAbortClearsApproval(t *testing.T) {
	t.Run("newer abort ends the approval", func(t *testing.T) {
		database, pull, record := copilotPull(t, agentStateApproval, copilotAbortAt.Add(-time.Minute))
		writes := countStateWrites(t, database, pull.ID)
		require.NoError(t, record())
		s := codexRow(t, database, pull.ID)
		assert.Equal(t, agentStateWaiting, s.AgentState.String)
		assert.Nil(t, s.AgentFailure)
		assert.True(t, copilotAbortAt.Equal(s.AgentStateAt), "agent_state_at = %v", s.AgentStateAt)
		assert.Equal(t, 1, writes())
	})
	t.Run("older abort loses", func(t *testing.T) {
		database, pull, record := copilotPull(t, agentStateApproval, copilotAbortAt.Add(time.Second))
		writes := countStateWrites(t, database, pull.ID)
		require.NoError(t, record())
		assert.Equal(t, agentStateApproval, codexRow(t, database, pull.ID).AgentState.String)
		assert.Zero(t, writes())
	})
}

// TestCopilotAbortAfterHookMovedToApproval: the watch read the row as
// `working`, then a PermissionRequest hook moved it to `approval` before
// the pulled abort's write. The write admits either stored state in one
// UPDATE (db.AgentOrder.OrFromApproval), whatever the snapshot said: an
// approval older than the abort ends waiting, a newer one (the hook after
// the abort) stays.
func TestCopilotAbortAfterHookMovedToApproval(t *testing.T) {
	for name, c := range map[string]struct {
		snapshot, stored string
		storedAt         time.Time
		want             string
	}{
		"approval older than the abort": {agentStateWorking, agentStateApproval, copilotAbortAt.Add(-time.Second), agentStateWaiting},
		"approval newer than the abort": {agentStateWorking, agentStateApproval, copilotAbortAt.Add(time.Second), agentStateApproval},
		// The other way round: the snapshot said approval, an older hook
		// (the permission answered) moved it back to working.
		"working by an older hook": {agentStateApproval, agentStateWorking, copilotAbortAt.Add(-time.Second), agentStateWaiting},
	} {
		t.Run(name, func(t *testing.T) {
			database, pull, _ := copilotPull(t, c.stored, c.storedAt)
			pull.State = c.snapshot // the watch's snapshot, before the hook
			p, ok := sessionagent.PullerOf(pull.Kind)
			require.True(t, ok)
			path, ok := p.Locate(os.Getenv("COPILOT_HOME"), copilotSession, "")
			require.True(t, ok)
			turn, err := p.LastTurn(path)
			require.NoError(t, err)
			require.NoError(t, recordCodexPull(database, pull, turn))
			assert.Equal(t, c.want, codexRow(t, database, pull.ID).AgentState.String)
		})
	}
}

// TestSessionProbe_CopilotAbortEndsApproval: the app's probe reads an
// approval Copilot row's transcript too (the host may not watch it), and
// the abort makes it waiting.
func TestSessionProbe_CopilotAbortEndsApproval(t *testing.T) {
	database, pull, _ := copilotPull(t, agentStateApproval, copilotAbortAt.Add(-time.Minute))
	runSessionProbe(t, pull.WorkbenchID, pull.ID)
	s := codexRow(t, database, pull.ID)
	assert.Equal(t, agentStateWaiting, s.AgentState.String)
	assert.True(t, copilotAbortAt.Equal(s.AgentStateAt), "agent_state_at = %v", s.AgentStateAt)
}

// TestSessionProbe_CopilotAbortedTurnIsWaiting: the app's probe of a
// working Copilot row reads the abort from the Copilot home (COPILOT_HOME,
// not Codex's home) and the row becomes waiting, with no not-watched mark.
func TestSessionProbe_CopilotAbortedTurnIsWaiting(t *testing.T) {
	database, pull, _ := copilotPull(t, agentStateWorking, copilotAbortAt.Add(-time.Minute))
	terminalCodexHome = func() string { return t.TempDir() }
	t.Cleanup(func() { terminalCodexHome = defaultTerminalCodexHome })

	runSessionProbe(t, pull.WorkbenchID, pull.ID)
	s := codexRow(t, database, pull.ID)
	assert.Equal(t, agentStateWaiting, s.AgentState.String)
	assert.True(t, copilotAbortAt.Equal(s.AgentStateAt), "agent_state_at = %v", s.AgentStateAt)
	var issue sql.NullString
	require.NoError(t, database.QueryRow(`SELECT agent_watch_issue FROM terminal_sessions WHERE id = ?`, pull.ID).Scan(&issue))
	assert.False(t, issue.Valid)
}

// recordCopilotHome leaves the launch file of session sid as a launch in
// home does: the home is in the server entry's environment.
func recordCopilotHome(t *testing.T, database *db.DB, sid, home string) {
	t.Helper()
	h, err := harness.Lookup(copilot.ID)
	require.NoError(t, err)
	cli, ok := harness.As[harness.CLILauncher](h)
	require.True(t, ok)
	bin := writeFakeCodex(t) // any executable
	_, err = cli.CLILaunchArgs(harness.Env{
		LaunchHome: &harness.LaunchHome{Dir: home, Chosen: true, Login: home, LoginKnown: true},
		Overrides:  map[harness.ID]harness.Override{copilot.ID: {Binary: func() (string, error) { return bin, nil }}},
	}, harness.SessionLaunch{CLI: bin, WorkbenchID: 1, SessionID: sid, RuntimeDir: harness.LaunchFilesDir(database.Path())})
	require.NoError(t, err)
}

// What looks for a Copilot session after its launch uses the home it was
// launched in, though this process's COPILOT_HOME is another: the probe,
// the title and the work chat's conversations.
func TestSessionProbe_CopilotLaunchHome(t *testing.T) {
	database, pull, _ := copilotPull(t, agentStateWorking, copilotAbortAt.Add(-time.Minute))
	home := os.Getenv("COPILOT_HOME")
	t.Setenv("COPILOT_HOME", t.TempDir())
	runSessionProbe(t, pull.WorkbenchID, pull.ID)
	assert.Equal(t, agentStateWorking, codexRow(t, database, pull.ID).AgentState.String, "no record: not found")

	recordCopilotHome(t, database, copilotSession, home)
	owner, err := readTerminalOwnerText(database, agentkind.Kind(copilot.ID),
		&db.TerminalSession{ID: pull.ID, AgentSessionID: sql.NullString{String: copilotSession, Valid: true}})
	require.NoError(t, err)
	assert.NotEmpty(t, owner)
	a, ok := sessionagent.Of(string(copilot.ID))
	require.True(t, ok)
	convs, err := a.Conversations(t.Context(), database, pull.ID, "", "", sessionFeedEnv())
	require.NoError(t, err)
	require.Len(t, convs, 1)
	assert.Contains(t, convs[0].Path, copilotSession)
	runSessionProbe(t, pull.WorkbenchID, pull.ID)
	assert.Equal(t, agentStateWaiting, codexRow(t, database, pull.ID).AgentState.String)
}
