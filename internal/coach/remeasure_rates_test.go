package coach

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/agentreport"
	"watchtower/internal/db"
)

// ratesFixture: six Claude sessions and six Codex ones in a workbench, each
// with one call refused by a rule at from. The old rate of denied over them
// was per 12 sessions, the new one is per Claude's 6 (Codex's log stores no
// denials).
func ratesFixture(t *testing.T, from time.Time) (dbs, int64) {
	t.Helper()
	d := openDBs(t)
	wb, _ := d.workbench(t, "a", 0)
	for i := range 6 {
		d.toolRunsWith(t, "claude", wb, fmt.Sprintf("cl%d", i), from, 0, 4, "git push")
		d.toolRunsWith(t, "codex", wb, fmt.Sprintf("cx%d", i), from, 0, 4, "")
	}
	return d, wb
}

// acceptedRate stores a proposal accepted at applyNow with an old baseline.
func acceptedRate(t *testing.T, d dbs, wb int64, dest, signal, arg, after string, baseline *float64, n int) int64 {
	t.Helper()
	if dest == DestClaudeMDUser {
		wb = 0
	}
	id := propose(t, d, db.CoachProposal{Destination: dest, WorkbenchID: wb, Signal: signal, SignalArg: arg, AfterText: after})
	require.NoError(t, d.MarkCoachAccepted(id, after, "", "", db.CoachBaseline{Value: baseline, N: n}, applyNow))
	return id
}

func requireBaseline(t *testing.T, d dbs, id int64, want *float64, n int) {
	t.Helper()
	p := proposal(t, d, id)
	if want == nil {
		assert.Nil(t, p.Baseline)
	} else if assert.NotNil(t, p.Baseline) {
		assert.InDelta(t, *want, *p.Baseline, 1e-9)
	}
	assert.Equal(t, n, p.BaselineN)
}

func ratesDone(t *testing.T, d dbs) bool {
	t.Helper()
	done, err := d.CoachBaselinesMeasuredDone()
	require.NoError(t, err)
	return done
}

func TestRemeasureMeasuredRates(t *testing.T) {
	d, wb := ratesFixture(t, t0)
	denied := acceptedRate(t, d, wb, DestSession, agentreport.SignalDenied, "", "a", fl(0.5), 12)
	verb := acceptedRate(t, d, wb, DestProcedure, agentreport.SignalDenied, "git", "b", fl(0.5), 12)
	compact := acceptedRate(t, d, wb, DestSession, agentreport.SignalCompactions, "", "c", fl(0.25), 12)
	// Not touched: another signal, a text of Claude Code alone, no baseline, a verdict.
	runs := acceptedRate(t, d, wb, DestSession, agentreport.SignalRepeatRuns, "", "d", fl(0.5), 12)
	own := acceptedRate(t, d, wb, DestClaudeMDUser, agentreport.SignalDenied, "", "e", fl(0.7), 6)
	none := acceptedRate(t, d, wb, DestSession, agentreport.SignalDenied, "", "f", nil, 0)
	judged := acceptedRate(t, d, wb, DestSession, agentreport.SignalDenied, "", "g", fl(0.5), 12)
	require.NoError(t, d.SetCoachVerdict(judged, "works", fl(0.1), nil, applyNow.Add(15*24*time.Hour)))

	n, err := RemeasureMeasuredRates(d.DB, d.al)
	require.NoError(t, err)
	assert.Equal(t, 3, n)
	requireBaseline(t, d, denied, fl(1), 6)
	requireBaseline(t, d, verb, fl(1), 6)
	requireBaseline(t, d, compact, fl(0), 6)
	requireBaseline(t, d, runs, fl(0.5), 12)
	requireBaseline(t, d, own, fl(0.7), 6)
	requireBaseline(t, d, none, nil, 0)
	requireBaseline(t, d, judged, fl(0.5), 12)
	assert.True(t, ratesDone(t, d))

	// A second start does nothing, a row that looks old included.
	late := acceptedRate(t, d, wb, DestSession, agentreport.SignalDenied, "", "h", fl(0.5), 12)
	n, err = RemeasureMeasuredRates(d.DB, d.al)
	require.NoError(t, err)
	assert.Zero(t, n)
	requireBaseline(t, d, late, fl(0.5), 12)
	requireBaseline(t, d, denied, fl(1), 6)
}

