package watchmanact

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/prompts"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmangoal"
)

// The goal judge (watchman mode spec §5): one model call marks every
// criterion of a goal, Go checks each reference it gives, and one transaction
// writes the verdicts. This file is the only writer of a verdict other than
// open (WATCHMAN-07).

const (
	verdictOpen   = "open"
	verdictMet    = "met"
	verdictNotMet = "not_met"

	// whyNoEvidence is the why of a criterion left open because a reference
	// the model gave does not check out (or a "met" came without any).
	whyNoEvidence = "evidence not found"

	// judgeTimeout bounds one run. judgeLease is how far a run moves its
	// goal's due time while it works, so a second pass leaves the goal alone
	// and a run whose daemon died comes back: longer than the timeout.
	judgeTimeout = 25 * time.Minute
	judgeLease   = 30 * time.Minute
	// judgeRetryStep times the failures in a row is the wait after a failure.
	judgeRetryStep = 2 * time.Minute

	judgeWhyMax   = 600
	judgeLabelMax = 200
	judgeRefsMax  = 12
)

// JudgeDeps are the judge's dependencies.
type JudgeDeps struct {
	DB      *db.DB
	Gen     digest.Generator
	Prompts *prompts.Store
	// LockPath is the file that keeps a second process' pass out ("" = none).
	LockPath string
	// Allowed reports whether background AI may still run; it is read before
	// each goal (nil = allowed).
	Allowed func() bool
	// Run runs gh, Read runs git (nil = ExecRun, GitRead).
	Run, Read RunFunc
	// Fetch brings origin/<branch> up to date (nil = the refs as they are).
	Fetch func(ctx context.Context, folder, branch string) error
	// TestOutput is the test runs of the sessions, redacted, and the edits
	// that make a run stale (nil = none).
	TestOutput func(ctx context.Context, sessions []int64) (sessionfeed.TestEvidence, error)
	// Feed is a session's last n dialogue lines (nil = none).
	Feed func(ctx context.Context, sessionID int64, n int) ([]string, error)
	// ArmedRoots is read before a goal is reached, Sync runs after the commit
	// that disarmed something (watchmangoal.Deps' pair; nil = skipped).
	ArmedRoots func(ctx context.Context) (map[string]bool, error)
	Sync       func(ctx context.Context, armedBefore map[string]bool) watchmangoal.SyncResult
	// Notify tells the owner a goal is reached, after the commit (nil = none).
	Notify func(targetID int64)
	// Clock is the time after a model call (nil = the pass's now).
	Clock func() time.Time
}

