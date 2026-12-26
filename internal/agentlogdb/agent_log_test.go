package agentlogdb

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/pricing"
)

// testWorkbenchID stands for a workbench id; agentlog.db has no projects table.
const testWorkbenchID int64 = 1

func openTestDB(t *testing.T) *DB {
	t.Helper()
	d, err := Open(filepath.Join(t.TempDir(), "agentlog.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func explainDetails(t *testing.T, d querier, query string, args ...any) string {
	t.Helper()
	rows, err := d.Query("EXPLAIN QUERY PLAN "+query, args...)
	require.NoError(t, err)
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		require.NoError(t, rows.Scan(&id, &parent, &notused, &detail))
		lines = append(lines, detail)
	}
	require.NoError(t, rows.Err())
	return strings.Join(lines, "\n")
}

func agentSession(uuid, started string, pid int64) AgentLogSession {
	return AgentLogSession{SessionUUID: uuid, Agent: "claude", ProjectID: &pid, FolderPath: "/w",
		HomeCWD: "/w", SourcePath: "/x/" + uuid + ".jsonl", StartedAt: started, EndedAt: started}
}

func apiCall(session, key string, out int64) AgentLogEvent {
	return AgentLogEvent{SessionUUID: session, Key: key, Kind: "api_call", TS: "2026-10-01T10:00:00Z",
		Name: "claude-opus-5-5", InputTokens: 10, OutputTokens: out, SrcPath: "/x/a.jsonl"}
}

func TestApplyAgentLogBatch_APICallCountsOnceLaterWins(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	b := AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 100}, ExpectOffset: -1,
		Sessions: []AgentLogSession{agentSession("s1", "2026-10-01T10:00:00Z", pid)},
		Events:   []AgentLogEvent{apiCall("s1", "m1:r1", 5), apiCall("s1", "m1:r1", 40)}}
	ok, err := d.ApplyAgentLogBatch(b)
	require.NoError(t, err)
	require.True(t, ok)
	var n, out int64
	require.NoError(t, d.QueryRow(`SELECT COUNT(*), SUM(output_tokens) FROM agent_log_events`).Scan(&n, &out))
	assert.Equal(t, int64(1), n)
	assert.Equal(t, int64(40), out)
}

func TestApplyAgentLogBatch_CompareAndSetOffset(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	b := AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 100}, ExpectOffset: -1,
		Sessions: []AgentLogSession{agentSession("s1", "2026-10-01T10:00:00Z", pid)}}
	ok, err := d.ApplyAgentLogBatch(b)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = d.ApplyAgentLogBatch(b) // stale: the row now exists at 100
	require.NoError(t, err)
	assert.False(t, ok)
	b.ExpectOffset, b.File.ReadOffset = 100, 250
	ok, err = d.ApplyAgentLogBatch(b)
	require.NoError(t, err)
	assert.True(t, ok)
	f, err := d.GetAgentLogFile("/x/a.jsonl")
	require.NoError(t, err)
	assert.Equal(t, int64(250), f.ReadOffset)
}

func TestApplyAgentLogBatch_ReplayOwnedByEarliestSession(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	// The fork (later session) is scanned first, then the original.
	_, err := d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/fork.jsonl", Agent: "claude", ReadOffset: 1}, ExpectOffset: -1,
		Sessions: []AgentLogSession{agentSession("fork", "2026-10-02T00:00:00Z", pid)},
		Events:   []AgentLogEvent{apiCall("fork", "m1:r1", 7)}})
	require.NoError(t, err)
	_, err = d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/orig.jsonl", Agent: "claude", ReadOffset: 1}, ExpectOffset: -1,
		Sessions: []AgentLogSession{agentSession("orig", "2026-10-01T00:00:00Z", pid)},
		Events:   []AgentLogEvent{apiCall("orig", "m1:r1", 7)}})
	require.NoError(t, err)
	var owner string
	require.NoError(t, d.QueryRow(`SELECT session_uuid FROM agent_log_events WHERE key='m1:r1'`).Scan(&owner))
	assert.Equal(t, "orig", owner)
}

