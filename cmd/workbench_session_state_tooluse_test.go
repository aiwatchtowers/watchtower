package cmd

import (
	"bytes"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/sqlcipher"
)

// toolEventPayload is a tool hook's input (PreToolUse, PostToolUse,
// PostToolUseFailure) of call id, its transcript at path; agentID marks one
// fired inside a subagent.
func toolEventPayload(event, id, path, agentID string) string {
	s := `{"session_id":"` + briefLaunchID + `","transcript_path":"` + path + `","cwd":"/tmp/acme","hook_event_name":"` + event + `",` +
		`"tool_name":"Bash","tool_use_id":"` + id + `","tool_input":{"command":"ls"}`
	if agentID != "" {
		s += `,"agent_id":"` + agentID + `","agent_type":"general-purpose"`
	}
	return s + `}`
}

// recordToolEvent runs `workbench session-state` on payload at second sec of
// the hook clock; the hook prints nothing.
func recordToolEvent(t *testing.T, pid int64, at func(int), sec int, payload string) {
	t.Helper()
	at(sec)
	out, errOut, err := runSessionState(t, pid, strings.NewReader(payload))
	require.NoError(t, err)
	require.Empty(t, out)
	require.Empty(t, errOut)
}

// PROJ-11, board #988 (ask #525): a main-thread tool start is a working
// signal. Out of the Stop's `waiting`, the run mark (a stamp, no state) and a
// row with nothing stored, a PreToolUse records `working` — before the tool
// finishes, so a long tool, a foreground subagent or a failing tool no longer
// reads Stopped.
func TestProj11_PreToolUseOutOfWaitingIsWorking(t *testing.T) {
	for _, from := range []string{"waiting", "run mark", "nothing stored"} {
		database, pid, row := stopStateFixture(t, "open")
		t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
		_, at := hookClock(t)
		transcript := writeTranscript(t, transcriptPrompt("go"), transcriptReply("done"))
		switch from {
		case "waiting":
			s := hookStep(t, database, pid, row, at, 1, stopPayload(transcript))
			require.Equal(t, "waiting", s.AgentState.String)
		case "run mark":
			at(1)
			_, err := database.MarkTerminalAgentRun(row, pid, briefLaunchID, hookNow(), "")
			require.NoError(t, err)
			require.Empty(t, storedAgentState(t, database, row))
		}
		appendTranscript(t, transcript, transcriptToolUse("toolu_B"))
		recordToolEvent(t, pid, at, 2, toolEventPayload("PreToolUse", "toolu_B", transcript, ""))
		assert.Equal(t, "working", storedAgentState(t, database, row), from)
		s, err := database.GetTerminalSession(row)
		require.NoError(t, err)
		assert.True(t, s.ToolRun, "%s: a tool start's working is a tool run the Stop replaces", from)
	}
}

// PROJ-11, board #988 (ask #525): a tool start never hides a permission
// dialog. PreToolUse fires before the prompt; its async hook may start after
// the prompt's notification and still writes nothing over `approval`.
// (PostToolUse and PostToolUseFailure do end `approval`: the tool ran, or
// failed, after the owner's answer — ask #527.)
func TestProj11_PreToolUseNeverOverwritesApproval(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	_, at := hookClock(t)
	recordToolEvent(t, pid, at, 1, statePayload("UserPromptSubmit", briefLaunchID, ""))
	recordToolEvent(t, pid, at, 2, statePayload("Notification", briefLaunchID, "permission_prompt"))
	before := rowSnapshot(t, database, row)
	require.Equal(t, "approval", before["agent_state"])

	recordToolEvent(t, pid, at, 3, toolEventPayload("PreToolUse", "toolu_A", "", ""))
	assert.Equal(t, before, rowSnapshot(t, database, row), "PreToolUse over approval wrote")

	// The guard is in the write itself too: a racing approval between the
	// hook's read and its write keeps the dialog.
	s, err := database.GetTerminalSession(row)
	require.NoError(t, err)
	written, err := database.SetTerminalAgentState(row, pid, briefLaunchID, agentStateWorking, time.Now().Add(time.Hour),
		"", nil, false, db.AgentOrder{ToolRun: true, NotOverApproval: true, SeenTurnEnd: s.TurnEnd})
	require.NoError(t, err)
	assert.False(t, written, "the guarded UPDATE wrote over approval")
}

// PROJ-11, board #988 (ask #525): a tool start and a failed tool keep the
// turn order of a tool result (board #368). The ended turn's PreToolUse or
// PostToolUseFailure whose async hook starts after the Stop's writes
// nothing; one landing first is replaced by the Stop's `waiting`; a later
// turn's call records `working`.
func TestProj11_EndedTurnsPreToolUseNeverOverwritesTheStop(t *testing.T) {
	for _, event := range []string{"PreToolUse", "PostToolUseFailure"} {
		t.Run(event+" after the Stop", func(t *testing.T) {
			database, pid, row := stopStateFixture(t, "open")
			t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
			_, at := hookClock(t)
			transcript := writeTranscript(t, transcriptPrompt("go"), transcriptToolUse("toolu_A"), transcriptToolResult("toolu_A"),
				transcriptReply("done"))
			recordToolEvent(t, pid, at, 1, statePayload("UserPromptSubmit", briefLaunchID, ""))
			require.Equal(t, "waiting", hookStep(t, database, pid, row, at, 2, stopPayload(transcript)).AgentState.String)

			recordToolEvent(t, pid, at, 3, toolEventPayload(event, "toolu_A", transcript, ""))
			assert.Equal(t, "waiting", storedAgentState(t, database, row), "the ended turn's %s", event)

			appendTranscript(t, transcript, transcriptToolUse("toolu_B"))
			recordToolEvent(t, pid, at, 4, toolEventPayload(event, "toolu_B", transcript, ""))
			assert.Equal(t, "working", storedAgentState(t, database, row), "a self-started turn's %s", event)
		})
		t.Run(event+" landing first", func(t *testing.T) {
			database, pid, row := stopStateFixture(t, "open")
			t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
			base, at := hookClock(t)
			transcript := writeTranscript(t, transcriptPrompt("go"), transcriptToolUse("toolu_A"), transcriptToolResult("toolu_A"),
				transcriptReply("done"))
			recordToolEvent(t, pid, at, 1, statePayload("Notification", briefLaunchID, "idle_prompt"))
			recordToolEvent(t, pid, at, 3, toolEventPayload(event, "toolu_A", "", ""))
			require.Equal(t, "working", storedAgentState(t, database, row))

			s := hookStep(t, database, pid, row, at, 2, stopPayload(transcript))
			assert.Equal(t, "waiting", s.AgentState.String, "the Stop replaces its turn's %s", event)
			assert.Equal(t, base.Add(3*time.Second).UTC().Truncate(time.Millisecond), s.AgentStateAt.UTC(), "the stored time never goes back")
		})
	}
}

