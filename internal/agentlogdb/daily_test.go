package agentlogdb

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// putCalls stores session sid of agent claude, started at started, with one
// api_call per ts of cost cost each.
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

	got, err := d.AgentDaySessions(pid, "2026-10-05T00:00:00.000Z", "2026-10-06T00:00:00.000Z")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "long", got[0].SessionUUID, "started 3 days before, one call inside")
	assert.True(t, got[0].Facts)
}

func TestDaySignatures_LocalDayBeforeToday(t *testing.T) {
	d := openTestDB(t)
	pid := testWorkbenchID
	// 22:30 UTC is the next day at UTC+3.
	putCalls(t, d, pid, "a", "2026-10-01T10:00:00Z", 0.25, "2026-10-01T10:00:00Z", "2026-10-01T22:30:00Z", "2026-10-03T08:00:00Z")
	loc := time.FixedZone("x", 3*3600)

	got, err := d.DaySignatures(pid, loc, "2026-10-03")
	require.NoError(t, err)
	assert.Equal(t, map[DayAgent]Signature{
		{"2026-10-01", "claude"}: {1, 0.25},
		{"2026-10-02", "claude"}: {1, 0.25},
	}, got, "today (2026-10-03) is left out")
}

func TestUpsertDaily_ReplacesAndSnapshotFirstWins(t *testing.T) {
	d := openTestDB(t)
	row := DailyRow{ProjectID: 7, Day: "2026-10-01", Agent: "claude", Calls: 2, CostUSD: 1, CostWork: 1, SigCalls: 2, SigCost: 1, WrittenAt: "a"}
	require.NoError(t, d.UpsertDaily([]DailyRow{row}))
	row.Calls, row.SigCalls, row.WrittenAt = 3, 3, "b"
	require.NoError(t, d.UpsertDaily([]DailyRow{row}))
	rows, err := d.DailyRows(nil, "2026-10-01", "2026-10-01")
	require.NoError(t, err)
	assert.Equal(t, []DailyRow{row}, rows)
	sigs, err := d.StoredSignatures(7)
	require.NoError(t, err)
	assert.Equal(t, map[DayAgent]Signature{{"2026-10-01", "claude"}: {3, 1}}, sigs)
	ids, err := d.DailyProjects()
	require.NoError(t, err)
	assert.Equal(t, []int64{7}, ids)
	none, err := d.DailyRows([]int64{8}, "2026-01-01", "2026-12-31")
	require.NoError(t, err)
	assert.Empty(t, none)

	require.NoError(t, d.SnapshotDisk(7, "2026-10-01", DiskSnapshot{ClaudeMDBytes: 10, ClaudeMDLines: 2, RulesBytes: 3}))
	require.NoError(t, d.SnapshotDisk(7, "2026-10-01", DiskSnapshot{ClaudeMDBytes: 99}))
	snaps, err := d.DiskSnapshots(7)
	require.NoError(t, err)
	assert.Equal(t, []DiskSnapshot{{Day: "2026-10-01", ClaudeMDBytes: 10, ClaudeMDLines: 2, RulesBytes: 3}}, snaps)
}