func TestApplyAgentLogBatch_SubagentReplaySkipped(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	_, err := d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/p.jsonl", Agent: "claude", ReadOffset: 1}, ExpectOffset: -1,
		Sessions: []AgentLogSession{agentSession("p", "2026-10-01T00:00:00Z", pid)},
		Events:   []AgentLogEvent{func() AgentLogEvent { e := apiCall("p", "m1:r1", 7); e.MessageID = "m1"; return e }()}})
	require.NoError(t, err)
	replay := apiCall("p", "m1:r2", 7)
	replay.MessageID, replay.SubagentReplayCheck = "m1", true
	_, err = d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/p/subagents/agent-a.jsonl", Agent: "claude", ReadOffset: 1}, ExpectOffset: -1,
		Events: []AgentLogEvent{replay}})
	require.NoError(t, err)
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_log_events WHERE kind='api_call'`).Scan(&n))
	assert.Equal(t, 1, n)
}

// The replay check runs once per subagent api_call inside the import's write
// transaction: it must seek the unique key range, never walk every api_call
// through idx_agent_log_events_kind (that held the lock for seconds per batch).
func TestApplyAgentLogBatch_ReplayCheckSeeksKey(t *testing.T) {
	d := openTestDB(t)
	plan := explainDetails(t, d, agentLogReplayCheckQuery, "s1", "m1:", "m1:￿", "m1:r2")
	assert.Contains(t, plan, "USING INDEX sqlite_autoindex_agent_log_events_1 (key>? AND key<?)")
	assert.NotContains(t, plan, "idx_agent_log_events_kind")
	assert.NotContains(t, plan, "idx_agent_log_events_session")
}

func TestApplyAgentLogBatch_ToolResultPairsLater(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	use := AgentLogEvent{SessionUUID: "s1", Key: "tool:t1", Kind: "tool", TS: "2026-10-01T10:00:00Z", Name: "Bash", Target: "go test", Outcome: "pending", SrcPath: "/x/a.jsonl"}
	_, err := d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 10}, ExpectOffset: -1,
		Sessions: []AgentLogSession{agentSession("s1", "2026-10-01T10:00:00Z", pid)}, Events: []AgentLogEvent{use}})
	require.NoError(t, err)
	_, err = d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 20}, ExpectOffset: 10,
		ToolResults: []AgentToolResult{{ToolUseID: "t1", TS: "2026-10-01T10:00:02Z", Outcome: "error", ErrorClass: "exit_code"}}})
	require.NoError(t, err)
	var outcome, class string
	var dur int64
	require.NoError(t, d.QueryRow(`SELECT outcome, error_class, duration_ms FROM agent_log_events WHERE key='tool:t1'`).Scan(&outcome, &class, &dur))
	assert.Equal(t, "error", outcome)
	assert.Equal(t, "exit_code", class)
	assert.Equal(t, int64(2000), dur)
}

// PROJ-02 exception (spec D3): a deleted workbench's sessions keep their
// stale project_id (no foreign key reaches watchtower.db) and a workbench
// later bound to the same folder adopts them; another folder's sessions and
// a live workbench's sessions stay where they are.
func TestAgentLog_SurvivesWorkbenchDeleteAndIsAdopted(t *testing.T) {
	d := openTestDB(t)
	deleted, other, live := int64(7), int64(8), int64(10)
	otherFolder := agentSession("s2", "2026-10-01T00:00:00Z", other)
	otherFolder.FolderPath = "/elsewhere"
	_, err := d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 1}, ExpectOffset: -1,
		Sessions: []AgentLogSession{agentSession("s1", "2026-10-01T00:00:00Z", deleted), otherFolder,
			agentSession("s3", "2026-10-01T00:00:00Z", live)},
		Events: []AgentLogEvent{apiCall("s1", "m1:r1", 3)}})
	require.NoError(t, err)

	adopted, err := d.AdoptAgentLogSessions(9, "/w", []int64{8, 9, 10})
	require.NoError(t, err)
	assert.Equal(t, int64(1), adopted)
	owner := func(uuid string) int64 {
		t.Helper()
		var pid int64
		require.NoError(t, d.QueryRow(`SELECT project_id FROM agent_log_sessions WHERE session_uuid = ?`, uuid).Scan(&pid))
		return pid
	}
	assert.Equal(t, int64(9), owner("s1"), "7 is no longer live: adopted")
	assert.Equal(t, other, owner("s2"), "another folder's session stays")
	assert.Equal(t, live, owner("s3"), "a live workbench's session is not stolen")
	var events int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_log_events WHERE session_uuid = 's1'`).Scan(&events))
	assert.Equal(t, 1, events, "the events survive with their session")

	_, err = d.Exec(`UPDATE agent_log_sessions SET project_id = NULL WHERE session_uuid = 's1'`)
	require.NoError(t, err)
	adopted, err = d.AdoptAgentLogSessions(9, "/w", []int64{9, 10})
	require.NoError(t, err)
	assert.Equal(t, int64(1), adopted, "a NULL project_id is adopted too")
}

func TestAgentLogStats_OwnerTurnsSkipNotifications(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	var evs []AgentLogEvent
	for i, trig := range []string{"owner", "notification", "hook"} {
		evs = append(evs, AgentLogEvent{SessionUUID: "s1", Key: "owner_turn:" + trig, Kind: "owner_turn", Trigger: trig,
			TS: "2026-10-01T10:00:0" + string(rune('0'+i)) + "Z", SrcPath: "/x/a.jsonl"})
	}
	_, err := d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 10}, ExpectOffset: -1,
		Sessions: []AgentLogSession{agentSession("s1", "2026-10-01T10:00:00Z", pid)}, Events: evs})
	require.NoError(t, err)
	st, err := d.AgentLogStats(pid)
	require.NoError(t, err)
	assert.Equal(t, 1, st.OwnerTurns)
}

