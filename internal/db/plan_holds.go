package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"watchtower/internal/plantask"
	"watchtower/internal/textutil"
)

// The storage of the holds that come from a plan's "Depends on:" lines
// (watchmanact.SetPlanHolds, spec 2026-12-29-watchman-manager §4.4).

// PlanTarget is one target under a root, as the plan's holds read it. Leaf:
// it has no live sub-target. Held: something holds it; On is the target it
// waits for and ByPlan that this hold came from a plan. Released is the line
// the owner released it from; ReleasePending, that he did and no look at the
// plan has put a line to it yet (PlanReleased). Mark is both, and the line that
// holds it, as stored.
type PlanTarget struct {
	ID, Parent     int64
	Status, Intent string
	Leaf, Held     bool
	ByPlan         bool
	On             int64
	Released       string
	ReleasePending bool
	Mark           PlanMark
}

// PlanMark is what a target stores of its plan: Line is blocked_plan_line, the
// line that holds it or, with Held false, the one the owner released it from.
type PlanMark struct {
	Line string
	Held bool
}

// PlanWait is a target a plan makes a task wait for: one of plan task Task.
type PlanWait struct {
	Target int64
	Task   int
}

// PlanRef reads the plan file and the task number an intent names; "" and 0
// when it names none.
func PlanRef(intent string) (plan string, task int, ok bool) {
	file, n, ok := plantask.Ref(intent)
	if !ok {
		return "", 0, false
	}
	return path.Clean(file), n, true
}

