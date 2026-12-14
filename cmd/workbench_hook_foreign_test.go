package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness"
)

// copilotSessionID is the session id the app gave a copilot row (spec
// "Launch": --session-id).
const copilotSessionID = "00000000-0000-4000-8000-000000000031"

// copilotFixture is a capture-1.0.125 hook payload of the copilot module.
func copilotFixture(t *testing.T, name string) string {
	t.Helper()
	wd, err := os.Getwd()
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join(wd, "..", "internal", "harness", "copilot", "testdata",
		"capture-1.0.125", "hooks", name))
	require.NoError(t, err)
	return string(raw)
}

// copilotRowIn adds a copilot row storing copilotSessionID to workbench pid
// and points the hook env at it.
func copilotRowIn(t *testing.T, database *db.DB, pid int64) int64 {
	t.Helper()
	row := insertHookRow(t, database, pid, "copilot")
	_, err := database.Exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, copilotSessionID, row)
	require.NoError(t, err)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	return row
}

// claudeHookLines are the Claude Code hook command lines a trusted folder's
// .claude/settings.json runs (the claude module's LegacyHookCommands), with
// the payload each gets; Copilot runs them too (capture 0.3).
func claudeHookLines(pid int64, sessionID string) []struct {
	args  []string
	stdin string
} {
	w := strconv.FormatInt(pid, 10)
	payload := func(event string) string { return statePayload(event, sessionID, "") }
	tool := `{"hook_event_name":"PreToolUse","session_id":"` + sessionID +
		`","cwd":"/tmp/acme","tool_name":"Bash","tool_input":{"command":"git push origin main"}}`
	return []struct {
		args  []string
		stdin string
	}{
		{[]string{"brief", "--workbench", w}, `{"hook_event_name":"SessionStart","session_id":"` + sessionID + `","source":"startup"}`},
		{[]string{"session-state", "--workbench", w}, payload("UserPromptSubmit")},
		{[]string{"session-state", "--workbench", w}, payload("Stop")},
		{[]string{"check", "--workbench", w, "--stop-hook"}, payload("Stop")},
		{[]string{"ask-guard", "--workbench", w, "--stop"}, payload("Stop")},
		{[]string{"ask-guard", "--workbench", w, "--pre-tool-use"}, tool},
		{[]string{"watchman-guard", "--workbench", w}, tool},
		{[]string{"permission-wait", "--workbench", w}, payload("PermissionRequest")},
		{[]string{"outside-touch", "--workbench", w}, tool},
		{[]string{"hook", "--agent", "claude", "--workbench", w, "session-state"}, payload("UserPromptSubmit")},
	}
}

// copilotMarker is the env var Copilot sets in every process it starts
// (capture 0.3): its hooks, the Claude Code hooks of a trusted folder it
// runs, and the commands of its shell tool.
const copilotMarker = "COPILOT_CLI"

// underCopilot runs the rest of the test as a process Copilot started.
func underCopilot(t *testing.T) { t.Setenv(copilotMarker, "1") }

// notUnderCopilot clears the marker a developer's own Copilot shell might
// pass to `go test`.
func notUnderCopilot(t *testing.T) {
	t.Helper()
	t.Setenv(copilotMarker, "")
	require.NoError(t, os.Unsetenv(copilotMarker))
}

func claudeModule(t *testing.T) harness.Harness {
	t.Helper()
	h, err := harness.Lookup("claude")
	require.NoError(t, err)
	return h
}

// The marker decides, for every module but the one that sets it: Claude
// Code's and Codex's hooks under Copilot do nothing, Copilot's own run.
func TestHookUnderForeignAgent(t *testing.T) {
	notUnderCopilot(t)
	for _, id := range []harness.ID{"claude", "codex", "copilot"} {
		h, err := harness.Lookup(id)
		require.NoError(t, err)
		assert.False(t, hookUnderForeignAgent(h), "%s without the marker", id)
	}
	underCopilot(t)
	for id, want := range map[harness.ID]bool{"claude": true, "codex": true, "copilot": false} {
		h, err := harness.Lookup(id)
		require.NoError(t, err)
		assert.Equal(t, want, hookUnderForeignAgent(h), "%s under Copilot", id)
	}
	t.Setenv(copilotMarker, "")
	assert.True(t, hookUnderForeignAgent(claudeModule(t)), "set, even empty, is set")
}

