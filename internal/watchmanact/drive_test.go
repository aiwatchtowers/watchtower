package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// --- the drive step (spec 2026-12-01-watchman-autofinish §4) ---------------

// driveEnv is a twinEnv whose target is armed itself and whose session (the
// one that worked the last task) has finished; StartSession makes a real
// session bound to the target and live; gh and git are scripted (the
// umbrella's head on origin is gh.local).
type driveEnv struct {
	*twinEnv
	gh       *fakeGH
	clkMu    sync.Mutex
	clock    time.Time
	startErr error
	// onStart runs inside StartSession (a second pass racing the first).
	onStart func()
}

func newDriveEnv(t *testing.T) *driveEnv {
	t.Helper()
	e := &driveEnv{twinEnv: newTwinEnv(t), gh: &fakeGH{def: "main", local: "h1"},
		// A lease's deadline is a context deadline: the fake clock starts at
		// the real now (whole seconds, as stored) and only moves forward.
		clock: time.Now().UTC().Truncate(time.Second)}
	e.disarm()
	e.finishSession(e.session)
	e.armTarget()
	e.twin.d.Clock = e.now
	e.twin.d.Run, e.twin.d.Fetch = e.gh.run, e.gh.fetch
	e.twin.d.Live = e.port.Live
	e.twin.d.StartSession = e.startSession
	e.twin.d.LiveForTarget = e.liveForTarget
	return e
}

func (e *driveEnv) now() time.Time {
	e.clkMu.Lock()
	defer e.clkMu.Unlock()
	return e.clock
}

func (e *driveEnv) advance(d time.Duration) {
	e.clkMu.Lock()
	defer e.clkMu.Unlock()
	e.clock = e.clock.Add(d)
}

func (e *driveEnv) armTarget() {
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: time.Now(), ArmedBy: "cli"}))
}

func (e *driveEnv) disarmTarget() {
	_, err := e.db.DeleteWatchmanArming("target", e.target)
	e.must(err)
}

func (e *driveEnv) finishSession(id int64) {
	_, err := e.db.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, db.AgentStateStamp(time.Now()), id)
	e.must(err)
	e.port.mu.Lock()
	delete(e.port.live, id)
	e.port.mu.Unlock()
}

// newSession makes a live agent session bound to target.
func (e *driveEnv) newSession(target int64) int64 {
	e.t.Helper()
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, target_id, agent_state, agent_state_at)
		VALUES (?, 'claude', 'Started', '/tmp/acme', 'uuid', ?, 'working', ?)`, e.wb, target, db.AgentStateStamp(time.Now()))
	e.must(err)
	id, _ := res.LastInsertId()
	e.port.mu.Lock()
	e.port.live[id] = true
	e.port.mu.Unlock()
	return id
}

func (e *driveEnv) startSession(_ context.Context, wb, target int64, brief string) (int64, error) {
	e.mu.Lock()
	e.started = append(e.started, startCall{wb, target, brief})
	err, hook := e.startErr, e.onStart
	e.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return 0, err
	}
	return e.newSession(target), nil
}

// liveForTarget is the daemon's liveArmedOnTarget: an armed session bound
// to exactly targetID, other than except, whose run is live.
func (e *driveEnv) liveForTarget(ctx context.Context, targetID, except int64) (int64, bool, error) {
	sessions, err := e.db.WatchmanArmedSessions()
	if err != nil {
		return 0, false, err
	}
	for _, s := range sessions {
		if s.TargetID != targetID || s.SessionID == except {
			continue
		}
		if run, ok, err := e.port.Live(ctx, s.SessionID); err != nil {
			return 0, false, err
		} else if ok && !run.Exited {
			return s.SessionID, true, nil
		}
	}
	return 0, false, nil
}

func (e *driveEnv) starts() []startCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]startCall(nil), e.started...)
}

func (e *driveEnv) drive() { e.twin.Drive(context.Background()) }

// leaf makes a leaf under the target with status.
func (e *driveEnv) leaf(title, status string) int64 {
	e.t.Helper()
	id := db.SeedTestWorkbenchTarget(e.t, e.db, e.wb, sql.NullInt64{Int64: e.target, Valid: true}, title)
	_, err := e.db.Exec(`UPDATE targets SET status = ? WHERE id = ?`, status, id)
	e.must(err)
	return id
}

// mergeDone records a finished merge item of the (finished) session on leaf.
func (e *driveEnv) mergeDone(ref, leaf int64, outcome, choice string) int64 {
	e.t.Helper()
	id, ok, err := queueItem(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: leaf, Kind: "merge", RefKind: "round", RefID: ref,
		Question: "task/a"})
	e.must(err)
	require.True(e.t, ok)
	_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = ?, choice = ?, decided_at = ? WHERE id = ?`,
		outcome, choice, e.now().Format(time.RFC3339), id)
	e.must(err)
	return id
}

