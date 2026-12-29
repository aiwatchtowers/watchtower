package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/watchman"
)

// --- keeping the tasks current (spec 2026-12-01-watchman-autofinish §3) ---

// fullA is a logged commit's full id; shortA what the comment and the line
// show of it; the model cites it as "abc1234".
const (
	fullA  = "abc12340123456789abcdef0123456789abcdef0"
	shortA = "abc123401234"
)

// relEnv is a twinEnv whose target is armed itself, with leaves under it, a
// scripted git (fetch, origin/main's head, the log) and a scripted relevance
// call. seq records the order of fetches, logs, calls and starts.
type relEnv struct {
	*twinEnv
	rmu         sync.Mutex
	seq         []string
	logArgs     [][]string
	head        string
	logOut      string
	fetchErr    error
	verdict     watchman.RelevanceVerdict
	relErr      error
	onRelevance func(watchman.RelevanceInput)
	relCalls    int
	fetches     []string
	badDir      string // a checkout whose fetch fails
}

func newRelEnv(t *testing.T) *relEnv {
	t.Helper()
	e := &relEnv{twinEnv: newTwinEnv(t), head: "m1", logOut: fullA + " Add the export\n",
		verdict: watchman.RelevanceVerdict{Verdict: watchman.RelevanceDoneAlready, Reason: "the export landed", Commits: []string{"abc1234"}}}
	e.armTarget()
	e.twin.d.Run = e.git
	e.twin.d.Fetch = func(_ context.Context, dir, branch string) error {
		e.note("fetch " + branch)
		e.rmu.Lock()
		defer e.rmu.Unlock()
		e.fetches = append(e.fetches, dir)
		if e.badDir != "" && dir == e.badDir {
			return errors.New("no origin remote")
		}
		return e.fetchErr
	}
	e.twin.d.Relevance = func(_ context.Context, in watchman.RelevanceInput) (watchman.RelevanceVerdict, error) {
		e.note("relevance " + in.Title)
		e.rmu.Lock()
		e.relCalls++
		hook, v, err := e.onRelevance, e.verdict, e.relErr
		e.rmu.Unlock()
		if hook != nil {
			hook(in)
		}
		return v, err
	}
	return e
}

func (e *relEnv) armTarget() {
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: time.Now().Add(-time.Hour), ArmedBy: "cli"}))
}

func (e *relEnv) disarmTarget() {
	_, err := e.db.DeleteWatchmanArming("target", e.target)
	e.must(err)
}

func (e *relEnv) note(s string) {
	e.rmu.Lock()
	defer e.rmu.Unlock()
	e.seq = append(e.seq, s)
}

func (e *relEnv) calls() int {
	e.rmu.Lock()
	defer e.rmu.Unlock()
	return e.relCalls
}

func (e *relEnv) logs() int {
	e.rmu.Lock()
	defer e.rmu.Unlock()
	return len(e.logArgs)
}

func (e *relEnv) git(_ context.Context, _, name string, args ...string) ([]byte, error) {
	cmd := name + " " + strings.Join(args, " ")
	switch {
	case cmd == "gh api repos/{owner}/{repo} --jq .default_branch":
		return []byte("main\n"), nil
	case cmd == "git rev-parse --verify refs/remotes/origin/main^{commit}":
		e.rmu.Lock()
		defer e.rmu.Unlock()
		return []byte(e.head + "\n"), nil
	case strings.HasPrefix(cmd, "git log "):
		e.note("git log")
		e.rmu.Lock()
		defer e.rmu.Unlock()
		e.logArgs = append(e.logArgs, args)
		return []byte(e.logOut), nil
	}
	return nil, fmt.Errorf("unexpected command %q", cmd)
}

// leaf adds a todo leaf under the armed target.
func (e *relEnv) leaf(title, intent string) int64 {
	e.t.Helper()
	res, err := e.db.Exec(`INSERT INTO targets (text, intent, level, custom_label, period_start, period_end, source_type, project_id, parent_id, created_at)
		VALUES (?, ?, 'custom', 'task', '2026-11-30', '2026-11-30', 'chat', ?, ?, '2026-11-30T10:00:00Z')`, title, intent, e.wb, e.target)
	e.must(err)
	id, _ := res.LastInsertId()
	return id
}

func (e *relEnv) move(id int64, status, actor string) {
	e.t.Helper()
	e.must(e.db.WithTx(func(tx *sql.Tx) error { return e.db.UpdateTargetStatusAsTx(tx, int(id), status, actor) }))
}

func (e *relEnv) status(id int64) string {
	e.t.Helper()
	tg, err := e.db.GetTargetByID(int(id))
	e.must(err)
	return tg.Status
}

// sweep owes the target a sweep and runs a relevance pass.
func (e *relEnv) sweep() {
	e.twin.oweSweep(e.target)
	e.pass()
}

func (e *relEnv) pass() { e.twin.RelevancePass(context.Background()) }

// later moves the twin's clock d past the real now.
func (e *relEnv) later(d time.Duration) {
	e.twin.d.Clock = func() time.Time { return time.Now().Add(d) }
}

func (e *relEnv) relItem(leaf int64) *db.WatchmanItem {
	e.t.Helper()
	it, err := e.db.WatchmanItemByRef("target", leaf, "relevance")
	e.must(err)
	return it
}

func (e *relEnv) comments(leaf int64) []string {
	e.t.Helper()
	rows, err := e.db.Query(`SELECT body FROM project_comments WHERE target_id = ? ORDER BY id`, leaf)
	e.must(err)
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var b string
		e.must(rows.Scan(&b))
		out = append(out, b)
	}
	e.must(rows.Err())
	return out
}

func (e *relEnv) rel(leaf int64) *db.WatchmanRelevance {
	e.t.Helper()
	r, err := e.db.WatchmanRelevanceFor(leaf)
	e.must(err)
	return r
}

// wantOpen asserts leaf still has status with no close written.
func (e *relEnv) wantUntouched(leaf int64, status string) {
	e.t.Helper()
	assert.Equal(e.t, status, e.status(leaf))
	assert.Nil(e.t, e.relItem(leaf), "no journal item")
	assert.Empty(e.t, e.comments(leaf), "no comment")
	if r := e.rel(leaf); r != nil {
		assert.Empty(e.t, r.ClosedStatus)
	}
}