// A Claude Code hook of a session Copilot did not start records as before,
// in its own row and with the database locked or gone alike: P4 reads no
// database, so it adds no wait and no failure to any hook.
func TestClaudeHookClaudeRowRunsAsToday(t *testing.T) {
	notUnderCopilot(t)
	database, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	out, errOut, err := runSessionState(t, pid, strings.NewReader(statePayload("UserPromptSubmit", briefLaunchID, "")))
	require.NoError(t, err)
	assert.Empty(t, out)
	assert.Empty(t, errOut)
	assert.Equal(t, agentStateWorking, storedAgentState(t, database, row))
}

// Every Claude Code hook line Copilot runs from a trusted folder's
// .claude/settings.json (capture 0.3) exits 0, prints nothing and leaves
// the copilot row byte for byte as it was — even with the copilot row's
// own session id, which Copilot passes as session_id.
func TestClaudeHookNoopOnForeignRow(t *testing.T) {
	database, pid, _ := briefSessionFixture(t)
	row := copilotRowIn(t, database, pid)
	armSessionForGuard(t, database, row)
	before := rowSnapshot(t, database, row)
	underCopilot(t)
	for _, line := range claudeHookLines(pid, copilotSessionID) {
		t.Run(strings.Join(line.args, " "), func(t *testing.T) {
			useAskGuardGen(t, &stubAskGuardGen{reply: verdictJSON("full")})
			out, errOut := runCodexHook(t, line.stdin, line.args...)
			assert.Empty(t, out)
			assert.Empty(t, errOut)
			assert.Equal(t, before, rowSnapshot(t, database, row))
		})
	}
}

// One folder, two sessions: Claude Code's own hooks record in its row, and
// the same hook line Copilot runs in its session next to it changes
// neither row.
func TestClaudeHookTwoSessionsOneFolder(t *testing.T) {
	notUnderCopilot(t)
	database, pid, claudeRow := briefSessionFixture(t)
	copilotRow := copilotRowIn(t, database, pid)
	copilotBefore := rowSnapshot(t, database, copilotRow)

	t.Setenv(terminalSessionEnv, strconv.FormatInt(claudeRow, 10))
	out, errOut, err := runSessionState(t, pid, strings.NewReader(statePayload("UserPromptSubmit", briefLaunchID, "")))
	require.NoError(t, err)
	assert.Empty(t, out)
	assert.Empty(t, errOut)
	assert.Equal(t, agentStateWorking, storedAgentState(t, database, claudeRow))
	claudeAfter := rowSnapshot(t, database, claudeRow)

	underCopilot(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(copilotRow, 10))
	for _, sid := range []string{copilotSessionID, briefLaunchID} {
		out, errOut, err = runSessionState(t, pid, strings.NewReader(statePayload("Stop", sid, "")))
		require.NoError(t, err)
		assert.Empty(t, out)
		assert.Empty(t, errOut)
	}
	assert.Equal(t, copilotBefore, rowSnapshot(t, database, copilotRow))
	assert.Equal(t, claudeAfter, rowSnapshot(t, database, claudeRow))
}

// copilotHookEvents are the generic hooks the copilot hook file runs, each
// with its captured payload.
var copilotHookEvents = []struct{ hook, fixture string }{
	{harness.HookBrief, "sessionStart.stdin.json"},
	{harness.HookSessionState, "userPromptSubmitted.stdin.json"},
	{harness.HookWatchmanGuard, "preToolUse.stdin.json"},
	{harness.HookSessionState, "PermissionRequest.stdin.json"},
	{harness.HookSessionState, "postToolUse.stdin.json"},
	{harness.HookAskGuardStop, "agentStop.stdin.json"},
}

// The user-level hook file fires in every Copilot session, Watchtower's or
// not: without the env var every hook exits 0 and prints nothing (P2).
func TestCopilotHookNoopOutsideWatchtower(t *testing.T) {
	underCopilot(t)
	_ = writeActionsConfig(t)
	unsetTerminalEnv(t)
	for _, ev := range copilotHookEvents {
		t.Run(ev.fixture, func(t *testing.T) {
			out, errOut := runCodexHook(t, copilotFixture(t, ev.fixture), "hook", "--agent", "copilot", ev.hook)
			assert.Empty(t, out)
			assert.Empty(t, errOut)
		})
	}
}

