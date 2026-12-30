package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/watchmangoal"
)

func progressCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	reset := func() {
		watchmanProgressFlagWorkbench, watchmanProgressFlagSession, watchmanProgressFlagTarget, watchmanProgressFlagJSON = 0, 0, 0, false
	}
	reset()
	t.Cleanup(reset)
	return runWatchman(t, append([]string{"progress"}, args...)...)
}

// progressHostRuns has the session host run session from before its first call;
// with no host nothing runs, and progress shows no agent's doing.
func progressHostRuns(t *testing.T, session int64) {
	t.Helper()
	prev := watchmanProgressRuns
	watchmanProgressRuns = func(context.Context, *config.Config) (map[int64]time.Time, error) {
		return map[int64]time.Time{session: time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)}, nil
	}
	t.Cleanup(func() { watchmanProgressRuns = prev })
}

// Reading is open under an agent.
func TestWatchmanProgress_JSON(t *testing.T) {
	wb, _ := watchmanFixture(t)
	t.Setenv(agentEnvMarkers[0], "1")
	require.Error(t, refuseUnderAgent("anything"), "the test runs as an agent")
	prev := watchmanProgressClock
	watchmanProgressClock = func() time.Time { return time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { watchmanProgressClock = prev })

	root, task := goalTarget(t, wb), plainTarget(t, wb)
	var path string
	d := openAgentsTestMain(t, &path)
	for _, q := range []string{
		`UPDATE targets SET parent_id = ?2 WHERE id = ?1`,
		`UPDATE targets SET text = 'Cache', status = 'in_review' WHERE id = ?1 AND ?2`,
		`UPDATE targets SET status = 'in_progress' WHERE id = ?1 AND ?2`,
		`UPDATE target_status_history SET changed_at = '2026-12-10T08:00:00Z' WHERE target_id = ?1 AND ?2`,
	} {
		_, err := d.Exec(q, task, root)
		require.NoError(t, err)
	}
	session, _ := armSession(t, wb, "claude", root, false)
	w, s := strconv.FormatInt(wb, 10), strconv.FormatInt(session, 10)

	out, err := progressCLI(t, "--workbench", w, "--session", s, "--json")
	require.NoError(t, err, out)
	assert.Equal(t, []string{"error", "ok", "progress"}, jsonKeys(t, out))
	var r watchmanProgressJSON
	require.NoError(t, json.Unmarshal([]byte(out), &r))
	require.True(t, r.OK)
	assert.Equal(t, root, r.Progress.TargetID)
	assert.Equal(t, 1, r.Progress.Total)
	assert.Equal(t, 1, r.Progress.RoundsToday)
	require.Len(t, r.Progress.Items, 1)
	assert.Equal(t, time.Hour, r.Progress.Items[0].SinceChange)
	var raw struct {
		Progress map[string]json.RawMessage `json:"progress"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &raw))
	assert.Equal(t, []string{"corrections", "criteria", "decisions", "elsewhere", "held_by_rewrite", "items", "merged", "met", "root_now",
		"root_session_id", "rounds_today", "running", "target_id", "tasks", "timeline", "total"}, mapKeys(raw.Progress))
	var items, timeline []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw.Progress["items"], &items))
	require.NoError(t, json.Unmarshal(raw.Progress["timeline"], &timeline))
	assert.Equal(t, []string{"blocked", "changes", "now", "rounds", "session_id", "since_change_ns", "stage", "target_id", "title"}, mapKeys(items[0]),
		"serves and the commits are left out while empty")
	assert.JSONEq(t, `{}`, string(items[0]["changes"]))
	assert.JSONEq(t, `[{"start":"2026-12-10T08:00:00Z","end":"2026-12-10T08:00:00Z","sent_back":true}]`, string(items[0]["rounds"]))
	require.NotEmpty(t, timeline)
	assert.Equal(t, []string{"at", "kind", "ref", "text"}, mapKeys(timeline[0]))

	out, err = progressCLI(t, "--workbench", w, "--session", s)
	require.NoError(t, err)
	assert.Contains(t, out, "[code] Cache")
	assert.Contains(t, out, "Cache: Review → Code")

	out, err = progressCLI(t, "--workbench", w, "--session", "999", "--json")
	require.Error(t, err)
	var failed watchmanProgressJSON
	require.NoError(t, json.Unmarshal([]byte(out), &failed), out)
	assert.False(t, failed.OK)
	assert.Nil(t, failed.Progress)
	assert.NotEmpty(t, failed.Error)
	_, err = progressCLI(t, "--workbench", w)
	require.ErrorContains(t, err, "--session")
}

// watchman progress shows the open tool call of a working task's current
// conversation; whatever keeps it from being read leaves now empty and the
// rest as it is.
func TestWatchmanProgress_NowFromTranscript(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1", "conv-2")
	progressHostRuns(t, fx.session)
	root, task := plainTarget(t, fx.wb), plainTarget(t, fx.wb)
	lead, _ := armSession(t, fx.wb, "claude", root, false)
	set := func(query string, args ...any) {
		t.Helper()
		_, err := fx.database.Exec(query, args...)
		require.NoError(t, err)
	}
	set(`UPDATE targets SET parent_id = ?, status = 'in_progress' WHERE id = ?`, root, task)
	set(`UPDATE terminal_sessions SET target_id = ?, agent_state = 'working' WHERE id = ?`, task, fx.session)
	now := func() string {
		t.Helper()
		out, err := progressCLI(t, "--workbench", strconv.FormatInt(fx.wb, 10), "--session", strconv.FormatInt(lead, 10), "--json")
		require.NoError(t, err, out)
		var r watchmanProgressJSON
		require.NoError(t, json.Unmarshal([]byte(out), &r))
		require.Len(t, r.Progress.Items, 1)
		assert.Equal(t, fx.session, r.Progress.Items[0].SessionID)
		assert.Equal(t, "code", r.Progress.Items[0].Stage)
		return r.Progress.Items[0].Now
	}
	run := feedToolUse("a2", "toolu_b", "Bash", map[string]any{"command": "make test", "description": "Run the tests"})
	path := filepath.Join(fx.dir, "conv-2.jsonl")

	fx.transcript(t, "conv-1", feedUser("u1", "go"), run)
	assert.Empty(t, now(), "the current conversation has no transcript yet: the older one's call is not now")
	fx.transcript(t, "conv-2", feedUser("u1", "go"), run)
	assert.Equal(t, "Run the tests", now())
	fx.transcript(t, "conv-2", feedUser("u1", "go"), feedToolUse("a2", "toolu_b", "Bash", map[string]any{"command": "make test"}))
	assert.Equal(t, "Bash", now(), "never the raw command")
	fx.transcript(t, "conv-2", feedUser("u1", "go"), run)

	// Back to the first conversation: the ledger's last is still conv-2.
	fx.transcript(t, "conv-1", feedUser("u1", "go"), feedToolUse("a2", "toolu_a", "Bash", map[string]any{"command": "make lint", "description": "Lint"}))
	set(`UPDATE terminal_sessions SET agent_session_id = 'conv-1' WHERE id = ?`, fx.session)
	assert.Equal(t, "Lint", now(), "the current conversation's call, not the last one's")
	set(`DELETE FROM terminal_session_agent_sessions WHERE agent_session_id = 'conv-1'`)
	assert.Empty(t, now(), "the current id is not in the ledger")
	set(`UPDATE terminal_sessions SET agent_session_id = 'conv-2' WHERE id = ?`, fx.session)

	fx.transcript(t, "conv-2", feedUser("u1", "go"), feedToolUse("a2", "toolu_b", "TodoRead", map[string]any{}))
	assert.Equal(t, "TodoRead", now(), "no summary: the tool")
	fx.transcript(t, "conv-2", feedUser("u1", "go"), run, jsonRec(map[string]any{"type": "assistant", "uuid": "a3",
		"timestamp": "2026-10-01T10:00:20Z", "message": map[string]any{"id": "m3", "role": "assistant", "stop_reason": "end_turn",
			"content": []map[string]any{{"type": "text", "text": "done"}}}}))
	assert.Empty(t, now(), "the turn ended")
	fx.transcript(t, "conv-2", feedUser("u1", "go"), run)
	set(`UPDATE terminal_sessions SET agent_state = 'waiting' WHERE id = ?`, fx.session)
	assert.Empty(t, now(), "waiting")
	set(`UPDATE terminal_sessions SET agent_state = 'working' WHERE id = ?`, fx.session)

	var stderr bytes.Buffer
	read := sessionActivity(fx.database, &stderr)
	require.NoError(t, os.Remove(path))
	assert.Empty(t, now(), "missing transcript")
	assert.Empty(t, read(t.Context(), fx.session))
	assert.Empty(t, read(t.Context(), 999), "the session went in between")
	assert.Empty(t, stderr.String(), "not found is no error")

	require.NoError(t, os.WriteFile(path, []byte("secret words\n"), 0o600))
	assert.Empty(t, now(), "unreadable transcript")
	assert.Empty(t, read(t.Context(), fx.session))
	classLine := fmt.Sprintf("watchtower: activity of session %d: other\n", fx.session)
	assert.Equal(t, classLine, stderr.String())

	// An error with a path in it, for every user: root can read any file.
	set(`ALTER TABLE terminal_session_agent_sessions RENAME TO ledger_gone`)
	set(`CREATE VIEW terminal_session_agent_sessions AS SELECT * FROM "` + path + `"`)
	_, err := sessionCurrentAction(t.Context(), fx.database, fx.session)
	require.ErrorContains(t, err, path)
	stderr.Reset()
	assert.Empty(t, read(t.Context(), fx.session))
	assert.Equal(t, classLine, stderr.String(), "the class, never the error's text")
}

// --target reads the goal a session inherits from an ancestor; the session on
// that target itself is no task, but what its agent does is root_now.
func TestWatchmanProgress_TargetAndRootNow(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	progressHostRuns(t, fx.session)
	goal, child, task := plainTarget(t, fx.wb), plainTarget(t, fx.wb), plainTarget(t, fx.wb)
	lead, _ := armSession(t, fx.wb, "claude", child, false)
	set := func(query string, args ...any) {
		t.Helper()
		_, err := fx.database.Exec(query, args...)
		require.NoError(t, err)
	}
	set(`UPDATE targets SET parent_id = ? WHERE id = ?`, goal, child)
	set(`UPDATE targets SET parent_id = ? WHERE id = ?`, child, task)
	read := func(args ...string) watchmanProgressJSON {
		t.Helper()
		out, err := progressCLI(t, append([]string{"--workbench", strconv.FormatInt(fx.wb, 10), "--session",
			strconv.FormatInt(lead, 10), "--json"}, args...)...)
		require.NoError(t, err, out)
		var r watchmanProgressJSON
		require.NoError(t, json.Unmarshal([]byte(out), &r))
		return r
	}
	assert.Equal(t, child, read().Progress.TargetID, "without --target: the session's own target")
	inherited := read("--target", strconv.FormatInt(goal, 10)).Progress
	assert.Equal(t, goal, inherited.TargetID)
	require.Len(t, inherited.Items, 1)
	assert.Equal(t, task, inherited.Items[0].TargetID)
	assert.Zero(t, inherited.RootSessionID, "nothing live on the goal itself yet")

	set(`UPDATE terminal_sessions SET target_id = ?, agent_state = 'working' WHERE id = ?`, goal, fx.session)
	fx.transcript(t, "conv-1", feedUser("u1", "go"),
		feedToolUse("a2", "toolu_b", "Bash", map[string]any{"command": "make test", "description": "Run the tests"}))
	p := read("--target", strconv.FormatInt(goal, 10)).Progress
	assert.Equal(t, fx.session, p.RootSessionID)
	assert.Equal(t, "Run the tests", p.RootNow)
	assert.Equal(t, 1, p.Tasks, "the root is no task")
	require.Len(t, p.Items, 1)
	assert.Equal(t, task, p.Items[0].TargetID)
}

// --target is read only for a live session of the workbench, and only for its
// own target or one of that target's ancestors on the same workbench.
func TestWatchmanProgress_TargetIsTheSessionsOwnOrAnAncestor(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	goal, child, unrelated := plainTarget(t, fx.wb), plainTarget(t, fx.wb), plainTarget(t, fx.wb)
	_, err := fx.database.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, goal, child)
	require.NoError(t, err)
	lead, _ := armSession(t, fx.wb, "claude", child, false)
	otherWB, err := fx.database.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	foreign := plainTarget(t, otherWB)
	read := func(session, target int64) error {
		t.Helper()
		_, err := progressCLI(t, "--workbench", strconv.FormatInt(fx.wb, 10), "--session", strconv.FormatInt(session, 10),
			"--target", strconv.FormatInt(target, 10), "--json")
		return err
	}
	require.NoError(t, read(lead, goal), "an ancestor")
	require.NoError(t, read(lead, child), "its own target")
	for name, target := range map[string]int64{"unrelated": unrelated, "another workbench": foreign} {
		err := read(lead, target)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "is not the target of session", name)
	}
	_, err = fx.database.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, lead)
	require.NoError(t, err)
	require.ErrorIs(t, read(lead, goal), db.ErrTerminalSessionNotFound, "a deleted session")
}

// The text output shows no activity, so it reads no transcript.
func TestWatchmanProgress_TextReadsNoTranscript(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	progressHostRuns(t, fx.session)
	root, task := plainTarget(t, fx.wb), plainTarget(t, fx.wb)
	lead, _ := armSession(t, fx.wb, "claude", root, false)
	_, err := fx.database.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, root, task)
	require.NoError(t, err)
	_, err = fx.database.Exec(`UPDATE terminal_sessions SET target_id = ?, agent_state = 'working' WHERE id = ?`, task, fx.session)
	require.NoError(t, err)
	var reads int
	dir := agentsClaudeDir // the fixture restores it
	agentsClaudeDir = func() string { reads++; return dir() }
	args := []string{"--workbench", strconv.FormatInt(fx.wb, 10), "--session", strconv.FormatInt(lead, 10)}
	_, err = progressCLI(t, args...)
	require.NoError(t, err)
	assert.Zero(t, reads)
	_, err = progressCLI(t, append(args, "--json")...)
	require.NoError(t, err)
	assert.Equal(t, 1, reads)
}

// A Codex row keeps its current id in the same column; only such a row can be
// without one (until its first SessionStart).
func TestWatchmanProgress_NowOfCodex(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	home := t.TempDir()
	prev := terminalCodexHome
	terminalCodexHome = func() string { return home }
	t.Cleanup(func() { terminalCodexHome = prev })
	day := filepath.Join(home, "sessions", "2026", "10", "12")
	require.NoError(t, os.MkdirAll(day, 0o755))
	const first, second = "01a10000-0000-7000-8000-000000000101", "01a10000-0000-7000-8000-000000000102"
	for id, tool := range map[string]string{first: "first_tool", second: "second_tool"} {
		require.NoError(t, os.WriteFile(filepath.Join(day, "rollout-2026-10-12T12-00-00-"+id+".jsonl"), []byte(
			jsonRec(map[string]any{"timestamp": "2026-10-12T12:00:00Z", "type": "event_msg", "payload": map[string]any{"type": "task_started"}})+
				jsonRec(map[string]any{"timestamp": "2026-10-12T12:00:01Z", "type": "response_item", "payload": map[string]any{
					"type": "function_call", "name": tool, "call_id": "c1", "arguments": "{}"}})), 0o600))
	}
	res, err := fx.database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path) VALUES (?, 'codex', 'cx', '/tmp/acme')`, fx.wb)
	require.NoError(t, err)
	session, err := res.LastInsertId()
	require.NoError(t, err)
	var stderr bytes.Buffer
	read := sessionActivity(fx.database, &stderr)
	assert.Empty(t, read(t.Context(), session), "no conversation yet")
	_, err = fx.database.SetTerminalAgentSessionID(session, fx.wb, first, "")
	require.NoError(t, err)
	assert.Equal(t, "first_tool", read(t.Context(), session).Text)
	for _, id := range []string{second, first} {
		_, err = fx.database.SwitchTerminalAgentSessionID(session, fx.wb, id)
		require.NoError(t, err)
	}
	assert.Equal(t, "first_tool", read(t.Context(), session).Text, "back to the first")
	_, err = fx.database.Exec(`UPDATE terminal_sessions SET agent_session_id = NULL WHERE id = ?`, session)
	require.NoError(t, err)
	assert.Equal(t, "second_tool", read(t.Context(), session).Text, "no current id: the ledger's last")
	assert.Empty(t, stderr.String())
}