func TestApplyAgentLogBatch_ToolResultSetsSpawnedAgent(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	use := AgentLogEvent{SessionUUID: "s1", Key: "tool:t1", Kind: "tool", TS: "2026-10-01T10:00:00Z", Name: "Agent", Outcome: "pending", SrcPath: "/x/a.jsonl"}
	_, err := d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 10}, ExpectOffset: -1,
		Sessions: []AgentLogSession{agentSession("s1", "2026-10-01T10:00:00Z", pid)}, Events: []AgentLogEvent{use}})
	require.NoError(t, err)
	_, err = d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 20}, ExpectOffset: 10,
		ToolResults: []AgentToolResult{{ToolUseID: "t1", TS: "2026-10-01T10:00:02Z", Outcome: "ok", SpawnedAgentID: "a1", Background: true}}})
	require.NoError(t, err)
	var id string
	var bg bool
	require.NoError(t, d.QueryRow(`SELECT spawned_agent_id, background FROM agent_log_events WHERE key='tool:t1'`).Scan(&id, &bg))
	assert.Equal(t, "a1", id)
	assert.True(t, bg)
}

func TestApplyAgentLogBatch_AsyncResultWithoutAgentIDSetsBackground(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	use := AgentLogEvent{SessionUUID: "s1", Key: "tool:t1", Kind: "tool", TS: "2026-10-01T10:00:00Z", Name: "Agent", Outcome: "pending", SrcPath: "/x/a.jsonl"}
	_, err := d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 10}, ExpectOffset: -1,
		Sessions: []AgentLogSession{agentSession("s1", "2026-10-01T10:00:00Z", pid)}, Events: []AgentLogEvent{use}})
	require.NoError(t, err)
	_, err = d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 20}, ExpectOffset: 10,
		ToolResults: []AgentToolResult{{ToolUseID: "t1", TS: "2026-10-01T10:00:02Z", Outcome: "ok", Background: true}}})
	require.NoError(t, err)
	var id string
	var bg bool
	require.NoError(t, d.QueryRow(`SELECT spawned_agent_id, background FROM agent_log_events WHERE key='tool:t1'`).Scan(&id, &bg))
	assert.Equal(t, "", id)
	assert.True(t, bg)
}

// #571 review: a slice whose records carry no timestamp never blanks a
// session's stored start, and a blank start is filled by a later slice.
func TestApplyAgentLogBatch_EmptyStartNeverOverwritesSessionStart(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	apply := func(off, expect int64, s AgentLogSession) {
		t.Helper()
		ok, err := d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: off},
			ExpectOffset: expect, Sessions: []AgentLogSession{s}})
		require.NoError(t, err)
		require.True(t, ok)
	}
	read := func(uuid string) (started, ended string) {
		t.Helper()
		require.NoError(t, d.QueryRow(`SELECT started_at, ended_at FROM agent_log_sessions WHERE session_uuid = ?`, uuid).Scan(&started, &ended))
		return
	}
	apply(1, -1, agentSession("s1", "2026-10-01T10:00:00Z", pid))
	apply(2, 1, agentSession("s1", "", pid))
	started, ended := read("s1")
	assert.Equal(t, "2026-10-01T10:00:00Z", started)
	assert.Equal(t, "2026-10-01T10:00:00Z", ended)

	apply(3, 2, agentSession("s2", "", pid))
	apply(4, 3, agentSession("s2", "2026-10-01T11:00:00Z", pid))
	started, ended = read("s2")
	assert.Equal(t, "2026-10-01T11:00:00Z", started)
	assert.Equal(t, "2026-10-01T11:00:00Z", ended)
}

// #571: reprice commits slice by slice; a failed slice leaves its rows (and
// the rest) at the old version for the next scan, earlier slices stay done.
func TestRepriceAgentLogEvents_SlicesAndPartialFailure(t *testing.T) {
	old := agentLogRepriceSlice
	agentLogRepriceSlice = 2
	t.Cleanup(func() { agentLogRepriceSlice = old })
	d := openTestDB(t)
	pid := testWorkbenchID
	var evs []AgentLogEvent
	for i := range 5 {
		evs = append(evs, apiCall("s1", "m"+string(rune('a'+i))+":r", 3))
	}
	_, err := d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 1}, ExpectOffset: -1,
		Sessions: []AgentLogSession{agentSession("s1", "2026-10-01T10:00:00Z", pid)}, Events: evs})
	require.NoError(t, err)
	price := func(string, string, string, int64, int64, int64, int64, int64) (float64, bool) { return 1, true }
	_, err = d.Exec(`CREATE TRIGGER test_fail_reprice BEFORE UPDATE OF price_version ON agent_log_events
		WHEN NEW.key = 'md:r' BEGIN SELECT RAISE(ABORT, 'synthetic failure'); END`)
	require.NoError(t, err)
	n, err := d.RepriceAgentLogEvents(9, price)
	require.Error(t, err)
	assert.Equal(t, 2, n)
	var done int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_log_events WHERE price_version = 9`).Scan(&done))
	assert.Equal(t, 2, done, "the first slice is committed, the failing one rolled back")

	_, err = d.Exec(`DROP TRIGGER test_fail_reprice`)
	require.NoError(t, err)
	n, err = d.RepriceAgentLogEvents(9, price)
	require.NoError(t, err)
	assert.Equal(t, 3, n)
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_log_events WHERE price_version = 9`).Scan(&done))
	assert.Equal(t, 5, done)
}