// PROJ-11, board #988 (ask #525): a failed main-thread tool is a tool run
// like a successful one — out of `waiting` it records `working` and, as a
// turn the agent started itself, clears finished_at and the count; over
// `working` it is a no-op that keeps finished_at.
func TestProj11_PostToolUseFailureIsWorking(t *testing.T) {
	database, pid, row := stopStateFixture(t, "open")
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	_, at := hookClock(t)
	transcript := writeTranscript(t, transcriptPrompt("go"), transcriptReply("done"))
	recordToolEvent(t, pid, at, 1, statePayload("UserPromptSubmit", briefLaunchID, ""))
	require.NoError(t, database.FinishTerminalSession(row, "Done.", time.Now()))
	recordToolEvent(t, pid, at, 2, toolEventPayload("PostToolUseFailure", "toolu_A", "", ""))
	assert.True(t, storedFinishedAt(t, database, row).Valid, "a failed tool over working cleared finished_at")

	require.Equal(t, "waiting", hookStep(t, database, pid, row, at, 3, stopPayload(transcript)).AgentState.String)
	appendTranscript(t, transcript, transcriptToolUse("toolu_B"))
	recordToolEvent(t, pid, at, 4, toolEventPayload("PostToolUseFailure", "toolu_B", transcript, ""))
	assert.Equal(t, "working", storedAgentState(t, database, row))
	assert.False(t, storedFinishedAt(t, database, row).Valid, "a failed tool out of waiting kept finished_at")
}

// Board #988: a turn opened without a UserPromptSubmit — a message from a
// teammate or another session injected after the Stop (and after an idle
// notice, as around an interrupted /login) — turns `waiting` into `working`
// at its first tool start and keeps it there through its tool results.
func TestSessionState_InjectedMessageTurnIsWorking(t *testing.T) {
	database, pid, row := stopStateFixture(t, "open")
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	_, at := hookClock(t)
	transcript := writeTranscript(t, transcriptPrompt("go"), transcriptToolUse("toolu_A"), transcriptToolResult("toolu_A"),
		transcriptReply("done"))
	recordToolEvent(t, pid, at, 1, statePayload("UserPromptSubmit", briefLaunchID, ""))
	require.Equal(t, "waiting", hookStep(t, database, pid, row, at, 2, stopPayload(transcript)).AgentState.String)
	recordToolEvent(t, pid, at, 3, statePayload("Notification", briefLaunchID, "idle_prompt"))

	appendTranscript(t, transcript, transcriptPrompt("Another Claude session sent a message: teammate-message"),
		transcriptToolUse("toolu_B"))
	recordToolEvent(t, pid, at, 4, toolEventPayload("PreToolUse", "toolu_B", transcript, ""))
	assert.Equal(t, "working", storedAgentState(t, database, row), "the injected turn's tool start")

	appendTranscript(t, transcript, transcriptToolResult("toolu_B"))
	recordToolEvent(t, pid, at, 5, toolEventPayload("PostToolUse", "toolu_B", transcript, ""))
	assert.Equal(t, "working", storedAgentState(t, database, row), "the injected turn's tool result")

	// Without the tool start (a folder not yet repaired) the tool result
	// alone still ends the Stop's waiting: the turn order never holds back
	// a turn that has no prompt.
	require.Equal(t, "waiting", hookStep(t, database, pid, row, at, 6, stopPayload(transcript)).AgentState.String)
	appendTranscript(t, transcript, transcriptPrompt("Another Claude session sent a message: teammate-message"),
		transcriptToolUse("toolu_C"), transcriptToolResult("toolu_C"))
	recordToolEvent(t, pid, at, 7, toolEventPayload("PostToolUse", "toolu_C", transcript, ""))
	assert.Equal(t, "working", storedAgentState(t, database, row), "the injected turn's first tool result")
}

// Board #988 review (F4): a failed tool ran, so — like a PostToolUse — it
// ends the "needs approval" of a granted permission, on the main thread and
// in a subagent. A tool the owner interrupted (is_interrupt) ends the turn
// on the main thread — `waiting`, since no Stop follows an interrupt — and
// records nothing in a subagent.
func TestProj11_PostToolUseFailureClearsApprovalUnlessInterrupted(t *testing.T) {
	for _, tc := range []struct {
		name, agentID string
		interrupt     bool
		want          string
	}{
		{"main thread", "", false, "working"},
		{"subagent", "a1b2c3", false, "working"},
		{"main thread, interrupted", "", true, "waiting"},
		{"subagent, interrupted", "a1b2c3", true, "approval"},
	} {
		database, pid, row := briefSessionFixture(t)
		t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
		_, at := hookClock(t)
		recordToolEvent(t, pid, at, 1, statePayload("UserPromptSubmit", briefLaunchID, ""))
		recordToolEvent(t, pid, at, 2, statePayload("Notification", briefLaunchID, "permission_prompt"))
		before := rowSnapshot(t, database, row)
		payload := toolEventPayload("PostToolUseFailure", "toolu_A", "", tc.agentID)
		if tc.interrupt {
			payload = strings.TrimSuffix(payload, "}") + `,"is_interrupt":true}`
		}
		recordToolEvent(t, pid, at, 3, payload)
		assert.Equal(t, tc.want, storedAgentState(t, database, row), tc.name)
		if tc.interrupt && tc.agentID != "" {
			assert.Equal(t, before, rowSnapshot(t, database, row), "%s: an interrupted tool wrote", tc.name)
		}
	}
}

