package watchmanact

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"maps"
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

// planTextMax bounds the text of a plan in a log line, in characters, and
// planLineMax the dependencies spelled out in a stored line, in bytes.
const (
	planTextMax = 120
	planLineMax = 200
)

// SetPlanHolds holds every leaf that waits for another by its plan on the first
// unfinished one, and moves or ends the holds it set before where the plan says
// otherwise now. It looks over all the work rootID is part of (db.PlanRoot),
// since a task may wait for one beside its group, or beside itself when it was
// handed over alone, and writes only on tasks under Watchman's control
// (WATCHMAN-04). A hold of an agent or of the owner is never touched, and a
// task the owner released from its line stays free until that line changes
// (db.SetPlanHoldsTx). The plans are read before the write transaction, each in
// the folder nearest to the task that has it (planCopies); one that no folder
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
	for _, line := range waits.gaps {
		log.Print(line)
	}
	set, _, err = waits.write(d, time.Now(), waits.order...)
	return set, err
}

// HoldPlanTasks is SetPlanHolds over the work under Watchman, that of an armed
// session too, run by the daemon right before the drive: it holds the tasks
// whose hold is missing (their maker died before it set one, their intent
// changed, the owner made them), so the drive does not start them. checked is
// the intent of each task it judged and whose holds are stored: the drive
// starts no other task of a plan (Drive), so neither a failure here, which is
// logged, nor a change since lets one start before the tasks it waits for. A
// task that has no hold only because somebody has it, or because it is not
// under Watchman, is not among them: either may be over when the drive looks.
func (t *Twin) HoldPlanTasks(ctx context.Context) (checked map[int64]string) {
	checked, _, err := t.holdPlanTasks(ctx)
	if err != nil && ctx.Err() == nil {
		log.Printf("watchman twin: holds from the plan: %v", err)
	}
	return checked
}

// holdPlanTasks goes on past a target that fails.
func (t *Twin) holdPlanTasks(ctx context.Context) (checked map[int64]string, set int, err error) {
	scopes, err := t.d.DB.PlanHoldScopes(ctx)
	if err != nil {
		return nil, 0, err
	}
	checked = map[int64]string{}
	done := map[int64]bool{} // by root
	var errs []error
	for _, target := range scopes {
		if ctx.Err() != nil {
			break
		}
		n, err := t.holdPlanTasksUnder(ctx, target, done, checked)
		set += n
		if err != nil {
			errs = append(errs, fmt.Errorf("target %d: %w", target, err))
		}
	}
	return checked, set, errors.Join(errs...)
}

// holdPlanTasksUnder leaves alone, with no plan read, a target with no task
// that a plan holds or that is free and names one: there is nothing to end, and
// nothing the drive could start too early.
func (t *Twin) holdPlanTasksUnder(ctx context.Context, targetID int64, done map[int64]bool, checked map[int64]string) (int, error) {
	d := t.d.DB
	root, err := d.PlanRoot(ctx, targetID)
	if err != nil || done[root] {
		return 0, err
	}
	targets, err := d.PlanTargets(ctx, targetID)
	if err != nil || !slices.ContainsFunc(targets, planJudges) {
		return 0, err
	}
	done[root] = true
	waits, err := readPlanWaits(ctx, d, root)
	if err != nil {
		return 0, err
	}
	for _, line := range waits.gaps {
		if !slices.Contains(t.planGaps[root], line) {
			log.Print(line)
		}
	}
	if t.planGaps == nil {
		t.planGaps = map[int64][]string{}
	}
	t.planGaps[root] = waits.gaps
	set, open, err := waits.write(d, t.d.Clock(), waits.order...)
	if err != nil {
		return 0, err
	}
	maps.Copy(checked, waits.judged)
	for _, id := range open {
		delete(checked, id)
	}
	return set, nil
}

