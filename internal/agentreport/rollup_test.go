package agentreport

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlogdb"
)

// rollupZone is the daemon's zone in these tests: UTC+3, so a day's bounds
// are not UTC's.
var rollupZone = time.FixedZone("acme", 3*3600)

func rollupDB(t *testing.T) *agentlogdb.DB {
	t.Helper()
	al, err := agentlogdb.Open(filepath.Join(t.TempDir(), "agentlog.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = al.Close() })
	return al
}

// local is a local time in rollupZone.
func local(day string, h, m int) time.Time {
	d, _ := time.Parse(time.DateOnly, day)
	return time.Date(d.Year(), d.Month(), d.Day(), h, m, 0, 0, rollupZone)
}

// putRollupSession stores a measured claude session of workbench wb that
// starts at its first call: per call ts, an owner turn then an api call of
// `cost` USD with a cache write, a read and the baseline parts.
func putRollupSession(t *testing.T, al *agentlogdb.DB, wb int64, id string, cost float64, calls ...time.Time) {
	t.Helper()
	path := "/x/" + id + ".jsonl"
	var evs []agentlogdb.AgentLogEvent
	for i, c := range calls {
		ts := c.UTC().Format(tsLayout)
		evs = append(evs,
			agentlogdb.AgentLogEvent{SessionUUID: id, Key: fmt.Sprintf("%s:o%d", id, i), Kind: "owner_turn", Trigger: "owner",
				TS: ts, SrcPath: path, SrcOffset: int64(2 * i)},
			agentlogdb.AgentLogEvent{SessionUUID: id, Key: fmt.Sprintf("%s:c%d", id, i), Kind: "api_call", Name: "claude-opus-5-5",
				TS: ts, InputTokens: 100, CacheReadTokens: 1000 * int64(i), CacheWrite5mTokens: 2000, OutputTokens: 50,
				CostUSD: cost, SrcPath: path, SrcOffset: int64(2*i + 1)})
	}
	start := calls[0].UTC().Format(tsLayout)
	_, err := al.ApplyAgentLogBatch(agentlogdb.AgentLogBatch{
		File: agentlogdb.AgentLogFile{Path: path, Agent: "claude", ReadOffset: 10, ParserVersion: 3}, ExpectOffset: -1,
		Sessions: []agentlogdb.AgentLogSession{{SessionUUID: id, Agent: "claude", ProjectID: &wb, FolderPath: "/w", HomeCWD: "/w",
			SourcePath: path, StartedAt: start, EndedAt: calls[len(calls)-1].UTC().Format(tsLayout), Model: "claude-opus-5-5"}},
		Events: evs,
		ContextParts: []agentlogdb.AgentContextPart{{SessionUUID: id, Part: "system", Bytes: 4000},
			{SessionUUID: id, Part: "instructions", Bytes: 2000}},
	})
	require.NoError(t, err)
}

func dailyRows(t *testing.T, al *agentlogdb.DB) map[string]agentlogdb.DailyRow {
	t.Helper()
	rows, err := al.DailyRows(nil, "0000-00-00", "9999-99-99")
	require.NoError(t, err)
	out := map[string]agentlogdb.DailyRow{}
	for _, r := range rows {
		out[r.Day] = r
	}
	return out
}

func rowCategories(r agentlogdb.DailyRow) float64 {
	return r.CostWork + r.CostInstructions + r.CostTooling + r.CostOutput + r.CostNotMeasured
}

func TestRollupDaily_CatchesUpMissedDays(t *testing.T) {
	al := rollupDB(t)
	const wb = 3
	for i, day := range []string{"2026-10-05", "2026-10-06", "2026-10-07", "2026-10-08", "2026-10-09"} {
		putRollupSession(t, al, wb, "s"+day, 0.1*float64(i+1), local(day, 10, 0), local(day, 10, 2), local(day, 10, 4))
	}
	folder := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(folder, "CLAUDE.md"), []byte("one\ntwo\n"), 0o600))
	now := local("2026-10-10", 9, 0)

	res, err := RollupDaily(context.Background(), al, wb, folder, now, rollupZone, 0)
	require.NoError(t, err)
	assert.Equal(t, RollupResult{DaysWritten: 5}, res)

	rows := dailyRows(t, al)
	require.Len(t, rows, 5)
	for i, day := range []string{"2026-10-05", "2026-10-06", "2026-10-07", "2026-10-08", "2026-10-09"} {
		r := rows[day]
		want := 3 * 0.1 * float64(i+1)
		assert.Equal(t, 1, r.Sessions, day)
		assert.Equal(t, 3, r.Calls, day)
		assert.Equal(t, int64(150), r.OutputTokens, day)
		assert.Equal(t, int64(6000), r.CacheWriteTokens, day)
		assert.InDelta(t, want, r.CostUSD, 1e-9, day)
		assert.InDelta(t, r.CostUSD, rowCategories(r), 1e-9, "%s: the categories sum to the day's cost", day)
		assert.Positive(t, r.CostTooling, day)
		assert.Equal(t, 3, r.Sig.Calls, day)
		assert.InDelta(t, want, r.Sig.Cost, 1e-9, day)
		assert.Equal(t, int64(150), r.Sig.OutputTokens, day)
		assert.Equal(t, now.UTC().Format(time.RFC3339), r.WrittenAt)
	}
	snaps, err := al.DiskSnapshots(wb)
	require.NoError(t, err)
	assert.Equal(t, []agentlogdb.DiskSnapshot{{Day: "2026-10-10", InstructionsBytes: 8, InstructionsLines: 2}}, snaps)

	res, err = RollupDaily(context.Background(), al, wb, folder, now.Add(time.Hour), rollupZone, 0)
	require.NoError(t, err)
	assert.Equal(t, RollupResult{}, res, "nothing differs")
}