// interrupted is a main-thread PostToolUseFailure of call id, its transcript
// at path, that the owner interrupted.
func interrupted(id, path string) string {
	return strings.TrimSuffix(toolEventPayload("PostToolUseFailure", id, path, ""), "}") + `,"is_interrupt":true}`
}

// Board #988 verify (N2): an interrupted main-thread tool ends the turn —
// `working` becomes `waiting` with no Stop — under a tool result's turn
// order: an ended turn's interrupted call, placed before the Stop, writes
// nothing over a later turn's `working`.
func TestSessionState_InterruptedToolRecordsWaiting(t *testing.T) {
	database, pid, row := stopStateFixture(t, "open")
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	_, at := hookClock(t)
	transcript := writeTranscript(t, transcriptPrompt("go"), transcriptToolUse("toolu_A"), transcriptToolResult("toolu_A"),
		transcriptReply("done"))
	recordToolEvent(t, pid, at, 1, statePayload("UserPromptSubmit", briefLaunchID, ""))
	require.Equal(t, "waiting", hookStep(t, database, pid, row, at, 2, stopPayload(transcript)).AgentState.String)
	recordToolEvent(t, pid, at, 3, statePayload("UserPromptSubmit", briefLaunchID, ""))
	appendTranscript(t, transcript, transcriptPrompt("again"), transcriptToolUse("toolu_B"))
	recordToolEvent(t, pid, at, 4, toolEventPayload("PreToolUse", "toolu_B", transcript, ""))
	require.Equal(t, "working", storedAgentState(t, database, row))

	recordToolEvent(t, pid, at, 5, interrupted("toolu_A", transcript))
	assert.Equal(t, "working", storedAgentState(t, database, row), "the ended turn's interrupted call wrote")

	recordToolEvent(t, pid, at, 6, interrupted("toolu_B", transcript))
	assert.Equal(t, "waiting", storedAgentState(t, database, row), "the interrupted tool did not end the turn")
}

// A subagent's tool start writes nothing (its state stays the main thread's)
// over `approval` or `waiting`; a subagent's failed tool, like its tool
// result, never ends a `waiting`.
func TestSessionState_SubagentToolStartOrFailureNeverMovesTheState(t *testing.T) {
	for _, from := range []string{"approval", "waiting"} {
		for _, event := range []string{"PreToolUse", "PostToolUseFailure"} {
			if from == "approval" && event == "PostToolUseFailure" {
				continue // a tool that ran ends the dialog: TestProj11_PostToolUseFailureClearsApprovalUnlessInterrupted
			}
			database, pid, row := briefSessionFixture(t)
			t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
			_, at := hookClock(t)
			recordToolEvent(t, pid, at, 1, statePayload("UserPromptSubmit", briefLaunchID, ""))
			if from == "approval" {
				recordToolEvent(t, pid, at, 2, statePayload("Notification", briefLaunchID, "permission_prompt"))
			} else {
				recordToolEvent(t, pid, at, 2, statePayload("Notification", briefLaunchID, "idle_prompt"))
			}
			before := rowSnapshot(t, database, row)
			recordToolEvent(t, pid, at, 3, toolEventPayload(event, "toolu_S", "", "a1b2c3"))
			assert.Equal(t, before, rowSnapshot(t, database, row), "a subagent's %s over %s wrote", event, from)
		}
	}
}

// busyError is SQLite giving up on another connection's write lock.
var busyError = sqlcipher.Error{Code: sqlcipher.ErrBusy}

// Board #988 (ask #525, F2): an async state hook's write that gave up on the
// lock is tried once more; a sync hook's (the Stop's, a codex one's) and an
// error that is not a busy lock are not.
func TestHookLockWaitRetriesABusyWriteOnce(t *testing.T) {
	database, _, _ := briefSessionFixture(t)
	other := errors.New("disk I/O")
	for _, tc := range []struct {
		name    string
		lock    hookLockWait
		results []error // what each try returns, in order
		calls   int
		want    error
	}{
		{"async, busy then free", stateHookLockWait, []error{busyError, nil}, 2, nil},
		{"async, busy on both tries", stateHookLockWait, []error{busyError, busyError, nil}, 2, busyError},
		{"async, another error", stateHookLockWait, []error{other, nil}, 1, other},
		{"sync, busy", hookLockWait{}, []error{busyError, nil}, 1, busyError},
	} {
		calls := 0
		err := tc.lock.write(database, func() error {
			calls++
			return tc.results[calls-1]
		})
		assert.Equal(t, tc.calls, calls, tc.name)
		if tc.want == nil {
			assert.NoError(t, err, tc.name)
		} else {
			assert.ErrorIs(t, err, tc.want, tc.name)
		}
	}
}

// Board #988 (F2): a state write that loses the lock once lands on the
// retry, through the hook.
func TestSessionState_BusyStateWriteIsRetried(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	_, at := hookClock(t)
	orig := setTerminalAgentState
	t.Cleanup(func() { setTerminalAgentState = orig })
	calls := 0
	setTerminalAgentState = func(d *db.DB, id, workbenchID int64, sessionID, state string, at time.Time, onlyFrom string,
		failure *db.AgentFailure, prompt bool, order db.AgentOrder) (bool, error) {
		calls++
		if calls == 1 {
			return false, busyError
		}
		return orig(d, id, workbenchID, sessionID, state, at, onlyFrom, failure, prompt, order)
	}
	recordToolEvent(t, pid, at, 1, statePayload("UserPromptSubmit", briefLaunchID, ""))
	assert.Equal(t, 2, calls)
	assert.Equal(t, "working", storedAgentState(t, database, row))
}

