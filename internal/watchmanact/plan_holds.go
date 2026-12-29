package watchmanact

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/plantask"
	"watchtower/internal/textutil"
)

// Holds from the plan (spec 2026-12-29-watchman-manager §4.4): a task whose
// intent names a plan task waits for the targets of the tasks that one
// depends on, so the drive does not start it before them. Only the "Depends
// on:" lines count; Watchman never guesses from file names (D15).

// planWhyMax bounds the reason of a hold, in characters.
const planWhyMax = 300

// SetPlanHolds holds every leaf that waits for another by its plan on the first
// unfinished one, and moves or ends the holds it set before where the plan says
// otherwise now. It looks over all the work rootID is part of (db.PlanRoot),
// since a task may wait for one beside its group, and writes only on tasks
// under Watchman's control (WATCHMAN-04); a hold of an agent or of the owner is
// never touched (db.SetPlanHoldsTx). The plans are read before the write
// transaction, in the first of db.PlanFolders that has them; one that no folder
// has changes nothing and is logged. set counts the holds made or moved.
func SetPlanHolds(ctx context.Context, d *db.DB, rootID int64) (set int, err error) {
	root, err := d.PlanRoot(ctx, rootID)
	if err != nil {
		return 0, err
	}
	waits, err := readPlanWaits(ctx, d, root)
	if err != nil {
		return 0, err
	}
	if line := waits.unreadLine(); line != "" {
		log.Print(line)
	}
	return waits.write(d, time.Now(), waits.order...)
}

// HoldPlanTasks is SetPlanHolds over the armed targets, run by the daemon right
// before the drive: it holds the tasks whose hold is missing (their maker died
// before it set one, their intent changed, the owner made them), so the drive
// does not start them. Failures are logged; the next pass tries again.
func (t *Twin) HoldPlanTasks(ctx context.Context) {
	if _, err := t.holdPlanTasks(ctx); err != nil && ctx.Err() == nil {
		log.Printf("watchman twin: holds from the plan: %v", err)
	}
}

// holdPlanTasks goes on past a target that fails.
func (t *Twin) holdPlanTasks(ctx context.Context) (set int, err error) {
	armed, err := t.d.DB.WatchmanArmedTargets()
	if err != nil {
		return 0, err
	}
	done := map[int64]bool{} // by root
	var errs []error
	for _, a := range armed {
		if ctx.Err() != nil {
			break
		}
		n, err := t.holdPlanTasksUnder(ctx, a.TargetID, done)
		set += n
		if err != nil {
			errs = append(errs, fmt.Errorf("target %d: %w", a.TargetID, err))
		}
	}
	return set, errors.Join(errs...)
}

// holdPlanTasksUnder leaves alone, with no plan read, a target with no free
// task that names one: there is nothing the drive could start too early.
func (t *Twin) holdPlanTasksUnder(ctx context.Context, targetID int64, done map[int64]bool) (int, error) {
	d := t.d.DB
	targets, err := d.PlanTargets(ctx, targetID)
	if err != nil || !slices.ContainsFunc(targets, freePlanTask) {
		return 0, err
	}
	root, err := d.PlanRoot(ctx, targetID)
	if err != nil || done[root] {
		return 0, err
	}
	done[root] = true
	waits, err := readPlanWaits(ctx, d, root)
	if err != nil {
		return 0, err
	}
	line := waits.unreadLine()
	if line != "" && line != t.unreadPlans[root] {
		log.Print(line)
	}
	if t.unreadPlans == nil {
		t.unreadPlans = map[int64]string{}
	}
	t.unreadPlans[root] = line
	return waits.write(d, t.d.Clock(), waits.order...)
}

// freePlanTask reports a leaf in `todo` that nothing holds and that names a
// task of a plan.
func freePlanTask(t db.PlanTarget) bool {
	_, ok := planOf(t.Intent)
	return ok && t.Leaf && !t.Held && t.Status == "todo"
}

// SetPlanHoldsOver is SetPlanHolds for the goals the targets just created are
// under. Work that is not handed to Watchman is left alone (WATCHMAN-04).
func SetPlanHoldsOver(ctx context.Context, d *db.DB, created []int64) error {
	done := map[int64]bool{}
	for _, id := range created {
		t, err := d.GetTargetByID(int(id))
		if err != nil {
			return fmt.Errorf("reading target %d: %w", id, err)
		}
		if _, _, ok := plantask.Ref(t.Intent); !ok {
			continue
		}
		goal, err := db.WatchmanGoalFor(ctx, d, id)
		if err != nil {
			return err
		}
		if armed, err := db.WatchmanGoalArmed(ctx, d, cmp.Or(goal, id)); err != nil {
			return err
		} else if !armed {
			continue
		}
		root, err := d.PlanRoot(ctx, id)
		if err != nil {
			return err
		}
		if done[root] {
			continue
		}
		done[root] = true
		if _, err := SetPlanHolds(ctx, d, root); err != nil {
			return err
		}
	}
	return nil
}

// planWaits is what the plans say about the leaves under one root: for each
// leaf that is free or held by a plan, in id order, the targets it waits for,
// in the order of its line, finished ones too: the write judges which are open.
type planWaits struct {
	order  []int64
	by     map[int64][]db.PlanWait
	unread map[string][]int64 // the leaves of each plan that no folder has
}

// unreadLine is the log line on the plans that could not be read, "" when all
// were.
func (w planWaits) unreadLine() string {
	var parts []string
	for _, plan := range slices.Sorted(maps.Keys(w.unread)) {
		var tasks []string
		for _, id := range w.unread[plan] {
			tasks = append(tasks, fmt.Sprintf("#%d", id))
		}
		parts = append(parts, fmt.Sprintf("the plan %q of %s", plan, strings.Join(tasks, ", ")))
	}
	if len(parts) == 0 {
		return ""
	}
	return "watchman: " + strings.Join(parts, "; ") + " cannot be read: the holds of these tasks stay as they are"
}

