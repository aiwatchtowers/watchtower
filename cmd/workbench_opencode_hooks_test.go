package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/harness/opencode"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionline"
	"watchtower/internal/sessionstate"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
	"watchtower/internal/workbenchmethod"
)

// openCodeChild is a subagent's session: it speaks in the payload only.
const openCodeChild = "ses_00000000000000000000CHILD0"

// openCodeRow is an OpenCode session's row, named by the hook env, its folder
// "/tmp/acme".
func openCodeRow(t *testing.T) (database *db.DB, pid, row int64) {
	t.Helper()
	database = writeActionsConfig(t)
	pid, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	row = insertHookRow(t, database, pid, string(opencode.ID))
	_, err = database.Exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, openCodeSession, row)
	require.NoError(t, err)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	watchedRun(t)
	return database, pid, row
}

// watchedRun gives the hooks the environment of a run its session host watches.
func watchedRun(t *testing.T) {
	t.Helper()
	t.Setenv(sessionhost.RunTokenEnv, "t1")
	t.Setenv(sessionhost.RunWatchedEnv, "t1")
}

// envelope is the plugin's hook input (plugin/watchtower/index.ts): state ""
// is left out, as the plugin does.
func envelope(t *testing.T, event, state, payload string, extra ...string) string {
	t.Helper()
	m := map[string]any{"event": event, "session_id": openCodeSession, "cwd": "/tmp/acme", "tool_guard": true}
	if state != "" {
		m["state"] = state
	}
	if payload != "" {
		m["payload"] = json.RawMessage(payload)
	}
	for i := 0; i+1 < len(extra); i += 2 {
		m[extra[i]] = extra[i+1]
	}
	raw, err := json.Marshal(m)
	require.NoError(t, err)
	return string(raw)
}

func runOpenCodeHook(t *testing.T, hook, input string) (stdout, stderr string, err error) {
	t.Helper()
	rootCmd.SetIn(strings.NewReader(input))
	defer rootCmd.SetIn(nil)
	return runWorkbench(t, "hook", "--agent", string(opencode.ID), hook)
}

func openCodeState(t *testing.T, event, state, payload string, extra ...string) {
	t.Helper()
	out, errOut, err := runOpenCodeHook(t, "session-state", envelope(t, event, state, payload, extra...))
	require.NoError(t, err)
	assert.Empty(t, out)
	assert.Empty(t, errOut)
}

func shellCall(command string) string {
	raw, _ := json.Marshal(map[string]any{"tool": "shell", "sessionID": openCodeSession, "id": "call_1", "input": map[string]string{"command": command}})
	return string(raw)
}

func shellAsk(commands ...string) string {
	raw, _ := json.Marshal(map[string]any{"sessionID": openCodeSession, "agent": "build", "action": "shell", "resources": commands})
	return string(raw)
}

const (
	ownEvent   = `{"sessionID":"` + openCodeSession + `"}`
	childEvent = `{"sessionID":"` + openCodeChild + `"}`
)

// Every state the plugin sends reaches the row through the real command; the
// approval clears on `working`, whoever's prompt it was.
func TestOpenCodeSessionStateHook(t *testing.T) {
	database, _, row := openCodeRow(t)
	stepClock(t)
	for _, s := range []struct{ event, state, payload, want string }{
		{"session.execution.started", "working", ownEvent, "working"},
		{"permission.asked", "approval", ownEvent, "approval"},
		{"permission.replied", "working", ownEvent, "working"},
		{"permission.asked", "approval", childEvent, "approval"},
		{"permission.replied", "working", childEvent, "working"},
		{"form.created", "approval", ownEvent, "approval"},
		{"form.replied", "working", ownEvent, "working"},
		{"form.created", "approval", childEvent, "approval"},
		{"form.cancelled", "working", childEvent, "working"},
		{"session.execution.interrupted", "idle", ownEvent, "waiting"},
		{"an.event.of.tomorrow", "", ownEvent, "waiting"},
		{"session.execution.started", "a state of tomorrow", ownEvent, "waiting"},
	} {
		openCodeState(t, s.event, s.state, s.payload)
		assert.Equal(t, s.want, storedAgentState(t, database, row), s.event)
	}
	s, err := database.GetTerminalSession(row)
	require.NoError(t, err)
	assert.Equal(t, openCodeSession, s.AgentSessionID.String, "a hook never changes the row's session id")
}

// The parent's turn ended with a child still running: the plugin sends
// "working" and no Stop, and the row stays working until the real end.
func TestOpenCodeIdleWithRunningChildStaysWorking(t *testing.T) {
	database, _, row := openCodeRow(t)
	stepClock(t)
	openCodeState(t, "session.execution.started", "working", ownEvent)
	openCodeState(t, "session.execution.succeeded", "working", ownEvent)
	assert.Equal(t, "working", storedAgentState(t, database, row))
	openCodeState(t, "session.execution.succeeded", "working", childEvent)
	assert.Equal(t, "working", storedAgentState(t, database, row))
	_, errOut, err := runOpenCodeHook(t, "ask-guard-stop", envelope(t, "session.execution.succeeded", "", ownEvent))
	require.NoError(t, err, errOut)
	assert.Equal(t, "waiting", storedAgentState(t, database, row))
}

// A hook that took the clock first and wrote last loses to the newer one.
func TestOpenCodeLateStateHookLoses(t *testing.T) {
	database, _, row := openCodeRow(t)
	_, at := hookClock(t)
	at(5)
	openCodeState(t, "permission.asked", "approval", ownEvent)
	at(1)
	openCodeState(t, "session.execution.started", "working", ownEvent)
	assert.Equal(t, "approval", storedAgentState(t, database, row))
}

// The plugin ends the turn itself when the stop hook did not: the exit code
// says so, 1 and never 2 (a refusal). A recorded end and a block are 0.
func TestOpenCodeStopHookExitCode(t *testing.T) {
	stop := func(t *testing.T, extra ...string) string {
		return envelope(t, "session.execution.succeeded", "", ownEvent, extra...)
	}
	refused := func(t *testing.T, input string) string {
		t.Helper()
		out, errOut, err := runOpenCodeHook(t, "ask-guard-stop", input)
		var ec *exitCodeError
		require.ErrorAs(t, err, &ec, errOut)
		assert.Equal(t, 1, ec.code)
		assert.Empty(t, out)
		return errOut
	}
	t.Run("recorded", func(t *testing.T) {
		database, _, row := openCodeRow(t)
		out, errOut, err := runOpenCodeHook(t, "ask-guard-stop", stop(t))
		require.NoError(t, err, errOut)
		assert.Empty(t, out)
		assert.Equal(t, "waiting", storedAgentState(t, database, row))
	})
	t.Run("held back by a newer state", func(t *testing.T) {
		database, _, row := openCodeRow(t)
		_, at := hookClock(t)
		at(5)
		openCodeState(t, "session.execution.started", "working", ownEvent)
		at(1)
		_, errOut, err := runOpenCodeHook(t, "ask-guard-stop", stop(t))
		require.NoError(t, err, errOut)
		assert.Equal(t, "working", storedAgentState(t, database, row))
	})
	t.Run("blocked", func(t *testing.T) {
		database, _, row := openCodeRow(t)
		useAskGuardGen(t, &stubAskGuardGen{reply: e1Verdict})
		out, errOut, err := runOpenCodeHook(t, "ask-guard-stop", stop(t, "last_assistant_message", e1Message))
		require.NoError(t, err, errOut)
		assert.Contains(t, out, `"decision":"block"`)
		assert.Empty(t, storedAgentState(t, database, row), "the turn goes on")
	})
	t.Run("another session's", func(t *testing.T) {
		database, _, row := openCodeRow(t)
		errOut := refused(t, stop(t, "session_id", openCodeChild))
		assert.Contains(t, errOut, "opencode Stop state ignored")
		assert.Empty(t, storedAgentState(t, database, row))
	})
	t.Run("unreadable input", func(t *testing.T) {
		openCodeRow(t)
		refused(t, "[]")
	})
	t.Run("no input", func(t *testing.T) {
		openCodeRow(t)
		refused(t, "")
	})
	t.Run("no database", func(t *testing.T) {
		openCodeRow(t)
		brokenConfig(t)
		refused(t, stop(t))
	})
	t.Run("the write fails", func(t *testing.T) {
		database, _, _ := openCodeRow(t)
		_, err := database.Exec(`CREATE TRIGGER refuse BEFORE UPDATE ON terminal_sessions BEGIN SELECT RAISE(ABORT, 'refused'); END`)
		require.NoError(t, err)
		assert.Contains(t, refused(t, stop(t)), "session state not recorded")
	})
}

