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
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/watchman"
)

// --- keeping the tasks current (spec 2026-12-01-watchman-autofinish §3) ---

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
}

func newRelEnv(t *testing.T) *relEnv {
	t.Helper()
	e := &relEnv{twinEnv: newTwinEnv(t), head: "m1", logOut: "abc1234 Add the export\n",
		verdict: watchman.RelevanceVerdict{Verdict: watchman.RelevanceDoneAlready, Reason: "the export landed", Commits: []string{"abc1234"}}}
	e.armTarget()
	e.twin.d.Run = e.git
	e.twin.d.Fetch = func(_ context.Context, _, branch string) error {
		e.note("fetch " + branch)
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

func (e *relEnv) sweep() { e.twin.SweepRelevance(context.Background(), e.target) }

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
		{"full hash", watchman.RelevanceVerdict{Verdict: watchman.RelevanceDoneAlready, Reason: "the export landed", Commits: []string{"abc1234ffffffffffffffffffffffffffffffff0"}}, "done"},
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
			e.wantClosed(leaf, c.closed, choice, "Watchman: "+c.verdict.Reason+" (abc1234)")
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
		assert.Nil(t, e.rel(leaf), "no verdict: checked again next pass")
		e.relErr = nil
		e.sweep()
		assert.Equal(t, 2, e.calls())
		e.wantClosed(leaf, "done", "done", "Watchman: the export landed (abc1234)")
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
	assert.Equal(t, []string{"log", "--no-color", "--format=%h %s", "-n", "50", "--since=2026-11-30T10:00:00Z", "refs/remotes/origin/main",
		"--", "internal/watchmanact/ghpr.go", "internal/watchmanact/ghpr_test.go"}, e.logArgs[0])
	assert.Equal(t, []string{"log", "--no-color", "--format=%h %s", "-n", "50", "--since=2026-11-30T10:00:00Z", "refs/remotes/origin/main"}, e.logArgs[1])
	require.Len(t, inputs, 2)
	assert.Contains(t, inputs[0].PlanTask, "### Task 2: GitHub and git readers")
	assert.Equal(t, "abc1234 Add the export", inputs[0].Log)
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
	e.twin.CheckLeafStarts(context.Background())
	e.wantClosed(leaf, "done", "done", "Watchman: the export landed (abc1234)")
	want := fmt.Sprintf("Watchman: task #%d is done already: the export landed (abc1234). It is closed; take the next one.", leaf)
	assert.Equal(t, []string{want}, e.lineTexts())
	var startID int64
	e.must(e.db.QueryRow(`SELECT id FROM target_status_history WHERE target_id = ? AND to_status = 'in_progress'`, leaf).Scan(&startID))
	cur, err := e.db.WatchmanLeafStartCursor(e.wb)
	e.must(err)
	assert.Equal(t, startID, cur, "the cursor is on the start it checked")
	// The next pass has nothing new: no second check.
	e.twin.CheckLeafStarts(context.Background())
	assert.Equal(t, 1, e.calls())

	t.Run("obsolete wording", func(t *testing.T) {
		e := newRelEnv(t)
		leaf := e.startedLeaf("Add the export")
		e.verdict = watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "the export was removed", Commits: []string{"abc1234"}}
		e.twin.CheckLeafStarts(context.Background())
		e.wantClosed(leaf, "dismissed", "obsolete", "Watchman: the export was removed (abc1234)")
		assert.Equal(t, []string{fmt.Sprintf("Watchman: task #%d is obsolete: the export was removed (abc1234). It is closed; take the next one.", leaf)}, e.lineTexts())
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
			e.twin.CheckLeafStarts(context.Background())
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
		{"agent starts it, the start check sees it", "in_progress", func(e *relEnv) { e.twin.CheckLeafStarts(context.Background()) }},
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
			e.twin.CheckLeafStarts(context.Background())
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
		e.twin.CheckLeafStarts(context.Background())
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
	restarted.CheckLeafStarts(context.Background())
	e.wantClosed(leaf, "done", "done", "Watchman: the export landed (abc1234)")
	e.wantUntouched(before, "in_progress")
	assert.Equal(t, 1, e.calls())
}

func TestRelevance_HandoverStartSweeps(t *testing.T) {
	var e *relEnv
	base, itemID := continueEnv(t, func() error { e.note("start"); return nil })
	e = &relEnv{twinEnv: base, head: "m1", logOut: "abc1234 Add the export\n",
		verdict: watchman.RelevanceVerdict{Verdict: watchman.RelevanceDoneAlready, Reason: "the export landed", Commits: []string{"abc1234"}}}
	e.armTarget()
	e.twin.d.Run = e.git
	e.twin.d.Fetch = func(context.Context, string, string) error { e.note("fetch"); return nil }
	e.twin.d.Relevance = func(context.Context, watchman.RelevanceInput) (watchman.RelevanceVerdict, error) {
		e.note("relevance")
		return e.verdict, nil
	}
	leaf := e.leaf("Add the export", "")
	e.run()
	assert.Equal(t, []string{"fetch", "git log", "relevance", "start"}, e.seq, "the sweep runs before the start")
	e.wantClosed(leaf, "done", "done", "Watchman: the export landed (abc1234)")
	assert.Empty(t, e.item(itemID).Error)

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
		e.leaf("Add the export", "")
		e.run()
		assert.Equal(t, []string{"start"}, e.seq)
		assert.Empty(t, e.item(itemID).Error)
	})
}

// TestRelevance_StartForTargetSweeps: the drive/fix/restart start path
// sweeps the target before it starts the session.
func TestRelevance_StartForTargetSweeps(t *testing.T) {
	e := newStartEnv(t)
	r := &relEnv{twinEnv: e.twinEnv, head: "m1", logOut: "abc1234 Add the export\n",
		verdict: watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "gone", Commits: []string{"abc1234"}}}
	e.twin.d.Run = r.git
	e.twin.d.Fetch = func(context.Context, string, string) error { r.note("fetch"); return nil }
	e.twin.d.Relevance = func(context.Context, watchman.RelevanceInput) (watchman.RelevanceVerdict, error) {
		r.note("relevance")
		return r.verdict, nil
	}
	leaf := r.leaf("Add the export", "")
	require.True(t, e.start(e.req(0)))
	assert.Equal(t, []string{"fetch", "git log", "relevance"}, r.seq)
	assert.Equal(t, 1, e.calls)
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
	e.sweep()
	assert.Equal(t, RelevancePerPass+2, e.calls(), "the rest on the next pass")
	e.sweep()
	assert.Equal(t, RelevancePerPass+2, e.calls(), "all checked against this head")

	t.Run("leaf starts", func(t *testing.T) {
		e := newRelEnv(t)
		for i := range RelevancePerPass + 2 {
			e.startedLeaf(fmt.Sprintf("Task %d", i))
		}
		e.verdict = watchman.RelevanceVerdict{Verdict: watchman.RelevanceCurrent}
		e.twin.CheckLeafStarts(context.Background())
		assert.Equal(t, RelevancePerPass, e.calls())
		e.twin.CheckLeafStarts(context.Background())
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
	e.twin.CheckLeafStarts(context.Background())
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
	e.twin.CheckLeafStarts(context.Background())
	assert.Empty(t, e.seq)
}

func TestEvidenced(t *testing.T) {
	hashes := []string{"abc1234", "def5678"}
	v := evidenced(watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "  gone \n now ", Commits: []string{"ABC1234", "abc1234ff", "def5678"}}, hashes)
	assert.Equal(t, watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "gone now", Commits: []string{"abc1234", "def5678"}}, v)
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
