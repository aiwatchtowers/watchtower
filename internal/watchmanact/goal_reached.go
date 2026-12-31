package watchmanact

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/watchmangoal"
)

// When a goal is reached and what that does (watchman mode spec §5): the
// arming of the goal goes back to the owner, the report lands in the goal's
// chat and the owner is told. Nothing is merged and no session is finished
// (WATCHMAN-08).

// Who merges, the values of the auto_merge setting.
const (
	mergeModeOff      = "off"
	mergeModeUmbrella = "umbrella"
	mergeModeAll      = "all"
)

// planState is the goal's plan as read before the model call.
type planState struct {
	target    db.Target
	workbench int64
	mode      string // who merges for the goal: off | umbrella | all
	goalRule  bool   // mode comes from a goal's merge rule, not the project's
	ruleAbove bool   // that rule is only another goal's over this work
	tasks     []db.Target
	sessions  []db.WatchmanGoalWorker // the newest judgeSessionsMax
	workers   []db.WatchmanGoalWorker // all of them
	// arming is the goal's rows at the start of the run: one taken back and
	// armed again while the judge works is not among them and stays, and so
	// does one that left the goal meanwhile (reach reads them again).
	arming []db.WatchmanArming
	// armedAbove is when the target above that covers the goal was armed, as
	// the judge saw it (zero when none): the report's start when the goal had
	// no arming of its own.
	armedAbove time.Time
	// finished: every task is finished, by the merge rule over it.
	finished bool
	// converged are the in_review tasks with an open PR whose review
	// converged and whose merge rule is off, each with the PR's head; prs are those PRs'
	// numbers.
	converged map[int64]string
	prs       []int
	umbrella  string // the target's own branch when it is not the default one
	def       string // the default branch, when it was read
}

// readPlan reads whether the plan is finished. GitHub is asked only when the
// tasks' statuses leave it open; when GitHub cannot be read the run
// fails, so the goal stays due.
func (r *judgeRun) readPlan(ctx context.Context) (planState, error) {
	p := planState{converged: map[int64]string{}}
	tg, err := r.DB.GetTargetByID(int(r.goal.TargetID))
	if err != nil {
		return p, err
	}
	p.target, p.workbench = *tg, tg.WorkbenchID.Int64
	if p.tasks, err = db.WatchmanGoalTasks(ctx, r.DB, r.goal.TargetID); err != nil {
		return p, err
	}
	if p.workers, err = r.DB.WatchmanGoalWorkers(ctx, r.goal.TargetID, -1); err != nil {
		return p, err
	}
	p.sessions = p.workers[max(0, len(p.workers)-judgeSessionsMax):]
	if p.arming, err = db.WatchmanGoalArming(ctx, r.DB, r.goal.TargetID); err != nil {
		return p, err
	}
	if p.armedAbove, err = db.WatchmanArmedAncestorSince(ctx, r.DB, r.goal.TargetID); err != nil {
		return p, err
	}
	if p.workbench != 0 {
		rule, err := r.DB.WatchmanMergeRuleFor(ctx, p.workbench, 0, r.goal.TargetID)
		if err != nil {
			return p, err
		}
		p.mode, p.goalRule, p.ruleAbove = rule.Mode, rule.ByGoal(), rule.Above
	}
	for _, t := range p.tasks {
		if t.Status == "done" {
			continue
		}
		if t.Status != "in_review" || t.Held || p.workbench == 0 {
			return p, nil
		}
		// The rule over the task itself, the one the merge step asks: a goal
		// between this one and the task may narrow it further.
		rule, err := r.DB.WatchmanMergeRuleFor(ctx, p.workbench, 0, int64(t.ID))
		if err != nil {
			return p, err
		}
		if rule.Mode != mergeModeOff {
			return p, nil
		}
	}
	for _, t := range p.tasks {
		if t.Status == "done" {
			continue
		}
		pr, err := r.convergedPR(ctx, p, t)
		if err != nil {
			return p, err
		}
		if pr == nil {
			return p, nil
		}
		p.converged[int64(t.ID)] = pr.HeadOID
		p.prs = append(p.prs, pr.Number)
	}
	if branch := strings.TrimSpace(p.target.Branch); branch != "" && p.workbench != 0 && p.mode != mergeModeOff {
		p.umbrella = branch
		if p.mode == mergeModeAll {
			landed, err := r.umbrellaLanded(ctx, &p, branch)
			if err != nil || !landed {
				return p, err
			}
		}
	}
	p.finished = true
	return p, nil
}

