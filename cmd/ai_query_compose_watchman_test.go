package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlog"
	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/orchestrator"
	"watchtower/internal/sessionhost"
	"watchtower/internal/tools"
	"watchtower/internal/watchmangoal"
)

// newGoalComposeEnv is composeEnv with a target's Watchman chat as its chat.
func newGoalComposeEnv(t *testing.T) (e *composeEnv, target string) {
	t.Helper()
	clearAgentMarkers(t) // a goal-chat turn never starts under an agent
	e = newComposeEnv(t, false)
	id, err := e.d.CreateTarget(db.Target{Text: "Ship the search", Intent: "", Level: "day", PeriodStart: "2026-12-10", PeriodEnd: "2026-12-10",
		Status: "todo", Priority: "medium", Ownership: "mine", SourceType: "manual"})
	require.NoError(t, err)
	require.NoError(t, e.d.WithTx(func(tx *sql.Tx) (err error) {
		e.conv, err = watchmangoal.ConversationFor(tx, id)
		return err
	}))
	return e, fmt.Sprint(id)
}

func (e *composeEnv) goalArgs(turn string, extra ...string) []string {
	return append([]string{"ai", "query", "--config", e.cfg, "--db-path", e.dbPath, "--events", "v2", "--prompt-stdin",
		"--persist", "--conversation", fmt.Sprint(e.conv), "--turn", turn, "--compose", "watchman_goal"}, extra...)
}

// TestQueryCompose_WatchmanGoalTurn: the turn's prompts come from the
// target; a second child of the same key is turn_exists; a remember line is
// plain text here (nothing in this chat writes without an Approve).
func TestQueryCompose_WatchmanGoalTurn(t *testing.T) {
	e, target := newGoalComposeEnv(t)
	text := "remember: always run the tests"
	args := e.goalArgs("hub-k1", "--context-type", "watchman_goal", "--context-id", target)
	evs := runQuery(t, query(t, text, ptr(text), ""), args...)
	assert.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
	assert.Contains(t, e.captured(t, "system.txt"), "You are Watchman")
	// No --tools: nothing to read with, so no read-first rule.
	assert.NotContains(t, e.captured(t, "system.txt"), "read with the tools before you answer")
	assert.Contains(t, e.captured(t, "system.txt"), "You have no tools to read with either")
	assert.Contains(t, e.captured(t, "prompt.txt"), "Ship the search")
	assert.Equal(t, 2, rowCount(t, e.d, e.conv))
	var remembered int
	require.NoError(t, e.d.QueryRow(`SELECT COUNT(*) FROM instruction_chat_outcomes`).Scan(&remembered))
	assert.Zero(t, remembered)

	ev, ok := firstOf(runQuery(t, query(t, text, ptr(text), ""), args...), chat.EventError)
	require.True(t, ok)
	assert.Equal(t, chat.ReasonTurnExists, ev.Reason)
	assert.Equal(t, 2, rowCount(t, e.d, e.conv))
}