func TestWriteBatch_StoresV2Facts(t *testing.T) {
	d := openTestDB(t)
	size, pre, post := int64(1234), int64(90000), int64(8000)
	finished := true
	call := apiCall("s1", "m1:r1", 50)
	call.ThinkingTokens = 20
	comp := AgentLogEvent{SessionUUID: "s1", Key: "compaction:1", Kind: "compaction", TS: "2026-10-01T10:00:01Z",
		SrcPath: "/x/a.jsonl", PreTokens: &pre, PostTokens: &post}
	tool := AgentLogEvent{SessionUUID: "s1", Key: "tool:t1", Kind: "tool", Name: "Read", TS: "2026-10-01T10:00:02Z", SrcPath: "/x/a.jsonl"}
	b := AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 10}, ExpectOffset: -1,
		Sessions:     []AgentLogSession{agentSession("s1", "2026-10-01T10:00:00Z", testWorkbenchID)},
		Events:       []AgentLogEvent{call, comp, tool},
		ToolResults:  []AgentToolResult{{ToolUseID: "t1", TS: "2026-10-01T10:00:03Z", Outcome: "error", ErrorClass: "not_found", ResultBytes: &size}},
		ContextParts: []AgentContextPart{{SessionUUID: "s1", AgentID: "", Part: "claude_md", Bytes: 500}},
		SkillListing: []AgentSkillListed{{SessionUUID: "s1", Skill: "review", Bytes: 300}},
		Subagents:    []AgentSubagent{{SessionUUID: "s1", AgentID: "a1", AgentType: "Explore", Depth: 1, Finished: &finished}}}
	ok, err := d.ApplyAgentLogBatch(b)
	require.NoError(t, err)
	require.True(t, ok)

	var rb, pr, po sql.NullInt64
	var think int64
	var errClass string
	require.NoError(t, d.QueryRow(`SELECT thinking_tokens FROM agent_log_events WHERE key = 'm1:r1'`).Scan(&think))
	assert.Equal(t, int64(20), think)
	require.NoError(t, d.QueryRow(`SELECT pre_tokens, post_tokens FROM agent_log_events WHERE key = 'compaction:1'`).Scan(&pr, &po))
	assert.Equal(t, pre, pr.Int64)
	assert.Equal(t, post, po.Int64)
	require.NoError(t, d.QueryRow(`SELECT result_bytes, error_class FROM agent_log_events WHERE key = 'tool:t1'`).Scan(&rb, &errClass))
	assert.Equal(t, size, rb.Int64)
	assert.Equal(t, "not_found", errClass)
	var nullRB sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT result_bytes FROM agent_log_events WHERE key = 'm1:r1'`).Scan(&nullRB))
	assert.False(t, nullRB.Valid, "unmeasured stays NULL")

	// A second batch: smaller sizes keep the larger; the subagent row is replaced.
	later := false
	call2 := apiCall("s1", "m1:r1", 60)
	call2.ThinkingTokens = 30
	b2 := AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 20}, ExpectOffset: 10,
		Sessions:     []AgentLogSession{agentSession("s1", "2026-10-01T10:00:00Z", testWorkbenchID)},
		Events:       []AgentLogEvent{call2},
		ContextParts: []AgentContextPart{{SessionUUID: "s1", AgentID: "", Part: "claude_md", Bytes: 100}},
		SkillListing: []AgentSkillListed{{SessionUUID: "s1", Skill: "review", Bytes: 10}},
		Subagents:    []AgentSubagent{{SessionUUID: "s1", AgentID: "a1", AgentType: "Plan", Depth: 2, Finished: &later}}}
	ok, err = d.ApplyAgentLogBatch(b2)
	require.NoError(t, err)
	require.True(t, ok)
	var bytes int64
	require.NoError(t, d.QueryRow(`SELECT bytes FROM agent_log_context_parts WHERE session_uuid = 's1' AND part = 'claude_md'`).Scan(&bytes))
	assert.Equal(t, int64(500), bytes)
	require.NoError(t, d.QueryRow(`SELECT bytes FROM agent_log_skill_listing WHERE skill = 'review'`).Scan(&bytes))
	assert.Equal(t, int64(300), bytes)
	require.NoError(t, d.QueryRow(`SELECT thinking_tokens FROM agent_log_events WHERE key = 'm1:r1'`).Scan(&think))
	assert.Equal(t, int64(30), think, "the later, longer message wins")
	var typ string
	var depth int
	var fin sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT agent_type, depth, finished FROM agent_log_subagents WHERE agent_id = 'a1'`).Scan(&typ, &depth, &fin))
	assert.Equal(t, "Plan", typ)
	assert.Equal(t, 2, depth)
	assert.True(t, fin.Valid)
	assert.Zero(t, fin.Int64)
}

func TestSessionTotals_InterruptNotAnOwnerTurn(t *testing.T) {
	d := openTestDB(t)
	var evs []AgentLogEvent
	for i, trig := range []string{"owner", "interrupt"} {
		evs = append(evs, AgentLogEvent{SessionUUID: "s1", Key: "owner_turn:" + trig, Kind: "owner_turn", Trigger: trig,
			TS: "2026-10-01T10:00:0" + string(rune('0'+i)) + "Z", SrcPath: "/x/a.jsonl"})
	}
	_, err := d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 10}, ExpectOffset: -1,
		Sessions: []AgentLogSession{agentSession("s1", "2026-10-01T10:00:00Z", testWorkbenchID)}, Events: evs})
	require.NoError(t, err)
	var turns, interrupts int
	require.NoError(t, d.QueryRow(`SELECT owner_turns, owner_interrupts FROM agent_log_session_totals WHERE session_uuid = 's1'`).Scan(&turns, &interrupts))
	assert.Equal(t, 1, turns)
	assert.Equal(t, 1, interrupts)
}