// wantClosed asserts the close of leaf to status with choice, in one piece:
// the comment, the journal item and the verdict naming the history row the
// close wrote.
func (e *relEnv) wantClosed(leaf int64, status, choice, comment string) {
	e.t.Helper()
	require.Equal(e.t, status, e.status(leaf))
	it := e.relItem(leaf)
	require.NotNil(e.t, it)
	assert.Equal(e.t, "done", it.State)
	assert.Equal(e.t, OutcomeAnswered, it.Outcome)
	assert.Equal(e.t, choice, it.Choice)
	assert.True(e.t, it.Unsure)
	assert.Equal(e.t, []string{comment}, e.comments(leaf))
	r := e.rel(leaf)
	require.NotNil(e.t, r)
	assert.Equal(e.t, status, r.ClosedStatus)
	var histID int64
	var to, actor string
	e.must(e.db.QueryRow(`SELECT id, to_status, actor FROM target_status_history WHERE target_id = ? ORDER BY id DESC LIMIT 1`, leaf).Scan(&histID, &to, &actor))
	assert.Equal(e.t, histID, r.ClosedHistoryID, "closed_history_id is the row the close wrote")
	assert.Equal(e.t, status, to)
	assert.Equal(e.t, db.ActorSystem, actor)
	assert.False(e.t, r.OwnerKept)
}

func TestRelevance_ClosesOnlyWithCommitEvidence(t *testing.T) {
	for _, c := range []struct {
		name    string
		verdict watchman.RelevanceVerdict
		closed  string // "" = stays todo
	}{
		{"no commits", watchman.RelevanceVerdict{Verdict: watchman.RelevanceDoneAlready, Reason: "done"}, ""},
		{"a commit not in the log", watchman.RelevanceVerdict{Verdict: watchman.RelevanceDoneAlready, Reason: "done", Commits: []string{"deadbee"}}, ""},
		{"one of two not in the log", watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "gone", Commits: []string{"abc1234", "deadbee"}}, ""},
		{"not a hash", watchman.RelevanceVerdict{Verdict: watchman.RelevanceDoneAlready, Reason: "done", Commits: []string{"abc"}}, ""},
		{"no reason", watchman.RelevanceVerdict{Verdict: watchman.RelevanceDoneAlready, Commits: []string{"abc1234"}}, ""},
		{"unknown verdict", watchman.RelevanceVerdict{Verdict: "maybe", Reason: "x", Commits: []string{"abc1234"}}, ""},
		{"current", watchman.RelevanceVerdict{Verdict: watchman.RelevanceCurrent, Reason: "still to do"}, ""},
		{"done already", watchman.RelevanceVerdict{Verdict: watchman.RelevanceDoneAlready, Reason: "the export landed", Commits: []string{"abc1234"}}, "done"},
		{"full id", watchman.RelevanceVerdict{Verdict: watchman.RelevanceDoneAlready, Reason: "the export landed", Commits: []string{fullA}}, "done"},
		{"longer than any id", watchman.RelevanceVerdict{Verdict: watchman.RelevanceDoneAlready, Reason: "done", Commits: []string{fullA + "0"}}, ""},
		{"obsolete", watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "the export was removed", Commits: []string{"abc1234"}}, "dismissed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newRelEnv(t)
			leaf := e.leaf("Add the export", "")
			e.verdict = c.verdict
			e.sweep()
			require.Equal(t, 1, e.calls())
			if c.closed == "" {
				e.wantUntouched(leaf, "todo")
				r := e.rel(leaf)
				require.NotNil(t, r, "a current verdict is stored")
				assert.Equal(t, watchman.RelevanceCurrent, r.Verdict)
				assert.Equal(t, "m1", r.MainHead)
				return
			}
			choice := map[string]string{"done": "done", "dismissed": "obsolete"}[c.closed]
			e.wantClosed(leaf, c.closed, choice, "Watchman: "+c.verdict.Reason+" ("+shortA+")")
		})
	}
}

func TestRelevance_LeafMovedMeanwhileUntouched(t *testing.T) {
	for _, c := range []struct {
		name  string
		moves []string
		want  string
	}{
		{"agent started it", []string{"in_progress"}, "in_progress"},
		{"moved and back to todo", []string{"in_progress", "todo"}, "todo"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newRelEnv(t)
			leaf := e.leaf("Add the export", "")
			e.onRelevance = func(watchman.RelevanceInput) {
				for _, s := range c.moves {
					e.move(leaf, s, db.ActorAgent)
				}
			}
			e.sweep()
			e.wantUntouched(leaf, c.want)
		})
	}
}

func TestRelevance_FailureLeavesLeafOpen(t *testing.T) {
	t.Run("model error", func(t *testing.T) {
		e := newRelEnv(t)
		leaf := e.leaf("Add the export", "")
		e.relErr = errors.New("timeout")
		e.sweep()
		e.wantUntouched(leaf, "todo")
		assert.Nil(t, e.rel(leaf), "a failed check is never stored")
		e.relErr = nil
		e.sweep()
		assert.Equal(t, 1, e.calls(), "backed off: not judged again at once")
		e.later(relevanceBackoff + time.Minute)
		e.pass() // the sweep stayed owed
		assert.Equal(t, 2, e.calls())
		e.wantClosed(leaf, "done", "done", "Watchman: the export landed ("+shortA+")")
	})
	t.Run("fetch fails", func(t *testing.T) {
		e := newRelEnv(t)
		leaf := e.leaf("Add the export", "")
		e.fetchErr = errors.New("network down")
		e.sweep()
		e.wantUntouched(leaf, "todo")
		assert.Equal(t, 0, e.logs(), "no log without a fetch")
		assert.Equal(t, 0, e.calls())
	})
	t.Run("git log fails", func(t *testing.T) {
		e := newRelEnv(t)
		leaf := e.leaf("Add the export", "")
		e.twin.d.Run = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
			if len(args) > 0 && args[0] == "log" {
				return nil, errors.New("bad revision")
			}
			return e.git(ctx, dir, name, args...)
		}
		e.sweep()
		e.wantUntouched(leaf, "todo")
		assert.Equal(t, 0, e.calls())
	})
}

