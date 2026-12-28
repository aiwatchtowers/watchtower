package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/sessionline"
	"watchtower/internal/sessionstart"
	"watchtower/internal/sessionstate"
	"watchtower/internal/terminal"
	"watchtower/internal/watchmangoal"
)

// The payloads below have the shapes Antigravity CLI 1.6.4 sends
// (internal/harness/agy/testdata/l0/tui-1.6.4).

const (
	agyRoot  = "00000000-0000-4000-8000-000000000041"
	agyOther = "00000000-0000-4000-8000-000000000042"
	agySub   = "00000000-0000-4000-8000-000000000043"
	agyThird = "00000000-0000-4000-8000-000000000044"
)

func agyTranscript(conversation string) string {
	return "/opt/acme/brain/" + conversation + "/.system_generated/logs/transcript_full.jsonl"
}

// agyRowFixture is a workbench with an agy row that has no conversation yet,
// the hook's env pointing at it.
func agyRowFixture(t *testing.T) (database *db.DB, pid, row int64) {
	t.Helper()
	database = writeActionsConfig(t)
	pid, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	row = insertHookRow(t, database, pid, "agy")
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	return database, pid, row
}

// agyPayload is event of conversation; fields replace or add.
func agyPayload(t *testing.T, event, conversation string, fields map[string]any) string {
	t.Helper()
	m := map[string]any{
		"hookEventName": event, "conversationId": conversation, "rootConversationId": conversation,
		"transcriptPath": agyTranscript(conversation), "cwd": "/tmp/acme",
	}
	switch event {
	case "PreInvocation", "PostInvocation":
		m["invocationNum"] = 0
	case "Stop":
		m["fullyIdle"], m["continuationActive"], m["error"], m["terminationReason"] = true, false, "", "NO_TOOL_CALL"
	}
	maps.Copy(m, fields)
	b, err := json.Marshal(m)
	require.NoError(t, err)
	return string(b)
}

func agyTool(t *testing.T, event, conversation string, step int) string {
	return agyPayload(t, event, conversation, map[string]any{
		"stepIdx": step, "toolCall": map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": "ls"}}})
}

// agySubagent is payload of a subagent the main conversation started.
func agySubagent(t *testing.T, payload string) string {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(payload), &m))
	m["rootConversationId"] = agyRoot
	b, err := json.Marshal(m)
	require.NoError(t, err)
	return string(b)
}