// umbrellaLanded reports whether branch is merged into the default branch
// with no work on it since; the default branch itself always is.
func (r *judgeRun) umbrellaLanded(ctx context.Context, p *planState, branch string) (bool, error) {
	dir, err := goalFolder(ctx, r.DB, p.workbench, p.target.WorkbenchFolderID)
	if err != nil {
		return false, err
	}
	if p.def, err = DefaultBranch(ctx, r.Run, dir); err != nil {
		return false, err
	}
	if branch == p.def {
		p.umbrella = ""
		return true, nil
	}
	merges, err := r.DB.WatchmanTargetMerges(ctx, r.goal.TargetID)
	if err != nil {
		return false, err
	}
	var items []db.WatchmanItem
	for _, m := range merges {
		if strings.TrimSpace(m.Question) == branch {
			items = append(items, m)
		}
	}
	head, onGitHub, err := RemoteBranchHead(ctx, r.Run, dir, branch)
	if err != nil {
		return false, err
	}
	// The journal's landing holds only while the umbrella's head is the head
	// that PR merged: workAfter sees merge items, not a commit pushed since.
	if landed, workAfter := umbrellaLanding(items, merges, branch, p.def); landed != nil && !workAfter {
		if !onGitHub {
			return true, nil
		}
		if n, ok := mergedPRNumber(*landed); ok {
			lpr, err := ReadPRNumber(ctx, r.Run, dir, n)
			if err != nil {
				return false, err
			}
			if lpr != nil && lpr.State == "MERGED" && lpr.HeadOID == head {
				return true, nil
			}
		}
	}
	pr, err := ReadPR(ctx, r.Run, dir, branch)
	if err != nil {
		return false, err
	}
	if pr == nil || pr.State != "MERGED" || pr.BaseRef != p.def {
		return false, nil
	}
	return !onGitHub || head == pr.HeadOID, nil
}

var trailingNumberRe = regexp.MustCompile(`(\d+)/?$`)

// convergedPR is task t's open PR when its review converged:
// the newest round on its branch ended approved, on the head the PR has now.
// nil = it did not.
func (r *judgeRun) convergedPR(ctx context.Context, p planState, t db.Target) (*PRInfo, error) {
	if p.workbench == 0 {
		return nil, nil
	}
	branch, folder := strings.TrimSpace(t.Branch), t.WorkbenchFolderID
	if branch == "" && t.PR == "" {
		for _, s := range p.workers { // the newest last
			if s.TargetID == int64(t.ID) && s.Branch != "" {
				branch, folder = s.Branch, s.FolderID
			}
		}
	}
	dir, err := goalFolder(ctx, r.DB, p.workbench, folder)
	if err != nil {
		return nil, err
	}
	var pr *PRInfo
	if branch != "" {
		pr, err = ReadPR(ctx, r.Run, dir, branch)
	} else if sm := trailingNumberRe.FindStringSubmatch(strings.TrimSpace(t.PR)); sm != nil {
		n, convErr := strconv.Atoi(sm[1])
		if convErr != nil {
			return nil, nil //nolint:nilerr // a number too long for an int names no PR, so nothing converged
		}
		pr, err = ReadPRNumber(ctx, r.Run, dir, n)
	}
	if err != nil {
		return nil, err
	}
	if pr == nil || pr.State != "OPEN" || pr.HeadOID == "" {
		return nil, nil
	}
	ok, err := db.WatchmanReviewConverged(ctx, r.DB, p.workbench, pr.HeadOID)
	if err != nil || !ok {
		return nil, err
	}
	return pr, nil
}

// goalEnd is what reaching the goal writes, prepared before the transaction.
type goalEnd struct {
	plan        planState
	armedBefore map[string]bool
	report      string
	disarmed    int
}

// prepareEnd makes the slow read of a goal's end: the worktrees armed until
// now.
func (r *judgeRun) prepareEnd(ctx context.Context, marks map[int64]judgeMark, plan planState) (*goalEnd, error) {
	end := &goalEnd{plan: plan, report: goalReport(r.goal, marks, plan)}
	if r.ArmedRoots != nil && len(plan.arming) > 0 {
		var err error
		if end.armedBefore, err = r.ArmedRoots(ctx); err != nil {
			return nil, err
		}
	}
	return end, nil
}