// umbrella puts the target on its own branch feature/x.
func (e *driveEnv) umbrella() {
	_, err := e.db.Exec(`UPDATE targets SET branch = 'feature/x' WHERE id = ?`, e.target)
	e.must(err)
}

func (e *driveEnv) finalItem() *db.WatchmanItem {
	e.t.Helper()
	it, err := e.db.WatchmanItemByRef("target", e.target, "merge")
	e.must(err)
	return it
}

func (e *driveEnv) finishedEntries() []db.WatchmanItem {
	e.t.Helper()
	rows, err := e.db.Query(`SELECT id, state, outcome, choice FROM watchman_items WHERE kind = 'drive' AND ref_kind = 'target' AND ref_id = ?`, e.target)
	e.must(err)
	defer func() { _ = rows.Close() }()
	var out []db.WatchmanItem
	for rows.Next() {
		var it db.WatchmanItem
		e.must(rows.Scan(&it.ID, &it.State, &it.Outcome, &it.Choice))
		out = append(out, it)
	}
	e.must(rows.Err())
	return out
}

func (e *driveEnv) wantGroupStart(n int) {
	e.t.Helper()
	got := e.starts()
	require.Len(e.t, got, n, "starts")
	for _, s := range got {
		assert.Equal(e.t, startCall{e.wb, e.target, fmt.Sprintf("Work on group #%d", e.target)}, s)
	}
}

func TestDrive_StartsNextSessionAfterMerge(t *testing.T) {
	e := newDriveEnv(t)
	done := e.leaf("first", "done")
	e.leaf("second", "todo")
	e.mergeDone(1, done, OutcomeMerged, "PR #7 into main")
	e.drive()
	e.wantGroupStart(1)
	n, err := e.db.CountWatchmanStarts(e.target, e.now().Add(-time.Hour))
	require.NoError(t, err)
	assert.Equal(t, 1, n, "the start is claimed against the daily cap")
	// The new session lives: the next pass starts nothing.
	e.drive()
	e.wantGroupStart(1)
	assert.Empty(t, e.finishedEntries())
}

// The wiring on the merge side: a merge that lands wakes the worker, whose
// pass drives the target.
func TestDrive_MergeWakesTheNextPass(t *testing.T) {
	e := newDriveEnv(t)
	woke := 0
	e.twin.d.Wake = func() { woke++ }
	e.twin.afterMerge(context.Background(), db.WatchmanItem{}, intoMain)
	assert.Equal(t, 1, woke)
}

func TestDrive_NoStartWhileASessionLives(t *testing.T) {
	for name, bind := range map[string]func(e *driveEnv, leaf int64) int64{
		// The id the start path's LiveForTarget is given is the armed target.
		"bound to the target": func(e *driveEnv, _ int64) int64 { return e.newSession(e.target) },
		// A session the owner started on a leaf: the drive's own subtree check.
		"bound to a leaf": func(e *driveEnv, leaf int64) int64 { return e.newSession(leaf) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newDriveEnv(t)
			leaf := e.leaf("next", "todo")
			bind(e, leaf)
			e.drive()
			e.wantGroupStart(0)
		})
	}
	t.Run("an exited run is not live", func(t *testing.T) {
		e := newDriveEnv(t)
		e.leaf("next", "todo")
		dead := e.newSession(e.target)
		e.port.mu.Lock()
		delete(e.port.live, dead) // the host no longer holds its run
		e.port.mu.Unlock()
		e.drive()
		e.wantGroupStart(1)
	})
}