// agyHook runs the hook command the installed file has for the payload's event.
func agyHook(t *testing.T, stdin string) (stdout, stderr string) {
	t.Helper()
	var p struct {
		Event string `json:"hookEventName"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdin), &p))
	a, ok := sessionagent.For("agy")
	require.True(t, ok)
	for _, spec := range a.HookSpecs() {
		if spec.Event == p.Event {
			out, errOut := runCodexHook(t, stdin, strings.Fields(spec.Subcommand)[1:]...)
			return out, errOut
		}
	}
	require.FailNow(t, "no hook for "+p.Event)
	return "", ""
}

func agyHooks(t *testing.T, payloads ...string) {
	t.Helper()
	for _, p := range payloads {
		out, errOut := agyHook(t, p)
		agyBrief(t, p, out)
		require.Empty(t, errOut, p)
		tick()
	}
}

// agyBrief is the brief the hook of payload hands the model with stdout, ""
// for none. The two events that may carry one always print one JSON object
// of the shape agy takes; any other hook, a subagent's too, prints nothing.
func agyBrief(t *testing.T, payload, stdout string) string {
	t.Helper()
	var p struct {
		Event string `json:"hookEventName"`
		ID    string `json:"conversationId"`
		Root  string `json:"rootConversationId"`
	}
	require.NoError(t, json.Unmarshal([]byte(payload), &p))
	if p.ID != p.Root || p.Event != "SessionStart" && p.Event != "PreInvocation" {
		require.Empty(t, stdout, payload)
		return ""
	}
	var out struct {
		InjectSteps []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	require.True(t, json.Valid([]byte(stdout)), "one JSON object: %q", stdout)
	dec := json.NewDecoder(strings.NewReader(stdout))
	dec.DisallowUnknownFields() // agy drops the whole output over one unknown key
	require.NoError(t, dec.Decode(&out), stdout)
	if len(out.InjectSteps) == 0 {
		require.Equal(t, "{}\n", stdout)
		return ""
	}
	require.Len(t, out.InjectSteps, 1)
	require.NotEmpty(t, out.InjectSteps[0].SystemMessage.SystemMessage)
	return out.InjectSteps[0].SystemMessage.SystemMessage
}

// tick moves the hooks' clock on: stamps are milliseconds, and an event of
// the same one is no newer.
var tick = func() {}

// agyClock gives the hooks a clock of the test's own.
func agyClock(t *testing.T) func() time.Time {
	t.Helper()
	now := time.Now().Truncate(time.Millisecond)
	origNow, origTick := hookNow, tick
	hookNow = func() time.Time { return now }
	tick = func() { now = now.Add(10 * time.Millisecond) }
	t.Cleanup(func() { hookNow, tick = origNow, origTick })
	return func() time.Time { return now }
}

func agyHeld(t *testing.T, database *db.DB, row int64) bool {
	t.Helper()
	open, err := database.OpenTools(row, time.Time{})
	require.NoError(t, err)
	return open
}

// agyInterrupt records the pull reader's Interrupt of time at, as the session
// host does.
func agyInterrupt(t *testing.T, database *db.DB, row int64, at time.Time) error {
	t.Helper()
	s := codexRow(t, database, row)
	return recordCodexPull(database, db.CodexWatchRow{ID: row, WorkbenchID: s.WorkbenchID.Int64, Kind: s.Kind,
		SessionID: s.AgentSessionID.String}, sessionfeed.Turn{Aborted: true, At: at})
}

func TestAgyHookNoopOutsideWatchtower(t *testing.T) {
	database, _, row := agyRowFixture(t)
	before := rowSnapshot(t, database, row)
	t.Setenv(terminalSessionEnv, "")
	for _, p := range []string{
		agyPayload(t, "SessionStart", agyRoot, nil), agyPayload(t, "PreInvocation", agyRoot, nil),
		agyTool(t, "PreToolUse", agyRoot, 2), agyTool(t, "PostToolUse", agyRoot, 2),
		agyPayload(t, "PostInvocation", agyRoot, nil), agyPayload(t, "Stop", agyRoot, nil),
	} {
		out, errOut := agyHook(t, p)
		assert.Empty(t, out, p)
		assert.Empty(t, errOut, p)
	}
	assert.Equal(t, before, rowSnapshot(t, database, row))
	var n int
	require.NoError(t, database.QueryRow(`SELECT count(*) FROM terminal_sessions WHERE agent_session_id IS NOT NULL`).Scan(&n))
	assert.Zero(t, n)
}

// A hook that cannot read its input or its database exits 0 and prints no
// decision (runCodexHook checks the exit): agy goes on.
func TestAgyHookExitNeverBlocks(t *testing.T) {
	database, _, row := agyRowFixture(t)
	for _, hook := range []string{harness.HookSessionState, harness.HookAskGuardStop} {
		for _, stdin := range []string{"", "not json", "[]", `{"hookEventName":"Later"}`, `{"hookEventName":"Stop","fullyIdle":"yes"}`} {
			out, _ := runCodexHook(t, stdin, "hook", "--agent", "agy", hook)
			assert.Empty(t, out, "%s %s", hook, stdin)
		}
	}
	assert.False(t, codexRow(t, database, row).AgentState.Valid)

	_, err := database.Exec(`CREATE TRIGGER no_write BEFORE UPDATE ON terminal_sessions BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	require.NoError(t, err)
	for _, p := range []string{agyPayload(t, "PreInvocation", agyRoot, nil), agyTool(t, "PreToolUse", agyRoot, 2), agyPayload(t, "Stop", agyRoot, nil)} {
		out, _ := agyHook(t, p)
		assert.Empty(t, agyBrief(t, p, out), p)
	}
	_, errOut := agyHook(t, agyTool(t, "PreToolUse", agyRoot, 2))
	assert.Contains(t, errOut, "open tool call not recorded")
}

// SessionStart gives the row its conversation; a resumed run has none, and
// its first PreInvocation does the same.
func TestAgyRunMarkedByTheFirstHook(t *testing.T) {
	for _, event := range []string{"SessionStart", "PreInvocation"} {
		t.Run(event, func(t *testing.T) {
			agyClock(t)
			database, _, row := agyRowFixture(t)
			agyHooks(t, agyPayload(t, event, agyRoot, nil))
			s := codexRow(t, database, row)
			assert.Equal(t, agyRoot, s.AgentSessionID.String)
			assert.Equal(t, agyTranscript(agyRoot), s.TranscriptPath.String)
			ran, err := database.TerminalConversationRan(context.Background(), row, agyRoot)
			require.NoError(t, err)
			assert.True(t, ran)
			if event == "PreInvocation" {
				assert.Equal(t, agentStateWorking, s.AgentState.String)
			} else {
				assert.False(t, s.AgentState.Valid)
			}
		})
	}
}

// agy's twin of TestHookCwd_CodexHooksRecordTheMainAgentCwd.
func TestHookCwd_AgyHooksRecordTheMainAgentCwd(t *testing.T) {
	agyClock(t)
	database, _, row := agyRowFixture(t)
	at := func(event, conversation, cwd string) string {
		return agyPayload(t, event, conversation, map[string]any{"cwd": cwd})
	}
	agyHooks(t, at("PreInvocation", agyRoot, "/tmp/acme"))
	assert.Equal(t, "/tmp/acme", storedCwd(t, database, row).Path, "the run mark stores the start's cwd")

	agyHooks(t, agySubagent(t, at("PreInvocation", "sub", "/tmp/acme/sub")))
	assert.Equal(t, "/tmp/acme", storedCwd(t, database, row).Path, "a subagent's cwd is never recorded")

	agyHooks(t, at("Stop", agyRoot, "/tmp/acme/wt-b"))
	assert.Equal(t, "/tmp/acme/wt-b", storedCwd(t, database, row).Path, "the Stop records it with the state")
}

// After `agy -r` the row already stores the conversation, and what the
// earlier run left goes with the first prompt.
func TestAgyResumedRunFirstPromptReplacesTheOldState(t *testing.T) {
	agyClock(t)
	database, _, row := agyRowFixture(t)
	agyHooks(t, agyPayload(t, "PreInvocation", agyRoot, nil),
		agyPayload(t, "Stop", agyRoot, map[string]any{"error": "boom", "terminationReason": "ERROR"}))
	s := codexRow(t, database, row)
	require.Equal(t, agentStateWaiting, s.AgentState.String)
	require.NotNil(t, s.AgentFailure)

	agyHooks(t, agyPayload(t, "PreInvocation", agyRoot, nil))
	s = codexRow(t, database, row)
	assert.Equal(t, agentStateWorking, s.AgentState.String)
	assert.Nil(t, s.AgentFailure)
}

func TestAgyRunMovesToTheNewConversation(t *testing.T) {
	agyClock(t)
	database, _, row := agyRowFixture(t)
	agyHooks(t, agyPayload(t, "SessionStart", agyRoot, nil), agyPayload(t, "PreInvocation", agyRoot, nil),
		agyPayload(t, "Stop", agyRoot, nil))
	require.Equal(t, agentStateWaiting, codexRow(t, database, row).AgentState.String)

	agyHooks(t, agyPayload(t, "PreInvocation", agyOther, nil)) // a move in the picker, then a prompt
	s := codexRow(t, database, row)
	assert.Equal(t, agyOther, s.AgentSessionID.String)
	assert.Equal(t, agyTranscript(agyOther), s.TranscriptPath.String)
	assert.Equal(t, agentStateWorking, s.AgentState.String)

	// A late Stop of the conversation the row left says nothing of it.
	_, errOut := agyHook(t, agyPayload(t, "Stop", agyRoot, nil))
	assert.Contains(t, errOut, "ignored")
	s = codexRow(t, database, row)
	assert.Equal(t, agyOther, s.AgentSessionID.String)
	assert.Equal(t, agentStateWorking, s.AgentState.String)
}

// The watch marked the row (its transcript was lost); the next prompt's hook
// says the agent is heard again. Another conversation's Stop says nothing.
func TestAgyNextHookClearsTheWatchIssue(t *testing.T) {
	agyClock(t)
	database, _, row := agyRowFixture(t)
	agyHooks(t, agyPayload(t, "SessionStart", agyRoot, nil), agyPayload(t, "PreInvocation", agyRoot, nil))
	_, err := database.Exec(`UPDATE terminal_sessions SET agent_watch_issue = ?, agent_watch_issue_at = ? WHERE id = ?`,
		db.WatchIssueMissing, db.AgentStateStamp(time.Now()), row)
	require.NoError(t, err)
	issue := func() string {
		t.Helper()
		var v sql.NullString
		require.NoError(t, database.QueryRow(`SELECT agent_watch_issue FROM terminal_sessions WHERE id = ?`, row).Scan(&v))
		return v.String
	}

	_, errOut := agyHook(t, agyPayload(t, "Stop", agyOther, nil))
	assert.Contains(t, errOut, "ignored")
	assert.Equal(t, db.WatchIssueMissing, issue(), "a foreign conversation's Stop")

	agyHooks(t, agyPayload(t, "PreInvocation", agyRoot, nil))
	assert.Empty(t, issue(), "the session's own hook")
}

// A turn in its hooks' order: working through the tool, idle after the Stop.
func TestAgyTurnStates(t *testing.T) {
	agyClock(t)
	database, _, row := agyRowFixture(t)
	for _, step := range []struct {
		payload, state string
		held           bool
	}{
		{agyPayload(t, "SessionStart", agyRoot, nil), "", false},
		{agyPayload(t, "PreInvocation", agyRoot, nil), agentStateWorking, false},
		{agyTool(t, "PreToolUse", agyRoot, 2), agentStateWorking, true},
		{agyTool(t, "PostToolUse", agyRoot, 2), agentStateWorking, false},
		{agyPayload(t, "PostInvocation", agyRoot, nil), agentStateWorking, false},
		{agyPayload(t, "PreInvocation", agyRoot, map[string]any{"invocationNum": 1}), agentStateWorking, false},
		{agyPayload(t, "Stop", agyRoot, nil), agentStateWaiting, false},
	} {
		agyHooks(t, step.payload)
		assert.Equal(t, step.state, codexRow(t, database, row).AgentState.String, step.payload)
		assert.Equal(t, step.held, agyHeld(t, database, row), step.payload)
	}
}

func TestAgyToolWindowClosedByStop(t *testing.T) {
	database, _, row := agyRowFixture(t)
	agyHooks(t, agyPayload(t, "PreInvocation", agyRoot, nil), agyTool(t, "PreToolUse", agyRoot, 2))
	require.True(t, agyHeld(t, database, row))
	agyHooks(t, agyPayload(t, "Stop", agyRoot, map[string]any{"error": "boom"}))
	assert.False(t, agyHeld(t, database, row))
}

// The owner declined the call: no PostToolUse comes, the next prompt closes it.
func TestAgyToolWindowClosedByTheNextPrompt(t *testing.T) {
	database, _, row := agyRowFixture(t)
	agyHooks(t, agyPayload(t, "PreInvocation", agyRoot, nil), agyTool(t, "PreToolUse", agyRoot, 2),
		agyPayload(t, "PreInvocation", agyRoot, nil))
	assert.False(t, agyHeld(t, database, row))
}

// A program that died leaves its calls: a run started later is not held by them.
func TestAgyToolWindowNotInheritedByNextRun(t *testing.T) {
	now := agyClock(t)
	database, _, row := agyRowFixture(t)
	agyHooks(t, agyPayload(t, "PreInvocation", agyRoot, nil), agyTool(t, "PreToolUse", agyRoot, 2))
	require.True(t, agyHeld(t, database, row))
	next := now()
	open, err := database.OpenTools(row, next)
	require.NoError(t, err)
	assert.False(t, open)
	agyHooks(t, agyTool(t, "PreToolUse", agyRoot, 3))
	open, err = database.OpenTools(row, next)
	require.NoError(t, err)
	assert.True(t, open, "the new run's own call holds")
}

func TestAgySubagentToolHoldsReturn(t *testing.T) {
	agyClock(t)
	database, _, row := agyRowFixture(t)
	agyHooks(t, agyPayload(t, "PreInvocation", agyRoot, nil),
		agySubagent(t, agyPayload(t, "PreInvocation", agySub, nil)), agySubagent(t, agyTool(t, "PreToolUse", agySub, 2)))
	assert.True(t, agyHeld(t, database, row))
	s := codexRow(t, database, row)
	assert.Equal(t, agyRoot, s.AgentSessionID.String, "a subagent never moves the row")
	assert.Equal(t, agyTranscript(agyRoot), s.TranscriptPath.String)
	agyHooks(t, agySubagent(t, agyTool(t, "PostToolUse", agySub, 2)))
	assert.False(t, agyHeld(t, database, row))
}

// The parent ends its turn while the subagent waits in a permission prompt.
func TestAgySubagentPromptAfterParentStop(t *testing.T) {
	agyClock(t)
	database, _, row := agyRowFixture(t)
	agyHooks(t, agyPayload(t, "PreInvocation", agyRoot, nil), agyPayload(t, "Stop", agyRoot, map[string]any{"fullyIdle": false}),
		agySubagent(t, agyTool(t, "PreToolUse", agySub, 2)))
	assert.True(t, agyHeld(t, database, row))
	assert.Equal(t, agentStateWorking, codexRow(t, database, row).AgentState.String)
}

func TestAgyParentEventKeepsSubagentCall(t *testing.T) {
	database, _, row := agyRowFixture(t)
	agyHooks(t, agyPayload(t, "PreInvocation", agyRoot, nil), agySubagent(t, agyTool(t, "PreToolUse", agySub, 2)),
		agyPayload(t, "PostInvocation", agyRoot, nil), agyPayload(t, "PreInvocation", agyRoot, map[string]any{"invocationNum": 1}),
		agyPayload(t, "Stop", agyRoot, map[string]any{"fullyIdle": false}))
	assert.True(t, agyHeld(t, database, row))
}

func TestAgyParallelToolCalls(t *testing.T) {
	database, _, row := agyRowFixture(t)
	agyHooks(t, agyTool(t, "PreToolUse", agyRoot, 2), agyTool(t, "PreToolUse", agyRoot, 3), agyTool(t, "PostToolUse", agyRoot, 2))
	assert.True(t, agyHeld(t, database, row))
	agyHooks(t, agyTool(t, "PostToolUse", agyRoot, 3))
	assert.False(t, agyHeld(t, database, row))
}

// A subagent that died sends no more events: the parent's last Stop closes
// its call.
func TestAgyFullyIdleStopClosesAll(t *testing.T) {
	database, _, row := agyRowFixture(t)
	agyHooks(t, agyPayload(t, "PreInvocation", agyRoot, nil), agySubagent(t, agyTool(t, "PreToolUse", agySub, 2)),
		agyTool(t, "PreToolUse", agyRoot, 4), agyPayload(t, "Stop", agyRoot, nil))
	assert.False(t, agyHeld(t, database, row))
}

func TestAgyOpenToolsConcurrentWriters(t *testing.T) {
	database, _, row := agyRowFixture(t)
	h := moduleOf(t, "agy")
	const each = 8
	var wg sync.WaitGroup
	start := make(chan struct{})
	for step := range each {
		for _, p := range []string{agyTool(t, "PreToolUse", agyRoot, step), agySubagent(t, agyTool(t, "PreToolUse", agySub, step))} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				var errOut strings.Builder
				runCodexSessionStateHook(h, strings.NewReader(p), io.Discard, &errOut)
				assert.Empty(t, errOut.String())
			}()
		}
	}
	close(start)
	wg.Wait()
	var raw sql.NullString
	require.NoError(t, database.QueryRow(`SELECT agent_open_tools FROM terminal_sessions WHERE id = ?`, row).Scan(&raw))
	var calls map[string]map[string]string
	require.NoError(t, json.Unmarshal([]byte(raw.String), &calls))
	assert.Len(t, calls[agyRoot], each)
	assert.Len(t, calls[agySub], each)
}