// TestRelevance_FetchesBeforeLog: the default branch is fetched (unattended,
// TwinDeps.Fetch) before main's log is read, once per checkout per pass, and
// the log is narrowed to the plan task's paths since the leaf was created.
func TestRelevance_FetchesBeforeLog(t *testing.T) {
	e := newRelEnv(t)
	wb, err := e.db.GetWorkbench(e.wb)
	e.must(err)
	plan := "# Plan\n\n### Task 1: One\n\n**Files:** Create `a/one.go`.\n\n---\n\n" + planTask2 + "\n---\n"
	e.must(os.MkdirAll(filepath.Join(wb.FolderPath, "docs"), 0o755))
	e.must(os.WriteFile(filepath.Join(wb.FolderPath, "docs", "plan.md"), []byte(plan), 0o600))
	e.leaf("GitHub readers", "docs/plan.md — Task 2")
	e.leaf("Other", "")
	var inputs []watchman.RelevanceInput
	e.onRelevance = func(in watchman.RelevanceInput) { inputs = append(inputs, in) }
	e.verdict = watchman.RelevanceVerdict{Verdict: watchman.RelevanceCurrent}
	e.sweep()
	assert.Equal(t, []string{"fetch main", "git log", "relevance GitHub readers", "git log", "relevance Other"}, e.seq)
	require.Len(t, e.logArgs, 2)
	// At the fetched commit the verdict is stored against, not the moving ref.
	assert.Equal(t, []string{"log", "--no-color", "--format=%H %s", "-n", "50", "--since=2026-11-30T10:00:00Z", "m1",
		"--", "internal/watchmanact/ghpr.go", "internal/watchmanact/ghpr_test.go"}, e.logArgs[0])
	assert.Equal(t, []string{"log", "--no-color", "--format=%H %s", "-n", "50", "--since=2026-11-30T10:00:00Z", "m1"}, e.logArgs[1])
	require.Len(t, inputs, 2)
	assert.Contains(t, inputs[0].PlanTask, "### Task 2: GitHub and git readers")
	assert.Equal(t, fullA+" Add the export", inputs[0].Log)
}

func TestRelevance_EmptyLogSkipsModel(t *testing.T) {
	e := newRelEnv(t)
	leaf := e.leaf("Add the export", "")
	e.logOut = ""
	e.sweep()
	assert.Equal(t, 0, e.calls(), "no model call on an empty log")
	r := e.rel(leaf)
	require.NotNil(t, r)
	assert.Equal(t, watchman.RelevanceCurrent, r.Verdict)
	assert.Equal(t, "m1", r.MainHead)
	e.sweep()
	assert.Equal(t, 1, e.logs(), "the same head of main is not checked again")
	e.head = "m2"
	e.sweep()
	assert.Equal(t, 2, e.logs(), "main moved: checked again")
}

// startedLeaf adds a leaf and moves it to in_progress as the agent.
func (e *relEnv) startedLeaf(title string) int64 {
	leaf := e.leaf(title, "")
	e.move(leaf, "in_progress", db.ActorAgent)
	return leaf
}

func (e *relEnv) lineTexts() []string {
	e.port.mu.Lock()
	defer e.port.mu.Unlock()
	var out []string
	for _, l := range e.port.lines {
		out = append(out, l.Text)
	}
	return out
}

func TestRelevance_LeafStartedIsCheckedAndSessionTold(t *testing.T) {
	e := newRelEnv(t)
	leaf := e.startedLeaf("Add the export")
	e.pass()
	e.wantClosed(leaf, "done", "done", "Watchman: the export landed ("+shortA+")")
	want := fmt.Sprintf("Watchman: task #%d is done already: the export landed (%s). It is closed; take the next one.", leaf, shortA)
	assert.Equal(t, []string{want}, e.lineTexts())
	var startID int64
	e.must(e.db.QueryRow(`SELECT id FROM target_status_history WHERE target_id = ? AND to_status = 'in_progress'`, leaf).Scan(&startID))
	cur, err := e.db.WatchmanLeafStartCursor(e.wb)
	e.must(err)
	assert.Equal(t, startID, cur, "the cursor is on the start it checked")
	// The next pass has nothing new: no second check.
	e.pass()
	assert.Equal(t, 1, e.calls())

	t.Run("obsolete wording", func(t *testing.T) {
		e := newRelEnv(t)
		leaf := e.startedLeaf("Add the export")
		e.verdict = watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "the export was removed", Commits: []string{"abc1234"}}
		e.pass()
		e.wantClosed(leaf, "dismissed", "obsolete", "Watchman: the export was removed ("+shortA+")")
		assert.Equal(t, []string{fmt.Sprintf("Watchman: task #%d is obsolete: the export was removed (%s). It is closed; take the next one.", leaf, shortA)}, e.lineTexts())
	})
}

func TestRelevance_StartCheckCASLosesToAgentMove(t *testing.T) {
	for _, c := range []struct {
		name  string
		moves []string
		want  string
	}{
		{"to review", []string{"in_review"}, "in_review"},
		{"away and back", []string{"todo", "in_progress"}, "in_progress"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newRelEnv(t)
			leaf := e.startedLeaf("Add the export")
			e.onRelevance = func(watchman.RelevanceInput) {
				for _, s := range c.moves {
					e.move(leaf, s, db.ActorAgent)
				}
			}
			e.pass()
			e.wantUntouched(leaf, c.want)
			assert.Empty(t, e.lineTexts(), "no line when nothing closed")
		})
	}
}

func TestRelevance_AgentOverrideAfterCloseIsKept(t *testing.T) {
	for _, c := range []struct {
		name  string
		to    string
		check func(e *relEnv)
	}{
		{"agent sets it in review, the sweep sees it", "in_review", func(e *relEnv) { e.sweep() }},
		{"owner reopens it on the board", "todo", func(e *relEnv) { e.sweep() }},
		{"agent starts it, the start check sees it", "in_progress", func(e *relEnv) { e.pass() }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newRelEnv(t)
			leaf := e.leaf("Add the export", "")
			e.sweep()
			require.Equal(t, "done", e.status(leaf))
			actor := db.ActorAgent
			if c.to == "todo" {
				actor = db.ActorOwner
			}
			e.move(leaf, c.to, actor)
			e.head = "m2" // main moved too
			c.check(e)
			assert.Equal(t, c.to, e.status(leaf), "the later write wins")
			assert.Equal(t, OutcomeOverridden, e.relItem(leaf).Outcome)
			assert.True(t, e.rel(leaf).OwnerKept)
			assert.Equal(t, 1, e.calls(), "not checked again")
			e.sweep()
			e.pass()
			assert.Equal(t, c.to, e.status(leaf))
			assert.Equal(t, 1, e.calls())
		})
	}
}

func TestRelevance_OwnerKeptNeverReclosedAfterMainMoves(t *testing.T) {
	e := newRelEnv(t)
	leaf := e.leaf("Add the export", "")
	e.sweep()
	require.Equal(t, "done", e.status(leaf))
	// The owner's Undo (the Desktop): back to todo as the owner, kept, in one go.
	e.move(leaf, "todo", db.ActorOwner)
	_, err := e.db.SetWatchmanRelevanceOwnerKept(leaf)
	e.must(err)
	for _, head := range []string{"m2", "m3"} {
		e.head = head
		e.sweep()
		e.move(leaf, "in_progress", db.ActorAgent)
		e.pass()
		e.move(leaf, "todo", db.ActorAgent)
	}
	assert.Equal(t, "todo", e.status(leaf))
	assert.Equal(t, 1, e.calls(), "a kept leaf is never checked again")
	assert.Equal(t, OutcomeAnswered, e.relItem(leaf).Outcome, "an Undo is not an override")
}

