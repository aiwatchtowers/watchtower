package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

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
)

// NowDeps is what a Now build reads and calls.
type NowDeps struct {
	DB       *db.DB
	Live     Live
	Generate func(ctx context.Context, system, prompt string) (string, error)
	Now      func() time.Time
}

// nowEvents is every event of spec §6.4 of workbench ?, one row each:
// kind, the id it names, the target's new status, and its time (in the
// table's own text format; julianday reads them all). Shell sessions do not
// count, nor a session being deleted: the brief lists live agent sessions
// only.
const nowEvents = `
	SELECT 'started' AS kind, id AS ref, '' AS status, created_at AS at FROM terminal_sessions
		WHERE project_id = :wb AND kind IN ('claude', 'codex') AND ` + db.NotDeletingSQL + `
	UNION ALL SELECT 'finished', id, '', finished_at FROM terminal_sessions
		WHERE project_id = :wb AND kind IN ('claude', 'codex') AND finished_at IS NOT NULL AND ` + db.NotDeletingSQL + `
	UNION ALL SELECT 'ask_opened', id, '', created_at FROM owner_asks WHERE project_id = :wb
	UNION ALL SELECT 'ask_answered', id, '', answered_at FROM owner_asks WHERE project_id = :wb AND answered_at != ''
	UNION ALL SELECT 'item_done', id, '', decided_at FROM watchman_items
		WHERE workbench_id = :wb AND state = 'done' AND decided_at IS NOT NULL
	UNION ALL SELECT 'target_moved', h.target_id, h.to_status, h.changed_at FROM target_status_history h
		JOIN targets t ON t.id = h.target_id WHERE t.project_id = :wb AND h.from_status IS NOT NULL`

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
	err = d.QueryRowContext(ctx, `SELECT kind, ref, status FROM (`+nowEvents+`)
		WHERE julianday(at) >= julianday(:since) ORDER BY julianday(at) DESC, kind LIMIT 1`,
		sql.Named("wb", wb), sql.Named("since", since.UTC().Format(time.RFC3339))).Scan(&kind, &ref, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("reading workbench %d's newest event: %w", wb, err)
	}
	return nowTrigger(kind, ref, status), true, nil
}

// nowTrigger names an event the way the card reads it after "after ".
func nowTrigger(kind string, ref int64, status string) string {
	switch kind {
	case "started", "finished":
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
// read. A failed or empty answer keeps the body and records the error; a
// cancelled ctx (the host closing) writes nothing, so the event is still
// newer than built_at and the next start rebuilds. No transaction is held
// across the model call: the save is one upsert, and it writes nothing for
// a workbench deleted meanwhile.
func BuildNow(ctx context.Context, deps NowDeps, wb int64, trigger string) error {
	readAt := deps.Now()
	body, err := nowBody(ctx, deps, wb)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if ferr := deps.DB.FailOrchestratorNow(ctx, wb, trigger, err.Error(), deps.Now()); ferr != nil {
			return errors.Join(err, ferr)
		}
		return err
	}
	return deps.DB.SaveOrchestratorNow(ctx, wb, body, trigger, readAt)
}

func nowBody(ctx context.Context, deps NowDeps, wb int64) (string, error) {
	brief, err := Brief(ctx, deps.DB, deps.Live, wb)
	if err != nil {
		return "", err
	}
	// Resolve logs a broken stored template and falls back to the default.
	tmpl, _, _ := prompts.Resolve(prompts.New(deps.DB, nil), prompts.OrchestratorNow, "")
	out, err := deps.Generate(digest.WithSource(ctx, prompts.OrchestratorNow), tmpl, "=== DATA ===\n"+brief)
	if err != nil {
		return "", fmt.Errorf("writing the Now paragraph: %w", err)
	}
	body := clipWords(strings.TrimSpace(out), NowMaxChars)
	if body == "" {
		return "", errors.New("writing the Now paragraph: the model returned nothing")
	}
	return body, nil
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

	mu      sync.Mutex
	running map[int64]bool
	closed  bool
	wg      sync.WaitGroup
}

// NewNowRefresher returns a refresher over deps; logf takes the failures of
// background builds. Close it when the host stops.
func NewNowRefresher(deps NowDeps, logf func(string, ...any)) *NowRefresher {
	ctx, cancel := context.WithCancel(context.Background())
	return &NowRefresher{deps: deps, logf: logf, ctx: ctx, cancel: cancel, running: map[int64]bool{}}
}

func (r *NowRefresher) claim(wb int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.running[wb] {
		return false
	}
	r.running[wb] = true
	r.wg.Add(1)
	return true
}

func (r *NowRefresher) release(wb int64) {
	r.mu.Lock()
	delete(r.running, wb)
	r.mu.Unlock()
	r.wg.Done()
}

// Refresh starts a rebuild of wb's Now in the background, as the owner's
// gesture: no floor and no consent gate. false when a build of wb already
// runs or the refresher is closed.
func (r *NowRefresher) Refresh(wb int64) (started bool) {
	if !r.claim(wb) {
		return false
	}
	go func() {
		defer r.release(wb)
		if err := BuildNow(aiconsent.WithOwnerStarted(r.ctx), r.deps, wb, NowRefreshTrigger); err != nil && r.ctx.Err() == nil {
			r.logf("orchestrator: refreshing workbench %d's Now: %v", wb, err)
		}
	}()
	return true
}

// Sweep rebuilds every workbench whose Now is due, one at a time, on ctx (the
// daemon's background phase); a workbench a Refresh is building is skipped.
// A workbench's failure is logged and the sweep goes on; it returns only
// when it cannot list the workbenches or ctx ends.
func (r *NowRefresher) Sweep(ctx context.Context) error {
	ids, err := r.deps.DB.WorkbenchIDs(ctx)
	if err != nil {
		return err
	}
	for _, wb := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		trigger, due, err := NowDue(ctx, r.deps.DB, wb, r.deps.Now())
		if err != nil {
			r.logf("orchestrator: workbench %d's Now: %v", wb, err)
			continue
		}
		if !due || !r.claim(wb) {
			continue
		}
		err = BuildNow(ctx, r.deps, wb, trigger)
		r.release(wb)
		if err != nil && ctx.Err() == nil {
			r.logf("orchestrator: building workbench %d's Now: %v", wb, err)
		}
	}
	return ctx.Err()
}

// Close stops the builds and waits for them; later calls start nothing.
func (r *NowRefresher) Close() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.cancel()
	r.wg.Wait()
}