// failedEvent is the session's own failed turn; the message is the
// provider's text.
const failedEvent = `{"sessionID":"` + openCodeSession + `","error":{"type":"provider.free-limit","message":"key sk-secret","response":{"body":"sk-secret"}}}`

// openCodeFailure is the row's failure, nil when none is stored.
func openCodeFailure(t *testing.T, database *db.DB, row int64) *db.AgentFailure {
	t.Helper()
	s, err := database.GetTerminalSession(row)
	require.NoError(t, err)
	return s.AgentFailure
}

// openCodeFailedStop is the stop hook of a failed turn.
func openCodeFailedStop(t *testing.T, extra ...string) (stdout string, err error) {
	t.Helper()
	stdout, _, err = runOpenCodeHook(t, "ask-guard-stop", envelope(t, "session.execution.failed", "", failedEvent, extra...))
	return stdout, err
}

// A failed turn is stored as Claude Code's StopFailure is: `waiting` with the
// failure of the same time and its type, never the provider's text. The next
// turn clears it; an interrupted turn and a subagent's failure set none.
func TestOpenCodeFailedTurnIsAFailure(t *testing.T) {
	database, _, row := openCodeRow(t)
	stepClock(t)
	for name, end := range map[string]func(){
		"the stop hook": func() {
			out, err := openCodeFailedStop(t)
			require.NoError(t, err)
			assert.Empty(t, out)
		},
		"the plugin's own end": func() { openCodeState(t, "session.execution.failed", "idle", failedEvent) },
	} {
		openCodeState(t, "session.execution.started", "working", ownEvent)
		assert.Nil(t, openCodeFailure(t, database, row), name)
		end()
		assert.Equal(t, "waiting", storedAgentState(t, database, row), name)
		f := openCodeFailure(t, database, row)
		require.NotNil(t, f, name)
		assert.Equal(t, "free_limit", f.Error, name)
		s, err := database.GetTerminalSession(row)
		require.NoError(t, err)
		assert.Equal(t, db.AgentStateStamp(s.AgentStateAt), f.At, name)
	}
	at := openCodeFailure(t, database, row).At
	openCodeState(t, "session.execution.failed", "idle", failedEvent)
	assert.Equal(t, at, openCodeFailure(t, database, row).At, "a repeat keeps the time")

	openCodeState(t, "session.execution.started", "working", ownEvent)
	openCodeState(t, "session.execution.failed", "working", childEvent)
	assert.Equal(t, "working", storedAgentState(t, database, row), "the parent goes on")
	assert.Nil(t, openCodeFailure(t, database, row))
	openCodeState(t, "session.execution.interrupted", "idle", ownEvent)
	assert.Equal(t, "waiting", storedAgentState(t, database, row))
	assert.Nil(t, openCodeFailure(t, database, row))
}

// The guard holds for a failed turn. While its re-prompt is on the way the
// row is not failed; the turn after it is never sent back, so it ends failed.
func TestOpenCodeFailedTurnIsSentBackOnce(t *testing.T) {
	database, _, row := openCodeRow(t)
	stepClock(t)
	useAskGuardGen(t, &stubAskGuardGen{reply: e1Verdict})
	openCodeState(t, "session.execution.started", "working", ownEvent)
	out, err := openCodeFailedStop(t, "last_assistant_message", e1Message)
	require.NoError(t, err)
	assert.Contains(t, out, `"decision":"block"`)
	assert.Equal(t, "working", storedAgentState(t, database, row))
	assert.Nil(t, openCodeFailure(t, database, row))

	in := strings.Replace(envelope(t, "session.execution.failed", "", failedEvent, "last_assistant_message", e1Message),
		`"event":`, `"stop_hook_active":true,"event":`, 1)
	out, errOut, err := runOpenCodeHook(t, "ask-guard-stop", in)
	require.NoError(t, err, errOut)
	assert.Empty(t, out)
	require.NotNil(t, openCodeFailure(t, database, row))
}

// The writers of the failure race by the time their hook started: a late
// failure loses to the next turn and to a relaunch, and a write that failed
// is made up for by the plugin's own end.
func TestOpenCodeLateFailureLoses(t *testing.T) {
	t.Run("to the next turn", func(t *testing.T) {
		database, _, row := openCodeRow(t)
		_, at := hookClock(t)
		at(5)
		openCodeState(t, "session.execution.started", "working", ownEvent)
		at(1)
		_, err := openCodeFailedStop(t)
		require.NoError(t, err)
		openCodeState(t, "session.execution.failed", "idle", failedEvent)
		assert.Equal(t, "working", storedAgentState(t, database, row))
		assert.Nil(t, openCodeFailure(t, database, row))
	})
	t.Run("to a relaunch, which clears the last run's", func(t *testing.T) {
		database, _, row := openCodeRow(t)
		base, at := hookClock(t)
		at(1)
		_, err := openCodeFailedStop(t)
		require.NoError(t, err)
		require.NotNil(t, openCodeFailure(t, database, row))
		require.NoError(t, database.StartHookPluginRun(row, openCodeSession, base.Add(10*time.Second)))
		assert.Nil(t, openCodeFailure(t, database, row))
		at(2)
		_, err = openCodeFailedStop(t)
		require.NoError(t, err)
		assert.Empty(t, storedAgentState(t, database, row))
		assert.Nil(t, openCodeFailure(t, database, row))
	})
	t.Run("a write that failed is sent again", func(t *testing.T) {
		database, _, row := openCodeRow(t)
		stepClock(t)
		_, err := database.Exec(`CREATE TRIGGER refuse BEFORE UPDATE ON terminal_sessions BEGIN SELECT RAISE(ABORT, 'refused'); END`)
		require.NoError(t, err)
		_, err = openCodeFailedStop(t)
		var ec *exitCodeError
		require.ErrorAs(t, err, &ec)
		assert.Equal(t, 1, ec.code, "the plugin then ends the turn itself")
		_, err = database.Exec(`DROP TRIGGER refuse`)
		require.NoError(t, err)
		openCodeState(t, "session.execution.failed", "idle", failedEvent)
		require.NotNil(t, openCodeFailure(t, database, row))
	})
}

// A block that did not reach the agent ends nothing.
func TestOpenCodeStopHookUnprintedBlockIsNoEnd(t *testing.T) {
	openCodeRow(t)
	useAskGuardGen(t, &stubAskGuardGen{reply: e1Verdict})
	in := envelope(t, "session.execution.succeeded", "", ownEvent, "last_assistant_message", e1Message)
	r, w := io.Pipe()
	require.NoError(t, r.Close())
	assert.False(t, runCodexStopHook(context.Background(), hookModule(t, "opencode"), strings.NewReader(in), w, io.Discard, true))
}

// The same failures leave Codex's stop hook at exit 0, as before.
func TestCodexStopHookStillExitsZero(t *testing.T) {
	codexRowFixture(t, codexTUISession)
	for _, in := range []string{"[]", "", codexPayload(t, "stop", map[string]any{"session_id": "another"})} {
		rootCmd.SetIn(strings.NewReader(in))
		_, _, err := runWorkbench(t, "hook", "--agent", "codex", "ask-guard-stop")
		rootCmd.SetIn(nil)
		require.NoError(t, err)
	}
	_, errOut, err := runWorkbench(t, "hook", "--agent", "codex", "permission-evaluate")
	require.NoError(t, err)
	assert.Contains(t, errOut, "codex asks no permission question of a hook")
}