// RunDueJudges judges, one after another, every goal that is due at now and
// handed to Watchman. A goal whose run fails is tried again later; the error
// names the ones that failed. While another process' pass holds the lock this
// one does nothing: a trigger during a run makes its goal due again before
// the run ends, so the due time alone does not keep a second run away.
func RunDueJudges(ctx context.Context, deps JudgeDeps, now time.Time) error {
	if deps.Run == nil {
		deps.Run = ExecRun
	}
	if deps.Read == nil {
		deps.Read = GitRead
	}
	if deps.Clock == nil {
		deps.Clock = func() time.Time { return now }
	}
	if deps.LockPath != "" {
		unlock, ok, err := fsutil.TryLockFile(deps.LockPath)
		if err != nil || !ok {
			return err
		}
		defer unlock()
	}
	var errs []error
	if err := deps.DB.CatchUpWatchmanGoalsDue(ctx, now); err != nil {
		errs = append(errs, err)
	}
	due, err := deps.DB.WatchmanDueGoals(ctx, now)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, id := range due {
		if ctx.Err() != nil || (deps.Allowed != nil && !deps.Allowed()) {
			break
		}
		if err := judgeGoal(ctx, deps, id); err != nil {
			errs = append(errs, fmt.Errorf("judging the goal of target %d: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// judgeRun is one run over one goal.
type judgeRun struct {
	JudgeDeps
	goal    watchmangoal.Goal // as read at the start
	started time.Time
	claim   string // judge_due_at while the run works
}

func judgeStamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// judgeGoal runs the judge once. The daemon stopping mid-run puts the goal
// back as it was; any other failure counts and moves the due time ahead.
func judgeGoal(ctx context.Context, deps JudgeDeps, targetID int64) error {
	g, err := watchmangoal.Get(ctx, deps.DB, targetID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // deleted since the list was read
	}
	if err != nil {
		return err
	}
	r := &judgeRun{JudgeDeps: deps, goal: g, started: deps.Clock()}
	if g.JudgeDueAt == nil {
		return nil // judged since the list was read
	}
	// Taken back while the goals before it were judged: it stays due.
	if armed, err := db.WatchmanGoalArmed(ctx, deps.DB, targetID); err != nil || !armed {
		return err
	}
	if ok, err := r.take(); err != nil || !ok {
		return err
	}
	runCtx, cancel := context.WithTimeout(ctx, judgeTimeout)
	defer cancel()
	marks, plan, err := r.judge(runCtx)
	if err == nil {
		err = r.settle(runCtx, marks, plan)
	}
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return errors.Join(err, r.release())
	}
	return errors.Join(err, r.fail())
}

// take counts the run and moves the due time a lease ahead, only while the
// goal is as it was read (an owner's edit or another run since: false).
func (r *judgeRun) take() (bool, error) {
	r.claim = judgeStamp(r.started.Add(judgeLease))
	res, err := r.DB.Exec(`UPDATE watchman_goals SET judge_due_at = ?, judge_runs_day = ?, judge_runs = ?
		WHERE target_id = ? AND revision = ? AND judge_due_at = ? AND reached_at IS NULL`,
		r.claim, watchmangoal.JudgeDay(r.started), r.goal.JudgeRunsOn(r.started)+1,
		r.goal.TargetID, r.goal.Revision, judgeStamp(*r.goal.JudgeDueAt))
	if err != nil {
		return false, fmt.Errorf("starting the run: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// release undoes take for a run the daemon's stop cut short: no failure, no
// run counted. A trigger or an edit since keeps its own due time.
func (r *judgeRun) release() error {
	if _, err := r.DB.Exec(`UPDATE watchman_goals SET judge_runs = MAX(judge_runs - 1, 0),
			judge_due_at = CASE WHEN judge_due_at = ? THEN ? ELSE judge_due_at END
		WHERE target_id = ? AND revision = ?`,
		r.claim, judgeStamp(*r.goal.JudgeDueAt), r.goal.TargetID, r.goal.Revision); err != nil {
		return fmt.Errorf("putting the run back: %w", err)
	}
	return nil
}

// fail counts a failure in a row and makes the goal due again that many
// steps from now; nothing else is written. An owner's edit since wins.
func (r *judgeRun) fail() error {
	failures := r.goal.JudgeFailures + 1
	if _, err := r.DB.Exec(`UPDATE watchman_goals SET judge_failures = ?, judge_due_at = ? WHERE target_id = ? AND revision = ?`,
		failures, judgeStamp(r.Clock().Add(time.Duration(failures)*judgeRetryStep)), r.goal.TargetID, r.goal.Revision); err != nil {
		return fmt.Errorf("recording the failure: %w", err)
	}
	return nil
}

// judgeMark is the verdict on one criterion after Go's checks.
type judgeMark struct {
	verdict, why string
	evidence     []watchmangoal.Evidence
	uncheckable  bool
}

// judge makes the run's slow part, outside any transaction: the reads, the
// model call and the checks of its references.
func (r *judgeRun) judge(ctx context.Context) (map[int64]judgeMark, planState, error) {
	plan, err := r.readPlan(ctx)
	if err != nil {
		return nil, plan, err
	}
	facts, err := r.gather(ctx, plan)
	if err != nil {
		return nil, plan, err
	}
	reply, err := r.ask(ctx, facts)
	if err != nil {
		return nil, plan, err
	}
	known := map[int64]bool{}
	for _, c := range r.goal.Criteria {
		known[c.ID] = true
	}
	marks := map[int64]judgeMark{}
	for _, c := range reply.Criteria {
		if _, again := marks[c.ID]; again || !known[c.ID] {
			continue
		}
		if !c.uncheckable() && c.Verdict != verdictMet && c.Verdict != verdictNotMet && c.Verdict != verdictOpen {
			continue
		}
		marks[c.ID] = r.check(ctx, facts, c)
	}
	// A check cut short by the stop or the timeout reads as "not found".
	if err := ctx.Err(); err != nil {
		return nil, plan, err
	}
	// Settled without a verdict on each, a finished plan would wait for a
	// trigger that never comes.
	if len(marks) < len(known) {
		return nil, plan, fmt.Errorf("the answer judges %d of %d criteria", len(marks), len(known))
	}
	return marks, plan, nil
}

// judgeReply is the model's answer (prompts.WatchmanGoalJudge).
type judgeReply struct {
	Criteria []judgedCriterion `json:"criteria"`
}

type judgedCriterion struct {
	ID       int64                   `json:"id"`
	Verdict  string                  `json:"verdict"`
	Why      string                  `json:"why"`
	Evidence []watchmangoal.Evidence `json:"evidence"`
	// Checkable is false when nothing could settle the text; no answer is yes.
	Checkable *bool `json:"checkable,omitempty"`
}

func (c judgedCriterion) uncheckable() bool { return c.Checkable != nil && !*c.Checkable }

// ask makes the one model call. Every text in facts comes from agents,
// commits or the owner: it goes in as data behind the fence.
func (r *judgeRun) ask(ctx context.Context, facts *judgeFacts) (judgeReply, error) {
	body, err := json.Marshal(facts.input)
	if err != nil {
		return judgeReply{}, fmt.Errorf("encoding the judge's input: %w", err)
	}
	// json.Marshal escapes '<' and '>', so no field can close the fence.
	user := "=== DATA ===\n<data>\n" + string(body) + "\n</data>\n"
	tmpl, _, err := prompts.Resolve(r.Prompts, prompts.WatchmanGoalJudge, "")
	if err != nil {
		log.Printf("watchman judge: prompt: %v (built-in template used)", err)
	}
	raw, _, _, err := r.Gen.Generate(digest.WithSource(ctx, prompts.WatchmanJudge), tmpl, user, "")
	if err != nil {
		return judgeReply{}, fmt.Errorf("the judge's call: %w", err)
	}
	obj, err := prompts.ExtractJSONObject(raw)
	if err != nil {
		return judgeReply{}, fmt.Errorf("reading the judge's answer: %w", err)
	}
	var reply judgeReply
	if err := json.Unmarshal([]byte(obj), &reply); err != nil {
		return judgeReply{}, fmt.Errorf("reading the judge's answer: %w", err)
	}
	return reply, nil
}

// check turns the model's verdict into the one that is written: a "met"
// without a reference, or any verdict with one that does not check out, is
// open. An "open" keeps the references that do.
func (r *judgeRun) check(ctx context.Context, facts *judgeFacts, c judgedCriterion) judgeMark {
	m := judgeMark{verdict: c.Verdict, why: watchman.OneLine(c.Why, judgeWhyMax), evidence: []watchmangoal.Evidence{}}
	if c.uncheckable() {
		m.verdict, m.uncheckable = verdictOpen, true
		return m
	}
	refs := c.Evidence
	missing := c.Verdict == verdictMet && len(refs) == 0
	if len(refs) > judgeRefsMax {
		refs = refs[:judgeRefsMax]
	}
	for _, e := range refs {
		ref, ok := r.checkRef(ctx, facts, e, c.Verdict == verdictMet)
		if !ok {
			missing = true
			continue
		}
		m.evidence = append(m.evidence, watchmangoal.Evidence{Kind: e.Kind, Ref: ref, Label: watchman.OneLine(e.Label, judgeLabelMax)})
	}
	if missing && c.Verdict != verdictOpen {
		m.verdict, m.why = verdictOpen, whyNoEvidence
	}
	return m
}

// settle writes the run in one transaction: the verdicts, an event for each
// that changed, the counters and, when that completes the goal, its end
// (reach). An owner's edit since the read makes it a no-op (the edit's own
// due time brings the next run), and so does a goal already reached. What follows the commit is never undone by a
// stop.
func (r *judgeRun) settle(ctx context.Context, marks map[int64]judgeMark, plan planState) error {
	done := plan.finished
	for _, c := range r.goal.Criteria {
		done = done && marks[c.ID].verdict == verdictMet
	}
	var end *goalEnd
	if done {
		var err error
		if end, err = r.prepareEnd(ctx, marks, plan); err != nil {
			return err
		}
	}
	reached := false
	err := r.DB.WithTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE watchman_goals SET judge_failures = 0, judged_at = ?1, plan_finished = ?5,
				judge_due_at = CASE WHEN judge_due_at = ?2 THEN NULL ELSE judge_due_at END
			WHERE target_id = ?3 AND revision = ?4 AND reached_at IS NULL`, judgeStamp(r.started), r.claim, r.goal.TargetID, r.goal.Revision,
			plan.finished)
		if err != nil {
			return fmt.Errorf("writing the run: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		for _, c := range r.goal.Criteria {
			if err := r.writeVerdict(tx, c, marks[c.ID]); err != nil {
				return err
			}
		}
		if end != nil {
			reached, err = r.reach(tx, end)
		}
		return err
	})
	if err != nil {
		return err
	}
	if reached {
		r.afterReached(context.WithoutCancel(ctx), end)
	}
	return nil
}

// writeVerdict stores m on criterion c, with an event when the verdict or the
// set of its references changes; a reworded why or label only updates the row.
func (r *judgeRun) writeVerdict(tx *sql.Tx, c watchmangoal.Criterion, m judgeMark) error {
	evidence, err := json.Marshal(m.evidence)
	if err != nil {
		return fmt.Errorf("encoding the evidence of criterion %d: %w", c.ID, err)
	}
	at := judgeStamp(r.started)
	if _, err := tx.Exec(`UPDATE watchman_criteria SET verdict = ?, why = ?, evidence = ?, judged_at = ?, uncheckable = ? WHERE id = ? AND target_id = ?`,
		m.verdict, m.why, string(evidence), at, m.uncheckable, c.ID, r.goal.TargetID); err != nil {
		return fmt.Errorf("writing the verdict on criterion %d: %w", c.ID, err)
	}
	if c.Verdict == m.verdict && maps.Equal(refSet(c.Evidence), refSet(m.evidence)) {
		return nil
	}
	if _, err := tx.Exec(`INSERT INTO watchman_criterion_events (target_id, criterion_id, at, verdict, why, evidence, by)
		VALUES (?, ?, ?, ?, ?, ?, 'judge')`, r.goal.TargetID, c.ID, at, m.verdict, m.why, string(evidence)); err != nil {
		return fmt.Errorf("recording the verdict on criterion %d: %w", c.ID, err)
	}
	return nil
}

// refSet is what the references point at, without their labels, order or
// repeats.
func refSet(evidence []watchmangoal.Evidence) map[watchmangoal.Evidence]bool {
	set := map[watchmangoal.Evidence]bool{}
	for _, e := range evidence {
		set[watchmangoal.Evidence{Kind: e.Kind, Ref: e.Ref}] = true
	}
	return set
}