// Board #988 (F2): the SessionStart's id move that loses the lock once lands
// on the retry, so the row follows the resumed conversation and its later
// hooks are not dropped as a nested session's.
func TestApplySessionStart_BusyIDMoveIsRetried(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	orig := switchTerminalAgentSessionID
	t.Cleanup(func() { switchTerminalAgentSessionID = orig })
	calls := 0
	switchTerminalAgentSessionID = func(d *db.DB, id, workbenchID int64, sessionID string) (bool, error) {
		calls++
		if calls == 1 {
			return false, busyError
		}
		return orig(d, id, workbenchID, sessionID)
	}
	require.NoError(t, applySessionStart(database, row, pid, agentkind.Claude, briefClearedID, "", true, false))
	assert.Equal(t, 2, calls)
	assert.Equal(t, briefClearedID, storedAgentSessionID(t, database, row))
}

// lockClock pins lockNow to the times returned by next, one per read.
func lockClock(t *testing.T, next func() time.Time) {
	t.Helper()
	orig := lockNow
	lockNow = next
	t.Cleanup(func() { lockNow = orig })
}

// Board #988 review (F1): one hook process's writes share one lock budget.
// A write past the deadline is not tried, a retry is tried only while time
// is left, and a try's wait is cut to what is left.
func TestHookLockWaitStopsAtTheBudget(t *testing.T) {
	database, _, _ := briefSessionFixture(t)
	base := time.Now()

	lockClock(t, func() time.Time { return base })
	calls := 0
	err := stateHookLockWait.until(base.Add(-time.Millisecond)).write(database, func() error { calls++; return nil })
	assert.ErrorIs(t, err, errHookOutOfTime)
	assert.Zero(t, calls, "a write past the deadline was tried")

	reads := 0
	lockClock(t, func() time.Time {
		reads++
		if reads == 1 {
			return base
		}
		return base.Add(stateHookBudget)
	})
	calls = 0
	err = stateHookLockWait.until(base.Add(stateHookBudget)).write(database, func() error { calls++; return busyError })
	assert.True(t, db.IsBusy(err), "the busy error is returned: %v", err)
	assert.Equal(t, 1, calls, "a retry was tried with no time left")

	lockClock(t, func() time.Time { return base })
	wait, ok := stateHookLockWait.until(base.Add(300 * time.Millisecond)).attemptWait()
	assert.True(t, ok)
	assert.Equal(t, 300*time.Millisecond, wait, "a try's wait is cut to the budget left")
	_, ok = stateHookLockWait.until(base.Add(time.Millisecond - time.Nanosecond)).attemptWait()
	assert.False(t, ok, "under 1 ms left: busy_timeout would be 0, so no try")
	wait, ok = hookLockWait{}.attemptWait()
	assert.True(t, ok)
	assert.Equal(t, sessionRecordBusyTimeout, wait, "the zero value is the sync hooks' one short wait")
}

// Board #988 review (F1): a UserPromptSubmit's state write goes before its
// clear of the chat question, so a budget spent on the first write leaves
// the state recorded and only the clear undone.
func TestSessionState_PromptStateWriteGoesFirstWithinTheBudget(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	base := time.Now()
	askChatQuestion(t, database, pid, row, base)
	reads := 0
	lockClock(t, func() time.Time {
		reads++
		if reads == 1 {
			return base
		}
		return base.Add(time.Hour)
	})
	turn := hookTurn{lock: stateHookLockWait.until(base.Add(stateHookBudget))}
	err := recordAgentState(database, row, pid, briefLaunchID, agentStateWorking, "", nil, true, base.Add(time.Second), turn)
	assert.ErrorIs(t, err, errHookOutOfTime, "the clear past the budget is reported")
	assert.Equal(t, "working", storedAgentState(t, database, row), "the state write went first")
	assert.NotEmpty(t, chatQuestionAt(t, database, row), "the clear had no time left")
}

// Board #988 review (F7): a subagent's failed tool over the Stop's counted
// `waiting` is a background heartbeat, as its tool result is: it stamps
// agent_background_at and changes nothing else.
func TestSessionState_SubagentToolFailureIsAHeartbeat(t *testing.T) {
	database, pid, row := stopStateFixture(t, "open")
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	_, at := hookClock(t)
	s := hookStep(t, database, pid, row, at, 1,
		stopWithBackground(`[{"id":"a","type":"subagent"},{"id":"b","type":"subagent"}]`))
	require.Equal(t, "waiting", s.AgentState.String)
	require.Equal(t, int64(2), s.Background.Int64)
	before := rowSnapshot(t, database, row)

	recordToolEvent(t, pid, at, 2, toolEventPayload("PostToolUseFailure", "toolu_S", "", "a1b2c3"))
	after := rowSnapshot(t, database, row)
	assert.NotEqual(t, before["agent_background_at"], after["agent_background_at"], "the heartbeat did not stamp the report")
	delete(before, "agent_background_at")
	delete(after, "agent_background_at")
	assert.Equal(t, before, after, "a subagent's failed tool changed more than agent_background_at")
}

// slowInput is a hook input whose read moves the lock clock on by took.
type slowInput struct {
	r    *strings.Reader
	now  *time.Time
	took time.Duration
	done bool
}

func (s *slowInput) Read(p []byte) (int, error) {
	if !s.done {
		s.done = true
		*s.now = s.now.Add(s.took)
	}
	return s.r.Read(p)
}