func TestDrive_NoStartWhileMergePending(t *testing.T) {
	for name, state := range map[string]string{
		"merge queued":       `UPDATE watchman_items SET state = 'queued' WHERE id = ?`,
		"merge deciding":     `UPDATE watchman_items SET state = 'deciding' WHERE id = ?`,
		"merge waiting fix":  `UPDATE watchman_items SET state = 'waiting_fix', fix_head = 'h1' WHERE id = ?`,
		"handover undecided": `UPDATE watchman_items SET kind = 'handover', ref_kind = 'ask', state = 'queued' WHERE id = ?`,
		"handover start owed": `UPDATE watchman_items SET kind = 'handover', ref_kind = 'ask', state = 'done', outcome = 'answered',
			error = '` + db.WatchmanStartPending + `' WHERE id = ?`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newDriveEnv(t)
			leaf := e.leaf("next", "todo")
			id := e.mergeDone(1, leaf, "", "")
			_, err := e.db.Exec(state, id)
			e.must(err)
			e.drive()
			e.wantGroupStart(0)
			// Once it is settled, the next pass starts the next session.
			_, err = e.db.Exec(`UPDATE watchman_items SET kind = 'merge', ref_kind = 'round', state = 'done', outcome = 'merged', error = '' WHERE id = ?`, id)
			e.must(err)
			e.drive()
			e.wantGroupStart(1)
		})
	}
}

func TestDrive_CapReachedParksOnceNoStart(t *testing.T) {
	e := newDriveEnv(t)
	leaf := e.leaf("next", "todo")
	for i := 0; i < MaxStartsPerDay; i++ {
		_, ok, err := e.db.ClaimWatchmanStart(context.Background(),
			db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartRestart, StartedAt: e.now()}, MaxStartsPerDay, e.now().Add(-startWindow))
		require.NoError(t, err)
		require.True(t, ok)
	}
	e.drive()
	e.drive()
	e.wantGroupStart(0)
	rows, err := e.db.Query(`SELECT park_reason FROM watchman_items WHERE kind = 'drive' AND category = ?`, db.WatchmanCardCap)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var reasons []string
	for rows.Next() {
		var r string
		require.NoError(t, rows.Scan(&r))
		reasons = append(reasons, r)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []string{fmt.Sprintf("the target keeps restarting — last cause: next task #%d", leaf)}, reasons)
}

func TestDrive_StartFailsRetriesAfterTheRetryRule(t *testing.T) {
	e := newDriveEnv(t)
	e.leaf("next", "todo")
	e.startErr = errors.New("the host is gone")
	e.drive()
	e.wantGroupStart(1)
	e.drive() // within StartRetryAfter: no second try
	e.wantGroupStart(1)
	e.startErr = nil
	e.advance(StartRetryAfter)
	e.drive()
	e.wantGroupStart(2)
}

func TestDrive_UmbrellaFinalMergeQueuedAfterLastLeaf(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	last := e.leaf("last", "in_review")
	e.leaf("first", "done")
	e.drive()
	assert.Nil(t, e.finalItem(), "a leaf still in review keeps the umbrella out of main")
	e.wantGroupStart(0)

	_, err := e.db.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, last)
	e.must(err)
	e.drive()
	it := e.finalItem()
	require.NotNil(t, it)
	assert.Equal(t, "queued", it.State)
	assert.Equal(t, "feature/x", it.Question)
	assert.Equal(t, "h1", it.ApprovedHead, "the umbrella's head on origin")
	assert.Equal(t, e.target, it.TargetID)
	assert.Zero(t, it.SessionID)
	assert.Equal(t, 1, e.gh.called("git fetch origin +refs/heads/feature/x:refs/remotes/origin/feature/x"))
	// The open item makes the target busy: the next pass writes nothing.
	e.drive()
	assert.Equal(t, 1, e.gh.called("git fetch"))
	e.wantGroupStart(0)
}

func TestDrive_UmbrellaFetchFailsQueuesNothing(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.gh.fetchErr = errors.New("network down")
	e.drive()
	assert.Nil(t, e.finalItem())
	e.gh.fetchErr = nil
	e.drive()
	assert.NotNil(t, e.finalItem(), "the next pass tries again")
}