// Final review I1: a day that fails is skipped for the pass, not the end of
// it: the later days and the disk snapshot are still written, the error
// names the day, and the next pass retries it.
func TestRollupDaily_FailedDaySkippedAndRetried(t *testing.T) {
	al := rollupDB(t)
	const wb = 1
	days := []string{"2026-10-01", "2026-10-02", "2026-10-03"}
	for _, day := range days {
		putRollupSession(t, al, wb, "s"+day, 0.2, local(day, 12, 0))
	}
	folder := t.TempDir()
	now := local("2026-10-04", 12, 0)
	written := map[string]int{}
	poisoned := true
	r := testRoller(al)
	r.upsert = func(rows []agentlogdb.DailyRow) error {
		if poisoned && rows[0].Day == "2026-10-02" {
			return errors.New("poisoned")
		}
		written[rows[0].Day]++
		return al.UpsertDaily(rows)
	}

	res, err := r.run(context.Background(), wb, folder, now, rollupZone, 0)
	require.ErrorContains(t, err, "2026-10-02: poisoned")
	assert.Equal(t, RollupResult{DaysWritten: 2, DaysFailed: 1, Pending: true}, res)
	rows := dailyRows(t, al)
	assert.Contains(t, rows, "2026-10-03", "the day after the failed one is written")
	assert.NotContains(t, rows, "2026-10-02")
	snaps, err := al.DiskSnapshots(wb)
	require.NoError(t, err)
	assert.Len(t, snaps, 1, "the disk snapshot still runs")

	res, err = r.run(context.Background(), wb, folder, now, rollupZone, 0)
	require.ErrorContains(t, err, "poisoned", "a failure that persists fails every pass")
	assert.Equal(t, RollupResult{DaysFailed: 1, Pending: true}, res, "only the failed day is retried")

	poisoned = false
	res, err = r.run(context.Background(), wb, folder, now, rollupZone, 0)
	require.NoError(t, err)
	assert.Equal(t, RollupResult{DaysWritten: 1}, res)
	assert.Len(t, dailyRows(t, al), 3)
	for _, day := range days {
		assert.Equal(t, 1, written[day], "%s written once", day)
	}
}