// TestQueryCompose_WatchmanGoalNow: the open tool call of a task's working
// agent is in the turn's prompt. A transcript that cannot be read leaves it
// out, and stderr names the session, not the path or the text.
func TestQueryCompose_WatchmanGoalNow(t *testing.T) {
	e, goal := newGoalComposeEnv(t)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	wb, err := e.d.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	insert := func(query string, args ...any) int64 {
		t.Helper()
		res, err := e.d.Exec(query, args...)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	insert(`UPDATE targets SET project_id = ? WHERE id = ?`, wb, goal)
	task := insert(`INSERT INTO targets (text, period_start, period_end, project_id, parent_id, status)
		VALUES ('Index the docs', '2026-12-10', '2026-12-10', ?, ?, 'in_progress')`, wb, goal)
	const session = `INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id, agent_state)
		VALUES (?, 'claude', 'T', ?, ?, ?, 'working')`
	lead := insert(session, wb, folder, "conv-lead", goal)
	armSessionForGuard(t, e.d, lead)
	agent := insert(session, wb, folder, "conv-task", task)
	// The host runs the task's agent, from before its call, and not the lead.
	// Its scope is the config's workspace, whatever --db-path says.
	serveRuns(t, sessionhost.SessionInfo{Row: agent, Scope: sessionhost.Scope((&config.Config{ActiveWorkspace: "test-ws"}).DBPath()),
		StartedAtMs: time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC).UnixMilli()})
	path := filepath.Join(agentsClaudeDir(), "projects", agentlog.Slug(folder), "conv-task.jsonl") // under the test's HOME
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	turn := func(key, transcript string) (prompt, stderr string) {
		t.Helper()
		require.NoError(t, os.WriteFile(path, []byte(transcript), 0o600))
		p := startCLI(t, e.goalArgs(key)...)
		_, err := p.stdin.Write(query(t, "Hi", ptr("Hi"), ""))
		require.NoError(t, err)
		require.NoError(t, p.stdin.Close())
		require.NoError(t, p.wait())
		return e.captured(t, "prompt.txt"), p.stderr.String()
	}

	prompt, stderr := turn("k1", feedUser("u1", "go")+feedToolUse("a2", "toolu_b", "Bash", map[string]any{"command": "make docs-index", "description": "Index the pages"}))
	assert.Contains(t, prompt, `"now":"Index the pages"`)
	assert.NotContains(t, stderr, "activity of session")

	prompt, stderr = turn("k2", "secret words\n")
	assert.Contains(t, prompt, "Index the docs")
	assert.NotContains(t, prompt, `"now":`)
	assert.Contains(t, prompt, `"working":true`)
	assert.Contains(t, "\n"+stderr, fmt.Sprintf("\nwatchtower: activity of session %d: other\n", agent))
	assert.NotContains(t, stderr, "secret")
	assert.NotContains(t, stderr, "conv-task")

	// The armed agent died in that call (no host runs it): its parked stall
	// stands.
	insert(`UPDATE terminal_sessions SET agent_state = 'waiting' WHERE project_id = ?`, wb)
	at := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	require.NoError(t, e.d.UpsertWatchmanStall(db.WatchmanStallRow{SessionID: lead, StoppedAt: at, ParkedAt: &at}))
	path = filepath.Join(filepath.Dir(path), "conv-lead.jsonl")
	prompt, _ = turn("k3", feedUser("u1", "go")+feedToolUse("a2", "toolu_b", "Bash", map[string]any{"command": "make docs-index", "description": "Index the pages"}))
	assert.Contains(t, prompt, `"stalled":true`)
	assert.NotContains(t, prompt, `"now":`)
}

// The age of a handed-over session's open call is known only from the host's
// run start, so `ai query --compose watchman_goal` gives the prompt that read,
// in the config's workspace whatever --db-path says.
func TestQueryCompose_WatchmanGoalCallAge(t *testing.T) {
	call := time.Date(2026, 10, 1, 10, 0, 9, 0, time.UTC) // feedToolUse's
	t.Run("a call of this run", func(t *testing.T) {
		prompt := goalCallPrompt(t, call.Add(-9*time.Second))
		assert.Contains(t, prompt, `"now":"Index the pages"`)
		assert.Contains(t, prompt, `"now_for_min":`)
	})
	// The run started after the call: the call died with the run before.
	t.Run("a call of an earlier run", func(t *testing.T) {
		prompt := goalCallPrompt(t, call.Add(time.Minute))
		assert.Contains(t, prompt, `"working":true`)
		assert.NotContains(t, prompt, `"now":`)
		assert.NotContains(t, prompt, `"now_for_min":`)
	})
}

