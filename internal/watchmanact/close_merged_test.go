package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// closeEnv is a driveEnv with a goal on the armed target, a done leaf and a
// live session on it whose merge the merge step recorded. CloseSession stands
// for orchestrator.CloseUnattended: refuse is its checks' answer, between runs
// after the stop, and the delete writes With in its transaction.
type closeEnv struct {
	*driveEnv
	leafID, worker int64
	refuse         func(id int64) error
	between        func(id int64) error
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
	if err := r.Still(ctx); err != nil {
		return err
	}
	if _, live, _ := e.port.Live(ctx, r.SessionID); live {
		e.port.mu.Lock()
		delete(e.port.live, r.SessionID)
		e.port.mu.Unlock()
		e.stops = append(e.stops, r.SessionID)
	}
	if e.between != nil {
		if err := e.between(r.SessionID); err != nil {
			return err
		}
	}
	return e.db.WithTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, r.SessionID); err != nil {
			return err
		}
		return r.With(tx)
	})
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
