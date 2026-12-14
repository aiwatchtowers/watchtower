package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"watchtower/internal/agentkind"
	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/prompts"
)

// The Now paragraph (spec §6.4): a light-tier summary of the project's
// brief, rebuilt after an event at most once per NowFloor. Its writers are
// the daemon's sweep and the owner's Refresh, both through BuildNow's one
// upsert; NowRefresher lets one build per workbench run at a time, so the
// later build wins.
const (
	NowMaxChars = 600
	// NowFloor is the least time between two builds of one workbench,
	// counted from the later of built_at and error_at.
	NowFloor = 5 * time.Minute
	// nowFirstWindow is how far back an event makes a workbench with no
	// Now yet due.
	nowFirstWindow = 24 * time.Hour
	// NowRefreshTrigger is the trigger of an owner's Refresh.
	NowRefreshTrigger = "Refresh"
	// NowBuildTimeout bounds one build's model call, well inside the sync
	// cycle the sweep runs in (the daemon's own per-call bound is 10
	// minutes); a timed-out build is a failed one, so the floor holds.
	NowBuildTimeout = 2 * time.Minute
	// NowSweepMax is how many builds one sweep runs; a workbench left over
	// stays due and the next cycle takes it. With NowBuildTimeout it bounds
	// how long a hung model holds the cycle up.
	NowSweepMax = 3
)

// NowDeps is what a Now build reads and calls.
type NowDeps struct {
	DB       *db.DB
	Live     Live
	Generate func(ctx context.Context, system, prompt string) (string, error)
	Now      func() time.Time
	// Job binds an owner's Refresh to the host's current job inputs (the
	// daemon's routing snapshot); nil leaves the ctx as is. The sweep runs
	// on its cycle's ctx, already bound.
	Job func(context.Context) context.Context
	// Logf takes what a build logs and goes on past (a broken stored
	// prompt); nil drops it.
	Logf func(string, ...any)
}

// nowEvents is every event of spec §6.4 of workbench ?, one row each:
// kind, the id it names, the target's new status, and its time (in the
// table's own text format; julianday reads them all). A session's failure
// (agent_failed_at: a failed launch, or a turn that ended on an error) is
// one, so a resume that fails before the sweep, which nowResumed skips,
// still rebuilds. Shell sessions do not
// count, nor a session being deleted: the brief lists live agent sessions
// only.
func nowEvents() string {
	return `
	SELECT 'started' AS kind, id AS ref, '' AS status, created_at AS at FROM terminal_sessions
		WHERE project_id = :wb AND kind IN ` + agentkind.SQLKinds() + ` AND ` + db.NotDeletingSQL + `
	UNION ALL SELECT 'finished', id, '', finished_at FROM terminal_sessions
		WHERE project_id = :wb AND kind IN ` + agentkind.SQLKinds() + ` AND finished_at IS NOT NULL AND ` + db.NotDeletingSQL + `
	UNION ALL SELECT 'failed', id, '', agent_failed_at FROM terminal_sessions
		WHERE project_id = :wb AND kind IN ` + agentkind.SQLKinds() + ` AND agent_failed_at IS NOT NULL AND ` + db.NotDeletingSQL + `
	UNION ALL SELECT 'ask_opened', id, '', created_at FROM owner_asks WHERE project_id = :wb
	UNION ALL SELECT 'ask_answered', id, '', answered_at FROM owner_asks WHERE project_id = :wb AND answered_at != ''
	UNION ALL SELECT 'item_done', id, '', decided_at FROM watchman_items
		WHERE workbench_id = :wb AND state = 'done' AND decided_at IS NOT NULL
	UNION ALL SELECT 'target_moved', h.target_id, h.to_status, h.changed_at FROM target_status_history h
		JOIN targets t ON t.id = h.target_id WHERE t.project_id = :wb AND h.from_status IS NOT NULL`
}