// goalCallPrompt is the prompt of a goal turn whose armed lead has an open
// call and a run the host says started at started.
func goalCallPrompt(t *testing.T, started time.Time) string {
	t.Helper()
	e, goal := newGoalComposeEnv(t)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	wb, err := e.d.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	_, err = e.d.Exec(`UPDATE targets SET project_id = ? WHERE id = ?`, wb, goal)
	require.NoError(t, err)
	res, err := e.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id, agent_state)
		VALUES (?, 'claude', 'T', ?, 'conv-lead', ?, 'working')`, wb, folder, goal)
	require.NoError(t, err)
	lead, err := res.LastInsertId()
	require.NoError(t, err)
	armSessionForGuard(t, e.d, lead)
	serveRuns(t, sessionhost.SessionInfo{Row: lead, Scope: sessionhost.Scope((&config.Config{ActiveWorkspace: "test-ws"}).DBPath()),
		StartedAtMs: started.UnixMilli()})
	path := filepath.Join(agentsClaudeDir(), "projects", agentlog.Slug(folder), "conv-lead.jsonl") // under the test's HOME
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(feedUser("u1", "go")+
		feedToolUse("a2", "toolu_b", "Bash", map[string]any{"command": "make docs-index", "description": "Index the pages"})), 0o600))

	p := startCLI(t, e.goalArgs("k1")...)
	_, err = p.stdin.Write(query(t, "Hi", ptr("Hi"), ""))
	require.NoError(t, err)
	require.NoError(t, p.stdin.Close())
	require.NoError(t, p.wait())
	return e.captured(t, "prompt.txt")
}

// liveActivity asks the host once and counts a call only in the live run; a
// host that does not answer leaves none, and stderr says so.
func TestLiveActivity(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	fx.transcript(t, "conv-1", feedUser("u1", "go"), feedToolUse("a2", "toolu_b", "Bash", map[string]any{"command": "make lint"}))
	started := time.Date(2026, 10, 1, 10, 0, 9, 0, time.UTC) // feedToolUse's
	for name, tc := range map[string]struct {
		runs map[int64]time.Time
		err  error
		open bool
		text string
	}{
		"its own run":             {runs: map[int64]time.Time{fx.session: started.Add(-time.Minute)}, open: true, text: "make lint"},
		"a later run":             {runs: map[int64]time.Time{fx.session: started.Add(time.Minute)}},
		"no run":                  {runs: map[int64]time.Time{}},
		"the host did not answer": {err: errors.New("asking the session host"), text: "make lint"},
	} {
		t.Run(name, func(t *testing.T) {
			var stderr strings.Builder
			asked := 0
			read := liveActivity(t.Context(), fx.database, &stderr, func(context.Context) (map[int64]time.Time, error) {
				asked++
				return tc.runs, tc.err
			})
			for range 2 {
				a := read(t.Context(), fx.session)
				assert.Equal(t, tc.open, !a.Since.IsZero())
				assert.Equal(t, tc.text, a.Text)
			}
			assert.Equal(t, 1, asked)
			assert.Equal(t, tc.err != nil, strings.Contains(stderr.String(), "asking the session host"))
		})
	}
}

// TestWatchmanGoalNow_NoSecretReachesThePrompt: an agent's now never carries a
// shell command, and any other text of its tool call is redacted before it is
// cut.
// The owner's own view keeps the command.
func TestWatchmanGoalNow_NoSecretReachesThePrompt(t *testing.T) {
	key := "sk-" + strings.Repeat("canary", 6)
	fx := newSessionFeedFx(t, "conv-1")
	home := t.TempDir()
	prev := terminalCodexHome
	terminalCodexHome = func() string { return home }
	// composeWatchmanGoal with tools pins the MCP child's workbench and the
	// turn clock (pinGoalTurn): put them back for the tests after this one.
	savedWB, savedClock := aiFlagChatWorkbench, orchestratorTurnClock
	t.Cleanup(func() {
		terminalCodexHome = prev
		aiFlagChatWorkbench, orchestratorTurnClock = savedWB, savedClock
	})
	day := filepath.Join(home, "sessions", "2026", "10", "12")
	require.NoError(t, os.MkdirAll(day, 0o755))
	const rollout = "01a10000-0000-7000-8000-000000000101"

	goal := plainTarget(t, fx.wb)
	claude := fx.session
	res, err := fx.database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path) VALUES (?, 'codex', 'cx', '/tmp/acme')`, fx.wb)
	require.NoError(t, err)
	codex, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = fx.database.SetTerminalAgentSessionID(codex, fx.wb, rollout, "")
	require.NoError(t, err)
	for _, s := range []int64{claude, codex} {
		armSessionForGuard(t, fx.database, s)
	}
	var conv int64
	require.NoError(t, fx.database.WithTx(func(tx *sql.Tx) (err error) {
		conv, err = watchmangoal.ConversationFor(tx, goal)
		return err
	}))

	bash := func(in map[string]any) string { return feedToolUse("a2", "toolu_b", "Bash", in) }
	call := func(payload map[string]any) string {
		payload["call_id"] = "c1"
		return jsonRec(map[string]any{"timestamp": "2026-10-12T12:00:01Z", "type": "response_item", "payload": payload})
	}
	short, long := strings.Repeat("a", 110)+" ", strings.Repeat("a", 190)+" " // the feed cuts at 120 characters, the prompt at 200
	for name, tc := range map[string]struct {
		session          int64
		call, want, sees string
	}{
		"command without a description": {claude, bash(map[string]any{"command": "deploy --pin canary"}), "Bash", "deploy --pin canary"},
		"description":                   {claude, bash(map[string]any{"command": "deploy canary", "description": "Deploy with " + key}), "Deploy with [secret]", "Deploy with " + key},
		"search query": {claude, feedToolUse("a2", "toolu_b", "WebSearch", map[string]any{"query": "who owns " + key}),
			"who owns [secret]", "who owns " + key},
		"over the feed's cut":   {claude, bash(map[string]any{"description": short + key}), short + "[secret]", short + "sk-canar…"},
		"over the prompt's cut": {claude, bash(map[string]any{"description": long + key}), long + "[secret]", strings.Repeat("a", 119) + "…"},
		"codex shell": {codex, call(map[string]any{"type": "function_call", "name": "shell", "arguments": `{"command":["deploy","canary"]}`}),
			"shell", "deploy canary"},
		"codex custom tool": {codex, call(map[string]any{"type": "custom_tool_call", "name": "functions.exec",
			"input": `await tools.exec_command({cmd:"deploy canary"})`}), "functions.exec", "deploy canary"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := fx.database.Exec(`UPDATE terminal_sessions SET agent_state = 'working', target_id = CASE id WHEN ? THEN ? END`, tc.session, goal)
			require.NoError(t, err)
			if tc.session == claude {
				fx.transcript(t, "conv-1", feedUser("u1", "go"), tc.call)
			} else {
				started := jsonRec(map[string]any{"timestamp": "2026-10-12T12:00:00Z", "type": "event_msg", "payload": map[string]any{"type": "task_started"}})
				require.NoError(t, os.WriteFile(filepath.Join(day, "rollout-2026-10-12T12-00-00-"+rollout+".jsonl"), []byte(started+tc.call), 0o600))
			}
			assert.Equal(t, tc.sees, sessionActivity(fx.database, t.Output())(t.Context(), tc.session).Text)
			system, prompt, err := composeWatchmanGoal(t.Context(), fx.database, conv, "t1", "Hi", true, true, t.Logf)
			require.NoError(t, err)
			assert.NotContains(t, system+prompt, "canar")
			assert.Contains(t, prompt, fmt.Sprintf(`"now":%q`, tc.want))
		})
	}
}

