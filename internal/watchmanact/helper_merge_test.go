package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// helperEnv is a reviewEnv whose session is a helper on the branch of its
// covered, working parent, with a green PR #7 of that branch at h1.
type helperEnv struct {
	*reviewEnv
	gh       *fakeGH
	parent   int64
	above    ReviewPlace // the parent's place
	aboveErr error
	liveErr  error
	clock    time.Time
}

func newHelperEnv(t *testing.T) *helperEnv {
	t.Helper()
	e := &helperEnv{reviewEnv: newReviewEnv(t), gh: &fakeGH{def: "main", pr: openPR("h1"), local: "h1"},
		clock: time.Now().UTC().Truncate(time.Second)}
	e.parent = e.helperOfNewParent()
	e.port.live[e.parent] = true
	e.above = e.place
	e.twin.d.Clock = func() time.Time { return e.clock }
	e.twin.d.Run, e.twin.d.Fetch, e.twin.d.BranchWorktree = e.gh.run, e.gh.fetch, e.gh.branchWorktree
	e.twin.d.Live = func(ctx context.Context, id int64) (askanswer.LiveRun, bool, error) {
		if e.liveErr != nil {
			return askanswer.LiveRun{}, false, e.liveErr
		}
		return e.port.Live(ctx, id)
	}
	e.twin.d.ReviewPlace = func(_ context.Context, _, session int64) (ReviewPlace, error) {
		if session == e.session {
			return e.place, nil
		}
		return e.above, e.aboveErr
	}
	return e
}

// approve has the helper's work approved while the parent works.
func (e *helperEnv) approve() (review int64) {
	e.t.Helper()
	review = e.queueReview()
	e.run()
	wantOutcome(e.t, e.item(review), OutcomeApproved)
	require.Zero(e.t, e.mergeItems(), "the parent merges the branch")
	return review
}

// passAfter is one pass d later.
func (e *helperEnv) passAfter(d time.Duration) {
	e.clock = e.clock.Add(d)
	e.run()
}

// merge is the helper's merge item.
func (e *helperEnv) merge() db.WatchmanItem {
	e.t.Helper()
	require.Equal(e.t, 1, e.mergeItems())
	var id int64
	e.must(e.db.QueryRow(`SELECT id FROM watchman_items WHERE kind = 'merge'`).Scan(&id))
	return e.item(id)
}

func (e *helperEnv) setSession(id int64, col string, v any) {
	e.t.Helper()
	_, err := e.db.Exec(`UPDATE terminal_sessions SET `+col+` = ? WHERE id = ?`, v, id)
	e.must(err)
}

func (e *helperEnv) finishParent() { e.setSession(e.parent, "finished_at", "2026-12-01T00:00:00Z") }

// newTarget makes a target of the workbench under parent (0 = none).
func (e *twinEnv) newTarget(parent int64) int64 {
	e.t.Helper()
	return db.SeedTestWorkbenchTarget(e.t, e.db, e.wb, sql.NullInt64{Int64: parent, Valid: parent != 0}, "another")
}

// While the parent works on the branch nothing is queued, however long.
func TestHelperMerge_WaitsWhileParentWorks(t *testing.T) {
	for name, set := range map[string]func(e *helperEnv){
		"live":                    func(*helperEnv) {},
		"no session host to read": func(e *helperEnv) { e.twin.d.Live = nil },
		"the host does not answer": func(e *helperEnv) {
			e.port.live[e.parent] = false
			e.liveErr = errors.New("session host is closed")
		},
		"its place cannot be read": func(e *helperEnv) { e.aboveErr = errors.New("git: no such folder") },
	} {
		t.Run(name, func(t *testing.T) {
			e := newHelperEnv(t)
			e.approve()
			set(e)
			for range 4 {
				e.passAfter(time.Hour)
			}
			assert.Zero(t, e.mergeItems())
			e.finishParent()
			e.passAfter(time.Minute)
			wantOutcome(t, e.merge(), OutcomeMerged)
		})
	}
}

