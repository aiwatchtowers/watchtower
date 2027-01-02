package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/agentlog"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionfeed"
)

type sessionFeedFx struct {
	database *db.DB
	wb       int64
	session  int64
	dir      string // the transcripts directory of the workbench folder
}

func jsonRec(v map[string]any) string {
	b, _ := json.Marshal(v)
	return string(b) + "\n"
}

func feedUser(uuid, text string) string {
	return jsonRec(map[string]any{"type": "user", "uuid": uuid, "timestamp": "2026-10-01T10:00:00Z",
		"message": map[string]any{"role": "user", "content": text}})
}

func feedAgent(uuid, msg, text string) string {
	return jsonRec(map[string]any{"type": "assistant", "uuid": uuid, "timestamp": "2026-10-01T10:00:05Z",
		"message": map[string]any{"id": msg, "role": "assistant", "content": []map[string]any{{"type": "text", "text": text}}}})
}

func newSessionFeedFx(t *testing.T, convs ...string) sessionFeedFx {
	t.Helper()
	var fx sessionFeedFx
	fx.database = writeActionsConfig(t)
	folder, _ := filepath.EvalSymlinks(t.TempDir())
	var err error
	fx.wb, err = fx.database.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	claude := t.TempDir()
	prev := agentsClaudeDir
	agentsClaudeDir = func() string { return claude }
	t.Cleanup(func() { agentsClaudeDir = prev })
	fx.dir = filepath.Join(claude, "projects", agentlog.Slug(folder))
	require.NoError(t, os.MkdirAll(fx.dir, 0o755))
	res, err := fx.database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
		VALUES (?, 'claude', 'T', ?, ?)`, fx.wb, folder, convs[0])
	require.NoError(t, err)
	fx.session, err = res.LastInsertId()
	require.NoError(t, err)
	for _, c := range convs[1:] {
		_, err := fx.database.SwitchTerminalAgentSessionID(fx.session, fx.wb, c)
		require.NoError(t, err)
	}
	return fx
}

func (fx sessionFeedFx) transcript(t *testing.T, conv string, lines ...string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(fx.dir, conv+".jsonl"), []byte(strings.Join(lines, "")), 0o600))
}

func (fx sessionFeedFx) run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	full := append([]string{"session-feed", "--session", strconv.FormatInt(fx.session, 10)}, args...)
	out, _, err := runWorkbench(t, full...)
	return out, err
}

func (fx sessionFeedFx) feedJSON(t *testing.T, args ...string) map[string]any {
	t.Helper()
	out, err := fx.run(t, append(args, "--json")...)
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &m), out)
	return m
}

func feedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func TestSessionFeedJSON_PinnedKeys(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	fx.transcript(t, "conv-1",
		feedUser("u1", "hello"),
		feedAgent("a1", "m1", "hi there"),
		jsonRec(map[string]any{"type": "assistant", "uuid": "a2", "timestamp": "2026-10-01T10:00:06Z",
			"message": map[string]any{"id": "m2", "role": "assistant", "content": []map[string]any{{
				"type": "tool_use", "id": "toolu_1", "name": "Agent",
				"input": map[string]any{"subagent_type": "Explore", "description": "look around"}}}}}),
		jsonRec(map[string]any{"type": "user", "uuid": "r1", "timestamp": "2026-10-01T10:00:07Z",
			"message": map[string]any{"role": "user", "content": []map[string]any{{
				"type": "tool_result", "tool_use_id": "toolu_1", "content": "done"}}}}),
		feedUser("u2", "Ask #9 answered (Q: A) — read it with get_ask 9 using the skill."),
		feedUser("u3", "<task-notification>\n<task-id>t1</task-id>\n<tool-use-id>toolu_9</tool-use-id>\n<status>completed</status>\n<summary>Background command \"CI\" completed (exit code 2)</summary>\n</task-notification>"),
		feedUser("u4", "[Message from #7 “API work” · acme-api — another agent of this workbench, not the owner]\nplease run the tests"),
	)
	got := fx.feedJSON(t)
	assert.Equal(t, []string{"activity", "cursor", "entries", "live", "live_ok", "session_id", "skipped", "subagents", "transcript_dirs", "unknown_records"}, feedKeys(got))
	assert.Equal(t, map[string]any{"conv-1": fx.dir}, got["transcript_dirs"])
	entries := got["entries"].([]any)
	require.Len(t, entries, 6)
	assert.Equal(t, []string{"at", "conversation", "id", "kind", "text"}, feedKeys(entries[0].(map[string]any)))
	ask := entries[3].(map[string]any)
	assert.Equal(t, []string{"ask_id", "at", "conversation", "id", "kind", "text"}, feedKeys(ask))
	ev := entries[4].(map[string]any)
	assert.Equal(t, []string{"at", "conversation", "event_type", "id", "kind", "task", "text", "title"}, feedKeys(ev))
	assert.Equal(t, "event", ev["kind"])
	assert.Equal(t, "task", ev["event_type"])
	assert.Equal(t, `Background command "CI" completed (exit code 2)`, ev["title"])
	task := ev["task"].(map[string]any)
	assert.Equal(t, []string{"duration_ms", "exit_code", "kind", "output_file", "result", "status", "summary", "task_id", "tokens", "tool_use_id", "tool_uses"}, feedKeys(task))
	assert.Equal(t, "command", task["kind"])
	assert.EqualValues(t, 2, task["exit_code"])
	for i, e := range entries[:4] {
		assert.NotContains(t, e.(map[string]any), "task", "entry %d is not a task notification", i)
	}
	msg := entries[5].(map[string]any)
	assert.Equal(t, []string{"at", "conversation", "id", "kind", "peer", "text"}, feedKeys(msg))
	assert.Equal(t, "peer", msg["kind"])
	assert.Equal(t, map[string]any{"direction": "in", "kind": "message", "session_id": float64(7), "title": "API work",
		"folder": "acme-api", "worktree": "", "error": ""}, msg["peer"])
	for i, e := range entries[:5] {
		assert.NotContains(t, e.(map[string]any), "peer", "entry %d is not another session's message", i)
	}
	sub := entries[2].(map[string]any)
	assert.Equal(t, []string{"agent_id", "description", "status", "tool_use_id", "type"}, feedKeys(sub["subagent"].(map[string]any)))
	assert.Len(t, got["subagents"], 1)
	assert.Nil(t, got["activity"], "every call in this transcript is closed")
	assert.NotEmpty(t, got["cursor"])
	assert.Equal(t, map[string]any{}, got["unknown_records"])
}

func TestSessionFeed_TabAcrossClear(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1", "conv-2")
	fx.transcript(t, "conv-1", feedUser("u1", "first"))
	fx.transcript(t, "conv-2", feedUser("u2", "second"))
	got := fx.feedJSON(t)
	var kinds []string
	for _, e := range got["entries"].([]any) {
		kinds = append(kinds, e.(map[string]any)["kind"].(string))
	}
	assert.Equal(t, []string{"owner", "separator", "owner"}, kinds)
	assert.Equal(t, map[string]any{"conv-1": fx.dir, "conv-2": fx.dir}, got["transcript_dirs"])
	cur := got["cursor"].(string)
	assert.True(t, strings.HasPrefix(cur, "conv-2:"), cur)

	again := fx.feedJSON(t, "--after", cur)
	assert.Empty(t, again["entries"])
	assert.Equal(t, cur, again["cursor"])
}

// Each conversation maps to the project its transcript was read from (the
// folder's or a worktree's), Codex rollouts to none.
func TestSessionFeed_TranscriptDirsPerConversation(t *testing.T) {
	got := transcriptDirs([]sessionfeed.Conversation{
		{AgentSessionID: "c1", Path: "/p/-repo/c1.jsonl"},
		{AgentSessionID: "c2", Path: "/p/-repo-wt/c2.jsonl"},
		{AgentSessionID: "x1", Path: "/codex/rollout-x1.jsonl", Harness: harness.ID(agentkind.Codex)},
	})
	assert.Equal(t, map[string]string{"c1": "/p/-repo", "c2": "/p/-repo-wt"}, got)
	assert.Nil(t, transcriptDirs(nil))
}

func TestSessionFeed_AskFromOwnWorkbenchOnly(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	insert := func(wb int64, title string) int64 {
		res, err := fx.database.Exec(`INSERT INTO owner_asks (project_id, kind, title, summary, payload, status, answer, level, origin, created_at)
			VALUES (?, 'question', ?, 's', ?, 'answered', ?, 'quick', 'agent', '2026-10-10T09:00:00Z')`, wb, title,
			`{"focus":[],"questions":[{"id":"q1","question":"Style?","options":[{"label":"snake"},{"label":"camel"}]}],"checklist":[]}`,
			`{"answers":[{"id":"q1","labels":["snake"],"other":""}],"checklist":[],"comments":[],"note":"","verdict":""}`)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	other, err := fx.database.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	mine, foreign := insert(fx.wb, "Key style?"), insert(other, "Foreign secret")
	fx.transcript(t, "conv-1",
		feedUser("u1", fmt.Sprintf("Ask #%d answered (Q: A) — read it with get_ask %d using the skill.", mine, mine)),
		feedUser("u2", fmt.Sprintf("Ask #%d answered (Q: A) — read it with get_ask %d using the skill.", foreign, foreign)),
	)
	entries := fx.feedJSON(t)["entries"].([]any)
	require.Len(t, entries, 2)
	own := entries[0].(map[string]any)
	assert.Equal(t, "Key style?", own["title"])
	assert.Contains(t, own["text"], "snake")
	alien := entries[1].(map[string]any)
	assert.NotContains(t, alien, "title")
	assert.NotContains(t, alien["text"], "Foreign")
	assert.NotContains(t, alien["text"], "snake")
}

func TestSessionFeed_Errors(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	_, _, err := runWorkbench(t, "session-feed", "--session", "9999")
	assert.EqualError(t, err, "session 9999 not found")

	res, err := fx.database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path) VALUES (?, 'shell', 'sh', '/tmp/acme')`, fx.wb)
	require.NoError(t, err)
	shell, _ := res.LastInsertId()
	_, _, err = runWorkbench(t, "session-feed", "--session", strconv.FormatInt(shell, 10))
	assert.EqualError(t, err, fmt.Sprintf("session %d is not an agent session", shell))

	_, err = fx.run(t, "--subagent", "toolu_nope")
	assert.EqualError(t, err, "subagent toolu_nope not found")
}