// Codex final P1: a replay that moves a day's only calls to another day
// leaves the old day's row with no call behind it; the next pass rewrites
// it as a zero row (kept, not deleted) so History does not count the calls
// twice, and the zero signature settles it.
func TestRollupDaily_MovedCallsZeroTheirOldDay(t *testing.T) {
	al := rollupDB(t)
	const wb = 1
	putRollupSession(t, al, wb, "a", 0.2, local("2026-10-01", 12, 0))
	putRollupSession(t, al, wb, "b", 0.3, local("2026-10-02", 12, 0))
	now := local("2026-10-05", 9, 0)
	_, err := RollupDaily(context.Background(), al, wb, "", now, rollupZone, 0)
	require.NoError(t, err)
	require.Equal(t, 1, dailyRows(t, al)["2026-10-02"].Calls)

	// The replay: b's call is re-stamped onto 2026-10-03.
	_, err = al.Exec(`UPDATE agent_log_events SET ts = ? WHERE session_uuid = 'b'`, local("2026-10-03", 12, 0).UTC().Format(tsLayout))
	require.NoError(t, err)
	_, err = RollupDaily(context.Background(), al, wb, "", now.Add(time.Hour), rollupZone, 0)
	require.NoError(t, err)
	rows := dailyRows(t, al)
	require.Contains(t, rows, "2026-10-02", "the old day's row is kept")
	assert.Zero(t, rows["2026-10-02"].Calls)
	assert.Zero(t, rows["2026-10-02"].CostUSD)
	assert.Equal(t, agentlogdb.Signature{}, rows["2026-10-02"].Sig)
	assert.Equal(t, 1, rows["2026-10-03"].Calls)
	assert.InDelta(t, 0.3, rows["2026-10-03"].CostUSD, 1e-9)
	calls := 0
	for _, r := range rows {
		calls += r.Calls
	}
	assert.Equal(t, 2, calls, "every call counted once")

	res, err := RollupDaily(context.Background(), al, wb, "", now.Add(2*time.Hour), rollupZone, 0)
	require.NoError(t, err)
	assert.Equal(t, RollupResult{}, res, "the zero row is settled")
}

// A stored day before the workbench's oldest day with a call is left as it
// is: its events may be gone, and its row is the only record.
func TestRollupDaily_KeepsDaysBeforeTheOldestCall(t *testing.T) {
	al := rollupDB(t)
	const wb = 1
	putRollupSession(t, al, wb, "a", 0.2, local("2026-10-03", 12, 0))
	old := agentlogdb.DailyRow{ProjectID: wb, Day: "2026-09-01", Agent: "claude", Calls: 4, CostUSD: 1, CostWork: 1,
		Sig: agentlogdb.Signature{Calls: 4, Cost: 1}, WrittenAt: "w"}
	require.NoError(t, al.UpsertDaily([]agentlogdb.DailyRow{old}))
	_, err := RollupDaily(context.Background(), al, wb, "", local("2026-10-05", 9, 0), rollupZone, 0)
	require.NoError(t, err)
	assert.Equal(t, old, dailyRows(t, al)["2026-09-01"])
}

// Codex final P2: a reparse under a new parser version that keeps the tokens
// but changes an attribution input (here a baseline part) rewrites the day's
// category split, once the file has been re-read past the day's calls.
func TestRollupDaily_ReparseRewritesCategorySplit(t *testing.T) {
	al := rollupDB(t)
	const wb = 1
	putRollupSession(t, al, wb, "a", 0.2, local("2026-10-01", 12, 0), local("2026-10-01", 12, 1))
	now := local("2026-10-03", 9, 0)
	_, err := RollupDaily(context.Background(), al, wb, "", now, rollupZone, 0)
	require.NoError(t, err)
	before := dailyRows(t, al)["2026-10-01"]

	// The reparse has re-read the first call (offset 1) but not the second
	// (offset 3), and raised the instructions part.
	_, err = al.Exec(`UPDATE agent_log_files SET parser_version = 4, read_offset = 2 WHERE path = '/x/a.jsonl'`)
	require.NoError(t, err)
	_, err = al.Exec(`UPDATE agent_log_context_parts SET bytes = 12000 WHERE session_uuid = 'a' AND part = 'instructions'`)
	require.NoError(t, err)
	_, err = RollupDaily(context.Background(), al, wb, "", now.Add(time.Hour), rollupZone, 0)
	require.NoError(t, err)
	mid := dailyRows(t, al)["2026-10-01"]
	assert.NotEqual(t, before.Sig, mid.Sig, "a reparse in progress changes the signature")

	_, err = al.Exec(`UPDATE agent_log_files SET read_offset = 10 WHERE path = '/x/a.jsonl'`)
	require.NoError(t, err)
	_, err = RollupDaily(context.Background(), al, wb, "", now.Add(2*time.Hour), rollupZone, 0)
	require.NoError(t, err)
	after := dailyRows(t, al)["2026-10-01"]
	assert.Equal(t, int64(2*4), after.Sig.Parser, "both calls re-read under version 4")
	assert.Equal(t, before.Calls, after.Calls)
	assert.InDelta(t, before.CostUSD, after.CostUSD, 1e-9, "same tokens, same cost")
	assert.Greater(t, after.CostInstructions, before.CostInstructions, "the split follows the new baseline")
	assert.InDelta(t, after.CostUSD, rowCategories(after), 1e-9)

	res, err := RollupDaily(context.Background(), al, wb, "", now.Add(3*time.Hour), rollupZone, 0)
	require.NoError(t, err)
	assert.Equal(t, RollupResult{}, res, "settled once the file is re-read")
}