func TestUpsertAgentSubagent_WritesOnlyOnChange(t *testing.T) {
	d := openTestDB(t)
	fin := true
	a := AgentSubagent{SessionUUID: "s1", AgentID: "a1", AgentType: "Plan", Depth: 1}
	wrote, err := d.UpsertAgentSubagent(a)
	require.NoError(t, err)
	assert.False(t, wrote, "no session row: nothing written, no FK error")

	ok, err := d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 1}, ExpectOffset: -1,
		Sessions:  []AgentLogSession{agentSession("s1", "2026-10-01T10:00:00Z", testWorkbenchID)},
		Subagents: []AgentSubagent{a}})
	require.NoError(t, err)
	require.True(t, ok)

	wrote, err = d.UpsertAgentSubagent(a)
	require.NoError(t, err)
	assert.False(t, wrote, "identical to the stored row: no write")

	a.Finished = &fin
	wrote, err = d.UpsertAgentSubagent(a)
	require.NoError(t, err)
	assert.True(t, wrote)
	wrote, err = d.UpsertAgentSubagent(a)
	require.NoError(t, err)
	assert.False(t, wrote)
}

// Spec 2026-11-03 §4.7: a reprice prices each row by its session's agent; a
// Claude row gets exactly its value before, a Codex row the Codex formula.
func TestRepriceAgentLogEvents_PerAgent(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	claude := apiCall("s-claude", "m1:r1", 50)
	claude.CacheReadTokens, claude.CacheWrite5mTokens, claude.PriceVersion = 30, 7, 1
	claude.CostUSD, _ = pricing.Cost(claude.Name, "", claude.InputTokens, claude.OutputTokens, 30, 7, 0)
	_, err := d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 1}, ExpectOffset: -1,
		Sessions: []AgentLogSession{agentSession("s-claude", "2026-10-01T10:00:00Z", pid)}, Events: []AgentLogEvent{claude}})
	require.NoError(t, err)
	cs := agentSession("s-codex", "2026-10-01T10:00:00Z", pid)
	cs.Agent = "codex"
	codex := AgentLogEvent{SessionUUID: "s-codex", Key: "api_call:codex:l/1", Kind: "api_call", TS: "2026-10-01T10:00:00Z",
		Name: "gpt-5.6-sol", InputTokens: 300, OutputTokens: 20, CacheReadTokens: 600, CacheWrite5mTokens: 100,
		CostEstimated: true, PriceVersion: 1, SrcPath: "/x/r.jsonl"}
	_, err = d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/r.jsonl", Agent: "codex", ReadOffset: 1}, ExpectOffset: -1,
		Sessions: []AgentLogSession{cs}, Events: []AgentLogEvent{codex}})
	require.NoError(t, err)

	price := func(agent, model, speed string, in, out, cr, cw5, cw1 int64) (float64, bool) {
		if agent == "codex" {
			return pricing.CodexCost(model, in, out, cr, cw5+cw1)
		}
		return pricing.Cost(model, speed, in, out, cr, cw5, cw1)
	}
	n, err := d.RepriceAgentLogEvents(2, price)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	read := func(key string) (usd float64, est bool) {
		require.NoError(t, d.QueryRow(`SELECT cost_usd, cost_estimated FROM agent_log_events WHERE key = ?`, key).Scan(&usd, &est))
		return
	}
	usd, est := read("m1:r1")
	assert.Equal(t, claude.CostUSD, usd, "a Claude row keeps exactly its value")
	assert.False(t, est)
	want, _ := pricing.CodexCost("gpt-5.6-sol", 300, 20, 600, 100)
	usd, est = read("api_call:codex:l/1")
	assert.InDelta(t, want, usd, 1e-12)
	assert.Positive(t, usd)
	assert.False(t, est, "a table model is priced, not estimated")
}

