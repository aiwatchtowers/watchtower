package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// closeEnv is a driveEnv with a goal on the armed target, a done leaf and a
// live session on it whose merge the merge step recorded. CloseSession stands
// for orchestrator.CloseUnattended: refuse is its checks' answer, between runs
// after the stop, marked after the mark, and the delete writes With in its
// transaction.
type closeEnv struct {
	*driveEnv
	leafID, worker int64
	refuse         func(id int64) error
	between        func(id int64) error
	marked         func(id int64)
	stops, calls   []int64
}

func newCloseEnv(t *testing.T) *closeEnv {
	t.Helper()
	e := &closeEnv{driveEnv: newDriveEnv(t)}
	setGoalOn(t, e.db, e.target, "a")
	e.leafID = e.leaf("Build the export", "done")
	e.worker = e.newSession(e.leafID)
	e.mergeOf(e.worker, e.leafID, OutcomeMerged, "", "task/a")
	e.twin.d.CloseSession = e.closeSession
	return e
}

func (e *closeEnv) closeSession(ctx context.Context, r CloseRequest) error {
	e.calls = append(e.calls, r.SessionID)
	if e.refuse != nil {
		if err := e.refuse(r.SessionID); err != nil {
			return err
		}
	}
	still := func(tx *sql.Tx) error { return r.Still(ctx, tx) }
	if err := e.db.WithTx(still); err != nil {
		return err
	}
	stopped := false
	if _, live, _ := e.port.Live(ctx, r.SessionID); live {
		e.port.mu.Lock()
		delete(e.port.live, r.SessionID)
		e.port.mu.Unlock()
		e.stops = append(e.stops, r.SessionID)
		stopped = true
	}
	if e.between != nil {
		if err := e.between(r.SessionID); err != nil {
			return err
		}
	}
	stamp := fmt.Sprintf("2026-12-01T09:00:%02dZ", len(e.calls))
	if _, err := e.db.MarkTerminalClosing(ctx, r.SessionID, stamp, func(tx *sql.Tx) error {
		if err := still(tx); err != nil {
			return err
		}
		return r.Marked(tx, stamp, stopped)
	}); err != nil {
		return err
	}
	if e.marked != nil {
		e.marked(r.SessionID)
	}
	_, err := e.db.DeleteMarkedChildlessTerminalSession(ctx, r.SessionID, stamp, still, r.With)
	if err != nil {
		e.must(e.db.ClearTerminalDeleteRequested(ctx, r.SessionID, stamp))
	}
	return err
}

// dies runs a pass whose process dies right after the close's mark, once what
// (nil = nothing) has happened, and gives the twin of the next process.
func (e *closeEnv) dies(what func(id int64)) *Twin {
	e.t.Helper()
	e.marked = func(id int64) {
		if what != nil {
			what(id)
		}
		panic("the process died")
	}
	assert.Panics(e.t, func() { e.pass() })
	e.marked = nil
	return NewTwin(e.twin.d)
}

// appDeletes is the app's launch finishing the delete of a marked row.
func (e *closeEnv) appDeletes(id int64) {
	_, err := e.db.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, id)
	e.must(err)
}

func (e *closeEnv) pass() int {
	e.t.Helper()
	n, err := e.twin.CloseMerged(context.Background())
	e.must(err)
	return n
}