// A workbench with Claude Code's sessions only keeps the number its Accept
// stored, even where a new count over the same window would differ.
func TestRemeasureMeasuredRates_ClaudeOnlyUnchanged(t *testing.T) {
	d := openDBs(t)
	wb, _ := d.workbench(t, "a", 0)
	for i := range 6 {
		d.toolRunsWith(t, "claude", wb, fmt.Sprintf("cl%d", i), t0, 0, 4, "git push")
	}
	id := acceptedRate(t, d, wb, DestSession, agentreport.SignalDenied, "", "a", fl(0.8), 5)
	n, err := RemeasureMeasuredRates(d.DB, d.al)
	require.NoError(t, err)
	assert.Zero(t, n)
	requireBaseline(t, d, id, fl(0.8), 5)
	assert.True(t, ratesDone(t, d))
}

// The window has fewer sessions than the baseline counted: its events are
// gone, so the row has no baseline rather than one of what is left.
func TestRemeasureMeasuredRates_EventsGone(t *testing.T) {
	d, wb := ratesFixture(t, t0)
	part := acceptedRate(t, d, wb, DestSession, agentreport.SignalDenied, "", "a", fl(0.5), 14)
	n, err := RemeasureMeasuredRates(d.DB, d.al)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	requireBaseline(t, d, part, nil, 0)

	// Claude Code's sessions only are left: the missing ones may be another
	// agent's, so the old divisor is not trusted here either.
	one := openDBs(t)
	oneWB, _ := one.workbench(t, "a", 0)
	for i := range 6 {
		one.toolRunsWith(t, "claude", oneWB, fmt.Sprintf("cl%d", i), t0, 0, 4, "git push")
	}
	fewer := acceptedRate(t, one, oneWB, DestSession, agentreport.SignalDenied, "", "a", fl(0.5), 7)
	_, err = RemeasureMeasuredRates(one.DB, one.al)
	require.NoError(t, err)
	requireBaseline(t, one, fewer, nil, 0)

	all, wb2 := ratesFixture(t, applyNow.Add(time.Hour)) // nothing before the Accept
	gone := acceptedRate(t, all, wb2, DestSession, agentreport.SignalDenied, "", "a", fl(0.5), 12)
	_, err = RemeasureMeasuredRates(all.DB, all.al)
	require.NoError(t, err)
	requireBaseline(t, all, gone, nil, 0)
	_, _, err = Judge(all.DB, all.al, applyNow.Add(15*24*time.Hour))
	require.NoError(t, err)
	assert.Equal(t, "too_little_data", proposal(t, all, gone).Verdict)
}

// A crash between the measurement and the write leaves every old baseline
// and no key; the next start does the whole of it, once.
func TestRemeasureMeasuredRates_CrashPartWay(t *testing.T) {
	d, wb := ratesFixture(t, t0)
	a := acceptedRate(t, d, wb, DestSession, agentreport.SignalDenied, "", "a", fl(0.5), 12)
	b := acceptedRate(t, d, wb, DestProcedure, agentreport.SignalDenied, "", "b", fl(0.5), 12)
	crash := errors.New("crash")
	_, err := remeasureRates(d.DB, d.al, func() error { return crash })
	require.ErrorIs(t, err, crash)
	requireBaseline(t, d, a, fl(0.5), 12)
	assert.False(t, ratesDone(t, d))

	// A failure while the rows are written undoes the rows already written.
	_, err = d.Exec(`CREATE TRIGGER stop_b BEFORE UPDATE ON coach_proposals WHEN OLD.id = ` + fmt.Sprint(b) +
		` BEGIN SELECT RAISE(ABORT, 'disk'); END`)
	require.NoError(t, err)
	_, err = RemeasureMeasuredRates(d.DB, d.al)
	require.Error(t, err)
	requireBaseline(t, d, a, fl(0.5), 12)
	assert.False(t, ratesDone(t, d))
	_, err = d.Exec(`DROP TRIGGER stop_b`)
	require.NoError(t, err)

	n, err := RemeasureMeasuredRates(d.DB, d.al)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	requireBaseline(t, d, a, fl(1), 6)
	requireBaseline(t, d, b, fl(1), 6)
}