// Spec 2026-11-03 §4.7: a spawn link to a call stored by an earlier slice
// sets spawned_agent_id on that row and touches nothing else; a spawn whose
// call was never stored writes no row. A link whose session row does not
// exist is skipped; a spawn link keeps the smaller depth.
func TestApplyAgentLogBatch_SpawnLinkFillsStoredCall(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	s := agentSession("root", "2026-10-01T10:00:00Z", pid)
	s.Agent = "codex"
	call := AgentLogEvent{SessionUUID: "root", Key: "tool:codex:c1", Kind: "tool", TS: "2026-10-01T10:00:01Z",
		Name: "spawn_agent", Outcome: "ok", SrcPath: "/x/r.jsonl", SrcOffset: 10}
	_, err := d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/r.jsonl", Agent: "codex", ReadOffset: 1}, ExpectOffset: -1,
		Sessions: []AgentLogSession{s}, Events: []AgentLogEvent{call}})
	require.NoError(t, err)

	_, err = d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/r.jsonl", Agent: "codex", ReadOffset: 2}, ExpectOffset: 1,
		Spawns: []AgentSpawn{{Key: "tool:codex:c1", AgentID: "child"}, {Key: "tool:codex:absent", AgentID: "other"}},
		Subagents: []AgentSubagent{
			{SessionUUID: "root", AgentID: "child", Depth: 2, SpawnLink: true},
			{SessionUUID: "missing", AgentID: "orphan", Depth: 1, SpawnLink: true},
		}})
	require.NoError(t, err)
	var spawned, ts, outcome string
	var off int64
	require.NoError(t, d.QueryRow(`SELECT spawned_agent_id, ts, outcome, src_offset FROM agent_log_events WHERE key = 'tool:codex:c1'`).
		Scan(&spawned, &ts, &outcome, &off))
	assert.Equal(t, "child", spawned)
	assert.Equal(t, call.TS, ts)
	assert.Equal(t, "ok", outcome)
	assert.Equal(t, int64(10), off)
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_log_events WHERE key = 'tool:codex:absent'`).Scan(&n))
	assert.Zero(t, n, "a spawn whose call was never stored writes no row")

	// A replayed spawn of the same child one level deeper, then one level up.
	_, err = d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/r.jsonl", Agent: "codex", ReadOffset: 3}, ExpectOffset: 2,
		Subagents: []AgentSubagent{{SessionUUID: "root", AgentID: "child", Depth: 3, SpawnLink: true},
			{SessionUUID: "root", AgentID: "child", Depth: 1, SpawnLink: true}}})
	require.NoError(t, err)
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_log_subagents WHERE agent_id = 'orphan'`).Scan(&n))
	assert.Zero(t, n, "a link never orphans")
	links, err := d.CodexSubagents("root")
	require.NoError(t, err)
	assert.Equal(t, []AgentSubagent{{SessionUUID: "root", AgentID: "child", Depth: 1}}, links)
}

// A sub-agent batch (Lane) times only its own lane's tool rows: a forked
// child replaying its parent's result under the same root session never
// re-times the parent's call, but still fills a row left pending.
func TestApplyAgentLogBatch_LaneTimesOnlyItsRows(t *testing.T) {
	d := openTestDB(t)
	s := agentSession("root", "2026-10-01T10:00:00Z", testWorkbenchID)
	s.Agent = "codex"
	mk := func(key string) AgentLogEvent {
		return AgentLogEvent{SessionUUID: "root", Key: key, Kind: "tool", TS: "2026-10-01T10:00:01Z", Name: "Bash", Outcome: "pending"}
	}
	_, err := d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/r.jsonl", Agent: "codex", ReadOffset: 1}, ExpectOffset: -1,
		Sessions: []AgentLogSession{s}, Events: []AgentLogEvent{mk("tool:codex:a"), mk("tool:codex:b")},
		ToolResults: []AgentToolResult{{ToolUseID: "codex:a", TS: "2026-10-01T10:00:02Z", Outcome: "ok"}}})
	require.NoError(t, err)
	_, err = d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/c.jsonl", Agent: "codex", ReadOffset: 1}, ExpectOffset: -1,
		Lane: "child", ToolResults: []AgentToolResult{
			{ToolUseID: "codex:a", TS: "2026-10-01T10:09:00Z", Outcome: "error", ErrorClass: "exit_code"},
			{ToolUseID: "codex:b", TS: "2026-10-01T10:09:00Z", Outcome: "ok"},
		}})
	require.NoError(t, err)
	read := func(key string) (outcome string, dur sql.NullInt64) {
		require.NoError(t, d.QueryRow(`SELECT outcome, duration_ms FROM agent_log_events WHERE key = ?`, key).Scan(&outcome, &dur))
		return
	}
	outcome, dur := read("tool:codex:a")
	assert.Equal(t, "ok", outcome)
	assert.Equal(t, int64(1000), dur.Int64, "the parent's call keeps its own timing")
	outcome, dur = read("tool:codex:b")
	assert.Equal(t, "ok", outcome, "a pending row is still filled")
	assert.False(t, dur.Valid && dur.Int64 > 0, "never timed by another lane's copy")
}