// armOpenCode writes the arming of the row, past the gate of the arm command.
func armOpenCode(t *testing.T, database *db.DB, row int64) {
	t.Helper()
	require.NoError(t, database.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: row, ArmedAt: time.Now(), ArmedBy: "cli"}))
}

// The guard refuses an armed session's dangerous command and every tool it
// cannot read, named; the same calls of a session not armed pass.
func TestOpenCodeWatchmanGuardHook(t *testing.T) {
	database, _, row := openCodeRow(t)
	guard := func(payload string) string {
		t.Helper()
		out, _, err := runOpenCodeHook(t, "watchman-guard", envelope(t, "tool.execute.before", "", payload))
		require.NoError(t, err)
		return guardDenial(t, out)
	}
	other := `{"tool":"a_tool","sessionID":"` + openCodeSession + `","id":"c","input":{}}`
	assert.Empty(t, guard(shellCall("gh release create v1")))
	assert.Empty(t, guard(other))
	armOpenCode(t, database, row)
	assert.Equal(t, "Parked for the owner: release — continue with other work", guard(shellCall("gh release create v1")))
	assert.Empty(t, guard(shellCall("go test ./internal/db")))
	assert.Equal(t, "Parked for the owner: unreadable — continue with other work", guard(other))
	items := guardItems(t)
	require.Len(t, items, 2)
	assert.True(t, strings.HasPrefix(items[1].Question, "unreadable — a_tool"), items[1].Question)
}

// unknownKindHarness speaks as another module under an id the registry does not know: the
// guard cannot read its calls either.
type unknownKindHarness struct{ harness.Harness }

func (unknownKindHarness) ID() harness.ID { return "newer" }

// sidecarDenials are the guard's answers to one call of h's agent when the
// database cannot be opened: by a sidecar with a target armed, by one that
// cannot be read, and by one that names the session.
func sidecarDenials(t *testing.T, h harness.Harness, input string, row int64) (target, broken, listed string) {
	t.Helper()
	run := func(sc watchmanact.Sidecar, scErr error) string {
		t.Helper()
		deps := defaultWatchmanGuardDeps()
		deps.open = func() (watchmanGuardStore, error) { return nil, errors.New("unable to open database file") }
		deps.sidecar = func() (watchmanact.Sidecar, error) { return sc, scErr }
		deps.branch = func(context.Context, string) string { return "feature/x" }
		var out, errOut bytes.Buffer
		runWatchmanGuard(strings.NewReader(input), &out, &errOut, h, deps)
		assert.Contains(t, errOut.String(), "the arm sidecar decides")
		return guardDenial(t, out.String())
	}
	return run(watchmanact.Sidecar{TargetsArmed: true}, nil),
		run(watchmanact.Sidecar{}, errors.New("not a readable file")),
		run(watchmanact.Sidecar{Sessions: []int64{row}}, nil)
}

const (
	deniedMainRef    = "Parked for the owner: main_ref — continue with other work"
	deniedUnreadable = "Parked for the owner: unreadable — continue with other work"
)

// Without the database an armed target, or a sidecar that cannot be read,
// arms an OpenCode session as it arms every other: its dangerous command and
// the tool the guard cannot read are refused, an ordinary command only when
// nothing can be read.
func TestWatchmanGuard_SidecarArmsOpenCode(t *testing.T) {
	_, _, row := openCodeRow(t)
	h := hookModule(t, "opencode")
	for _, tc := range []struct{ name, payload, target, broken, listed string }{
		{"a dangerous command", shellCall("git push origin main"), deniedMainRef, deniedUnreadable, deniedMainRef},
		{"a tool not read", `{"tool":"a_tool","sessionID":"` + openCodeSession + `","id":"c","input":{}}`,
			deniedUnreadable, deniedUnreadable, deniedUnreadable},
		{"an ordinary command", shellCall("go test ./internal/db"), "", deniedUnreadable, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, broken, listed := sidecarDenials(t, h, envelope(t, "tool.execute.before", "", tc.payload), row)
			assert.Equal(t, tc.target, target, "a target armed")
			assert.Equal(t, tc.broken, broken, "a sidecar that cannot be read")
			assert.Equal(t, tc.listed, listed, "the session listed")
		})
	}
}

// unguardedKindHarness speaks as another module under the id of a kind whose
// tool calls nothing checks.
type unguardedKindHarness struct{ harness.Harness }

func (unguardedKindHarness) ID() harness.ID { return "newagent" }

// Without the database an armed target, or a sidecar that cannot be read,
// arms every session but one of a kind Watchman takes none of; a session the
// sidecar names is armed whatever the kind of the agent calling.
func TestWatchmanGuard_SidecarArmsNoUnguardedKind(t *testing.T) {
	_, _, row := openCodeRow(t)
	module := func(id harness.ID) harness.Harness {
		h, err := harness.Lookup(id)
		require.NoError(t, err)
		return h
	}
	push := guardInput(t, "Bash", map[string]string{"command": "git push origin main"}, "/tmp/acme")
	openCodeOther := envelope(t, "tool.execute.before", "", `{"tool":"a_tool","sessionID":"`+openCodeSession+`","id":"c","input":{}}`)
	const mainRef, unreadable = deniedMainRef, deniedUnreadable
	// No shipped harness is Unguarded: OpenCode's calls under such a kind.
	prev := agentkind.Registry()
	t.Cleanup(agentkind.KeepView())
	agentkind.SetView(func() []agentkind.Descriptor {
		return append(append([]agentkind.Descriptor(nil), prev...),
			agentkind.Descriptor{Kind: "newagent", Label: "new-cli", DisplayName: "New", Unguarded: true})
	})
	cases := []struct {
		name  string
		h     harness.Harness
		input string
		// want by the sidecar: a target armed, unreadable, the session listed.
		target, broken, listed string
	}{
		{"unguarded kind", unguardedKindHarness{module(opencode.ID)}, openCodeOther, "", "", unreadable},
		{"opencode", module(opencode.ID), openCodeOther, unreadable, unreadable, unreadable},
		{"claude", module(harness.ID(agentkind.Claude)), push, mainRef, unreadable, mainRef},
		{"codex", module(harness.ID(agentkind.Codex)), push, mainRef, unreadable, mainRef},
		{"unknown kind", unknownKindHarness{module(harness.ID(agentkind.Claude))}, push, unreadable, unreadable, unreadable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target, broken, listed := sidecarDenials(t, tc.h, tc.input, row)
			assert.Equal(t, tc.target, target)
			assert.Equal(t, tc.broken, broken)
			assert.Equal(t, tc.listed, listed)
		})
	}
}

// openCodeQuestion is the question tool's call with its input as captured
// (testdata/l1live/C-hook-payloads.jsonl).
const openCodeQuestion = `{"tool":"question","sessionID":"` + openCodeSession + `","agent":"build","id":"c","codemode":false,` +
	`"input":{"questions":[{"question":"Which one?","header":"Pick","options":[{"label":"First","description":"a"},` +
	`{"label":"Second","description":"b"}]}]}}`