// reach ends the goal inside the verdicts' transaction: reached_at, the
// arming rows that are still the goal's and the ones read, and the report in
// the goal's chat. What can have changed during the model call is read again
// first: a task reopened or blocked, a review round opened, another
// merge rule or work the owner took back leaves the goal open and due (false).
// So does a change the verdicts do not cover: a trigger that fired during the
// run (settle cleared the run's own claim, so a due time still set is the
// trigger's) or a task list other than the one judged (spec 5.5).
func (r *judgeRun) reach(tx *sql.Tx, end *goalEnd) (bool, error) {
	ctx := context.Background() // a few local reads; the commit is not cut short
	tasks, err := db.WatchmanGoalTasks(ctx, tx, r.goal.TargetID)
	if err != nil {
		return false, err
	}
	same, err := db.WatchmanGoalArmed(ctx, tx, r.goal.TargetID)
	if err != nil {
		return false, err
	}
	var triggered bool
	if err := tx.QueryRow(`SELECT judge_due_at IS NOT NULL FROM watchman_goals WHERE target_id = ?`, r.goal.TargetID).Scan(&triggered); err != nil {
		return false, fmt.Errorf("reading the goal's due time: %w", err)
	}
	// Both lists are in the order of their ids.
	same = same && !triggered && slices.EqualFunc(tasks, end.plan.tasks, func(a, b db.Target) bool { return a.ID == b.ID })
	for _, t := range tasks {
		if t.Status == "done" {
			continue
		}
		head := end.plan.converged[int64(t.ID)]
		if t.Status != "in_review" || t.Held || head == "" {
			same = false
			continue
		}
		ok, err := db.WatchmanReviewConverged(ctx, tx, end.plan.workbench, head)
		if err != nil {
			return false, err
		}
		rule, err := db.WatchmanMergeRuleOn(ctx, tx, end.plan.workbench, 0, int64(t.ID))
		if err != nil {
			return false, err
		}
		same = same && ok && rule.Mode == mergeModeOff
	}
	if end.plan.workbench != 0 {
		rule, err := db.WatchmanMergeRuleOn(ctx, tx, end.plan.workbench, 0, r.goal.TargetID)
		if err != nil {
			return false, err
		}
		same = same && rule.Mode == end.plan.mode
	}
	if !same {
		return false, watchmangoal.MarkJudgeDue(tx, r.goal.TargetID, r.Clock())
	}
	if _, err := tx.Exec(`UPDATE watchman_goals SET reached_at = ?, judge_due_at = NULL WHERE target_id = ?`,
		judgeStamp(r.Clock()), r.goal.TargetID); err != nil {
		return false, fmt.Errorf("marking the goal reached: %w", err)
	}
	arming, err := db.WatchmanGoalArming(ctx, tx, r.goal.TargetID)
	if err != nil {
		return false, err
	}
	end.disarmed = 0
	var released []int64
	for _, a := range end.plan.arming {
		if !slices.ContainsFunc(arming, func(b db.WatchmanArming) bool { return a.Scope == b.Scope && a.RefID == b.RefID }) {
			continue // its session moved to another target
		}
		ok, err := db.DisarmWatchmanIfTx(tx, a)
		if err != nil {
			return false, err
		}
		if !ok {
			continue
		}
		end.disarmed++
		if a.Scope == "session" {
			released = append(released, a.RefID)
			continue
		}
		under, err := db.WatchmanSessionsUnderTargetTx(tx, a.RefID)
		if err != nil {
			return false, err
		}
		released = append(released, under...)
	}
	// The sessions these replaced go with them, as in a Take back.
	if _, err := db.ReleaseReplacedSessionsTx(tx, released); err != nil {
		return false, err
	}
	still, err := db.WatchmanGoalArmed(ctx, tx, r.goal.TargetID)
	if err != nil {
		return false, err
	}
	last := "The work is yours again: finish the session, or give me a new goal."
	if still { // through a target above, or handed over again since
		last = "The work is still handed to me: take it back, or give me a new goal."
	}
	conv, err := watchmangoal.ConversationFor(tx, r.goal.TargetID)
	if err != nil {
		return false, err
	}
	// The hand-over's start rides in the key: the arming rows that held it
	// are gone now, and the Desktop's report card shows how long it lasted.
	// Handed over only through a target above: that target's arming, as the
	// judge saw it.
	since := handedSince(end.plan.arming)
	if since == 0 && !end.plan.armedAbove.IsZero() {
		since = end.plan.armedAbove.Unix()
	}
	key := fmt.Sprintf("%sreached:%d:%d:%d", db.WatchmanChatKeyPrefix, r.goal.Revision, r.started.UnixNano(), since)
	_, err = db.InsertWatchmanChatNoteTx(tx, conv, end.report+"\n\n"+last, key)
	return true, err
}