// A completed call is a `last:` line: the data block gets the tool's name and
// no part of the command.
func TestCompose_LastActionCarriesNoCommand(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	savedWB, savedClock := aiFlagChatWorkbench, orchestratorTurnClock
	t.Cleanup(func() { aiFlagChatWorkbench, orchestratorTurnClock = savedWB, savedClock })
	goal := plainTarget(t, fx.wb)
	armSessionForGuard(t, fx.database, fx.session)
	_, err := fx.database.Exec(`UPDATE terminal_sessions SET target_id = ?, agent_state = 'working' WHERE id = ?`, goal, fx.session)
	require.NoError(t, err)
	var conv int64
	require.NoError(t, fx.database.WithTx(func(tx *sql.Tx) (err error) {
		conv, err = watchmangoal.ConversationFor(tx, goal)
		return err
	}))
	fx.transcript(t, "conv-1", feedUser("u1", "go"),
		feedToolUse("a2", "toolu_b", "Bash", map[string]any{"command": "deploy --pin canary"}), feedToolResult("toolu_b"))

	system, prompt, err := composeWatchmanGoal(t.Context(), fx.database, conv, "t1", "Hi", true, true, t.Logf)
	require.NoError(t, err)
	assert.Contains(t, prompt, `"now":"last: Bash"`)
	assert.NotContains(t, system+prompt, "canary")
	assert.NotContains(t, system+prompt, "deploy")
}

