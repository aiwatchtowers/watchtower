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

// mergeOf is session's one merge item.
func (e *helperEnv) mergeOf(session int64) db.WatchmanItem {
	e.t.Helper()
	var id int64
	e.must(e.db.QueryRow(`SELECT id FROM watchman_items WHERE kind = 'merge' AND session_id = ?`, session).Scan(&id))
	it := e.item(id)
	it.ID = id
	return it
}

// openCover has the parent's round at h1 approved, its merge waiting for a
// fix; settle ends that merge.
func (e *helperEnv) openCover() (cover int64, settle func(outcome string)) {
	e.t.Helper()
	e.parentApproved("h1", "/tmp/acme", "")
	cover = e.mergeOf(e.parent).ID
	_, err := e.db.Exec(`UPDATE watchman_items SET state = 'waiting_fix', not_before = '2199-01-01T00:00:00Z' WHERE id = ?`, cover)
	e.must(err)
	return cover, func(outcome string) {
		_, err := e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = ? WHERE id = ?`, outcome, cover)
		e.must(err)
	}
}

// Another approval that holds the helper's work covers it once its merge
// settled, not while it is queued: superseded later, it would land nothing and
// nobody would hear of the helper's work.
func TestHelperMerge_PendingUntilTheCoveringMergeSettles(t *testing.T) {
	// queued is a helper whose merge is queued and waits for its PR.
	queued := func(t *testing.T) *helperEnv {
		e := newHelperEnv(t)
		e.approve()
		e.gh.pr = nil
		e.finishParent()
		e.passAfter(time.Minute)
		require.Equal(t, "queued", e.merge().State)
		return e
	}
	noPR := func(*helperEnv) {}
	moved := func(e *helperEnv) { e.gh.pr, e.gh.local = openPR("h2"), "h2" }
	for name, c := range map[string]struct {
		set    func(e *helperEnv)
		settle string
		check  func(t *testing.T, e *helperEnv)
	}{
		"no PR, the covering merge superseded": {noPR, OutcomeSuperseded, func(t *testing.T, e *helperEnv) {
			assert.Equal(t, 1, e.gh.called(createCall))
		}},
		"no PR, the covering merge landed": {noPR, OutcomeMerged, func(t *testing.T, e *helperEnv) {
			wantOutcome(t, e.mergeOf(e.session), OutcomeSuperseded)
			assert.Zero(t, e.gh.called(createCall))
		}},
		"the PR moved, the covering merge superseded": {moved, OutcomeSuperseded, func(t *testing.T, e *helperEnv) {
			it := e.mergeOf(e.session)
			wantOutcome(t, it, OutcomeParked)
			assert.Equal(t, reasonParentLeftCommits, it.ParkReason)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			e := queued(t)
			_, settle := e.openCover()
			c.set(e)
			e.passAfter(time.Hour)
			e.twin = NewTwin(e.twin.d) // a restart waits on
			e.passAfter(time.Hour)
			it := e.mergeOf(e.session)
			require.Equal(t, "queued", it.State)
			require.Zero(t, it.Attempts, "waiting is no failed attempt")
			require.Zero(t, e.gh.called(createCall))
			settle(c.settle)
			e.passAfter(time.Hour)
			c.check(t, e)
		})
	}

	t.Run("the covering merge taken back", func(t *testing.T) {
		e := queued(t)
		e.openCover()
		_, err := e.db.DeleteWatchmanArming("target", e.target) // the helper stays armed by itself
		e.must(err)
		e.passAfter(time.Hour)
		assert.Equal(t, 1, e.gh.called(createCall), "nobody works that merge")
	})
	t.Run("both left behind on one head", func(t *testing.T) {
		e := queued(t)
		cover, _ := e.openCover()
		_, err := e.db.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, round_id, state, outcome, error, created_at)
			SELECT workbench_id, session_id, 'review_code', 'round', ref_id, ref_id AS round_id, 'done', 'approved',
				'the merge was left by session #1 on branch task/export', '2026-12-01T00:00:00Z' FROM watchman_items WHERE id = ?`, cover)
		e.must(err)
		e.passAfter(time.Hour)
		assert.Equal(t, 1, e.gh.called(createCall), "the older of the two goes on")
	})
}

// Watchman's own fetch has no credentials for a private repository: the tip
// GitHub confirms is opened all the same. Work that moved on ends in a card
// when nobody can tell whether it landed, never silently.
func TestHelperMerge_LandingUnread(t *testing.T) {
	left := func(t *testing.T) *helperEnv {
		e := newHelperEnv(t)
		e.approve()
		e.gh.fetchErr = errors.New("could not read Username")
		e.finishParent()
		return e
	}
	t.Run("no PR yet", func(t *testing.T) {
		e := left(t)
		e.gh.pr = nil
		out := captureLog(t)
		e.passAfter(time.Hour)
		e.passAfter(time.Hour)
		assert.Contains(t, out.String(), "whether the helper's work landed")
		assert.NotContains(t, out.String(), "could not read Username", "git's stderr stays out of the log (FILES-01)")
		assert.Equal(t, 1, e.gh.called(createCall))
		assert.Zero(t, e.merge().Attempts)
	})
	t.Run("the PR moved", func(t *testing.T) {
		e := left(t)
		e.gh.pr, e.gh.local = openPR("h2"), "h2"
		for range MaxAttempts {
			e.passAfter(time.Hour)
		}
		wantOutcome(t, e.merge(), OutcomeParked)
		assert.Empty(t, e.gh.mergeCalls())
	})
}