// handedSince is when the goal was handed over, in Unix seconds: the earliest
// of its arming rows, 0 without one.
func handedSince(arming []db.WatchmanArming) int64 {
	var first time.Time
	for _, a := range arming {
		if !a.ArmedAt.IsZero() && (first.IsZero() || a.ArmedAt.Before(first)) {
			first = a.ArmedAt
		}
	}
	if first.IsZero() {
		return 0
	}
	return first.Unix()
}

// afterReached runs once the goal's end is committed: the hooks and the
// sidecar follow the arming rows, then the owner is told. Neither can undo
// the end; the daemon's upkeep repairs hooks a crash left behind.
func (r *judgeRun) afterReached(ctx context.Context, end *goalEnd) {
	log.Printf("watchman judge: the goal of target %d is reached; %d arming row(s) handed back", r.goal.TargetID, end.disarmed)
	if r.Sync != nil && end.disarmed > 0 {
		if res := r.Sync(ctx, end.armedBefore); res.SidecarError != "" {
			log.Printf("watchman judge: the sidecar after the goal of target %d was not refreshed (%s)",
				r.goal.TargetID, logredact.Body([]byte(res.SidecarError)))
		}
	}
	if r.Notify != nil {
		r.Notify(r.goal.TargetID)
	}
}

// goalReport is the last message of a reached goal: each criterion with its
// evidence, and what is left for the owner. reach adds who has the work now.
func goalReport(g watchmangoal.Goal, marks map[int64]judgeMark, p planState) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Goal reached:** %s\n\nDone when:\n", strings.Join(strings.Fields(g.Goal), " "))
	for _, c := range g.Criteria {
		m := marks[c.ID]
		fmt.Fprintf(&b, "- %s", strings.Join(strings.Fields(c.Text), " "))
		if m.why != "" {
			fmt.Fprintf(&b, " — %s", m.why)
		}
		var refs []string
		for _, e := range m.evidence {
			refs = append(refs, evidenceText(e))
		}
		if len(refs) > 0 {
			fmt.Fprintf(&b, " (%s)", strings.Join(refs, "; "))
		}
		b.WriteString("\n")
	}
	b.WriteString("\n" + leftForOwner(p))
	return b.String()
}

func evidenceText(e watchmangoal.Evidence) string {
	ref := e.Ref
	switch e.Kind {
	case "commit":
		ref = ref[:min(len(ref), 10)]
	case "target":
		ref = "#" + ref
	}
	text := e.Kind + " `" + strings.ReplaceAll(ref, "`", "'") + "`"
	if e.Label != "" {
		text += ": " + e.Label
	}
	return text
}

func leftForOwner(p planState) string {
	switch {
	case len(p.prs) > 0:
		var prs []string
		for _, n := range p.prs {
			prs = append(prs, "#"+strconv.Itoa(n))
		}
		left := "Left for you: merge the reviewed pull requests " + strings.Join(prs, ", ") + "."
		if p.mode == mergeModeUmbrella && p.umbrella != "" {
			left += " `" + p.umbrella + "` holds the rest of the work; merge its pull request if it is still open."
		}
		return left
	case p.mode == mergeModeUmbrella && p.umbrella != "":
		return "Left for you: `" + p.umbrella + "` holds the work; merge its pull request if it is still open."
	case p.mode == mergeModeOff && p.ruleAbove:
		return "I merged nothing: by your rule for another goal over this work you merge everything. Merge what is still open."
	case p.mode == mergeModeOff && p.goalRule:
		return "I merged nothing: by your rule for this goal you merge everything. Merge what is still open."
	case p.mode == mergeModeOff:
		return "I merged nothing: auto-merge is off. Merge what is still open."
	}
	return "Nothing is left to merge."
}