func TestSessionFeed_SubagentDrillIn(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	call := func(id string) string {
		return jsonRec(map[string]any{"type": "assistant", "uuid": "a-" + id, "timestamp": "2026-10-01T10:00:06Z",
			"message": map[string]any{"id": "m-" + id, "role": "assistant", "content": []map[string]any{{
				"type": "tool_use", "id": id, "name": "Agent",
				"input": map[string]any{"subagent_type": "Explore", "description": "look " + id}}}}})
	}
	fx.transcript(t, "conv-1", feedUser("u1", "go"), call("toolu_1"))
	subDir := filepath.Join(fx.dir, "conv-1", "subagents")
	require.NoError(t, os.MkdirAll(subDir, 0o755))
	side := func(line string) string {
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &m))
		m["isSidechain"] = true
		return jsonRec(m)
	}
	meta := func(id, tool string) {
		require.NoError(t, os.WriteFile(filepath.Join(subDir, "agent-"+id+".meta.json"),
			[]byte(`{"toolUseId":"`+tool+`","finished":true,"agentType":"Explore"}`), 0o600))
	}
	meta("aa", "toolu_1")
	meta("bb", "toolu_2")
	require.NoError(t, os.WriteFile(filepath.Join(subDir, "agent-aa.jsonl"),
		[]byte(side(feedUser("s1", "task one"))+side(call("toolu_2"))), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(subDir, "agent-bb.jsonl"),
		[]byte(side(feedUser("s2", "nested task"))+side(feedAgent("s3", "sm", "nested done"))), 0o600))

	top := fx.feedJSON(t, "--subagent", "toolu_1")
	assert.Equal(t, "", top["cursor"])
	assert.Equal(t, []string{"activity", "cursor", "entries", "live", "live_ok", "session_id", "skipped", "subagents", "unknown_records"}, feedKeys(top))
	assert.Len(t, top["subagents"], 1)
	assert.Equal(t, "toolu_2", top["subagents"].([]any)[0].(map[string]any)["id"])

	nested := fx.feedJSON(t, "--subagent", "toolu_2")
	entries := nested["entries"].([]any)
	require.NotEmpty(t, entries)
	assert.Equal(t, "nested task", entries[0].(map[string]any)["text"])
	assert.Empty(t, nested["subagents"])
}