// Whoever writes between the measurement and the write wins: a verdict, a
// rollback, and a proposal accepted meanwhile, whose baseline is new already.
// Of two runs side by side the second writes nothing.
func TestRemeasureMeasuredRates_OtherWritersWin(t *testing.T) {
	d, wb := ratesFixture(t, t0)
	judged := acceptedRate(t, d, wb, DestSession, agentreport.SignalDenied, "", "a", fl(0.5), 12)
	rolled := acceptedRate(t, d, wb, DestSession, agentreport.SignalDenied, "", "b", fl(0.5), 12)
	plain := acceptedRate(t, d, wb, DestSession, agentreport.SignalDenied, "", "c", fl(0.5), 12)
	var accepted int64
	n, err := remeasureRates(d.DB, d.al, func() error {
		require.NoError(t, d.SetCoachVerdict(judged, "no_effect", fl(0.5), nil, applyNow.Add(15*24*time.Hour)))
		_, err := d.Exec(`UPDATE coach_proposals SET status = 'rolled_back' WHERE id = ?`, rolled)
		require.NoError(t, err)
		accepted = acceptedRate(t, d, wb, DestSession, agentreport.SignalDenied, "", "d", fl(2), 3)
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	requireBaseline(t, d, judged, fl(0.5), 12)
	assert.Equal(t, "no_effect", proposal(t, d, judged).Verdict)
	requireBaseline(t, d, rolled, fl(0.5), 12)
	requireBaseline(t, d, plain, fl(1), 6)
	requireBaseline(t, d, accepted, fl(2), 3)

	two, wb2 := ratesFixture(t, t0)
	id := acceptedRate(t, two, wb2, DestSession, agentreport.SignalDenied, "", "a", fl(0.5), 12)
	n, err = remeasureRates(two.DB, two.al, func() error {
		first, err := RemeasureMeasuredRates(two.DB, two.al)
		assert.Equal(t, 1, first)
		return err
	})
	require.NoError(t, err)
	assert.Zero(t, n)
	requireBaseline(t, two, id, fl(1), 6)
}

// An improvement that the old divisor hid: 1 blocked call per Claude session
// before, 0.67 after. Beside the old baseline of 0.5 the judge would say
// no_effect and file a cut; it re-measures first and says works.
func TestJudge_ReMeasuresRatesFirst(t *testing.T) {
	d, wb := ratesFixture(t, t0)
	id := acceptedRate(t, d, wb, DestSession, agentreport.SignalDenied, "", "a", fl(0.5), 12)
	for i := range 6 {
		refused := ""
		if i < 4 {
			refused = "git push"
		}
		d.toolRunsWith(t, "claude", wb, fmt.Sprintf("later%d", i), applyNow.Add(24*time.Hour), 0, 4, refused)
	}
	judged, cuts, err := Judge(d.DB, d.al, applyNow.Add(15*24*time.Hour))
	require.NoError(t, err)
	assert.Equal(t, 1, judged)
	assert.Zero(t, cuts)
	assert.Equal(t, "works", proposal(t, d, id).Verdict)
	assert.True(t, ratesDone(t, d))
}

// No agent log, or one whose rows are still in watchtower.db: nothing is
// measured and the key stays unwritten for the next start.
func TestRemeasureMeasuredRates_WaitsForTheAgentLog(t *testing.T) {
	d, wb := ratesFixture(t, t0)
	id := acceptedRate(t, d, wb, DestSession, agentreport.SignalDenied, "", "a", fl(0.5), 12)
	unmoved, err := agentlogdb.Open(filepath.Join(t.TempDir(), "agentlog.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = unmoved.Close() })
	for _, al := range []*agentlogdb.DB{nil, unmoved} {
		n, err := RemeasureMeasuredRates(d.DB, al)
		require.NoError(t, err)
		assert.Zero(t, n)
		requireBaseline(t, d, id, fl(0.5), 12)
		assert.False(t, ratesDone(t, d))
	}
	// The first re-measure is done, this one is not: the judge still waits.
	require.NoError(t, d.MarkCoachBaselinesPerAgentDone())
	_, _, err = Judge(d.DB, unmoved, applyNow.Add(15*24*time.Hour))
	require.ErrorIs(t, err, errBaselinesPending)
	assert.Empty(t, proposal(t, d, id).Verdict)
}