// NowDue reports whether workbench wb's Now is due at now, and the newest
// event that makes it so: one at or after built_at (an event in the same
// second may have been missed by the brief), or with no build yet one of the
// last 24 hours; either way at least NowFloor after the later of built_at
// and error_at.
func NowDue(ctx context.Context, d *db.DB, wb int64, now time.Time) (trigger string, due bool, err error) {
	row, ok, err := d.GetOrchestratorNow(ctx, wb)
	if err != nil {
		return "", false, err
	}
	since := now.Add(-nowFirstWindow)
	if ok {
		built, last := parseNowTime(row.BuiltAt), parseNowTime(row.ErrorAt)
		if built.After(last) {
			last = built
		}
		if now.Before(last.Add(NowFloor)) {
			return "", false, nil
		}
		if !built.IsZero() {
			since = built
		}
	}
	var kind, status string
	var ref int64
	err = d.QueryRowContext(ctx, `SELECT kind, ref, status FROM (`+nowEvents()+`)
		WHERE julianday(at) >= julianday(:since) ORDER BY julianday(at) DESC, kind LIMIT 1`,
		sql.Named("wb", wb), sql.Named("since", since.UTC().Format(time.RFC3339))).Scan(&kind, &ref, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return nowResumed(ctx, d, wb)
	}
	if err != nil {
		return "", false, fmt.Errorf("reading workbench %d's newest event: %w", wb, err)
	}
	return nowTrigger(kind, ref, status), true, nil
}

