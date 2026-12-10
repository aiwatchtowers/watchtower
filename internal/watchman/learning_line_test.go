package watchman

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// TestWatchmanLearningLine: each text of the one learning line, first match
// wins.
func TestWatchmanLearningLine(t *testing.T) {
	// Local noon, so the shown day is the same in every time zone.
	ran := time.Date(2026, 12, 6, 12, 0, 0, 0, time.Local)
	type run struct {
		status string
		at     time.Time
		rows   []db.WatchmanBacktestRow
	}
	scored := run{"done", ran, []db.WatchmanBacktestRow{
		{Category: "permission", Total: 30, Agree: 27, Status: "strong"},
		{Category: "design", Total: 20, Agree: 16, Status: "weak"},
	}}
	for _, tc := range []struct {
		name       string
		off        bool
		estimate   int
		unlabelled int  // decisions read without a precedent
		learned    bool // the first pass reached the end
		relabel    bool // one precedent still waits for its flags
		runs       []run
		want       string
	}{
		{name: "not on", off: true, want: "Not learning on this project yet"},
		{name: "learning", estimate: 1850, unlabelled: 340, want: "Learning… 340 of 1 850"},
		{name: "learning past the estimate", estimate: 1850, unlabelled: 2100, want: "Learning… 1 850 of 1 850"},
		{name: "learning with no estimate", unlabelled: 12, want: "Learning…"},
		{name: "learning wins over a finished backtest", estimate: 1850, unlabelled: 340, runs: []run{scored},
			want: "Learning… 340 of 1 850"},
		{name: "a relabel is still learning", estimate: 1850, unlabelled: 340, learned: true, relabel: true,
			want: "Learning… 341 of 1 850"},
		{name: "backtest", estimate: 1850, unlabelled: 1850, learned: true, runs: []run{scored},
			want: "Agrees with you on 86% · backtest 6 Dec"},
		{name: "a newer failed run leaves the last done one", estimate: 1850, unlabelled: 1850, learned: true,
			runs: []run{scored, {status: "failed", at: ran.AddDate(0, 0, 2)}}, want: "Agrees with you on 86% · backtest 6 Dec"},
		{name: "a done run that scored nothing", estimate: 1850, unlabelled: 1850, learned: true,
			runs: []run{{"done", ran, []db.WatchmanBacktestRow{{Category: "design", Status: "not_measured"}}}},
			want: "Learned 1 850 decisions"},
		{name: "categories too small to score do not count", estimate: 1850, unlabelled: 1850, learned: true,
			runs: []run{{"done", ran, []db.WatchmanBacktestRow{
				{Category: "permission", Total: 30, Agree: 27, Status: "strong"},
				{Category: "design", Total: 29, Status: "not_measured"},
			}}}, want: "Agrees with you on 90% · backtest 6 Dec"},
		{name: "every category too small to score", estimate: 1850, unlabelled: 1850, learned: true,
			runs: []run{{"done", ran, []db.WatchmanBacktestRow{{Category: "design", Total: 12, Status: "not_measured"}}}},
			want: "Learned 1 850 decisions"},
		{name: "learned", estimate: 10, unlabelled: 1234567, learned: true, want: "Learned 1 234 567 decisions"},
		{name: "learned one", estimate: 10, unlabelled: 1, learned: true, want: "Learned 1 decision"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := openWatchmanDB(t)
			wb := addWorkbench(t, d, t.TempDir())
			if !tc.off {
				require.NoError(t, d.EnableWatchmanWorkbench(wb, learnT0, tc.estimate))
				_, err := d.Exec(`UPDATE watchman_workbenches SET unlabelled = ? WHERE workbench_id = ?`, tc.unlabelled, wb)
				require.NoError(t, err)
			}
			if tc.learned {
				_, err := d.Exec(`UPDATE watchman_workbenches SET learned_through = '2026-12-01T00:00:00Z' WHERE workbench_id = ?`, wb)
				require.NoError(t, err)
			}
			if tc.relabel {
				require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
					return d.UpsertWatchmanPrecedents(tx, []db.WatchmanPrecedent{{WorkbenchID: wb, Source: "ask", SourceKey: "1",
						Category: "design", Situation: "Which layout?", Choice: "cards", DecidedAt: learnT0, Weight: 1}})
				}))
			}
			for _, r := range tc.runs {
				fin := r.at.Add(time.Minute)
				insertBacktest(t, d, wb, r.status, r.at, &fin, r.rows...)
			}
			got, err := LearningLine(d, wb)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestLearningLine_ReadErrorIsReturned(t *testing.T) {
	d, wb := learnDB(t)
	require.NoError(t, d.Close())
	_, err := LearningLine(d, wb)
	require.Error(t, err)
}
