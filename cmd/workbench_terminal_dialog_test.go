package cmd

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sessionagent"
)

const (
	accessTool      = "mcp__computer-use__request_access"
	fullControlTool = "mcp__computer-use__request_full_control"
)

// dialogFixture is a claude row in a folder with the state hooks, working on
// a prompt since second 1. The state hook's pause runs during (nil: nothing)
// instead of waiting; pauses keeps what it was asked to wait.
type dialogFixture struct {
	t          *testing.T
	database   *db.DB
	pid, row   int64
	base       time.Time
	at         func(int)
	transcript string
	during     func()
	pauses     []time.Duration
}

func newDialogFixture(t *testing.T) *dialogFixture {
	t.Helper()
	f := &dialogFixture{t: t}
	f.database, f.pid, f.row = stopStateFixture(t, "open")
	t.Setenv(terminalSessionEnv, strconv.FormatInt(f.row, 10))
	f.base, f.at = hookClock(t)
	f.transcript = writeTranscript(t, transcriptPrompt("go"))
	orig := terminalDialogPause
	terminalDialogPause = func(d time.Duration) {
		f.pauses = append(f.pauses, d)
		if run := f.during; run != nil {
			f.during = nil
			run()
		}
	}
	t.Cleanup(func() { terminalDialogPause = orig })
	f.hook(1, statePayload("UserPromptSubmit", briefLaunchID, ""))
	return f
}

// hook runs the state hook on payload at second sec; it reports nothing.
func (f *dialogFixture) hook(sec int, payload string) {
	f.t.Helper()
	require.Empty(f.t, f.hookErr(sec, payload))
}

func (f *dialogFixture) hookErr(sec int, payload string) string {
	f.t.Helper()
	f.at(sec)
	var stderr bytes.Buffer
	runSessionStateHook(hookModule(f.t, "claude"), strings.NewReader(payload), &stderr, strconv.FormatInt(f.pid, 10))
	return stderr.String()
}

func (f *dialogFixture) stop(sec int) {
	f.t.Helper()
	hookStep(f.t, f.database, f.pid, f.row, f.at, sec, stopPayload(f.transcript))
}

// stopWith is a Stop whose input lists the background tasks field.
func (f *dialogFixture) stopWith(sec int, field string) {
	f.t.Helper()
	hookStep(f.t, f.database, f.pid, f.row, f.at, sec, stopWithBackground(field))
}

// dialogPayload is a tool hook's input of a computer-use dialog call.
func (f *dialogFixture) dialogPayload(event, tool, id, agentID string) string {
	p := strings.Replace(toolEventPayload(event, id, f.transcript, agentID), `"tool_name":"Bash"`, `"tool_name":"`+tool+`"`, 1)
	return strings.Replace(p, `{"command":"ls"}`, `{"apps":["Notes"],"reason":"to read a note"}`, 1)
}

func interruptedCall(payload string) string {
	return strings.TrimSuffix(payload, "}") + `,"is_interrupt":true}`
}

func (f *dialogFixture) open(sec int, id string) {
	f.t.Helper()
	f.hook(sec, f.dialogPayload("PreToolUse", accessTool, id, ""))
}

// status is the status of call id's row, "" when it has none.
func (f *dialogFixture) status(id string) string {
	f.t.Helper()
	var s string
	require.NoError(f.t, f.database.QueryRow(`SELECT COALESCE((SELECT status FROM permission_requests
		WHERE terminal_session_id = ? AND terminal_call_id = ?), '')`, f.row, id).Scan(&s))
	return s
}

func (f *dialogFixture) state() string {
	f.t.Helper()
	return storedAgentState(f.t, f.database, f.row)
}

func (f *dialogFixture) requireOpen(ids ...string) {
	f.t.Helper()
	require.Equal(f.t, agentStateApproval, f.state())
	for _, id := range ids {
		require.Equal(f.t, db.PermissionPending, f.status(id), id)
	}
}