func TestRollupDaily_RepriceRewritesDay(t *testing.T) {
	al := rollupDB(t)
	const wb = 1
	for _, day := range []string{"2026-10-01", "2026-10-02", "2026-10-03"} {
		putRollupSession(t, al, wb, "s"+day, 0.2, local(day, 12, 0), local(day, 12, 1))
	}
	first := local("2026-10-04", 12, 0)
	_, err := RollupDaily(context.Background(), al, wb, "", first, rollupZone, 0)
	require.NoError(t, err)

	_, err = al.Exec(`UPDATE agent_log_events SET cost_usd = 0.7 WHERE key = 's2026-10-02:c1'`)
	require.NoError(t, err)
	later := first.Add(2 * time.Hour)
	res, err := RollupDaily(context.Background(), al, wb, "", later, rollupZone, 0)
	require.NoError(t, err)
	assert.Equal(t, RollupResult{DaysWritten: 1}, res)

	rows := dailyRows(t, al)
	assert.InDelta(t, 0.9, rows["2026-10-02"].CostUSD, 1e-9)
	assert.InDelta(t, 0.9, rowCategories(rows["2026-10-02"]), 1e-9)
	assert.Equal(t, later.UTC().Format(time.RFC3339), rows["2026-10-02"].WrittenAt)
	for _, day := range []string{"2026-10-01", "2026-10-03"} {
		assert.Equal(t, first.UTC().Format(time.RFC3339), rows[day].WrittenAt, "%s untouched", day)
	}
}

func TestRollupDaily_NeverWritesToday(t *testing.T) {
	al := rollupDB(t)
	const wb = 1
	now := local("2026-10-02", 1, 0)
	putRollupSession(t, al, wb, "y", 0.2, local("2026-10-01", 23, 0))
	putRollupSession(t, al, wb, "t", 0.2, local("2026-10-02", 0, 30))

	res, err := RollupDaily(context.Background(), al, wb, "", now, rollupZone, 0)
	require.NoError(t, err)
	assert.Equal(t, RollupResult{DaysWritten: 1}, res)
	rows := dailyRows(t, al)
	require.Len(t, rows, 1)
	assert.Contains(t, rows, "2026-10-01")

	res, err = RollupDaily(context.Background(), al, wb, "", now.Add(time.Hour), rollupZone, 0)
	require.NoError(t, err)
	assert.Equal(t, RollupResult{}, res, "a restart later today writes nothing")
}

func TestRollupDaily_BackfillIsBounded(t *testing.T) {
	al := rollupDB(t)
	const wb = 1
	first := local("2026-08-01", 12, 0)
	for i := range 40 {
		putRollupSession(t, al, wb, fmt.Sprintf("s%02d", i), 0.1, first.AddDate(0, 0, i))
	}
	now := first.AddDate(0, 0, 40)
	for pass, want := range []RollupResult{{DaysWritten: 14, Pending: true}, {DaysWritten: 14, Pending: true}, {DaysWritten: 12}} {
		res, err := RollupDaily(context.Background(), al, wb, "", now, rollupZone, 0)
		require.NoError(t, err)
		assert.Equal(t, want, res, "pass %d", pass+1)
		if pass == 0 {
			rows := dailyRows(t, al)
			for i := range 14 {
				assert.Contains(t, rows, first.AddDate(0, 0, i).Format(time.DateOnly), "pass 1 writes the oldest 14 days")
			}
			assert.Len(t, rows, 14)
		}
	}
	assert.Len(t, dailyRows(t, al), 40)
}

