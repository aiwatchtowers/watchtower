package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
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
// session bound to the target and live; LiveForTarget is the daemon's
// central check (TargetLive); gh and git are scripted (the umbrella's head on
// GitHub is gh.local).
type driveEnv struct {
	*twinEnv
	gh       *fakeGH
	clkMu    sync.Mutex
	clock    time.Time
	startErr error
	// onStart runs inside StartSession (a second pass racing the first).
	onStart func()
	rounds  int64
}

func newDriveEnv(t *testing.T) *driveEnv {
	t.Helper()
	e := &driveEnv{twinEnv: newTwinEnv(t), gh: &fakeGH{def: "main", local: "h1"},
		// A lease's deadline is a context deadline: the fake clock starts at
		// the real now (whole seconds, as stored) and only moves forward.
		clock: time.Now().UTC().Truncate(time.Second)}
	e.disarm()
	e.finishSession(e.session)
	e.armTarget(e.target)
	e.twin.d.Clock = e.now
	e.twin.d.Run, e.twin.d.Fetch = e.gh.run, e.gh.fetch
	e.twin.d.Live = e.port.Live
	e.twin.d.StartSession = e.startSession
	e.twin.d.LiveForTarget = func(ctx context.Context, target, except int64) (int64, bool, error) {
		return TargetLive(ctx, e.db, e.port.Live, target, except)
	}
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

func (e *driveEnv) armTarget(id int64) {
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: id, ArmedAt: time.Now(), ArmedBy: "cli"}))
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

// newSession makes a live agent session bound to target (not armed itself).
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

func (e *driveEnv) starts() []startCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]startCall(nil), e.started...)
}

func (e *driveEnv) drive() { e.twin.Drive(context.Background()) }

// leafUnder makes a leaf under parent with status.
func (e *driveEnv) leafUnder(parent int64, title, status string) int64 {
	e.t.Helper()
	id := db.SeedTestWorkbenchTarget(e.t, e.db, e.wb, sql.NullInt64{Int64: parent, Valid: true}, title)
	_, err := e.db.Exec(`UPDATE targets SET status = ? WHERE id = ?`, status, id)
	e.must(err)
	return id
}

func (e *driveEnv) leaf(title, status string) int64 { return e.leafUnder(e.target, title, status) }