// The parent goes away with no approved round of its own: the helper's
// approved work is merged after all.
func TestHelperMerge_QueuedWhenParentGoes(t *testing.T) {
	for name, leave := range map[string]func(e *helperEnv){
		"closed": func(e *helperEnv) { e.finishParent() },
		// The helper's repeated finish_session passes on the approval it has
		// and queues no other review: only the mark keeps its merge owed.
		"closed after the helper finished": func(e *helperEnv) {
			e.setSession(e.session, "finished_at", "2026-12-01T00:00:00Z")
			e.finishParent()
		},
		"purged": func(e *helperEnv) {
			_, err := e.db.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, e.parent)
			e.must(err)
		},
		"left Watchman's control": func(e *helperEnv) {
			e.must(e.db.SetSessionTarget(e.parent, sql.NullInt64{Int64: e.newTarget(0), Valid: true}))
		},
		"moved to another branch": func(e *helperEnv) { e.above.Branch = "task/next" },
		"has nothing to review":   func(e *helperEnv) { e.above = ReviewPlace{Empty: true} },
		"closed, then Watchman restarted": func(e *helperEnv) {
			e.finishParent()
			e.twin = NewTwin(e.twin.d)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newHelperEnv(t)
			e.approve()
			leave(e)
			e.passAfter(time.Hour)
			wantOutcome(t, e.merge(), OutcomeMerged)
			e.passAfter(time.Hour)
			assert.Equal(t, 1, e.mergeItems(), "queued once")
			assert.Len(t, e.gh.mergeCalls(), 1)
		})
	}
}

// A parent whose agent exited without finish_session gets mergeGrace to come
// back; a run seen in between starts the wait anew.
func TestHelperMerge_ParentExitedWithoutFinish(t *testing.T) {
	e := newHelperEnv(t)
	e.approve()
	e.port.live[e.parent] = false
	e.passAfter(time.Minute)
	e.passAfter(mergeGrace - time.Minute)
	assert.Zero(t, e.mergeItems(), "it may come back")
	e.port.live[e.parent] = true
	e.passAfter(time.Hour)
	e.port.live[e.parent] = false
	e.passAfter(time.Hour)
	assert.Zero(t, e.mergeItems(), "gone anew only now")
	e.passAfter(mergeGrace)
	wantOutcome(t, e.merge(), OutcomeMerged)
}

// A restarted parent works on in the session that replaced it.
func TestHelperMerge_FollowsRestartedParent(t *testing.T) {
	e := newHelperEnv(t)
	e.approve()
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		VALUES (?, 'claude', 'Parent again', '/tmp/acme', 'uuid-again', ?)`, e.wb, e.target)
	e.must(err)
	again, _ := res.LastInsertId()
	e.port.live[again] = true
	_, err = e.db.Exec(`INSERT INTO watchman_starts (target_id, cause, session_id, started_at, ok, replaces_session_id)
		VALUES (?, 'restart', ?, '2026-12-01T00:00:00Z', 1, ?)`, e.target, again, e.parent)
	e.must(err)
	e.finishParent()
	e.passAfter(time.Hour)
	assert.Zero(t, e.mergeItems())
	e.setSession(again, "finished_at", "2026-12-01T00:00:00Z")
	e.passAfter(time.Hour)
	wantOutcome(t, e.merge(), OutcomeMerged)
}

// Taken back, nothing is queued; handed over again, the work still lands.
func TestHelperMerge_TakenBackQueuesNothing(t *testing.T) {
	e := newHelperEnv(t)
	e.approve()
	e.disarm()
	_, err := e.db.DeleteWatchmanArming("target", e.target)
	e.must(err)
	e.finishParent()
	e.passAfter(time.Hour)
	assert.Zero(t, e.mergeItems())
	e.arm()
	e.passAfter(time.Hour)
	wantOutcome(t, e.merge(), OutcomeMerged)
}

// parentApproved has the parent's own round at head approved, its merge
// item left with outcome, and the parent finished.
func (e *helperEnv) parentApproved(head, folder, outcome string) {
	e.t.Helper()
	round, err := e.db.CreateReviewRound(db.ReviewRound{ProjectID: e.wb, SessionID: sql.NullInt64{Int64: e.parent, Valid: true},
		Source: db.ReviewSourceFolder, FolderRoot: folder, BaseSHA: "b1", BaseLabel: "main", TreeSHA: "t2", HeadSHA: head})
	e.must(err)
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		id, _, err := db.QueueWatchmanMergeTx(tx, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.parent, TargetID: e.target,
			RefKind: "round", RefID: round, ApprovedHead: head, Question: "task/export"})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE watchman_items SET state = 'done', outcome = ? WHERE id = ?`, outcome, id)
		return err
	}))
	e.finishParent()
}