// #3700: the start of either computer-use dialog call records the request
// before the delay (lines are held) and Needs approval only after it, stamped
// with the call's start.
func TestProj11_TerminalDialogShowsApprovalAfterTheDelay(t *testing.T) {
	for _, tool := range []string{accessTool, fullControlTool} {
		f := newDialogFixture(t)
		f.during = func() {
			assert.Equal(t, agentStateWorking, f.state(), "no flash before the delay")
			assert.Equal(t, db.PermissionPending, f.status("toolu_D"))
		}
		f.hook(2, f.dialogPayload("PreToolUse", tool, "toolu_D", ""))

		assert.Equal(t, []time.Duration{3 * time.Second}, f.pauses)
		f.requireOpen("toolu_D")
		s, err := f.database.GetTerminalSession(f.row)
		require.NoError(t, err)
		assert.Equal(t, f.base.Add(2*time.Second).UTC().Truncate(time.Millisecond), s.AgentStateAt.UTC())
		var name, summary string
		require.NoError(t, f.database.QueryRow(`SELECT tool_name, summary FROM permission_requests`).Scan(&name, &summary))
		assert.Equal(t, tool, name)
		assert.Contains(t, summary, "Notes")
	}
}

func TestTerminalDialog_OtherToolsOpenNothing(t *testing.T) {
	f := newDialogFixture(t)
	f.hook(2, f.dialogPayload("PreToolUse", "mcp__computer-use__screenshot", "toolu_D", ""))
	f.hook(3, toolEventPayload("PreToolUse", "toolu_B", f.transcript, ""))
	assert.Empty(t, f.pauses)
	assert.Zero(t, permissionRequestCount(t, f.database))
	assert.Equal(t, agentStateWorking, f.state())
}

// A call that returns within the delay (granted before, app not found) never
// shows Needs approval.
func TestProj11_TerminalDialogEndedInsideTheDelayNeverShows(t *testing.T) {
	for _, event := range []string{"PostToolUse", "PostToolUseFailure"} {
		f := newDialogFixture(t)
		f.during = func() { f.hook(3, f.dialogPayload(event, accessTool, "toolu_D", "")) }
		f.open(2, "toolu_D")
		assert.Equal(t, agentStateWorking, f.state(), event)
		assert.Equal(t, db.PermissionAnsweredOnMac, f.status("toolu_D"), event)
	}
}

// The hooks are async: the result's may run before the start's.
func TestTerminalDialog_ResultBeforeItsStartOpensNothing(t *testing.T) {
	f := newDialogFixture(t)
	f.hook(3, f.dialogPayload("PostToolUse", accessTool, "toolu_D", ""))
	f.open(2, "toolu_D")
	assert.Empty(t, f.pauses)
	assert.Equal(t, agentStateWorking, f.state())
	assert.Equal(t, db.PermissionAnsweredOnMac, f.status("toolu_D"))
}

// Another parallel tool's result or a subagent's event leaves the open dialog;
// its own result (granted, denied or timed out) ends it.
func TestProj11_OnlyItsOwnResultClearsATerminalDialog(t *testing.T) {
	for _, own := range []string{"PostToolUse", "PostToolUseFailure"} {
		t.Run(own, func(t *testing.T) {
			f := newDialogFixture(t)
			f.open(2, "toolu_D")
			f.hook(6, toolEventPayload("PostToolUse", "toolu_B", f.transcript, ""))
			f.hook(7, toolEventPayload("PostToolUseFailure", "toolu_C", f.transcript, ""))
			f.hook(8, toolEventPayload("PreToolUse", "toolu_E", f.transcript, ""))
			f.hook(9, toolEventPayload("PostToolUse", "toolu_S", f.transcript, "agent-1"))
			f.hook(10, interruptedCall(toolEventPayload("PostToolUseFailure", "toolu_S2", f.transcript, "agent-1")))
			f.requireOpen("toolu_D")

			f.hook(300, f.dialogPayload(own, accessTool, "toolu_D", ""))
			assert.Equal(t, agentStateWorking, f.state())
			assert.Equal(t, db.PermissionAnsweredOnMac, f.status("toolu_D"))
		})
	}
}

// A parallel tool that ends inside the delay does not keep the dialog from
// showing.
func TestProj11_TerminalDialogShowsOverANewerState(t *testing.T) {
	f := newDialogFixture(t)
	f.during = func() { f.hook(4, toolEventPayload("PostToolUse", "toolu_B", f.transcript, "")) }
	f.open(2, "toolu_D")
	f.requireOpen("toolu_D")
}