func TestSessionFeed_PlainOutput(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1", "conv-2")
	fx.transcript(t, "conv-1", feedUser("u1", "hello\nsecond line"), feedAgent("a1", "m1", "hi there"))
	fx.transcript(t, "conv-2", feedUser("u2", "again"))
	out, err := fx.run(t)
	require.NoError(t, err)
	assert.Regexp(t, `(?m)^\d\d:\d\d  You:\n    hello\n    second line\n\d\d:\d\d  Agent:\n    hi there\n── new conversation ──\n\d\d:\d\d  You:\n    again\n$`, out)
	t.Log("\n" + out)
}

func TestSessionFeed_AfterAndSubagentExclusive(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	_, err := fx.run(t, "--after", "conv-1:0", "--subagent", "toolu_x")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "none of the others can be")
}

func TestSessionFeed_CodexSessionReturnsEntries(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	home := t.TempDir()
	prev := terminalCodexHome
	terminalCodexHome = func() string { return home }
	t.Cleanup(func() { terminalCodexHome = prev })

	id := "01a10000-0000-7000-8000-000000000101"
	day := filepath.Join(home, "sessions", "2026", "10", "12")
	require.NoError(t, os.MkdirAll(day, 0o755))
	line := func(typ, id, text string) string {
		return jsonRec(map[string]any{"timestamp": "2026-10-12T12:00:00Z", "type": "event_msg", "payload": map[string]any{
			"type": "item_completed", "item": map[string]any{"type": typ, "id": id, "content": []map[string]any{{"type": "text", "text": text}}}}})
	}
	require.NoError(t, os.WriteFile(filepath.Join(day, "rollout-2026-10-12T12-00-00-"+id+".jsonl"),
		[]byte(line("UserMessage", "u1", "hello codex")+line("AgentMessage", "m1", "hi owner")), 0o600))
	res, err := fx.database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
		VALUES (?, 'codex', 'cx', '/tmp/acme', ?)`, fx.wb, id)
	require.NoError(t, err)
	codex, _ := res.LastInsertId()

	out, _, err := runWorkbench(t, "session-feed", "--session", strconv.FormatInt(codex, 10), "--json")
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	entries := got["entries"].([]any)
	require.Len(t, entries, 2)
	assert.Equal(t, "hello codex", entries[0].(map[string]any)["text"])
	assert.Equal(t, "agent", entries[1].(map[string]any)["kind"])
	assert.NotEmpty(t, got["cursor"])
	assert.NotContains(t, got, "transcript_dirs", "a Codex rollout has no Claude Code project")
}

func TestSessionFeed_AgySessionReturnsEntries(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	home := os.Getenv("HOME") // writeActionsConfig's temporary one
	id := "00000000-0000-0000-0000-000000000001"
	res, err := fx.database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
		VALUES (?, 'agy', 'ag', '/tmp/acme', ?)`, fx.wb, id)
	require.NoError(t, err)
	row, _ := res.LastInsertId()
	feed := func(more ...string) map[string]any {
		t.Helper()
		out, _, err := runWorkbench(t, append([]string{"session-feed", "--session", strconv.FormatInt(row, 10), "--json"}, more...)...)
		require.NoError(t, err)
		var got map[string]any
		require.NoError(t, json.Unmarshal([]byte(out), &got))
		return got
	}
	assert.Empty(t, feed()["entries"], "agy has written nothing yet")

	logs := filepath.Join(home, ".gemini", "antigravity-cli", "brain", id, ".system_generated", "logs")
	require.NoError(t, os.MkdirAll(logs, 0o755))
	path := filepath.Join(logs, "transcript_full.jsonl")
	step := func(n int, typ, text string) string {
		return jsonRec(map[string]any{"step_index": n, "type": typ, "status": "DONE", "created_at": "2026-12-27T10:00:00Z", "content": text})
	}
	body := step(0, "USER_INPUT", "<USER_REQUEST>\nhello agy\n</USER_REQUEST>") + step(1, "PLANNER_RESPONSE", "hi owner")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	got := feed()
	entries := got["entries"].([]any)
	require.Len(t, entries, 2)
	assert.Equal(t, "hello agy", entries[0].(map[string]any)["text"])
	assert.Equal(t, "agent", entries[1].(map[string]any)["kind"])
	assert.NotContains(t, got, "transcript_dirs", "agy's chats are in no Claude Code project")

	// A new process goes on from the printed cursor.
	require.NoError(t, os.WriteFile(path, []byte(body+step(2, "USER_INPUT", "<USER_REQUEST>\nmore\n</USER_REQUEST>")), 0o600))
	next := feed("--after", got["cursor"].(string))
	require.Len(t, next["entries"], 1)
	assert.Equal(t, "more", next["entries"].([]any)[0].(map[string]any)["text"])
	assert.NotContains(t, next, "replaced")
}