// feedToolResult completes the call id of a Claude transcript.
func feedToolResult(id string) string {
	return jsonRec(map[string]any{"type": "user", "uuid": "r-" + id, "timestamp": "2026-10-01T10:00:12Z",
		"message": map[string]any{"role": "user", "content": []map[string]any{{"type": "tool_result", "tool_use_id": id, "content": "ok"}}}})
}

// feedTurnEnd is the reply that ends a Claude turn.
func feedTurnEnd() string {
	return jsonRec(map[string]any{"type": "assistant", "uuid": "end", "timestamp": "2026-10-01T10:00:20Z",
		"message": map[string]any{"id": "m-end", "role": "assistant", "stop_reason": "end_turn",
			"content": []map[string]any{{"type": "text", "text": "done"}}}})
}

// A working turn always has a now line: the open call, else the last completed
// one, else "thinking"; an ended turn has none.
func TestSessionActivity(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	call := feedToolUse("a2", "toolu_b", "Bash", map[string]any{"command": "make lint"})
	read := sessionActivity(fx.database, t.Output())
	since := time.Date(2026, 10, 1, 10, 0, 9, 0, time.UTC) // feedToolUse's
	for name, tc := range map[string]struct {
		lines []string
		want  watchmangoal.Activity
	}{
		"open call": {[]string{call}, watchmangoal.Activity{Text: "make lint", Tool: "Bash", Since: since, CallID: "toolu_b", Known: true}},
		"parallel calls": {[]string{call, feedToolUse("a3", "toolu_c", "Read", map[string]any{"file_path": "plan.md"})},
			watchmangoal.Activity{Text: "plan.md", Tool: "Read", Detail: "plan.md", Since: since, CallID: "toolu_c",
				Others: []watchmangoal.OpenCall{{ID: "toolu_b", Since: since}}, Known: true}},
		"open call after a completed one": {[]string{call, feedToolResult("toolu_b"),
			feedToolUse("a3", "toolu_c", "Read", map[string]any{"file_path": "plan.md"})},
			watchmangoal.Activity{Text: "plan.md", Tool: "Read", Detail: "plan.md", Since: since, CallID: "toolu_c", Known: true}},
		"completed call": {[]string{call, feedToolResult("toolu_b")},
			watchmangoal.Activity{Text: "last: make lint", Tool: "Bash", Last: true, TurnAt: since.Add(3 * time.Second), Known: true}},
		"no call yet": {nil, watchmangoal.Activity{Text: "thinking", Tool: "thinking", TurnAt: since.Add(-9 * time.Second), Known: true}},
		"ended turn":  {[]string{call, feedToolResult("toolu_b"), feedTurnEnd()}, watchmangoal.Activity{Known: true}},
	} {
		t.Run(name, func(t *testing.T) {
			fx.transcript(t, "conv-1", append([]string{feedUser("u1", "go")}, tc.lines...)...)
			assert.Equal(t, tc.want, read(t.Context(), fx.session))
		})
	}
}