// Board #988 verify (N1): the lock budget starts at the hook's start, before
// the input is read, so a slow input leaves less time for the writes — a
// write the input wait pushed past the budget is not tried.
func TestSessionState_LockBudgetStartsBeforeTheInput(t *testing.T) {
	for _, tc := range []struct {
		took time.Duration
		want string
	}{{100 * time.Millisecond, "working"}, {stateHookBudget + time.Millisecond, ""}} {
		database, pid, row := briefSessionFixture(t)
		t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
		now := time.Now()
		lockClock(t, func() time.Time { return now })
		in := &slowInput{r: strings.NewReader(statePayload("UserPromptSubmit", briefLaunchID, "")), now: &now, took: tc.took}
		_, errOut, err := runSessionState(t, pid, in)
		require.NoError(t, err)
		assert.Equal(t, tc.want, storedAgentState(t, database, row), "input took %s", tc.took)
		if tc.want == "" {
			assert.Contains(t, errOut, "no time left", "input took %s", tc.took)
		}
	}
}

// Board #988 verify (N4): a prompt whose clear of the chat question runs out
// of budget after its state write landed says so under its own prefix, not
// as a lost state.
func TestSessionState_FailedQuestionClearHasItsOwnLine(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	base := time.Now()
	askChatQuestion(t, database, pid, row, base.Add(-time.Hour))
	reads := 0
	lockClock(t, func() time.Time {
		reads++
		if reads <= 2 { // the budget's start and the state write
			return base
		}
		return base.Add(time.Hour)
	})
	_, errOut, err := runSessionState(t, pid, strings.NewReader(statePayload("UserPromptSubmit", briefLaunchID, "")))
	require.NoError(t, err)
	assert.Equal(t, "working", storedAgentState(t, database, row))
	assert.Contains(t, errOut, "watchtower: chat question not cleared: no time left")
	assert.NotContains(t, errOut, "session state not recorded")
}

// Review M3/M4: every failure a state hook joins — at any depth — is one
// stderr line, a failed cwd write under its own prefix.
func TestReportStateHookError_OneLinePerFailure(t *testing.T) {
	stateErr, cwdErr, clearErr := errors.New("state busy"), errors.New("cwd busy"), errors.New("clear busy")
	var out bytes.Buffer
	reportStateHookError(&out, errors.Join(
		errors.Join(stateErr, agentCwdNotRecorded{cwdErr}),
		chatQuestionNotCleared{clearErr},
	))
	assert.Equal(t, "watchtower: session state not recorded: state busy\n"+
		"watchtower: agent cwd not recorded: cwd busy\n"+
		"watchtower: chat question not cleared: clear busy\n", out.String())

	out.Reset()
	reportStateHookError(&out, nil)
	assert.Empty(t, out.String())
}

// Review M3: a failed cwd write (or read) alone is an agentCwdNotRecorded.
func TestRecordCwdAlone_FailureHasItsOwnLabel(t *testing.T) {
	d := db.OpenTestDB(t)
	require.NoError(t, d.Close())
	err := recordCwdAlone(d, 1, 1, briefLaunchID, "/tmp/acme/sub", time.Now(), hookLockWait{})
	var cwdErr agentCwdNotRecorded
	require.ErrorAs(t, err, &cwdErr)
	var out bytes.Buffer
	reportStateHookError(&out, err)
	assert.Contains(t, out.String(), "watchtower: agent cwd not recorded: ")
	assert.NotContains(t, out.String(), "session state not recorded")
}

// Board #1019: an interrupt ends the turn the way the Stop does. An async
// tool hook of the interrupted turn whose process starts after the
// interrupt's — a parallel call's PostToolUse, the interrupted call's own
// PreToolUse or PostToolUseFailure — writes nothing over its `waiting`; the
// next prompt starts a new turn, and a tool of that turn records `working`.
func TestProj11_InterruptedTurnsLateToolHookNeverOverwritesWaiting(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload func(path string) string
	}{
		{"parallel call's PostToolUse", func(p string) string { return toolEventPayload("PostToolUse", "toolu_A", p, "") }},
		{"interrupted call's PreToolUse", func(p string) string { return toolEventPayload("PreToolUse", "toolu_B", p, "") }},
		{"parallel call's PostToolUseFailure", func(p string) string {
			return toolEventPayload("PostToolUseFailure", "toolu_A", p, "")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, pid, row := stopStateFixture(t, "open")
			t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
			_, at := hookClock(t)
			transcript := writeTranscript(t, transcriptPrompt("go"), transcriptReply("done"))
			require.Equal(t, "waiting", hookStep(t, database, pid, row, at, 1, stopPayload(transcript)).AgentState.String)
			recordToolEvent(t, pid, at, 2, statePayload("UserPromptSubmit", briefLaunchID, ""))
			appendTranscript(t, transcript, transcriptPrompt("again"), transcriptToolUse("toolu_A"),
				transcriptToolUse("toolu_B"), transcriptToolResult("toolu_A"))
			recordToolEvent(t, pid, at, 3, toolEventPayload("PreToolUse", "toolu_B", transcript, ""))
			require.Equal(t, "working", storedAgentState(t, database, row))

			recordToolEvent(t, pid, at, 4, interrupted("toolu_B", transcript))
			require.Equal(t, "waiting", storedAgentState(t, database, row))

			recordToolEvent(t, pid, at, 5, tc.payload(transcript))
			assert.Equal(t, "waiting", storedAgentState(t, database, row), "a late hook of the interrupted turn wrote")

			recordToolEvent(t, pid, at, 6, statePayload("UserPromptSubmit", briefLaunchID, ""))
			assert.Equal(t, "working", storedAgentState(t, database, row), "the next prompt")
			require.Equal(t, "waiting", hookStep(t, database, pid, row, at, 7, stopPayload(transcript)).AgentState.String)
			appendTranscript(t, transcript, transcriptPrompt("next"), transcriptToolUse("toolu_C"))
			recordToolEvent(t, pid, at, 8, toolEventPayload("PreToolUse", "toolu_C", transcript, ""))
			assert.Equal(t, "working", storedAgentState(t, database, row), "a later turn's tool start")
		})
	}
}