// mergeOf records a finished merge item of session on leaf (a round's).
func (e *driveEnv) mergeOf(session, leaf int64, outcome, choice, branch string) int64 {
	e.t.Helper()
	e.rounds++
	id, ok, err := queueItem(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: session, TargetID: leaf, Kind: "merge", RefKind: "round",
		RefID: e.rounds, Question: branch})
	e.must(err)
	require.True(e.t, ok)
	// Finished in order, one second apart.
	_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = ?, choice = ?, decided_at = ? WHERE id = ?`,
		outcome, choice, e.now().Add(time.Duration(e.rounds)*time.Second).Format(time.RFC3339), id)
	e.must(err)
	return id
}

// mergeDone records a finished merge of the (finished) session on leaf.
func (e *driveEnv) mergeDone(leaf int64, outcome, choice string) int64 {
	return e.mergeOf(e.session, leaf, outcome, choice, "task/a")
}

// umbrella puts the target on its own branch feature/x.
func (e *driveEnv) umbrella() {
	_, err := e.db.Exec(`UPDATE targets SET branch = 'feature/x' WHERE id = ?`, e.target)
	e.must(err)
}

// approveUmbrella records the twin's Approve of the umbrella branch itself
// at head (its round's merge item, deferred to the end while leaves were open).
func (e *driveEnv) approveUmbrella(head string) {
	e.t.Helper()
	id := e.mergeOf(e.session, e.target, OutcomeDeferredToEnd, "", "feature/x")
	_, err := e.db.Exec(`UPDATE watchman_items SET approved_head = ? WHERE id = ?`, head, id)
	e.must(err)
}

// setRemote sets the umbrella's head on GitHub.
func (e *driveEnv) setRemote(head string) {
	e.gh.mu.Lock()
	defer e.gh.mu.Unlock()
	e.gh.local = head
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

func (e *driveEnv) wantFinished(prs string) {
	e.t.Helper()
	got := e.finishedEntries()
	require.Len(e.t, got, 1, "finished entries")
	assert.Equal(e.t, "done", got[0].State)
	assert.Equal(e.t, OutcomeAnswered, got[0].Outcome)
	assert.Equal(e.t, fmt.Sprintf("Target #%d finished: %s", e.target, prs), got[0].Choice)
}

// wantStarts checks the starts made so far: each on the target with brief.
func (e *driveEnv) wantStarts(briefs ...string) {
	e.t.Helper()
	var want []startCall
	for _, b := range briefs {
		want = append(want, startCall{e.wb, e.target, b})
	}
	assert.Equal(e.t, want, e.starts())
}

func (e *driveEnv) group() string { return fmt.Sprintf("Work on group #%d", e.target) }

func TestDrive_StartsNextSessionAfterMerge(t *testing.T) {
	e := newDriveEnv(t)
	done := e.leaf("first", "done")
	e.leaf("second", "todo")
	e.mergeDone(done, OutcomeMerged, "PR #7 into main")
	e.drive()
	e.wantStarts(e.group())
	n, err := e.db.CountWatchmanStarts(e.target, e.now().Add(-time.Hour))
	require.NoError(t, err)
	assert.Equal(t, 1, n, "the start is claimed against the armed target's daily cap")
	// The new session lives: the next pass starts nothing.
	e.drive()
	e.wantStarts(e.group())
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

// The central check (TargetLive): any live session, armed or not, on the
// target or anywhere in its subtree.
func TestDrive_NoStartWhileASessionLives(t *testing.T) {
	for name, bind := range map[string]func(e *driveEnv, leaf int64) int64{
		"bound to the target": func(e *driveEnv, _ int64) int64 { return e.newSession(e.target) },
		"bound to a leaf":     func(e *driveEnv, leaf int64) int64 { return e.newSession(leaf) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newDriveEnv(t)
			leaf := e.leaf("next", "todo")
			bind(e, leaf)
			e.drive()
			e.wantStarts()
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
		e.wantStarts(e.group())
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
			id := e.mergeDone(leaf, "", "")
			_, err := e.db.Exec(state, id)
			e.must(err)
			e.drive()
			e.wantStarts()
			// Once it is settled, the next pass starts the next session.
			_, err = e.db.Exec(`UPDATE watchman_items SET kind = 'merge', ref_kind = 'round', state = 'done', outcome = 'merged', error = '' WHERE id = ?`, id)
			e.must(err)
			e.drive()
			e.wantStarts(e.group())
		})
	}
}

// A handover the owner was handed (parked, its ask open), or whose next
// session failed to start, is the owner's: the drive never starts over it.
func TestDrive_ParkedHandoverBlocks(t *testing.T) {
	t.Run("parked, ask open", func(t *testing.T) {
		e := newDriveEnv(t)
		e.leaf("next", "todo")
		var askID int64
		e.must(e.db.WithTx(func(tx *sql.Tx) error {
			var err error
			askID, _, err = e.db.InsertOwnerAsk(tx, db.OwnerAsk{WorkbenchID: e.wb, SessionID: sql.NullInt64{Int64: e.session, Valid: true},
				Kind: "question", Title: "Continue?", Payload: oneQuestion})
			return err
		}))
		id, _, err := queueItem(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: e.target, Kind: "handover", RefKind: "ask", RefID: askID})
		e.must(err)
		_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'parked', park_reason = 'x' WHERE id = ?`, id)
		e.must(err)
		e.drive()
		e.wantStarts()
		_, err = e.db.Exec(`UPDATE owner_asks SET status = 'answered', answer = 'Continue' WHERE id = ?`, askID)
		e.must(err)
		e.drive()
		e.wantStarts(e.group())
	})
	for name, errText := range map[string]string{
		"start failed":     startFailedPrefix + "the host is gone",
		"may have started": mayHaveStarted,
	} {
		t.Run(name, func(t *testing.T) {
			e := newDriveEnv(t)
			e.leaf("next", "todo")
			id, _, err := queueItem(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: e.target, Kind: "handover", RefKind: "ask", RefID: 99})
			e.must(err)
			_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'answered', error = ?, decided_at = ? WHERE id = ?`, errText,
				time.Now().UTC().Add(time.Minute).Format(time.RFC3339), id)
			e.must(err)
			e.drive()
			e.wantStarts()
			// The owner started a session since (it has finished): the drive goes on.
			later := e.newSession(e.target)
			_, err = e.db.Exec(`UPDATE terminal_sessions SET created_at = ? WHERE id = ?`,
				time.Now().UTC().Add(time.Hour).Format(time.RFC3339), later)
			e.must(err)
			e.finishSession(later)
			e.drive()
			e.wantStarts(e.group())
		})
	}
}

// The db copies of the twin's handover start errors stay the twin's.
func TestDrive_HandoverErrorsMatchTheTwin(t *testing.T) {
	assert.Equal(t, startFailedPrefix, db.WatchmanHandoverStartFailedPrefix)
	assert.Equal(t, mayHaveStarted, db.WatchmanHandoverMayHaveStarted)
}

// Nested armed targets: the outermost one drives its whole subtree, once,
// whichever was armed first.
func TestDrive_NestedArmedTargetsDriveOnce(t *testing.T) {
	for _, innerFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("inner armed first=%v", innerFirst), func(t *testing.T) {
			e := newDriveEnv(t)
			e.disarmTarget()
			inner := e.leafUnder(e.target, "inner group", "todo")
			e.leafUnder(inner, "task", "todo")
			if innerFirst {
				e.armTarget(inner)
				e.armTarget(e.target)
			} else {
				e.armTarget(e.target)
				e.armTarget(inner)
			}
			e.drive()
			e.drive()
			e.wantStarts(e.group())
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
	e.wantStarts()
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
	e.wantStarts(e.group())
	e.drive() // within StartRetryAfter: no second try
	e.wantStarts(e.group())
	e.startErr = nil
	e.advance(StartRetryAfter)
	e.drive()
	e.wantStarts(e.group(), e.group())
}

func TestDrive_UmbrellaFinalMergeQueuedOnApprovedHead(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	last := e.leaf("last", "in_review")
	e.leaf("first", "done")
	e.approveUmbrella("h1")
	e.drive()
	assert.Nil(t, e.finalItem(), "a leaf still in review keeps the umbrella out of main")
	e.wantStarts()

	_, err := e.db.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, last)
	e.must(err)
	e.drive()
	it := e.finalItem()
	require.NotNil(t, it)
	assert.Equal(t, "queued", it.State)
	assert.Equal(t, "feature/x", it.Question)
	assert.Equal(t, "h1", it.ApprovedHead, "the twin's approved umbrella head")
	assert.Equal(t, e.target, it.TargetID)
	assert.Zero(t, it.SessionID)
	assert.Equal(t, 1, e.gh.called("gh api repos/{owner}/{repo}/git/ref/heads/feature/x"), "the authenticated read")
	assert.Zero(t, e.gh.called("git fetch"), "no unattended fetch")
	// The open item makes the target busy: the next pass reads nothing.
	calls := len(e.gh.calls)
	e.drive()
	assert.Len(t, e.gh.calls, calls)
	e.wantStarts()
}

// Never a tip the twin did not approve: with no Approve of the umbrella, or
// one GitHub has moved past, a session brings the umbrella to an approved head.
func TestDrive_UnapprovedUmbrellaStartsUmbrellaSession(t *testing.T) {
	for name, approve := range map[string]string{"no Approve": "", "moved past the Approve": "h0"} {
		t.Run(name, func(t *testing.T) {
			e := newDriveEnv(t)
			e.umbrella()
			e.leaf("only", "done")
			if approve != "" {
				e.approveUmbrella(approve)
			}
			e.drive()
			assert.Nil(t, e.finalItem(), "no final merge on an unapproved tip")
			e.wantStarts(umbrellaBrief(e.target))
			assert.Equal(t, fmt.Sprintf("Bring the umbrella of #%d to main: merge main in if needed, run the gate, finish the session.", e.target),
				umbrellaBrief(e.target))
			// The session lives: nothing more.
			e.advance(driveLookEvery)
			e.drive()
			e.wantStarts(umbrellaBrief(e.target))
		})
	}
}

func TestDrive_UmbrellaReadFailuresParkOnce(t *testing.T) {
	for name, set := range map[string]func(f *fakeGH){
		"gh fails":             func(f *fakeGH) { f.refErr = errors.New("HTTP 401: Bad credentials") },
		"branch not on GitHub": func(f *fakeGH) { f.noRemote = true },
	} {
		t.Run(name, func(t *testing.T) {
			e := newDriveEnv(t)
			e.umbrella()
			e.leaf("only", "done")
			e.approveUmbrella("h1")
			set(e.gh)
			for i := 0; i < driveMaxFailures; i++ {
				e.drive()
				e.drive() // throttled: no second read
				e.advance(driveLookEvery)
			}
			assert.Equal(t, driveMaxFailures, e.gh.called("gh api repos/{owner}/{repo}/git/ref/heads/"))
			card, err := e.db.WatchmanItemByRef("target", -e.target, "drive")
			require.NoError(t, err)
			require.NotNil(t, card, "parked for the owner")
			assert.Equal(t, OutcomeParked, card.Outcome)
			assert.Contains(t, card.ParkReason, "Check that gh is signed in and the branch is pushed.")
			assert.Nil(t, e.finalItem())
			e.wantStarts()
		})
	}
}

// Only one ('target', T) merge item can exist: a finished one is put back
// in the queue when a push can have remedied its end.
func TestDrive_FinalMergeRequeued(t *testing.T) {
	for _, c := range []struct {
		name, outcome, head, park, errText string
		requeued                           bool
	}{
		{"deferred to the end", OutcomeDeferredToEnd, "h1", "", "", true},
		{"superseded, new approved head", OutcomeSuperseded, "h0", "", "", true},
		{"superseded, same head (no loop)", OutcomeSuperseded, "h1", "", "", false},
		{"could not be fixed, new head", OutcomeParked, "h0", fixParkPrefix + "CI failed", "", true},
		{"CI never reported, new head", OutcomeParked, "h0", reasonNoCI, "", true},
		{"could not be fixed, same head", OutcomeParked, "h1", fixParkPrefix + "CI failed", "", false},
		{"the owner closed the PR", OutcomeParked, "h0", reasonPRClosed, "", false},
		{"merge already called", OutcomeSuperseded, "h0", "", db.WatchmanMergeCallPrefix + "#7 at 2026-12-01T10:00:00Z", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newDriveEnv(t)
			e.umbrella()
			e.leaf("only", "done")
			e.approveUmbrella("h1")
			id, ok, err := queueItem(e.db, db.WatchmanItem{WorkbenchID: e.wb, TargetID: e.target, Kind: "merge", RefKind: "target", RefID: e.target})
			require.NoError(t, err)
			require.True(t, ok)
			_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = ?, approved_head = ?, error = ?, fix_requests = 2,
				park_reason = ?, attempts = 3, owner_done_at = ? WHERE id = ?`, c.outcome, c.head, c.errText, c.park, e.now().Format(time.RFC3339), id)
			e.must(err)
			e.drive()
			it := e.finalItem()
			require.Equal(t, id, it.ID)
			e.wantStarts() // the head is approved: never an umbrella session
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
			var ownerDone sql.NullString
			e.must(e.db.QueryRow(`SELECT owner_done_at FROM watchman_items WHERE id = ?`, id).Scan(&ownerDone))
			assert.False(t, ownerDone.Valid, "owner_done_at reset")
		})
	}
}

