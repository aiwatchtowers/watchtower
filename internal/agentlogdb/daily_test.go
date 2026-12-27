package agentlogdb

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// putCalls stores session sid of agent claude, started at started, with one
// api_call per ts at `cost` USD each.
func putCalls(t *testing.T, d *DB, pid int64, sid, started string, cost float64, ts ...string) {
	t.Helper()
	evs := make([]AgentLogEvent, len(ts))
	for i, x := range ts {
		evs[i] = AgentLogEvent{SessionUUID: sid, Key: sid + ":" + x, Kind: "api_call", TS: x, Name: "claude-opus-5-5",
			InputTokens: 10, OutputTokens: 5, CostUSD: cost, SrcPath: "/x/" + sid + ".jsonl", SrcOffset: int64(i)}
	}
	_, err := d.ApplyAgentLogBatch(AgentLogBatch{
		File:         AgentLogFile{Path: "/x/" + sid + ".jsonl", Agent: "claude", ReadOffset: 10, ParserVersion: 3},
		ExpectOffset: -1,
		Sessions:     []AgentLogSession{agentSession(sid, started, pid)},
		Events:       evs,
	})
	require.NoError(t, err)
}

func TestAgentDaySessions_Window(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	putCalls(t, d, pid, "long", "2026-10-02T10:00:00.000Z", 0.1, "2026-10-02T10:00:00.000Z", "2026-10-05T09:00:00.000Z")
	putCalls(t, d, pid, "before", "2026-10-02T11:00:00.000Z", 0.1, "2026-10-02T11:00:00.000Z", "2026-10-04T23:59:59.999Z")
	putCalls(t, d, pid, "after", "2026-10-06T00:00:00.000Z", 0.1, "2026-10-06T00:00:00.000Z")
	putCalls(t, d, pid+1, "other", "2026-10-05T09:00:00.000Z", 0.1, "2026-10-05T09:00:00.000Z")

	got, err := d.AgentDaySessions(context.Background(), pid,
		time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	ids := make([]string, len(got))
	for i, s := range got {
		ids[i] = s.SessionUUID
	}
	// "before" and "after" sit within the slack of the bounds, so they may be
	// listed (callers bucket the events); "other" is another workbench's.
	assert.Contains(t, ids, "long", "started 3 days before, one call inside")
	assert.NotContains(t, ids, "other")

	putCalls(t, d, pid, "far", "2026-10-02T12:00:00.000Z", 0.1, "2026-10-02T12:00:00.000Z")
	got, err = d.AgentDaySessions(context.Background(), pid,
		time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	for _, s := range got {
		assert.NotEqual(t, "far", s.SessionUUID, "a session with no call near the day is not listed")
	}
}

// A ts spelled "+00:00" at the day's first instant sorts before the ".000Z"
// bound as text; AgentDaySessions still lists its session and DaySignatures
// puts it on that day.
func TestAgentDaySessions_OffsetSpelledTsAtDayEdge(t *testing.T) {
	d := openTestDB(t)
	putCalls(t, d, testWorkbenchID, "edge", "2026-10-02T00:00:00+00:00", 0.1, "2026-10-02T00:00:00+00:00")
	got, err := d.AgentDaySessions(context.Background(), testWorkbenchID,
		time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.Len(t, got, 1)
	sigs, err := d.DaySignatures(context.Background(), testWorkbenchID, time.UTC, "2026-10-03")
	require.NoError(t, err)
	assert.Contains(t, sigs, DayAgent{"2026-10-02", "claude"})
}

func TestDaySignatures_LocalDayBeforeToday(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	// 22:30 UTC is the next day at UTC+3.
	putCalls(t, d, pid, "a", "2026-10-01T10:00:00Z", 0.25, "2026-10-01T10:00:00Z", "2026-10-01T22:30:00Z", "2026-10-03T08:00:00Z")
	loc := time.FixedZone("x", 3*3600)

	got, err := d.DaySignatures(context.Background(), pid, loc, "2026-10-03")
	require.NoError(t, err)
	one := Signature{Calls: 1, Cost: 0.25, InputTokens: 10, OutputTokens: 5, Parser: 3} // read under parser 3
	first := one
	first.Sessions = 1 // the session's first call is on 2026-10-01
	assert.Equal(t, map[DayAgent]Signature{
		{"2026-10-01", "claude"}: first,
		{"2026-10-02", "claude"}: one,
	}, got, "today (2026-10-03) is left out")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = d.DaySignatures(ctx, pid, loc, "2026-10-03")
	require.ErrorIs(t, err, context.Canceled)
}

// Codex review #4: a reparse that changes the tokens but not the calls or
// cost changes the signature.
func TestSignature_SameComparesTokens(t *testing.T) {
	a := Signature{Calls: 2, Cost: 1, InputTokens: 10, CacheReadTokens: 20, CacheWriteTokens: 30, OutputTokens: 40}
	assert.True(t, a.Same(a))
	for _, b := range []Signature{
		{Calls: 2, Cost: 1, InputTokens: 11, CacheReadTokens: 20, CacheWriteTokens: 30, OutputTokens: 40},
		{Calls: 2, Cost: 1, InputTokens: 10, CacheReadTokens: 21, CacheWriteTokens: 30, OutputTokens: 40},
		{Calls: 2, Cost: 1, InputTokens: 10, CacheReadTokens: 20, CacheWriteTokens: 31, OutputTokens: 40},
		{Calls: 2, Cost: 1, InputTokens: 10, CacheReadTokens: 20, CacheWriteTokens: 30, OutputTokens: 41},
		{Calls: 2, Cost: 1, InputTokens: 10, CacheReadTokens: 20, CacheWriteTokens: 30, OutputTokens: 40, Sessions: 1},
		{Calls: 2, Cost: 1, InputTokens: 10, CacheReadTokens: 20, CacheWriteTokens: 30, OutputTokens: 40, Parser: 1},
		{Calls: 2, Cost: 1, InputTokens: 10, CacheReadTokens: 20, CacheWriteTokens: 30, OutputTokens: 40, Results: 1},
	} {
		assert.False(t, a.Same(b), "%+v", b)
	}
}

func TestUpsertDaily_ReplacesAndSnapshotFirstWins(t *testing.T) {
	d := openTestDB(t)
	putCalls(t, d, 7, "p7", "2026-10-01T10:00:00Z", 0.5, "2026-10-01T10:00:00Z") // 7 owns a session
	row := DailyRow{ProjectID: 7, Day: "2026-10-01", Agent: "claude", Calls: 2, CostUSD: 1, CostWork: 1,
		Sig: Signature{Calls: 2, Cost: 1, InputTokens: 1, CacheReadTokens: 2, CacheWriteTokens: 3, OutputTokens: 4}, WrittenAt: "a"}
	require.NoError(t, d.UpsertDaily([]DailyRow{row}))
	row.Calls, row.Sig.Calls, row.WrittenAt = 3, 3, "b"
	require.NoError(t, d.UpsertDaily([]DailyRow{row}))
	rows, err := d.DailyRows(nil, "2026-10-01", "2026-10-01")
	require.NoError(t, err)
	assert.Equal(t, []DailyRow{row}, rows)
	sigs, err := d.StoredSignatures(7)
	require.NoError(t, err)
	assert.Equal(t, map[DayAgent]Signature{{"2026-10-01", "claude"}: row.Sig}, sigs)
	ids, err := d.DailyProjects()
	require.NoError(t, err)
	assert.Equal(t, []int64{7}, ids)
	none, err := d.DailyRows([]int64{8}, "2026-01-01", "2026-12-31")
	require.NoError(t, err)
	assert.Empty(t, none)

	require.NoError(t, d.SnapshotDisk(7, "2026-10-01", DiskSnapshot{InstructionsBytes: 10, InstructionsLines: 2, RulesBytes: 3}))
	require.NoError(t, d.SnapshotDisk(7, "2026-10-01", DiskSnapshot{InstructionsBytes: 99}))
	snaps, err := d.DiskSnapshots(7)
	require.NoError(t, err)
	assert.Equal(t, []DiskSnapshot{{Day: "2026-10-01", InstructionsBytes: 10, InstructionsLines: 2, RulesBytes: 3}}, snaps)
}

// Codex review #1: adopting a deleted workbench's sessions moves its daily
// rows along (summed into a row of the same day), so every call is counted
// once across workbenches; a former owner that keeps sessions keeps its rows.
func TestAdoptAgentLogSessions_MovesDailyRows(t *testing.T) {
	d := openTestDB(t)
	const gone, keeps, next = int64(1), int64(2), int64(3)
	putCalls(t, d, gone, "g1", "2026-10-01T10:00:00Z", 0.5, "2026-10-01T10:00:00Z")
	putCalls(t, d, keeps, "k1", "2026-10-01T10:00:00Z", 0.5, "2026-10-01T10:00:00Z")
	_, err := d.Exec(`UPDATE agent_log_sessions SET folder_path = '/elsewhere' WHERE session_uuid = 'k1'`)
	require.NoError(t, err)
	putCalls(t, d, keeps, "k2", "2026-10-01T11:00:00Z", 0.5, "2026-10-01T11:00:00Z")
	putCalls(t, d, next, "n1", "2026-10-02T10:00:00Z", 0.5, "2026-10-02T10:00:00Z")
	_, err = d.Exec(`UPDATE agent_log_sessions SET folder_path = '/other' WHERE session_uuid = 'n1'`)
	require.NoError(t, err)
	sig := Signature{Calls: 1, Cost: 0.5, InputTokens: 10, OutputTokens: 5, Sessions: 1}
	row := func(pid int64, day string) DailyRow {
		return DailyRow{ProjectID: pid, Day: day, Agent: "claude", Sessions: 1, Calls: 1, InputTokens: 10, OutputTokens: 5,
			CostUSD: 0.5, CostWork: 0.5, Sig: sig, WrittenAt: "w"}
	}
	require.NoError(t, d.UpsertDaily([]DailyRow{row(gone, "2026-10-01"), row(gone, "2026-10-02")}))
	require.NoError(t, d.UpsertDaily([]DailyRow{row(keeps, "2026-10-01")}))
	require.NoError(t, d.UpsertDaily([]DailyRow{row(next, "2026-10-02")}))
	folder := agentSession("x", "", 0).FolderPath

	n, err := d.AdoptAgentLogSessions(next, folder, []int64{next})
	require.NoError(t, err)
	assert.Equal(t, int64(2), n, "g1 and k2")

	rows, err := d.DailyRows(nil, "2026-01-01", "2026-12-31")
	require.NoError(t, err)
	merged := row(next, "2026-10-02")
	merged.Sessions, merged.Calls, merged.InputTokens, merged.OutputTokens = 2, 2, 20, 10
	merged.CostUSD, merged.CostWork = 1, 1
	merged.Sig = Signature{Calls: 2, Cost: 1, InputTokens: 20, OutputTokens: 10, Sessions: 2}
	assert.Equal(t, []DailyRow{row(keeps, "2026-10-01"), row(next, "2026-10-01"), merged}, rows,
		"gone's rows moved (one summed); keeps still has k1, so its row stays")
}

// Codex review round 2 #3: a rollup that read a day before an adoption moved
// the project's sessions and rows away does not write the row back.
func TestUpsertDaily_SkipsProjectWithoutSessions(t *testing.T) {
	d := openTestDB(t)
	const gone, next = int64(1), int64(2)
	putCalls(t, d, gone, "g1", "2026-10-01T10:00:00Z", 0.5, "2026-10-01T10:00:00Z")
	row := DailyRow{ProjectID: gone, Day: "2026-10-01", Agent: "claude", Sessions: 1, Calls: 1, CostUSD: 0.5, CostWork: 0.5,
		Sig: Signature{Calls: 1, Cost: 0.5, Sessions: 1}, WrittenAt: "w"}
	// The rollup computed row, then the adoption committed.
	_, err := d.AdoptAgentLogSessions(next, agentSession("x", "", 0).FolderPath, []int64{next})
	require.NoError(t, err)

	require.NoError(t, d.UpsertDaily([]DailyRow{row}))
	rows, err := d.DailyRows(nil, "2026-01-01", "2026-12-31")
	require.NoError(t, err)
	assert.Empty(t, rows, "the deleted workbench's day is not recreated")
}

// Codex review round 2 #6: the per-day report reads stop when ctx is done.
func TestAgentReportReads_StopOnCtx(t *testing.T) {
	d := openTestDB(t)
	putCalls(t, d, testWorkbenchID, "a", "2026-10-01T10:00:00Z", 0.5, "2026-10-01T10:00:00Z")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := d.AgentReportEventsContext(ctx, []string{"a"})
	require.ErrorIs(t, err, context.Canceled)
	_, err = d.AgentReportContextPartsContext(ctx, []string{"a"})
	require.ErrorIs(t, err, context.Canceled)
	_, err = d.AgentReportSkillListingContext(ctx, []string{"a"})
	require.ErrorIs(t, err, context.Canceled)
}

// History's before/after (spec §5): a session counts by its first api call,
// at its whole cost (every call, also those outside the window); an
// offset-spelled ts is compared as an instant.
func TestSessionStarts_FirstCallAndWholeCost(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	putCalls(t, d, pid, "in", "2026-10-05T10:00:00.000Z", 0.5, "2026-10-05T10:00:00.000Z", "2026-10-09T10:00:00.000Z")
	putCalls(t, d, pid, "offset", "2026-10-05T00:00:00+00:00", 1, "2026-10-05T00:00:00+00:00")
	putCalls(t, d, pid, "earlier", "2026-10-04T23:00:00.000Z", 1, "2026-10-04T23:00:00.000Z", "2026-10-05T11:00:00.000Z")
	putCalls(t, d, pid, "late", "2026-10-06T00:00:00.001Z", 1, "2026-10-06T00:00:00.001Z")
	putCalls(t, d, pid+1, "other", "2026-10-05T09:00:00.000Z", 1, "2026-10-05T09:00:00.000Z")

	from, to := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)
	got, err := d.SessionStarts(context.Background(), []int64{pid}, "", from, to)
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, "offset", got[0].SessionUUID, "oldest first")
	assert.True(t, got[0].FirstCall.Equal(from))
	assert.Equal(t, "in", got[1].SessionUUID)
	assert.InDelta(t, 1.0, got[1].CostUSD, 1e-9, "both calls, the one after the window too")
	assert.Equal(t, "claude", got[1].Agent)

	codex, err := d.SessionStarts(context.Background(), []int64{pid}, "codex", from, to)
	require.NoError(t, err)
	assert.Empty(t, codex)
	none, err := d.SessionStarts(context.Background(), nil, "", from, to)
	require.NoError(t, err)
	assert.Empty(t, none, "no workbench, no session")
	both, err := d.SessionStarts(context.Background(), []int64{pid, pid + 1}, "", from, to)
	require.NoError(t, err)
	assert.Len(t, both, 3)
}

// History's All view takes today's workbenches from the events: a
// workbench with a call in [from, to], compared as instants.
func TestProjectsWithCalls_Window(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	putCalls(t, d, pid, "a", "2026-10-05T10:00:00.000Z", 1, "2026-10-05T10:00:00.000Z")
	putCalls(t, d, pid+1, "b", "2026-10-04T23:59:59.999Z", 1, "2026-10-04T23:59:59.999Z")
	putCalls(t, d, pid+2, "c", "2026-10-05T00:00:00+00:00", 1, "2026-10-05T00:00:00+00:00")

	got, err := d.ProjectsWithCalls(context.Background(),
		time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	assert.Equal(t, []int64{pid, pid + 2}, got)
}

// Review round 2: SessionStarts is driven from the candidate sessions (the
// kind+ts range), then reads only their calls by session; it never walks
// every api_call row.
func TestSessionStarts_PlanDrivenByCandidates(t *testing.T) {
	d := openTestDB(t)
	from := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	q, args := sessionStartsQuery([]int64{1, 2}, "claude", from, from.AddDate(0, 0, 37))
	plan := explainDetails(t, d, q, args...)
	assert.Contains(t, plan, "USING INDEX idx_agent_log_events_kind_ts (kind=? AND ts>? AND ts<?)", plan)
	assert.Contains(t, plan, "SEARCH e USING INDEX idx_agent_log_events_session (session_uuid=?)", plan)
	assert.NotContains(t, plan, "SCAN e", plan)
	assert.NotContains(t, plan, "SCAN agent_log_events", plan)
}

// Codex final P2: Parser sums the parser version each call's file was read
// under, and a call past the file's read offset (a reparse not there yet)
// adds 0, so the signature moves as a reparse progresses and settles when
// it is done.
func TestDaySignatures_ParserFollowsTheReparse(t *testing.T) {
	d := openTestDB(t)
	putCalls(t, d, testWorkbenchID, "a", "2026-10-01T10:00:00Z", 0.1, "2026-10-01T10:00:00Z", "2026-10-01T11:00:00Z")
	parser := func() int64 {
		t.Helper()
		sigs, err := d.DaySignatures(context.Background(), testWorkbenchID, time.UTC, "2026-10-02")
		require.NoError(t, err)
		return sigs[DayAgent{"2026-10-01", "claude"}].Parser
	}
	assert.Equal(t, int64(6), parser(), "two calls read under parser 3")
	_, err := d.Exec(`UPDATE agent_log_files SET parser_version = 4, read_offset = 1 WHERE path = '/x/a.jsonl'`)
	require.NoError(t, err)
	assert.Equal(t, int64(4), parser(), "the second call (offset 1) is not re-read yet")
	_, err = d.Exec(`UPDATE agent_log_files SET read_offset = 10 WHERE path = '/x/a.jsonl'`)
	require.NoError(t, err)
	assert.Equal(t, int64(8), parser())
}

// Final review round 2 (codex #3): Results sums result_bytes + 1 of each
// tool call onto the lane's first api call after it (the call that issued
// it shares its instant and is not it; 0 while the result is pending), and
// a tool whose next call is today, or that has none, adds nothing.
func TestDaySignatures_ResultsFollowTheNextCall(t *testing.T) {
	d := openTestDB(t)
	putCalls(t, d, testWorkbenchID, "a", "2026-10-01T10:00:00Z", 0.1,
		"2026-10-01T10:00:00Z", "2026-10-01T23:59:00Z", "2026-10-02T10:00:00Z", "2026-10-03T10:00:00Z")
	size := func(n int64) *int64 { return &n }
	tool := func(key, ts string, bytes *int64, agentID string) AgentLogEvent {
		return AgentLogEvent{SessionUUID: "a", Key: key, Kind: "tool", Name: "Bash", TS: ts, AgentID: agentID,
			ResultBytes: bytes, SrcPath: "/x/a.jsonl", SrcOffset: 1}
	}
	_, err := d.ApplyAgentLogBatch(AgentLogBatch{
		File: AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 10, ParserVersion: 3}, ExpectOffset: 10,
		Sessions: []AgentLogSession{agentSession("a", "2026-10-01T10:00:00Z", testWorkbenchID)},
		Events: []AgentLogEvent{
			tool("t1", "2026-10-01T10:00:00Z", size(100), ""),   // issued by the 10:00 call: feeds 23:59 (day 1)
			tool("t2", "2026-10-01T23:59:30Z", size(200), ""),   // feeds the next day's call (day 2)
			tool("t3", "2026-10-01T23:59:40Z", nil, ""),         // pending: 0
			tool("t4", "2026-10-02T11:00:00Z", size(300), ""),   // next call is today (10-03): not counted
			tool("t5", "2026-10-01T10:00:01Z", size(400), "a1"), // a subagent lane with no call: not counted
		},
	})
	require.NoError(t, err)
	sigs, err := d.DaySignatures(context.Background(), testWorkbenchID, time.UTC, "2026-10-03")
	require.NoError(t, err)
	assert.Equal(t, int64(101), sigs[DayAgent{"2026-10-01", "claude"}].Results)
	assert.Equal(t, int64(201), sigs[DayAgent{"2026-10-02", "claude"}].Results)
}