// interruptFixture is a session whose turn after a Stop ran parallel calls
// toolu_A and toolu_B, B started (working at second 3): the interrupt's
// setting. It returns the transcript.
func interruptFixture(t *testing.T) (database *db.DB, pid, row int64, at func(int), transcript string) {
	t.Helper()
	database, pid, row = stopStateFixture(t, "open")
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	_, at = hookClock(t)
	transcript = writeTranscript(t, transcriptPrompt("go"), transcriptReply("done"))
	require.Equal(t, "waiting", hookStep(t, database, pid, row, at, 1, stopPayload(transcript)).AgentState.String)
	recordToolEvent(t, pid, at, 2, statePayload("UserPromptSubmit", briefLaunchID, ""))
	appendTranscript(t, transcript, transcriptPrompt("again"), transcriptToolUse("toolu_A"),
		transcriptToolUse("toolu_B"), transcriptToolResult("toolu_A"))
	recordToolEvent(t, pid, at, 3, toolEventPayload("PreToolUse", "toolu_B", transcript, ""))
	require.Equal(t, "working", storedAgentState(t, database, row))
	return database, pid, row, at, transcript
}

// Board #1019: the interrupt's `waiting` and its turn end land in one
// guarded UPDATE, so a write that loses the lock once lands whole on the
// retry; an interrupt the transcript places in a turn already ended writes
// nothing and leaves the turn end alone.
func TestProj11_InterruptStoresItsTurnEndWithTheState(t *testing.T) {
	database, pid, row, at, transcript := interruptFixture(t)
	orig := setTerminalAgentState
	t.Cleanup(func() { setTerminalAgentState = orig })
	calls := 0
	setTerminalAgentState = func(d *db.DB, id, workbenchID int64, sessionID, state string, at time.Time, onlyFrom string,
		failure *db.AgentFailure, prompt bool, order db.AgentOrder) (bool, error) {
		calls++
		if calls == 1 {
			return false, busyError
		}
		return orig(d, id, workbenchID, sessionID, state, at, onlyFrom, failure, prompt, order)
	}
	recordToolEvent(t, pid, at, 4, interrupted("toolu_B", transcript))
	assert.Equal(t, 2, calls, "one write, retried once")
	s, err := database.GetTerminalSession(row)
	require.NoError(t, err)
	assert.Equal(t, "waiting", s.AgentState.String)
	assert.False(t, s.ToolRun)
	end, ok := transcriptSize(transcript)
	require.True(t, ok)
	assert.Equal(t, end, s.TurnEnd.Int64, "the interrupt did not record its turn end")

	setTerminalAgentState = orig
	before := rowSnapshot(t, database, row)
	appendTranscript(t, transcript, transcriptPrompt("next"))
	recordToolEvent(t, pid, at, 6, interrupted("toolu_B", transcript))
	assert.Equal(t, before, rowSnapshot(t, database, row), "an ended turn's interrupt wrote")
}

// Board #1019: the interrupt keeps the time order of the stored state's
// transition. One whose hook started before it — the next prompt's
// `working` (here out of a permission prompt the Esc left), or a tool run's
// `working` out of `approval` — writes nothing and moves no turn end, so the
// next turn's tool calls are never placed in the interrupted one. A tool
// run over `working` is no transition: the interrupt stamped after the
// turn's first `working` still ends it.
func TestProj11_LateInterruptMovesNothing(t *testing.T) {
	t.Run("after the next prompt", func(t *testing.T) {
		database, pid, row, at, transcript := interruptFixture(t)
		recordToolEvent(t, pid, at, 4, statePayload("Notification", briefLaunchID, "permission_prompt"))
		appendTranscript(t, transcript, transcriptPrompt("next"))
		recordToolEvent(t, pid, at, 6, statePayload("UserPromptSubmit", briefLaunchID, ""))
		before := rowSnapshot(t, database, row)
		require.Equal(t, "working", before["agent_state"])
		recordToolEvent(t, pid, at, 5, interrupted("toolu_B", transcript))
		assert.Equal(t, before, rowSnapshot(t, database, row), "a late interrupt wrote")
	})
	t.Run("after a later tool run out of approval", func(t *testing.T) {
		database, pid, row, at, transcript := interruptFixture(t)
		recordToolEvent(t, pid, at, 4, statePayload("Notification", briefLaunchID, "permission_prompt"))
		recordToolEvent(t, pid, at, 6, toolEventPayload("PostToolUse", "toolu_A", transcript, ""))
		before := rowSnapshot(t, database, row)
		require.Equal(t, "working", before["agent_state"])
		recordToolEvent(t, pid, at, 5, interrupted("toolu_B", transcript))
		assert.Equal(t, before, rowSnapshot(t, database, row), "an interrupt stamped before the stored state wrote")
	})
	t.Run("after a later tool run over working", func(t *testing.T) {
		database, pid, row, at, transcript := interruptFixture(t)
		recordToolEvent(t, pid, at, 5, toolEventPayload("PostToolUse", "toolu_A", transcript, ""))
		recordToolEvent(t, pid, at, 4, interrupted("toolu_B", transcript))
		assert.Equal(t, "waiting", storedAgentState(t, database, row), "the interrupt did not end its turn")
	})
}