// planTask names a task of a plan file.
type planTask struct {
	plan string
	n    int
}

// planOf reads the plan task an intent names.
func planOf(intent string) (planTask, bool) {
	file, n, ok := plantask.Ref(intent)
	return planTask{plan: path.Clean(file), n: n}, ok
}

func readPlanWaits(ctx context.Context, d *db.DB, rootID int64) (planWaits, error) {
	waits := planWaits{by: map[int64][]db.PlanWait{}, unread: map[string][]int64{}}
	targets, err := d.PlanTargets(ctx, rootID)
	if err != nil {
		return waits, err
	}
	of := map[planTask][]int64{} // the targets of a plan task
	var leaves []db.PlanTarget
	for _, t := range targets {
		task, ok := planOf(t.Intent)
		if !ok {
			continue
		}
		of[task] = append(of[task], t.ID)
		if t.Leaf && t.ByPlan || freePlanTask(t) {
			leaves = append(leaves, t)
		}
	}
	if len(leaves) == 0 {
		return waits, nil
	}
	folders, err := d.PlanFolders(ctx, rootID)
	if err != nil {
		return waits, err
	}
	plans := map[string]map[int][]int{}
	for _, t := range leaves {
		task, _ := planOf(t.Intent)
		plan, read := plans[task.plan]
		if !read {
			plan = readPlanDepends(folders, task.plan)
			plans[task.plan] = plan
		}
		if plan == nil {
			waits.unread[task.plan] = append(waits.unread[task.plan], t.ID)
			continue
		}
		depends, ok := plan[task.n]
		if !ok {
			continue
		}
		var on []db.PlanWait
		for _, n := range depends {
			if planReaches(plan, n, task.n) {
				continue
			}
			for _, id := range of[planTask{task.plan, n}] {
				on = append(on, db.PlanWait{Target: id, Step: fmt.Sprintf("Finish Task %d (#%d)", n, id),
					Why: textutil.Truncate(fmt.Sprintf("Task %d depends on Task %d in the plan %s", task.n, n, task.plan), planWhyMax, "…")})
			}
		}
		waits.order = append(waits.order, t.ID)
		waits.by[t.ID] = on
	}
	return waits, nil
}

// readPlanDepends reads the plan file in the first of folders that has it:
// what each of its tasks depends on. nil when none has.
func readPlanDepends(folders []string, file string) map[int][]int {
	for _, folder := range folders {
		text, err := plantask.Read(folder, file)
		if err != nil {
			continue // not here, or not readable: the next folder may have it
		}
		depends := map[int][]int{}
		for _, t := range plantask.Tasks(text) {
			depends[t.N] = t.DependsOn
		}
		return depends
	}
	return nil
}

// planReaches reports that task from depends on task to, directly or through
// others, or is it: a line that closes such a circle holds nothing.
func planReaches(plan map[int][]int, from, to int) bool {
	seen, next := map[int]bool{}, []int{from}
	for len(next) > 0 {
		n := next[len(next)-1]
		next = next[:len(next)-1]
		if n == to {
			return true
		}
		if !seen[n] {
			seen[n] = true
			next = append(next, plan[n]...)
		}
	}
	return false
}

// write stores what w says about tasks, in one transaction, or in none when it
// changes nothing; a task w says nothing about is left as it is.
func (w planWaits) write(d *db.DB, now time.Time, tasks ...int64) (set int, err error) {
	ctx := context.Background() // short, and not to be cut in the middle
	var plan []db.PlanTask
	for _, id := range tasks {
		if on, ok := w.by[id]; ok {
			plan = append(plan, db.PlanTask{ID: id, Waits: on})
		}
	}
	if due, err := d.PlanHoldsDue(ctx, plan, now); err != nil || !due {
		return 0, err
	}
	err = d.WithTx(func(tx *sql.Tx) error {
		set, err = d.SetPlanHoldsTx(ctx, tx, plan, now)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("holding the tasks of a plan: %w", err)
	}
	return set, nil
}

// planHolds goes on where a hold from a plan is over: the task waits for the
// next unfinished one its line names, or is free; it is free too when the plan
// cannot be read any more. No line is typed: nobody works on such a task yet.
// A hold set before a Take back only ends, since it is Watchman's own.
func (p *blockPass) planHolds(ctx context.Context) {
	d, now := p.t.d.DB, p.t.d.Clock()
	ids, err := d.EndedPlanHolds(ctx, p.t.planHoldsAfter, blocksPerPass)
	if err != nil {
		logBlocks(err)
		return
	}
	p.t.planHoldsAfter = behind(ids, blocksPerPass)
	plans := map[int64]planWaits{} // by root
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		logBlocks(planHoldOver(ctx, d, plans, id, now))
	}
}

func planHoldOver(ctx context.Context, d *db.DB, plans map[int64]planWaits, id int64, now time.Time) error {
	root, err := d.PlanRoot(ctx, id)
	if err != nil {
		return err
	}
	waits, ok := plans[root]
	if !ok {
		if waits, err = readPlanWaits(ctx, d, root); err != nil {
			return err
		}
		plans[root] = waits
	}
	if _, ok := waits.by[id]; ok {
		_, err := waits.write(d, now, id)
		return err
	}
	return d.WithTx(func(tx *sql.Tx) error { return d.EndPlanHoldTx(ctx, tx, id, now) })
}