func TestRollupDaily_StopsOnBudget(t *testing.T) {
	al := rollupDB(t)
	const wb = 1
	for _, day := range []string{"2026-10-01", "2026-10-02", "2026-10-03"} {
		putRollupSession(t, al, wb, "s"+day, 0.2, local(day, 12, 0))
	}
	clock := local("2026-10-04", 12, 0)
	r := testRoller(al)
	r.clock = func() time.Time {
		clock = clock.Add(time.Second) // every reading is one second later
		return clock
	}
	res, err := r.run(context.Background(), wb, "", local("2026-10-04", 12, 0), rollupZone, time.Second)
	require.NoError(t, err)
	assert.Equal(t, RollupResult{DaysWritten: 1, Pending: true}, res)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err = RollupDaily(ctx, al, wb, "", local("2026-10-04", 12, 0), rollupZone, 0)
	require.NoError(t, err)
	assert.Equal(t, RollupResult{Pending: true}, res, "a cancelled ctx writes nothing")
}

// Review Focus 1: a session that crosses midnight splits its calls by ts and
// counts on the day it started.
func TestRollupDaily_SessionAcrossMidnight(t *testing.T) {
	al := rollupDB(t)
	const wb = 1
	putRollupSession(t, al, wb, "late", 0.3, local("2026-10-01", 23, 30), local("2026-10-01", 23, 50), local("2026-10-02", 0, 20))

	res, err := RollupDaily(context.Background(), al, wb, "", local("2026-10-03", 9, 0), rollupZone, 0)
	require.NoError(t, err)
	assert.Equal(t, 2, res.DaysWritten)
	rows := dailyRows(t, al)
	d1, d2 := rows["2026-10-01"], rows["2026-10-02"]
	assert.Equal(t, 1, d1.Sessions)
	assert.Equal(t, 2, d1.Calls)
	assert.InDelta(t, 0.6, d1.CostUSD, 1e-9)
	assert.Equal(t, 0, d2.Sessions, "the session counts on its start day")
	assert.Equal(t, 1, d2.Calls)
	assert.InDelta(t, 0.3, d2.CostUSD, 1e-9)
	for _, r := range []agentlogdb.DailyRow{d1, d2} {
		assert.InDelta(t, r.CostUSD, rowCategories(r), 1e-9, r.Day)
	}
	assert.Zero(t, d2.CostNotMeasured, "the day-2 call keeps the session's measured composition")
}

// testRoller is RollupDaily's roller, for tests to replace a seam.
func testRoller(al *agentlogdb.DB) roller {
	return roller{al: al, upsert: al.UpsertDaily, clock: time.Now, sessions: al.AgentDaySessions, spend: Spend}
}

// Codex review #3: a session that starts before midnight and makes its
// first call after it counts on the day of that call, once.
func TestRollupDaily_SessionCountsOnItsFirstCallDay(t *testing.T) {
	al := rollupDB(t)
	const wb = 1
	putRollupSession(t, al, wb, "late", 0.3, local("2026-10-02", 0, 10))
	_, err := al.Exec(`UPDATE agent_log_sessions SET started_at = ? WHERE session_uuid = 'late'`,
		local("2026-10-01", 23, 50).UTC().Format(tsLayout))
	require.NoError(t, err)

	_, err = RollupDaily(context.Background(), al, wb, "", local("2026-10-03", 9, 0), rollupZone, 0)
	require.NoError(t, err)
	rows := dailyRows(t, al)
	require.Contains(t, rows, "2026-10-02")
	assert.Equal(t, 1, rows["2026-10-02"].Sessions)
	total := 0
	for _, r := range rows {
		total += r.Sessions
	}
	assert.Equal(t, 1, total)
}