// Board #1019: an interrupt the transcript cannot place — no tool_use_id,
// a call not in it, or no transcript — still records `waiting` by the time
// order, moves no turn end, and says so on one stderr line with no content.
func TestProj11_UnplacedInterruptKeepsTheTurnEnd(t *testing.T) {
	for _, tc := range []struct{ name, id, path, line string }{
		{"no call id", "", "", "interrupted call not placed in the transcript"},
		{"call not in the transcript", "toolu_Z", "", "interrupted call not placed in the transcript"},
		{"transcript unreadable", "toolu_B", "/nonexistent/transcript.jsonl", "transcript unreadable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, pid, row, at, transcript := interruptFixture(t)
			stored, err := database.GetTerminalSession(row)
			require.NoError(t, err)
			path := tc.path
			if path == "" {
				path = transcript
			}
			at(4)
			out, errOut, err := runSessionState(t, pid, strings.NewReader(interrupted(tc.id, path)))
			require.NoError(t, err)
			require.Empty(t, out)
			assert.Equal(t, "watchtower: interrupt: turn end not moved: "+tc.line+"\n", errOut)
			s, err := database.GetTerminalSession(row)
			require.NoError(t, err)
			assert.Equal(t, "waiting", s.AgentState.String)
			assert.Equal(t, stored.TurnEnd, s.TurnEnd, "an unplaced interrupt moved the turn end")
		})
	}
}

// Board #1019: an interrupt with no turn end moved has its own stderr label.
func TestReportStateHookError_TurnEndNotMovedHasItsOwnLabel(t *testing.T) {
	var out bytes.Buffer
	reportStateHookError(&out, errors.Join(turnEndNotMoved{"transcript unreadable"}, errors.New("state busy")))
	assert.Equal(t, "watchtower: interrupt: turn end not moved: transcript unreadable\n"+
		"watchtower: session state not recorded: state busy\n", out.String())
}

// Board #1019 (review F1): a turn that opened without a UserPromptSubmit (a
// background notification) leaves the Stop's `waiting` stored; Esc before
// any of its tool hooks landed repeats the state but still stores the turn
// end, so the interrupted turn's late tool hooks write nothing.
func TestProj11_InterruptOverWaitingStoresTheTurnEnd(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload func(path string) string
	}{
		{"interrupted call's PreToolUse", func(p string) string { return toolEventPayload("PreToolUse", "toolu_B", p, "") }},
		{"parallel call's PostToolUse", func(p string) string { return toolEventPayload("PostToolUse", "toolu_A", p, "") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, pid, row := stopStateFixture(t, "open")
			t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
			_, at := hookClock(t)
			transcript := writeTranscript(t, transcriptPrompt("go"), transcriptReply("done"))
			stopped := hookStep(t, database, pid, row, at, 1, stopPayload(transcript))
			require.Equal(t, "waiting", stopped.AgentState.String)
			appendTranscript(t, transcript, transcriptToolUse("toolu_A"), transcriptToolUse("toolu_B"), transcriptToolResult("toolu_A"))

			recordToolEvent(t, pid, at, 3, interrupted("toolu_B", transcript))
			s, err := database.GetTerminalSession(row)
			require.NoError(t, err)
			assert.Equal(t, "waiting", s.AgentState.String)
			end, ok := transcriptSize(transcript)
			require.True(t, ok)
			require.NotEqual(t, stopped.TurnEnd, s.TurnEnd)
			assert.Equal(t, end, s.TurnEnd.Int64, "the interrupt over waiting did not store its turn end")

			recordToolEvent(t, pid, at, 4, tc.payload(transcript))
			assert.Equal(t, "waiting", storedAgentState(t, database, row), "a late hook of the interrupted turn wrote")
		})
	}
}

// Board #1019 (review T1): Esc in the session's first turn, with no turn end
// stored yet, places the call anywhere in the transcript and stores one.
func TestProj11_InterruptInTheFirstTurnStoresATurnEnd(t *testing.T) {
	database, pid, row := stopStateFixture(t, "open")
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	_, at := hookClock(t)
	transcript := writeTranscript(t, transcriptPrompt("go"), transcriptToolUse("toolu_A"), transcriptToolUse("toolu_B"),
		transcriptToolResult("toolu_A"))
	recordToolEvent(t, pid, at, 1, statePayload("UserPromptSubmit", briefLaunchID, ""))
	recordToolEvent(t, pid, at, 2, toolEventPayload("PreToolUse", "toolu_B", transcript, ""))
	s, err := database.GetTerminalSession(row)
	require.NoError(t, err)
	require.Equal(t, "working", s.AgentState.String)
	require.False(t, s.TurnEnd.Valid, "no turn end before the first Stop")

	recordToolEvent(t, pid, at, 3, interrupted("toolu_B", transcript))
	s, err = database.GetTerminalSession(row)
	require.NoError(t, err)
	end, ok := transcriptSize(transcript)
	require.True(t, ok)
	assert.Equal(t, "waiting", s.AgentState.String)
	assert.Equal(t, sql.NullInt64{Int64: end, Valid: true}, s.TurnEnd)

	recordToolEvent(t, pid, at, 4, toolEventPayload("PostToolUse", "toolu_A", transcript, ""))
	assert.Equal(t, "waiting", storedAgentState(t, database, row), "a late hook of the interrupted first turn wrote")
}

// Board #1019 (review T2): after an interrupt the next prompt starts a turn
// with no Stop in between; that turn's tool result, placed after the
// interrupt's turn end, records its `working` as a tool run.
func TestProj11_ToolAfterAnInterruptWithNoStopRecords(t *testing.T) {
	database, pid, row, at, transcript := interruptFixture(t)
	recordToolEvent(t, pid, at, 4, interrupted("toolu_B", transcript))
	require.Equal(t, "waiting", storedAgentState(t, database, row))

	appendTranscript(t, transcript, transcriptPrompt("next"), transcriptToolUse("toolu_C"), transcriptToolResult("toolu_C"))
	recordToolEvent(t, pid, at, 5, statePayload("UserPromptSubmit", briefLaunchID, ""))
	recordToolEvent(t, pid, at, 6, statePayload("Notification", briefLaunchID, "permission_prompt"))
	require.Equal(t, "approval", storedAgentState(t, database, row))
	recordToolEvent(t, pid, at, 7, toolEventPayload("PostToolUse", "toolu_C", transcript, ""))
	s, err := database.GetTerminalSession(row)
	require.NoError(t, err)
	assert.Equal(t, "working", s.AgentState.String, "the next turn's tool result was held back")
	assert.True(t, s.ToolRun)
}