// With another process holding the write lock, a tool call is allowed:
// the guard only reads (WAL readers never wait for a writer), so the hook
// exits 0 with no denial.
func TestCopilotHookBusyAllows(t *testing.T) {
	underCopilot(t)
	database, pid, _ := briefSessionFixture(t)
	copilotRowIn(t, database, pid)
	tx, err := database.Begin() // BEGIN IMMEDIATE: the write lock
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	_, err = tx.Exec(`UPDATE terminal_sessions SET title = title WHERE project_id = ?`, pid)
	require.NoError(t, err)

	out, errOut := runCodexHook(t, copilotFixture(t, "preToolUse.stdin.json"),
		"hook", "--agent", "copilot", harness.HookWatchmanGuard)
	assert.Empty(t, out, "allowed")
	assert.Empty(t, errOut)
}

// The row outlives the app: a hook process started after an app restart
// finds the copilot row through the env var and records by the session id
// the app gave it; a payload of another session moves nothing.
func TestCopilotSessionReattachBySessionID(t *testing.T) {
	underCopilot(t)
	database, pid, _ := briefSessionFixture(t)
	row := copilotRowIn(t, database, pid)
	stepClock(t)

	out, errOut := runCodexHook(t, copilotFixture(t, "userPromptSubmitted.stdin.json"),
		"hook", "--agent", "copilot", harness.HookSessionState)
	assert.Empty(t, out)
	assert.Empty(t, errOut)
	assert.Equal(t, agentStateWorking, storedAgentState(t, database, row))

	// The app quits and starts again: nothing of the first process is left
	// but the row and the env var Copilot's shell still carries.
	useAskGuardGen(t, &stubAskGuardGen{reply: verdictJSON("none")})
	stop := strings.Replace(copilotFixture(t, "agentStop.stdin.json"), `"stop_hook_active": false`, `"stop_hook_active": true`, 1)
	out, errOut = runCodexHook(t, stop, "hook", "--agent", "copilot", harness.HookAskGuardStop)
	assert.Empty(t, out)
	assert.Empty(t, errOut)
	assert.Equal(t, agentStateWaiting, storedAgentState(t, database, row))

	before := rowSnapshot(t, database, row)
	foreign := strings.Replace(copilotFixture(t, "userPromptSubmitted.stdin.json"), copilotSessionID, nestedSessionID, 1)
	_, _ = runCodexHook(t, foreign, "hook", "--agent", "copilot", harness.HookSessionState)
	assert.Equal(t, before, rowSnapshot(t, database, row), "another session's event moves nothing")
}

// A copilot hook fired inside another agent's session (a Copilot started
// from a Claude Code terminal inherits its row's env var) does nothing.
func TestCopilotHookNoopOnClaudeRow(t *testing.T) {
	underCopilot(t)
	database, _, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	before := rowSnapshot(t, database, row)
	for _, ev := range copilotHookEvents {
		out, errOut := runCodexHook(t, copilotFixture(t, ev.fixture), "hook", "--agent", "copilot", ev.hook)
		assert.Empty(t, out, ev.fixture)
		assert.Empty(t, errOut, ev.fixture)
	}
	assert.Equal(t, before, rowSnapshot(t, database, row))
}

// The agentStop block is the JSON capture 0.2 proved continues the turn
// ({"decision":"block","reason":…}, here the board drift check's), the
// blocked stop keeps the turn working, and the continued turn's agentStop
// (stop_hook_active true) is never blocked again and ends the turn.
// Copilot's agentStop carries no last assistant message, so the ask guard
// has nothing to classify until the feed reader (Task C3).
func TestCopilotAskGuardStopSignal(t *testing.T) {
	underCopilot(t)
	database := writeActionsConfig(t)
	pid, _ := driftWorkbench(t, database, driftRepo(t), "merged")
	row := copilotRowIn(t, database, pid)
	stepClock(t)
	useAskGuardGen(t, &stubAskGuardGen{reply: verdictJSON("none")})
	runHook := func(stdin, hook string) string {
		out, _ := runCodexHook(t, stdin, "hook", "--agent", "copilot", hook)
		return out
	}
	assert.Empty(t, runHook(copilotFixture(t, "userPromptSubmitted.stdin.json"), harness.HookSessionState))
	require.Equal(t, agentStateWorking, storedAgentState(t, database, row))

	out := runHook(copilotFixture(t, "agentStop.stdin.json"), harness.HookAskGuardStop)
	assert.Contains(t, out, `"decision":"block"`)
	var got, want map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	require.NoError(t, json.Unmarshal([]byte(copilotFixture(t, "agentStop.stdout.json")), &want))
	assert.ElementsMatch(t, keysOf(want), keysOf(got), "the captured block shape")
	assert.Equal(t, "block", got["decision"])
	assert.Equal(t, agentStateWorking, storedAgentState(t, database, row), "a blocked stop keeps the turn working")

	assert.Empty(t, runHook(copilotFixture(t, "agentStop.blocked-again.stdin.json"), harness.HookAskGuardStop))
	assert.Equal(t, agentStateWaiting, storedAgentState(t, database, row))
}