func TestTerminalDialog_TwoDialogsEachHold(t *testing.T) {
	f := newDialogFixture(t)
	f.open(2, "toolu_D")
	f.hook(3, f.dialogPayload("PreToolUse", fullControlTool, "toolu_F", ""))
	f.hook(8, f.dialogPayload("PostToolUse", accessTool, "toolu_D", ""))
	f.requireOpen("toolu_F")
	f.hook(9, f.dialogPayload("PostToolUse", fullControlTool, "toolu_F", ""))
	assert.Equal(t, agentStateWorking, f.state())
}

// An ordinary prompt beside the dialog neither closes it nor is left pending
// once its tool ran: the permission-wait hook would wait on it for a day.
func TestProj21_OrdinaryPromptBesideATerminalDialog(t *testing.T) {
	f := newDialogFixture(t)
	f.open(2, "toolu_D")
	id, err := f.database.OpenPermissionRequest(f.row, f.pid, briefLaunchID, "Bash", "ls", false,
		f.base.Add(6*time.Second), db.AgentOrder{})
	require.NoError(t, err)
	f.requireOpen("toolu_D")
	stateAt := func() time.Time {
		s, err := f.database.GetTerminalSession(f.row)
		require.NoError(t, err)
		return s.AgentStateAt.UTC()
	}
	assert.Equal(t, f.base.Add(6*time.Second).UTC().Truncate(time.Millisecond), stateAt(), "the card reads the new prompt")

	f.hook(7, toolEventPayload("PostToolUse", "toolu_B", f.transcript, ""))
	f.requireOpen("toolu_D")
	assert.Equal(t, db.PermissionAnsweredOnMac, permissionStatus(t, f.database, id))
	assert.Equal(t, f.base.Add(7*time.Second).UTC().Truncate(time.Millisecond), stateAt(), "the card reads the dialog again")
}

// Only a tool's result ends the ordinary prompt behind a dialog, a subagent's
// result as well; the start of another tool does not.
func TestTerminalDialog_WhatEndsAPromptBehindIt(t *testing.T) {
	f := newDialogFixture(t)
	f.open(2, "toolu_D")
	id, err := f.database.OpenPermissionRequest(f.row, f.pid, briefLaunchID, "Bash", "ls", false,
		f.base.Add(6*time.Second), db.AgentOrder{})
	require.NoError(t, err)
	f.hook(7, toolEventPayload("PreToolUse", "toolu_B", f.transcript, ""))
	assert.Equal(t, db.PermissionPending, permissionStatus(t, f.database, id))
	f.hook(8, toolEventPayload("PostToolUse", "toolu_S", f.transcript, "agent-1"))
	assert.Equal(t, db.PermissionAnsweredOnMac, permissionStatus(t, f.database, id))
	f.requireOpen("toolu_D")
}

// Everything that ends the turn closes the dialog: no result may ever come
// after an Esc.
func TestTerminalDialog_TheTurnsEndClears(t *testing.T) {
	for name, tc := range map[string]struct {
		end   func(f *dialogFixture, sec int)
		state string
	}{
		"Stop": {func(f *dialogFixture, sec int) { f.stop(sec) }, agentStateWaiting},
		"StopFailure": {func(f *dialogFixture, sec int) {
			f.hook(sec, statePayload("StopFailure", briefLaunchID, ""))
		}, agentStateWaiting},
		"prompt": {func(f *dialogFixture, sec int) {
			f.hook(sec, statePayload("UserPromptSubmit", briefLaunchID, ""))
		}, agentStateWorking},
		"idle notice": {func(f *dialogFixture, sec int) {
			f.hook(sec, statePayload("Notification", briefLaunchID, "idle_prompt"))
		}, agentStateWaiting},
		"interrupted parallel tool": {func(f *dialogFixture, sec int) {
			f.hookErr(sec, interruptedCall(toolEventPayload("PostToolUseFailure", "toolu_B", f.transcript, "")))
		}, agentStateWaiting},
		"interrupted own call": {func(f *dialogFixture, sec int) {
			f.hookErr(sec, interruptedCall(f.dialogPayload("PostToolUseFailure", accessTool, "toolu_D", "")))
		}, agentStateWaiting},
		"resume": {func(f *dialogFixture, sec int) {
			f.at(sec)
			runBriefHook(f.t, f.pid, `{"session_id":"`+briefLaunchID+`","source":"resume","hook_event_name":"SessionStart"}`)
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDialogFixture(t)
			f.open(2, "toolu_D")
			f.requireOpen("toolu_D")
			tc.end(f, 60)
			assert.Equal(t, tc.state, f.state())
			assert.Equal(t, db.PermissionAnsweredOnMac, f.status("toolu_D"))
		})
		t.Run(name+" inside the delay", func(t *testing.T) {
			f := newDialogFixture(t)
			f.during = func() { tc.end(f, 4) }
			f.open(2, "toolu_D")
			assert.Equal(t, tc.state, f.state())
			assert.Equal(t, db.PermissionAnsweredOnMac, f.status("toolu_D"))
		})
	}
}