// A helper covered by its own arming row only, finished before its parent:
// upkeep keeps the row while the merge waits, so the work still lands.
func TestHelperMerge_FinishedHelperKeepsItsArming(t *testing.T) {
	e := newHelperEnv(t)
	e.approve()
	e.setSession(e.session, "finished_at", "2026-12-01T00:00:00Z")
	_, err := e.db.DeleteWatchmanArming("target", e.target)
	e.must(err)
	_, err = e.db.PruneWatchmanArming()
	e.must(err)
	e.finishParent()
	e.passAfter(time.Hour)
	wantOutcome(t, e.merge(), OutcomeMerged)
	_, err = e.db.PruneWatchmanArming()
	e.must(err)
	armed, err := e.db.WatchmanItemArmed(e.session, 0)
	e.must(err)
	assert.False(t, armed, "nothing is owed any more")
}

// The time a parent gets to come back is its own: the session that replaced
// it gets all of it, not what the old one left.
func TestHelperMerge_ReplacedParentGetsItsOwnGrace(t *testing.T) {
	e := newHelperEnv(t)
	e.approve()
	e.port.live[e.parent] = false
	e.passAfter(time.Minute)
	e.passAfter(mergeGrace - 6*time.Minute)
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		VALUES (?, 'claude', 'Parent again', '/tmp/acme', 'uuid-again', ?)`, e.wb, e.target)
	e.must(err)
	again, _ := res.LastInsertId()
	_, err = e.db.Exec(`INSERT INTO watchman_starts (target_id, cause, session_id, started_at, ok, replaces_session_id)
		VALUES (?, 'restart', ?, '2026-12-01T00:00:00Z', 1, ?)`, e.target, again, e.parent)
	e.must(err)
	e.finishParent()
	e.passAfter(mergeDefer + time.Minute)
	assert.Zero(t, e.mergeItems(), "gone for the first look only")
	e.passAfter(mergeGrace)
	wantOutcome(t, e.merge(), OutcomeMerged)
}

// One waiting merge whose reads eat the pass's time does not starve the rest:
// each gets a bounded part, and the next pass goes on behind it.
func TestHelperMerge_SlowItemDoesNotStarveTheRest(t *testing.T) {
	e := newHelperEnv(t)
	review := e.approve()
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		VALUES (?, 'claude', 'Another parent', '/tmp/acme', 'uuid-another', ?)`, e.wb, e.target)
	e.must(err)
	another, _ := res.LastInsertId()
	e.port.live[another] = true
	round, err := e.db.CreateReviewRound(db.ReviewRound{ProjectID: e.wb, SessionID: sql.NullInt64{Int64: e.session, Valid: true},
		Source: db.ReviewSourceFolder, FolderRoot: "/tmp/acme", BaseSHA: "b1", BaseLabel: "main", TreeSHA: "t3", HeadSHA: "h1"})
	e.must(err)
	_, err = e.db.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, round_id, state, outcome, error, created_at)
		SELECT workbench_id, session_id, target_id, kind, 'round', ?, ?, state, outcome, ?, created_at FROM watchman_items WHERE id = ?`,
		round, round, db.HelperMergeWaits(another, "task/export"), review)
	e.must(err)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var looked []int64
	e.twin.d.ReviewPlace = func(c context.Context, _, session int64) (ReviewPlace, error) {
		looked = append(looked, session)
		end, ok := c.Deadline()
		assert.True(t, ok)
		assert.LessOrEqual(t, time.Until(end), helperItemTimeout)
		cancel() // the pass's time is over
		return ReviewPlace{}, c.Err()
	}
	e.twin.releaseHelperMerges(ctx)
	require.Equal(t, []int64{e.parent}, looked)
	e.clock = e.clock.Add(mergeDefer)
	e.twin.releaseHelperMerges(context.Background())
	assert.Equal(t, []int64{e.parent, another, e.parent}, looked)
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

// Another merge whose checkout cannot be read (its worktree is gone) hides no
// other one: the parent's approval, looked at after it, still holds the work.
// With nothing that holds it the helper's merge is queued, as before.
func TestHelperMerge_OneUnreadableMergeHidesNoOther(t *testing.T) {
	for name, c := range map[string]struct {
		parentHead string
		merges     int // the helper's
	}{
		"the parent's holds the work": {parentHead: "h1"},
		"nothing holds it":            {parentHead: "h2", merges: 1},
	} {
		t.Run(name, func(t *testing.T) {
			e := newHelperEnv(t)
			e.approve()
			e.gh.repoErr, e.gh.repoErrIn = errors.New("git: no such folder"), "/tmp/removed"
			e.parentApproved(c.parentHead, "/tmp/acme", OutcomeMerged)
			parent := e.parent
			e.parent = e.addSession("claude", e.target, 0)
			e.parentApproved("h3", "/tmp/removed", OutcomeMerged) // the newer one, so looked at first
			e.parent = parent
			e.passAfter(time.Hour)
			assert.Equal(t, 2+c.merges, e.mergeItems())
		})
	}
}