// Copilot ends its turn after every model step, so the last call's end stays the
// sign of life of a next step that has no call yet.
func TestSessionActivity_CopilotStepAfterACall(t *testing.T) {
	const conv = "00000000-0000-4000-8000-000000000200"
	fx := newSessionFeedFx(t, conv)
	_, err := fx.database.Exec(`UPDATE terminal_sessions SET kind = 'copilot' WHERE id = ?`, fx.session)
	require.NoError(t, err)
	home := t.TempDir()
	t.Setenv("COPILOT_HOME", home)
	t.Setenv(tools.TerminalSessionEnv, "")
	line := func(kind, at, data string) string {
		return fmt.Sprintf(`{"type":%q,"timestamp":"2026-10-01T%sZ","data":%s}`+"\n", kind, at, data)
	}
	dir := filepath.Join(home, "session-state", conv)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(
		line("user.message", "10:00:00", `{"content":"go"}`)+
			line("assistant.turn_start", "10:00:01", `{}`)+
			line("tool.execution_start", "10:00:02", `{"toolCallId":"t1","toolName":"bash","arguments":{"command":"make lint"}}`)+
			line("tool.execution_complete", "10:20:00", `{"toolCallId":"t1"}`)+
			line("assistant.turn_end", "10:20:01", `{}`)+
			line("assistant.turn_start", "10:20:02", `{}`)), 0o600))
	assert.Equal(t, watchmangoal.Activity{Text: "thinking", Tool: "thinking", TurnAt: time.Date(2026, 10, 1, 10, 20, 0, 0, time.UTC), Known: true},
		sessionActivity(fx.database, t.Output())(t.Context(), fx.session))
}