// The parent's own approval holds the helper's work: nothing more to merge,
// also when the helper was cleaned up meanwhile. One that does not hold it,
// or stands in another repository, changes nothing.
func TestHelperMerge_CoveredByTheParentsApproval(t *testing.T) {
	for name, c := range map[string]struct {
		head, folder, outcome string
		ancestor, purge       bool
		merges                int // the helper's
	}{
		"same head":                 {head: "h1", folder: "/tmp/acme", outcome: OutcomeMerged},
		"a later head":              {head: "h2", folder: "/tmp/acme", outcome: OutcomeParked, ancestor: true},
		"the helper was cleaned up": {head: "h2", folder: "/tmp/acme", outcome: OutcomeMerged, ancestor: true, purge: true},
		"a head without it":         {head: "h2", folder: "/tmp/acme", outcome: OutcomeMerged, merges: 1},
		"superseded":                {head: "h2", folder: "/tmp/acme", outcome: OutcomeSuperseded, ancestor: true, merges: 1},
		"another repository":        {head: "h1", folder: "/tmp/clone", outcome: OutcomeMerged, merges: 1},
	} {
		t.Run(name, func(t *testing.T) {
			e := newHelperEnv(t)
			e.gh.repos = map[string]string{"/tmp/clone": "/tmp/clone/.git"}
			e.approve()
			if c.purge {
				_, err := e.db.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, e.session)
				e.must(err)
				e.passAfter(time.Hour)
				require.Zero(t, e.mergeItems(), "the parent works on")
			}
			e.gh.inUmb = c.ancestor
			e.parentApproved(c.head, c.folder, c.outcome)
			e.passAfter(time.Hour)
			assert.Equal(t, 1+c.merges, e.mergeItems())
		})
	}
}