// PlanTargets lists rootID and the targets under it, by id.
func (db *DB) PlanTargets(ctx context.Context, rootID int64) (out []PlanTarget, err error) {
	rows, err := db.QueryContext(ctx, watchmanTreeCTE+` SELECT id, COALESCE(parent_id, 0), status, intent, `+watchmanLeafSQL+`, `+TargetHeldSQL("")+`,
			blocked_by_plan AND blocked_who != '', COALESCE(blocked_on, 0), blocked_plan_line
		FROM targets WHERE id IN (SELECT id FROM down) ORDER BY id`, rootID)
	if err != nil {
		return nil, fmt.Errorf("listing the targets under %d: %w", rootID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var t PlanTarget
		if err := rows.Scan(&t.ID, &t.Parent, &t.Status, &t.Intent, &t.Leaf, &t.Held, &t.ByPlan, &t.On, &t.Mark.Line); err != nil {
			return nil, fmt.Errorf("listing the targets under %d: %w", rootID, err)
		}
		t.Mark.Held = t.ByPlan
		if !t.ByPlan {
			t.ReleasePending = strings.HasPrefix(t.Mark.Line, PlanReleased)
			if !t.ReleasePending {
				t.Released = t.Mark.Line
			}
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing the targets under %d: %w", rootID, err)
	}
	return out, nil
}

// PlanFolder is a folder that may hold a plan: that of a session bound to
// Target, or the workbench's own (Target 0).
type PlanFolder struct {
	Target int64
	Path   string
}

// PlanFolders are the folders a plan of rootID's tasks is looked for in: those
// of the unfinished sessions bound to rootID or under it, the newest first,
// then the workbench's own.
func (db *DB) PlanFolders(ctx context.Context, rootID int64) (out []PlanFolder, err error) {
	rows, err := db.QueryContext(ctx, watchmanTreeCTE+` SELECT target_id, folder_path FROM terminal_sessions
		WHERE target_id IN (SELECT id FROM down) AND finished_at IS NULL AND `+NotDeletingSQL+` AND folder_path != '' ORDER BY id DESC`, rootID)
	if err != nil {
		return nil, fmt.Errorf("listing the folders of target %d: %w", rootID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var folder PlanFolder
		if err := rows.Scan(&folder.Target, &folder.Path); err != nil {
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
		out = append(out, PlanFolder{Path: f.FolderPath})
	}
	return out, nil
}

// PlanRoot is the target whose subtree holds the tasks targetID may wait for:
// the topmost one above it, or itself. Neither a goal nor an arming ends the
// way up: a task handed over alone waits for its neighbours all the same.
func (db *DB) PlanRoot(ctx context.Context, targetID int64) (root int64, err error) {
	if err = db.QueryRowContext(ctx, watchmanUpCTE+` SELECT id FROM up ORDER BY depth DESC LIMIT 1`, targetID).Scan(&root); err != nil {
		return 0, fmt.Errorf("finding the root of target %d: %w", targetID, err)
	}
	return root, nil
}

// PlanHoldScopes lists the targets whose subtrees are Watchman's to hold: the
// armed ones, and those that armed sessions are bound to, by id.
func (db *DB) PlanHoldScopes(ctx context.Context) ([]int64, error) {
	return db.idList(ctx, "the targets under Watchman", `SELECT t.id FROM targets t WHERE t.project_id IS NOT NULL AND (
		EXISTS (SELECT 1 FROM watchman_arming a WHERE a.scope = 'target' AND a.ref_id = t.id)
		OR EXISTS (SELECT 1 FROM watchman_arming a JOIN terminal_sessions ts ON ts.id = a.ref_id
			WHERE a.scope = 'session' AND ts.`+NotDeletingSQL+` AND ts.target_id = t.id)) ORDER BY t.id`)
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

// PlanTask is target ID as task Task of the plan file Plan, with the targets
// its "Depends on:" line makes it wait for, finished ones too, in the order of
// that line; tasks may share the list. Circles has the circle of each target
// that is in one, by the lines that count for each (plantask.Circles): one of
// ID's own circle waits for ID in turn, so it holds nothing. Line is the plan,
// the task and what it depends on: a task the owner released from it is not
// held by it again (blocked_plan_line). "" with no Waits when the target names
// no task. Read is the mark of ID when the plan was chosen for it: with another
// one at the write, this may be the wrong copy or an older one (staleFor).
type PlanTask struct {
	ID      int64
	Plan    string
	Task    int
	Line    string
	Read    PlanMark
	Waits   []PlanWait
	Circles map[int64]int
}

// holds reports whether w is a wait of task and closes no circle.
func (t PlanTask) holds(w PlanWait) bool {
	circle := t.Circles[w.Target]
	return w.Target != t.ID && (circle == 0 || circle != t.Circles[t.ID])
}

// step and why are the words of a hold on w. They are made only for a hold that
// is written, since a plan may name very many.
func (t PlanTask) step(w PlanWait) string {
	return fmt.Sprintf("Finish Task %d (#%d)", w.Task, w.Target)
}

func (t PlanTask) why(w PlanWait) string {
	return textutil.Truncate(fmt.Sprintf("Task %d depends on Task %d in the plan %s", t.Task, w.Task, t.Plan), planWhyMax, "…")
}

// planWhyMax bounds the reason of a hold, in characters.
const planWhyMax = 300

// planHoldState is a task as the plan's holds judge it at one moment. line is
// the line that holds it, or, with byPlan false, the one the owner released it
// from. With pending he released it from the plan task that pendingOf, its
// intent then, names, and no line is put to that yet (PlanReleased).
type planHoldState struct {
	workbench, on int64
	intent, line  string
	pending       bool
	pendingOf     string
	byPlan        bool // a plan holds it
	free          bool // `todo`, with no hold
	controlled    bool // under Watchman (planControlSQL)
	stale         bool // the plan was read for another state of it (staleFor)

	// Set by planChangeOn.
	taken bool // it should wait, but somebody has it
	noted bool // line is to be stored in place of the pending release
}

// open reports, on what planChangeOn returned, a task whose need of a hold was
// not judged: no plan may hold it now, somebody has it, the plan was read for
// another state of it, or it is not under Watchman, where a hold only ends.
func (s *planHoldState) open() bool { return s == nil || s.taken || s.stale || !s.controlled }

// postpones reports a stale task under Watchman's control that a plan holds.
// What it waits for by now may be turned round, but that hold is not this
// look's to end, so the wait of any task behind it, however far, could look
// like a circle and leave that one free: no task of the look can be judged.
func (s *planHoldState) postpones() bool { return s.stale && s.byPlan && s.controlled }

// planControlSQL reports that target ?1 is Watchman's to hold (WATCHMAN-04): it
// or a target above it is armed, or an armed session is bound to it or to a
// target between it and its nearest goal, that goal included. Runs behind
// watchmanUpCTE.
const planControlSQL = `(EXISTS (SELECT 1 FROM watchman_arming a WHERE a.scope = 'target' AND a.ref_id IN (SELECT id FROM up))
	OR EXISTS (SELECT 1 FROM watchman_arming a JOIN terminal_sessions ts ON ts.id = a.ref_id
		WHERE a.scope = 'session' AND ts.` + NotDeletingSQL + ` AND ts.target_id IN (SELECT id FROM up WHERE depth <= COALESCE(
			(SELECT MIN(up.depth) FROM up JOIN watchman_goals g ON g.target_id = up.id), 0))))`

// staleFor reports that task was read before the target, now with intent and
// mark, came to its state: it names another plan task now, or it was held or
// released since by another line than task's. The copy of the plan that counts
// depends on the release, and the plan may have changed since the read, so only
// a new look can judge the target: a hold by this one could undo the owner's
// release. With no line there is no release to undo; a hold that a newer look
// ended leaves none either, so an older read can set it again until the next one.
func (t PlanTask) staleFor(intent string, mark PlanMark) bool {
	if plan, n, _ := PlanRef(intent); plan != t.Plan || n != t.Task {
		return true
	}
	return mark.Line != "" && mark.Line != t.Line && mark != t.Read
}

// planHoldStateOn reads task's target; nil when a plan never holds it: it is gone, has
// a live sub-target, is on no board, or somebody else holds it or moved it.
func planHoldStateOn(ctx context.Context, q Querier, task PlanTask) (*planHoldState, error) {
	var s planHoldState
	var status, who string
	var leaf bool
	err := q.QueryRowContext(ctx, watchmanUpCTE+` SELECT COALESCE(project_id, 0), status, intent, blocked_who, COALESCE(blocked_on, 0),
			blocked_plan_line, blocked_by_plan AND blocked_who != '', `+watchmanLeafSQL+`, `+planControlSQL+`
		FROM targets WHERE id = ?1`, task.ID).Scan(&s.workbench, &status, &s.intent, &who, &s.on, &s.line, &s.byPlan, &leaf, &s.controlled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading target %d: %w", task.ID, err)
	}
	s.free = who == "" && status == "todo"
	if !leaf || s.workbench == 0 || !s.byPlan && !s.free {
		return nil, nil
	}
	s.stale = task.staleFor(s.intent, PlanMark{Line: s.line, Held: s.byPlan})
	if of, ok := strings.CutPrefix(s.line, PlanReleased); ok && !s.byPlan {
		s.line, s.pending, s.pendingOf = "", true, of
	}
	return &s, nil
}

// planTakenOn reports that a session has taskID, or that a start was claimed
// for it just now, by the drive's own rule (watchmanEligibleLeavesOn), or that
// a session works a group it is in (watchmanGroupTakenOn). The goal of those
// groups is the outermost armed target, as in the drive; with none armed, the
// nearest goal, else the topmost target.
func planTakenOn(ctx context.Context, q Querier, taskID int64, now time.Time) (taken bool, err error) {
	var goal int64
	if err := q.QueryRowContext(ctx, watchmanUpCTE+` SELECT COALESCE(
			(SELECT up.id FROM up JOIN watchman_arming a ON a.scope = 'target' AND a.ref_id = up.id ORDER BY up.depth DESC LIMIT 1),
			(SELECT up.id FROM up JOIN watchman_goals g ON g.target_id = up.id ORDER BY up.depth LIMIT 1),
			(SELECT id FROM up ORDER BY depth DESC LIMIT 1))`, taskID).Scan(&goal); err != nil {
		return false, fmt.Errorf("reading the goal of target %d: %w", taskID, err)
	}
	if taken, err := watchmanGroupTakenOn(ctx, q, goal, taskID, now); err != nil || taken {
		return taken, err
	}
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM terminal_sessions ts WHERE ts.target_id = ?1 AND `+watchmanHoldsWorkSQL+` AND ts.`+NotDeletingSQL+`)
			OR EXISTS (SELECT 1 FROM watchman_starts st WHERE st.target_id = ?1 AND st.started_at > ?3)`,
		taskID, nil, wmTime( // ?3 is watchmanHoldsWorkSQL's; no ?2 here
			now.Add(-WatchmanStartInFlight))).Scan(&taken); err != nil {
		return false, fmt.Errorf("reading who has target %d: %w", taskID, err)
	}
	return taken, nil
}

// planChangeOn is what the plan changes on task now: due says it changes
// something, next is the wait to hold it with, nil to free it or, with s.noted,
// to store s.line for the owner's pending release: the task's line when he
// released it from this plan task, else "", as the release is spent. A hold is
// made or moved only on a task under Watchman's control, and made only on one
// that nobody has and that the owner did not release from this very line; the
// one a plan set ends anywhere once its target is finished. Under Watchman's
// control a stale look changes nothing: the next one judges. open is openTargets
// of the caller's look.
func (db *DB) planChangeOn(ctx context.Context, q Querier, open openTargets, task PlanTask, now time.Time) (s *planHoldState, next *PlanWait, due bool, err error) {
	if s, err = planHoldStateOn(ctx, q, task); err != nil || s == nil {
		return s, nil, false, err
	}
	if !s.controlled {
		if s.byPlan {
			due, err = planHoldOverOn(ctx, q, task.ID)
		}
		return s, nil, due, err
	}
	if s.stale {
		return s, nil, false, nil
	}
	if s.pending {
		if plan, n, _ := PlanRef(s.pendingOf); plan == task.Plan && n == task.Task {
			s.line, s.noted = task.Line, true
			return s, nil, true, nil
		}
	}
	if !s.byPlan && s.line != "" && s.line == task.Line {
		return s, nil, false, nil
	}
	if next, err = firstPlanWaitOn(ctx, q, open, task, s.workbench); err != nil {
		return s, nil, false, err
	}
	if s.byPlan {
		return s, next, next == nil || next.Target != s.on || task.Line != s.line, nil
	}
	if next == nil {
		s.noted = s.pending
		return s, nil, s.noted, nil
	}
	s.taken, err = planTakenOn(ctx, q, task.ID, now)
	return s, next, !s.taken, err
}

// PlanHoldsDue reports that SetPlanHoldsTx would change something, so that a
// pass with nothing to do takes no write lock; open is that function's when it
// would not. It reads one moment, so that a hold committed meanwhile is seen
// with every task or with none.
func (db *DB) PlanHoldsDue(ctx context.Context, tasks []PlanTask, now time.Time) (due bool, open []int64, err error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, nil, fmt.Errorf("opening the look at the plan holds: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	seen := openTargets{}
	for _, task := range tasks {
		s, _, due, err := db.planChangeOn(ctx, tx, seen, task, now)
		if err != nil || due {
			return due, nil, err
		}
		if s != nil && s.postpones() {
			return false, planTaskIDs(tasks), nil
		}
		if s.open() {
			open = append(open, task.ID)
		}
	}
	return false, open, nil
}

func planTaskIDs(tasks []PlanTask) []int64 {
	ids := make([]int64, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, task.ID)
	}
	return ids
}

// SetPlanHoldsTx makes each of tasks wait for the first of its waits that is
// not finished and does not wait for it in turn; with none left it ends the
// hold a plan set before. Everything is read again here: only a leaf in `todo`
// with no hold, or one that a plan holds, is written, so the hold of an agent
// or of the owner stays, and so does the owner's release of a task from the
// line it still has, and so does what another writer made of a task since the
// plan was read (PlanTask.staleFor); where that is a hold, nothing at all is
// written and every task is open (postpones). First the holds the plan no
// longer names let go and move or end, then the new ones come, so a dependency that was turned round
// closes no circle. The hold is the `blocked` status with the step, or the step
// alone on a board where the owner turned `blocked` off. set counts the holds
// made or moved. open are the tasks whose need of a hold was not judged
// (planHoldState.open): nothing may start them on the word of this look.
func (db *DB) SetPlanHoldsTx(ctx context.Context, tx *sql.Tx, tasks []PlanTask, now time.Time) (set int, open []int64, err error) {
	var held, free []PlanTask
	var letGo []int64
	for _, task := range tasks {
		s, err := planHoldStateOn(ctx, tx, task)
		switch {
		case err != nil:
			return 0, nil, err
		case s == nil:
			open = append(open, task.ID)
			continue
		case !s.byPlan:
			free = append(free, task)
			continue
		}
		if s.postpones() {
			return 0, planTaskIDs(tasks), nil
		}
		held = append(held, task)
		if s.controlled && !slices.ContainsFunc(task.Waits, func(w PlanWait) bool { return w.Target == s.on && task.holds(w) }) {
			letGo = append(letGo, task.ID)
		}
	}
	for _, id := range letGo {
		if _, err := tx.ExecContext(ctx, `UPDATE targets SET blocked_on = NULL WHERE id = ?`, id); err != nil {
			return 0, nil, fmt.Errorf("letting the plan hold of target %d go: %w", id, err)
		}
	}
	seen := openTargets{} // holding or freeing a task finishes none
	for _, task := range slices.Concat(held, free) {
		s, next, due, err := db.planChangeOn(ctx, tx, seen, task, now)
		if err != nil {
			return 0, nil, err
		}
		if s.open() {
			open = append(open, task.ID)
		}
		switch {
		case !due:
			continue
		case s.noted:
			if _, err := tx.ExecContext(ctx, `UPDATE targets SET blocked_plan_line = ? WHERE id = ?`, s.line, task.ID); err != nil {
				return 0, nil, fmt.Errorf("noting the released line of target %d: %w", task.ID, err)
			}
			continue
		case next == nil:
			if _, err := db.SettleBlockTx(tx, task.ID, ActorSystem, 0, "", now); err != nil {
				return 0, nil, err
			}
			continue
		case s.byPlan && next.Target == s.on: // the same hold by a line that reads otherwise now
			if _, err := tx.ExecContext(ctx, `UPDATE targets SET blocked_step = ?, blocked_why = ?, blocked_plan_line = ? WHERE id = ?`,
				task.step(*next), task.why(*next), task.Line, task.ID); err != nil {
				return 0, nil, fmt.Errorf("updating the plan hold of target %d: %w", task.ID, err)
			}
			continue
		}
		if !s.byPlan {
			if err := db.blockForPlanTx(tx, task.ID, s.workbench); err != nil {
				return 0, nil, err
			}
		}
		if err := db.SetTargetPlanHoldTx(tx, task.ID, task.Line, &TargetBlock{Who: "task", On: next.Target, Step: task.step(*next), Why: task.why(*next), At: &now}); err != nil {
			return 0, nil, err
		}
		set++
	}
	return set, open, nil
}

// blockForPlanTx moves taskID to `blocked` where the board has it; before the
// step is stored, since the status change empties that.
//
// The rollup would carry the status to the targets above. Where that would
// move one the owner moved last, his board move wins: the status is not
// written, and the step alone holds the task, as on a board with no `blocked`.
// Both run in write transactions, so his move is either seen here or comes
// after the hold and stands. A later pass finds the hold and writes nothing,
// after a restart too.
func (db *DB) blockForPlanTx(tx *sql.Tx, taskID, workbench int64) error {
	board, err := getBoardColumnsOn(tx, workbench)
	if err != nil || board.IsHidden("blocked") {
		return err
	}
	var before int64
	if err := tx.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM target_status_history`).Scan(&before); err != nil {
		return fmt.Errorf("reading the status history: %w", err)
	}
	if _, err := tx.Exec(`SAVEPOINT plan_block`); err != nil {
		return fmt.Errorf("opening the plan hold savepoint: %w", err)
	}
	if err := db.UpdateTargetStatusAsTx(tx, int(taskID), "blocked", ActorSystem); err != nil {
		return err // the caller rolls the whole transaction back
	}
	var overOwner bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM target_status_history h
		WHERE h.id > ?1 AND h.from_status IS NOT NULL AND h.target_id <> ?2
		  AND (SELECT p.actor = ?3 AND p.from_status IS NOT NULL FROM target_status_history p
		       WHERE p.target_id = h.target_id AND p.id <= ?1 ORDER BY p.id DESC LIMIT 1))`,
		before, taskID, ActorOwner).Scan(&overOwner); err != nil {
		return fmt.Errorf("reading what the plan hold on target %d moved: %w", taskID, err)
	}
	if overOwner {
		if _, err := tx.Exec(`ROLLBACK TO plan_block`); err != nil {
			return fmt.Errorf("undoing the status of the plan hold on target %d: %w", taskID, err)
		}
	}
	if _, err := tx.Exec(`RELEASE plan_block`); err != nil {
		return fmt.Errorf("releasing the plan hold savepoint: %w", err)
	}
	return nil
}

// openTargets keeps the workbench of each target asked for in one look, 0 for
// one that is finished, gone or on none, so that the tasks of a plan that wait
// for the same ones read them once.
type openTargets map[int64]int64

func (o openTargets) on(ctx context.Context, q Querier, id int64) (workbench int64, err error) {
	workbench, known := o[id]
	if known {
		return workbench, nil
	}
	err = q.QueryRowContext(ctx, `SELECT COALESCE(project_id, 0) FROM targets WHERE id = ? AND status NOT IN ('done', 'dismissed')`, id).Scan(&workbench)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("reading target %d: %w", id, err)
	}
	o[id] = workbench
	return workbench, nil
}

func firstPlanWaitOn(ctx context.Context, q Querier, open openTargets, task PlanTask, workbench int64) (*PlanWait, error) {
	for _, w := range task.Waits {
		if !task.holds(w) {
			continue
		}
		if on, err := open.on(ctx, q, w.Target); err != nil {
			return nil, err
		} else if on != workbench {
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