// A start's hook that runs after its turn ended opens nothing.
func TestTerminalDialog_LateStartOfAnEndedTurn(t *testing.T) {
	f := newDialogFixture(t)
	appendTranscript(t, f.transcript, transcriptToolUse("toolu_D"), transcriptReply("done"))
	f.stop(5)
	f.open(2, "toolu_D")
	f.open(6, "toolu_D") // the hook's process itself started late
	assert.Empty(t, f.pauses)
	assert.Equal(t, agentStateWaiting, f.state())
	assert.Empty(t, f.status("toolu_D"))
}

// A subagent's dialog is on the same screen: it opens and ends the same way.
func TestProj11_SubagentsTerminalDialogShowsAndEnds(t *testing.T) {
	f := newDialogFixture(t)
	f.hook(2, f.dialogPayload("PreToolUse", accessTool, "toolu_D", "agent-1"))
	f.requireOpen("toolu_D")
	f.hook(6, f.dialogPayload("PostToolUse", accessTool, "toolu_D", "agent-1"))
	assert.Equal(t, agentStateWorking, f.state())

	f.hook(7, f.dialogPayload("PreToolUse", accessTool, "toolu_E", "agent-1"))
	f.requireOpen("toolu_E")
	f.hook(11, interruptedCall(f.dialogPayload("PostToolUseFailure", accessTool, "toolu_E", "agent-1")))
	assert.Equal(t, db.PermissionAnsweredOnMac, f.status("toolu_E"))
	assert.Equal(t, agentStateWorking, f.state(), "the main agent works on")
}

// The owner's Esc on a subagent's dialog writes `working` over the approval, so
// the permission-wait hook of an ordinary prompt open beside it reads the prompt
// as answered on the Mac.
func TestProj11_SubagentsInterruptedTerminalDialogClosesAParallelPrompt(t *testing.T) {
	f := newDialogFixture(t)
	f.hook(2, f.dialogPayload("PreToolUse", accessTool, "toolu_D", "agent-1"))
	id, err := f.database.OpenPermissionRequest(f.row, f.pid, briefLaunchID, "Bash", "ls", false,
		f.base.Add(6*time.Second), db.AgentOrder{})
	require.NoError(t, err)
	wait := func() bool {
		var stderr bytes.Buffer
		decision, done, err := checkPermissionRequest(&stderr, f.database, id, f.pid, briefLaunchID)
		require.NoError(t, err)
		assert.Empty(t, decision)
		return done
	}
	require.False(t, wait(), "both are open")

	f.hook(8, interruptedCall(f.dialogPayload("PostToolUseFailure", accessTool, "toolu_D", "agent-1")))
	assert.Equal(t, db.PermissionAnsweredOnMac, f.status("toolu_D"))
	assert.Equal(t, agentStateWorking, f.state())
	assert.True(t, wait())
	assert.Equal(t, db.PermissionAnsweredOnMac, permissionStatus(t, f.database, id))
}