// Board #1019 (review): an interrupt input with no transcript path records
// `waiting` by the time order, moves no turn end and prints nothing.
func TestProj11_InterruptWithNoTranscriptPathIsSilent(t *testing.T) {
	database, pid, row, at, _ := interruptFixture(t)
	stored, err := database.GetTerminalSession(row)
	require.NoError(t, err)
	recordToolEvent(t, pid, at, 4, interrupted("toolu_B", "")) // requires empty stdout and stderr
	s, err := database.GetTerminalSession(row)
	require.NoError(t, err)
	assert.Equal(t, "waiting", s.AgentState.String)
	assert.Equal(t, stored.TurnEnd, s.TurnEnd)
}

// Board #1019 (codex verify): the interrupt's turn end comes from the
// transcript, not its size. The owner's next prompt was a repeat (`working`
// over `working`, the time order unmoved) and is already in the transcript
// with its first tool call when the late interrupt hook runs: the turn end
// stops before that prompt, so the next turn's tool result still records.
func TestProj11_LateInterruptAfterARepeatedPromptKeepsTheNextTurn(t *testing.T) {
	database, pid, row, at, transcript := interruptFixture(t)
	appendTranscript(t, transcript, transcriptToolResult("toolu_B"))
	before, ok := transcriptSize(transcript)
	require.True(t, ok)
	appendTranscript(t, transcript, transcriptPrompt("next"), transcriptToolUse("toolu_C"), transcriptToolResult("toolu_C"))
	recordToolEvent(t, pid, at, 5, statePayload("UserPromptSubmit", briefLaunchID, ""))
	require.Equal(t, "working", storedAgentState(t, database, row), "the prompt is a repeat")

	recordToolEvent(t, pid, at, 4, interrupted("toolu_B", transcript))
	s, err := database.GetTerminalSession(row)
	require.NoError(t, err)
	assert.Equal(t, sql.NullInt64{Int64: before, Valid: true}, s.TurnEnd, "the turn end stops before the next prompt")

	recordToolEvent(t, pid, at, 6, toolEventPayload("PostToolUse", "toolu_C", transcript, ""))
	s, err = database.GetTerminalSession(row)
	require.NoError(t, err)
	assert.Equal(t, "working", s.AgentState.String, "the next turn's tool result was taken for the interrupted turn's")
	assert.True(t, s.ToolRun)
}

// Board #1019 (codex verify): the stored turn end is where the interrupted
// turn ends in the transcript — before Claude Code's interrupt marker after
// the call's result — not the transcript's size; the interrupted turn's
// parallel call, resulting after the marker, is still its own.
func TestProj11_InterruptTurnEndIsTheCallsPlaceNotTheSize(t *testing.T) {
	database, pid, row, at, transcript := interruptFixture(t)
	appendTranscript(t, transcript, transcriptToolResult("toolu_B"))
	want, ok := transcriptSize(transcript)
	require.True(t, ok)
	appendTranscript(t, transcript,
		`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user for tool use]"}]}}`+"\n",
		transcriptToolResult("toolu_A"), transcriptPrompt("next"), transcriptToolUse("toolu_C"))
	size, _ := transcriptSize(transcript)
	require.Greater(t, size, want)

	recordToolEvent(t, pid, at, 4, interrupted("toolu_B", transcript))
	s, err := database.GetTerminalSession(row)
	require.NoError(t, err)
	assert.Equal(t, "waiting", s.AgentState.String)
	assert.Equal(t, sql.NullInt64{Int64: want, Valid: true}, s.TurnEnd)
	recordToolEvent(t, pid, at, 5, toolEventPayload("PostToolUse", "toolu_A", transcript, ""))
	assert.Equal(t, "waiting", storedAgentState(t, database, row), "the interrupted turn's parallel result wrote")
}

// A Stop reads the row's agent turns only to count its background_tasks
// against them: a Stop without the key never reads them, so a failing read
// cannot cost it its `waiting`; one with the key does read them.
func TestProj11_StopWithoutBackgroundTasksNeverReadsTheTurns(t *testing.T) {
	database, pid, row := stopStateFixture(t, "open")
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	_, at := hookClock(t)
	orig := readTerminalAgentTurns
	t.Cleanup(func() { readTerminalAgentTurns = orig })
	reads := 0
	readTerminalAgentTurns = func(*db.DB, int64) (db.AgentTurns, error) {
		reads++
		return db.AgentTurns{}, errors.New("turns unreadable")
	}
	transcript := writeTranscript(t, transcriptPrompt("go"), transcriptReply("done"))

	recordToolEvent(t, pid, at, 1, statePayload("UserPromptSubmit", briefLaunchID, ""))
	require.Equal(t, "working", storedAgentState(t, database, row))
	s := hookStep(t, database, pid, row, at, 2, stopPayload(transcript)) // requires an empty stderr
	assert.Equal(t, "waiting", s.AgentState.String)
	assert.Zero(t, reads, "a Stop without background_tasks read the turns")

	recordToolEvent(t, pid, at, 3, statePayload("UserPromptSubmit", briefLaunchID, ""))
	at(4)
	_, errOut := stopHookIO(t, strconv.FormatInt(pid, 10),
		strings.TrimSuffix(stopPayload(transcript), "}")+`,"background_tasks":[{"id":"a1","type":"subagent"}]}`)
	assert.Equal(t, 1, reads, "a Stop with background_tasks counts them against the turns")
	assert.Contains(t, errOut, "turns unreadable")
}
