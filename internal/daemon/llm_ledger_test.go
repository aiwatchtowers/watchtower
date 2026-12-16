package daemon

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/llmusage"
)

// llmLedgerDaemon is a daemon of workspace ws under the current HOME.
func llmLedgerDaemon(t *testing.T, ws string) (*Daemon, *db.DB) {
	t.Helper()
	cfg := &config.Config{ActiveWorkspace: ws}
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	database := db.OpenTestDB(t)
	d := New(cfg)
	d.SetLogger(log.New(&testLogWriter{t}, "", 0))
	d.SetDB(database)
	return d, database
}

type testLogWriter struct{ t *testing.T }

func (w *testLogWriter) Write(p []byte) (int, error) { w.t.Log(string(p)); return len(p), nil }

func writeSpool(t *testing.T, path string, at time.Time, ids ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	defer f.Close()
	for _, id := range ids {
		line, err := json.Marshal(llmusage.Call{CallID: id, At: at.UTC().Format(time.RFC3339),
			Surface: "watchtower", Purpose: "probe", Process: "cli:ai models", Model: "m", OK: true})
		require.NoError(t, err)
		_, err = f.Write(append(line, '\n'))
		require.NoError(t, err)
	}
}

func ledgerIDs(t *testing.T, database *db.DB) []string {
	t.Helper()
	rows, err := database.Query(`SELECT call_id FROM llm_calls ORDER BY call_id`)
	require.NoError(t, err)
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		require.NoError(t, rows.Scan(&id))
		ids = append(ids, id)
	}
	require.NoError(t, rows.Err())
	return ids
}

func setupSpoolPath(t *testing.T) string {
	t.Helper()
	root, err := config.DataRoot()
	require.NoError(t, err)
	return llmusage.SpoolPath(root)
}

func TestPhaseLLMLedgerImportsBothSpools(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, database := llmLedgerDaemon(t, "ws")
	now := time.Now()
	wsSpool := llmusage.SpoolPath(d.config.WorkspaceDir())
	writeSpool(t, wsSpool, now, "w1", "w2")
	writeSpool(t, setupSpoolPath(t), now, "s1")

	d.phaseLLMLedger(context.Background())

	assert.Equal(t, []string{"s1", "w1", "w2"}, ledgerIDs(t, database))
	assert.NoFileExists(t, wsSpool)
	assert.NoFileExists(t, wsSpool+llmusage.ImportingSuffix)
	assert.NoFileExists(t, setupSpoolPath(t))

	// A later cycle with nothing spooled changes nothing.
	d.phaseLLMLedger(context.Background())
	assert.Len(t, ledgerIDs(t, database), 3)
}

func TestPhaseLLMLedgerSetupSpoolClaimedOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	a, dbA := llmLedgerDaemon(t, "ws-a")
	b, dbB := llmLedgerDaemon(t, "ws-b")
	writeSpool(t, setupSpoolPath(t), time.Now(), "s1", "s2", "s3")

	a.phaseLLMLedger(context.Background())
	b.phaseLLMLedger(context.Background())

	assert.Equal(t, []string{"s1", "s2", "s3"}, ledgerIDs(t, dbA))
	assert.Empty(t, ledgerIDs(t, dbB), "the second workspace finds no setup spool")
	assert.NoFileExists(t, setupSpoolPath(t))

	// A line spooled after the claim goes to whichever daemon runs next.
	writeSpool(t, setupSpoolPath(t), time.Now(), "s4")
	b.phaseLLMLedger(context.Background())
	a.phaseLLMLedger(context.Background())
	assert.Equal(t, []string{"s4"}, ledgerIDs(t, dbB))
	assert.Len(t, ledgerIDs(t, dbA), 3)
}

func TestPhaseLLMLedgerPrunesDaily(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, database := llmLedgerDaemon(t, "ws")
	old := time.Now().Add(-91 * 24 * time.Hour)
	require.NoError(t, database.InsertLLMCalls([]llmusage.Call{
		{CallID: "old1", At: old.UTC().Format(time.RFC3339), Surface: "watchtower", OK: true},
		{CallID: "new1", At: time.Now().UTC().Format(time.RFC3339), Surface: "watchtower", OK: true},
	}))

	d.phaseLLMLedger(context.Background())
	assert.Equal(t, []string{"new1"}, ledgerIDs(t, database))

	// Within a day of the last prune, an old row stays.
	require.NoError(t, database.InsertLLMCalls([]llmusage.Call{
		{CallID: "old2", At: old.UTC().Format(time.RFC3339), Surface: "watchtower", OK: true},
	}))
	d.phaseLLMLedger(context.Background())
	assert.Equal(t, []string{"new1", "old2"}, ledgerIDs(t, database))

	d.lastLLMPrune = time.Now().Add(-25 * time.Hour)
	d.phaseLLMLedger(context.Background())
	assert.Equal(t, []string{"new1"}, ledgerIDs(t, database))
}

