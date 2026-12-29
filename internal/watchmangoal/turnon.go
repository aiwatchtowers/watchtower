package watchmangoal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// TurnedOn is what a first hand-over (or `learn --start`) found off and
// turned on.
type TurnedOn struct{ Watchman, Analytics bool }

// FirstTime is the workbenches Watchman is not on for or has not learned:
// the ones a hand-over turns it on for.
func FirstTime(d *db.DB, workbenches []int64) ([]int64, error) {
	var first []int64
	for _, wb := range workbenches {
		state, err := d.WatchmanWorkbench(wb)
		if err != nil {
			return nil, err
		}
		if state == nil || state.LearnedThrough == nil {
			first = append(first, wb)
		}
	}
	return first, nil
}

// TurnOnPlan is the learning estimate of each workbench to turn on, taken
// before the transaction (it runs git).
type TurnOnPlan []turnOn

type turnOn struct {
	workbench int64
	decisions int
}

// PlanTurnOn estimates workbenches; it writes nothing. git nil =
// watchman.ExecGit.
func PlanTurnOn(ctx context.Context, d *db.DB, git watchman.GitRunner, workbenches []int64) (TurnOnPlan, error) {
	if git == nil {
		git = watchman.ExecGit
	}
	var plan TurnOnPlan
	for _, wb := range workbenches {
		est, err := watchman.Estimate(ctx, d, git, wb)
		if err != nil {
			return nil, err
		}
		plan = append(plan, turnOn{wb, est.Decisions})
	}
	return plan, nil
}

// Only is the part of the plan for the given workbenches: an arm whose
// sessions of a workbench were all dropped does not turn that one on.
func (p TurnOnPlan) Only(workbenches []int64) TurnOnPlan {
	return slices.DeleteFunc(slices.Clone(p), func(w turnOn) bool { return !slices.Contains(workbenches, w.workbench) })
}

// WriteTx turns Watchman and Agent analytics on in the caller's
// transaction, so a hand-over that is refused leaves both as they were. What
// is on already stays as it is. It runs no learning pass: the caller wakes
// the daemon's learner after the commit.
func (p TurnOnPlan) WriteTx(tx *sql.Tx, at time.Time) (TurnedOn, error) {
	var on TurnedOn
	for _, w := range p {
		wm, analytics, err := db.TurnOnWatchmanTx(tx, w.workbench, at, w.decisions)
		if err != nil {
			return TurnedOn{}, err
		}
		on.Watchman = on.Watchman || wm
		on.Analytics = on.Analytics || analytics
	}
	return on, nil
}

// plannedSession is what a hand-over reads of its session before the write.
type plannedSession struct {
	workbench int64 // 0 = the session has none or is gone (readSession refuses both)
	title     string
	turnOn    TurnOnPlan // of the workbench
}

func (deps Deps) planSession(ctx context.Context, sessionID int64) (p plannedSession, err error) {
	err = deps.DB.QueryRow(`SELECT project_id, title FROM terminal_sessions WHERE id = ? AND project_id IS NOT NULL AND `+db.NotDeletingSQL, sessionID).Scan(&p.workbench, &p.title)
	if errors.Is(err, sql.ErrNoRows) {
		return plannedSession{}, nil
	}
	if err != nil {
		return plannedSession{}, fmt.Errorf("reading the workbench of session %d: %w", sessionID, err)
	}
	first, err := FirstTime(deps.DB, []int64{p.workbench})
	if err != nil {
		return plannedSession{}, err
	}
	p.turnOn, err = PlanTurnOn(ctx, deps.DB, deps.Git, first)
	return p, err
}