func TestRelevance_LeafStartedWhileDaemonDownIsChecked(t *testing.T) {
	e := newRelEnv(t)
	// A leaf started long before the arming is not a start under it.
	before := e.startedLeaf("Old work")
	_, err := e.db.Exec(`UPDATE target_status_history SET changed_at = '2020-01-01T00:00:00Z' WHERE target_id = ?`, before)
	e.must(err)
	// Started after the arming, while no daemon ran: no cursor row yet.
	leaf := e.startedLeaf("Add the export")
	cur, err := e.db.WatchmanLeafStartCursor(e.wb)
	e.must(err)
	require.Zero(t, cur)
	restarted := NewTwin(e.twin.d) // a fresh process
	restarted.RelevancePass(context.Background())
	e.wantClosed(leaf, "done", "done", "Watchman: the export landed ("+shortA+")")
	e.wantUntouched(before, "in_progress")
	assert.Equal(t, 1, e.calls())
}

// TestRelevance_HandoverStartSweeps: the handover start only enqueues the
// target's sweep (no fetch, no call before the launch); the relevance pass
// runs it, and an error there never touches the start.
func TestRelevance_HandoverStartSweeps(t *testing.T) {
	var e *relEnv
	wakes := 0
	base, itemID := continueEnv(t, func() error { e.note("start"); return nil })
	e = &relEnv{twinEnv: base, head: "m1", logOut: fullA + " Add the export\n",
		verdict: watchman.RelevanceVerdict{Verdict: watchman.RelevanceDoneAlready, Reason: "the export landed", Commits: []string{"abc1234"}}}
	e.armTarget()
	e.twin.d.Run = e.git
	e.twin.d.Fetch = func(context.Context, string, string) error { e.note("fetch"); return nil }
	e.twin.d.Relevance = func(context.Context, watchman.RelevanceInput) (watchman.RelevanceVerdict, error) {
		e.note("relevance")
		return e.verdict, nil
	}
	e.twin.d.WakeRelevance = func() { wakes++ }
	leaf := e.leaf("Add the export", "")
	e.run()
	assert.Equal(t, []string{"start"}, e.seq, "nothing runs on the start path")
	assert.Equal(t, 1, wakes, "the relevance pass is woken")
	assert.Empty(t, e.item(itemID).Error)
	e.pass()
	assert.Equal(t, []string{"start", "fetch", "git log", "relevance"}, e.seq)
	e.wantClosed(leaf, "done", "done", "Watchman: the export landed ("+shortA+")")

	t.Run("a sweep error never blocks the start", func(t *testing.T) {
		var e *relEnv
		base, itemID := continueEnv(t, func() error { e.note("start"); return nil })
		e = &relEnv{twinEnv: base}
		e.armTarget()
		e.twin.d.Run = e.git
		e.twin.d.Fetch = func(context.Context, string, string) error { return errors.New("offline") }
		e.twin.d.Relevance = func(context.Context, watchman.RelevanceInput) (watchman.RelevanceVerdict, error) {
			return watchman.RelevanceVerdict{}, errors.New("unreachable")
		}
		leaf := e.leaf("Add the export", "")
		e.run()
		e.pass()
		assert.Equal(t, []string{"start"}, e.seq)
		assert.Empty(t, e.item(itemID).Error)
		assert.Equal(t, "todo", e.status(leaf))
	})
}

// TestRelevance_StartForTargetSweeps: the drive/fix/restart start path only
// enqueues the sweep — nothing between the claim and the launch — and the
// relevance pass closes the obsolete leaf after.
func TestRelevance_StartForTargetSweeps(t *testing.T) {
	e := newStartEnv(t)
	r := &relEnv{twinEnv: e.twinEnv, head: "m1", logOut: fullA + " Add the export\n",
		verdict: watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "gone", Commits: []string{"abc1234"}}}
	e.twin.d.Run = r.git
	e.twin.d.Fetch = func(context.Context, string, string) error { r.note("fetch"); return nil }
	e.twin.d.Relevance = func(context.Context, watchman.RelevanceInput) (watchman.RelevanceVerdict, error) {
		r.note("relevance")
		return r.verdict, nil
	}
	leaf := r.leaf("Add the export", "")
	require.True(t, e.mustStart(e.req(0)))
	assert.Empty(t, r.seq, "no fetch or call on the start path")
	assert.Equal(t, 1, e.calls)
	r.pass()
	assert.Equal(t, []string{"fetch", "git log", "relevance"}, r.seq)
	assert.Equal(t, "dismissed", r.status(leaf))
}

func TestRelevance_TenPerPass(t *testing.T) {
	e := newRelEnv(t)
	for i := range RelevancePerPass + 2 {
		e.leaf(fmt.Sprintf("Task %d", i), "")
	}
	e.verdict = watchman.RelevanceVerdict{Verdict: watchman.RelevanceCurrent}
	e.sweep()
	assert.Equal(t, RelevancePerPass, e.calls())
	e.pass() // nothing enqueued again: the rest stayed owed
	assert.Equal(t, RelevancePerPass+2, e.calls(), "the rest on the next pass")
	e.pass()
	e.sweep()
	assert.Equal(t, RelevancePerPass+2, e.calls(), "all checked against this head")

	t.Run("leaf starts", func(t *testing.T) {
		e := newRelEnv(t)
		for i := range RelevancePerPass + 2 {
			e.startedLeaf(fmt.Sprintf("Task %d", i))
		}
		e.verdict = watchman.RelevanceVerdict{Verdict: watchman.RelevanceCurrent}
		e.pass()
		assert.Equal(t, RelevancePerPass, e.calls())
		e.pass()
		assert.Equal(t, RelevancePerPass+2, e.calls())
	})
}

// TestRelevance_DisarmMidPassClosesNothing: a Take back while the model call
// runs: the close re-reads the arming in its transaction and writes nothing.
func TestRelevance_DisarmMidPassClosesNothing(t *testing.T) {
	e := newRelEnv(t)
	leaf := e.leaf("Add the export", "")
	started := e.startedLeaf("Add the import")
	e.onRelevance = func(watchman.RelevanceInput) { e.disarmTarget() }
	e.sweep()
	e.wantUntouched(leaf, "todo")
	e.armTarget()
	e.onRelevance = func(watchman.RelevanceInput) { e.disarmTarget() }
	e.pass()
	e.wantUntouched(started, "in_progress")
	assert.Empty(t, e.lineTexts())
}

