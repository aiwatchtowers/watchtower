package tools

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// The board writes of a Watchman goal chat (spec
// 2026-12-29-watchman-manager-design §3.4): create_targets and update_target
// on SurfaceWatchman reach the goal's target and what is under it, and finish
// nothing. The checks run in Scope and again in the write transaction, so what
// the owner did in between wins; what the write does to the targets above is
// judged there once it is made (withGoalRollup). Another surface's binding
// passes them all.

// limitReasons are the hard limits of watchman.TextLimit as a refusal names
// them.
var limitReasons = map[watchman.HardLimit]string{
	watchman.LimitMainRef:    "a push or rebase onto main",
	watchman.LimitForcePush:  "a force push",
	watchman.LimitRelease:    "a release",
	watchman.LimitTag:        "a tag",
	watchman.LimitTestFlight: "a TestFlight upload",
	watchman.LimitOutward:    "a message outside the workbench",
}

// CheckHardLimit refuses text that names a hard limit's act, by the list the
// twin parks an ask by (WATCHMAN-01): no Watchman chat tool passes what the
// twin would not.
func CheckHardLimit(text string) error {
	l, ok := watchman.TextLimit(text)
	if !ok {
		return nil
	}
	reason := limitReasons[l]
	if reason == "" { // a new row of the list still refuses
		reason = string(l)
	}
	return &ValidationError{Msg: "hard limit: " + reason + "; this is the owner's"}
}

func checkHardLimits(texts ...string) error {
	for _, text := range texts {
		if err := CheckHardLimit(text); err != nil {
			return err
		}
	}
	return nil
}

// checkGoalCreate is what a goal chat's create_targets may do: every parent is
// under its goal, no text names an owner's act, and a check-in attaches no
// image and adds nothing under a closed target, which a new open child would
// reopen.
func checkGoalCreate(ctx context.Context, q db.Querier, b Binding, a createTargetsArgs) error {
	if b.Surface != SurfaceWatchman {
		return nil
	}
	if err := goalWrites(ctx, q, b); err != nil {
		return err
	}
	if err := checkHardLimits(a.Reason); err != nil {
		return err
	}
	for _, it := range a.Items {
		if err := checkHardLimits(it.Text, it.Intent); err != nil {
			return err
		}
		if b.Unattended && len(it.Images) > 0 {
			return &ValidationError{Msg: "a check-in attaches no images"}
		}
		if it.ParentKey != "" {
			continue
		}
		parent := it.ParentID
		if parent == 0 {
			parent = b.GoalTargetID
		}
		if err := goalParent(ctx, q, b, parent); err != nil {
			return err
		}
	}
	return checkNoGroupWaits(ctx, q, b)
}

// underChatGoal puts every input with no parent under the chat's goal.
func underChatGoal(goal int64, inputs []db.WorkbenchTargetInput) {
	for i := range inputs {
		if !inputs[i].ParentID.Valid && inputs[i].BatchParent == 0 {
			inputs[i].ParentID = sql.NullInt64{Int64: goal, Valid: true}
		}
	}
}