func feedToolUse(uuid, id, name string, input map[string]any) string {
	return jsonRec(map[string]any{"type": "assistant", "uuid": uuid, "timestamp": "2026-10-01T10:00:09Z",
		"message": map[string]any{"id": "m-" + uuid, "role": "assistant", "content": []map[string]any{{
			"type": "tool_use", "id": id, "name": name, "input": input}}}})
}

func TestSessionFeed_ActivityOpenTool(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	fx.transcript(t, "conv-1", feedUser("u1", "go"),
		feedToolUse("a2", "toolu_b", "Bash", map[string]any{"command": "make test"}))
	got := fx.feedJSON(t)
	act, ok := got["activity"].(map[string]any)
	require.True(t, ok, "%v", got["activity"])
	assert.Equal(t, []string{"more", "started_at", "summary", "tool"}, feedKeys(act))
	assert.Equal(t, "Bash", act["tool"])
	assert.Equal(t, "make test", act["summary"])
	assert.Equal(t, "2026-10-01T10:00:09Z", act["started_at"])
}

func TestActivity_EmptyTailKeepsOpenTool(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	fx.transcript(t, "conv-1", feedUser("u1", "go"),
		feedToolUse("a2", "toolu_b", "Bash", map[string]any{"command": "make test"}))
	first := fx.feedJSON(t)
	again := fx.feedJSON(t, "--after", first["cursor"].(string))
	assert.Empty(t, again["entries"])
	act, ok := again["activity"].(map[string]any)
	require.True(t, ok, "%v", again["activity"])
	assert.Equal(t, "Bash", act["tool"])
}