// A nested claude that inherited the row's variable moves nothing.
func TestTerminalDialog_ForeignConversation(t *testing.T) {
	f := newDialogFixture(t)
	other := strings.Replace(f.dialogPayload("PreToolUse", accessTool, "toolu_D", ""), briefLaunchID,
		"99999999-0000-4000-8000-000000000001", 1)
	f.hook(2, other)
	assert.Empty(t, f.pauses)
	assert.Zero(t, permissionRequestCount(t, f.database))
	assert.Equal(t, agentStateWorking, f.state())
}

// The approval write lost midway (a busy database, a killed hook): one stderr
// line; the request stays, so lines are still held, and the call's result ends
// it.
func TestTerminalDialog_LostApprovalWrite(t *testing.T) {
	f := newDialogFixture(t)
	orig := setTerminalAgentState
	t.Cleanup(func() { setTerminalAgentState = orig })
	f.during = func() {
		setTerminalAgentState = func(*db.DB, int64, int64, string, string, time.Time, string, *db.AgentFailure, bool,
			db.AgentOrder) (bool, error) {
			return false, errors.New("disk I/O error")
		}
	}
	errOut := f.hookErr(2, f.dialogPayload("PreToolUse", accessTool, "toolu_D", ""))
	assert.Equal(t, 1, strings.Count(errOut, "\n"), errOut)
	assert.Contains(t, errOut, "disk I/O error")
	assert.Equal(t, db.PermissionPending, f.status("toolu_D"))
	setTerminalAgentState = orig
	f.hook(9, f.dialogPayload("PostToolUse", accessTool, "toolu_D", ""))
	assert.Equal(t, db.PermissionAnsweredOnMac, f.status("toolu_D"))
	assert.Equal(t, agentStateWorking, f.state())
}

// The main agent's Stop leaves the dialog of a background subagent that works
// on: Needs approval comes back over the Stop's `waiting`. Every other dialog
// ends with the turn.
func TestProj11_StopKeepsARunningSubagentsTerminalDialog(t *testing.T) {
	const running = `[{"id":"agent-1","type":"subagent"}]`
	f := newDialogFixture(t)
	f.open(2, "toolu_M")
	f.hook(3, f.dialogPayload("PreToolUse", accessTool, "toolu_D", "agent-1"))
	f.hook(4, f.dialogPayload("PreToolUse", accessTool, "toolu_X", "agent-2"))
	f.stopWith(20, running)
	f.requireOpen("toolu_D")
	assert.Equal(t, db.PermissionAnsweredOnMac, f.status("toolu_M"), "the main agent's")
	assert.Equal(t, db.PermissionAnsweredOnMac, f.status("toolu_X"), "a subagent the Stop does not list")

	f.hook(30, f.dialogPayload("PostToolUse", accessTool, "toolu_D", "agent-1"))
	assert.Equal(t, db.PermissionAnsweredOnMac, f.status("toolu_D"))
	assert.NotEqual(t, agentStateApproval, f.state())
}

// A failed main turn lists no tasks: the dialog of a subagent whose turn has
// not ended stays and Needs approval comes back; a subagent's that ended and
// the main agent's end with the turn.
func TestProj11_StopFailureKeepsARunningSubagentsTerminalDialog(t *testing.T) {
	f := newDialogFixture(t)
	f.hook(2, subagentStart("agent-1", "general-purpose"))
	f.hook(3, subagentStart("agent-2", "general-purpose"))
	f.hook(4, f.dialogPayload("PreToolUse", accessTool, "toolu_D", "agent-1"))
	f.hook(5, f.dialogPayload("PreToolUse", accessTool, "toolu_X", "agent-2"))
	f.open(6, "toolu_M")
	f.hook(10, subagentStop("agent-2", "general-purpose", ""))
	f.hook(20, statePayload("StopFailure", briefLaunchID, ""))
	f.requireOpen("toolu_D")
	assert.Equal(t, db.PermissionAnsweredOnMac, f.status("toolu_X"), "an ended subagent's")
	assert.Equal(t, db.PermissionAnsweredOnMac, f.status("toolu_M"), "the main agent's")

	f.hook(30, f.dialogPayload("PostToolUse", accessTool, "toolu_D", "agent-1"))
	assert.Equal(t, db.PermissionAnsweredOnMac, f.status("toolu_D"))
	assert.NotEqual(t, agentStateApproval, f.state())
}