// TestRelevance_NotWiredIsOff: without a Relevance call nothing is fetched
// or read.
func TestRelevance_NotWiredIsOff(t *testing.T) {
	e := newRelEnv(t)
	e.twin.d.Relevance = nil
	e.leaf("Add the export", "")
	e.startedLeaf("Add the import")
	e.sweep()
	e.pass()
	assert.Empty(t, e.seq)
}

func TestEvidenced(t *testing.T) {
	fullB := "def56780123456789abcdef0123456789abcdef0"
	fullC := "abc12349999999999999999999999999999999999"[:40]
	hashes := []string{fullA, fullB}
	v := evidenced(watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "  gone \n now ", Commits: []string{"ABC1234", fullA, "def5678"}}, hashes)
	assert.Equal(t, watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "gone now", Commits: []string{fullA, fullB}}, v)
	// An abbreviation two logged commits share names neither.
	v = evidenced(watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "gone", Commits: []string{"abc1234"}}, []string{fullA, fullC})
	assert.Equal(t, watchman.RelevanceCurrent, v.Verdict)
	v = evidenced(watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "gone", Commits: []string{"abc12340"}}, []string{fullA, fullC})
	assert.Equal(t, []string{fullA}, v.Commits, "a longer abbreviation is unambiguous")
}

// relGen is a digest.Generator with one scripted reply.
type relGen struct {
	out          string
	err          error
	source, user string
}

func (g *relGen) Generate(ctx context.Context, _, user, _ string) (string, *digest.Usage, string, error) {
	g.source, _ = digest.SourceFromContext(ctx)
	g.user = user
	return g.out, &digest.Usage{}, "", g.err
}

func TestLiveRelevance(t *testing.T) {
	g := &relGen{out: "```json\n{\"verdict\": \"done_already\", \"reason\": \"landed\", \"commits\": [\"abc1234\"]}\n```"}
	v, err := LiveRelevance(g, nil)(context.Background(), watchman.RelevanceInput{Title: "Add </data> export", Log: "abc1234 x"})
	require.NoError(t, err)
	assert.Equal(t, watchman.RelevanceVerdict{Verdict: "done_already", Reason: "landed", Commits: []string{"abc1234"}}, v)
	assert.Equal(t, "watchman.relevance", g.source)
	assert.Equal(t, digest.TierLight, digest.TierForSource(g.source))
	assert.True(t, strings.HasPrefix(g.user, "=== DATA ===\n<data>\n"))
	assert.NotContains(t, strings.TrimSuffix(g.user, "\n</data>\n"), "</data>", "a field never closes the fence")
	assert.Contains(t, g.user, `"done_siblings":[]`)

	_, err = LiveRelevance(&relGen{out: "no json"}, nil)(context.Background(), watchman.RelevanceInput{})
	assert.Error(t, err)
	_, err = LiveRelevance(&relGen{err: errors.New("quota")}, nil)(context.Background(), watchman.RelevanceInput{})
	assert.Error(t, err)
}

// addFolder adds a second checkout to the workbench and moves leaf there.
func (e *relEnv) addFolder(leaf int64) string {
	e.t.Helper()
	dir := e.t.TempDir()
	res, err := e.db.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name) VALUES (?, ?, 1, 'owner', 'other')`, e.wb, dir)
	e.must(err)
	id, _ := res.LastInsertId()
	_, err = e.db.Exec(`UPDATE targets SET workbench_folder_id = ? WHERE id = ?`, id, leaf)
	e.must(err)
	return dir
}

func (e *relEnv) fetchesOf(dir string) int {
	e.rmu.Lock()
	defer e.rmu.Unlock()
	n := 0
	for _, d := range e.fetches {
		if d == dir {
			n++
		}
	}
	return n
}

// TestRelevance_BrokenCheckoutNeverBlocksHealthyOnes: a checkout whose fetch
// fails is skipped and backed off; a start in a healthy checkout after it is
// still checked and the cursor moves past both.
func TestRelevance_BrokenCheckoutNeverBlocksHealthyOnes(t *testing.T) {
	e := newRelEnv(t)
	broken := e.leaf("In the other repo", "")
	todo := e.leaf("Also in the other repo", "")
	e.badDir = e.addFolder(broken)
	_, err := e.db.Exec(`UPDATE targets SET workbench_folder_id = (SELECT workbench_folder_id FROM targets WHERE id = ?) WHERE id = ?`, broken, todo)
	e.must(err)
	e.move(broken, "in_progress", db.ActorAgent)
	healthy := e.startedLeaf("Add the export")
	e.pass()
	e.wantUntouched(broken, "in_progress")
	e.wantUntouched(todo, "todo")
	e.wantClosed(healthy, "done", "done", "Watchman: the export landed ("+shortA+")")
	assert.Equal(t, 1, e.fetchesOf(e.badDir))
	cur, err := e.db.WatchmanLeafStartCursor(e.wb)
	e.must(err)
	var startID int64
	e.must(e.db.QueryRow(`SELECT id FROM target_status_history WHERE target_id = ? AND to_status = 'in_progress'`, healthy).Scan(&startID))
	assert.Equal(t, startID, cur, "past both starts")
	// Backed off: the next passes do not fetch it again.
	e.twin.oweSweep(e.target)
	e.pass()
	assert.Equal(t, 1, e.fetchesOf(e.badDir))
	// After the backoff, with the checkout healthy again, the put-off start
	// is retried (the cursor had moved on) and the owed sweep runs.
	e.later(relevanceBackoff + time.Minute)
	e.rmu.Lock()
	bad := e.badDir
	e.badDir = ""
	e.rmu.Unlock()
	e.pass()
	assert.Equal(t, 2, e.fetchesOf(bad), "tried again after the backoff, once for the pass")
	e.wantClosed(broken, "done", "done", "Watchman: the export landed ("+shortA+")")
	assert.Equal(t, "done", e.status(todo))
}

// TestRelevance_CurrentNeverErasesAClose: a check that read the leaf before
// another writer's close stores its current verdict without touching the
// close.
func TestRelevance_CurrentNeverErasesAClose(t *testing.T) {
	e := newRelEnv(t)
	leaf := e.leaf("Add the export", "")
	e.verdict = watchman.RelevanceVerdict{Verdict: watchman.RelevanceCurrent, Reason: "still to do"}
	e.onRelevance = func(watchman.RelevanceInput) {
		hist, err := e.db.LatestTargetStatusHistoryID(leaf)
		e.must(err)
		ok, err := e.db.CloseWatchmanLeafForRelevance(context.Background(), db.WatchmanRelevanceClose{WorkbenchID: e.wb, LeafID: leaf,
			WantStatus: "todo", WantHistoryID: hist, NewStatus: "done", Choice: "done", Verdict: "done_already", MainHead: "m0",
			Reason: "landed", Commits: fullA, Comment: "Watchman: landed", Rationale: "landed", At: time.Now()})
		e.must(err)
		require.True(t, ok)
	}
	e.sweep()
	r := e.rel(leaf)
	require.NotNil(t, r)
	assert.Equal(t, "done", r.ClosedStatus, "the close stays")
	assert.Equal(t, "done_already", r.Verdict)
	assert.NotZero(t, r.ClosedHistoryID)
}

// TestRelevance_CloseRechecksLeafAndAsk: a leaf that got a live sub-target or
// an open ask while the model ran is not closed.
func TestRelevance_CloseRechecksLeafAndAsk(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(e *relEnv, leaf int64)
	}{
		{"a sub-target", func(e *relEnv, leaf int64) {
			_, err := e.db.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id, parent_id)
				VALUES ('child', 'custom', 'task', '2026-11-30', '2026-11-30', 'chat', ?, ?)`, e.wb, leaf)
			e.must(err)
		}},
		{"an open ask", func(e *relEnv, leaf int64) {
			_, err := e.db.Exec(`INSERT INTO owner_asks (project_id, target_id, kind, title) VALUES (?, ?, 'question', 'q?')`, e.wb, leaf)
			e.must(err)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newRelEnv(t)
			leaf := e.leaf("Add the export", "")
			e.onRelevance = func(watchman.RelevanceInput) { c.change(e, leaf) }
			e.sweep()
			e.wantUntouched(leaf, "todo")
		})
	}
}