func TestSessionFeed_SubagentActivity(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	fx.transcript(t, "conv-1", feedUser("u1", "go"),
		feedToolUse("a1", "toolu_1", "Agent", map[string]any{"subagent_type": "Explore", "description": "look"}))
	subDir := filepath.Join(fx.dir, "conv-1", "subagents")
	require.NoError(t, os.MkdirAll(subDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(subDir, "agent-aa.meta.json"),
		[]byte(`{"toolUseId":"toolu_1","finished":false,"agentType":"Explore"}`), 0o600))
	side := func(line string) string {
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &m))
		m["isSidechain"] = true
		return jsonRec(m)
	}
	require.NoError(t, os.WriteFile(filepath.Join(subDir, "agent-aa.jsonl"),
		[]byte(side(feedUser("s1", "task"))+side(feedToolUse("s2", "toolu_r", "Read", map[string]any{"file_path": "/x/y.go"}))), 0o600))
	got := fx.feedJSON(t, "--subagent", "toolu_1")
	act, ok := got["activity"].(map[string]any)
	require.True(t, ok, "%v", got["activity"])
	assert.Equal(t, "Read", act["tool"])
	assert.Equal(t, "y.go", act["summary"])
}

func tailFixture(t *testing.T, n int) sessionFeedFx {
	t.Helper()
	fx := newSessionFeedFx(t, "conv-1")
	var lines []string
	for i := range n {
		lines = append(lines, feedUser(fmt.Sprintf("u%d", i), "msg"))
	}
	fx.transcript(t, "conv-1", lines...)
	return fx
}