// With the agent turns unreadable the failed turn is still recorded: one
// stderr line, the main agent's dialog closed, a subagent's kept.
func TestTerminalDialog_StopFailureWithTheTurnsUnread(t *testing.T) {
	f := newDialogFixture(t)
	f.hook(4, f.dialogPayload("PreToolUse", accessTool, "toolu_D", "agent-1"))
	f.open(6, "toolu_M")
	orig := readTerminalAgentTurns
	t.Cleanup(func() { readTerminalAgentTurns = orig })
	readTerminalAgentTurns = func(*db.DB, int64) (db.AgentTurns, error) { return nil, errors.New("turns unreadable") }
	errOut := f.hookErr(20, statePayload("StopFailure", briefLaunchID, ""))
	assert.Equal(t, 1, strings.Count(errOut, "\n"), errOut)
	assert.Contains(t, errOut, "turns unreadable")
	f.requireOpen("toolu_D")
	assert.Equal(t, db.PermissionAnsweredOnMac, f.status("toolu_M"))
}

// v1 limit: an interrupted main-thread tool ends a background subagent's
// dialog too, since a foreground one cannot be told apart from it.
func TestTerminalDialog_InterruptEndsASubagentsToo(t *testing.T) {
	f := newDialogFixture(t)
	f.hook(2, subagentStart("agent-1", "general-purpose"))
	f.hook(4, f.dialogPayload("PreToolUse", accessTool, "toolu_D", "agent-1"))
	f.hookErr(20, interruptedCall(toolEventPayload("PostToolUseFailure", "toolu_B", f.transcript, "")))
	assert.Equal(t, db.PermissionAnsweredOnMac, f.status("toolu_D"))
	assert.Equal(t, agentStateWaiting, f.state())
}

// runningSubagents: listed, or launched under a listed one, and the turn not
// ended.
func TestTerminalDialog_RunningSubagents(t *testing.T) {
	tasks := backgroundTasks{Present: true, List: []sessionagent.BackgroundTask{
		{ID: "listed", Type: "subagent"}, {ID: "ended", Type: "subagent"}, {ID: "shell", Type: "shell"},
	}}
	turns := db.AgentTurns{
		"listed":       {Start: "2026-01-01T00:00:01.000Z"},
		"ended":        {Start: "2026-01-01T00:00:01.000Z", Stop: "2026-01-01T00:00:02.000Z"},
		"nested ended": {Start: "2026-01-01T00:00:01.000Z", Stop: "2026-01-01T00:00:02.000Z"},
	}
	parents := map[string]string{
		"nested": "listed", "nested twice": "nested", "nested ended": "listed", "under a foreground one": "foreground",
	}
	runs := runningSubagents(tasks, turns, func(id string) string { return parents[id] })
	for id, want := range map[string]bool{
		"listed": true, "ended": false, "shell": false,
		"nested": true, "nested twice": true, "nested ended": false,
		"foreground": false, "under a foreground one": false,
	} {
		assert.Equal(t, want, runs(id), id)
	}
}