// The puller's Interrupt: idle, the main conversation's call closed, a running
// subagent's kept.
func TestAgyToolWindowClosedByInterrupt(t *testing.T) {
	now := agyClock(t)
	database, _, row := agyRowFixture(t)
	agyHooks(t, agyPayload(t, "PreInvocation", agyRoot, nil), agyTool(t, "PreToolUse", agyRoot, 2))
	require.NoError(t, agyInterrupt(t, database, row, now()))
	assert.Equal(t, agentStateWaiting, codexRow(t, database, row).AgentState.String)
	assert.False(t, agyHeld(t, database, row))

	tick()
	agyHooks(t, agyPayload(t, "PreInvocation", agyRoot, nil), agySubagent(t, agyTool(t, "PreToolUse", agySub, 2)))
	require.NoError(t, agyInterrupt(t, database, row, now()))
	assert.True(t, agyHeld(t, database, row), "the subagent may still ask")
}

// The transcript names the step's start only, so the end's time is the file's:
// later than the call's own hook, and the Interrupt is recorded. A hook that
// comes after it wins.
func TestAgyInterruptNewerThanItsToolHook(t *testing.T) {
	now := agyClock(t)
	database, _, row := agyRowFixture(t)
	path := filepath.Join(t.TempDir(), agyRoot, "transcript_full.jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	at := map[string]any{"transcriptPath": path}
	pre := agyTool(t, "PreToolUse", agyRoot, 2)
	pre = strings.Replace(pre, agyTranscript(agyRoot), path, 1)
	agyHooks(t, agyPayload(t, "PreInvocation", agyRoot, at), pre)

	canceled := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"CANCELED","created_at":"2020-01-01T00:00:00Z"}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(canceled), 0o600))
	require.NoError(t, os.Chtimes(path, now(), now()))
	a, _ := sessionagent.For("agy")
	puller, ok := a.Watch()
	require.True(t, ok)
	turn, err := puller.LastTurn(path)
	require.NoError(t, err)
	require.True(t, turn.Aborted)
	require.NoError(t, agyInterrupt(t, database, row, turn.At))
	assert.Equal(t, agentStateWaiting, codexRow(t, database, row).AgentState.String)

	tick()
	agyHooks(t, agyPayload(t, "PreInvocation", agyRoot, at))
	require.NoError(t, agyInterrupt(t, database, row, turn.At))
	assert.Equal(t, agentStateWorking, codexRow(t, database, row).AgentState.String, "the older end changes nothing")
}

