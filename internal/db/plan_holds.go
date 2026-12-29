package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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

// EndPlanHoldTx frees taskID if its hold from a plan is over still.
func (db *DB) EndPlanHoldTx(tx *sql.Tx, taskID int64, now time.Time) error {
	var over bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM targets t WHERE t.id = ? AND `+planHoldOverSQL+`)`, taskID).Scan(&over); err != nil {
		return fmt.Errorf("reading the plan hold of target %d: %w", taskID, err)
	}
	if !over {
		return nil
	}
	_, err := db.SettleBlockTx(tx, taskID, ActorSystem, 0, "", now)
	return err
}

// HoldForPlanTx makes taskID wait for the first of waits that is not finished
// and does not wait for it in turn; with none left it ends the hold a plan set
// before. Everything is read again here: only a leaf that is in `todo` with no
// hold, or that a plan holds, is written, so the hold of an agent or of the
// owner stays, and so does a task that somebody took. The hold is the `blocked`
// status with the step, or the step alone on a board where the owner turned
// `blocked` off. set: a hold was made or moved.
func (db *DB) HoldForPlanTx(tx *sql.Tx, taskID int64, waits []PlanWait, now time.Time) (set bool, err error) {
	var workbench, on int64
	var status, who string
	var byPlan, leaf bool
	err = tx.QueryRow(`SELECT COALESCE(project_id, 0), status, blocked_who, COALESCE(blocked_on, 0), blocked_by_plan AND blocked_who != '', `+watchmanLeafSQL+`
		FROM targets WHERE id = ?`, taskID).Scan(&workbench, &status, &who, &on, &byPlan, &leaf)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("reading target %d: %w", taskID, err)
	case !leaf || workbench == 0 || !byPlan && (who != "" || status != "todo"):
		return false, nil
	}
	next, err := db.firstPlanWaitTx(tx, taskID, workbench, waits)
	switch {
	case err != nil:
		return false, err
	case next == nil && byPlan:
		_, err := db.SettleBlockTx(tx, taskID, ActorSystem, 0, "", now)
		return false, err
	case next == nil || byPlan && next.Target == on:
		return false, nil
	}
	if !byPlan {
		board, err := getBoardColumnsOn(tx, workbench)
		if err != nil {
			return false, err
		}
		if !board.IsHidden("blocked") {
			// Before the step: the status change empties it.
			if err := db.UpdateTargetStatusAsTx(tx, int(taskID), "blocked", ActorSystem); err != nil {
				return false, err
			}
		}
	}
	return true, db.SetTargetPlanHoldTx(tx, taskID, &TargetBlock{Who: "task", On: next.Target, Step: next.Step, Why: next.Why, At: &now})
}

func (db *DB) firstPlanWaitTx(tx *sql.Tx, taskID, workbench int64, waits []PlanWait) (*PlanWait, error) {
	for _, w := range waits {
		var open bool
		if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM targets WHERE id = ? AND project_id = ? AND status NOT IN ('done', 'dismissed'))`,
			w.Target, workbench).Scan(&open); err != nil {
			return nil, fmt.Errorf("reading target %d: %w", w.Target, err)
		}
		if !open {
			continue
		}
		circle, err := db.TargetBlockCircleTx(tx, taskID, w.Target)
		if err != nil {
			return nil, err
		}
		if !circle {
			return &w, nil
		}
	}
	return nil, nil
}