// The ask guard refuses OpenCode's question tool by the workbench's mode, as
// it refuses Codex's request_user_input (PROJ-13), in the form the plugin
// reads; every other tool passes.
func TestOpenCodeAskGuard(t *testing.T) {
	ask := func(t *testing.T, payload string) (stdout, stderr string) {
		t.Helper()
		out, errOut, err := runOpenCodeHook(t, "ask-guard-pre-tool-use", envelope(t, "tool.execute.before", "", payload))
		require.NoError(t, err)
		return out, errOut
	}
	assert.Contains(t, askToolDenialReasonPresent, "ask_owner")
	assert.Contains(t, askToolDenialReasonAway, "ask_owner")
	for _, tc := range []struct {
		name, mode string
		here       bool
		want       string
	}{
		{"strict, away", workbenchmethod.AskGuardStrict, false, askToolDenialReasonAway},
		{"strict, here", workbenchmethod.AskGuardStrict, true, askToolDenialReasonPresent},
		{"soft, here", workbenchmethod.AskGuardSoft, true, ""},
		{"soft, away", workbenchmethod.AskGuardSoft, false, askToolDenialReasonAway},
		{"off, away", workbenchmethod.AskGuardOff, false, ""},
		{"off, here", workbenchmethod.AskGuardOff, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, pid, row := openCodeRow(t)
			require.NoError(t, database.SetWorkbenchMethodology(pid, db.WorkbenchMethodology{AskGuard: tc.mode}))
			if tc.here {
				setOwnerPresence(t, database, row, time.Now())
			}
			out, errOut := ask(t, openCodeQuestion)
			assert.Empty(t, errOut)
			if tc.want == "" {
				assert.Empty(t, out)
				return
			}
			assert.Equal(t, denialWith(t, tc.want), out)
			for _, other := range []string{shellCall("ls"),
				`{"tool":"watchtower-workbench_ask_owner","id":"c","codemode":true,"input":{}}`,
				`{"tool":"question","id":"c","codemode":true,"input":{"questions":[]}}`} { // a tool not offered
				out, _ = ask(t, other)
				assert.Empty(t, out, other)
			}
		})
	}
	t.Run("missing row", func(t *testing.T) {
		openCodeRow(t)
		t.Setenv(terminalSessionEnv, "999999")
		out, errOut := ask(t, openCodeQuestion)
		assert.Empty(t, out, "PROJ-13: the tool runs")
		assert.Empty(t, errOut)
	})
	t.Run("unreadable database", func(t *testing.T) {
		w := newKeyWorkspace(t)
		require.NoError(t, os.WriteFile(w.dbPath, []byte("not a database, just bytes long enough to have a header"), 0o600))
		t.Setenv(terminalSessionEnv, "1")
		code, out, errOut := execKeyCLI(t, []*cobra.Command{workbenchHookCmd}, envelope(t, "tool.execute.before", "", openCodeQuestion),
			"workbench", "hook", "--agent", "opencode", "ask-guard-pre-tool-use")
		assert.Equal(t, 0, code)
		assert.Empty(t, out, "PROJ-13: the tool runs")
		assert.Empty(t, errOut, "PROJ-13: nothing on stderr")
	})
	t.Run("unreadable input", func(t *testing.T) {
		openCodeRow(t)
		out, errOut, err := runOpenCodeHook(t, "ask-guard-pre-tool-use", `{"event":"tool.execute.before",`)
		require.NoError(t, err)
		assert.Empty(t, out, "PROJ-13: the tool runs")
		assert.Empty(t, errOut)
	})
}

// An armed session's Watchman guard reads a question as it reads Codex's
// request_user_input: no limit of ours applies, so it parks nothing. The ask
// guard refuses it with the owner here too, since an armed session reads them
// as away; only the mode off lets it through.
func TestOpenCodeQuestionOfAnArmedSession(t *testing.T) {
	database, pid, row := openCodeRow(t)
	armOpenCode(t, database, row)
	setOwnerPresence(t, database, row, time.Now())
	hook := func(name string) string {
		t.Helper()
		out, _, err := runOpenCodeHook(t, name, envelope(t, "tool.execute.before", "", openCodeQuestion))
		require.NoError(t, err)
		return out
	}
	for mode, want := range map[string]string{
		workbenchmethod.AskGuardStrict: denialWith(t, askToolDenialReasonAway),
		workbenchmethod.AskGuardSoft:   denialWith(t, askToolDenialReasonAway),
		workbenchmethod.AskGuardOff:    "",
	} {
		require.NoError(t, database.SetWorkbenchMethodology(pid, db.WorkbenchMethodology{AskGuard: mode}))
		assert.Equal(t, want, hook("ask-guard-pre-tool-use"), mode)
		assert.Empty(t, hook("watchman-guard"), mode)
	}
	assert.Empty(t, guardItems(t))

	_, _, err := database.AddWatchmanExtraLimit("tool", "question", "cli")
	require.NoError(t, err)
	assert.NotEmpty(t, hook("watchman-guard"), "the owner's limit names OpenCode's own tool")
}

// permissionBehavior is the decision the hook printed, "" for no opinion.
func permissionBehavior(t *testing.T, out string) (behavior, message string) {
	t.Helper()
	if out == "" {
		return "", ""
	}
	var o permissionOpinion
	require.NoError(t, json.Unmarshal([]byte(out), &o), out)
	require.Equal(t, "PermissionRequest", o.Output.Event)
	return o.Output.Decision.Behavior, o.Output.Decision.Message
}

func evaluateOpenCode(t *testing.T, payload string, extra ...string) (behavior, message string) {
	t.Helper()
	out, _, err := runOpenCodeHook(t, "permission-evaluate", envelope(t, "permission.evaluate", "", payload, extra...))
	require.NoError(t, err)
	return permissionBehavior(t, out)
}

func TestOpenCodePermissionEvaluateArmed(t *testing.T) {
	database, _, row := openCodeRow(t)
	armOpenCode(t, database, row)
	_, _, err := database.AddWatchmanExtraLimit("command", "terraform apply", "cli")
	require.NoError(t, err)

	b, msg := evaluateOpenCode(t, shellAsk("go test ./internal/db"))
	assert.Equal(t, "allow", b)
	assert.Empty(t, msg)
	assert.Empty(t, guardItems(t))
	for command, limit := range map[string]string{
		"git push origin main": "main_ref", "gh release create v1": "release", "terraform apply": "owner",
		"rm -rf /etc/acme": "delete_outside",
	} {
		b, msg := evaluateOpenCode(t, shellAsk(command))
		assert.Equal(t, "deny", b, command)
		assert.Equal(t, "Parked for the owner: "+limit+" — continue with other work", msg, command)
	}
	assert.Len(t, guardItems(t), 4, "each denial is journalled")
	// A command to rewrite: denied with what to do, nothing for the owner.
	b, msg = evaluateOpenCode(t, shellAsk("rm -rf $X/y"))
	assert.Equal(t, "deny", b)
	assert.Contains(t, msg, "Do not ask the owner to run it.")
	var first, last int64
	var choice, outcome string
	require.NoError(t, database.QueryRow(`SELECT MIN(id), MAX(id) FROM watchman_items`).Scan(&first, &last))
	require.NoError(t, database.QueryRow(`SELECT choice, outcome FROM watchman_items WHERE id = ?`, last).Scan(&choice, &outcome))
	assert.Equal(t, []string{db.GuardRewrite, "answered"}, []string{choice, outcome})
	// A yes the guard has just used may be for the call asked about: the
	// denial is held back until the yes is old, an allow is not.
	usedAt := func(at time.Time) {
		_, err := database.Exec(`UPDATE watchman_items SET pass_used_at = ? WHERE id = ?`, at.UTC().Format(time.RFC3339Nano), first)
		require.NoError(t, err)
	}
	for _, command := range []string{"git push origin main", "rm -rf $X/y"} {
		usedAt(time.Now())
		b, _ = evaluateOpenCode(t, shellAsk(command))
		assert.Empty(t, b, "a yes just used: %s", command)
	}
	b, _ = evaluateOpenCode(t, shellAsk("go test ./internal/db"))
	assert.Equal(t, "allow", b)
	assert.Len(t, guardItems(t), 5)
	usedAt(time.Now().Add(-2 * db.PromptPassFor))
	b, _ = evaluateOpenCode(t, shellAsk("git push origin main"))
	assert.Equal(t, "deny", b, "an old yes")
	_, err = database.Exec(`DELETE FROM watchman_items WHERE id > ?`, last)
	require.NoError(t, err)

	// No opinion: the owner answers.
	for name, payload := range map[string]string{
		"Watchman's to check": shellAsk("$TOOL build"),
		"another action":      `{"sessionID":"` + openCodeSession + `","action":"edit","resources":["a.go"]}`,
		"an unknown action":   `{"action":"tomorrow","resources":["ls"]}`,
		"two commands":        shellAsk("ls", "pwd"),
		"no command":          shellAsk(),
		"resources of text":   `{"action":"shell","resources":"ls"}`,
		"a payload of text":   `"ls"`,
		"depends on the cwd":  shellAsk("rm -rf build"),
		"denied from this folder, not from one below": shellAsk("rm -rf ../build"),
		"the same, further up":                        shellAsk("rm -rf a/../../../../build"),
		"depends on the branch of the folder":         shellAsk("git reset --hard HEAD~1"),
	} {
		b, _ := evaluateOpenCode(t, payload)
		assert.Empty(t, b, name)
	}
	b, _ = evaluateOpenCode(t, shellAsk("ls"), "session_id", openCodeChild)
	assert.Empty(t, b, "another session's envelope")
	out, _, err := runOpenCodeHook(t, "permission-evaluate", "[]")
	require.NoError(t, err)
	assert.Empty(t, out, "input that does not decode")
	assert.Len(t, guardItems(t), 5)
}