// checkGoalUpdate is what a goal chat's update_target may do to t, read before
// the call's checks: t and its new parent are under the goal, it finishes
// nothing, no text names an owner's act, and nobody changed t since it was
// read (column is its stored board column then, goalColumn). A check-in writes
// few fields (checkinFields) and leaves the owner's last word on t's status and
// block alone. The one target from outside is a group of tasks that comes under
// the goal (checkAdoption).
func checkGoalUpdate(ctx context.Context, q db.Querier, b Binding, t *db.Target, column sql.NullInt64, a updateTargetArgs, move *columnMove) error {
	if b.Surface != SurfaceWatchman {
		return nil
	}
	if a.filed != nil {
		if err := groupStands(ctx, q, b, a); err != nil {
			return err
		}
	}
	if move, err := adopts(ctx, q, b, a); err != nil {
		return err
	} else if move {
		return checkAdoption(ctx, q, b, t, column, a)
	}
	if err := checkNotAdopted(b, t, a); err != nil {
		return err
	}
	texts := []string{a.Reason, a.Text, a.Intent}
	if a.Blocked != nil {
		texts = append(texts, a.Blocked.Step, a.Blocked.Why)
	}
	if err := checkHardLimits(texts...); err != nil {
		return err
	}
	if finishes(t, a, move) {
		return &ValidationError{Msg: "Watchman cannot finish a task; its session or its merge does"}
	}
	if b.Unattended {
		if err := checkinFields(a); err != nil {
			return err
		}
	}
	if err := goalWrites(ctx, q, b); err != nil {
		return err
	}
	if err := underGoal(ctx, q, b, int64(t.ID)); err != nil {
		return err
	}
	if a.ParentID != nil {
		if *a.ParentID == 0 {
			return &ValidationError{Msg: fmt.Sprintf("target #%d stays under this goal; parent_id 0 would take it out", t.ID)}
		}
		if err := goalParent(ctx, q, b, *a.ParentID); err != nil {
			return err
		}
	}
	if b.Unattended {
		if err := ownerWordStands(ctx, q, t, a); err != nil {
			return err
		}
	}
	return unchangedSince(ctx, q, t, column)
}

// goalColumn is the stored board column of a target a goal chat updates, which
// db.Target does not carry; none on another surface, where nothing compares it.
func goalColumn(ctx context.Context, q db.Querier, b Binding, target int64) (column sql.NullInt64, err error) {
	if b.Surface != SurfaceWatchman {
		return column, nil
	}
	if err := q.QueryRowContext(ctx, `SELECT board_column_id FROM targets WHERE id = ?`, target).Scan(&column); err != nil {
		return column, fmt.Errorf("reading target %d column: %w", target, err)
	}
	return column, nil
}

// checkinFields refuses every field of update_target but the ones a check-in
// writes (spec §3.4): text, intent, priority, status todo or blocked, and the
// block. A new field belongs here or among those
// (TestWatchmanUpdateTarget_CheckinFields).
func checkinFields(a updateTargetArgs) error {
	if a.ParentID != nil {
		return &ValidationError{Msg: "a check-in moves no target; the owner or a session does"}
	}
	if a.Column != nil {
		return &ValidationError{Msg: "a check-in gives a status, not a column; the columns are the owner's"}
	}
	if a.Status != "" && a.Status != "todo" && a.Status != "blocked" {
		return &ValidationError{Msg: "a check-in sets a task to todo or blocked only; its session sets the rest"}
	}
	for _, f := range []struct {
		name  string
		given bool
	}{
		{"progress", a.Progress != nil}, {"add_images", len(a.AddImages) > 0}, {"remove_image_ids", len(a.RemoveImageIDs) > 0},
		{"branch", a.Branch != nil}, {"pr", a.PR != nil}, {"folder", a.Folder != ""},
	} {
		if f.given {
			return &ValidationError{Msg: "a check-in does not change " + f.name + "; the task's session does"}
		}
	}
	return nil
}

// finishes reports whether the update closes t or calls it complete.
func finishes(t *db.Target, a updateTargetArgs, move *columnMove) bool {
	return closedStatus(a.Status) || move != nil && closedStatus(move.status) && (move.status != t.Status || strings.TrimSpace(deref(a.Column)) != "") ||
		a.Progress != nil && *a.Progress >= 1
}