// Codex review #4: a reparse that changes a day's tokens but not its calls
// or cost re-rolls that day.
func TestRollupDaily_TokenChangeRewritesDay(t *testing.T) {
	al := rollupDB(t)
	const wb = 1
	putRollupSession(t, al, wb, "a", 0.2, local("2026-10-01", 12, 0))
	first := local("2026-10-02", 12, 0)
	_, err := RollupDaily(context.Background(), al, wb, "", first, rollupZone, 0)
	require.NoError(t, err)

	_, err = al.Exec(`UPDATE agent_log_events SET output_tokens = 99 WHERE key = 'a:c0'`)
	require.NoError(t, err)
	res, err := RollupDaily(context.Background(), al, wb, "", first.Add(time.Hour), rollupZone, 0)
	require.NoError(t, err)
	assert.Equal(t, RollupResult{DaysWritten: 1}, res)
	assert.Equal(t, int64(99), dailyRows(t, al)["2026-10-01"].OutputTokens)
}

// Codex review #5: a call stored as "+00:00" at the day's first instant is
// rolled up on that day and settles it.
func TestRollupDaily_OffsetSpelledTsAtDayEdge(t *testing.T) {
	al := rollupDB(t)
	const wb = 1
	putRollupSession(t, al, wb, "edge", 0.2, time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC))
	_, err := al.Exec(`UPDATE agent_log_events SET ts = '2026-10-02T00:00:00+00:00' WHERE session_uuid = 'edge'`)
	require.NoError(t, err)

	now := time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)
	res, err := RollupDaily(context.Background(), al, wb, "", now, time.UTC, 0)
	require.NoError(t, err)
	assert.Equal(t, RollupResult{DaysWritten: 1}, res)
	assert.Equal(t, 1, dailyRows(t, al)["2026-10-02"].Calls)
	res, err = RollupDaily(context.Background(), al, wb, "", now.Add(time.Hour), time.UTC, 0)
	require.NoError(t, err)
	assert.Equal(t, RollupResult{}, res, "the day is settled")
}

// Codex review #6: the reads of the days after the first stop at the
// budget's deadline; the first day is always computed.
func TestRollupDaily_LaterReadsStopAtDeadline(t *testing.T) {
	al := rollupDB(t)
	const wb = 1
	for _, day := range []string{"2026-10-01", "2026-10-02", "2026-10-03"} {
		putRollupSession(t, al, wb, "s"+day, 0.2, local(day, 12, 0))
	}
	r := testRoller(al)
	fixed := local("2026-10-04", 12, 0)
	r.clock = func() time.Time { return fixed } // a past instant: the deadline has passed at the start
	var reads int
	r.sessions = func(ctx context.Context, pid int64, from, to time.Time) ([]agentlogdb.AgentReportSession, error) {
		reads++
		return al.AgentDaySessions(ctx, pid, from, to)
	}
	res, err := r.run(context.Background(), wb, "", fixed, rollupZone, time.Hour)
	require.NoError(t, err)
	assert.Equal(t, RollupResult{DaysWritten: 1, Pending: true}, res)
	assert.Equal(t, 1, reads)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reads = 0
	res, err = r.run(ctx, wb, "", fixed, rollupZone, 0)
	require.NoError(t, err, "a ctx that ended before the signature scan is no error")
	assert.Equal(t, RollupResult{Pending: true}, res)
	assert.Zero(t, reads)
	assert.Len(t, dailyRows(t, al), 1)
}

// Review Minor 1: a day whose walk finds no call is stored as a settled
// marker, not counted as written and not recomputed every pass.
func TestRollupDaily_EmptyDaysSettle(t *testing.T) {
	al := rollupDB(t)
	const wb = 1
	first := local("2026-08-01", 12, 0)
	for i := range 20 {
		putRollupSession(t, al, wb, fmt.Sprintf("s%02d", i), 0.1, first.AddDate(0, 0, i))
	}
	r := testRoller(al)
	r.sessions = func(context.Context, int64, time.Time, time.Time) ([]agentlogdb.AgentReportSession, error) {
		return nil, nil // the walk sees no call on any day
	}
	now := first.AddDate(0, 0, 20)
	for pass, want := range []RollupResult{{Pending: true}, {}, {}} {
		res, err := r.run(context.Background(), wb, "", now, rollupZone, 0)
		require.NoError(t, err)
		assert.Equal(t, want, res, "pass %d", pass+1)
	}
	rows := dailyRows(t, al)
	assert.Len(t, rows, 20)
	for _, row := range rows {
		assert.Zero(t, row.Calls)
		assert.Zero(t, row.CostUSD)
	}
}