// A database whose key fails is one sentence on the hook's stderr, never the
// opener's text: that one holds the database path.
func TestOpenCodePermissionEvaluateKeyFailureHidesThePath(t *testing.T) {
	_, _, _ = openCodeRow(t)
	const path = "/tmp/acme-workspace/watchtower.db"
	deps := defaultWatchmanGuardDeps()
	deps.open = func() (watchmanGuardStore, error) {
		return nil, fmt.Errorf("opening database %s: %w", path, db.ErrWrongKey)
	}
	var out, errOut bytes.Buffer
	runPermissionEvaluate(hookModule(t, "opencode"), strings.NewReader(envelope(t, "permission.evaluate", "", shellAsk("ls"))), &out, &errOut, deps)
	assert.Empty(t, out.String())
	assert.NotContains(t, errOut.String(), path)
	assert.Contains(t, errOut.String(), "permission not evaluated: "+keySentenceWrongKey)
}

func TestOpenCodePermissionEvaluateUnarmed(t *testing.T) {
	database, _, row := openCodeRow(t)
	eval := func(t *testing.T, change func(*watchmanGuardDeps, *countingGuardStore)) string {
		t.Helper()
		deps := defaultWatchmanGuardDeps()
		open := deps.open
		deps.branch = func(context.Context, string) string { return "feature/x" }
		deps.open = func() (watchmanGuardStore, error) {
			s, err := open()
			if err != nil {
				return nil, err
			}
			store := &countingGuardStore{DB: s.(*db.DB)}
			if change != nil {
				change(nil, store)
			}
			return store, nil
		}
		if change != nil {
			change(&deps, nil)
		}
		var out, errOut bytes.Buffer
		runPermissionEvaluate(hookModule(t, "opencode"), strings.NewReader(envelope(t, "permission.evaluate", "", shellAsk("ls"))), &out, &errOut, deps)
		b, _ := permissionBehavior(t, out.String())
		return b
	}
	for _, command := range []string{"ls", "git push origin main"} {
		b, _ := evaluateOpenCode(t, shellAsk(command))
		assert.Empty(t, b, command)
	}
	assert.Empty(t, eval(t, nil))
	armOpenCode(t, database, row)
	require.Equal(t, "allow", eval(t, nil), "the same question of an armed session")

	assert.Empty(t, eval(t, func(d *watchmanGuardDeps, _ *countingGuardStore) {
		if d != nil {
			d.open = func() (watchmanGuardStore, error) { return nil, errors.New("database is locked") }
		}
	}), "an unreadable arming")
	assert.Empty(t, eval(t, func(_ *watchmanGuardDeps, s *countingGuardStore) {
		if s != nil {
			s.extraErr = errors.New("database is locked")
		}
	}), "unreadable owner limits")
	assert.Empty(t, eval(t, func(d *watchmanGuardDeps, _ *countingGuardStore) {
		if d != nil {
			d.branch = func(context.Context, string) string { panic("boom") }
		}
	}), "a panic")
	_, err := database.DeleteWatchmanArming("session", row)
	require.NoError(t, err)
	assert.Empty(t, eval(t, nil), "disarmed")
}

func silentPlugin(t *testing.T, d db.Querier, row int64) bool {
	t.Helper()
	kind, silent, err := db.SilentHookPlugin(context.Background(), d, row)
	require.NoError(t, err)
	if silent {
		assert.Equal(t, agentkind.Kind(opencode.ID), kind)
	}
	return silent
}

// The heartbeat: a launch clears it, the plugin's hello of that run sets it
// and changes no state, a late hook of the run before does not bring it back.
func TestOpenCodeHeartbeat(t *testing.T) {
	database, _, row := openCodeRow(t)
	base, at := hookClock(t)
	assert.True(t, silentPlugin(t, database, row), "never reported")
	at(0)
	openCodeState(t, "hello", "", "")
	assert.False(t, silentPlugin(t, database, row))
	assert.Empty(t, storedAgentState(t, database, row), "hello changes no state")

	require.NoError(t, database.StartHookPluginRun(row, openCodeSession, base.Add(10*time.Second)))
	assert.True(t, silentPlugin(t, database, row), "relaunched")
	at(5)
	openCodeState(t, "hello", "", "")
	openCodeState(t, "session.execution.started", "working", ownEvent)
	assert.True(t, silentPlugin(t, database, row), "a late hook of the run before")
	at(11)
	_, _, err := runOpenCodeHook(t, "session-state", envelope(t, "hello", "", "", "session_id", openCodeChild))
	require.NoError(t, err)
	assert.True(t, silentPlugin(t, database, row), "another session's hello")
	openCodeState(t, "session.execution.started", "working", ownEvent)
	assert.False(t, silentPlugin(t, database, row), "a state hook that overtook the hello is a report too")
}

// Relaunched with a plugin that did not load, the session shows no state: the
// "working" of the run before is not taken for this run's, however late it is.
func TestOpenCodeRelaunchDoesNotTrustTheOldState(t *testing.T) {
	database, _, row := openCodeRow(t)
	base, at := hookClock(t)
	at(0)
	openCodeState(t, "session.execution.started", "working", ownEvent)
	start := base.Add(10 * time.Second)
	require.NoError(t, database.StartHookPluginRun(row, openCodeSession, start))
	r, err := sessionstate.Load(context.Background(), database, row)
	require.NoError(t, err)
	r.RunStartedAt = db.AgentStateStamp(start)
	for _, after := range []time.Duration{0, time.Minute, 24 * time.Hour} {
		assert.Equal(t, sessionstate.StateRunning, sessionstate.Resolve(r, start.Add(after)), after)
	}
	assert.False(t, sessionstate.HooksReported(r))
}

// The host closed with OpenCode's form open, so no reply came: the next run
// does not show the old wait, whatever its plugin reports, and a turn of it
// reads working.
func TestOpenCodeRelaunchDropsAnOpenForm(t *testing.T) {
	database, _, row := openCodeRow(t)
	base, at := hookClock(t)
	at(0)
	openCodeState(t, "form.created", "approval", ownEvent)
	require.Equal(t, "approval", storedAgentState(t, database, row))
	start := base.Add(10 * time.Second)
	require.NoError(t, database.StartHookPluginRun(row, openCodeSession, start))
	r, err := sessionstate.Load(context.Background(), database, row)
	require.NoError(t, err)
	r.RunStartedAt = db.AgentStateStamp(start)
	assert.Equal(t, sessionstate.StateRunning, sessionstate.Resolve(r, start.Add(time.Minute)))
	at(11)
	openCodeState(t, "session.execution.started", "working", ownEvent)
	assert.Equal(t, "working", storedAgentState(t, database, row))
}

