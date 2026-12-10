package watchman

import (
	"fmt"
	"math"
	"strconv"

	"watchtower/internal/db"
)

// LearningLine is what Watchman knows about the owner on a workbench, in one
// line, the same on the Mac and the phone. It only reads the database: no
// git, so a phone's slice can build it on every pass.
func LearningLine(d *db.DB, workbenchID int64) (string, error) {
	state, err := d.WatchmanWorkbench(workbenchID)
	if err != nil {
		return "", err
	}
	if state == nil {
		return "Not learning on this project yet", nil
	}
	byCategory, _, err := d.WatchmanPrecedentCounts(workbenchID)
	if err != nil {
		return "", err
	}
	written := state.Unlabelled
	for _, n := range byCategory {
		written += n
	}
	learning, err := d.WatchmanStillLearning(workbenchID)
	if err != nil {
		return "", err
	}
	if learning {
		if state.EstimatedDecisions <= 0 {
			return "Learning…", nil
		}
		return fmt.Sprintf("Learning… %s of %s", groupDigits(min(written, state.EstimatedDecisions)), groupDigits(state.EstimatedDecisions)), nil
	}
	run, rows, err := d.LatestDoneWatchmanBacktest(workbenchID)
	if err != nil {
		return "", err
	}
	agree, total := 0, 0
	for _, r := range rows {
		if r.Status == BacktestNotMeasured {
			continue // its Total can count decisions nobody replayed
		}
		agree += r.Agree
		total += r.Total
	}
	if run != nil && total > 0 {
		at := run.StartedAt
		if run.FinishedAt != nil {
			at = *run.FinishedAt
		}
		return fmt.Sprintf("Agrees with you on %.0f%% · backtest %s",
			math.Round(float64(agree)*100/float64(total)), at.Local().Format("2 Jan")), nil
	}
	if written == 1 {
		return "Learned 1 decision", nil
	}
	return fmt.Sprintf("Learned %s decisions", groupDigits(written)), nil
}

// groupDigits writes a count with its thousands apart ("1 850"), as the Mac's
// WatchmanSettingsCopy.count does.
func groupDigits(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + " " + s[i:]
	}
	return s
}