// A result marked KeepDenied leaves a stored denial as it is (the
// completion a SessionLogs dialect writes after the denial, read in a later
// slice or scan), still settles a row that is not denied, and a result
// without the flag overwrites a denial as before.
func TestApplyAgentLogBatch_KeepDeniedLeavesDenial(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	tool := func(id string) AgentLogEvent {
		return AgentLogEvent{SessionUUID: "s1", Key: "tool:" + id, Kind: "tool", TS: "2026-10-01T10:00:00Z", Name: "Bash", Outcome: "pending", SrcPath: "/x/a.jsonl"}
	}
	_, err := d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 10}, ExpectOffset: -1,
		Sessions: []AgentLogSession{agentSession("s1", "2026-10-01T10:00:00Z", pid)},
		Events:   []AgentLogEvent{tool("kept"), tool("plain"), tool("free")},
		ToolResults: []AgentToolResult{
			{ToolUseID: "kept", TS: "2026-10-01T10:00:01Z", Outcome: "denied", ErrorClass: "user-rejected"},
			{ToolUseID: "plain", TS: "2026-10-01T10:00:01Z", Outcome: "denied", ErrorClass: "user-rejected"},
		}})
	require.NoError(t, err)
	_, err = d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 20}, ExpectOffset: 10,
		ToolResults: []AgentToolResult{
			{ToolUseID: "kept", TS: "2026-10-01T10:00:05Z", Outcome: "error", ErrorClass: "other", KeepDenied: true},
			{ToolUseID: "plain", TS: "2026-10-01T10:00:05Z", Outcome: "error", ErrorClass: "other"},
			{ToolUseID: "free", TS: "2026-10-01T10:00:05Z", Outcome: "error", ErrorClass: "other", KeepDenied: true},
		}})
	require.NoError(t, err)
	got := func(id string) (string, string, int64) {
		var outcome, class string
		var dur int64
		require.NoError(t, d.QueryRow(`SELECT outcome, error_class, duration_ms FROM agent_log_events WHERE key = ?`, "tool:"+id).Scan(&outcome, &class, &dur))
		return outcome, class, dur
	}
	o, c, dur := got("kept")
	assert.Equal(t, []any{"denied", "user-rejected", int64(1000)}, []any{o, c, dur}, "the denial and its time stay")
	o, c, dur = got("plain")
	assert.Equal(t, []any{"error", "other", int64(5000)}, []any{o, c, dur}, "without the flag the later result wins, as before")
	o, c, dur = got("free")
	assert.Equal(t, []any{"error", "other", int64(5000)}, []any{o, c, dur}, "a row not denied is settled")
}

// A session's reported nano-AIU is the latest batch's figure (a running
// total, never summed); a batch without one keeps it.
func TestApplyAgentLogBatch_ReportedNanoAIULatestWins(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	apply := func(off, expect int64, aiu *int64) {
		t.Helper()
		s := agentSession("s1", "2026-10-01T10:00:00Z", pid)
		s.ReportedNanoAIU = aiu
		ok, err := d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: off},
			ExpectOffset: expect, Sessions: []AgentLogSession{s}})
		require.NoError(t, err)
		require.True(t, ok)
	}
	stored := func() sql.NullInt64 {
		var v sql.NullInt64
		require.NoError(t, d.QueryRow(`SELECT reported_nano_aiu FROM agent_log_sessions WHERE session_uuid = 's1'`).Scan(&v))
		return v
	}
	apply(10, -1, nil)
	assert.False(t, stored().Valid, "none reported yet")
	v1, v2 := int64(700), int64(1500)
	apply(20, 10, &v1)
	apply(30, 20, &v2)
	assert.Equal(t, sql.NullInt64{Int64: 1500, Valid: true}, stored(), "the latest total, not 2200")
	apply(40, 30, nil)
	assert.Equal(t, sql.NullInt64{Int64: 1500, Valid: true}, stored(), "a batch without a total keeps it")
}

// SessionHomeCWD is the stored session's home_cwd, "" for a session not
// stored.
func TestSessionHomeCWD(t *testing.T) {
	d := openTestDB(t)
	s := agentSession("s1", "2026-10-01T10:00:00Z", testWorkbenchID)
	s.HomeCWD = "/w/sub"
	_, err := d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 10}, ExpectOffset: -1,
		Sessions: []AgentLogSession{s}})
	require.NoError(t, err)
	cwd, err := d.SessionHomeCWD("s1")
	require.NoError(t, err)
	assert.Equal(t, "/w/sub", cwd)
	cwd, err = d.SessionHomeCWD("absent")
	require.NoError(t, err)
	assert.Empty(t, cwd)
}

// #3171: an api_call's thinking_kept and inserts round-trip; a later
// streaming copy without inserts keeps the stored ones, and thinking_kept
// never falls back to 0.
func TestApplyAgentLogBatch_InsertsAndThinkingKept(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	first := apiCall("s1", "m1:r1", 5)
	first.ThinkingKept, first.Inserts = true, EncodeInserts(map[string]int64{"notifications": 1400, "agents": 7600, "hooks": 0})
	later := apiCall("s1", "m1:r1", 40) // a streaming copy: no inserts, no request record seen
	b := AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 100}, ExpectOffset: -1,
		Sessions: []AgentLogSession{agentSession("s1", "2026-10-01T10:00:00Z", pid)},
		Events:   []AgentLogEvent{first, later}}
	ok, err := d.ApplyAgentLogBatch(b)
	require.NoError(t, err)
	require.True(t, ok)
	evs, err := d.AgentReportEvents([]string{"s1"})
	require.NoError(t, err)
	require.Len(t, evs, 1)
	assert.True(t, evs[0].ThinkingKept)
	assert.Equal(t, map[string]int64{"notifications": 1400, "agents": 7600}, evs[0].Inserts)
	assert.Equal(t, int64(40), evs[0].OutputTokens)
}

func TestEncodeDecodeInserts(t *testing.T) {
	assert.Empty(t, EncodeInserts(nil))
	assert.Empty(t, EncodeInserts(map[string]int64{"a": 0, "b": -1}))
	assert.JSONEq(t, `{"a":1,"b":2}`, EncodeInserts(map[string]int64{"b": 2, "a": 1}))
	assert.Nil(t, DecodeInserts(""))
	assert.Nil(t, DecodeInserts("not json"))
	assert.Nil(t, DecodeInserts(`{"a":0}`))
	assert.Equal(t, map[string]int64{"a": 3}, DecodeInserts(`{"a":3,"b":-2}`))
}

