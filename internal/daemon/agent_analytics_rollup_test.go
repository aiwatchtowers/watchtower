package daemon

import (
	"context"
	"testing"
	"time"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/agentreport"
	"watchtower/internal/db"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type rollupCall struct {
	id     int64
	folder string
	now    time.Time
	budget time.Duration
}

// fakeRollup replaces the daily rollup: it records each call and answers
// with results in turn (the last one repeats).
func fakeRollup(t *testing.T, results ...agentreport.RollupResult) *[]rollupCall {
	t.Helper()
	var calls []rollupCall
	prev := agentAnalyticsRollup
	agentAnalyticsRollup = func(_ context.Context, _ *agentlogdb.DB, id int64, folder string, now time.Time, _ *time.Location, budget time.Duration) (agentreport.RollupResult, error) {
		calls = append(calls, rollupCall{id, folder, now, budget})
		return results[min(len(calls), len(results))-1], nil
	}
	t.Cleanup(func() { agentAnalyticsRollup = prev })
	return &calls
}

// fakeScan replaces the scan with one that answers res and records the
// budget it was given.
func fakeScan(t *testing.T, res *agentlog.Result) *[]time.Duration {
	t.Helper()
	var budgets []time.Duration
	prev := agentAnalyticsScan
	agentAnalyticsScan = func(_ context.Context, _ *db.DB, _ *agentlogdb.DB, _ int64, o agentlog.Options) (*agentlog.Result, error) {
		budgets = append(budgets, o.Budget)
		return res, nil
	}
	t.Cleanup(func() { agentAnalyticsScan = prev })
	return &budgets
}

func TestPhaseAgentAnalytics_RollsUpOncePerDay(t *testing.T) {
	d, database := newAgentAnalyticsTestDaemon(t)
	enableAgentAnalyticsWorkbench(t, database)
	fakeScan(t, &agentlog.Result{})
	now := time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)
	d.llmNow = func() time.Time { return now }
	d.loc = time.UTC
	calls := fakeRollup(t, agentreport.RollupResult{DaysWritten: 1})

	d.phaseAgentAnalytics(context.Background())
	d.phaseAgentAnalytics(context.Background())
	require.Len(t, *calls, 1, "one rollup per day")
	wbs, err := database.ListWorkbenches()
	require.NoError(t, err)
	assert.Equal(t, wbs[0].FolderPath, (*calls)[0].folder, "the folder feeds the disk snapshot")

	now = now.Add(24 * time.Hour)
	d.phaseAgentAnalytics(context.Background())
	assert.Len(t, *calls, 2, "a new day rolls up again")

	*calls = nil
	pending := fakeRollup(t, agentreport.RollupResult{DaysWritten: 14, Pending: true}, agentreport.RollupResult{DaysWritten: 3})
	now = now.Add(24 * time.Hour)
	d.phaseAgentAnalytics(context.Background())
	d.phaseAgentAnalytics(context.Background())
	d.phaseAgentAnalytics(context.Background())
	assert.Len(t, *pending, 2, "a pending rollup runs again the next cycle, then rests")
}

func TestPhaseAgentAnalytics_RollsUpAfterBackfillFinishes(t *testing.T) {
	d, database := newAgentAnalyticsTestDaemon(t)
	enableAgentAnalyticsWorkbench(t, database)
	scan := &agentlog.Result{Incomplete: true}
	fakeScan(t, scan)
	d.llmNow = func() time.Time { return time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC) }
	d.loc = time.UTC
	calls := fakeRollup(t, agentreport.RollupResult{})

	d.phaseAgentAnalytics(context.Background()) // behind: rolls up (new day)
	d.phaseAgentAnalytics(context.Background()) // still behind: rolls up
	scan.Incomplete = false
	d.phaseAgentAnalytics(context.Background()) // caught up: one more rollup
	d.phaseAgentAnalytics(context.Background()) // nothing new
	assert.Len(t, *calls, 3)
}

func TestPhaseAgentAnalytics_RollupHasOwnBudget(t *testing.T) {
	d, database := newAgentAnalyticsTestDaemon(t)
	enableAgentAnalyticsWorkbench(t, database)
	wb2, err := database.CreateWorkbench("second", t.TempDir())
	require.NoError(t, err)
	require.NoError(t, database.SetWorkbenchAgentAnalytics(wb2, true))
	// The scan reports it used its whole budget.
	scans := fakeScan(t, &agentlog.Result{Incomplete: true})
	calls := fakeRollup(t, agentreport.RollupResult{})

	d.phaseAgentAnalytics(context.Background())
	assert.Equal(t, []time.Duration{scanBudget / 2, scanBudget / 2}, *scans)
	require.Len(t, *calls, 2, "every workbench rolls up after a full-budget scan")
	for _, c := range *calls {
		assert.Equal(t, rollupBudget/2, c.budget)
	}
	assert.Equal(t, 30*time.Second, agentAnalyticsBudget)
}