// No hook ever came: the row has no conversation and no transcript, so the
// feed waits and a restart has nothing to resume.
func TestAgyNoSessionStartFeedWaits(t *testing.T) {
	database, _, row := agyRowFixture(t)
	s := codexRow(t, database, row)
	assert.False(t, s.AgentSessionID.Valid)
	assert.Empty(t, storedTranscript(t, database, row))
	a, _ := sessionagent.For("agy")
	_, _, err := a.Transcript(sessionagent.Row{}).Open("")
	assert.True(t, errors.Is(err, terminal.ErrNoTranscript))
}

// A run no hook of the main conversation reported leaves nothing to resume:
// the reopen resumes only a stored conversation (sessionstart's Mode.Resume).
// A subagent's hook names the conversation to nobody either.
func TestAgyNoSessionStartResumeFresh(t *testing.T) {
	database, _, row := agyRowFixture(t)
	agyClock(t)
	agyHooks(t, agySubagent(t, agyTool(t, "PreToolUse", agySub, 1)))
	assert.False(t, codexRow(t, database, row).AgentSessionID.Valid)

	agyHooks(t, agyPayload(t, "PreInvocation", agyRoot, nil))
	assert.Equal(t, agyRoot, codexRow(t, database, row).AgentSessionID.String, "the next run has one")
}