// Only a hook of a plugin whose pre-tool guard is registered is a heartbeat;
// the state is recorded either way, the stop hook's end included.
func TestOpenCodeHeartbeatNeedsTheToolGuard(t *testing.T) {
	bare := func(event, state, guard string) string {
		s := `{"event":"` + event + `","session_id":"` + openCodeSession + `","cwd":"/tmp/acme","payload":` + ownEvent
		if state != "" {
			s += `,"state":"` + state + `"`
		}
		if guard != "" {
			s += `,"tool_guard":` + guard
		}
		return s + "}"
	}
	for _, guard := range []string{"", "false", "null", "1", `"true"`} {
		t.Run("tool_guard "+guard, func(t *testing.T) {
			database, _, row := openCodeRow(t)
			stepClock(t)
			for _, s := range [][4]string{
				{"session-state", "hello", "", ""}, {"session-state", "session.execution.started", "working", "working"},
				{"session-state", "session.execution.interrupted", "idle", "waiting"}, {"session-state", "session.execution.started", "working", "working"},
				{"ask-guard-stop", "session.execution.succeeded", "", "waiting"},
			} {
				_, errOut, err := runOpenCodeHook(t, s[0], bare(s[1], s[2], guard))
				require.NoError(t, err, errOut)
				assert.Equal(t, s[3], storedAgentState(t, database, row), s[1])
				assert.True(t, silentPlugin(t, database, row), s[1])
			}
			_, _, err := runOpenCodeHook(t, "session-state", bare("hello", "", "true"))
			require.NoError(t, err)
			assert.False(t, silentPlugin(t, database, row))
		})
	}
}

// A plugin without its pre-tool guard names its folder, and that is no mark:
// the folder is kept, the plugin stays silent.
func TestHookPluginMark_NeedsToolGuard(t *testing.T) {
	database, _, row := openCodeRow(t)
	stepClock(t)
	for _, c := range [][2]string{{"session-state", "working"}, {"ask-guard-stop", ""}} {
		_, err := database.Exec(`UPDATE terminal_sessions SET agent_cwd = NULL, agent_cwd_at = NULL WHERE id = ?`, row)
		require.NoError(t, err)
		event := "session.execution.started"
		if c[1] == "" {
			event = "session.execution.succeeded"
		}
		in := strings.Replace(envelope(t, event, c[1], ownEvent), `"tool_guard":true`, `"tool_guard":false`, 1)
		_, errOut, err := runOpenCodeHook(t, c[0], in)
		require.NoError(t, err, errOut)
		cwd, err := database.TerminalAgentCwd(row)
		require.NoError(t, err)
		assert.Equal(t, "/tmp/acme", cwd.Path, c[0])
		assert.False(t, cwd.At.IsZero(), c[0])
		assert.True(t, silentPlugin(t, database, row), c[0])
	}
}

// The hello was lost: any later hook of the run says the plugin is there, the
// one that ends a turn included, also when its Stop is blocked.
func TestHookPluginHeartbeat_AnyHook(t *testing.T) {
	for name, hook := range map[string]struct {
		sub, event, state string
		extra             []string
	}{
		"state":        {sub: "session-state", event: "session.execution.started", state: "working"},
		"idle state":   {sub: "session-state", event: "session.execution.interrupted", state: "idle"},
		"stop":         {sub: "ask-guard-stop", event: "session.execution.succeeded"},
		"blocked stop": {sub: "ask-guard-stop", event: "session.execution.succeeded", extra: []string{"last_assistant_message", e1Message}},
	} {
		t.Run(name, func(t *testing.T) {
			database, _, row := openCodeRow(t)
			base, at := hookClock(t)
			if len(hook.extra) > 0 {
				useAskGuardGen(t, &stubAskGuardGen{reply: e1Verdict})
			}
			require.NoError(t, database.StartHookPluginRun(row, openCodeSession, base))
			at(1)
			require.True(t, silentPlugin(t, database, row))
			out, errOut, err := runOpenCodeHook(t, hook.sub, envelope(t, hook.event, hook.state, ownEvent, hook.extra...))
			require.NoError(t, err, errOut)
			assert.Equal(t, len(hook.extra) > 0, strings.Contains(out, `"decision":"block"`), out)
			assert.False(t, silentPlugin(t, database, row))
		})
	}
}

// The plugin's report of a prompt ends the row's held first prompt; a state, a
// working one too, says nothing about it: the plugin also writes it when it
// loses OpenCode's events.
func TestHeldPrompt_WorkingStateIsNoReport(t *testing.T) {
	database, _, row := openCodeRow(t)
	base, at := hookClock(t)
	_, err := database.HoldPrompt(context.Background(), row, "", "Work on target 1.")
	require.NoError(t, err)
	require.NoError(t, database.StartHookPluginRun(row, openCodeSession, base))
	held := func() string {
		r, err := database.PluginRunOf(row)
		require.NoError(t, err)
		return r.HeldPrompt
	}
	at(1)
	openCodeState(t, "hello", "", "")
	openCodeState(t, "session.execution.started", "working", ownEvent)
	openCodeState(t, "event.stream.lost", "lost", "")
	openCodeState(t, "session.inbox.enqueued", "", "", "prompt", "")
	assert.Equal(t, "Work on target 1.", held())
	at(2)
	openCodeState(t, "session.inbox.enqueued", "", "", "prompt", "Work on target 1. ")
	assert.Empty(t, held())
}

// The Stop hook could not write the mark: its end, its block and its exit code
// are what they were, stderr says so, and the next hook of the run sets it.
func TestHookPluginHeartbeat_FailedAtTheStop(t *testing.T) {
	for name, extra := range map[string][]string{"ends": nil, "blocked": {"last_assistant_message", e1Message}} {
		t.Run(name, func(t *testing.T) {
			database, _, row := openCodeRow(t)
			stepClock(t)
			useAskGuardGen(t, &stubAskGuardGen{reply: e1Verdict})
			_, err := database.Exec(`CREATE TRIGGER fail_mark BEFORE UPDATE OF hook_plugin_at ON terminal_sessions
				BEGIN SELECT RAISE(ABORT, 'database is locked'); END`)
			require.NoError(t, err)
			out, errOut, err := runOpenCodeHook(t, "ask-guard-stop",
				envelope(t, "session.execution.succeeded", "", ownEvent, extra...))
			require.NoError(t, err, "the exit code")
			assert.Contains(t, errOut, "plugin heartbeat not recorded")
			if extra != nil {
				assert.Contains(t, out, `"decision":"block"`)
				assert.Empty(t, storedAgentState(t, database, row), "the turn goes on")
			} else {
				assert.Empty(t, out)
				assert.Equal(t, "waiting", storedAgentState(t, database, row))
			}
			assert.True(t, silentPlugin(t, database, row))

			_, err = database.Exec(`DROP TRIGGER fail_mark`)
			require.NoError(t, err)
			openCodeState(t, "session.execution.started", "working", ownEvent)
			assert.False(t, silentPlugin(t, database, row))
		})
	}
}

// The hooks of a row being deleted open nothing for the mark.
func TestHookPluginHeartbeat_RowBeingDeleted(t *testing.T) {
	database, _, row := openCodeRow(t)
	stepClock(t)
	open, opens := openHeartbeatDB, 0
	t.Cleanup(func() { openHeartbeatDB = open })
	openHeartbeatDB = func() (*db.DB, error) { opens++; return open() }
	_, err := database.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-01-01T00:00:00Z' WHERE id = ?`, row)
	require.NoError(t, err)
	openCodeState(t, "hello", "", "")
	_, errOut, err := runOpenCodeHook(t, "ask-guard-stop", envelope(t, "session.execution.succeeded", "", ownEvent))
	require.NoError(t, err, errOut)
	assert.Zero(t, opens)
	_, err = database.Exec(`UPDATE terminal_sessions SET delete_requested_at = NULL WHERE id = ?`, row)
	require.NoError(t, err)
	assert.True(t, silentPlugin(t, database, row))
	openCodeState(t, "hello", "", "")
	assert.Equal(t, 1, opens)
}

