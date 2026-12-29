package watchmanact

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"path"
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

// SetPlanHolds holds every leaf under rootID that waits for another by its
// plan on the first unfinished one, and moves or ends the holds it set before
// where the plan says otherwise now. A hold of an agent or of the owner is
// never touched (db.HoldForPlanTx). The plans are read before the write
// transaction, in the first of db.PlanFolders that has them; one that is found
// nowhere, or that has no such task, changes nothing. set counts the holds
// made or moved.
func SetPlanHolds(ctx context.Context, d *db.DB, rootID int64) (set int, err error) {
	waits, err := readPlanWaits(ctx, d, rootID)
	if err != nil {
		return 0, err
	}
	return waits.write(d, time.Now(), waits.order...)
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
// leaf whose hold may change, in id order, the open targets it waits for, in
// the order of its line.
type planWaits struct {
	order []int64
	by    map[int64][]db.PlanWait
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
	waits := planWaits{by: map[int64][]db.PlanWait{}}
	targets, err := d.PlanTargets(ctx, rootID)
	if err != nil {
		return waits, err
	}
	open := map[planTask][]int64{} // the unfinished targets of a plan task
	var leaves []db.PlanTarget
	for _, t := range targets {
		task, ok := planOf(t.Intent)
		if !ok {
			continue
		}
		if t.Status != "done" && t.Status != "dismissed" {
			open[task] = append(open[task], t.ID)
		}
		if t.Leaf && (t.ByPlan || !t.Held && t.Status == "todo") {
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
		depends, ok := plan[task.n]
		if !ok {
			continue
		}
		var on []db.PlanWait
		for _, n := range depends {
			if planReaches(plan, n, task.n) {
				continue
			}
			for _, id := range open[planTask{task.plan, n}] {
				on = append(on, db.PlanWait{Target: id, Step: fmt.Sprintf("Finish Task %d (#%d)", n, id),
					Why: textutil.Truncate(fmt.Sprintf("Task %d depends on Task %d in the plan %s", task.n, n, task.plan), planWhyMax, "…")})
			}
		}
		if t.ByPlan && len(on) > 0 && on[0].Target == t.On || !t.ByPlan && len(on) == 0 {
			continue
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

// write stores what w says about tasks, in one transaction; a task it says
// nothing about is left as it is.
func (w planWaits) write(d *db.DB, now time.Time, tasks ...int64) (set int, err error) {
	if len(tasks) == 0 {
		return 0, nil
	}
	err = d.WithTx(func(tx *sql.Tx) error {
		for _, id := range tasks {
			on, ok := w.by[id]
			if !ok {
				continue
			}
			held, err := d.HoldForPlanTx(tx, id, on, now)
			if err != nil {
				return err
			}
			if held {
				set++
			}
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("holding the tasks of a plan: %w", err)
	}
	return set, nil
}

// planHolds goes on where a hold from a plan is over: the task waits for the
// next unfinished one its line names, or is free; it is free too when the plan
// cannot be read any more. No line is typed: nobody works on such a task yet.
// A hold set before a Take back ends as well, since it is Watchman's own.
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
	return d.WithTx(func(tx *sql.Tx) error { return d.EndPlanHoldTx(tx, id, now) })
}