// Such a dialog ends with a later Stop that no longer lists its subagent, and
// with the idle notice, which Claude Code holds back while subagents work.
func TestTerminalDialog_KeptDialogEnds(t *testing.T) {
	for name, end := range map[string]func(f *dialogFixture){
		"a later Stop": func(f *dialogFixture) { f.stopWith(40, `[]`) },
		"idle notice": func(f *dialogFixture) {
			f.hook(40, statePayload("Notification", briefLaunchID, "idle_prompt"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDialogFixture(t)
			f.hook(3, f.dialogPayload("PreToolUse", accessTool, "toolu_D", "agent-1"))
			f.stopWith(20, `[{"id":"agent-1","type":"subagent"}]`)
			f.requireOpen("toolu_D")
			end(f)
			assert.Equal(t, db.PermissionAnsweredOnMac, f.status("toolu_D"))
			assert.Equal(t, agentStateWaiting, f.state())
		})
	}
}

// A Stop inside the delay shows nothing yet: the dialog's own hook does.
func TestTerminalDialog_StopInsideASubagentsDelay(t *testing.T) {
	f := newDialogFixture(t)
	f.during = func() {
		f.stopWith(4, `[{"id":"agent-1","type":"subagent"}]`)
		assert.Equal(t, agentStateWaiting, f.state(), "no flash")
		assert.Equal(t, db.PermissionPending, f.status("toolu_D"))
	}
	f.hook(3, f.dialogPayload("PreToolUse", accessTool, "toolu_D", "agent-1"))
	f.requireOpen("toolu_D")
}

// A start's hook of the ended run that lands between SessionStart's first
// close and its writes leaves no open request behind.
func TestTerminalDialog_StartBesideSessionStart(t *testing.T) {
	f := newDialogFixture(t)
	orig := switchTerminalAgentSessionID
	t.Cleanup(func() { switchTerminalAgentSessionID = orig })
	switchTerminalAgentSessionID = func(d *db.DB, id, workbenchID int64, sessionID string) (bool, error) {
		f.open(5, "toolu_D")
		f.requireOpen("toolu_D")
		f.at(6)
		return orig(d, id, workbenchID, sessionID)
	}
	f.at(5)
	runBriefHook(t, f.pid, `{"session_id":"`+briefClearedID+`","source":"resume","hook_event_name":"SessionStart"}`)
	assert.Equal(t, db.PermissionAnsweredOnMac, f.status("toolu_D"))
	assert.NotEqual(t, agentStateApproval, f.state())
}

// Only Claude Code opens a dialog: the same call in another agent's state
// hook stores no request, waits for nothing and leaves the row as it was; so
// does Claude Code's own hook line run by Copilot from a trusted folder.
func TestTerminalDialog_OnlyClaudeCodeOpensOne(t *testing.T) {
	orig := terminalDialogPause
	terminalDialogPause = func(time.Duration) { t.Error("the hook waited") }
	t.Cleanup(func() { terminalDialogPause = orig })
	snake := func(session string) string {
		return `{"hook_event_name":"PreToolUse","session_id":"` + session + `","cwd":"/tmp/acme","tool_use_id":"toolu_D","tool_name":"` +
			accessTool + `","tool_input":{"apps":["Notes"]}}`
	}
	camel := `{"sessionId":"` + copilotSessionID + `","timestamp":0,"cwd":"/tmp/acme","toolCallId":"toolu_D","toolName":"` + accessTool + `","toolArgs":{}}`
	for name, tc := range map[string]struct {
		row    func(t *testing.T) (*db.DB, int64, int64)
		agent  string
		inputs []string
	}{
		"codex": {func(t *testing.T) (*db.DB, int64, int64) { return codexRowFixture(t, briefLaunchID) }, "codex", []string{snake(briefLaunchID)}},
		"copilot": {func(t *testing.T) (*db.DB, int64, int64) {
			database, pid, _ := briefSessionFixture(t)
			return database, pid, copilotRowIn(t, database, pid)
		}, "copilot", []string{snake(copilotSessionID), camel}},
		"claude's hook under copilot": {func(t *testing.T) (*db.DB, int64, int64) {
			database, pid, _ := briefSessionFixture(t)
			return database, pid, copilotRowIn(t, database, pid)
		}, "claude", []string{snake(copilotSessionID)}},
		"opencode": {openCodeRow, "opencode", []string{snake(openCodeSession),
			`{"event":"tool.execute.before","session_id":"` + openCodeSession + `","cwd":"/tmp/acme","payload":{"tool":"` + accessTool + `","id":"toolu_D","input":{}}}`}},
	} {
		t.Run(name, func(t *testing.T) {
			database, pid, row := tc.row(t)
			before := rowSnapshot(t, database, row)
			for _, in := range tc.inputs {
				runCodexHook(t, in, "hook", "--agent", tc.agent, "--workbench", strconv.FormatInt(pid, 10), "session-state")
			}
			var n int
			require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM permission_requests`).Scan(&n))
			assert.Zero(t, n)
			assert.Equal(t, before, rowSnapshot(t, database, row))
		})
	}
}