// A run that has its heartbeat opens nothing more for it; the next run does.
func TestOpenCodeHeartbeatIsWrittenOnce(t *testing.T) {
	database, _, row := openCodeRow(t)
	base, at := hookClock(t)
	open, opens := openHeartbeatDB, 0
	t.Cleanup(func() { openHeartbeatDB = open })
	openHeartbeatDB = func() (*db.DB, error) { opens++; return open() }
	at(0)
	openCodeState(t, "hello", "", "")
	require.Equal(t, 1, opens)
	at(1)
	openCodeState(t, "session.execution.started", "working", ownEvent)
	at(2)
	openCodeState(t, "hello", "", "")
	assert.Equal(t, 1, opens)
	require.NoError(t, database.StartHookPluginRun(row, openCodeSession, base.Add(10*time.Second)))
	at(11)
	openCodeState(t, "hello", "", "")
	assert.Equal(t, 2, opens)
	assert.False(t, silentPlugin(t, database, row))
}

// The first state of a new run is a change with its own time, though the run
// before ended in the same state; a late hook of that run, a state or its
// Stop, lands neither before nor after it.
func TestOpenCodeRelaunchStoresTheFirstState(t *testing.T) {
	database, _, row := openCodeRow(t)
	base, at := hookClock(t)
	stored := func() (state string, stamp time.Time) {
		t.Helper()
		s, err := database.GetTerminalSession(row)
		require.NoError(t, err)
		return s.AgentState.String, s.AgentStateAt
	}
	late := func() {
		t.Helper()
		at(5)
		openCodeState(t, "session.execution.started", "working", ownEvent)
		_, errOut, err := runOpenCodeHook(t, "ask-guard-stop", envelope(t, "session.execution.succeeded", "", ownEvent))
		require.NoError(t, err, errOut)
	}
	at(0)
	openCodeState(t, "session.execution.started", "working", ownEvent)
	require.NoError(t, database.StartHookPluginRun(row, openCodeSession, base.Add(10*time.Second)))
	late()
	state, stamp := stored()
	assert.Empty(t, state)
	assert.Zero(t, stamp)

	at(11)
	openCodeState(t, "session.execution.started", "working", ownEvent)
	late()
	state, stamp = stored()
	assert.Equal(t, "working", state)
	assert.Equal(t, db.AgentStateStamp(base.Add(11*time.Second)), db.AgentStateStamp(stamp))
}

// The plugin lost its events: from any state every line of Watchtower's is
// held and the row says its events are lost, a hook of the run that comes late
// (a state hook too) lets nothing go, and the next run is watched again.
func TestOpenCodeLostStreamHoldsEveryLine(t *testing.T) {
	const lost, idle = "event.stream.lost", "session.execution.interrupted"
	for _, c := range []struct{ name, event, state, stored string }{
		{"while idle", idle, "idle", "waiting"},
		{"while working", "session.execution.started", "working", "working"},
		{"at a permission prompt", "permission.asked", "approval", "approval"},
		{"before the first state", "hello", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			database, _, row := openCodeRow(t)
			base, at := hookClock(t)
			start := base.Add(-time.Minute)
			require.NoError(t, database.StartHookPluginRun(row, openCodeSession, start))
			seen := func() (hold, issue string) {
				t.Helper()
				_, r, err := sessionline.Load(context.Background(), database, row, start, base.Add(time.Hour))
				require.NoError(t, err)
				hold, _ = sessionline.Gate(r, base.Add(time.Hour))
				return hold, db.WatchIssueCode(r.Kind, r.AgentWatchIssue)
			}
			at(0)
			openCodeState(t, c.event, c.state, ownEvent)
			require.Equal(t, c.stored, storedAgentState(t, database, row))

			// The report that fails says so: the plugin sends it again.
			_, err := database.Exec(`CREATE TRIGGER refuse BEFORE UPDATE ON terminal_sessions BEGIN SELECT RAISE(ABORT, 'refused'); END`)
			require.NoError(t, err)
			at(5)
			_, errOut, err := runOpenCodeHook(t, "session-state", envelope(t, lost, "lost", "{}"))
			require.NoError(t, err)
			assert.Contains(t, errOut, "session state not recorded")
			_, err = database.Exec(`DROP TRIGGER refuse`)
			require.NoError(t, err)

			openCodeState(t, lost, "lost", "{}")
			at(3) // took the clock before the loss, writes after it
			_, _, err = runOpenCodeHook(t, "ask-guard-stop", envelope(t, "session.execution.succeeded", "", ownEvent))
			require.NoError(t, err)
			hold, issue := seen()
			assert.Equal(t, sessionline.HoldAgentBusy, hold)
			assert.Equal(t, db.WatchIssueLost, issue)
			for i, late := range []struct{ event, state string }{
				{idle, "idle"}, {"permission.asked", "approval"}, {"session.execution.started", "working"}, {"hello", ""}, {idle, "idle"},
			} {
				at([]int{4, 6, 7, 8, 9}[i]) // refused as older than the loss, or written after it
				openCodeState(t, late.event, late.state, ownEvent)
				hold, issue = seen()
				assert.Equal(t, sessionline.HoldAgentBusy, hold, "a late %s", late.event)
				assert.Equal(t, db.WatchIssueLost, issue, "a late %s", late.event)
			}

			start = base.Add(10 * time.Second)
			require.NoError(t, database.StartHookPluginRun(row, openCodeSession, start))
			at(11)
			openCodeState(t, idle, "idle", ownEvent)
			hold, issue = seen()
			assert.Empty(t, hold+issue, "the next run")
		})
	}
}

// The host's own write, a start that never ran, orders with the hooks by time
// as they do among themselves: an older hook loses to it, a newer one wins.
func TestOpenCodeLaunchErrorAndHooksOrderByTime(t *testing.T) {
	database, _, row := openCodeRow(t)
	base, at := hookClock(t)
	at(0)
	openCodeState(t, "session.execution.started", "working", ownEvent)
	require.NoError(t, database.SetTerminalSessionLaunchError(context.Background(), row, "no binary", base.Add(10*time.Second)))
	at(5)
	openCodeState(t, "permission.asked", "approval", ownEvent)
	assert.Equal(t, "waiting", storedAgentState(t, database, row))
	at(11)
	openCodeState(t, "session.execution.started", "working", ownEvent)
	assert.Equal(t, "working", storedAgentState(t, database, row))
	var reason string
	require.NoError(t, database.QueryRow(`SELECT agent_error FROM terminal_sessions WHERE id = ?`, row).Scan(&reason))
	assert.Empty(t, reason, "the newer hook clears the failure")
}

// No path arms a session of an agent nothing checks, whether or not its
// plugin reported, and the reason given is the one a restart does not cure.
func TestWatchmanDoesNotTakeAnUnguardedAgent(t *testing.T) {
	watchedRun(t)
	opencodetest.Unguarded(t)
	wb, _ := watchmanFixture(t)
	target := goalTarget(t, wb)
	row, _ := armSession(t, wb, string(opencode.ID), target, false)
	var path string
	d := openAgentsTestMain(t, &path)
	_, err := d.Exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, openCodeSession, row)
	require.NoError(t, err)
	id := strconv.FormatInt(row, 10)
	for _, reported := range []bool{false, true} {
		if reported {
			t.Setenv(terminalSessionEnv, id)
			openCodeState(t, "hello", "", "")
			t.Setenv(terminalSessionEnv, "")
			require.False(t, silentPlugin(t, d, row))
		}
		for _, args := range [][]string{{"arm", "--session", id}, {"arm", "--session", id, "--check"}} {
			_, _, err := armCLI(t, args...)
			require.ErrorIs(t, err, watchmangoal.ErrUnguarded, args)
			require.NotErrorIs(t, err, watchmangoal.ErrSilentAgent, args)
		}
		_, _, err := armCLI(t, "arm", "--all-running")
		require.Error(t, err)
		require.NotErrorIs(t, err, watchmangoal.ErrSilentAgent)
		assert.Empty(t, armingRows(t))
	}
	// Its target is armed for the sessions Watchman can take; this one is not
	// among them.
	_, out, err := armCLI(t, "arm", "--target", strconv.FormatInt(target, 10))
	require.NoError(t, err, out)
	_, armed, err := d.WatchmanArmedSession(row)
	require.NoError(t, err)
	assert.False(t, armed)
}

