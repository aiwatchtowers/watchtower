package cmd

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
)

// The payloads below have the shapes Copilot 1.0.129 sends.

func copilotStop(session, path string) string {
	return `{"sessionId":"` + session + `","timestamp":0,"cwd":"/tmp/acme","transcriptPath":"` + path +
		`","stopReason":"end_turn","stop_hook_active":false}`
}

func copilotStopHook(t *testing.T, stdin string) string {
	t.Helper()
	_, errOut := runCodexHook(t, stdin, "hook", "--agent", "copilot", "ask-guard-stop")
	return errOut
}

func moduleOf(t *testing.T, id harness.ID) harness.Harness {
	t.Helper()
	h, err := harness.Lookup(id)
	require.NoError(t, err)
	return h
}

func storedTranscript(t *testing.T, database *db.DB, row int64) string {
	t.Helper()
	path, err := database.TerminalTranscriptPath(row)
	require.NoError(t, err)
	return path.String
}

// sessionStart names no transcript: the first Stop of the row's own
// conversation stores it. A Stop of an older conversation, a relative path
// and a missing one change nothing; a failed write is repeated by the next.
func TestCopilotStopStoresTheTranscriptPath(t *testing.T) {
	const path = "/opt/acme/session-state/" + copilotSessionID + "/events.jsonl"
	const older = "00000000-0000-4000-8000-000000000032"
	database, pid, _ := briefSessionFixture(t)
	row := copilotRowIn(t, database, pid)
	runCodexHook(t, `{"sessionId":"`+copilotSessionID+`","timestamp":0,"cwd":"/tmp/acme","source":"new","initialPrompt":"hi"}`,
		"hook", "--agent", "copilot", "brief")
	assert.Empty(t, storedTranscript(t, database, row))
	ran, err := database.TerminalConversationRan(context.Background(), row, copilotSessionID)
	require.NoError(t, err)
	assert.True(t, ran, "the first prompt's sessionStart leaves the run's mark")

	for _, stdin := range []string{copilotStop(older, "/opt/acme/older/events.jsonl"), copilotStop(copilotSessionID, "events.jsonl"),
		copilotStop(copilotSessionID, "")} {
		copilotStopHook(t, stdin)
		assert.Empty(t, storedTranscript(t, database, row), stdin)
	}

	_, err = database.Exec(`CREATE TRIGGER no_path BEFORE UPDATE OF agent_transcript_path ON terminal_sessions
		BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	require.NoError(t, err)
	assert.Contains(t, copilotStopHook(t, copilotStop(copilotSessionID, path)), "transcript path not recorded")
	assert.Empty(t, storedTranscript(t, database, row))
	assert.Equal(t, agentStateWaiting, codexRow(t, database, row).AgentState.String, "the state is recorded all the same")
	_, err = database.Exec(`DROP TRIGGER no_path`)
	require.NoError(t, err)

	copilotStopHook(t, copilotStop(copilotSessionID, path))
	assert.Equal(t, path, storedTranscript(t, database, row))

	// The row moved on to a new conversation: a late Stop of the old one
	// brings its path back to nobody.
	_, err = database.SwitchTerminalAgentSessionID(row, pid, older)
	require.NoError(t, err)
	assert.Empty(t, storedTranscript(t, database, row))
	copilotStopHook(t, copilotStop(copilotSessionID, path))
	assert.Empty(t, storedTranscript(t, database, row))
}

// The write checks the id again: a row that moved between the hook's read
// and its write keeps no path.
func TestStopTranscriptLosesToANewConversation(t *testing.T) {
	database, pid, _ := briefSessionFixture(t)
	id := copilotRowIn(t, database, pid)
	row, ok, err := resolveCodexHookRow(database, rowEnv(id), agentkind.Kind("copilot"))
	require.NoError(t, err)
	require.True(t, ok)
	_, err = database.SwitchTerminalAgentSessionID(id, pid, "00000000-0000-4000-8000-000000000032")
	require.NoError(t, err)
	a, ok := sessionagent.Of("copilot")
	require.True(t, ok)
	in, err := a.Normalize([]byte(copilotStop(copilotSessionID, "/opt/acme/events.jsonl")))
	require.NoError(t, err)
	require.NoError(t, storeStopTranscript(moduleOf(t, "copilot"), database, row, in))
	assert.Empty(t, storedTranscript(t, database, id))
}

// Another process holds the write lock: the path's write gives up after the
// hooks' own short wait, the Stop checks after it get the handle's own wait
// back, and the next Stop stores the path.
func TestStopTranscriptWaitsAShortTime(t *testing.T) {
	const path = "/opt/acme/events.jsonl"
	database, pid, _ := briefSessionFixture(t)
	id := copilotRowIn(t, database, pid)
	row, ok, err := resolveCodexHookRow(database, rowEnv(id), agentkind.Kind("copilot"))
	require.NoError(t, err)
	require.True(t, ok)
	_, hook, err := openJiraCmdDB() // the hook's own handle
	require.NoError(t, err)
	t.Cleanup(func() { hook.Close() })
	wait := func() (ms int64) {
		require.NoError(t, hook.QueryRow(`PRAGMA busy_timeout`).Scan(&ms))
		return ms
	}
	before := wait()
	store := func() error {
		return storeStopTranscript(moduleOf(t, "copilot"), hook, row,
			hookEvent{Event: "Stop", SessionID: copilotSessionID, TranscriptPath: path})
	}
	tx, err := database.Begin() // BEGIN IMMEDIATE: the write lock
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	for range 2 {
		start := time.Now()
		require.Error(t, store())
		assert.Less(t, time.Since(start), 3*sessionRecordBusyTimeout)
		assert.Equal(t, before, wait())
	}
	require.NoError(t, tx.Rollback())
	require.NoError(t, store())
	assert.Equal(t, path, storedTranscript(t, database, id))
	assert.Equal(t, before, wait())
}

// Codex's Stop leaves the path to its SessionStart, as before.
func TestCodexStopStoresNoTranscriptPath(t *testing.T) {
	database, pid, _ := briefSessionFixture(t)
	id := insertHookRow(t, database, pid, "codex")
	_, err := database.Exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, copilotSessionID, id)
	require.NoError(t, err)
	row, ok, err := resolveCodexHookRow(database, rowEnv(id), agentkind.Codex)
	require.NoError(t, err)
	require.True(t, ok)
	in := hookEvent{Event: "Stop", SessionID: copilotSessionID, TranscriptPath: "/opt/acme/rollout.jsonl"}
	require.NoError(t, storeStopTranscript(moduleOf(t, "codex"), database, row, in))
	assert.Empty(t, storedTranscript(t, database, id))
}

// Copilot fires permissionRequest for our own server's tools, which the
// launch allows: the row works on. A shell command's asks, and so does the
// permission_prompt notice a real dialog adds.
func TestCopilotOwnToolIsNoApproval(t *testing.T) {
	database, pid, _ := briefSessionFixture(t)
	row := copilotRowIn(t, database, pid)
	state := func(stdin string) string {
		runCodexHook(t, stdin, "hook", "--agent", "copilot", "session-state")
		return codexRow(t, database, row).AgentState.String
	}
	request := func(tool string) string {
		return `{"hookName":"permissionRequest","sessionId":"` + copilotSessionID + `","timestamp":0,"cwd":"/tmp/acme","toolName":"` +
			tool + `","toolInput":{},"permissionSuggestions":[]}`
	}
	prompt := `{"sessionId":"` + copilotSessionID + `","timestamp":0,"cwd":"/tmp/acme","prompt":"hi"}`
	require.Equal(t, agentStateWorking, state(prompt))
	assert.Equal(t, agentStateWorking, state(request("watchtower-workbench/workbench_info")))
	assert.Equal(t, agentStateApproval, state(request("bash")))
	assert.Equal(t, agentStateApproval, state(request("watchtower-workbench/workbench_info")), "it closes no open dialog")
	require.Equal(t, agentStateWorking, state(prompt))
	assert.Equal(t, agentStateApproval, state(`{"hook_event_name":"Notification","sessionId":"`+copilotSessionID+
		`","timestamp":0,"cwd":"/tmp/acme","notification_type":"permission_prompt","message":"m"}`))
}