// What `watchman progress` prints of a task's now once its call completed:
// the tool's name, never the command; before the first call, "thinking".
func TestWatchmanProgress_PrintsTheLastAction(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	progressHostRuns(t, fx.session)
	root, task := plainTarget(t, fx.wb), plainTarget(t, fx.wb)
	lead, _ := armSession(t, fx.wb, "claude", root, false)
	_, err := fx.database.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, root, task)
	require.NoError(t, err)
	_, err = fx.database.Exec(`UPDATE terminal_sessions SET target_id = ?, agent_state = 'working' WHERE id = ?`, task, fx.session)
	require.NoError(t, err)
	now := func() string {
		t.Helper()
		out, err := progressCLI(t, "--workbench", strconv.FormatInt(fx.wb, 10), "--session", strconv.FormatInt(lead, 10), "--json")
		require.NoError(t, err, out)
		assert.NotContains(t, out, "make lint")
		var r watchmanProgressJSON
		require.NoError(t, json.Unmarshal([]byte(out), &r))
		require.Len(t, r.Progress.Items, 1)
		return r.Progress.Items[0].Now
	}
	fx.transcript(t, "conv-1", feedUser("u1", "go"))
	assert.Equal(t, "thinking", now())
	fx.transcript(t, "conv-1", feedUser("u1", "go"),
		feedToolUse("a2", "toolu_b", "Bash", map[string]any{"command": "make lint"}), feedToolResult("toolu_b"))
	assert.Equal(t, "last: Bash", now())
}