// planJudges reports a leaf that a plan holds or may hold: one in `todo` that
// nothing holds and that names a task of a plan, or whose release by the owner
// has no line yet.
func planJudges(t db.PlanTarget) bool {
	_, ok := planOf(t.Intent)
	return t.Leaf && (t.ByPlan || !t.Held && t.Status == "todo" && (ok || t.ReleasePending))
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
// leaf that is free or held by a plan (planJudges), in id order, the targets it
// waits for, finished ones too: the write judges which are open. judged is the
// intent of each such leaf, those included that by lacks because their plan
// cannot be read or has no such task; gaps is a log line on each of these, and
// on each task whose "Depends on:" line was not understood.
type planWaits struct {
	order  []int64
	by     map[int64]db.PlanTask
	judged map[int64]string
	gaps   []string
}

// planTask names a task of a plan file.
type planTask struct {
	plan string
	n    int
}

// planOf reads the plan task an intent names.
func planOf(intent string) (planTask, bool) {
	file, n, ok := db.PlanRef(intent)
	return planTask{plan: file, n: n}, ok
}

func readPlanWaits(ctx context.Context, d *db.DB, rootID int64) (planWaits, error) {
	waits := planWaits{by: map[int64]db.PlanTask{}, judged: map[int64]string{}}
	targets, err := d.PlanTargets(ctx, rootID)
	if err != nil {
		return waits, err
	}
	of := map[planTask][]int64{} // the targets of a plan task
	var leaves []db.PlanTarget
	for _, t := range targets {
		if task, ok := planOf(t.Intent); ok {
			of[task] = append(of[task], t.ID)
		}
		if planJudges(t) {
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
	counts, circles := newPlanCopies(rootID, targets, folders, of).choose(targets, leaves)
	unread := map[string][]string{} // the leaves of each plan that no folder has
	for _, t := range leaves {
		named, ok := planOf(t.Intent)
		if !ok { // the hold or the release is of a plan its intent does not name any more
			waits.order = append(waits.order, t.ID)
			waits.by[t.ID] = db.PlanTask{ID: t.ID}
			continue
		}
		waits.judged[t.ID] = t.Intent
		plan := counts[t.ID]
		if plan == nil {
			unread[named.plan] = append(unread[named.plan], fmt.Sprintf("#%d", t.ID))
			continue
		}
		task, ok := plan.tasks[named.n]
		if !ok {
			waits.gaps = append(waits.gaps, fmt.Sprintf("watchman: the plan %q has no Task %d, which #%d names: no new hold is set on it", named.plan, named.n, t.ID))
			continue
		}
		if task.Unread != "" {
			waits.gaps = append(waits.gaps, fmt.Sprintf("watchman: what Task %d (#%d) of the plan %q depends on is not understood, so it waits for nothing: %q",
				named.n, t.ID, named.plan, textutil.Truncate(task.Unread, planTextMax, "…")))
		}
		waits.order = append(waits.order, t.ID)
		waits.by[t.ID] = db.PlanTask{ID: t.ID, Plan: named.plan, Task: named.n,
			Line: plan.line(named), Waits: plan.waits(named.plan, task, of), Circles: circles}
	}
	for _, plan := range slices.Sorted(maps.Keys(unread)) {
		waits.gaps = append(waits.gaps, fmt.Sprintf("watchman: the plan %q of %s cannot be read: the holds of these tasks stay as they are", plan, strings.Join(unread[plan], ", ")))
	}
	return waits, nil
}

// planFile is a plan as the holds read it.
type planFile struct {
	tasks   map[int]plantask.Task
	targets []db.PlanWait  // those of its tasks, by task number
	ids     []int64        // of targets
	before  map[int]string // a hash of the numbers below each task's that depends on all of them
}

// readPlanFile reads the plan file in folder; nil when it is not there or not
// readable. of holds the targets of each plan task.
func readPlanFile(folder, file string, of map[planTask][]int64) *planFile {
	text, err := plantask.Read(folder, file)
	if err != nil {
		return nil
	}
	tasks := plantask.Tasks(text)
	p := &planFile{tasks: make(map[int]plantask.Task, len(tasks)), before: map[int]string{}}
	for _, t := range tasks {
		p.tasks[t.N] = t
	}
	before := sha256.New()
	for _, n := range slices.Sorted(maps.Keys(p.tasks)) {
		p.targets = appendWaits(p.targets, n, of[planTask{file, n}])
		p.ids = append(p.ids, of[planTask{file, n}]...)
		if p.tasks[n].All {
			p.before[n] = fmt.Sprintf("%x", before.Sum(nil))
		}
		fmt.Fprintf(before, "%d ", n)
	}
	return p
}

// planCopies finds the copy of a plan that counts for a task. Each lane works
// in a checkout of its own, and their copies differ, so the lane nearest to the
// task counts: a session bound to the task, then to its group, then elsewhere
// in that group, and so on up to the root; the newest first among equals, and
// the workbench's own folders after every session.
type planCopies struct {
	root    int64
	parent  map[int64]int64
	folders []db.PlanFolder
	targets map[planTask][]int64
	read    map[[2]string]*planFile // by folder and plan; nil: not there
}

func newPlanCopies(root int64, targets []db.PlanTarget, folders []db.PlanFolder, of map[planTask][]int64) *planCopies {
	c := &planCopies{root: root, parent: make(map[int64]int64, len(targets)), folders: folders, targets: of, read: map[[2]string]*planFile{}}
	for _, t := range targets {
		if t.ID != root {
			c.parent[t.ID] = t.Parent
		}
	}
	return c
}

// up are id and the targets above it, to the root.
func (c *planCopies) up(id int64) (out []int64) {
	for id != 0 && !slices.Contains(out, id) {
		out = append(out, id)
		id = c.parent[id]
	}
	return out
}

// choose finds the copy that counts for each target that names a task of the
// plans of leaves, and the circles these targets are in (db.PlanTask.Circles).
// Each of them waits by the line of its own copy, one that nothing is judged
// about now, such as one a session works on, too. A finished target waits for
// nothing, so it closes no circle, and neither does a plan task with no target.
func (c *planCopies) choose(targets, leaves []db.PlanTarget) (counts map[int64]*planFile, circles map[int64]int) {
	plans := map[string]bool{}
	for _, t := range leaves {
		if named, ok := planOf(t.Intent); ok {
			plans[named.plan] = true
		}
	}
	counts = map[int64]*planFile{}
	var nodes []plantask.Node
	for _, t := range targets {
		named, ok := planOf(t.Intent)
		if !ok || !plans[named.plan] {
			continue
		}
		plan := c.of(t, named)
		if plan == nil {
			continue
		}
		counts[t.ID] = plan
		if t.Status == "done" || t.Status == "dismissed" {
			continue
		}
		if task, ok := plan.tasks[named.n]; ok {
			nodes = append(nodes, plan.node(t.ID, named.plan, task, c.targets))
		}
	}
	return counts, plantask.Circles(nodes)
}

// of is the copy of the plan of named that counts for t, nil when no folder has
// one. While t is released from a line (db.PlanTarget.Released), the nearest
// copy that still has the line counts before any other, however far it is: a
// session that starts or ends does not take the owner's release back. So a
// stale copy can keep a release alive after the lane's own plan changed, which
// errs towards the owner.
func (c *planCopies) of(t db.PlanTarget, named planTask) *planFile {
	type ranked struct {
		path string
		rank int
	}
	above := c.up(t.ID)
	folders := make([]ranked, 0, len(c.folders))
	for _, f := range c.folders {
		from := f.Target
		if from == 0 {
			from = c.root
		}
		level := len(above)
		for _, id := range c.up(from) {
			if i := slices.Index(above, id); i >= 0 {
				level = i
				break
			}
		}
		rank := 2*level + 1
		if level < len(above) && above[level] == f.Target {
			rank--
		}
		folders = append(folders, ranked{f.Path, rank})
	}
	slices.SortStableFunc(folders, func(a, b ranked) int { return cmp.Compare(a.rank, b.rank) })

	var nearest *planFile
	for _, f := range folders {
		key := [2]string{f.path, named.plan}
		plan, read := c.read[key]
		if !read {
			plan = readPlanFile(f.path, named.plan, c.targets)
			c.read[key] = plan
		}
		if plan == nil {
			continue
		}
		if t.Released == "" || plan.line(named) == t.Released {
			return plan
		}
		if nearest == nil {
			nearest = plan
		}
	}
	return nearest
}

func appendWaits(to []db.PlanWait, task int, ids []int64) []db.PlanWait {
	for _, id := range ids {
		to = append(to, db.PlanWait{Target: id, Task: task})
	}
	return to
}

// below is how many of p.targets are of a task with a lower number than n.
func (p *planFile) below(n int) int {
	i, _ := slices.BinarySearchFunc(p.targets, n, func(w db.PlanWait, task int) int { return cmp.Compare(w.Task, task) })
	return i
}

// node is target id, one of task t of the plan file, for plantask.Circles.
func (p *planFile) node(id int64, file string, t plantask.Task, of map[planTask][]int64) plantask.Node {
	if t.All {
		return plantask.Node{ID: id, Before: p.ids[:p.below(t.N)]}
	}
	node := plantask.Node{ID: id}
	for _, n := range t.DependsOn {
		node.On = append(node.On, of[planTask{file, n}]...)
	}
	return node
}

// waits are the targets t of the plan file waits for. The tasks that depend on
// all before them share one list.
func (p *planFile) waits(file string, t plantask.Task, of map[planTask][]int64) (on []db.PlanWait) {
	if t.All {
		n := p.below(t.N)
		return p.targets[:n:n]
	}
	for _, n := range t.DependsOn {
		on = appendWaits(on, n, of[planTask{file, n}])
	}
	return on
}

// line is db.PlanTask.Line, "" when the plan has no such task: it stays the
// same as long as the target names the same task of the same plan and that task
// depends on the same ones.
func (p *planFile) line(named planTask) string {
	t, ok := p.tasks[named.n]
	if !ok {
		return ""
	}
	on := "all " + p.before[named.n]
	if !t.All {
		on = strings.Trim(fmt.Sprint(slices.Sorted(slices.Values(t.DependsOn))), "[]")
	}
	if len(on) > planLineMax {
		on = fmt.Sprintf("%x", sha256.Sum256([]byte(on)))
	}
	return fmt.Sprintf("%s#%d: %s", named.plan, named.n, on)
}

// write stores what w says about tasks, in one transaction, or in none when it
// changes nothing; a task w says nothing about is left as it is. open is that
// of db.SetPlanHoldsTx.
func (w planWaits) write(d *db.DB, now time.Time, tasks ...int64) (set int, open []int64, err error) {
	ctx := context.Background() // short, and not to be cut in the middle
	var plan []db.PlanTask
	for _, id := range tasks {
		if task, ok := w.by[id]; ok {
			plan = append(plan, task)
		}
	}
	if due, open, err := d.PlanHoldsDue(ctx, plan, now); err != nil || !due {
		return 0, open, err
	}
	err = d.WithTx(func(tx *sql.Tx) error {
		set, open, err = d.SetPlanHoldsTx(ctx, tx, plan, now)
		return err
	})
	if err != nil {
		return 0, nil, fmt.Errorf("holding the tasks of a plan: %w", err)
	}
	return set, open, nil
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
		_, _, err := waits.write(d, now, id)
		return err
	}
	return d.WithTx(func(tx *sql.Tx) error { return d.EndPlanHoldTx(ctx, tx, id, now) })
}