func TestApplyAgentLogBatch_ForkReplayKeepsInserts(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	orig := apiCall("s1", "m1:r1", 5)
	orig.Inserts = EncodeInserts(map[string]int64{"notifications": 1400})
	ok, err := d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 100}, ExpectOffset: -1,
		Sessions: []AgentLogSession{agentSession("s1", "2026-10-01T10:00:00Z", pid)}, Events: []AgentLogEvent{orig}})
	require.NoError(t, err)
	require.True(t, ok)
	fork := apiCall("s2", "m1:r1", 5) // a fork replays the call under a later session
	fork.Inserts = EncodeInserts(map[string]int64{"hooks": 90})
	ok, err = d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/b.jsonl", Agent: "claude", ReadOffset: 100}, ExpectOffset: -1,
		Sessions: []AgentLogSession{agentSession("s2", "2026-10-02T10:00:00Z", pid)}, Events: []AgentLogEvent{fork}})
	require.NoError(t, err)
	require.True(t, ok)
	evs, err := d.AgentReportEvents([]string{"s1"})
	require.NoError(t, err)
	require.Len(t, evs, 1)
	assert.Equal(t, map[string]int64{"notifications": 1400}, evs[0].Inserts, "the owning session's inserts stay")

	again := apiCall("s1", "m1:r1", 5) // the owner's own reread (a later parser) still updates them
	again.Inserts = EncodeInserts(map[string]int64{"notifications": 1500})
	ok, err = d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 200}, ExpectOffset: 100,
		Sessions: []AgentLogSession{agentSession("s1", "2026-10-01T10:00:00Z", pid)}, Events: []AgentLogEvent{again}})
	require.NoError(t, err)
	require.True(t, ok)
	evs, err = d.AgentReportEvents([]string{"s1"})
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"notifications": 1500}, evs[0].Inserts)
}

func TestApplyAgentLogBatch_InsertsFollowTheOwner(t *testing.T) {
	d := openTestDB(t)
	apply := func(key, sid, started string, inserts map[string]int64) {
		t.Helper()
		e := apiCall(sid, key, 5)
		e.Inserts = EncodeInserts(inserts)
		ok, err := d.ApplyAgentLogBatch(AgentLogBatch{File: AgentLogFile{Path: "/x/" + sid + key + ".jsonl", Agent: "claude", ReadOffset: 100}, ExpectOffset: -1,
			Sessions: []AgentLogSession{agentSession(sid, started, testWorkbenchID)}, Events: []AgentLogEvent{e}})
		require.NoError(t, err)
		require.True(t, ok)
	}
	stored := func(sid string) map[string]int64 {
		t.Helper()
		evs, err := d.AgentReportEvents([]string{sid})
		require.NoError(t, err)
		require.Len(t, evs, 1)
		return evs[0].Inserts
	}
	apply("m1:r1", "s1", "2026-10-01T10:00:00Z", nil) // the owner's call had no inserts
	apply("m1:r1", "s2", "2026-10-02T10:00:00Z", map[string]int64{"hooks": 90})
	assert.Empty(t, stored("s1"), "a later fork never fills the owner's empty gap")

	apply("m2:r2", "s4", "2026-10-04T10:00:00Z", map[string]int64{"hooks": 70}) // the fork is read first
	apply("m2:r2", "s3", "2026-10-03T10:00:00Z", nil)                           // then the earlier session takes the row
	assert.Empty(t, stored("s3"), "the new owner's value replaces the fork's, empty included")
}

func TestApplyAgentLogBatch_CarryCommitsWithOffset(t *testing.T) {
	d := openTestDB(t)
	f := AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 100, Carry: `{"s1":{"keep":true}}`}
	ok, err := d.ApplyAgentLogBatch(AgentLogBatch{File: f, ExpectOffset: -1})
	require.NoError(t, err)
	require.True(t, ok)
	got, err := d.GetAgentLogFile(f.Path)
	require.NoError(t, err)
	assert.Equal(t, f.Carry, got.Carry)

	f.ReadOffset, f.Carry = 200, ""
	ok, err = d.ApplyAgentLogBatch(AgentLogBatch{File: f, ExpectOffset: 100})
	require.NoError(t, err)
	require.True(t, ok)
	got, err = d.GetAgentLogFile(f.Path)
	require.NoError(t, err)
	assert.Empty(t, got.Carry, "a read that ends with nothing pending clears the carry")

	f.ReadOffset, f.Carry = 300, `{"s1":{"keep":true}}`
	ok, err = d.ApplyAgentLogBatch(AgentLogBatch{File: f, ExpectOffset: 100}) // lost the compare-and-set
	require.NoError(t, err)
	require.False(t, ok)
	got, err = d.GetAgentLogFile(f.Path)
	require.NoError(t, err)
	assert.Equal(t, int64(200), got.ReadOffset)
	assert.Empty(t, got.Carry, "a lost compare-and-set writes no carry")
}