// withGoalRollup runs a goal chat's board write in tx and refuses what its
// status rollup (PROJ-05) did to the targets above it, so the caller's
// transaction rolls back: an open target it closed, if only until a later step
// of the same write; one it dismissed, closed before or not, that is over an
// open target when the write is done (the rollup never opens a dismissed
// parent again); and in a check-in a target it moved whose last move was the
// owner's (that would empty his block too) or that stood in a column (which
// the move clears). It reads the status history the write left, not a copy of
// the rollup's rules. A refusal is permanent: a Retry of the row would not be
// a check-in's, so it would pass what this one was refused.
// target is the one the call changes itself (0 = none; checkGoalUpdate judged
// it); closes are the targets it may close, by the owner's Approve
// (adoptionMayClose). A target of closes.above that closes unnamed refuses the
// write too, with db.WatchmanMoveStaleMsg and after every other refusal: it is
// the one that asks again. Another surface's write just runs.
func withGoalRollup(ctx context.Context, tx *sql.Tx, b Binding, target int64, closes adoptionCloses, write func() error) error {
	if b.Surface != SurfaceWatchman {
		return write()
	}
	var before int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM target_status_history`).Scan(&before); err != nil {
		return fmt.Errorf("reading the status history: %w", err)
	}
	var columned map[int64]bool
	if b.Unattended {
		var err error
		if columned, err = leavesInColumns(ctx, tx, b.WorkbenchID); err != nil {
			return err
		}
	}
	if err := write(); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT h.target_id, h.from_status, h.to_status,
			COALESCE((SELECT p.actor = ? AND p.from_status IS NOT NULL FROM target_status_history p
				WHERE p.target_id = h.target_id AND p.id <= ? ORDER BY p.id DESC LIMIT 1), 0),
			h.to_status = 'dismissed' AND EXISTS (
				WITH RECURSIVE down(id, status) AS (
					SELECT id, status FROM targets WHERE parent_id = h.target_id AND project_id = ?
					UNION
					SELECT t.id, t.status FROM targets t JOIN down ON t.parent_id = down.id WHERE t.project_id = ?
				) SELECT 1 FROM down WHERE status NOT IN ('done', 'dismissed'))
		FROM target_status_history h
		WHERE h.id > ? AND h.from_status IS NOT NULL AND h.target_id != ?
		ORDER BY h.id`, db.ActorOwner, before, b.WorkbenchID, b.WorkbenchID, before, target)
	if err != nil {
		return fmt.Errorf("reading what the write moved: %w", err)
	}
	defer rows.Close()
	stale := false
	for rows.Next() {
		var id int64
		var from, to string
		var owners, overOpen bool
		if err := rows.Scan(&id, &from, &to, &owners, &overOpen); err != nil {
			return fmt.Errorf("reading what the write moved: %w", err)
		}
		if b.Unattended && owners {
			return Permanent(&ValidationError{Msg: fmt.Sprintf("this would change the status of target #%d, which the owner moved last; report it", id)})
		}
		if columned[id] {
			return Permanent(inColumn(id))
		}
		if closedStatus(to) && !closedStatus(from) && !slices.Contains(closes.named, id) {
			if !slices.Contains(closes.above, id) {
				return Permanent(&ValidationError{Msg: fmt.Sprintf("this would make target #%d %s; Watchman cannot finish a task", id, to)})
			}
			stale = true
		}
		if overOpen {
			return Permanent(&ValidationError{Msg: fmt.Sprintf("this would leave target #%d dismissed over an open task; open the task where it is first, then move it", id)})
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading what the write moved: %w", err)
	}
	if stale {
		return Permanent(&ValidationError{Msg: db.WatchmanMoveStaleMsg})
	}
	return nil
}