func TestPhaseLLMLedgerUnreadableSpoolIsNotFatal(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, database := llmLedgerDaemon(t, "ws")
	// The workspace spool's lock cannot be opened: logged, and the setup
	// spool is still imported.
	wsSpool := llmusage.SpoolPath(d.config.WorkspaceDir())
	require.NoError(t, os.MkdirAll(wsSpool+".lock", 0o700))
	writeSpool(t, setupSpoolPath(t), time.Now(), "s1")

	d.phaseLLMLedger(context.Background())
	assert.Equal(t, []string{"s1"}, ledgerIDs(t, database))
}

// llmLedgerClock pins the phase's clock and zone; set *now to move it.
func llmLedgerClock(d *Daemon, loc *time.Location, now *time.Time) {
	d.loc = loc
	d.llmNow = func() time.Time { return *now }
}

var ledgerLoc = time.FixedZone("UTC+3", 3*3600)

func ledgerCall(id string, at time.Time) llmusage.Call {
	return llmusage.Call{CallID: id, At: at.UTC().Format(time.RFC3339), Surface: "watchtower",
		Purpose: "probe", OK: true, EstCostUSD: func() *float64 { v := 0.1; return &v }()}
}

func dailyDays(t *testing.T, database *db.DB) []string {
	t.Helper()
	rows, err := database.LLMDaily("2000-01-01", "2099-12-31", nil)
	require.NoError(t, err)
	var days []string
	for _, r := range rows {
		days = append(days, r.Day)
	}
	return days
}

// F4: the rollup fails, so the prune is skipped and no ledger day is lost.
func TestPhaseLLMLedger_RollupFailureSkipsPrune(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, database := llmLedgerDaemon(t, "ws")
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, ledgerLoc)
	llmLedgerClock(d, ledgerLoc, &now)
	require.NoError(t, database.InsertLLMCalls([]llmusage.Call{
		ledgerCall("old", now.AddDate(0, 0, -95)),
		ledgerCall("mid", now.AddDate(0, 0, -30)),
	}))
	_, err := database.Exec(`DROP TABLE llm_daily`)
	require.NoError(t, err)

	d.phaseLLMLedger(context.Background())

	assert.Equal(t, []string{"mid", "old"}, ledgerIDs(t, database), "no row pruned")
	assert.True(t, d.lastLLMPrune.IsZero(), "the prune timer is not started")
	assert.Empty(t, d.llmRolledDay)
}

// The rollup runs on its own day clock: the first cycle after midnight writes
// yesterday although the prune's 24 h timer has not expired.
func TestPhaseLLMLedger_RollsUpAfterMidnight(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, database := llmLedgerDaemon(t, "ws")
	now := time.Date(2026, 12, 15, 23, 0, 0, 0, ledgerLoc)
	llmLedgerClock(d, ledgerLoc, &now)
	require.NoError(t, database.InsertLLMCalls([]llmusage.Call{
		ledgerCall("today", time.Date(2026, 12, 15, 10, 0, 0, 0, ledgerLoc)),
	}))

	d.phaseLLMLedger(context.Background())
	assert.Empty(t, dailyDays(t, database), "today is never written")
	pruned := d.lastLLMPrune
	assert.Equal(t, now, pruned)

	now = time.Date(2026, 12, 16, 0, 5, 0, 0, ledgerLoc)
	d.phaseLLMLedger(context.Background())
	assert.Equal(t, []string{"2026-12-15"}, dailyDays(t, database))
	assert.Equal(t, pruned, d.lastLLMPrune, "the prune timer has not expired")
	assert.Equal(t, "2026-12-16", d.llmRolledDay)
}