// TestRelevance_StartBeforeItsArmingIsNotChecked: a leaf started under a
// target armed after the start is not checked, even when another target of
// the workbench was armed before it.
func TestRelevance_StartBeforeItsArmingIsNotChecked(t *testing.T) {
	e := newRelEnv(t) // e.target armed an hour ago
	res, err := e.db.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id)
		VALUES ('Other group', 'custom', 'project', '2026-11-30', '2026-11-30', 'chat', ?)`, e.wb)
	e.must(err)
	other, _ := res.LastInsertId()
	res, err = e.db.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id, parent_id, created_at)
		VALUES ('Old task', 'custom', 'task', '2026-11-30', '2026-11-30', 'chat', ?, ?, '2026-11-30T10:00:00Z')`, e.wb, other)
	e.must(err)
	leaf, _ := res.LastInsertId()
	e.move(leaf, "in_progress", db.ActorAgent)
	_, err = e.db.Exec(`UPDATE target_status_history SET changed_at = ? WHERE target_id = ? AND to_status = 'in_progress'`,
		time.Now().Add(-30*time.Minute).UTC().Format(time.RFC3339), leaf)
	e.must(err)
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: other, ArmedAt: time.Now(), ArmedBy: "cli"}))
	var judged []string
	e.onRelevance = func(in watchman.RelevanceInput) { judged = append(judged, in.Title) }
	e.pass()
	e.wantUntouched(leaf, "in_progress")
	assert.NotContains(t, judged, "Old task")
}