// TestQueryCompose_WatchmanGoalRetry: --expect-reply works on this kind:
// the newest reply runs, an older one is stale.
func TestQueryCompose_WatchmanGoalRetry(t *testing.T) {
	e, _ := newGoalComposeEnv(t)
	_, err := e.d.Exec(`INSERT INTO chat_messages (id, conversation_id, role, text, created_at, turn_id)
		VALUES (50, ?, 'user', 'Hi', 1, 'a'), (51, ?, 'assistant', 'one', 2, 'a'), (52, ?, 'assistant', 'two', 3, 'b')`, e.conv, e.conv, e.conv)
	require.NoError(t, err)
	ev, ok := firstOf(runQuery(t, query(t, "Hi", nil, ""), e.goalArgs("r1", "--expect-reply", "51")...), chat.EventError)
	require.True(t, ok)
	assert.Equal(t, chat.ReasonStaleRetry, ev.Reason)
	evs := runQuery(t, query(t, "Hi", nil, ""), e.goalArgs("r2", "--expect-reply", "52")...)
	assert.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
}

// TestQueryCompose_WatchmanGoalRetryLeavesTheRerunAnswerOut: a Retry's
// prompt walks from the owner message it reruns (#3014 D3b), so the partial
// answer it reruns is not replayed to the model.
func TestQueryCompose_WatchmanGoalRetryLeavesTheRerunAnswerOut(t *testing.T) {
	e, _ := newGoalComposeEnv(t)
	_, err := e.d.Exec(`INSERT INTO chat_messages (id, conversation_id, role, text, status, created_at, turn_id, parent_id)
		VALUES (50, ?, 'user', 'Hi', 'complete', 1, 'a', NULL), (51, ?, 'assistant', 'half an answer', 'partial', 2, 'a', 50)`,
		e.conv, e.conv)
	require.NoError(t, err)
	_, err = e.d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = 51 WHERE id = ?`, e.conv)
	require.NoError(t, err)
	evs := runQuery(t, query(t, "Hi", nil, ""), e.goalArgs("r1", "--expect-reply", "51")...)
	require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
	assert.NotContains(t, e.captured(t, "prompt.txt"), "half an answer")
}

// TestQueryCompose_WatchmanLeafMovedBeforeStart: a select that moves the
// leaf off the branch a turn was composed on, between the compose and the
// start, refuses the turn (branch_moved) and writes nothing (#3014 D3b).
func TestQueryCompose_WatchmanLeafMovedBeforeStart(t *testing.T) {
	e, _ := newGoalComposeEnv(t)
	_, err := e.d.Exec(`INSERT INTO chat_messages (id, conversation_id, role, text, status, created_at, turn_id, parent_id)
		VALUES (50, ?, 'user', 'q1', 'complete', 1, 'a', NULL), (51, ?, 'assistant', 'a1', 'complete', 2, 'a', 50),
		(52, ?, 'user', 'other', 'complete', 3, 'b', 50), (53, ?, 'assistant', 'other reply', 'complete', 4, 'b', 52)`,
		e.conv, e.conv, e.conv, e.conv)
	require.NoError(t, err)
	_, err = e.d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = 51 WHERE id = ?`, e.conv)
	require.NoError(t, err)
	t.Setenv(composeLeafBeforeStartEnv, "53")
	evs := runQuery(t, query(t, "go on", ptr("go on"), ""), e.goalArgs("t1")...)
	assert.NotContains(t, eventTypes(evs), chat.EventStarted)
	ev, ok := firstOf(evs, chat.EventError)
	require.True(t, ok, "%+v", evs)
	assert.Equal(t, chat.ReasonBranchMoved, ev.Reason)
	assert.Equal(t, 4, rowCount(t, e.d, e.conv), "nothing is written")
	var leaf int64
	require.NoError(t, e.d.QueryRow(`SELECT active_leaf_message_id FROM chat_conversations WHERE id = ?`, e.conv).Scan(&leaf))
	assert.Equal(t, int64(53), leaf)
}

