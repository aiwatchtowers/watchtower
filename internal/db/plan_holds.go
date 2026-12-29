package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"
)

// The storage of the holds that come from a plan's "Depends on:" lines
// (watchmanact.SetPlanHolds, spec 2026-12-29-watchman-manager §4.4).

// PlanTarget is one target under a root, as the plan's holds read it. Leaf:
// it has no live sub-target. Held: something holds it; On is the target it
// waits for and ByPlan that this hold came from a plan.
type PlanTarget struct {
	ID             int64
	Status, Intent string
	Leaf, Held     bool
	ByPlan         bool
	On             int64
}

// PlanWait is a target a plan makes a task wait for, with the step and the
// reason the hold shows.
type PlanWait struct {
	Target    int64
	Step, Why string
}

// PlanTargets lists the targets under rootID, without itself, by id.
func (db *DB) PlanTargets(ctx context.Context, rootID int64) (out []PlanTarget, err error) {
	rows, err := db.QueryContext(ctx, watchmanTreeCTE+` SELECT id, status, intent, `+watchmanLeafSQL+`, `+TargetHeldSQL("")+`,
			blocked_by_plan AND blocked_who != '', COALESCE(blocked_on, 0)
		FROM targets WHERE id IN (SELECT id FROM down) AND id != ?1 ORDER BY id`, rootID)
	if err != nil {
		return nil, fmt.Errorf("listing the targets under %d: %w", rootID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var t PlanTarget
		if err := rows.Scan(&t.ID, &t.Status, &t.Intent, &t.Leaf, &t.Held, &t.ByPlan, &t.On); err != nil {
			return nil, fmt.Errorf("listing the targets under %d: %w", rootID, err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing the targets under %d: %w", rootID, err)
	}
	return out, nil
}

// PlanFolders are the folders a plan of rootID's tasks is looked for in: those
// of the unfinished sessions bound to rootID or under it, the newest first,
// then the workbench's own.
func (db *DB) PlanFolders(ctx context.Context, rootID int64) (out []string, err error) {
	rows, err := db.QueryContext(ctx, watchmanTreeCTE+` SELECT folder_path FROM terminal_sessions
		WHERE target_id IN (SELECT id FROM down) AND finished_at IS NULL AND `+NotDeletingSQL+` AND folder_path != '' ORDER BY id DESC`, rootID)
	if err != nil {
		return nil, fmt.Errorf("listing the folders of target %d: %w", rootID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var folder string
		if err := rows.Scan(&folder); err != nil {
			return nil, fmt.Errorf("listing the folders of target %d: %w", rootID, err)
		}
		out = append(out, folder)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing the folders of target %d: %w", rootID, err)
	}
	workbench, err := targetWorkbenchOn(ctx, db, rootID)
	if err != nil {
		return nil, err
	}
	folders, err := db.WorkbenchFolders(ctx, workbench, false)
	if err != nil {
		return nil, err
	}
	for _, f := range folders {
		out = append(out, f.FolderPath)
	}
	return out, nil
}

// PlanRoot is the target whose subtree holds the tasks targetID may wait for:
// the outermost of it and its ancestors that has a goal or is armed, else the
// topmost one.
func (db *DB) PlanRoot(ctx context.Context, targetID int64) (root int64, err error) {
	err = db.QueryRowContext(ctx, watchmanUpCTE+` SELECT up.id FROM up
		ORDER BY EXISTS (SELECT 1 FROM watchman_goals g WHERE g.target_id = up.id)
			OR EXISTS (SELECT 1 FROM watchman_arming a WHERE a.scope = 'target' AND a.ref_id = up.id) DESC, up.depth DESC LIMIT 1`,
		targetID).Scan(&root)
	if err != nil {
		return 0, fmt.Errorf("finding the root of target %d: %w", targetID, err)
	}
	return root, nil
}

// planHoldOverSQL is a targets row t whose hold came from a plan and whose
// awaited target is finished or gone.
const planHoldOverSQL = `t.blocked_by_plan = 1 AND t.blocked_who != ''
	AND NOT EXISTS (SELECT 1 FROM targets a WHERE a.id = t.blocked_on AND a.status NOT IN ('done', 'dismissed'))
	AND NOT EXISTS (SELECT 1 FROM targets c WHERE c.parent_id = t.id AND c.status != 'dismissed')`

// EndedPlanHolds lists at most limit tasks behind the id after whose hold from
// a plan is over, by id.
func (db *DB) EndedPlanHolds(ctx context.Context, after int64, limit int) ([]int64, error) {
	return db.idList(ctx, "the ended plan holds", `SELECT t.id FROM targets t WHERE t.id > ? AND `+planHoldOverSQL+` ORDER BY t.id LIMIT ?`, after, limit)
}

// planHoldOverOn reports that taskID's hold from a plan is over.
func planHoldOverOn(ctx context.Context, q Querier, taskID int64) (over bool, err error) {
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM targets t WHERE t.id = ? AND `+planHoldOverSQL+`)`, taskID).Scan(&over); err != nil {
		return false, fmt.Errorf("reading the plan hold of target %d: %w", taskID, err)
	}
	return over, nil
}

// EndPlanHoldTx frees taskID if its hold from a plan is over still.
func (db *DB) EndPlanHoldTx(ctx context.Context, tx *sql.Tx, taskID int64, now time.Time) error {
	over, err := planHoldOverOn(ctx, tx, taskID)
	if err != nil || !over {
		return err
	}
	_, err = db.SettleBlockTx(tx, taskID, ActorSystem, 0, "", now)
	return err
}

// PlanTask is a task with the targets its plan makes it wait for, finished
// ones too, in the order of its line.
type PlanTask struct {
	ID    int64
	Waits []PlanWait
}

// planHoldState is a task as the plan's holds judge it at one moment.
type planHoldState struct {
	workbench, on int64
	byPlan        bool // a plan holds it
	free          bool // `todo`, with no hold
	controlled    bool // under Watchman (planControlSQL)
}

// planControlSQL reports that target ?1 is Watchman's to hold (WATCHMAN-04): it
// or a target above it is armed, or an armed session is bound to it or to a
// target between it and its nearest goal, that goal included. Runs behind
// watchmanUpCTE.
const planControlSQL = `(EXISTS (SELECT 1 FROM watchman_arming a WHERE a.scope = 'target' AND a.ref_id IN (SELECT id FROM up))
	OR EXISTS (SELECT 1 FROM watchman_arming a JOIN terminal_sessions ts ON ts.id = a.ref_id
		WHERE a.scope = 'session' AND ts.` + NotDeletingSQL + ` AND ts.target_id IN (SELECT id FROM up WHERE depth <= COALESCE(
			(SELECT MIN(up.depth) FROM up JOIN watchman_goals g ON g.target_id = up.id), 0))))`

// planHoldStateOn reads taskID; nil when a plan never holds it: it is gone, has
// a live sub-target, is on no board, or somebody else holds it or moved it.
func planHoldStateOn(ctx context.Context, q Querier, taskID int64) (*planHoldState, error) {
	var s planHoldState
	var status, who string
	var leaf bool
	err := q.QueryRowContext(ctx, watchmanUpCTE+` SELECT COALESCE(project_id, 0), status, blocked_who, COALESCE(blocked_on, 0),
			blocked_by_plan AND blocked_who != '', `+watchmanLeafSQL+`, `+planControlSQL+`
		FROM targets WHERE id = ?1`, taskID).Scan(&s.workbench, &status, &who, &s.on, &s.byPlan, &leaf, &s.controlled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading target %d: %w", taskID, err)
	}
	s.free = who == "" && status == "todo"
	if !leaf || s.workbench == 0 || !s.byPlan && !s.free {
		return nil, nil
	}
	return &s, nil
}

// planTakenOn reports that a session has taskID, or that a start was claimed
// for it just now, by the drive's own rule (watchmanEligibleLeavesOn).
func planTakenOn(ctx context.Context, q Querier, taskID int64, now time.Time) (taken bool, err error) {
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM terminal_sessions ts WHERE ts.target_id = ?1 AND `+watchmanHoldsWorkSQL+` AND ts.`+NotDeletingSQL+`)
			OR EXISTS (SELECT 1 FROM watchman_starts st WHERE st.target_id = ?1 AND st.started_at > ?3)`,
		taskID, nil, wmTime( // ?3 is watchmanHoldsWorkSQL's; no ?2 here
			now.Add(-WatchmanStartInFlight))).Scan(&taken); err != nil {
		return false, fmt.Errorf("reading who has target %d: %w", taskID, err)
	}
	return taken, nil
}

// planChangeOn is what the plan changes on task now: due says it changes
// something, next is the wait to hold it with, nil to free it. A hold is made
// or moved only on a task under Watchman's control, and made only on one that
// nobody has; the one a plan set ends anywhere once its target is finished.
func (db *DB) planChangeOn(ctx context.Context, q Querier, task PlanTask, now time.Time) (s *planHoldState, next *PlanWait, due bool, err error) {
	if s, err = planHoldStateOn(ctx, q, task.ID); err != nil || s == nil {
		return s, nil, false, err
	}
	if !s.controlled {
		if s.byPlan {
			due, err = planHoldOverOn(ctx, q, task.ID)
		}
		return s, nil, due, err
	}
	if next, err = firstPlanWaitOn(ctx, q, task, s.workbench); err != nil {
		return s, nil, false, err
	}
	if s.byPlan {
		return s, next, next == nil || next.Target != s.on, nil
	}
	if next == nil {
		return s, nil, false, nil
	}
	taken, err := planTakenOn(ctx, q, task.ID, now)
	return s, next, !taken, err
}

// PlanHoldsDue reports that SetPlanHoldsTx would change something, so that a
// pass with nothing to do takes no write lock.
func (db *DB) PlanHoldsDue(ctx context.Context, tasks []PlanTask, now time.Time) (bool, error) {
	for _, task := range tasks {
		if _, _, due, err := db.planChangeOn(ctx, db, task, now); err != nil || due {
			return due, err
		}
	}
	return false, nil
}

// SetPlanHoldsTx makes each of tasks wait for the first of its waits that is
// not finished and does not wait for it in turn; with none left it ends the
// hold a plan set before. Everything is read again here: only a leaf in `todo`
// with no hold, or one that a plan holds, is written, so the hold of an agent
// or of the owner stays. First the holds the plan no longer names let go and
// move or end, then the new ones come, so a dependency that was turned round
// closes no circle. The hold is the `blocked` status with the step, or the step
// alone on a board where the owner turned `blocked` off. set counts the holds
// made or moved.
func (db *DB) SetPlanHoldsTx(ctx context.Context, tx *sql.Tx, tasks []PlanTask, now time.Time) (set int, err error) {
	var held, free []PlanTask
	for _, task := range tasks {
		s, err := planHoldStateOn(ctx, tx, task.ID)
		switch {
		case err != nil:
			return 0, err
		case s == nil:
			continue
		case !s.byPlan:
			free = append(free, task)
			continue
		}
		held = append(held, task)
		if s.controlled && !slices.ContainsFunc(task.Waits, func(w PlanWait) bool { return w.Target == s.on }) {
			if _, err := tx.ExecContext(ctx, `UPDATE targets SET blocked_on = NULL WHERE id = ?`, task.ID); err != nil {
				return 0, fmt.Errorf("letting the plan hold of target %d go: %w", task.ID, err)
			}
		}
	}
	for _, task := range slices.Concat(held, free) {
		s, next, due, err := db.planChangeOn(ctx, tx, task, now)
		switch {
		case err != nil:
			return 0, err
		case !due:
			continue
		case next == nil:
			if _, err := db.SettleBlockTx(tx, task.ID, ActorSystem, 0, "", now); err != nil {
				return 0, err
			}
			continue
		}
		if !s.byPlan {
			if err := db.blockForPlanTx(tx, task.ID, s.workbench); err != nil {
				return 0, err
			}
		}
		if err := db.SetTargetPlanHoldTx(tx, task.ID, &TargetBlock{Who: "task", On: next.Target, Step: next.Step, Why: next.Why, At: &now}); err != nil {
			return 0, err
		}
		set++
	}
	return set, nil
}

// blockForPlanTx moves taskID to `blocked` where the board has it; before the
// step is stored, since the status change empties that.
func (db *DB) blockForPlanTx(tx *sql.Tx, taskID, workbench int64) error {
	board, err := getBoardColumnsOn(tx, workbench)
	if err != nil || board.IsHidden("blocked") {
		return err
	}
	return db.UpdateTargetStatusAsTx(tx, int(taskID), "blocked", ActorSystem)
}

func firstPlanWaitOn(ctx context.Context, q Querier, task PlanTask, workbench int64) (*PlanWait, error) {
	for _, w := range task.Waits {
		var open bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM targets WHERE id = ? AND project_id = ? AND status NOT IN ('done', 'dismissed'))`,
			w.Target, workbench).Scan(&open); err != nil {
			return nil, fmt.Errorf("reading target %d: %w", w.Target, err)
		}
		if !open {
			continue
		}
		circle, err := targetBlockCircleOn(ctx, q, task.ID, w.Target)
		if err != nil {
			return nil, err
		}
		if !circle {
			return &w, nil
		}
	}
	return nil, nil
}