// A final merge kept on a look is looked at again only every
// driveLookEvery; a new approved head on GitHub then requeues it.
func TestDrive_KeptFinalLookedAtSparingly(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.approveUmbrella("h1")
	id, _, err := queueItem(e.db, db.WatchmanItem{WorkbenchID: e.wb, TargetID: e.target, Kind: "merge", RefKind: "target", RefID: e.target})
	require.NoError(t, err)
	_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'parked', park_reason = ?, approved_head = 'h1' WHERE id = ?`,
		fixParkPrefix+"CI failed", id)
	e.must(err)
	e.drive()
	e.drive()
	assert.Equal(t, 1, e.gh.called("gh api repos/{owner}/{repo}/git/ref/heads/"))
	e.advance(driveLookEvery)
	e.approveUmbrella("h2") // fixed, pushed, reviewed and approved
	e.setRemote("h2")
	e.drive()
	assert.Equal(t, 2, e.gh.called("gh api repos/{owner}/{repo}/git/ref/heads/"))
	it := e.finalItem()
	assert.Equal(t, "queued", it.State)
	assert.Equal(t, "h2", it.ApprovedHead)
}

// The owner merged the parked final PR by hand, with no new commit (and
// deleted the branch): the PR is read by branch and the target finishes.
func TestDrive_OwnerMergedParkedFinalFinishes(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.approveUmbrella("h1")
	id, _, err := queueItem(e.db, db.WatchmanItem{WorkbenchID: e.wb, TargetID: e.target, Kind: "merge", RefKind: "target", RefID: e.target})
	require.NoError(t, err)
	_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'parked', park_reason = ?, approved_head = 'h1' WHERE id = ?`,
		reasonNoCI, id)
	e.must(err)
	pr := openPR("h1")
	pr.Number, pr.State, pr.MergedAt = 12, "MERGED", time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	e.gh.pr = pr
	e.gh.noRemote = true
	e.drive()
	e.wantFinished("PR #12")
	e.wantStarts()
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
			e.approveUmbrella("h1")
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
			e.wantFinished("PR #7")
		})
	}
}