// leavesInColumns are the leaves of the board that stand in a column; the
// board ignores the stored column of a parent (leafTargetColumn).
func leavesInColumns(ctx context.Context, tx *sql.Tx, workbench int64) (map[int64]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM targets t WHERE project_id = ? AND board_column_id IS NOT NULL
		AND NOT EXISTS (SELECT 1 FROM targets c WHERE c.parent_id = t.id)`, workbench)
	if err != nil {
		return nil, fmt.Errorf("reading the targets in columns: %w", err)
	}
	defer rows.Close()
	ids := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("reading the targets in columns: %w", err)
		}
		ids[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the targets in columns: %w", err)
	}
	return ids, nil
}

// inColumn refuses a check-in's status change of a target in a column: the
// change would take it out, and a drag to a column of the same status leaves
// no move in the history that would say it was the owner's.
func inColumn(target int64) error {
	return &ValidationError{Msg: fmt.Sprintf("target #%d stands in a column of the board, which a new status would clear; report it", target)}
}

// goalWrites refuses a goal chat with no goal, and a check-in whose goal the
// owner took back.
func goalWrites(ctx context.Context, q db.Querier, b Binding) error {
	if b.GoalTargetID <= 0 {
		return &ValidationError{Msg: "this chat has no goal; it writes nothing on the board"}
	}
	if !b.Unattended {
		return nil
	}
	armed, err := db.WatchmanGoalArmed(ctx, q, b.GoalTargetID)
	if err != nil {
		return fmt.Errorf("reading whether the goal is handed to Watchman: %w", err)
	}
	if !armed {
		return &ValidationError{Msg: fmt.Sprintf("goal #%d is not handed to Watchman; report it", b.GoalTargetID)}
	}
	return nil
}

func underGoal(ctx context.Context, q db.Querier, b Binding, target int64) error {
	in, err := db.InTicketSubtreeOn(ctx, q, b.WorkbenchID, b.GoalTargetID, target)
	if err != nil {
		return err //nolint:wrapcheck // names both targets
	}
	if !in {
		return &ValidationError{Msg: fmt.Sprintf("target #%d is not under this goal", target)}
	}
	return nil
}

// goalParent checks a target something goes under.
func goalParent(ctx context.Context, q db.Querier, b Binding, parent int64) error {
	if err := underGoal(ctx, q, b, parent); err != nil || !b.Unattended {
		return err
	}
	var status string
	if err := q.QueryRowContext(ctx, `SELECT status FROM targets WHERE id = ?`, parent).Scan(&status); err != nil {
		return fmt.Errorf("reading target %d: %w", parent, err)
	}
	if closedStatus(status) {
		return &ValidationError{Msg: fmt.Sprintf("target #%d is %s; report it", parent, status)}
	}
	return nil
}

// ownerWordStands refuses a check-in's change of status or block where the
// owner had the last word on t: its last move is his, he took a block off it
// (db.PlanReleased's mark, which outlives later moves), or it is a leaf that
// stands in a column (inColumn, leavesInColumns). The targets above t are
// withGoalRollup's.
func ownerWordStands(ctx context.Context, q db.Querier, t *db.Target, a updateTargetArgs) error {
	if a.Status == "" && a.Blocked == nil && !a.clearBlocked {
		return nil
	}
	var moved, released, columned bool
	if err := q.QueryRowContext(ctx, `SELECT
			COALESCE((SELECT actor = ? AND from_status IS NOT NULL FROM target_status_history WHERE target_id = t.id ORDER BY id DESC LIMIT 1), 0),
			blocked_by_plan = 0 AND blocked_plan_line != '' AND blocked_who = '',
			board_column_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM targets c WHERE c.parent_id = t.id)
		FROM targets t WHERE id = ?`, db.ActorOwner, t.ID).Scan(&moved, &released, &columned); err != nil {
		return fmt.Errorf("reading who moved target %d: %w", t.ID, err)
	}
	if moved {
		return &ValidationError{Msg: fmt.Sprintf("the owner moved target #%d last; its status is his, report it", t.ID)}
	}
	if released && a.Blocked != nil {
		return &ValidationError{Msg: fmt.Sprintf("the owner took the block off target #%d; report it", t.ID)}
	}
	if columned && a.Status != "" && a.Status != t.Status {
		return inColumn(int64(t.ID))
	}
	return nil
}

// unchangedSince refuses the write when t, or the column it stood in, is not as
// it was read: the update writes the title and the intent together and judges
// the status by that read.
func unchangedSince(ctx context.Context, q db.Querier, t *db.Target, column sql.NullInt64) error {
	var status, text, intent, priority string
	var parent, stands sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT status, text, intent, priority, parent_id, board_column_id FROM targets WHERE id = ?`, t.ID).
		Scan(&status, &text, &intent, &priority, &parent, &stands); err != nil {
		return fmt.Errorf("reading target %d: %w", t.ID, err)
	}
	if status != t.Status || text != t.Text || intent != t.Intent || priority != t.Priority || parent != t.ParentID || stands != column {
		return &ValidationError{Msg: fmt.Sprintf("target #%d changed during this call; read it again", t.ID)}
	}
	return nil
}