// TestRelevance_FailedCloseIsRetried: a close that failed to write keeps
// the start's cursor (a restart judges it again) and backs off — nothing is
// judged again inside the backoff — then is written from the verdict it had
// while main has not moved, or judged again when main moved.
func TestRelevance_FailedCloseIsRetried(t *testing.T) {
	for _, c := range []struct {
		name      string
		mainMoves bool
		calls     int
	}{
		{"main unchanged: the verdict is reused", false, 2},
		{"main moved: judged again", true, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newRelEnv(t)
			leaf := e.startedLeaf("Add the export")
			other := e.startedLeaf("Add the import")
			_, err := e.db.Exec(`CREATE TRIGGER fail_comment BEFORE INSERT ON project_comments BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
			e.must(err)
			e.pass()
			e.wantUntouched(leaf, "in_progress")
			e.pass()
			assert.Equal(t, 1, e.calls(), "within the backoff nothing is judged again")
			e.wantUntouched(other, "in_progress")
			cur, err := e.db.WatchmanLeafStartCursor(e.wb)
			e.must(err)
			assert.Zero(t, cur, "the cursor waits on the failed close")
			_, err = e.db.Exec(`DROP TRIGGER fail_comment`)
			e.must(err)
			if c.mainMoves {
				e.rmu.Lock()
				e.head = "m2"
				e.rmu.Unlock()
			}
			e.later(relevanceBackoff + time.Minute)
			e.pass()
			e.wantClosed(leaf, "done", "done", "Watchman: the export landed ("+shortA+")")
			e.wantClosed(other, "done", "done", "Watchman: the export landed ("+shortA+")")
			assert.Equal(t, c.calls, e.calls())
			if r := e.rel(leaf); c.mainMoves {
				assert.Equal(t, "m2", r.MainHead)
			} else {
				assert.Equal(t, "m1", r.MainHead)
			}
		})
	}
}

// TestRelevance_FailedCloseSurvivesAFailedRetryFetch: a failed close whose
// retry finds the checkout unfetchable keeps its verdict and the cursor —
// the cursor scan of the same pass does not take the start over — and is
// written from that verdict once main can be read again.
func TestRelevance_FailedCloseSurvivesAFailedRetryFetch(t *testing.T) {
	e := newRelEnv(t)
	leaf := e.startedLeaf("Add the export")
	_, err := e.db.Exec(`CREATE TRIGGER fail_comment BEFORE INSERT ON project_comments BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	e.must(err)
	e.pass()
	e.wantUntouched(leaf, "in_progress")
	_, err = e.db.Exec(`DROP TRIGGER fail_comment`)
	e.must(err)
	e.rmu.Lock()
	e.fetchErr = errors.New("network down")
	e.rmu.Unlock()
	e.later(relevanceBackoff + time.Minute)
	e.pass()
	e.wantUntouched(leaf, "in_progress")
	cur, err := e.db.WatchmanLeafStartCursor(e.wb)
	e.must(err)
	assert.Zero(t, cur, "the cursor still waits on the failed close")
	e.twin.rel.mu.Lock()
	require.Len(t, e.twin.rel.pending, 1)
	for _, p := range e.twin.rel.pending {
		assert.NotNil(t, p.verdict, "the verdict is kept")
	}
	e.twin.rel.mu.Unlock()
	e.rmu.Lock()
	e.fetchErr = nil
	e.rmu.Unlock()
	e.later(2 * (relevanceBackoff + time.Minute)) // later counts from the real now
	e.pass()
	e.wantClosed(leaf, "done", "done", "Watchman: the export landed ("+shortA+")")
	assert.Equal(t, 1, e.calls(), "written from the kept verdict, not judged again")
}

// TestRelevance_StartOfABackedOffLeafIsRetried: a leaf backed off by a
// failed sweep check that is then started gets its start check after the
// backoff (kept for a retry, not lost); a newer start of the same leaf is
// kept on its own.
func TestRelevance_StartOfABackedOffLeafIsRetried(t *testing.T) {
	e := newRelEnv(t)
	leaf := e.leaf("Add the export", "")
	e.relErr = errors.New("timeout")
	e.sweep()
	require.Equal(t, 1, e.calls())
	e.relErr = nil
	e.move(leaf, "in_progress", db.ActorAgent)
	e.pass()
	assert.Equal(t, 1, e.calls(), "backed off: not judged yet")
	e.twin.rel.mu.Lock()
	kept := len(e.twin.rel.pending)
	e.twin.rel.mu.Unlock()
	require.Equal(t, 1, kept, "the start is kept for a retry")
	e.move(leaf, "todo", db.ActorAgent)
	e.move(leaf, "in_progress", db.ActorAgent) // started again meanwhile
	e.pass()
	e.twin.rel.mu.Lock()
	kept = len(e.twin.rel.pending)
	e.twin.rel.mu.Unlock()
	assert.Equal(t, 2, kept, "the newer start is kept too")
	e.later(relevanceBackoff + time.Minute)
	e.pass()
	e.wantClosed(leaf, "done", "done", "Watchman: the export landed ("+shortA+")")
	e.twin.rel.mu.Lock()
	kept = len(e.twin.rel.pending)
	e.twin.rel.mu.Unlock()
	assert.Zero(t, kept, "the older start found the leaf moved on, the newer one closed it")
}

// TestRelevance_PutOffStartDroppedWhenTakenBack: a start kept for a retry
// whose target is taken back is dropped before any fetch or call.
func TestRelevance_PutOffStartDroppedWhenTakenBack(t *testing.T) {
	for _, rearm := range []bool{false, true} {
		name := "taken back"
		if rearm {
			name = "taken back and armed again"
		}
		t.Run(name, func(t *testing.T) { putOffStartDroppedWhenTakenBack(t, rearm) })
	}
}

func putOffStartDroppedWhenTakenBack(t *testing.T, rearm bool) {
	e := newRelEnv(t)
	leaf := e.leaf("Add the export", "")
	e.badDir = e.addFolder(leaf)
	e.move(leaf, "in_progress", db.ActorAgent)
	_, err := e.db.Exec(`UPDATE target_status_history SET changed_at = ? WHERE target_id = ? AND to_status = 'in_progress'`,
		time.Now().Add(-10*time.Minute).UTC().Format(time.RFC3339), leaf)
	e.must(err)
	e.pass()
	e.twin.rel.mu.Lock()
	require.Len(t, e.twin.rel.pending, 1)
	e.twin.rel.mu.Unlock()
	e.disarmTarget()
	if rearm {
		// Armed again after the start: the old start is not under it.
		e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: time.Now(), ArmedBy: "cli"}))
	}
	e.rmu.Lock()
	e.badDir = ""
	fetches := len(e.fetches)
	e.rmu.Unlock()
	e.later(relevanceBackoff + time.Minute)
	e.pass()
	e.rmu.Lock()
	assert.Equal(t, fetches, len(e.fetches), "no fetch")
	e.rmu.Unlock()
	assert.Equal(t, 0, e.calls())
	e.twin.rel.mu.Lock()
	assert.Empty(t, e.twin.rel.pending, "dropped")
	e.twin.rel.mu.Unlock()
	e.wantUntouched(leaf, "in_progress")
}

// TestRelevance_PrunesEndedGateWaitsAndBackoffs: a gate wait whose item ended
// and the backoffs that ran out are forgotten by the next pass.
func TestRelevance_PrunesEndedGateWaitsAndBackoffs(t *testing.T) {
	e := newRelEnv(t)
	id, _, err := queueItem(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: e.target, Kind: "merge", RefKind: "round", RefID: 77})
	e.must(err)
	e.twin.gateFirstWait(id, time.Now())
	e.twin.backOff("/somewhere")
	e.twin.backOffLeaf(42)
	e.pass()
	e.twin.rel.mu.Lock()
	assert.Len(t, e.twin.rel.gateSince, 1, "an open item keeps its wait")
	e.twin.rel.mu.Unlock()
	_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'superseded' WHERE id = ?`, id)
	e.must(err)
	e.later(relevanceBackoff + time.Minute)
	e.pass()
	e.twin.rel.mu.Lock()
	defer e.twin.rel.mu.Unlock()
	assert.Empty(t, e.twin.rel.gateSince)
	assert.Empty(t, e.twin.rel.backoff)
	assert.Empty(t, e.twin.rel.leafBackoff)
}

// TestRelevance_LineGoesToTheLeafsSession: the line goes to the live session
// bound to the closed leaf when there is one, not to the group's too.
func TestRelevance_LineGoesToTheLeafsSession(t *testing.T) {
	e := newRelEnv(t)
	leaf := e.startedLeaf("Add the export")
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id, agent_state, agent_state_at)
		VALUES (?, 'claude', 'Leaf session', '/tmp/acme', 'uuid2', ?, 'waiting', ?)`, e.wb, leaf, db.AgentStateStamp(time.Now()))
	e.must(err)
	own, _ := res.LastInsertId()
	e.port.mu.Lock()
	e.port.live[own] = true
	e.port.mu.Unlock()
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: own, ArmedAt: time.Now(), ArmedBy: "cli"}))
	e.pass()
	e.port.mu.Lock()
	defer e.port.mu.Unlock()
	require.Len(t, e.port.lines, 1)
	assert.Equal(t, own, e.port.lines[0].SessionID)
}

// TestReadPlan_StaysInTheCheckout: the plan is read through os.OpenInRoot —
// no "..", absolute path or symlink leaves the checkout — and only a regular
// file.
func TestReadPlan_StaysInTheCheckout(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret.md"), []byte("### Task 1: x"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "plan.md"), []byte("### Task 1: ok"), 0o600))
	require.NoError(t, os.Symlink(filepath.Join(outside, "secret.md"), filepath.Join(dir, "link.md")))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "sub.md"), 0o755))
	text, err := readPlan(dir, "plan.md")
	require.NoError(t, err)
	assert.Equal(t, "### Task 1: ok", text)
	for _, p := range []string{"link.md", "../" + filepath.Base(outside) + "/secret.md", filepath.Join(outside, "secret.md"), "sub.md"} {
		_, err := readPlan(dir, p)
		assert.Error(t, err, p)
	}
}