// The hooks and the relaunch joined: the id and the transcript path that the
// first PreInvocation stores are what the next open resumes with `-r`; when
// the transcript is gone by then, the open starts a new conversation and the
// next hook stores that one.
func TestAgyHooksThenRelaunchResumes(t *testing.T) {
	database, _, row := agyRowFixture(t)
	agyClock(t)
	_, err := database.Exec(`UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, t.TempDir(), row)
	require.NoError(t, err)
	dir := filepath.Dir(sessionHostForTest(t))
	launched := filepath.Join(dir, "launched.txt")
	stub := filepath.Join(dir, "agyshell") // records the agent's command line, then stays
	require.NoError(t, os.WriteFile(stub, []byte("#!/bin/sh\nprintf '%s\\n' \"$WATCHTOWER_CODEX_COMMAND\" > '"+
		launched+".tmp' && mv '"+launched+".tmp' '"+launched+"'\nexec /bin/sleep 30\n"), 0o700))
	workbenchSessionShell = stub // restored by sessionHostForTest's cleanup
	orig := launchArgsOverrides
	t.Cleanup(func() { launchArgsOverrides = orig })
	launchArgsOverrides = map[harness.ID]harness.Override{"agy": {
		Binary: func() (string, error) { return "/opt/acme/bin/agy", nil }}}
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	reopen := func() string {
		t.Helper()
		_ = os.Remove(launched)
		p := sessionstart.NewPort(sessionStartDeps(cfg, database), nil)
		defer func() { _ = p.Close() }()
		require.NoError(t, p.Resume(t.Context(), row))
		waitFor(t, "the stub's command", func() bool { _, err := os.Stat(launched); return err == nil })
		b, err := os.ReadFile(launched)
		require.NoError(t, err)
		require.NoError(t, p.Stop(t.Context(), row))
		return string(b)
	}

	transcript := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	require.NoError(t, os.WriteFile(transcript, []byte("{}\n"), 0o600))
	agyHooks(t, agyPayload(t, "PreInvocation", agyRoot, map[string]any{"transcriptPath": transcript}))
	require.Equal(t, transcript, storedTranscript(t, database, row))
	assert.Regexp(t, `-r'? '?`+agyRoot, reopen())
	assert.Equal(t, agyRoot, codexRow(t, database, row).AgentSessionID.String)

	require.NoError(t, os.Remove(transcript))
	fresh := reopen()
	assert.Contains(t, fresh, "/opt/acme/bin/agy")
	assert.NotContains(t, fresh, agyRoot)
	assert.False(t, codexRow(t, database, row).AgentSessionID.Valid)
	agyHooks(t, agyPayload(t, "PreInvocation", agyOther, nil))
	assert.Equal(t, agyOther, codexRow(t, database, row).AgentSessionID.String)
}

// P9: Watchman cannot take an agy session: arming it is refused, an armed
// target does not cover it, and our PreToolUse hook answers no decision even
// with arming rows left over it. Its start is sessionstart's
// TestWatchmanStartsNoAgySession.
func TestWatchmanTakesNoAgySession(t *testing.T) {
	t.Run("arming", func(t *testing.T) {
		wb, _ := watchmanFixture(t)
		session, _ := armSession(t, wb, "agy", goalTarget(t, wb), false)
		_, _, err := armCLI(t, "arm", "--session", strconv.FormatInt(session, 10))
		require.ErrorIs(t, err, watchmangoal.ErrUnguarded)
		assert.Empty(t, armingRows(t))
	})
	t.Run("leftover arming", func(t *testing.T) {
		database, pid, row := agyRowFixture(t)
		armTargetOverSession(t, database, pid, row)
		armSessionForGuard(t, database, row)
		armed, err := database.WatchmanArmedSessions()
		require.NoError(t, err)
		assert.Empty(t, armed)
		push := agyPayload(t, "PreToolUse", agyRoot, map[string]any{"stepIdx": 1, "toolCall": map[string]any{
			"name": "run_command", "args": map[string]any{"CommandLine": "git push --force"}}})
		agyHooks(t, push) // empty output, which agy reads as no decision
	})
}

// holdWriteLock holds the write lock from another connection until release.
func holdWriteLock(t *testing.T, database *db.DB) (release func()) {
	t.Helper()
	other, err := db.Open(dbPathOf(t, database))
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close() })
	tx, err := other.Begin() // IMMEDIATE
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	return func() { require.NoError(t, tx.Rollback()) }
}

// agyToolOpen is what the check before a Return reads for the run started at
// started.
func agyToolOpen(t *testing.T, database *db.DB, row int64, started time.Time) bool {
	t.Helper()
	_, r, err := sessionline.Load(context.Background(), database, row, started, hookNow())
	require.NoError(t, err)
	return sessionstate.ToolOpen(r)
}

// Another writer holds the lock past the hook's budget: the hook still exits
// 0 and the call it could not record holds the Return.
func TestAgyToolHookOverAHeldLockHolds(t *testing.T) {
	now := agyClock(t)
	database, _, row := agyRowFixture(t)
	started := now()
	agyHooks(t, agyPayload(t, "PreInvocation", agyRoot, nil))
	require.False(t, agyToolOpen(t, database, row, started))

	release := holdWriteLock(t, database)
	out, errOut := agyHook(t, agyTool(t, "PreToolUse", agyRoot, 2))
	assert.Empty(t, out)
	assert.Contains(t, errOut, "open tool call not recorded")
	assert.NotContains(t, errOut, "not kept either")
	assert.True(t, agyToolOpen(t, database, row, started), "held while nobody knows")
	release()
	tick()
	assert.True(t, agyToolOpen(t, database, row, started))
	assert.False(t, agyToolOpen(t, database, row, now()), "a new run is not held by it")

	// A parallel call ends: the refused one is still open. Its own end clears it.
	agyHooks(t, agyTool(t, "PreToolUse", agyRoot, 3), agyTool(t, "PostToolUse", agyRoot, 3))
	assert.True(t, agyToolOpen(t, database, row, started))
	agyHooks(t, agyTool(t, "PostToolUse", agyRoot, 2))
	assert.False(t, agyToolOpen(t, database, row, started))
}

// The end the database refused holds too, until the turn's end or the exit.
func TestAgyToolEndOverAHeldLock(t *testing.T) {
	now := agyClock(t)
	database, _, row := agyRowFixture(t)
	started := now()
	for name, end := range map[string]func(){
		"stop": func() { agyHooks(t, agyPayload(t, "Stop", agyRoot, nil)) },
		"exit": func() { require.NoError(t, sessionToolGate{}.Ended(dbPathOf(t, database), row, now())) },
	} {
		agyHooks(t, agyPayload(t, "PreInvocation", agyRoot, nil), agyTool(t, "PreToolUse", agyRoot, 2))
		release := holdWriteLock(t, database)
		_, _ = agyHook(t, agyTool(t, "PostToolUse", agyRoot, 2))
		release()
		tick()
		assert.True(t, agyToolOpen(t, database, row, started), name)
		end()
		assert.False(t, agyToolOpen(t, database, row, started), name)
	}
}

// The hook cannot reach its row at all: the call is kept by the row id of its
// environment, and holds the Return. A Stop hook's change is kept the same way.
func TestAgyToolHookWithoutItsRowHolds(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, path string) (repair func()){
		"the database does not open": breakDB,
		"the row cannot be read": func(t *testing.T, path string) func() {
			rename := func(from, to string) {
				raw, err := sql.Open("sqlite3", path)
				require.NoError(t, err)
				defer raw.Close()
				_, err = raw.Exec(`PRAGMA legacy_alter_table = ON; ALTER TABLE ` + from + ` RENAME TO ` + to)
				require.NoError(t, err)
			}
			rename("terminal_sessions", "aside")
			return func() { rename("aside", "terminal_sessions") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			now := agyClock(t)
			database, _, row := agyRowFixture(t)
			path := dbPathOf(t, database)
			started := now()
			agyHooks(t, agyPayload(t, "PreInvocation", agyRoot, nil))
			require.NoError(t, database.Close())

			repair := damage(t, path)
			out, errOut := agyHook(t, agyTool(t, "PreToolUse", agyRoot, 2))
			assert.Empty(t, out)
			assert.Contains(t, errOut, "session state not recorded")
			assert.NotContains(t, errOut, "not kept either")
			repair()
			database, err := db.Open(path)
			require.NoError(t, err)
			t.Cleanup(func() { _ = database.Close() })
			assert.True(t, agyToolOpen(t, database, row, started), "held")
			agyHooks(t, agyTool(t, "PostToolUse", agyRoot, 2))
			assert.False(t, agyToolOpen(t, database, row, started))

			require.NoError(t, database.Close())
			repair = damage(t, path)
			_, _ = agyHook(t, agyPayload(t, "Stop", agyRoot, nil))
			repair()
			assert.NotEmpty(t, db.ToolsUnrecorded(path, row)["agy"], "the Stop's close of all")
		})
	}
}

// Neither the database nor the folder takes the change: agy still goes on.
func TestAgyToolHookNothingKeptNeverDenies(t *testing.T) {
	database, _, row := agyRowFixture(t)
	path := dbPathOf(t, database)
	require.NoError(t, database.Close())
	require.NoError(t, os.WriteFile(path, bytes.Repeat([]byte("not a database "), 400), 0o600))
	require.NoError(t, os.MkdirAll(db.SessionDir(path, row), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(db.SessionDir(path, row), "tools-agy"), nil, 0o600))
	out, errOut := agyHook(t, agyTool(t, "PreToolUse", agyRoot, 2))
	assert.Empty(t, out)
	assert.Contains(t, errOut, "not kept either")
}