// Review Minor 5: calls without a spend bucket fail the day instead of
// storing a cost the categories do not add up to.
func TestRollupDaily_CostInvariantEnforced(t *testing.T) {
	al := rollupDB(t)
	const wb = 1
	putRollupSession(t, al, wb, "a", 0.2, local("2026-10-01", 12, 0))
	r := testRoller(al)
	r.spend = func([]agentlogdb.AgentReportSession, map[string][]agentlogdb.AgentReportEvent,
		[]agentlogdb.AgentContextPart, []agentlogdb.AgentSkillListed, func(string) string) map[string]*DaySpend {
		return map[string]*DaySpend{}
	}
	res, err := r.run(context.Background(), wb, "", local("2026-10-02", 12, 0), rollupZone, 0)
	require.ErrorContains(t, err, "no spend bucket")
	assert.True(t, res.Pending)
	assert.Empty(t, dailyRows(t, al))
}

// Codex review round 2 #5: an earlier call imported late moves a session's
// first-call day; both days are re-rolled, so the session moves with it.
func TestRollupDaily_FirstCallDayMoveRerollsBothDays(t *testing.T) {
	al := rollupDB(t)
	const wb = 1
	putRollupSession(t, al, wb, "s", 0.2, local("2026-10-02", 12, 0))
	now := local("2026-10-04", 9, 0)
	_, err := RollupDaily(context.Background(), al, wb, "", now, rollupZone, 0)
	require.NoError(t, err)
	require.Equal(t, 1, dailyRows(t, al)["2026-10-02"].Sessions)

	// The late import: the same session made a call the day before.
	_, err = al.ApplyAgentLogBatch(agentlogdb.AgentLogBatch{
		File:         agentlogdb.AgentLogFile{Path: "/x/s-part.jsonl", Agent: "claude", ReadOffset: 10, ParserVersion: 3},
		ExpectOffset: -1,
		Events: []agentlogdb.AgentLogEvent{{SessionUUID: "s", Key: "s:early", Kind: "api_call",
			TS: local("2026-10-01", 12, 0).UTC().Format(tsLayout), Name: "claude-opus-5-5", InputTokens: 10, OutputTokens: 5,
			CostUSD: 0.1, SrcPath: "/x/s-part.jsonl"}},
	})
	require.NoError(t, err)
	_, err = RollupDaily(context.Background(), al, wb, "", now.Add(time.Hour), rollupZone, 0)
	require.NoError(t, err)
	rows := dailyRows(t, al)
	assert.Equal(t, 1, rows["2026-10-01"].Sessions)
	assert.Equal(t, 0, rows["2026-10-02"].Sessions, "the old first-call day drops the session")
}

// Final review round 2 (codex #2): the zero row of a day whose calls moved
// is written only after every other day of the pass was: while the calls'
// new day is not stored (a write failed, or the pass stopped early), the
// old row keeps counting them.
func TestRollupDaily_MovedDayZeroedOnlyAfterItsNewDay(t *testing.T) {
	al := rollupDB(t)
	const wb = 1
	putRollupSession(t, al, wb, "a", 0.2, local("2026-10-01", 12, 0))
	putRollupSession(t, al, wb, "b", 0.3, local("2026-10-02", 12, 0))
	now := local("2026-10-06", 9, 0)
	_, err := RollupDaily(context.Background(), al, wb, "", now, rollupZone, 0)
	require.NoError(t, err)
	// b's call moves to 10-04; a new session lands on 10-03, before it.
	_, err = al.Exec(`UPDATE agent_log_events SET ts = ? WHERE session_uuid = 'b'`, local("2026-10-04", 12, 0).UTC().Format(tsLayout))
	require.NoError(t, err)
	putRollupSession(t, al, wb, "c", 0.1, local("2026-10-03", 12, 0))

	// The destination's write fails.
	r := testRoller(al)
	r.upsert = func(rows []agentlogdb.DailyRow) error {
		if rows[0].Day == "2026-10-04" {
			return errors.New("destination down")
		}
		return al.UpsertDaily(rows)
	}
	res, err := r.run(context.Background(), wb, "", now.Add(time.Hour), rollupZone, 0)
	require.ErrorContains(t, err, "destination down")
	assert.Equal(t, RollupResult{DaysWritten: 1, DaysFailed: 1, Pending: true}, res)
	assert.Equal(t, 1, dailyRows(t, al)["2026-10-02"].Calls, "the old row still counts the call")

	// The budget runs out after 10-03, before the destination.
	r = testRoller(al)
	start := time.Now()
	ticks := 0
	r.clock = func() time.Time { ticks++; return start.Add(time.Duration(ticks-1) * time.Hour) }
	_, err = al.Exec(`DELETE FROM agent_log_daily WHERE day = '2026-10-03'`) // so the pass has two days again
	require.NoError(t, err)
	res, err = r.run(context.Background(), wb, "", now.Add(2*time.Hour), rollupZone, time.Minute)
	require.NoError(t, err)
	assert.Equal(t, RollupResult{DaysWritten: 1, Pending: true}, res)
	rows := dailyRows(t, al)
	assert.Equal(t, 1, rows["2026-10-02"].Calls, "the old row still counts the call")
	assert.NotContains(t, rows, "2026-10-04")

	res, err = RollupDaily(context.Background(), al, wb, "", now.Add(3*time.Hour), rollupZone, 0)
	require.NoError(t, err)
	assert.Equal(t, RollupResult{DaysWritten: 1}, res)
	rows = dailyRows(t, al)
	assert.Zero(t, rows["2026-10-02"].Calls, "zeroed once the new day is stored")
	assert.Equal(t, 1, rows["2026-10-04"].Calls)
}