// A plan past the goal draft's 512 KB still gives the check its last task.
func TestReadPlan_KeepsOneMegabyte(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "plan.md"), make([]byte, 1<<20+1), 0o600))
	text, err := readPlan(dir, "plan.md")
	require.NoError(t, err)
	assert.Len(t, text, 1<<20)
}

// A FIFO named as the plan is refused without being opened: an open of its
// read end would block the relevance pass until a writer came (P2-14). (On
// the old open-then-stat code this test never returns.)
func TestReadPlan_FIFOIsRefusedWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "plan.md"), 0o600))
	_, err := readPlan(dir, "plan.md")
	require.ErrorIs(t, err, errNotRegularPlan)
	require.NoError(t, os.Symlink("plan.md", filepath.Join(dir, "link.md")))
	_, err = readPlan(dir, "link.md")
	require.ErrorIs(t, err, errNotRegularPlan, "through a symlink in the checkout too")
}

// TestRelevance_SweepRequestedMidSweepStaysOwed: a request that arrives
// while its root is being swept is not lost with the one being served.
func TestRelevance_SweepRequestedMidSweepStaysOwed(t *testing.T) {
	e := newRelEnv(t)
	e.leaf("Add the export", "")
	e.verdict = watchman.RelevanceVerdict{Verdict: watchman.RelevanceCurrent}
	e.onRelevance = func(watchman.RelevanceInput) { e.twin.oweSweep(e.target) }
	e.sweep()
	e.twin.rel.mu.Lock()
	_, owed := e.twin.rel.roots[e.target]
	e.twin.rel.mu.Unlock()
	assert.True(t, owed, "the newer request stays owed")
	e.onRelevance = nil
	e.pass()
	e.twin.rel.mu.Lock()
	_, owed = e.twin.rel.roots[e.target]
	e.twin.rel.mu.Unlock()
	assert.False(t, owed, "served by the next pass")
}

// TestRelevance_StartActsOnAStoredVerdict: a verdict the merge gate's check
// stored at main's head (obsolete, with evidence) closes the leaf at its next
// start through the same compare-and-set, without a second call.
func TestRelevance_StartActsOnAStoredVerdict(t *testing.T) {
	e := newRelEnv(t)
	leaf := e.leaf("Add the export", "")
	_, err := e.db.PutWatchmanRelevanceVerdict(db.WatchmanRelevance{TargetID: leaf, MainHead: "m1", Verdict: watchman.RelevanceObsolete,
		Reason: "the export was removed", Commits: fullA, CheckedAt: time.Now()})
	e.must(err)
	e.move(leaf, "in_progress", db.ActorAgent)
	e.pass()
	assert.Equal(t, 0, e.calls())
	e.wantClosed(leaf, "dismissed", "obsolete", "Watchman: the export was removed ("+shortA+")")
	assert.Equal(t, []string{fmt.Sprintf("Watchman: task #%d is obsolete: the export was removed (%s). It is closed; take the next one.", leaf, shortA)}, e.lineTexts())
}

// TestRelevance_BoardReadErrorKeepsTheCursor: a start whose checkout cannot
// be read from the board (not a fetch failure) keeps the cursor on it.
func TestRelevance_BoardReadErrorKeepsTheCursor(t *testing.T) {
	e := newRelEnv(t)
	leaf := e.startedLeaf("Add the export")
	// A folder id no row has (foreign keys off on one connection to write it).
	conn, err := e.db.Conn(context.Background())
	e.must(err)
	for _, q := range []string{`PRAGMA foreign_keys = OFF`, fmt.Sprintf(`UPDATE targets SET workbench_folder_id = 9999 WHERE id = %d`, leaf), `PRAGMA foreign_keys = ON`} {
		_, err = conn.ExecContext(context.Background(), q)
		e.must(err)
	}
	e.must(conn.Close())
	e.pass()
	e.wantUntouched(leaf, "in_progress")
	cur, err := e.db.WatchmanLeafStartCursor(e.wb)
	e.must(err)
	assert.Zero(t, cur)
	_, err = e.db.Exec(`UPDATE targets SET workbench_folder_id = NULL WHERE id = ?`, leaf)
	e.must(err)
	e.pass()
	e.wantClosed(leaf, "done", "done", "Watchman: the export landed ("+shortA+")")
}

// TestRelevance_FailingLeavesDoNotStarveTheRest: leaves whose check fails
// are backed off, so the next pass spends its checks on the others.
func TestRelevance_FailingLeavesDoNotStarveTheRest(t *testing.T) {
	e := newRelEnv(t)
	for i := range RelevancePerPass {
		e.leaf(fmt.Sprintf("Fail %d", i), "")
	}
	good := e.leaf("Add the export", "")
	e.twin.d.Relevance = func(_ context.Context, in watchman.RelevanceInput) (watchman.RelevanceVerdict, error) {
		e.rmu.Lock()
		e.relCalls++
		e.rmu.Unlock()
		if strings.HasPrefix(in.Title, "Fail") {
			return watchman.RelevanceVerdict{}, errors.New("timeout")
		}
		return e.verdict, nil
	}
	e.sweep()
	assert.Equal(t, RelevancePerPass, e.calls())
	e.wantUntouched(good, "todo")
	e.pass()
	assert.Equal(t, RelevancePerPass+1, e.calls(), "only the unvisited leaf is judged")
	e.wantClosed(good, "done", "done", "Watchman: the export landed ("+shortA+")")
}

// TestRelevance_HandoverOwesBeforeTheClaim: the handover start enqueues the
// sweep before its start claim, so nothing runs between the claim and the
// launch.
func TestRelevance_HandoverOwesBeforeTheClaim(t *testing.T) {
	base, _ := continueEnv(t, func() error { return nil })
	e := &relEnv{twinEnv: base}
	e.armTarget()
	e.twin.d.Relevance = func(context.Context, watchman.RelevanceInput) (watchman.RelevanceVerdict, error) {
		return watchman.RelevanceVerdict{}, nil
	}
	owedAtClaim := false
	prev := beforeStartClaim
	beforeStartClaim = func() {
		e.twin.rel.mu.Lock()
		_, owedAtClaim = e.twin.rel.roots[e.target]
		e.twin.rel.mu.Unlock()
	}
	t.Cleanup(func() { beforeStartClaim = prev })
	e.run()
	assert.True(t, owedAtClaim)
	assert.Equal(t, 1, e.startCount())
}