// NowStale reports whether workbench wb has an event at or after builtAt,
// the paragraph's build time as stored: the paragraph is behind the feed
// (the Mac's stale line, OrchestratorFeedQueries.newestNowEvent). An empty
// or unreadable builtAt is never stale: there is no paragraph to age.
func NowStale(ctx context.Context, d *db.DB, wb int64, builtAt string) (bool, error) {
	built := parseNowTime(builtAt)
	if built.IsZero() {
		return false, nil
	}
	var stale bool
	err := d.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM (`+nowEvents()+`) WHERE julianday(at) >= julianday(:built))`,
		sql.Named("wb", wb), sql.Named("built", built.UTC().Format(time.RFC3339Nano))).Scan(&stale)
	if err != nil {
		return false, fmt.Errorf("reading workbench %d's events since its Now: %w", wb, err)
	}
	return stale, nil
}

// agentSessionsOf is workbench ?'s agent sessions not being deleted.
func agentSessionsOf() string {
	return `FROM terminal_sessions s WHERE s.project_id = ? AND s.kind IN ` + agentkind.SQLKinds() + ` AND s.` + db.NotDeletingSQL
}

// nowResumed is the resume event, which has no time of its own: a session
// in the set saved by the last good build (orchestrator_now.finished_ids),
// not finished now, and with agent_failed_at NULL. A resume's first
// 'working' write clears finished_at and agent_failed_at, so it is read the
// same before and after the agent works; touching last_active_at (focusing
// a terminal) is no resume. agent_failed_at set means the last state is a
// failure with no 'working' write since: a launch that never ran
// (SetTerminalSessionLaunchError clears finished_at) or a run that ended on
// an error; neither is read as a resume (the failure is a timed event of
// its own, in nowEvents), and nowSet keeps the session in the set until it
// works. A relaunch that keeps finished_at until its first
// prompt is read at that prompt. With no good build there is no set, and no
// resume.
func nowResumed(ctx context.Context, d *db.DB, wb int64) (string, bool, error) {
	var id int64
	err := d.QueryRowContext(ctx, `SELECT s.id `+agentSessionsOf()+` AND s.finished_at IS NULL AND s.agent_failed_at IS NULL
			AND s.id IN (SELECT j.value FROM orchestrator_now n, json_each(n.finished_ids) j WHERE n.workbench_id = ?)
		ORDER BY s.id DESC LIMIT 1`, wb, wb).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("reading workbench %d's resumed sessions: %w", wb, err)
	}
	return nowTrigger("resumed", id, ""), true, nil
}

// nowSet is the finished set a build saves, from the rows its brief rendered:
// the sessions finished, plus those of the previous set whose last state is
// a failure (a failed relaunch has not resumed yet). It is read apart from
// the brief, safely: SaveOrchestratorNow is finished_ids' one writer, and
// NowRefresher runs one build per workbench at a time.
func nowSet(ctx context.Context, d *db.DB, wb int64, marks sessionMarks) ([]int64, error) {
	set := append([]int64(nil), marks.finished...)
	if len(marks.failed) == 0 {
		return set, nil
	}
	rows, err := d.QueryContext(ctx, `SELECT j.value FROM orchestrator_now n, json_each(n.finished_ids) j
		WHERE n.workbench_id = ?`, wb)
	if err != nil {
		return nil, fmt.Errorf("reading workbench %d's finished set: %w", wb, err)
	}
	defer rows.Close()
	prev := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("reading workbench %d's finished set: %w", wb, err)
		}
		prev[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading workbench %d's finished set: %w", wb, err)
	}
	for _, id := range marks.failed {
		if prev[id] && !slices.Contains(marks.finished, id) {
			set = append(set, id)
		}
	}
	slices.Sort(set)
	return set, nil
}

// nowTrigger names an event the way the card reads it after "after ".
func nowTrigger(kind string, ref int64, status string) string {
	switch kind {
	case "started", "resumed", "finished", "failed":
		return fmt.Sprintf("#%d %s", ref, kind)
	case "ask_opened":
		return fmt.Sprintf("ask #%d opened", ref)
	case "ask_answered":
		return fmt.Sprintf("ask #%d answered", ref)
	case "item_done":
		return fmt.Sprintf("Watchman item #%d done", ref)
	default:
		return fmt.Sprintf("target #%d moved to %s", ref, status)
	}
}

// parseNowTime reads an orchestrator_now time; "" or a bad value is zero.
func parseNowTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// BuildNow rebuilds workbench wb's Now: it reads the brief, asks the light
// tier for the paragraph and saves it with built_at = when the brief was
// read and the finished set (nowSet) taken from the brief's own session
// rows, so the set and the paragraph never disagree on what finished. A
// failed, empty or timed-out (NowBuildTimeout) answer keeps the body and its
// trigger and records the error; a cancelled ctx (the host closing) writes
// nothing, so the event is still newer than built_at and the next start
// rebuilds. No transaction is held
// across the model call: the save is one upsert, and it writes nothing for
// a workbench deleted meanwhile.
func BuildNow(ctx context.Context, deps NowDeps, wb int64, trigger string) error {
	readAt := deps.Now()
	body, finished, err := nowBody(ctx, deps, wb)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if ferr := deps.DB.FailOrchestratorNow(ctx, wb, trigger, err.Error(), deps.Now()); ferr != nil {
			return errors.Join(err, ferr)
		}
		return err
	}
	return deps.DB.SaveOrchestratorNow(ctx, wb, body, trigger, readAt, finished)
}

// nowBody is the paragraph and the finished set read with its brief.
func nowBody(ctx context.Context, deps NowDeps, wb int64) (string, []int64, error) {
	brief, marks, err := buildBrief(ctx, deps.DB, deps.Live, wb)
	if err != nil {
		return "", nil, err
	}
	finished, err := nowSet(ctx, deps.DB, wb, marks)
	if err != nil {
		return "", nil, err
	}
	tmpl, _, perr := prompts.Resolve(prompts.New(deps.DB, nil), prompts.OrchestratorNow, "")
	if perr != nil && deps.Logf != nil {
		deps.Logf("orchestrator: Now of workbench %d: %v — using the built-in default", wb, perr)
	}
	gctx, cancel := context.WithTimeout(ctx, NowBuildTimeout)
	defer cancel()
	out, err := deps.Generate(digest.WithSource(gctx, prompts.OrchestratorNow), tmpl, "=== DATA ===\n"+brief)
	if err != nil {
		return "", nil, fmt.Errorf("writing the Now paragraph: %w", err)
	}
	body := clipWords(strings.TrimSpace(out), NowMaxChars)
	if body == "" {
		return "", nil, errors.New("writing the Now paragraph: the model returned nothing")
	}
	return body, finished, nil
}

// clipWords cuts s to maxRunes at a word end, an ellipsis marking the cut.
func clipWords(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	cut := r[:maxRunes-1]
	if !unicode.IsSpace(r[maxRunes-1]) {
		if i := lastSpace(cut); i > 0 {
			cut = cut[:i]
		}
	}
	return strings.TrimRightFunc(string(cut), unicode.IsSpace) + "…"
}

func lastSpace(r []rune) int {
	for i := len(r) - 1; i >= 0; i-- {
		if unicode.IsSpace(r[i]) {
			return i
		}
	}
	return -1
}

// NowRefresher runs the Now builds of one process: the sweep and the owner's
// Refresh. One build per workbench runs at a time across both.
type NowRefresher struct {
	deps   NowDeps
	logf   func(string, ...any)
	ctx    context.Context
	cancel context.CancelFunc

	mu sync.Mutex
	// running holds the workbenches being swept or refreshed, by holder.
	running map[int64]string
	// queued is a Refresh clicked while the sweep held the workbench: it
	// builds when the sweep lets go.
	queued map[int64]bool
	closed bool
	wg     sync.WaitGroup
	// cursor is the last workbench a sweep built; the next sweep starts
	// after it. Only Sweep reads and writes it (one sweep at a time).
	cursor int64
}

const (
	holdSweep   = "sweep"
	holdRefresh = "refresh"
)

// NewNowRefresher returns a refresher over deps; logf takes the failures of
// background builds. Close it when the host stops.
func NewNowRefresher(deps NowDeps, logf func(string, ...any)) *NowRefresher {
	if deps.Logf == nil {
		deps.Logf = logf
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &NowRefresher{deps: deps, logf: logf, ctx: ctx, cancel: cancel,
		running: map[int64]string{}, queued: map[int64]bool{}}
}

// claimSweep holds wb for the sweep; false when it is held or closed.
func (r *NowRefresher) claimSweep(wb int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.running[wb] != "" {
		return false
	}
	r.running[wb] = holdSweep
	r.wg.Add(1)
	return true
}

// release lets wb go; a Refresh queued meanwhile takes the hold over (the
// WaitGroup count passes to it) unless the refresher closed.
func (r *NowRefresher) release(wb int64) {
	r.mu.Lock()
	queued := r.queued[wb]
	delete(r.queued, wb)
	if queued && !r.closed {
		r.running[wb] = holdRefresh
		r.mu.Unlock()
		go r.refresh(wb)
		return
	}
	delete(r.running, wb)
	r.mu.Unlock()
	r.wg.Done()
}

// Refresh starts a rebuild of wb's Now in the background, as the owner's
// gesture: no floor and no consent gate, under the job inputs current at the
// build's start (deps.Job). While the sweep holds wb the click is queued and
// builds right after it, so it is never lost. false when a Refresh of wb already
// runs or waits, or the refresher is closed.
func (r *NowRefresher) Refresh(wb int64) (started bool) {
	r.mu.Lock()
	switch {
	case r.closed:
		r.mu.Unlock()
		return false
	case r.running[wb] == holdSweep:
		dup := r.queued[wb]
		r.queued[wb] = true
		r.mu.Unlock()
		return !dup
	case r.running[wb] != "":
		r.mu.Unlock()
		return false
	}
	r.running[wb] = holdRefresh
	r.wg.Add(1)
	r.mu.Unlock()
	go r.refresh(wb)
	return true
}

// refresh is one Refresh build; it holds wb and lets it go when done.
func (r *NowRefresher) refresh(wb int64) {
	defer r.release(wb)
	ctx := r.ctx
	if r.deps.Job != nil {
		ctx = r.deps.Job(ctx)
	}
	if err := BuildNow(aiconsent.WithOwnerStarted(ctx), r.deps, wb, NowRefreshTrigger); err != nil && r.ctx.Err() == nil {
		r.logf("orchestrator: refreshing workbench %d's Now: %v", wb, err)
	}
}

// Sweep rebuilds the workbenches whose Now is due, one at a time and at
// most NowSweepMax of them, on ctx (the daemon's background phase),
// starting after the last workbench the previous sweep built and wrapping
// around, so workbenches due every cycle cannot starve the rest; a
// workbench a Refresh is building is skipped. A workbench's failure is
// logged and the sweep goes on; it returns only when it cannot list the
// workbenches or ctx ends.
func (r *NowRefresher) Sweep(ctx context.Context) error {
	ids, err := r.deps.DB.WorkbenchIDs(ctx)
	if err != nil {
		return err
	}
	start := 0
	for start < len(ids) && ids[start] <= r.cursor {
		start++
	}
	ids = append(ids[start:], ids[:start]...)
	built := 0
	for _, wb := range ids {
		if built >= NowSweepMax {
			break
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if r.sweepOne(ctx, wb) {
			built++
			r.cursor = wb
		}
	}
	return ctx.Err()
}

// sweepOne builds wb's Now when it is due and no Refresh holds it. The due
// check runs under the claim, so a Refresh that finishes between the check
// and the build cannot let a second build in inside the floor. built is
// whether a build ran.
func (r *NowRefresher) sweepOne(ctx context.Context, wb int64) (built bool) {
	if !r.claimSweep(wb) {
		return false
	}
	defer r.release(wb)
	trigger, due, err := NowDue(ctx, r.deps.DB, wb, r.deps.Now())
	if err != nil {
		r.logf("orchestrator: workbench %d's Now: %v", wb, err)
		return false
	}
	if !due {
		return false
	}
	if err := BuildNow(ctx, r.deps, wb, trigger); err != nil && ctx.Err() == nil {
		r.logf("orchestrator: building workbench %d's Now: %v", wb, err)
	}
	return true
}

// Close stops the builds and waits for them; later calls start nothing.
func (r *NowRefresher) Close() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.cancel()
	r.wg.Wait()
}