func TestDrive_TargetFinishedJournals(t *testing.T) {
	t.Run("no umbrella", func(t *testing.T) {
		e := newDriveEnv(t)
		a := e.leaf("a", "done")
		b := e.leaf("b", "done")
		e.mergeDone(a, OutcomeMerged, "PR #7 into main")
		e.mergeDone(b, OutcomeMerged, "PR #9 into main")
		e.leaf("c", "dismissed")
		e.drive()
		e.advance(driveLookEvery)
		e.drive()
		e.wantFinished("PR #7, PR #9") // exactly once
		e.wantStarts()
	})
	for name, choice := range map[string]string{
		"last merge into another base": "PR #9 into feature/y",
		"last merge into an umbrella":  "task/b into feature/y",
	} {
		t.Run(name, func(t *testing.T) {
			e := newDriveEnv(t)
			b := e.leaf("b", "done")
			e.mergeDone(b, OutcomeMerged, choice)
			e.drive()
			assert.Empty(t, e.finishedEntries(), "not in the default branch")
		})
	}
	t.Run("last merge did not land", func(t *testing.T) {
		e := newDriveEnv(t)
		a := e.leaf("a", "done")
		b := e.leaf("b", "done")
		e.mergeDone(a, OutcomeMerged, "PR #7 into main")
		e.mergeDone(b, OutcomeParked, "")
		e.drive()
		assert.Empty(t, e.finishedEntries(), "a parked last merge is the owner's")
		assert.Zero(t, e.gh.called("gh"), "nothing to read")
	})
	t.Run("a leaf left open", func(t *testing.T) {
		e := newDriveEnv(t)
		a := e.leaf("a", "done")
		e.leaf("b", "blocked")
		e.mergeDone(a, OutcomeMerged, "PR #7 into main")
		e.drive()
		assert.Empty(t, e.finishedEntries())
		e.wantStarts()
	})
	t.Run("another repository's merges do not count", func(t *testing.T) {
		e := newDriveEnv(t)
		a := e.leaf("a", "done")
		b := e.leaf("b", "done")
		e.mergeDone(a, OutcomeMerged, "PR #7 into main")
		res, err := e.db.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name) VALUES (?, '/tmp/other', 1, 'owner', 'other')`, e.wb)
		e.must(err)
		folder, _ := res.LastInsertId()
		other := e.newSession(b)
		_, err = e.db.Exec(`UPDATE terminal_sessions SET workbench_folder_id = ? WHERE id = ?`, folder, other)
		e.must(err)
		e.finishSession(other)
		e.mergeOf(other, b, OutcomeMerged, "PR #9 into main", "task/b") // the same number may exist in both repos
		e.drive()
		e.wantFinished("PR #7")
	})
	t.Run("umbrella merged by its own session", func(t *testing.T) {
		e := newDriveEnv(t)
		e.umbrella()
		a := e.leaf("a", "done")
		id := e.mergeDone(a, OutcomeMerged, "PR #12 into main")
		_, err := e.db.Exec(`UPDATE watchman_items SET question = 'feature/x' WHERE id = ?`, id)
		e.must(err)
		e.drive()
		assert.Nil(t, e.finalItem(), "no second merge of a landed umbrella")
		e.wantFinished("PR #12")
	})
}

// The no-umbrella default-branch read is spaced too when it fails.
func TestDrive_DefaultBranchReadThrottled(t *testing.T) {
	e := newDriveEnv(t)
	a := e.leaf("a", "done")
	e.mergeDone(a, OutcomeMerged, "PR #7 into main")
	e.gh.def = "" // gh answers no branch
	e.drive()
	e.drive()
	assert.Equal(t, 1, e.gh.called("gh api repos/{owner}/{repo} "))
	e.advance(driveLookEvery)
	e.gh.def = "main"
	e.drive()
	e.wantFinished("PR #7")
}

// A daemon restart between a merge and the drive, and between two drive
// passes: the drive keeps no state the board does not, so the restarted
// worker starts the next session once.
func TestDrive_RestartSafe(t *testing.T) {
	e := newDriveEnv(t)
	done := e.leaf("first", "done")
	e.leaf("second", "todo")
	e.mergeDone(done, OutcomeMerged, "PR #7 into main") // merged, then the daemon died
	restarted := NewTwin(e.twin.d)
	restarted.Drive(context.Background())
	restarted.Drive(context.Background())
	e.wantStarts(e.group())
	again := NewTwin(e.twin.d) // restarted once more
	again.Drive(context.Background())
	e.wantStarts(e.group())
}

// Two passes at once (a second pass while the first one's start runs):
// one start.
func TestDrive_TwoPassesAtOnceStartOnce(t *testing.T) {
	e := newDriveEnv(t)
	e.leaf("next", "todo")
	var once sync.Once
	e.onStart = func() { once.Do(e.drive) }
	e.drive()
	e.wantStarts(e.group())
}

// Taken back between the drive's reads and its write: nothing is queued
// (the queue re-reads the arming in its transaction).
func TestDrive_DisarmBeforeFinalQueueWritesNothing(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.approveUmbrella("h1")
	e.twin.d.Run = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "git/ref/heads/") {
			e.disarmTarget()
		}
		return e.gh.run(ctx, dir, name, args...)
	}
	e.drive()
	assert.Nil(t, e.finalItem())
	e.wantStarts()
}

// driveUnarmed is TestWATCHMAN04's drive row: a target that is not armed
// gets no session started, no final merge queued, no GitHub read and no
// finished entry.
func driveUnarmed(t *testing.T, unarm func(e *driveEnv)) {
	t.Helper()
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("next", "todo")
	unarm(e)
	e.drive()
	e.wantStarts()
	_, err := e.db.Exec(`UPDATE targets SET status = 'done' WHERE parent_id = ?`, e.target)
	e.must(err)
	e.approveUmbrella("h1")
	e.drive()
	assert.Nil(t, e.finalItem(), "no final merge queued")
	assert.Zero(t, e.gh.called("gh"))
	assert.Zero(t, e.gh.called("git"))
	assert.Empty(t, e.finishedEntries())
	n, err := e.db.CountWatchmanStarts(e.target, e.now().Add(-startWindow))
	require.NoError(t, err)
	assert.Zero(t, n, "no start claimed")
}