func (e *closeEnv) exists(id int64) bool {
	e.t.Helper()
	var n int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM terminal_sessions WHERE id = ?`, id).Scan(&n))
	return n == 1
}

func (e *closeEnv) lines() []string {
	e.t.Helper()
	var out []string
	for _, n := range notes(e.t, e.db) {
		out = append(out, n.text)
	}
	return out
}

func TestCloseMerged_AllFourConditions(t *testing.T) {
	e := newCloseEnv(t)
	assert.Equal(t, 1, e.pass())
	assert.False(t, e.exists(e.worker))
	assert.Equal(t, []int64{e.worker}, e.stops)
	assert.Equal(t, []string{"**Closed** · session #2 after its merge"}, e.lines())
	assert.Zero(t, e.pass(), "nothing left to close")
	assert.Len(t, e.lines(), 1)
}

// A finished session is closed too, without a stop.
func TestCloseMerged_FinishedSession(t *testing.T) {
	e := newCloseEnv(t)
	e.finishSession(e.worker)
	assert.Equal(t, 1, e.pass())
	assert.Empty(t, e.stops)
	assert.False(t, e.exists(e.worker))
}

func TestCloseMerged_KeptWithLiveChild(t *testing.T) {
	e := newCloseEnv(t)
	child := e.newSession(0)
	_, err := e.db.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, e.worker, child)
	e.must(err)
	assert.Zero(t, e.pass())
	assert.Empty(t, e.calls)
	assert.True(t, e.exists(e.worker))
}

// A helper on a merged leaf of its own goes first, its parent in the same pass.
func TestCloseMerged_HelperThenItsParent(t *testing.T) {
	e := newCloseEnv(t)
	leaf := e.leaf("Helper's part", "done")
	child := e.newSession(leaf)
	_, err := e.db.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, e.worker, child)
	e.must(err)
	e.mergeOf(child, leaf, OutcomeMerged, "", "task/b")
	assert.Equal(t, 2, e.pass())
	assert.Equal(t, []int64{child, e.worker}, e.calls)
}

// What the close would lose keeps the session, and the owner reads why, once.
func TestCloseMerged_KeptWithUnmergedWork(t *testing.T) {
	e := newCloseEnv(t)
	e.refuse = func(int64) error { return &CloseRefusal{Why: "worktree wt: uncommitted changes"} }
	assert.Zero(t, e.pass())
	assert.True(t, e.exists(e.worker))
	assert.Empty(t, e.stops)
	want := []string{"**Kept** · session #2 after its merge: worktree wt: uncommitted changes"}
	assert.Equal(t, want, e.lines())
	assert.Zero(t, e.pass())
	assert.Len(t, e.calls, 1, "not asked again at once")
	e.advance(closeRetryAfter)
	assert.Zero(t, e.pass())
	assert.Len(t, e.calls, 2)
	assert.Equal(t, want, e.lines(), "said once")

	e.refuse = nil
	e.advance(closeRetryAfter)
	assert.Equal(t, 1, e.pass(), "the work was saved")
}

// The owner's lines cannot be saved before the close: the session stays, with a
// new try after five minutes, and the one that saves them closes it.
func TestCloseMerged_KeptWhenOwnerLinesAreNotSaved(t *testing.T) {
	e := newCloseEnv(t)
	e.refuse = func(int64) error {
		return fmt.Errorf("#2 was not stopped: %w", &CloseRefusal{Why: "could not save what you wrote in this session"})
	}
	assert.Zero(t, e.pass())
	assert.True(t, e.exists(e.worker))
	assert.Equal(t, []string{"**Kept** · session #2 after its merge: could not save what you wrote in this session"}, e.lines())
	e.refuse = nil
	e.advance(closeRetryAfter - time.Second)
	assert.Zero(t, e.pass())
	assert.Len(t, e.calls, 1)
	e.advance(time.Second)
	assert.Equal(t, 1, e.pass())
	assert.False(t, e.exists(e.worker))
}

func TestCloseMerged_KeptOnSharedWorktree(t *testing.T) {
	e := newCloseEnv(t)
	e.refuse = func(int64) error { return &CloseRefusal{Why: "worktree wt: another session works in it"} }
	assert.Zero(t, e.pass())
	assert.True(t, e.exists(e.worker))
	assert.Equal(t, []string{"**Kept** · session #2 after its merge: worktree wt: another session works in it"}, e.lines())
}

func TestCloseMerged_KeptWhenLeafNotDone(t *testing.T) {
	e := newCloseEnv(t)
	_, err := e.db.Exec(`UPDATE targets SET status = 'in_progress' WHERE id = ?`, e.leafID)
	e.must(err)
	assert.Zero(t, e.pass())
	assert.Empty(t, e.calls)
}

// Done without a verified merge (the owner moved the card, or settled the
// merge himself) is the owner's to close.
func TestCloseMerged_KeptWithoutVerifiedMerge(t *testing.T) {
	e := newCloseEnv(t)
	_, err := e.db.Exec(`UPDATE watchman_items SET outcome = 'parked' WHERE kind = 'merge'`)
	e.must(err)
	assert.Zero(t, e.pass())
	assert.Empty(t, e.calls)
	assert.Empty(t, e.lines())
}

func TestCloseMerged_UnarmedNeverTouched(t *testing.T) {
	e := newCloseEnv(t)
	e.disarmTarget()
	assert.Zero(t, e.pass())
	assert.Empty(t, e.calls)
	assert.True(t, e.exists(e.worker))
}

// The owner takes the session back between the list and the stop.
func TestCloseMerged_TakenBackMeanwhile(t *testing.T) {
	e := newCloseEnv(t)
	e.refuse = func(int64) error { e.disarmTarget(); return nil }
	assert.Zero(t, e.pass())
	assert.Empty(t, e.stops)
	assert.True(t, e.exists(e.worker))
	assert.Empty(t, e.lines())
}

// The process dies between the stop and the close: the next one finds a
// stopped session that still meets the rule and closes it, with one line.
func TestCloseMerged_StopThenCrashClosesNextPass(t *testing.T) {
	e := newCloseEnv(t)
	e.between = func(int64) error { return errors.New("the host closed") }
	assert.Zero(t, e.pass())
	assert.Equal(t, []int64{e.worker}, e.stops)
	assert.True(t, e.exists(e.worker))
	assert.Empty(t, e.lines(), "no line of a failure that may pass")

	e.between = nil
	again := NewTwin(e.twin.d) // a new process
	n, err := again.CloseMerged(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Len(t, e.stops, 1)
	assert.Equal(t, []string{"**Closed** · session #2 after its merge"}, e.lines())
}

// A finished session armed by its own row alone waits out a refused close: the
// cycle's prune keeps it, and the pass after the owner cleaned up closes it.
func TestCloseMerged_RefusedCloseOutlivesThePrune(t *testing.T) {
	e := newCloseEnv(t)
	e.disarmTarget()
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: e.worker, ArmedAt: e.now(), ArmedBy: "cli"}))
	e.finishSession(e.worker)
	e.refuse = func(int64) error { return &CloseRefusal{Why: "worktree wt: uncommitted changes"} }
	assert.Zero(t, e.pass())
	assert.Len(t, e.calls, 1)
	_, err := e.db.PruneWatchmanArming()
	e.must(err)

	e.refuse = nil
	e.advance(closeRetryAfter)
	assert.Equal(t, 1, e.pass())
	assert.False(t, e.exists(e.worker))
}

// The process dies between the mark and the delete: the next one shows the
// session again, background AI paused or not, and closes it with one line.
func TestCloseMerged_MarkThenCrashClosesNextPass(t *testing.T) {
	e := newCloseEnv(t)
	again := e.dies(nil)
	mark, err := e.db.TerminalDeleteRequestedAt(context.Background(), e.worker)
	e.must(err)
	assert.NotEmpty(t, mark, "hidden from every list")

	again.SettleCloses(context.Background())
	mark, err = e.db.TerminalDeleteRequestedAt(context.Background(), e.worker)
	e.must(err)
	assert.Empty(t, mark)
	assert.Empty(t, e.lines())

	n, err := again.CloseMerged(context.Background())
	e.must(err)
	assert.Equal(t, 1, n)
	assert.Len(t, e.stops, 1)
	assert.Equal(t, []string{"**Closed** · session #2 after its merge"}, e.lines())
}

// The cleanup may refuse what the next process finds; the line still says the
// agent was stopped, though not by this process.
func TestCloseMerged_MarkThenCrashThenKept(t *testing.T) {
	e := newCloseEnv(t)
	again := e.dies(nil)
	e.refuse = func(int64) error { return &CloseRefusal{Why: "worktree wt: uncommitted changes"} }
	n, err := again.CloseMerged(context.Background())
	e.must(err)
	assert.Zero(t, n)
	assert.True(t, e.exists(e.worker))
	assert.Equal(t, []string{"**Kept** · session #2 after its merge, its agent stopped: worktree wt: uncommitted changes"}, e.lines())
}

// The app's launch deletes the row the twin marked, after the twin's process
// died or while its close still runs: the line is written once either way.
func TestCloseMerged_AppDeletesTheMarkedRowFirst(t *testing.T) {
	closed := []string{"**Closed** · session #2 after its merge"}
	t.Run("after a crash", func(t *testing.T) {
		e := newCloseEnv(t)
		again := e.dies(e.appDeletes)
		assert.Empty(t, e.lines())
		for range 2 {
			n, err := again.CloseMerged(context.Background())
			e.must(err)
			assert.Zero(t, n)
			assert.Equal(t, closed, e.lines())
		}
	})
	t.Run("during the close", func(t *testing.T) {
		e := newCloseEnv(t)
		e.marked = e.appDeletes
		for range 2 {
			e.pass()
			assert.Equal(t, closed, e.lines())
		}
	})
}

// Each reason is said once, with the stop of the agent when there was one.
func TestCloseMerged_OneLineForEachReason(t *testing.T) {
	e := newCloseEnv(t)
	twin := e.twin
	kept := func(r *CloseRefusal) []string {
		e.refuse = func(int64) error { return r }
		e.advance(closeRetryAfter)
		n, err := twin.CloseMerged(context.Background())
		e.must(err)
		assert.Zero(t, n)
		return e.lines()
	}
	const dirty, unmerged = "worktree wt: uncommitted changes", "branch task/a: its commits are not merged"
	want := []string{"**Kept** · session #2 after its merge: " + dirty}
	assert.Equal(t, want, kept(&CloseRefusal{Why: dirty}))
	assert.Equal(t, want, kept(&CloseRefusal{Why: dirty}), "said already")

	want = append(want, "**Kept** · session #2 after its merge, its agent stopped: "+unmerged)
	assert.Equal(t, want, kept(&CloseRefusal{Why: unmerged, Stopped: true}))
	delete(e.port.live, e.worker)
	assert.Equal(t, want, kept(&CloseRefusal{Why: unmerged}), "the next try finds it stopped")
	twin = NewTwin(e.twin.d)
	assert.Equal(t, want, kept(&CloseRefusal{Why: unmerged}), "a new process does not know who stopped it")
	want = append(want, "**Kept** · session #2 after its merge: "+dirty)
	assert.Equal(t, want, kept(&CloseRefusal{Why: dirty}), "an earlier reason that holds again is the last line again")
	assert.Equal(t, want, kept(&CloseRefusal{Why: dirty}), "and is said once")

	const shared = "worktree wt: another session works in it"
	want = append(want, "**Kept** · session #2 after its merge: "+shared)
	assert.Equal(t, want, kept(&CloseRefusal{Why: shared}), "a new reason is said, stopped or not")
}

// A reason that differs only in its numbers is the same reason; another name is
// another one.
func TestCloseMerged_ChangingNumbersAreOneReason(t *testing.T) {
	e := newCloseEnv(t)
	for i, why := range []string{
		"worktree wt: session #7 works in it (process 4711), at 1f0c9ab2",
		"worktree wt: session #12 works in it (process 99), at 77e01d4",
		"worktree task-41: uncommitted changes",
		"worktree task-42: uncommitted changes",
	} {
		e.refuse = func(int64) error { return &CloseRefusal{Why: why} }
		e.advance(closeRetryAfter)
		e.pass()
		assert.Len(t, e.lines(), []int{1, 1, 2, 3}[i], why)
	}
}

// A refusal known when the daemon stops is still said: the next process may
// never learn it (a session taken back leaves its list).
func TestCloseMerged_SaysTheRefusalWhenTheDaemonStops(t *testing.T) {
	e := newCloseEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.refuse = func(int64) error {
		cancel()
		return &CloseRefusal{Why: "it was taken back; its worktree was already removed"}
	}
	_, _ = e.twin.CloseMerged(ctx)
	assert.Equal(t, []string{"**Kept** · session #2 after its merge: it was taken back; its worktree was already removed"}, e.lines())
}

// The line goes with the delete: one that cannot be written keeps the row.
func TestCloseMerged_LineAndDeleteTogether(t *testing.T) {
	e := newCloseEnv(t)
	_, err := e.db.Exec(`CREATE TRIGGER no_chat BEFORE INSERT ON chat_messages BEGIN SELECT RAISE(ABORT, 'later'); END`)
	e.must(err)
	assert.Zero(t, e.pass())
	assert.True(t, e.exists(e.worker))
	_, err = e.db.Exec(`DROP TRIGGER no_chat`)
	e.must(err)
	e.advance(closeRetryAfter + time.Second)
	assert.Equal(t, 1, e.pass())
	assert.Len(t, e.lines(), 1)
}
