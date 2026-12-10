package watchmangoal

import (
	"context"

	"watchtower/internal/db"
)

// stuckJudgeFailures is how many failed judge runs in a row show a goal as
// stuck.
const stuckJudgeFailures = 3

// GoalRow is one goal on the workbench's goal board.
type GoalRow struct {
	TargetID             int64
	Goal                 string
	Revision, Met, Total int
	State                string  // working | stuck | goal_reached | learning
	Sessions             []int64 // the armed sessions on the target or one under it
}

// GoalBoard lists workbenchID's goals by target id, in one query.
func GoalBoard(ctx context.Context, d *db.DB, workbenchID int64) ([]GoalRow, error) {
	facts, err := d.WatchmanGoalBoard(ctx, workbenchID)
	if err != nil {
		return nil, err
	}
	rows := make([]GoalRow, 0, len(facts))
	for _, f := range facts {
		state := "working"
		switch {
		case f.Reached:
			state = "goal_reached"
		case f.JudgeFailures >= stuckJudgeFailures || f.Blocked:
			state = "stuck"
		case f.Learning:
			state = "learning"
		}
		rows = append(rows, GoalRow{TargetID: f.TargetID, Goal: f.Goal, Revision: f.Revision, Met: f.Met, Total: f.Total,
			State: state, Sessions: f.Sessions})
	}
	return rows, nil
}