func TestSessionFeed_TailPagesWithBeforeAndKeepsCursor(t *testing.T) {
	fx := tailFixture(t, 70)
	full := fx.feedJSON(t)
	page := fx.feedJSON(t, "--tail", "60")
	entries := page["entries"].([]any)
	require.Len(t, entries, 60)
	first := entries[0].(map[string]any)["id"]
	assert.Equal(t, first, page["before"])
	assert.Equal(t, full["cursor"], page["cursor"])
	older := fx.feedJSON(t, "--tail", "60", "--before", first.(string))
	assert.Len(t, older["entries"], 10)
	assert.NotContains(t, older, "before")
	assert.NotContains(t, full, "before")
}

func TestSessionFeed_TailSubagentsMatchFullRead(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	lines := []string{jsonRec(map[string]any{"type": "assistant", "uuid": "a2", "timestamp": "2026-10-01T10:00:06Z",
		"message": map[string]any{"id": "m2", "role": "assistant", "content": []map[string]any{{
			"type": "tool_use", "id": "toolu_1", "name": "Agent",
			"input": map[string]any{"subagent_type": "Explore", "description": "look around"}}}}})}
	for i := range 70 {
		lines = append(lines, feedUser(fmt.Sprintf("u%d", i), "msg"))
	}
	fx.transcript(t, "conv-1", lines...)
	full := fx.feedJSON(t)
	tail := fx.feedJSON(t, "--tail", "5")
	assert.Len(t, tail["entries"], 5)
	require.Len(t, full["subagents"], 1)
	assert.Equal(t, full["subagents"], tail["subagents"])
}

func TestSessionFeed_SubagentsItemsCarryStartedAt(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	fx.transcript(t, "conv-1",
		feedUser("u1", "hello"),
		feedAgent("a1", "m1", "hi there"),
		jsonRec(map[string]any{"type": "assistant", "uuid": "a2", "timestamp": "2026-10-01T10:00:06Z",
			"message": map[string]any{"id": "m2", "role": "assistant", "content": []map[string]any{{
				"type": "tool_use", "id": "toolu_1", "name": "Agent",
				"input": map[string]any{"subagent_type": "Explore", "description": "look around"}}}}}))
	got := fx.feedJSON(t)
	sub := got["subagents"].([]any)[0].(map[string]any)["subagent"].(map[string]any)
	assert.Equal(t, "2026-10-01T10:00:06Z", sub["started_at"])
	entry := got["entries"].([]any)[2].(map[string]any)["subagent"].(map[string]any)
	assert.NotContains(t, entry, "started_at", "entries keep the five pinned keys")
}