// An OpenCode session whose plugin reported is handed over by every way the
// others are, and stays covered: its next calls are checked.
func TestWatchmanTakesOpenCode(t *testing.T) {
	watchedRun(t)
	for name, way := range map[string]func(session, target string) []string{
		"session":           func(s, _ string) []string { return []string{"arm", "--session", s} },
		"every running one": func(_, _ string) []string { return []string{"arm", "--all-running"} },
		"its target":        func(_, tid string) []string { return []string{"arm", "--target", tid} },
	} {
		t.Run(name, func(t *testing.T) {
			wb, _ := watchmanFixture(t)
			target := goalTarget(t, wb)
			row, _ := armSession(t, wb, string(opencode.ID), target, false)
			var path string
			d := openAgentsTestMain(t, &path)
			_, err := d.Exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, openCodeSession, row)
			require.NoError(t, err)
			id := strconv.FormatInt(row, 10)
			t.Setenv(terminalSessionEnv, id)
			openCodeState(t, "hello", "", "")
			t.Setenv(terminalSessionEnv, "")
			_, out, err := armCLI(t, way(id, strconv.FormatInt(target, 10))...)
			require.NoError(t, err, out)
			assert.Len(t, armingRows(t), 1)
			armed, err := d.WatchmanSessionArmed(row)
			require.NoError(t, err)
			assert.True(t, armed)
			t.Setenv(terminalSessionEnv, id)
			denied, _, err := runOpenCodeHook(t, "watchman-guard", envelope(t, "tool.execute.before", "", shellCall("gh release create v1")))
			require.NoError(t, err)
			assert.Equal(t, "Parked for the owner: release — continue with other work", guardDenial(t, denied))
		})
	}
}

// A session whose plugin has not reported since the launch is not armed, by
// any of the ways; once it reported, it is.
func TestWatchmanRefusesToArmOpenCodeWithoutPlugin(t *testing.T) {
	wb, _ := watchmanFixture(t)
	target := goalTarget(t, wb)
	row, _ := armSession(t, wb, string(opencode.ID), target, false)
	var path string
	d := openAgentsTestMain(t, &path)
	_, err := d.Exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, openCodeSession, row)
	require.NoError(t, err)
	id := strconv.FormatInt(row, 10)
	ways := map[string][]string{
		"session":           {"arm", "--session", id},
		"session, checked":  {"arm", "--session", id, "--check"},
		"every running one": {"arm", "--all-running"},
		"its target":        {"arm", "--target", strconv.FormatInt(target, 10)},
	}
	for name, args := range ways {
		_, _, err := armCLI(t, args...)
		require.ErrorIs(t, err, watchmangoal.ErrSilentAgent, name)
		assert.Contains(t, err.Error(), "OpenCode can't enforce Watchman's limits", name)
		assert.Contains(t, err.Error(), "Restart the session", name)
	}
	assert.Empty(t, armingRows(t))

	// Beside a session that can be armed, it is left out.
	claude, _ := armSession(t, wb, "claude", target, false)
	r, out, err := armCLI(t, "arm", "--all-running", "--json")
	require.NoError(t, err, out)
	require.Len(t, r.Armed, 1)
	assert.Equal(t, claude, r.Armed[0].ID)

	t.Setenv(terminalSessionEnv, id)
	watchedRun(t)
	openCodeState(t, "hello", "", "")
	t.Setenv(terminalSessionEnv, "")
	_, out, err = armCLI(t, "arm", "--session", id)
	require.NoError(t, err, out)
	assert.Len(t, armingRows(t), 2)
}

// A session under a host that does not watch its plugin (an older build) goes
// on, its plugin reporting, but no arming takes it, nor an arming row put back
// (the undo of a take-back). Restarted under a host that watches it, it is
// taken.
func TestWatchmanRefusesARunItsHostDoesNotWatch(t *testing.T) {
	wb, _ := watchmanFixture(t)
	target := goalTarget(t, wb)
	row, _ := armSession(t, wb, string(opencode.ID), target, false)
	var path string
	d := openAgentsTestMain(t, &path)
	_, err := d.Exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, openCodeSession, row)
	require.NoError(t, err)
	stepClock(t)
	require.NoError(t, d.StartHookPluginRun(row, openCodeSession, hookNow()))
	id := strconv.FormatInt(row, 10)
	report := func() {
		t.Setenv(terminalSessionEnv, id)
		openCodeState(t, "hello", "", "")
		cwd, err := d.TerminalAgentCwd(row)
		require.NoError(t, err)
		assert.Equal(t, "/tmp/acme", cwd.Path, "the hello's folder")
		assert.False(t, cwd.At.IsZero(), "a run in the same folder stamps it again")
		openCodeState(t, "session.execution.started", "working", ownEvent)
		t.Setenv(terminalSessionEnv, "")
	}

	t.Setenv(sessionhost.RunTokenEnv, "t1")
	for name, stale := range map[string]string{"an older host": "", "one that passes on another run's variable": "t0"} {
		t.Setenv(sessionhost.RunWatchedEnv, stale)
		report()
		assert.Equal(t, "working", storedAgentState(t, d, row), name)
		assert.True(t, silentPlugin(t, d, row), name)
	}
	ways := [][]string{{"arm", "--session", id}, {"arm", "--target", strconv.FormatInt(target, 10)}}
	for _, args := range ways {
		_, _, err := armCLI(t, args...)
		require.ErrorIs(t, err, watchmangoal.ErrSilentAgent, args)
		assert.Contains(t, err.Error(), "Watchtower's terminal host first", args)
	}
	assert.Empty(t, armingRows(t))
	assert.Equal(t, "working", storedAgentState(t, d, row), "nothing stopped it")

	require.NoError(t, d.StartHookPluginRun(row, openCodeSession, hookNow()))
	watchedRun(t)
	report()
	for _, args := range ways {
		_, out, err := armCLI(t, args...)
		require.NoError(t, err, out)
	}
	assert.Len(t, armingRows(t), 2)

	// Taken back, and run again under the older host: the undo refuses it too.
	for _, args := range ways {
		_, out, err := armCLI(t, append([]string{"disarm"}, args[1:]...)...)
		require.NoError(t, err, out)
	}
	require.NoError(t, d.StartHookPluginRun(row, openCodeSession, hookNow()))
	t.Setenv(sessionhost.RunWatchedEnv, "")
	report()
	_, _, err = armCLI(t, "arm", "--undo-take-back", "--session", id)
	require.ErrorIs(t, err, watchmangoal.ErrSilentAgent)
	assert.Empty(t, armingRows(t))

	// Once the silent session is finished, its target is handed over again.
	_, _, err = armCLI(t, ways[1]...)
	require.ErrorIs(t, err, watchmangoal.ErrSilentAgent)
	_, err = d.Exec(`UPDATE terminal_sessions SET finished_at = '2026-01-01T00:00:00Z' WHERE id = ?`, row)
	require.NoError(t, err)
	_, out, err := armCLI(t, ways[1]...)
	require.NoError(t, err, out)
	assert.Len(t, armingRows(t), 1)
}

// The check runs again in the transaction that arms: a session restarted in
// between is refused by name, and dropped from --all-running.
func TestWatchmanStillArmableRefusesASilentPlugin(t *testing.T) {
	t.Cleanup(resetWatchmanArmFlags)
	database, pid, row := openCodeRow(t)
	rows := []db.WatchmanArming{{Scope: "session", RefID: row}}
	tx, err := database.Begin()
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, _, err = watchmanStillArmable(tx, rows, []int64{pid})
	require.ErrorIs(t, err, watchmangoal.ErrSilentAgent)
	watchmanArmFlagAllRunning = true
	gone, kept, err := watchmanStillArmable(tx, rows, []int64{pid})
	require.NoError(t, err)
	assert.Empty(t, kept)
	assert.Equal(t, []int64{row}, gone)
}