// AGENTLOG-08: the prune never runs ahead of the rollup. Both days are rolled
// in the cycle — the 95-day-old one too, though it is past the 89-day cutoff
// (a ledger older than the window, as on the first run after the upgrade) —
// and only then does the prune delete the 95-day-old call.
func TestAgentlog08_PruneWaitsForRollup(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, database := llmLedgerDaemon(t, "ws")
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, ledgerLoc)
	llmLedgerClock(d, ledgerLoc, &now)
	mid := now.AddDate(0, 0, -30)
	require.NoError(t, database.InsertLLMCalls([]llmusage.Call{
		ledgerCall("old", now.AddDate(0, 0, -95)),
		ledgerCall("mid", mid),
	}))

	d.phaseLLMLedger(context.Background())

	assert.Equal(t, []string{now.AddDate(0, 0, -95).Format("2006-01-02"), mid.Format("2006-01-02")},
		dailyDays(t, database))
	assert.Equal(t, []string{"mid"}, ledgerIDs(t, database))
}

func dailyCalls(t *testing.T, database *db.DB, day string) int {
	t.Helper()
	rows, err := database.LLMDaily(day, day, nil)
	require.NoError(t, err)
	n := 0
	for _, r := range rows {
		n += r.Calls
	}
	return n
}

// The prune always cuts at a local midnight, so the oldest day left in the
// ledger is whole and a later rollup never shrinks its stored row. In
// America/Santiago the clocks go back on 2026-04-05, so on 2026-06-01 at
// 23:30, 90 × 24 h back is 2026-03-04 00:30, half an hour into the oldest
// kept day; a restart (rollup again) and the next day's cycle must still
// find its calls whole.
func TestPhaseLLMLedger_OldestDayNotShrunk(t *testing.T) {
	loc, err := time.LoadLocation("America/Santiago")
	require.NoError(t, err)
	t.Setenv("HOME", t.TempDir())
	d, database := llmLedgerDaemon(t, "ws")
	now := time.Date(2026, 6, 1, 23, 30, 0, 0, loc)
	llmLedgerClock(d, loc, &now)
	require.NoError(t, database.InsertLLMCalls([]llmusage.Call{
		ledgerCall("mar3", time.Date(2026, 3, 3, 12, 0, 0, 0, loc)),
		ledgerCall("mar4-early", time.Date(2026, 3, 4, 0, 10, 0, 0, loc)),
		ledgerCall("mar4-noon", time.Date(2026, 3, 4, 12, 0, 0, 0, loc)),
	}))

	d.phaseLLMLedger(context.Background())
	assert.Equal(t, 1, dailyCalls(t, database, "2026-03-03"))
	assert.Equal(t, 2, dailyCalls(t, database, "2026-03-04"))
	assert.Equal(t, []string{"mar4-early", "mar4-noon"}, ledgerIDs(t, database), "cut at Mar 4 00:00")

	// A restart the same evening rolls again and prunes again.
	d.llmRolledDay, d.lastLLMPrune = "", time.Time{}
	now = time.Date(2026, 6, 1, 23, 45, 0, 0, loc)
	d.phaseLLMLedger(context.Background())
	assert.Equal(t, 2, dailyCalls(t, database, "2026-03-04"))

	// The next day's first cycle rolls the oldest day again: same totals.
	now = time.Date(2026, 6, 2, 0, 5, 0, 0, loc)
	d.phaseLLMLedger(context.Background())
	assert.Equal(t, "2026-06-02", d.llmRolledDay)
	assert.Equal(t, 2, dailyCalls(t, database, "2026-03-04"))
	assert.Equal(t, 1, dailyCalls(t, database, "2026-03-03"))
}

// One call whose time does not parse does not stop the rollup, so the prune
// still runs.
func TestPhaseLLMLedger_UnreadableTimeDoesNotBlockPrune(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, database := llmLedgerDaemon(t, "ws")
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, ledgerLoc)
	llmLedgerClock(d, ledgerLoc, &now)
	require.NoError(t, database.InsertLLMCalls([]llmusage.Call{
		ledgerCall("old", now.AddDate(0, 0, -95)),
		ledgerCall("mid", now.AddDate(0, 0, -30)),
		{CallID: "bad", At: "2026-12-15 09:00", Surface: "watchtower", OK: true},
	}))

	d.phaseLLMLedger(context.Background())

	assert.Equal(t, "2026-12-16", d.llmRolledDay)
	assert.Equal(t, now, d.lastLLMPrune)
	assert.Equal(t, []string{"bad", "mid"}, ledgerIDs(t, database))
	assert.Len(t, dailyDays(t, database), 2)
}