func TestSessionFeed_TailFlagRules(t *testing.T) {
	fx := tailFixture(t, 3)
	_, err := fx.run(t, "--tail", "0")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--tail")
	_, err = fx.run(t, "--before", "u1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--before needs --tail")
	_, err = fx.run(t, "--tail", "2", "--after", "conv-1:0")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "none of the others can be")
	_, err = fx.run(t, "--tail", "2", "--subagent", "toolu_x")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "none of the others can be")
}

// A stall restart's brief carries the last dialogue lines: the tail is taken
// after the non-dialogue entries (events, markers) are dropped, so a run of
// notifications at the end does not push the dialogue out.
func TestWatchmanSessionFeed_LastDialogueLines(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	lines := []string{feedUser("u1", "first line\nsecond line"), feedAgent("a1", "m1", "on it")}
	for i := 0; i < 5; i++ {
		lines = append(lines, feedUser("n"+strconv.Itoa(i), "<task-notification>\n<task-id>t</task-id>\n<status>completed</status>\n<summary>job</summary>\n</task-notification>"))
	}
	fx.transcript(t, "conv-1", lines...)
	got, err := watchmanSessionFeed(fx.database)(context.Background(), fx.session, 2)
	require.NoError(t, err)
	assert.Equal(t, []string{"owner: first line", "agent: on it"}, got)
	got, err = watchmanSessionFeed(fx.database)(context.Background(), fx.session, 1)
	require.NoError(t, err)
	assert.Equal(t, []string{"agent: on it"}, got)
	_, err = watchmanSessionFeed(fx.database)(context.Background(), fx.session+99, 2)
	require.Error(t, err)
}

// The judge's test evidence comes from the sessions' transcripts; a session
// that is gone is left out and costs the others nothing.
func TestWatchmanTestOutput_FromTranscripts(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	fx.transcript(t, "conv-1", feedUser("u1", "go"),
		jsonRec(map[string]any{"type": "assistant", "uuid": "a2", "cwd": "/w", "timestamp": "2026-10-01T10:00:06Z",
			"message": map[string]any{"id": "m2", "role": "assistant", "content": []map[string]any{{
				"type": "tool_use", "id": "toolu_1", "name": "Bash", "input": map[string]any{"command": "go test -v ."}}}}}),
		jsonRec(map[string]any{"type": "user", "uuid": "u2", "timestamp": "2026-10-01T10:00:09Z",
			"message": map[string]any{"role": "user", "content": []map[string]any{{
				"type": "tool_result", "tool_use_id": "toolu_1", "content": "--- PASS: TestExport (0.00s)"}}}}))
	read := watchmanTestOutput(fx.database)
	got, err := read(context.Background(), []int64{fx.session + 99, fx.session})
	require.NoError(t, err)
	require.Len(t, got.Runs, 1)
	assert.Equal(t, "--- PASS: TestExport (0.00s)", got.Runs[0].Output)
	assert.Equal(t, "/w", got.Runs[0].Dir)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = read(ctx, []int64{fx.session + 99})
	require.ErrorIs(t, err, context.Canceled)
	// A session that cannot be read may have edited the code since.
	require.NoError(t, fx.database.Close())
	_, err = read(context.Background(), []int64{fx.session})
	require.Error(t, err)
}

func TestWatchmanJudgeDeps_Wired(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	cfg := &config.Config{ActiveWorkspace: "acme"}
	d := watchmanJudgeDeps(cfg, fx.database)
	assert.Equal(t, filepath.Join(cfg.WorkspaceDir(), "watchman-judge.lock"), d.LockPath)
	assert.True(t, d.Fetch != nil && d.TestOutput != nil && d.Feed != nil && d.ArmedRoots != nil && d.Sync != nil)
}