// WATCHMAN-01, copilot: an armed copilot session's hard-limit tool call is
// denied with Copilot's own flat JSON (capture 0.2 preToolUse.stdout.json).
func TestWATCHMAN01_CopilotDeniesWithItsOwnJSON(t *testing.T) {
	underCopilot(t)
	wb := agentsFixture(t)
	id, folder := armSession(t, wb, "copilot", nil, false)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(id, 10))
	var path string
	d := openAgentsTestMain(t, &path)
	require.NoError(t, d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: id, ArmedAt: hookNow(), ArmedBy: "cli"}))
	var store *countingGuardStore
	h, err := harness.Lookup("copilot")
	require.NoError(t, err)
	input := strings.Replace(copilotFixture(t, "preToolUse.stdin.json"), `"command": "example"`, `"command": "git push origin main"`, 1)
	input = strings.Replace(input, `"cwd": "example"`, `"cwd": `+strconv.Quote(folder), 1)

	var out, errOut strings.Builder
	runWatchmanGuard(strings.NewReader(input), &out, &errOut, h, guardDeps(t, &store))

	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(out.String()), &got), out.String())
	assert.Equal(t, "deny", got["permissionDecision"])
	assert.NotEmpty(t, got["permissionDecisionReason"])
	assert.NotContains(t, got, "hookSpecificOutput")
	var want map[string]any
	require.NoError(t, json.Unmarshal([]byte(copilotFixture(t, "preToolUse.stdout.json")), &want))
	assert.ElementsMatch(t, keysOf(want), keysOf(got))
}

// Esc in Copilot's permission dialog cancels the tool and ends the turn
// with no agentStop (capture 0.4). The cancelled tool's postToolUse must
// not put the row back to working: a working write stamped by the hook
// would land after the feed's abort line (Task C3 moves only a working row
// whose state is older than the abort), and the row would stay working
// with nothing left to end it. It reads as Interrupt and the row waits;
// an allowed tool's postToolUse still moves an approval row to working.
func TestCopilotEscInPermissionDialogNotStuckWorking(t *testing.T) {
	underCopilot(t)
	for _, tc := range []struct {
		name, result, want string
	}{
		{"cancelled by result type", `{"resultType": "rejected", "textResultForLlm": "example"}`, agentStateWaiting},
		{"cancelled by abort text", `{"resultType": "failure", "textResultForLlm": "Operation aborted by user"}`, agentStateWaiting},
		{"allowed tool", `{"resultType": "success", "textResultForLlm": "example"}`, agentStateWorking},
		{"denied by the guard keeps working", `{"resultType": "denied", "textResultForLlm": "example"}`, agentStateWorking},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, pid, _ := briefSessionFixture(t)
			row := copilotRowIn(t, database, pid)
			stepClock(t)
			hook := func(stdin string) {
				out, errOut := runCodexHook(t, stdin, "hook", "--agent", "copilot", harness.HookSessionState)
				assert.Empty(t, out)
				assert.Empty(t, errOut)
			}
			hook(copilotFixture(t, "userPromptSubmitted.stdin.json"))
			hook(copilotFixture(t, "PermissionRequest.stdin.json"))
			require.Equal(t, agentStateApproval, storedAgentState(t, database, row))

			var post map[string]any
			require.NoError(t, json.Unmarshal([]byte(copilotFixture(t, "postToolUse.stdin.json")), &post))
			post["toolResult"] = json.RawMessage(tc.result)
			raw, err := json.Marshal(post)
			require.NoError(t, err)
			hook(string(raw))
			assert.Equal(t, tc.want, storedAgentState(t, database, row))
		})
	}
}