// Only one ('target', T) merge item can exist: a finished one is put back
// in the queue when the umbrella's merge is still owed.
func TestDrive_FinalMergeRequeued(t *testing.T) {
	for _, c := range []struct {
		name, outcome, head, errText string
		requeued                     bool
	}{
		{"deferred to the end", OutcomeDeferredToEnd, "h1", "", true},
		{"superseded (head moved)", OutcomeSuperseded, "h0", "", true},
		{"superseded (taken back and armed again)", OutcomeSuperseded, "h1", "", true},
		{"parked, head moved since", OutcomeParked, "h0", "", true},
		{"parked, same head", OutcomeParked, "h1", "", false},
		{"merge already called", OutcomeSuperseded, "h0", db.WatchmanMergeCallPrefix + "#7 at 2026-12-01T10:00:00Z", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newDriveEnv(t)
			e.umbrella()
			e.leaf("only", "done")
			id, ok, err := queueItem(e.db, db.WatchmanItem{WorkbenchID: e.wb, TargetID: e.target, Kind: "merge", RefKind: "target", RefID: e.target})
			require.NoError(t, err)
			require.True(t, ok)
			_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = ?, approved_head = ?, error = ?, fix_requests = 2,
				park_reason = 'x', attempts = 3 WHERE id = ?`, c.outcome, c.head, c.errText, id)
			e.must(err)
			e.drive()
			it := e.finalItem()
			require.Equal(t, id, it.ID)
			if !c.requeued {
				assert.Equal(t, "done", it.State)
				assert.Equal(t, c.outcome, it.Outcome)
				return
			}
			assert.Equal(t, "queued", it.State)
			assert.Equal(t, "h1", it.ApprovedHead)
			assert.Equal(t, "feature/x", it.Question)
			assert.Zero(t, it.Attempts)
			assert.Empty(t, it.ParkReason)
			assert.Equal(t, 2, it.FixRequests, "the branch's fix budget stays")
		})
	}
}

// A parked final merge whose head has not moved is looked at again only
// every parkedLookEvery (each look fetches).
func TestDrive_ParkedFinalLookedAtSparingly(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	id, _, err := queueItem(e.db, db.WatchmanItem{WorkbenchID: e.wb, TargetID: e.target, Kind: "merge", RefKind: "target", RefID: e.target})
	require.NoError(t, err)
	_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'parked', approved_head = 'h1' WHERE id = ?`, id)
	e.must(err)
	e.drive()
	e.drive()
	assert.Equal(t, 1, e.gh.called("git fetch"))
	e.advance(parkedLookEvery)
	e.gh.mu.Lock()
	e.gh.local = "h2" // someone pushed the umbrella
	e.gh.mu.Unlock()
	e.drive()
	assert.Equal(t, 2, e.gh.called("git fetch"))
	it := e.finalItem()
	assert.Equal(t, "queued", it.State)
	assert.Equal(t, "h2", it.ApprovedHead)
}

// The final item the drive step queues opens the umbrella's PR into the
// default branch at once (nobody else will), readies a draft, merges on
// green CI; the next drive pass journals the target finished.
func TestMerge_UmbrellaFinalItemOpensAndReadiesPR(t *testing.T) {
	for _, draft := range []bool{false, true} {
		t.Run(fmt.Sprintf("draft=%v", draft), func(t *testing.T) {
			e := newDriveEnv(t)
			e.umbrella()
			e.leaf("only", "done")
			if draft {
				e.gh.pr = openPR("h1")
				e.gh.pr.IsDraft = true
			}
			e.drive()
			require.NotNil(t, e.finalItem())
			e.run()
			if draft {
				assert.Equal(t, 1, e.gh.called("gh pr ready 7"))
				assert.Zero(t, e.gh.called("gh pr create"))
			} else {
				assert.Equal(t, 1, e.gh.called("gh pr create --head feature/x --base main"), "opened without the agent's grace: %q", e.gh.calls)
			}
			assert.Empty(t, e.gh.mergeCalls(), "CI is read on a fresh pass first")
			e.advance(ciDefer)
			e.run()
			it := e.finalItem()
			wantOutcome(t, *it, OutcomeMerged)
			assert.Equal(t, "PR #7 into main", it.Choice)
			require.Len(t, e.gh.mergeCalls(), 1)
			assert.Contains(t, e.gh.mergeCalls()[0], "--match-head-commit h1")

			e.drive()
			got := e.finishedEntries()
			require.Len(t, got, 1)
			assert.Equal(t, fmt.Sprintf("Target #%d finished: PR #7", e.target), got[0].Choice)
		})
	}
}

func TestDrive_TargetFinishedJournals(t *testing.T) {
	t.Run("no umbrella", func(t *testing.T) {
		e := newDriveEnv(t)
		a := e.leaf("a", "done")
		b := e.leaf("b", "done")
		e.mergeDone(1, a, OutcomeMerged, "PR #7 into main")
		e.mergeDone(2, b, OutcomeMerged, "PR #9 into main")
		e.leaf("c", "dismissed")
		e.drive()
		e.drive()
		got := e.finishedEntries()
		require.Len(t, got, 1, "exactly once")
		assert.Equal(t, "done", got[0].State)
		assert.Equal(t, OutcomeAnswered, got[0].Outcome)
		assert.Equal(t, fmt.Sprintf("Target #%d finished: PR #7, PR #9", e.target), got[0].Choice)
		assert.Zero(t, e.gh.called("gh"), "no umbrella: no GitHub read")
		e.wantGroupStart(0)
	})
	t.Run("last merge did not land", func(t *testing.T) {
		e := newDriveEnv(t)
		a := e.leaf("a", "done")
		b := e.leaf("b", "done")
		e.mergeDone(1, a, OutcomeMerged, "PR #7 into main")
		e.mergeDone(2, b, OutcomeParked, "")
		e.drive()
		assert.Empty(t, e.finishedEntries(), "a parked last merge is the owner's")
	})
	t.Run("a leaf left open", func(t *testing.T) {
		e := newDriveEnv(t)
		a := e.leaf("a", "done")
		e.leaf("b", "blocked")
		e.mergeDone(1, a, OutcomeMerged, "PR #7 into main")
		e.drive()
		assert.Empty(t, e.finishedEntries())
		e.wantGroupStart(0)
	})
	t.Run("umbrella merged by its own session", func(t *testing.T) {
		e := newDriveEnv(t)
		e.umbrella()
		a := e.leaf("a", "done")
		id := e.mergeDone(1, a, OutcomeMerged, "PR #12 into main")
		_, err := e.db.Exec(`UPDATE watchman_items SET question = 'feature/x' WHERE id = ?`, id)
		e.must(err)
		e.drive()
		assert.Nil(t, e.finalItem(), "no second merge of a landed umbrella")
		got := e.finishedEntries()
		require.Len(t, got, 1)
		assert.Equal(t, fmt.Sprintf("Target #%d finished: PR #12", e.target), got[0].Choice)
	})
}

// A daemon restart between a merge and the drive, and between two drive
// passes: the drive keeps no state, so the restarted worker starts the next
// session once.
func TestDrive_RestartSafe(t *testing.T) {
	e := newDriveEnv(t)
	done := e.leaf("first", "done")
	e.leaf("second", "todo")
	e.mergeDone(1, done, OutcomeMerged, "PR #7 into main") // merged, then the daemon died
	restarted := NewTwin(e.twin.d)
	restarted.Drive(context.Background())
	restarted.Drive(context.Background())
	e.wantGroupStart(1)
	again := NewTwin(e.twin.d) // restarted once more
	again.Drive(context.Background())
	e.wantGroupStart(1)
}

// Two passes at once (a second pass while the first one's start runs):
// one start.
func TestDrive_TwoPassesAtOnceStartOnce(t *testing.T) {
	e := newDriveEnv(t)
	e.leaf("next", "todo")
	var once sync.Once
	e.onStart = func() { once.Do(e.drive) }
	e.drive()
	e.wantGroupStart(1)
}

// Taken back between the drive's reads and its write: nothing is queued
// (the queue re-reads the arming in its transaction).
func TestDrive_DisarmBeforeFinalQueueWritesNothing(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.twin.d.Fetch = func(ctx context.Context, dir, branch string) error {
		e.disarmTarget()
		return e.gh.fetch(ctx, dir, branch)
	}
	e.drive()
	assert.Nil(t, e.finalItem())
}

// driveUnarmed is TestWATCHMAN04's drive row: a target that is not armed
// gets no session started, no final merge queued and no finished entry.
func driveUnarmed(t *testing.T, unarm func(e *driveEnv)) {
	t.Helper()
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("next", "todo")
	unarm(e)
	e.drive()
	e.wantGroupStart(0)
	_, err := e.db.Exec(`UPDATE targets SET status = 'done' WHERE parent_id = ?`, e.target)
	e.must(err)
	e.drive()
	assert.Nil(t, e.finalItem(), "no final merge queued")
	assert.Zero(t, e.gh.called("git fetch"))
	assert.Empty(t, e.finishedEntries())
	n, err := e.db.CountWatchmanStarts(e.target, e.now().Add(-startWindow))
	require.NoError(t, err)
	assert.Zero(t, n, "no start claimed")
}