// Final review round 2 (codex #3): a tool result paired by a later scan (no
// parser bump) changes the growth split of the call after it; the day's
// signature carries the result sizes, so the next pass rewrites the day.
func TestRollupDaily_LateToolResultRewritesDay(t *testing.T) {
	al := rollupDB(t)
	const wb = 1
	putRollupSession(t, al, wb, "a", 0.2, local("2026-10-01", 12, 0), local("2026-10-01", 12, 1))
	wbID := int64(wb)
	_, err := al.ApplyAgentLogBatch(agentlogdb.AgentLogBatch{
		File: agentlogdb.AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 10, ParserVersion: 3}, ExpectOffset: 10,
		Sessions: []agentlogdb.AgentLogSession{{SessionUUID: "a", Agent: "claude", ProjectID: &wbID, FolderPath: "/w", HomeCWD: "/w",
			SourcePath: "/x/a.jsonl"}},
		Events: []agentlogdb.AgentLogEvent{{SessionUUID: "a", Key: "tool:t1", Kind: "tool", Name: "Bash", Outcome: "pending",
			TS: local("2026-10-01", 12, 0).Add(30 * time.Second).UTC().Format(tsLayout), SrcPath: "/x/a.jsonl", SrcOffset: 1}},
	})
	require.NoError(t, err)
	now := local("2026-10-03", 9, 0)
	_, err = RollupDaily(context.Background(), al, wb, "", now, rollupZone, 0)
	require.NoError(t, err)
	before := dailyRows(t, al)["2026-10-01"]
	assert.Zero(t, before.Sig.Results, "a pending result is not measured")

	size := int64(4000)
	_, err = al.ApplyAgentLogBatch(agentlogdb.AgentLogBatch{
		File: agentlogdb.AgentLogFile{Path: "/x/a.jsonl", Agent: "claude", ReadOffset: 12, ParserVersion: 3}, ExpectOffset: 10,
		ToolResults: []agentlogdb.AgentToolResult{{ToolUseID: "t1", Outcome: "ok", ResultBytes: &size,
			TS: local("2026-10-01", 12, 0).Add(40 * time.Second).UTC().Format(tsLayout)}},
	})
	require.NoError(t, err)
	_, err = RollupDaily(context.Background(), al, wb, "", now.Add(time.Hour), rollupZone, 0)
	require.NoError(t, err)
	after := dailyRows(t, al)["2026-10-01"]
	assert.Equal(t, size+1, after.Sig.Results)
	assert.NotEqual(t, before.WrittenAt, after.WrittenAt, "the day is rewritten")
	assert.InDelta(t, before.CostUSD, after.CostUSD, 1e-9)
	assert.InDelta(t, after.CostUSD, rowCategories(after), 1e-9)

	res, err := RollupDaily(context.Background(), al, wb, "", now.Add(2*time.Hour), rollupZone, 0)
	require.NoError(t, err)
	assert.Equal(t, RollupResult{}, res)
}