// While the parent's approved merge is under way the helper's waits for its
// end: superseded, it holds nothing and the helper's is queued after all.
func TestHelperMerge_WaitsForTheParentsOpenMerge(t *testing.T) {
	e := newHelperEnv(t)
	e.approve()
	e.parentApproved("h1", "/tmp/acme", "")
	var parents int64
	e.must(e.db.QueryRow(`SELECT id FROM watchman_items WHERE kind = 'merge'`).Scan(&parents))
	_, err := e.db.Exec(`UPDATE watchman_items SET state = 'waiting_fix', not_before = '2199-01-01T00:00:00Z' WHERE id = ?`, parents)
	e.must(err)
	e.passAfter(time.Hour)
	require.Equal(t, 1, e.mergeItems())
	_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'superseded' WHERE id = ?`, parents)
	e.must(err)
	e.passAfter(time.Hour)
	assert.Equal(t, 2, e.mergeItems())
}

// The parent left commits nobody reviewed on top of the approved head: a card
// for the owner, never a silent end; the approved head already in main ends
// without one.
func TestHelperMerge_ParentLeftUnreviewedCommits(t *testing.T) {
	for name, c := range map[string]struct {
		set    func(e *helperEnv)
		landed bool
	}{
		"on the PR": {set: func(e *helperEnv) { e.gh.pr = openPR("h2") }},
		"no PR yet": {set: func(e *helperEnv) { e.gh.pr = nil }},
		"in main":   {set: func(e *helperEnv) { e.gh.pr = openPR("h2") }, landed: true},
		"the PR merged on another head": {set: func(e *helperEnv) {
			e.gh.pr = openPR("h2")
			e.gh.pr.State, e.gh.pr.MergedAt = "MERGED", "2199-01-01T00:00:00Z"
		}, landed: true},
		"under an umbrella": {set: func(e *helperEnv) {
			_, err := e.db.Exec(`UPDATE targets SET branch = 'feature/x' WHERE id = ?`, e.target)
			e.must(err)
			e.gh.pr = nil
			e.setSession(e.session, "target_id", e.newTarget(e.target))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newHelperEnv(t)
			e.approve()
			c.set(e)
			e.gh.local, e.gh.inUmb = "h2", c.landed
			e.finishParent()
			e.passAfter(time.Hour)
			e.passAfter(time.Hour)
			it := e.merge()
			assert.Empty(t, e.gh.mergeCalls())
			if c.landed {
				wantOutcome(t, it, OutcomeSuperseded)
				return
			}
			wantOutcome(t, it, OutcomeParked)
			assert.Equal(t, reasonParentLeftCommits, it.ParkReason)
		})
	}
}

// A helper that BindArmedChildren moves while its review waits or runs is
// merged under the target it has then, not the one the review was queued with.
func TestReviewApprove_MovedHelperMergesUnderItsPresentTarget(t *testing.T) {
	for name, c := range map[string]struct {
		queued func(e *reviewEnv) int64 // the target the review is queued with
		during bool                     // moved while the twin decides
	}{
		"moved while it waits":   {queued: func(e *reviewEnv) int64 { return e.target }},
		"bound while it waits":   {queued: func(*reviewEnv) int64 { return 0 }},
		"moved while it is read": {queued: func(e *reviewEnv) int64 { return e.target }, during: true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newReviewEnv(t)
			parent := e.helperOfNewParent()
			next := e.newTarget(0)
			e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: next, ArmedAt: time.Now(), ArmedBy: "cli"}))
			move := func() {
				e.must(e.db.SetSessionTarget(parent, sql.NullInt64{Int64: next, Valid: true}))
				n, err := e.db.BindArmedChildren(context.Background())
				e.must(err)
				require.Equal(t, 1, n)
				_, err = e.db.Exec(`UPDATE terminal_sessions SET finished_at = '2026-12-01T00:00:00Z' WHERE id = ?`, parent)
				e.must(err)
			}
			id := e.queueReview()
			was := c.queued(e)
			_, err := e.db.Exec(`UPDATE watchman_items SET target_id = NULLIF(?, 0) WHERE id = ?`, was, id)
			e.must(err)
			if was == 0 {
				_, err = e.db.Exec(`UPDATE terminal_sessions SET target_id = NULL, target_inherited = 0 WHERE id = ?`, e.session)
				e.must(err)
			}
			if c.during {
				e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
					move()
					return reviewDecision(ReviewApprove), nil
				}
			} else {
				move()
			}
			e.run()
			wantOutcome(t, e.item(id), OutcomeApproved)
			var target int64
			e.must(e.db.QueryRow(`SELECT COALESCE(target_id, 0) FROM watchman_items WHERE kind = 'merge'`).Scan(&target))
			assert.Equal(t, next, target)
		})
	}
}

// moveUnderUmbrella makes the merge env's session a helper bound to a task
// under the umbrella feature/x, after its merge was queued.
func (e *mergeEnv) moveUnderUmbrella() {
	e.t.Helper()
	root := e.newTarget(0)
	_, err := e.db.Exec(`UPDATE targets SET branch = 'feature/x' WHERE id = ?`, root)
	e.must(err)
	task := e.newTarget(root)
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id, finished_at)
		VALUES (?, 'claude', 'Parent', '/tmp/acme', 'uuid-parent', ?, '2026-12-01T00:00:00Z')`, e.wb, task)
	e.must(err)
	parent, _ := res.LastInsertId()
	_, err = e.db.Exec(`UPDATE terminal_sessions SET parent_session_id = ?, target_inherited = 1, target_id = ? WHERE id = ?`, parent, task, e.session)
	e.must(err)
}

// A helper moved after its merge was queued goes through the umbrella its
// task now lies under, never by a PR into main.
func TestMerge_MovedHelperGoesThroughItsUmbrella(t *testing.T) {
	t.Run("before the pass", func(t *testing.T) {
		e := newMergeEnv(t)
		e.moveUnderUmbrella()
		e.run()
		e.wantQueued(e.itemID, mergeDefer)
		assert.Zero(t, e.gh.called("gh pr"))
	})
	t.Run("while the PR is read", func(t *testing.T) {
		e := newMergeEnv(t)
		moved := false
		e.gh.onList = func() {
			if !moved {
				moved = true
				e.moveUnderUmbrella()
			}
		}
		e.run()
		e.wantNoMerge()
		require.Equal(t, "queued", e.full(e.itemID).State)
		e.advance(mergeDefer)
		e.run()
		e.wantNoMerge()
	})
}