// legacyTail seeds a goal chat whose last two rows an older binary appended
// with no link and without moving the leaf: 50 and 51 are linked (leaf 51,
// or the leaf given), 52 and 53 are the unlinked tail.
func legacyTail(t *testing.T, e *composeEnv, leaf int64) {
	t.Helper()
	_, err := e.d.Exec(`INSERT INTO chat_messages (id, conversation_id, role, text, status, created_at, turn_id, parent_id)
		VALUES (50, ?, 'user', 'first question', 'complete', 1, 'a', NULL), (51, ?, 'assistant', 'first answer', 'complete', 2, 'a', 50),
		(52, ?, 'user', 'tail question', 'complete', 3, 'b', NULL), (53, ?, 'assistant', 'tail answer', 'complete', 4, 'b', NULL)`,
		e.conv, e.conv, e.conv, e.conv)
	require.NoError(t, err)
	_, err = e.d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, leaf, e.conv)
	require.NoError(t, err)
}

// TestQueryCompose_WatchmanLegacyTail: rows an older binary appended after
// the leaf with no link are on the branch every reader sees, as the next
// link writes them (#3014 D3b): a Retry of the tail's answer starts (no
// branch_moved) with the history before it; a new send replays the whole
// tail and hangs under it; a leaf whose row is gone replays the tail's
// question with its answer.
func TestQueryCompose_WatchmanLegacyTail(t *testing.T) {
	t.Run("a Retry", func(t *testing.T) {
		e, _ := newGoalComposeEnv(t)
		legacyTail(t, e, 51)
		evs := runQuery(t, query(t, "tail question", nil, ""), e.goalArgs("r1", "--expect-reply", "53")...)
		require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
		prompt := e.captured(t, "prompt.txt")
		assert.Contains(t, prompt, "first answer")
		assert.Contains(t, prompt, "tail question")
		assert.NotContains(t, prompt, "tail answer", "the rerun answer is left out")
	})
	t.Run("a new send", func(t *testing.T) {
		e, _ := newGoalComposeEnv(t)
		legacyTail(t, e, 51)
		evs := runQuery(t, query(t, "go on", ptr("go on"), ""), e.goalArgs("t1")...)
		require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
		prompt := e.captured(t, "prompt.txt")
		assert.Contains(t, prompt, "first answer")
		assert.Contains(t, prompt, "tail question")
		assert.Contains(t, prompt, "tail answer")
		var parent int64
		require.NoError(t, e.d.QueryRow(`SELECT parent_id FROM chat_messages WHERE conversation_id = ? AND text = 'go on'`, e.conv).Scan(&parent))
		assert.Equal(t, int64(53), parent, "the link puts under the new row what the prompt read")
	})
	t.Run("another branch picked before the start", func(t *testing.T) {
		// The prompt replayed the tail after 51; picking the older root 45
		// re-hangs the tail under 45, though the tail still holds the anchor.
		e, _ := newGoalComposeEnv(t)
		_, err := e.d.Exec(`INSERT INTO chat_messages (id, conversation_id, role, text, status, created_at, turn_id, parent_id)
			VALUES (45, ?, 'user', 'other root', 'complete', 0, 'c', NULL)`, e.conv)
		require.NoError(t, err)
		legacyTail(t, e, 51)
		t.Setenv(composeLeafBeforeStartEnv, "45")
		evs := runQuery(t, query(t, "go on", ptr("go on"), ""), e.goalArgs("t1")...)
		assert.NotContains(t, eventTypes(evs), chat.EventStarted)
		ev, ok := firstOf(evs, chat.EventError)
		require.True(t, ok, "%+v", evs)
		assert.Equal(t, chat.ReasonBranchMoved, ev.Reason)
		assert.Equal(t, 5, rowCount(t, e.d, e.conv), "nothing is written")
	})
	t.Run("a note chains an unlinked chat before the start", func(t *testing.T) {
		// Every row an older binary's (no base): the note links them as one
		// path from 50, which is the path the prompt read, so the turn starts.
		e, _ := newGoalComposeEnv(t)
		_, err := e.d.Exec(`INSERT INTO chat_messages (id, conversation_id, role, text, status, created_at, turn_id, parent_id)
			VALUES (50, ?, 'user', 'tail question', 'complete', 1, 'b', NULL), (51, ?, 'assistant', 'tail answer', 'complete', 2, 'b', NULL)`,
			e.conv, e.conv)
		require.NoError(t, err)
		_, err = e.d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = NULL WHERE id = ?`, e.conv)
		require.NoError(t, err)
		t.Setenv(composeNoteBeforeStartEnv, "1")
		evs := runQuery(t, query(t, "go on", ptr("go on"), ""), e.goalArgs("t1")...)
		require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
		prompt := e.captured(t, "prompt.txt")
		assert.Contains(t, prompt, "tail question")
		assert.Contains(t, prompt, "tail answer")
		var note, parent int64
		require.NoError(t, e.d.QueryRow(`SELECT id FROM chat_messages WHERE conversation_id = ? AND text = 'watchman note'`, e.conv).Scan(&note))
		require.NoError(t, e.d.QueryRow(`SELECT parent_id FROM chat_messages WHERE conversation_id = ? AND text = 'go on'`, e.conv).Scan(&parent))
		assert.Equal(t, note, parent, "the turn hangs under the note")
	})
	t.Run("a leaf whose row is gone", func(t *testing.T) {
		e, _ := newGoalComposeEnv(t)
		legacyTail(t, e, 99999)
		evs := runQuery(t, query(t, "go on", ptr("go on"), ""), e.goalArgs("t1")...)
		require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
		prompt := e.captured(t, "prompt.txt")
		assert.Contains(t, prompt, "first answer")
		assert.Contains(t, prompt, "tail question")
		assert.Contains(t, prompt, "tail answer")
	})
}

// TestQueryCompose_KindsDoNotMix: each kind takes its own chats, surface and
// context only; nothing is written and no lock file is made.
func TestQueryCompose_KindsDoNotMix(t *testing.T) {
	e, target := newGoalComposeEnv(t)
	for name, c := range map[string]struct {
		args   []string
		says   string
		reason string
	}{
		"a Tune turn in a goal chat":  {e.args(e.conv, "t1"), "not a", chat.ReasonNotFound},
		"another surface":             {e.goalArgs("t1", "--tools", "chat", "--surface", "main"), "--surface watchman", ""},
		"the Tune context type":       {e.goalArgs("t1", "--context-type", "inbox_tuning", "--context-id", target), "--context-type watchman_goal", ""},
		"another target's context id": {e.goalArgs("t1", "--context-type", "watchman_goal", "--context-id", target+"0"), "is not the conversation's", ""},
	} {
		t.Run(name, func(t *testing.T) {
			ev := refusedBeforeStart(t, e, runQuery(t, query(t, "Hi", ptr("Hi"), ""), c.args...))
			assert.Contains(t, ev.Message, c.says)
			assert.Equal(t, c.reason, ev.Reason)
		})
	}
	tune := e.newChat(t, "inbox_tuning", "3")
	e.conv = tune
	ev := refusedBeforeStart(t, e, runQuery(t, query(t, "Hi", ptr("Hi"), ""), e.goalArgs("t1")...))
	assert.Equal(t, chat.ReasonNotFound, ev.Reason)
	assert.Contains(t, ev.Message, watchmangoal.ErrNotAGoalChat.Error())
	_, err := os.Stat(filepath.Join(e.dir, "chat_turns"))
	assert.ErrorIs(t, err, os.ErrNotExist)
}

// TestQueryCompose_WatchmanToolTurn: a turn with its tools runs on the
// watchman surface (AGENT-04, ask #2332) and is written like one without.
func TestQueryCompose_WatchmanToolTurn(t *testing.T) {
	e, target := newGoalComposeEnv(t)
	evs := runQuery(t, query(t, "Hi", ptr("Hi"), ""),
		e.goalArgs("t1", "--tools", "chat", "--surface", watchmangoal.ChatSurface, "--context-type", "watchman_goal", "--context-id", target)...)
	assert.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
	assert.Equal(t, 2, rowCount(t, e.d, e.conv))
	assert.Contains(t, e.captured(t, "system.txt"), "read with the tools before you answer")
}

// TestWatchmanGoalTools_NotOnOtherServers: a terminal session's server
// (workbench mode), the main chat's server and the automation surfaces mount
// none of the goal chat's write tools (its session tools, close_session and
// its watchman_* tools), so only a goal chat's own turn hands a session
// over, stops one or writes its goal by them (moved from the console's
// WATCHMAN-04 case, #3058).
func TestWatchmanGoalTools_NotOnOtherServers(t *testing.T) {
	clearAgentMarkers(t)
	var writes []string
	all := slices.Concat(orchestrator.WriteTools(orchestrator.ToolDeps{}), orchestrator.GoalTools(orchestrator.ToolDeps{}),
		watchmangoal.ChatTools(watchmangoal.ChatDeps{}))
	for _, tool := range all {
		writes = append(writes, tool.Name)
	}
	require.Contains(t, writes, "close_session")
	check := func(t *testing.T, names map[string]bool) {
		t.Helper()
		require.NotEmpty(t, names)
		for _, name := range writes {
			assert.False(t, names[name], "%s is mounted", name)
		}
	}
	t.Run("session", func(t *testing.T) {
		resetMCPFlags(t)
		database := openMCPTestDB(t)
		folder, err := db.ResolveWorkbenchFolder(t.TempDir(), nil)
		require.NoError(t, err)
		mcpFlagWorkbench, err = database.CreateWorkbench("acme-web", folder)
		require.NoError(t, err)
		opts, err := mcpModeOptions(&config.Config{ActiveWorkspace: "test-ws"}, database, "", nil)
		require.NoError(t, err)
		names, _ := localToolNames(t, database, opts)
		check(t, names)
	})
	t.Run("main chat", func(t *testing.T) {
		resetMCPFlags(t)
		resetMCPChatBindingFlags(t)
		database := openMCPTestDB(t)
		mcpFlagChat, mcpFlagSurface = true, "main"
		opts, err := mcpModeOptions(&config.Config{ActiveWorkspace: "test-ws"}, database, "t1", nil)
		require.NoError(t, err)
		names, _ := localToolNames(t, database, opts)
		check(t, names)
	})
	t.Run("automations", func(t *testing.T) {
		database := openMCPTestDB(t)
		reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, database)
		for _, surface := range []string{tools.AutomationSurface, "automation_editor"} {
			check(t, surfaceToolNames(reg, surface))
		}
	})
}
