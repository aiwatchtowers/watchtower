package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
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
	places  []StartPlace // the placed starts (StartSessionIn), in order
}

func newDriveEnv(t *testing.T) *driveEnv {
	t.Helper()
	return newDriveEnvOn(t, db.OpenTestDB(t))
}

// newDriveEnvOn is newDriveEnv over d.
func newDriveEnvOn(t *testing.T, d *db.DB) *driveEnv {
	t.Helper()
	e := &driveEnv{twinEnv: newTwinEnvOn(t, d), gh: &fakeGH{def: "main", local: "h1"},
		// A lease's deadline is a context deadline: the fake clock starts at a
		// fixed date and only moves forward.
		clock: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	// Rows the base fixture stamped with the real clock read as of the fake now.
	_, err := e.db.Exec(`UPDATE terminal_sessions SET created_at = ?`, e.clock.UTC().Format(time.RFC3339))
	e.must(err)
	e.disarm()
	e.finishSession(e.session)
	e.armTarget(e.target)
	e.twin.d.Clock = e.now
	e.twin.d.Run, e.twin.d.Fetch, e.twin.d.BranchWorktree = e.gh.run, e.gh.fetch, e.gh.branchWorktree
	e.twin.d.Live = e.port.Live
	e.twin.d.StartSession = e.startSession
	e.twin.d.StartSessionIn = func(ctx context.Context, p StartPlace) (int64, error) {
		e.mu.Lock()
		e.places = append(e.places, p)
		e.mu.Unlock()
		return e.startSession(ctx, p.WorkbenchID, p.TargetID, p.Brief)
	}
	e.twin.d.LiveForTarget = func(ctx context.Context, target, except int64) ([]int64, error) {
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
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: id, ArmedAt: e.now(), ArmedBy: "cli"}))
}

func (e *driveEnv) disarmTarget() {
	_, err := e.db.DeleteWatchmanArming("target", e.target)
	e.must(err)
}

func (e *driveEnv) finishSession(id int64) {
	_, err := e.db.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, db.AgentStateStamp(e.now()), id)
	e.must(err)
	e.port.mu.Lock()
	delete(e.port.live, id)
	e.port.mu.Unlock()
}

// newSession makes a live agent session bound to target (not armed itself).
func (e *driveEnv) newSession(target int64) int64 {
	e.t.Helper()
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id, agent_state, agent_state_at, created_at)
		VALUES (?, 'claude', 'Started', '/tmp/acme', 'uuid', NULLIF(?, 0), 'working', ?, ?)`, e.wb, target, db.AgentStateStamp(e.now()), e.now().UTC().Format(time.RFC3339))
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

func (e *driveEnv) drive() { e.twin.Drive(context.Background(), nil) }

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
	return e.mergeRef(session, leaf, 1000+e.rounds, outcome, choice, branch)
}

// mergeRef records a finished merge item of session on leaf for round ref.
func (e *driveEnv) mergeRef(session, leaf, ref int64, outcome, choice, branch string) int64 {
	e.t.Helper()
	e.rounds++
	id, ok, err := queueItemAt(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: session, TargetID: leaf, Kind: "merge", RefKind: "round",
		RefID: ref, Question: branch}, e.now())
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
// at head: an approved round of the session and its merge item (deferred to
// the end while leaves were open). It returns the item.
func (e *driveEnv) approveUmbrella(head string) int64 {
	e.t.Helper()
	round, err := e.db.CreateReviewRound(db.ReviewRound{ProjectID: e.wb, SessionID: sql.NullInt64{Int64: e.session, Valid: true},
		Source: db.ReviewSourceFolder, FolderRoot: "/tmp/acme", BaseSHA: "b1", BaseLabel: "main", TreeSHA: "t1", HeadSHA: head})
	e.must(err)
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		ok, err := e.db.ApproveReviewRoundTx(tx, e.wb, round, false)
		if err == nil && !ok {
			err = errors.New("round not approved")
		}
		return err
	}))
	id := e.mergeRef(e.session, e.target, round, OutcomeDeferredToEnd, "", "feature/x")
	_, err = e.db.Exec(`UPDATE watchman_items SET approved_head = ? WHERE id = ?`, head, id)
	e.must(err)
	return id
}

// newRound opens a new review round of the session on head (the owner's).
func (e *driveEnv) newRound(head string) {
	e.t.Helper()
	_, err := e.db.CreateReviewRound(db.ReviewRound{ProjectID: e.wb, SessionID: sql.NullInt64{Int64: e.session, Valid: true},
		Source: db.ReviewSourceFolder, FolderRoot: "/tmp/acme", BaseSHA: "b1", BaseLabel: "main", TreeSHA: "t1", HeadSHA: head})
	e.must(err)
}

// finalDone records the umbrella's final merge item finished with outcome
// at head, park reason park, merge-call mark errText, decided at decided; it
// carries the session's first round (approveUmbrella's) as every finish does.
func (e *driveEnv) finalDone(outcome, head, park, errText string, decided time.Time) int64 {
	e.t.Helper()
	id, ok, err := queueItemAt(e.db, db.WatchmanItem{WorkbenchID: e.wb, TargetID: e.target, Kind: "merge", RefKind: "target", RefID: e.target,
		Question: "feature/x"}, e.now())
	e.must(err)
	require.True(e.t, ok)
	_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = ?, approved_head = ?, error = ?, fix_requests = 2,
		park_reason = ?, attempts = 3, owner_done_at = ?, decided_at = ?,
		round_id = (SELECT MIN(id) FROM review_rounds WHERE session_id = ?) WHERE id = ?`,
		outcome, head, errText, park, e.now().Format(time.RFC3339), decided.UTC().Format(time.RFC3339), e.session, id)
	e.must(err)
	return id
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

// leafStart is the drive's start of a session on leaf.
func (e *driveEnv) leafStart(leaf int64) startCall {
	return startCall{e.wb, leaf, fmt.Sprintf("Work on target #%d", leaf)}
}

// wantLeafStarts checks the starts made so far: one on each leaf, in order.
func (e *driveEnv) wantLeafStarts(leaves ...int64) {
	e.t.Helper()
	var want []startCall
	for _, l := range leaves {
		want = append(want, e.leafStart(l))
	}
	assert.Equal(e.t, want, e.starts())
}

// newestSession is the session made last.
func (e *driveEnv) newestSession() (id int64) {
	e.t.Helper()
	e.must(e.db.QueryRow(`SELECT MAX(id) FROM terminal_sessions`).Scan(&id))
	return id
}

// Three free leaves get three sessions, one a pass, each bound to its own
// leaf; at parallel_sessions (3) the next pass starts nothing.
func TestDrive_ThreeLeavesThreeSessions(t *testing.T) {
	e := newDriveEnv(t)
	a, b, c, d := e.leaf("a", "todo"), e.leaf("b", "todo"), e.leaf("c", "todo"), e.leaf("d", "todo")
	for range 3 {
		e.drive()
	}
	e.wantLeafStarts(a, b, c)
	bound := map[int64]int{}
	for _, leaf := range []int64{a, b, c, d} {
		var n int
		e.must(e.db.QueryRow(`SELECT COUNT(*) FROM terminal_sessions WHERE target_id = ? AND finished_at IS NULL`, leaf).Scan(&n))
		bound[leaf] = n
	}
	assert.Equal(t, map[int64]int{a: 1, b: 1, c: 1, d: 0}, bound)
	e.drive()
	e.wantLeafStarts(a, b, c)

	// A place freed goes to the leaf still waiting.
	_, err := e.db.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, a)
	e.must(err)
	var onA int64
	e.must(e.db.QueryRow(`SELECT id FROM terminal_sessions WHERE target_id = ?`, a).Scan(&onA))
	e.finishSession(onA)
	e.drive()
	e.wantLeafStarts(a, b, c, d)
}

func TestDrive_OneStartPerPass(t *testing.T) {
	e := newDriveEnv(t)
	a, b := e.leaf("a", "todo"), e.leaf("b", "todo")
	e.drive()
	e.wantLeafStarts(a)
	e.drive()
	e.wantLeafStarts(a, b)
}

// A leaf is taken by its start, not by its agent's in_progress: the agent
// never moves it, and the next pass takes the next leaf. A session finished
// with its leaf still todo gives the leaf back.
func TestDrive_LeafLeavesTheListAtTheClaim(t *testing.T) {
	e := newDriveEnv(t)
	a, b := e.leaf("a", "todo"), e.leaf("b", "todo")
	e.drive()
	onA := e.newestSession()
	e.advance(time.Hour) // the claim no longer counts, the session does
	e.drive()
	tg, err := e.db.GetTargetByID(int(a))
	e.must(err)
	require.Equal(t, "todo", tg.Status)
	e.wantLeafStarts(a, b)
	e.drive()
	e.wantLeafStarts(a, b)
	e.finishSession(onA)
	e.drive()
	e.wantLeafStarts(a, b, a)
}

// The daemon died between the claim and the start: the claim holds its leaf
// for db.WatchmanStartInFlight, the next leaf starts meanwhile, and then the
// leaf is free again.
func TestDrive_CrashAfterTheClaimHoldsOnlyItsLeaf(t *testing.T) {
	e := newDriveEnv(t)
	a, b := e.leaf("a", "todo"), e.leaf("b", "todo")
	_, res, err := e.db.ClaimWatchmanStartArmed(context.Background(), db.WatchmanStart{TargetID: a, RootID: e.target, DriveRoot: e.target,
		Cause: db.WatchmanStartDrive, NextTask: true, StartedAt: e.now()}, MaxStartsPerDay, e.now().Add(-startWindow))
	e.must(err)
	require.Equal(t, db.WatchmanClaimMade, res)
	e.twin = NewTwin(e.twin.d) // the daemon started anew
	e.drive()
	e.drive()
	e.wantLeafStarts(b)
	e.advance(db.WatchmanStartInFlight)
	e.drive()
	e.wantLeafStarts(b, a)
}

// A merge waiting for its fix holds its own leaf; the other one starts.
func TestDrive_WaitingFixBlocksOnlyItsLeaf(t *testing.T) {
	e := newDriveEnv(t)
	a, b := e.leaf("a", "todo"), e.leaf("b", "todo")
	id := e.mergeDone(a, "", "")
	_, err := e.db.Exec(`UPDATE watchman_items SET state = 'waiting_fix', fix_head = 'h1' WHERE id = ?`, id)
	e.must(err)
	e.drive()
	e.drive()
	e.wantLeafStarts(b)
}

// The armed target's own final merge under way holds every start under it.
func TestDrive_FinalMergeBlocksEveryStart(t *testing.T) {
	for _, state := range []string{"queued", "deciding", "waiting_fix"} {
		t.Run(state, func(t *testing.T) {
			e := newDriveEnv(t)
			leaf := e.leaf("a", "todo")
			id := e.finalDone("", "h1", "", "", e.now())
			_, err := e.db.Exec(`UPDATE watchman_items SET state = ? WHERE id = ?`, state, id)
			e.must(err)
			e.drive()
			e.wantStarts()
			_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'merged' WHERE id = ?`, id)
			e.must(err)
			e.drive()
			e.wantLeafStarts(leaf)
		})
	}
}

// A leaf on hold and one with a question open to the owner are passed over.
func TestDrive_HeldAndAskedLeavesSkipped(t *testing.T) {
	e := newDriveEnv(t)
	e.hideBlocked()
	held, asked, free := e.leaf("held", "todo"), e.leaf("asked", "todo"), e.leaf("free", "todo")
	e.holdTask(held)
	e.exec(`INSERT INTO owner_asks (project_id, target_id, kind, title) VALUES (?, ?, 'question', 'Which one?')`, e.wb, asked)
	e.drive()
	e.drive()
	e.wantLeafStarts(free)
}

// Two daemons, each on its own connection, look at one goal at the same time
// and choose the same leaf: the claim's transaction gives it to one of them,
// the other starts nothing, writes no card and takes the next leaf on its next
// pass.
func TestDrive_TwoPassesAtOnceOneStartPerLeaf(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchtower.db")
	open := func() *db.DB {
		d, err := db.Open(path)
		require.NoError(t, err)
		t.Cleanup(func() { _ = d.Close() })
		return d
	}
	first := open()
	e := newDriveEnvOn(t, first)
	a, b := e.leaf("a", "todo"), e.leaf("b", "todo")
	second := open()
	var looked sync.WaitGroup
	looked.Add(2)
	twinOn := func(d *db.DB) *Twin {
		deps := e.twin.d
		deps.DB = d
		var once sync.Once
		deps.LiveForTarget = func(ctx context.Context, target, except int64) ([]int64, error) {
			// Both passes have chosen their leaf and claimed nothing yet.
			once.Do(func() { looked.Done(); looked.Wait() })
			return TargetLive(ctx, d, e.port.Live, target, except)
		}
		return NewTwin(deps)
	}
	twins := []*Twin{twinOn(first), twinOn(second)}
	var passes sync.WaitGroup
	for _, tw := range twins {
		passes.Go(func() { tw.Drive(context.Background(), nil) })
	}
	passes.Wait()
	e.wantLeafStarts(a)
	assert.Empty(t, e.startCards())

	twins[1].Drive(context.Background(), nil)
	twins[0].Drive(context.Background(), nil)
	e.wantLeafStarts(a, b)
}

// A goal with no children is its own leaf.
func TestDrive_LeafIsTheArmedTargetItself(t *testing.T) {
	e := newDriveEnv(t)
	e.drive()
	e.wantStarts(fmt.Sprintf("Work on target #%d", e.target))
	e.drive()
	e.wantLeafStarts(e.target)
}

// A leaf whose start failed waits for the retry rule by itself, and one whose
// tries are spent gets its one card: neither stands before the next leaf.
func TestDrive_FailingLeafLetsTheNextOneStart(t *testing.T) {
	e := newDriveEnv(t)
	bad := e.leaf("bad", "todo")
	e.startErr = errors.New("the host is gone")
	for range MaxAttempts {
		e.drive()
		e.advance(StartRetryAfter)
	}
	e.wantLeafStarts(bad, bad, bad)
	require.Len(t, e.startCards(), 1)
	e.startErr = nil
	good := e.leaf("good", "todo")
	e.drive()
	e.drive()
	e.wantLeafStarts(bad, bad, bad, good)
	assert.Len(t, e.startCards(), 1)

	// Within the retry rule of a first failure the next leaf starts too.
	f := newDriveEnv(t)
	a, b := f.leaf("a", "todo"), f.leaf("b", "todo")
	f.startErr = errors.New("the host is gone")
	f.drive()
	f.startErr = nil
	f.drive()
	f.wantLeafStarts(a, b)
	f.advance(StartRetryAfter)
	f.drive()
	f.wantLeafStarts(a, b, a)
}

// The daemon died after a leaf's last failed claim, before its card: the next
// pass writes the card and starts the next leaf.
func TestDrive_CrashBeforeTheCardOfASpentLeaf(t *testing.T) {
	e := newDriveEnv(t)
	bad, good := e.leaf("bad", "todo"), e.leaf("good", "todo")
	for i := range MaxAttempts {
		_, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: bad, Cause: db.WatchmanStartDrive,
			StartedAt: e.now().Add(-time.Duration(i+1) * time.Hour)}, MaxStartsPerDay, e.now().Add(-startWindow))
		e.must(err)
		require.True(t, ok)
	}
	e.drive()
	e.drive()
	e.wantLeafStarts(good)
	assert.Equal(t, []startCard{{"parked", startFailedPrefix + unconfirmedStart}}, e.startCards())
}

func TestDrive_StartsNextSessionAfterMerge(t *testing.T) {
	e := newDriveEnv(t)
	done := e.leaf("first", "done")
	next := e.leaf("second", "todo")
	e.mergeDone(done, OutcomeMerged, "PR #7 into main")
	e.drive()
	e.wantLeafStarts(next)
	n, err := e.db.CountWatchmanStartsUnder(e.target, e.now().Add(-time.Hour))
	require.NoError(t, err)
	assert.Equal(t, 1, n, "the start is claimed against the armed target's daily cap")
	// The new session lives: the next pass starts nothing.
	e.drive()
	e.wantLeafStarts(next)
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
// Three live sessions of the goal hold the drive, wherever they are bound: the
// free leaf starts once one of them ends.
func TestDrive_NoStartWhileASessionLives(t *testing.T) {
	for name, bind := range map[string]func(e *driveEnv, leaf int64) int64{
		"bound to the target": func(e *driveEnv, _ int64) int64 { return e.newSession(e.target) },
		"bound to a leaf":     func(e *driveEnv, leaf int64) int64 { return e.newSession(leaf) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newDriveEnv(t)
			taken, free := e.leaf("taken", "todo"), e.leaf("free", "todo")
			var live int64
			for range 3 {
				live = bind(e, taken)
			}
			e.drive()
			e.wantStarts()
			e.finishSession(live)
			_, err := e.db.Exec(`UPDATE targets SET status = 'in_progress' WHERE id = ?`, taken)
			e.must(err)
			e.drive()
			e.wantLeafStarts(free)
		})
	}
	t.Run("one on the target takes one place", func(t *testing.T) {
		e := newDriveEnv(t)
		a, b := e.leaf("a", "todo"), e.leaf("b", "todo")
		e.leaf("c", "todo")
		e.newSession(e.target)
		for range 3 {
			e.drive()
		}
		e.wantLeafStarts(a, b)
	})
	t.Run("two on a leaf leave a place", func(t *testing.T) {
		e := newDriveEnv(t)
		taken, leaf := e.leaf("taken", "todo"), e.leaf("next", "todo")
		e.leaf("last", "todo")
		e.newSession(taken)
		e.newSession(taken)
		e.drive()
		e.drive()
		e.wantLeafStarts(leaf)
	})
	t.Run("an exited run is not live", func(t *testing.T) {
		e := newDriveEnv(t)
		// Three places taken, one of them by a run that is gone.
		leaf := e.leaf("next", "todo")
		e.newSession(e.target)
		e.newSession(e.target)
		dead := e.newSession(e.target)
		e.port.mu.Lock()
		delete(e.port.live, dead) // the host no longer holds its run
		e.port.mu.Unlock()
		// Older than a launch may take: a younger row may still be launching.
		_, err := e.db.Exec(`UPDATE terminal_sessions SET created_at = ? WHERE id = ?`,
			e.now().Add(-time.Hour).UTC().Format(time.RFC3339), dead)
		e.must(err)
		e.drive()
		e.wantLeafStarts(leaf)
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
			leaf := e.leaf("next", "todo") // free but for the wait
			e.newSession(e.target)         // below the limit: only the wait holds the leaf
			id := e.mergeDone(leaf, "", "")
			_, err := e.db.Exec(state, id)
			e.must(err)
			e.drive()
			e.wantStarts()
			// Once it is settled, the next pass starts the leaf's session.
			_, err = e.db.Exec(`UPDATE watchman_items SET kind = 'merge', ref_kind = 'round', state = 'done', outcome = 'merged', error = '' WHERE id = ?`, id)
			e.must(err)
			e.drive()
			e.wantLeafStarts(leaf)
		})
	}
}

// A handover parked for the owner — whoever answered its ask since — or
// whose next session failed to start, is the owner's: the drive starts
// nothing on its leaf until he marks it done (or, for a failed start, a real
// agent session was started since).
func TestDrive_ParkedHandoverBlocks(t *testing.T) {
	handover := func(e *driveEnv, leaf int64, outcome, errText string) int64 {
		id, _, err := queueItemAt(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: leaf, Kind: "handover", RefKind: "ask", RefID: 99}, e.now())
		e.must(err)
		_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = ?, error = ?, decided_at = ? WHERE id = ?`, outcome, errText,
			e.now().UTC().Add(time.Minute).Format(time.RFC3339), id)
		e.must(err)
		return id
	}
	markDone := func(e *driveEnv, id int64) {
		_, err := e.db.Exec(`UPDATE watchman_items SET owner_done_at = ? WHERE id = ?`, e.now().UTC().Format(time.RFC3339), id)
		e.must(err)
	}
	t.Run("parked (its ask answered by the twin)", func(t *testing.T) {
		e := newDriveEnv(t)
		leaf := e.leaf("next", "todo")
		id := handover(e, leaf, OutcomeParked, "")
		e.drive()
		e.wantStarts()
		markDone(e, id)
		e.drive()
		e.wantLeafStarts(leaf)
	})
	for name, errText := range map[string]string{
		"start failed":     startFailedPrefix + "the host is gone",
		"may have started": mayHaveStarted,
	} {
		t.Run(name, func(t *testing.T) {
			e := newDriveEnv(t)
			leaf := e.leaf("next", "todo")
			handover(e, leaf, OutcomeAnswered, errText)
			e.drive()
			e.wantStarts()
			later := e.now().UTC().Add(time.Hour).Format(time.RFC3339)
			// A failed launch's leftover row (the agent never reported) is no
			// replacement.
			res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id, created_at, finished_at)
				VALUES (?, 'claude', 'Failed', '/tmp/acme', 'uuid', ?, ?, ?)`, e.wb, leaf, later, later)
			e.must(err)
			leftover, _ := res.LastInsertId()
			e.drive()
			e.wantStarts()
			// The owner's real session since (it reported, then finished).
			_, err = e.db.Exec(`UPDATE terminal_sessions SET agent_state_at = ? WHERE id = ?`, db.AgentStateStamp(e.now()), leftover)
			e.must(err)
			e.drive()
			e.wantLeafStarts(leaf)
		})
	}
	t.Run("start failed, marked done", func(t *testing.T) {
		e := newDriveEnv(t)
		leaf := e.leaf("next", "todo")
		id := handover(e, leaf, OutcomeAnswered, startFailedPrefix+"x")
		e.drive()
		e.wantStarts()
		markDone(e, id)
		e.drive()
		e.wantLeafStarts(leaf)
	})
}

// A session the session host stopped because nothing checked its calls is not
// replaced: the same plugin would most likely fail again, up to the day's cap.
// The owner's restart, once it reported, or his Mark done lets the drive on.
func TestDrive_SilentPluginStopIsNotRestarted(t *testing.T) {
	// The stopped session keeps its leaf; next is free and waits for the hold.
	stopped := func(t *testing.T) (e *driveEnv, session, leaf, next int64) {
		e = newDriveEnv(t)
		leaf, next = e.leaf("first", "todo"), e.leaf("next", "todo")
		e.drive()
		e.wantLeafStarts(leaf)
		e.must(e.db.QueryRow(`SELECT MAX(id) FROM terminal_sessions`).Scan(&session))
		_, err := e.db.Exec(`UPDATE terminal_sessions SET kind = 'opencode', agent_state = NULL, agent_state_at = NULL WHERE id = ?`, session)
		e.must(err)
		e.must(e.db.StartHookPluginRun(session, "uuid", e.now()))
		run, err := e.db.PluginRunOf(session)
		e.must(err)
		e.advance(25 * time.Second)
		e.must(e.db.RecordPluginStop(session, run.Start, db.PluginSilentStop, e.now()))
		e.port.mu.Lock()
		delete(e.port.live, session)
		e.port.mu.Unlock()
		for range 3 {
			e.advance(time.Hour)
			e.drive()
		}
		e.wantLeafStarts(leaf)
		return e, session, leaf, next
	}
	t.Run("restarted by the owner", func(t *testing.T) {
		e, session, leaf, next := stopped(t)
		e.must(e.db.StartHookPluginRun(session, "uuid", e.now()))
		e.drive()
		e.wantLeafStarts(leaf)
		e.must(e.db.RecordHookPluginHeartbeat(session, e.wb, "uuid", e.now(), ""))
		e.drive()
		e.wantLeafStarts(leaf, next)
	})
	t.Run("marked done", func(t *testing.T) {
		e, session, leaf, next := stopped(t)
		_, err := e.db.Exec(`UPDATE watchman_items SET owner_done_at = ? WHERE session_id = ?`, e.now().UTC().Format(time.RFC3339), session)
		e.must(err)
		e.drive()
		e.wantLeafStarts(leaf, next)
	})
	t.Run("handed over anew", func(t *testing.T) {
		e, session, leaf, _ := stopped(t)
		e.finishSession(session) // while it is open, the hand-over is refused (watchmangoal.TargetEnforced)
		e.disarmTarget()
		e.armTarget(e.target)
		e.drive()
		e.wantLeafStarts(leaf, leaf)
	})
	t.Run("the target is still finished", func(t *testing.T) {
		e, _, leaf, _ := stopped(t)
		_, err := e.db.Exec(`UPDATE targets SET status = 'done' WHERE parent_id = ?`, e.target)
		e.must(err)
		e.mergeDone(e.leaf("landed", "done"), OutcomeMerged, "PR #7 into main")
		held, err := e.db.WatchmanDriveHeld(context.Background(), e.target)
		e.must(err)
		require.True(t, held)
		e.drive()
		e.wantLeafStarts(leaf)
		e.wantFinished("PR #7")
	})
	t.Run("the umbrella still gets its session", func(t *testing.T) {
		e, _, leaf, _ := stopped(t)
		_, err := e.db.Exec(`UPDATE targets SET status = 'done' WHERE parent_id = ?`, e.target)
		e.must(err)
		e.umbrella()
		held, err := e.db.WatchmanDriveHeld(context.Background(), e.target)
		e.must(err)
		require.True(t, held)
		e.drive()
		assert.Equal(t, []startCall{e.leafStart(leaf), {e.wb, e.target, umbrellaBrief(e.target, "feature/x", "main")}}, e.starts())
	})
}

// A stop recorded between the drive's look and its claim is seen by the
// claim: nothing starts, no card.
func TestDrive_PluginStopBeforeTheClaim(t *testing.T) {
	e := newDriveEnv(t)
	e.leaf("next", "todo")
	e.advance(time.Minute) // the fixture's own session is older than the stop
	session := e.newSession(e.target)
	_, err := e.db.Exec(`UPDATE terminal_sessions SET kind = 'opencode', agent_state = NULL, agent_state_at = NULL WHERE id = ?`, session)
	e.must(err)
	e.must(e.db.StartHookPluginRun(session, "uuid", e.now()))
	run, err := e.db.PluginRunOf(session)
	e.must(err)
	e.finishSession(session)
	looks := 0
	e.twin.d.LiveForTarget = func(context.Context, int64, int64) ([]int64, error) {
		if looks++; looks == 1 {
			held, err := e.db.WatchmanDriveHeld(context.Background(), e.target)
			e.must(err)
			require.False(t, held)
			e.must(e.db.RecordPluginStop(session, run.Start, db.PluginLostStop, e.now()))
		}
		return nil, nil
	}
	e.drive()
	require.NotZero(t, looks, "the start path was reached before the stop")
	e.wantStarts()
	n, err := e.db.CountWatchmanStartsUnder(e.target, e.now().Add(-time.Hour))
	e.must(err)
	assert.Zero(t, n)
}

// The session host fails to answer for one goal: nothing starts there and no
// try is spent; the goal after it starts in the same pass, and the first one
// once the host answers again.
func TestDrive_HostFailureHoldsOneGoal(t *testing.T) {
	e := newDriveEnv(t)
	mine := e.leaf("mine", "todo")
	other := db.SeedTestWorkbenchTarget(t, e.db, e.wb, sql.NullInt64{}, "other")
	e.armTarget(other)
	theirs := e.leafUnder(other, "theirs", "todo")
	live, down := e.twin.d.LiveForTarget, true
	e.twin.d.LiveForTarget = func(ctx context.Context, target, except int64) ([]int64, error) {
		if down && target == e.target {
			return nil, errors.New("the host is closed")
		}
		return live(ctx, target, except)
	}
	e.drive()
	e.wantLeafStarts(theirs)
	n, err := e.db.CountWatchmanStartsUnder(e.target, e.now().Add(-time.Hour))
	e.must(err)
	assert.Zero(t, n)
	assert.Empty(t, e.startCards())
	down = false
	e.drive()
	e.wantLeafStarts(theirs, mine)
}

// The db copies of the twin's handover start errors stay the twin's.
func TestDrive_HandoverErrorsMatchTheTwin(t *testing.T) {
	assert.Equal(t, startFailedPrefix, db.WatchmanHandoverStartFailedPrefix)
	assert.Equal(t, mayHaveStarted, db.WatchmanHandoverMayHaveStarted)
}

// Nested armed targets: the outermost one drives its whole subtree, once,
// whichever was armed first, and its own parallel_sessions is the only limit:
// its two sessions elsewhere leave one place, not three, under the inner one.
func TestDrive_NestedArmedTargetsDriveOnce(t *testing.T) {
	for _, innerFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("inner armed first=%v", innerFirst), func(t *testing.T) {
			e := newDriveEnv(t)
			e.disarmTarget()
			inner := e.leafUnder(e.target, "inner group", "todo")
			task := e.leafUnder(inner, "task", "todo")
			e.leafUnder(inner, "second task", "todo")
			outside := e.leaf("outside the inner group", "in_progress")
			e.newSession(outside)
			e.newSession(outside)
			if innerFirst {
				e.armTarget(inner)
				e.armTarget(e.target)
			} else {
				e.armTarget(e.target)
				e.armTarget(inner)
			}
			e.drive()
			e.drive()
			e.wantLeafStarts(task)
		})
	}
}

// The daily cap of a nested armed target holds only the leaves under it: the
// outer goal, with a budget of its own, goes on with its next leaf, one a pass,
// and the cap has its one card.
func TestDrive_NestedCapLetsTheOuterGoalGoOn(t *testing.T) {
	e := newDriveEnv(t)
	inner := e.leaf("inner group", "todo")
	e.armTarget(inner)
	capped := e.leafUnder(inner, "capped", "todo")
	e.leafUnder(inner, "capped too", "todo")
	a, b := e.leaf("a", "todo"), e.leaf("b", "todo")
	for range MaxStartsPerDay {
		_, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: capped, RootID: inner,
			Cause: db.WatchmanStartRestart, StartedAt: e.now().Add(-time.Hour)}, MaxStartsPerDay, e.now().Add(-startWindow))
		e.must(err)
		require.True(t, ok)
	}
	e.drive()
	e.wantLeafStarts(a)
	e.drive()
	e.wantLeafStarts(a, b)
	var cards int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE kind = 'drive' AND category = ?`, db.WatchmanCardCap).Scan(&cards))
	assert.Equal(t, 1, cards)
}

// The daemon died between the row of a leaf's session and its launch: the
// row names no run, so once its claim is no longer in flight the leaf is
// started again, by the retry rule. A run the session host still holds, or a
// host that cannot say, keeps the leaf; the other leaves go on meanwhile.
func TestDrive_LostLaunchIsStartedAgain(t *testing.T) {
	lost := func(t *testing.T) (e *driveEnv, session, leaf, other int64) {
		e = newDriveEnv(t)
		leaf, other = e.leaf("lost", "todo"), e.leaf("other", "todo")
		session = e.newSession(leaf)
		_, err := e.db.Exec(`UPDATE terminal_sessions SET agent_state = NULL, agent_state_at = NULL WHERE id = ?`, session)
		e.must(err)
		_, err = e.db.Exec(`INSERT INTO watchman_starts (target_id, cause, started_at, ok, failed, session_id) VALUES (?, ?, ?, 0, 0, ?)`,
			leaf, db.WatchmanStartDrive, e.now().UTC().Format(time.RFC3339), session)
		e.must(err)
		return e, session, leaf, other
	}
	setLive := func(e *driveEnv, session int64, live bool) {
		e.port.mu.Lock()
		defer e.port.mu.Unlock()
		if live {
			e.port.live[session] = true
		} else {
			delete(e.port.live, session)
		}
	}
	t.Run("no run", func(t *testing.T) {
		e, session, leaf, other := lost(t)
		setLive(e, session, false)
		e.drive()
		e.wantLeafStarts(other)
		e.advance(db.WatchmanStartInFlight)
		e.drive()
		e.wantLeafStarts(other, leaf)
		e.advance(db.WatchmanStartInFlight)
		e.drive()
		e.wantLeafStarts(other, leaf) // its new session keeps it
	})
	t.Run("a live run", func(t *testing.T) {
		e, session, leaf, other := lost(t)
		e.advance(db.WatchmanStartInFlight)
		e.drive()
		e.drive()
		e.wantLeafStarts(other)
		setLive(e, session, false)
		e.drive()
		e.wantLeafStarts(other, leaf)
	})
	t.Run("the host cannot say", func(t *testing.T) {
		e, session, _, other := lost(t)
		read := e.twin.d.Live
		e.twin.d.Live = func(ctx context.Context, id int64) (askanswer.LiveRun, bool, error) {
			if id == session {
				return askanswer.LiveRun{}, false, errors.New("the host is gone")
			}
			return read(ctx, id)
		}
		// The room is counted by another reader; here only the leaf's own.
		e.twin.d.LiveForTarget = func(context.Context, int64, int64) ([]int64, error) { return nil, nil }
		e.advance(db.WatchmanStartInFlight)
		e.drive()
		e.drive()
		e.wantLeafStarts(other)
	})
}

// A session on a group works the group's leaves, so the drive starts none of
// them beside it; the leaf outside the group starts, and the group's once
// that session finished.
func TestDrive_GroupSessionKeepsItsLeaves(t *testing.T) {
	e := newDriveEnv(t)
	group := e.leaf("group", "todo")
	first := e.leafUnder(group, "first", "todo")
	outside := e.leaf("outside", "todo")
	session := e.newSession(group)
	e.drive()
	e.drive()
	e.wantLeafStarts(outside)
	e.finishSession(session)
	e.drive()
	e.wantLeafStarts(outside, first)
}

func TestDrive_CapReachedParksOnceNoStart(t *testing.T) {
	e := newDriveEnv(t)
	leaf := e.leaf("next", "todo")
	for i := 0; i < MaxStartsPerDay; i++ {
		_, ok, err := e.db.ClaimWatchmanStart(context.Background(),
			db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartRestart, StartedAt: e.now().Add(-time.Hour)}, MaxStartsPerDay, e.now().Add(-startWindow))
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
	leaf := e.leaf("next", "todo")
	e.startErr = errors.New("the host is gone")
	e.drive()
	e.wantLeafStarts(leaf)
	e.drive() // within StartRetryAfter: no second try
	e.wantLeafStarts(leaf)
	e.startErr = nil
	e.advance(StartRetryAfter)
	e.drive()
	e.wantLeafStarts(leaf, leaf)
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
// one GitHub has moved past, a session brings the umbrella to an approved
// head. The brief names the repository's default branch.
func TestDrive_UnapprovedUmbrellaStartsUmbrellaSession(t *testing.T) {
	for name, approve := range map[string]func(e *driveEnv){
		"no Approve":             func(*driveEnv) {},
		"moved past the Approve": func(e *driveEnv) { e.approveUmbrella("h0") },
	} {
		t.Run(name, func(t *testing.T) {
			e := newDriveEnv(t)
			e.gh.def = "trunk"
			e.umbrella()
			e.leaf("only", "done")
			approve(e)
			e.drive()
			assert.Nil(t, e.finalItem(), "no final merge on an unapproved tip")
			brief := fmt.Sprintf("Bring the umbrella of #%d to trunk. You are on its branch feature/x: pull it from origin, merge trunk in if needed, run the gate, push feature/x, finish the session.", e.target)
			assert.Equal(t, brief, umbrellaBrief(e.target, "feature/x", "trunk"))
			e.wantStarts(brief)
			// The session lives: nothing more.
			e.advance(driveLookEvery)
			e.drive()
			e.wantStarts(brief)
		})
	}
}

// The final item carries its approving round; a newer round on that
// session before the merge supersedes it (the merge gate re-checks it).
func TestMerge_FinalItemRevalidatesItsRound(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.approveUmbrella("h1")
	e.gh.pr = openPR("h1")
	e.drive()
	it := e.finalItem()
	require.NotNil(t, it)
	require.NotZero(t, it.RoundID)
	e.newRound("h1")
	e.run()
	wantOutcome(t, *e.finalItem(), OutcomeSuperseded)
	assert.Empty(t, e.gh.mergeCalls())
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
// in the queue when it may resume — a push can have remedied its end, or a
// Take back (not new commits) superseded it.
func TestDrive_FinalMergeRequeued(t *testing.T) {
	later := time.Hour
	earlier := -time.Hour // before the target was armed
	for _, c := range []struct {
		name, outcome, head, park, errText string
		decided                            time.Duration // after the fixture clock's now
		requeued                           bool
	}{
		{"deferred to the end", OutcomeDeferredToEnd, "h1", "", "", later, true},
		{"superseded, new approved head", OutcomeSuperseded, "h0", "", "", later, true},
		{"superseded, same head (no loop)", OutcomeSuperseded, "h1", "", "", later, false},
		{"superseded by a Take back, armed again", OutcomeSuperseded, "h1", "", "", earlier, true},
		{"could not be fixed, new head", OutcomeParked, "h0", fixParkPrefix + "CI failed", "", later, true},
		{"CI never reported, new head", OutcomeParked, "h0", reasonNoCI, "", later, true},
		{"could not be fixed, same head", OutcomeParked, "h1", fixParkPrefix + "CI failed", "", later, false},
		{"the owner closed the PR", OutcomeParked, "h0", reasonPRClosed, "", later, false},
		{"merge already called", OutcomeSuperseded, "h0", "", db.WatchmanMergeCallPrefix + "#7 at 2026-12-01T10:00:00Z", later, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newDriveEnv(t)
			e.umbrella()
			e.leaf("only", "done")
			e.approveUmbrella("h1")
			id := e.finalDone(c.outcome, c.head, c.park, c.errText, e.now().Add(c.decided))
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
			assert.NotZero(t, it.RoundID, "the approving round rides along")
			assert.Zero(t, it.Attempts)
			assert.Empty(t, it.ParkReason)
			assert.Equal(t, 2, it.FixRequests, "the branch's fix budget stays")
			var ownerDone sql.NullString
			e.must(e.db.QueryRow(`SELECT owner_done_at FROM watchman_items WHERE id = ?`, id).Scan(&ownerDone))
			assert.False(t, ownerDone.Valid, "owner_done_at reset")
		})
	}
}

// The owner's parks on the umbrella's own round item (no final item yet)
// hold too: nothing is queued or started over them, and a merge already
// called on it is never called again.
func TestDrive_UmbrellaRoundParksAreTheOwners(t *testing.T) {
	for _, c := range []struct {
		name, park, errText, remote string
		start                       bool
	}{
		{"the PR was closed", reasonPRClosed, "", "h2", false},
		{"merge refused", mergeRefusedPrefix + "protected branch", "", "h2", false},
		{"could not be fixed, nobody pushed", fixParkPrefix + "CI failed", "", "h1", false},
		{"merge stuck after the call", reasonMergeStuck, db.WatchmanMergeCallPrefix + "#7 at 2026-12-01T10:00:00Z", "h1", false},
		{"could not be fixed, pushed since", fixParkPrefix + "CI failed", "", "h2", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newDriveEnv(t)
			e.umbrella()
			e.leaf("only", "done")
			id := e.approveUmbrella("h1")
			_, err := e.db.Exec(`UPDATE watchman_items SET outcome = 'parked', park_reason = ?, error = ? WHERE id = ?`, c.park, c.errText, id)
			e.must(err)
			e.setRemote(c.remote)
			e.drive()
			assert.Nil(t, e.finalItem(), "no final merge over the owner's park")
			assert.Empty(t, e.gh.mergeCalls())
			if c.start {
				e.wantStarts(umbrellaBrief(e.target, "feature/x", "main")) // the pushed head needs its Approve
			} else {
				e.wantStarts()
			}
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
	e.finalDone(OutcomeParked, "h1", fixParkPrefix+"CI failed", "", e.now().Add(-time.Minute))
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
// deleted the branch): the PR is read by branch, the final item is settled
// merged with the board moves of a landed umbrella, and the target finishes.
// After "the PR was closed" the read goes on (spaced), so a PR the owner
// reopened and merged finishes the target too.
func TestDrive_OwnerMergedParkedFinalFinishes(t *testing.T) {
	for _, park := range []string{reasonNoCI, reasonPRClosed} {
		t.Run(park, func(t *testing.T) {
			e := newDriveEnv(t)
			_, err := e.db.ReplaceBoardColumns(e.wb, db.BoardColumns{Columns: []db.BoardColumn{
				{Status: "todo", Title: "Backlog"}, {Status: "in_progress", Title: "Code"}, {Status: "in_review", Title: "Review"},
				{Status: "done", Title: columnComplete}, {Status: "done", Title: columnDone},
			}})
			e.must(err)
			e.umbrella()
			leaf := e.leaf("only", "done")
			_, err = e.db.Exec(`UPDATE targets SET board_column_id = (SELECT id FROM workbench_board_columns WHERE title = ?) WHERE id = ?`, columnComplete, leaf)
			e.must(err)
			e.approveUmbrella("h1")
			id := e.finalDone(OutcomeParked, "h1", park, "", e.now().Add(time.Hour))
			e.drive()
			assert.Empty(t, e.finishedEntries(), "still open")
			pr := openPR("h1")
			pr.Number, pr.State, pr.MergedAt = 12, "MERGED", e.now().UTC().Add(2*time.Hour).Format(time.RFC3339)
			e.gh.mu.Lock()
			e.gh.pr = pr
			e.gh.noRemote = true
			e.gh.mu.Unlock()
			e.drive()
			assert.Empty(t, e.finishedEntries(), "reads are spaced")
			e.advance(driveLookEvery)
			e.drive()
			e.wantFinished("PR #12")
			e.wantStarts()
			it := e.finalItem()
			require.Equal(t, id, it.ID)
			wantOutcome(t, *it, OutcomeMerged)
			assert.Equal(t, "PR #12 into main", it.Choice)
			var col string
			e.must(e.db.QueryRow(`SELECT c.title FROM targets t JOIN workbench_board_columns c ON c.id = t.board_column_id WHERE t.id = ?`, leaf).Scan(&col))
			assert.Equal(t, columnDone, col)
		})
	}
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
			assert.NotZero(t, it.RoundID, "the finish keeps the approving round")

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
	leaf := e.leaf("second", "todo")
	e.mergeDone(done, OutcomeMerged, "PR #7 into main") // merged, then the daemon died
	restarted := NewTwin(e.twin.d)
	restarted.Drive(context.Background(), nil)
	restarted.Drive(context.Background(), nil)
	e.wantLeafStarts(leaf)
	again := NewTwin(e.twin.d) // restarted once more
	again.Drive(context.Background(), nil)
	e.wantLeafStarts(leaf)
}

// Two passes at once (a second pass while the first one's start runs):
// one start.
func TestDrive_TwoPassesAtOnceStartOnce(t *testing.T) {
	e := newDriveEnv(t)
	leaf := e.leaf("next", "todo")
	e.leaf("last", "todo") // below the limit: the second pass has a leaf and a place too
	var once sync.Once
	e.onStart = func() { once.Do(e.drive) }
	e.drive()
	e.wantLeafStarts(leaf)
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

// A newer round voids the umbrella's Approve (even on the same head): the
// drive waits for the twin's decision on it, starts an umbrella session for
// changes asked on it, or — the owner reviewing or approving it himself —
// tells him once, never idling silently. The twin's review is seeded as the
// finish gate keys it: on the session's last sent round (the approved one
// while the newer round is open, the newer one once it is sent).
func TestDrive_VoidedApproval(t *testing.T) {
	// review queues the session's review_code item on ref with state,
	// outcome and the round it decided.
	review := func(e *driveEnv, refKind string, ref int64, state, outcome string, round int64) {
		id, _, err := queueItemAt(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, Kind: "review_code", RefKind: refKind, RefID: ref}, e.now())
		e.must(err)
		_, err = e.db.Exec(`UPDATE watchman_items SET state = ?, outcome = ?, round_id = NULLIF(?, 0) WHERE id = ?`, state, outcome, round, id)
		e.must(err)
	}
	sendRound := func(e *driveEnv, round int64, outcome string) {
		_, err := e.db.Exec(`UPDATE review_rounds SET status = 'sent', outcome = ? WHERE id = ?`, outcome, round)
		e.must(err)
	}
	for _, c := range []struct {
		name  string
		set   func(e *driveEnv, approved, round int64)
		start bool
		card  bool
	}{
		{"the owner reviews the newer round", func(*driveEnv, int64, int64) {}, false, true},
		{"the twin decides it", func(e *driveEnv, approved, _ int64) {
			review(e, "round", approved, "deciding", "", 0)
		}, false, false},
		{"the twin asked for changes", func(e *driveEnv, approved, round int64) {
			review(e, "round", approved, "done", OutcomeChanges, round)
			sendRound(e, round, db.ReviewOutcomeChanges)
		}, true, false},
		{"the owner asked for changes", func(e *driveEnv, _, round int64) {
			sendRound(e, round, db.ReviewOutcomeChanges)
		}, true, false},
		{"the owner approved it himself", func(e *driveEnv, _, round int64) {
			sendRound(e, round, db.ReviewOutcomeApproved)
		}, false, true},
		{"a new finish after it is reviewed", func(e *driveEnv, _, round int64) {
			sendRound(e, round, db.ReviewOutcomeApproved)
			review(e, "round", round, "queued", "", 0)
		}, false, false},
		{"the session's first review asked for changes long ago", func(e *driveEnv, _, _ int64) {
			review(e, "session", e.session, "done", OutcomeChanges, 0)
		}, false, true},
		{"the final merge it superseded (same head)", func(e *driveEnv, _, _ int64) {
			e.finalDone(OutcomeSuperseded, "h1", "", "", e.now().Add(time.Hour))
		}, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newDriveEnv(t)
			e.umbrella()
			e.leaf("only", "done")
			e.approveUmbrella("h1")
			var approved int64
			e.must(e.db.QueryRow(`SELECT MIN(id) FROM review_rounds WHERE session_id = ?`, e.session).Scan(&approved))
			round, err := e.db.CreateReviewRound(db.ReviewRound{ProjectID: e.wb, SessionID: sql.NullInt64{Int64: e.session, Valid: true},
				Source: db.ReviewSourceFolder, FolderRoot: "/tmp/acme", BaseSHA: "b1", BaseLabel: "main", TreeSHA: "t1", HeadSHA: "h1",
				PrevRoundID: sql.NullInt64{Int64: approved, Valid: true}})
			e.must(err)
			c.set(e, approved, round)
			e.drive()
			e.advance(driveLookEvery)
			e.drive()
			if it := e.finalItem(); it != nil {
				assert.Equal(t, "done", it.State, "no final merge on a voided Approve")
			}
			assert.Empty(t, e.gh.mergeCalls())
			if c.start {
				e.wantStarts(umbrellaBrief(e.target, "feature/x", "main"))
			} else {
				e.wantStarts()
			}
			card, err := e.db.WatchmanItemByRef("round", -round, "drive")
			require.NoError(t, err)
			if !c.card {
				assert.Nil(t, card)
				return
			}
			require.NotNil(t, card, "one waiting card, not silence")
			assert.Equal(t, OutcomeParked, card.Outcome)
			assert.Equal(t, fmt.Sprintf("the umbrella of #%d waits for the owner's decision on round #%d before it goes into main", e.target, round),
				card.ParkReason)
		})
	}
}

// An umbrella final item that carries no approving round is never merged
// (fail closed: superseded, the drive queues it again on a fresh Approve).
func TestMerge_FinalItemWithoutRoundFailsClosed(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.approveUmbrella("h1")
	e.gh.pr = openPR("h1")
	e.drive()
	it := e.finalItem()
	require.NotNil(t, it)
	_, err := e.db.Exec(`UPDATE watchman_items SET round_id = NULL WHERE id = ?`, it.ID)
	e.must(err)
	e.advance(time.Minute) // superseded after the target was armed: no re-arm resume
	e.run()
	wantOutcome(t, *e.finalItem(), OutcomeSuperseded)
	assert.Empty(t, e.gh.mergeCalls())

	// The next drive pass repairs it: the Approve of the head still holds, so
	// the item is queued again carrying that round, which the merge step
	// checks again before it merges.
	e.drive()
	it = e.finalItem()
	assert.Equal(t, "queued", it.State, "requeued on the valid Approve")
	assert.NotZero(t, it.RoundID, "the approving round attached")
	e.run()
	e.advance(ciDefer)
	e.run()
	wantOutcome(t, *e.finalItem(), OutcomeMerged)
	require.Len(t, e.gh.mergeCalls(), 1)
	assert.Contains(t, e.gh.mergeCalls()[0], "--match-head-commit h1")
}

// The owner's merge of the umbrella PR finishes the target only when it
// covers the umbrella's work: not when a leaf landed on the umbrella after
// it (the umbrella's head moved past the merged head, or — the branch gone —
// a merge of the subtree finished after it).
func TestDrive_OwnerMergeMustCoverCurrentHead(t *testing.T) {
	for _, deleted := range []bool{false, true} {
		t.Run(fmt.Sprintf("branch deleted=%v", deleted), func(t *testing.T) {
			e := newDriveEnv(t)
			e.umbrella()
			e.leaf("first", "done")
			late := e.leaf("late", "done")
			e.approveUmbrella("h1")
			e.finalDone(OutcomeParked, "h1", reasonNoCI, "", e.now().Add(-time.Hour))
			pr := openPR("h1")
			pr.Number, pr.State, pr.MergedAt = 12, "MERGED", e.now().UTC().Add(time.Minute).Format(time.RFC3339)
			e.gh.pr = pr
			if deleted {
				e.gh.noRemote = true
				id := e.mergeDone(late, OutcomeMerged, "task/late into feature/x")
				_, err := e.db.Exec(`UPDATE watchman_items SET decided_at = ? WHERE id = ?`, e.now().UTC().Add(time.Hour).Format(time.RFC3339), id)
				e.must(err)
			} else {
				e.setRemote("h2") // the late leaf landed on the umbrella after the merge
			}
			e.drive()
			assert.Empty(t, e.finishedEntries(), "the merged PR does not cover the umbrella's work")
			assert.Equal(t, OutcomeParked, e.finalItem().Outcome)
		})
	}
}

// The umbrella landed, then a task merge into the umbrella came after: the
// target is not finished on the old landing (the subtree's order decides).
func TestDrive_LaterTaskMergeAfterUmbrellaLanding(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	a := e.leaf("a", "done")
	b := e.leaf("b", "done")
	landed := e.mergeDone(a, OutcomeMerged, "PR #12 into main")
	_, err := e.db.Exec(`UPDATE watchman_items SET question = 'feature/x' WHERE id = ?`, landed)
	e.must(err)
	e.mergeOf(e.session, b, OutcomeMerged, "task/b into feature/x", "task/b")
	landedPR := openPR("h0") // PR #12 merged h0; the umbrella is at h1 since
	landedPR.Number, landedPR.State, landedPR.MergedAt = 12, "MERGED", e.now().UTC().Format(time.RFC3339)
	e.gh.byNumber = map[int]*prRaw{12: landedPR}
	e.drive()
	assert.Empty(t, e.finishedEntries())
	e.wantStarts(umbrellaBrief(e.target, "feature/x", "main")) // the new work needs an approved umbrella head
}

// A settle that cannot land (the target taken back meanwhile) writes no board
// move and no finished entry.
func TestDrive_SettleSkippedWhenTakenBack(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.approveUmbrella("h1")
	e.finalDone(OutcomeParked, "h1", reasonNoCI, "", e.now().Add(time.Hour))
	pr := openPR("h1")
	pr.Number, pr.State, pr.MergedAt = 12, "MERGED", e.now().UTC().Add(2*time.Hour).Format(time.RFC3339)
	e.gh.pr = pr
	e.twin.d.Run = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if strings.HasPrefix(strings.Join(args, " "), "pr list") {
			e.disarmTarget()
		}
		return e.gh.run(ctx, dir, name, args...)
	}
	e.drive()
	assert.Empty(t, e.finishedEntries())
	assert.Equal(t, OutcomeParked, e.finalItem().Outcome)
}

// A merge Watchman called, parked as stuck and then landed on the approved
// head is Watchman's merge (its merge commit), not the owner's.
func TestDrive_MarkedFinalLandedIsWatchmansMerge(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.approveUmbrella("h1")
	e.finalDone(OutcomeParked, "h1", reasonMergeStuck, mergeMark(12, e.now()), e.now().Add(time.Hour))
	pr := openPR("h1")
	pr.Number, pr.State, pr.MergedAt = 12, "MERGED", e.now().UTC().Add(2*time.Hour).Format(time.RFC3339)
	e.gh.pr = pr
	e.drive()
	e.wantFinished("PR #12")
	it := e.finalItem()
	wantOutcome(t, *it, OutcomeMerged)
	assert.Equal(t, "mc1", it.Rationale, "Watchman's own merge commit")
	assert.Empty(t, e.gh.mergeCalls())
}

// A look that reads GitHub fine and stops at the owner's park resets the
// failure count: only failures in a row park the drive.
func TestDrive_ReadFailureCountResetsOnOwnerStop(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	id := e.approveUmbrella("h1")
	_, err := e.db.Exec(`UPDATE watchman_items SET outcome = 'parked', park_reason = ? WHERE id = ?`, reasonPRClosed, id)
	e.must(err)
	look := func(fail bool) {
		e.gh.mu.Lock()
		e.gh.refErr = nil
		if fail {
			e.gh.refErr = errors.New("HTTP 502")
		}
		e.gh.mu.Unlock()
		e.drive()
		e.advance(driveLookEvery)
	}
	look(true)
	look(true)
	look(false) // reads fine, stops at the owner's park
	look(true)
	look(true)
	card, err := e.db.WatchmanItemByRef("target", -e.target, "drive")
	require.NoError(t, err)
	assert.Nil(t, card, "never three failures in a row")
	look(true)
	card, err = e.db.WatchmanItemByRef("target", -e.target, "drive")
	require.NoError(t, err)
	assert.NotNil(t, card)
}

// peerCall seeds another session's merge item on the umbrella feature/x whose
// merge call (PR #7, at e.now()) is not settled: a session bound to leaf
// (done, in Complete when the board has it), its own approved round, the
// item left in state (parked stuck when done; deciding = held by a live
// pass). armed arms that session.
func (e *mergeEnv) peerCall(leaf int64, state string, armed bool) (session, item int64) {
	e.t.Helper()
	_, err := e.db.Exec(`UPDATE targets SET status = 'done',
		board_column_id = (SELECT id FROM workbench_board_columns WHERE title = ?) WHERE id = ?`, columnComplete, leaf)
	e.must(err)
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id, agent_state, agent_state_at, created_at)
		VALUES (?, 'claude', 'Peer', '/tmp/acme', 'uuid2', ?, 'waiting', ?, ?)`, e.wb, leaf, db.AgentStateStamp(e.now()), e.now().UTC().Format(time.RFC3339))
	e.must(err)
	session, _ = res.LastInsertId()
	if armed {
		e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: session, ArmedAt: e.now(), ArmedBy: "cli"}))
	}
	round := e.approvedRound(session, "h1")
	item, ok, err := queueItemAt(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: session, TargetID: leaf, Kind: "merge", RefKind: "round",
		RefID: round, Question: "feature/x"}, e.now())
	e.must(err)
	require.True(e.t, ok)
	_, err = e.db.Exec(`UPDATE watchman_items SET error = ?, approved_head = 'h1' WHERE id = ?`, mergeMark(7, e.now()), item)
	e.must(err)
	switch state {
	case "done":
		_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'parked', park_reason = ? WHERE id = ?`, reasonMergeStuck, item)
	case "deciding":
		_, err = e.db.Exec(`UPDATE watchman_items SET state = 'deciding', lease_until = ? WHERE id = ?`,
			e.now().Add(time.Hour).Format(time.RFC3339), item)
	default:
		_, err = e.db.Exec(`UPDATE watchman_items SET state = ? WHERE id = ?`, state, item)
	}
	e.must(err)
	return session, item
}

// prState sets the state of the PR every read answers (MERGED/CLOSED end it
// a minute from now).
func (e *mergeEnv) prState(state string) {
	e.gh.mu.Lock()
	defer e.gh.mu.Unlock()
	e.gh.pr.State = state
	switch state {
	case "MERGED":
		e.gh.pr.MergedAt = e.now().Add(time.Minute).Format(time.RFC3339)
	case "CLOSED":
		e.gh.pr.ClosedAt = e.now().Add(time.Minute).Format(time.RFC3339)
	}
}

// A round item on the umbrella itself never calls a second merge while
// another umbrella item's merge call is unsettled: that PR is reconciled by
// its number first — settled merged, Watchman's, with that item's own board
// moves (its session's leaf to Done) in the same write — then this item
// finds the work merged.
func TestMerge_UmbrellaRoundWaitsForAnotherItemsMergeCall(t *testing.T) {
	e := newMergeEnv(t)
	e.board()
	_, _, other := e.umbrellaSession()
	_, prev := e.peerCall(other, "done", true)
	e.run()
	e.wantQueued(e.itemID, ciDefer)
	e.wantNoMerge()
	assert.Equal(t, columnComplete, e.targetColumn(other), "nothing moves before the PR's fate is known")
	e.prState("MERGED")
	e.advance(ciDefer)
	e.run()
	settled := e.item(prev)
	wantOutcome(t, settled, OutcomeMerged)
	assert.Equal(t, "mc1", settled.Rationale)
	assert.Equal(t, "PR #7 into main", settled.Choice)
	assert.Equal(t, columnComplete, e.targetColumn(other), "the peer's PR is not known to cover the Complete leaves")
	e.advance(ciDefer)
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeMerged)
	e.wantNoMerge()
	assert.Equal(t, columnDone, e.targetColumn(other), "the umbrella's own landing moves them")
}

// A peer settled merged moves the leaves its own PR covers — its session's
// leaves still in progress or in review on the branch — in the same write,
// using this item's place (no read in the peer's saved folder), and nothing
// else: another Complete leaf of the umbrella stays.
func TestMerge_PeerSettleMovesOnlyItsOwnLeaves(t *testing.T) {
	e := newMergeEnv(t)
	e.board()
	_, _, other := e.umbrellaSession()
	_, prev := e.peerCall(other, "done", true)
	_, err := e.db.Exec(`UPDATE targets SET status = 'in_review', board_column_id = NULL WHERE id = ?`, other)
	e.must(err)
	bystander := db.SeedTestWorkbenchTarget(e.t, e.db, e.wb, sql.NullInt64{Int64: e.target, Valid: true}, "bystander")
	_, err = e.db.Exec(`UPDATE targets SET status = 'done', board_column_id = (SELECT id FROM workbench_board_columns WHERE title = ?) WHERE id = ?`,
		columnComplete, bystander)
	e.must(err)
	e.prState("MERGED")
	var calls []string
	run := e.twin.d.Run
	e.twin.d.Run = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		calls = append(calls, dir+" "+strings.Join(args, " "))
		return run(ctx, dir, name, args...)
	}
	pr, err := ReadPRNumber(context.Background(), e.twin.d.Run, "/work/acme", 7)
	e.must(err)
	calls = nil
	p := mergePlace{dir: "/work/acme", branch: "feature/x", def: "main", umbrella: "feature/x", umbrellaTarget: e.target}
	e.must(e.twin.settleOtherMerged(context.Background(), p, e.full(prev), pr, e.now()))
	wantOutcome(t, e.item(prev), OutcomeMerged)
	assert.Equal(t, "done", e.targetStatus(other))
	assert.Equal(t, columnDone, e.targetColumn(other), "its own leaf lands with its PR")
	assert.Equal(t, columnComplete, e.targetColumn(bystander), "another leaf is not known to be covered")
	for _, c := range calls {
		assert.True(t, strings.HasPrefix(c, "/work/acme "), "read only in this item's checkout: %q", c)
	}
}

// A peer item taken back (never leased again) with an unsettled merge call
// does not block forever: its PR is read by number, never merged — MERGED →
// it is settled (no board move for a session no longer armed); still OPEN →
// this item waits, then parks once as stuck.
func TestMerge_UnarmedPeerCallIsReadByNumber(t *testing.T) {
	t.Run("merged", func(t *testing.T) {
		e := newMergeEnv(t)
		e.board()
		_, _, other := e.umbrellaSession()
		_, prev := e.peerCall(other, "queued", false)
		e.prState("MERGED")
		e.run()
		settled := e.item(prev)
		wantOutcome(t, settled, OutcomeMerged)
		assert.Equal(t, columnComplete, e.targetColumn(other), "no board move for a session taken back")
		e.advance(ciDefer)
		e.run()
		wantOutcome(t, e.item(e.itemID), OutcomeMerged)
		e.wantNoMerge()
	})
	t.Run("still open", func(t *testing.T) {
		e := newMergeEnv(t)
		_, _, other := e.umbrellaSession()
		_, prev := e.peerCall(other, "queued", false)
		e.run()
		e.wantQueued(e.itemID, ciDefer)
		e.advance(mergeWaitMax)
		e.run()
		it := e.item(e.itemID)
		wantOutcome(t, it, OutcomeParked)
		assert.Equal(t, reasonMergeStuck, it.ParkReason)
		assert.Equal(t, "queued", e.item(prev).State, "the peer is left as it was")
		e.wantNoMerge()
	})
	t.Run("armed peer held by a live pass", func(t *testing.T) {
		e := newMergeEnv(t)
		_, _, other := e.umbrellaSession()
		_, prev := e.peerCall(other, "deciding", true)
		e.prState("MERGED")
		e.run()
		e.wantQueued(e.itemID, ciDefer)
		assert.Equal(t, "deciding", e.item(prev).State, "it records its own fate")
		assert.Zero(t, e.gh.called("gh pr view 7"))
		e.wantNoMerge()
	})
}

// A peer's merge call whose PR was closed is settled parked on the close, so
// it no longer holds the umbrella: this item goes on with the branch's PR —
// a new one is merged, the closed one never.
func TestMerge_ClosedPeerCallFreesTheBranch(t *testing.T) {
	for _, reopened := range []bool{false, true} {
		t.Run(fmt.Sprintf("new PR=%v", reopened), func(t *testing.T) {
			e := newMergeEnv(t)
			_, _, other := e.umbrellaSession()
			_, prev := e.peerCall(other, "done", true)
			closed := *e.gh.pr
			closed.State, closed.ClosedAt = "CLOSED", e.now().Add(-time.Minute).Format(time.RFC3339)
			e.gh.byNumber = map[int]*prRaw{7: &closed}
			if reopened {
				fresh := openPR("h1")
				fresh.Number = 9
				e.gh.pr = fresh
			} else {
				e.gh.pr = &closed
			}
			e.run()
			old := e.item(prev)
			wantOutcome(t, old, OutcomeParked)
			assert.Equal(t, reasonPRClosed, old.ParkReason)
			assert.True(t, isMergeMark(old.Error), "the mark stays (WATCHMAN-03)")
			calls, err := e.db.WatchmanUnsettledMergeCalls(context.Background(), e.itemID)
			require.NoError(t, err)
			assert.Empty(t, calls)
			for range 3 {
				e.advance(ciDefer)
				e.run()
			}
			if !reopened {
				it := e.item(e.itemID)
				wantOutcome(t, it, OutcomeParked)
				assert.Equal(t, reasonPRClosed, it.ParkReason)
				e.wantNoMerge()
				return
			}
			wantOutcome(t, e.item(e.itemID), OutcomeMerged)
			for _, c := range e.gh.mergeCalls() {
				assert.NotContains(t, c, "merge 7 ")
			}
			require.Len(t, e.gh.mergeCalls(), 1)
			assert.Contains(t, e.gh.mergeCalls()[0], "merge 9")
		})
	}
}

// landedBoard gives the drive env a board with Complete and Done and puts a
// done leaf in Complete; it returns the leaf.
func (e *driveEnv) landedBoard() int64 {
	e.t.Helper()
	_, err := e.db.ReplaceBoardColumns(e.wb, db.BoardColumns{Columns: []db.BoardColumn{
		{Status: "todo", Title: "Backlog"}, {Status: "in_progress", Title: "Code"}, {Status: "in_review", Title: "Review"},
		{Status: "done", Title: columnComplete}, {Status: "done", Title: columnDone},
	}})
	e.must(err)
	leaf := e.leaf("only", "done")
	_, err = e.db.Exec(`UPDATE targets SET board_column_id = (SELECT id FROM workbench_board_columns WHERE title = ?) WHERE id = ?`, columnComplete, leaf)
	e.must(err)
	return leaf
}

func (e *driveEnv) columnOf(id int64) string {
	e.t.Helper()
	var col string
	e.must(e.db.QueryRow(`SELECT c.title FROM targets t JOIN workbench_board_columns c ON c.id = t.board_column_id WHERE t.id = ?`, id).Scan(&col))
	return col
}

// An umbrella item that already landed in the default branch finishes the
// target even when a merge item of the subtree finished after it (one that
// did not merge, or merged into the umbrella with nothing new on it), or the
// umbrella was deleted on merge: the remaining Complete leaves go to Done,
// the landed item is left as it is (never settled twice), and no card is
// parked. Work merged onto the umbrella after it still keeps the target
// open.
func TestDrive_LandedUmbrellaFinishesDespiteLaterItems(t *testing.T) {
	for _, c := range []struct {
		name          string
		later, choice string
		deleted       bool
		remote        string
		finished      bool
		mergedHead    string // the head PR #7 merged ("" = h1, its approved head)
	}{
		{"a leaf item superseded after it", OutcomeSuperseded, "", false, "h1", true, ""},
		{"a leaf item merged after it, nothing new on the umbrella", OutcomeMerged, "task/b into feature/x", false, "h1", true, ""},
		{"branch deleted on merge, a leaf item ended after it", OutcomeSuperseded, "", true, "", true, ""},
		{"work merged onto the umbrella after it", OutcomeMerged, "task/b into feature/x", false, "h2", false, ""},
		{"the PR merged a newer head than approved, nothing new after", OutcomeMerged, "task/b into feature/x", false, "h2", true, "h2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newDriveEnv(t)
			e.umbrella()
			leaf := e.landedBoard()
			b := e.leaf("b", "done")
			e.approveUmbrella("h1")
			final := e.finalDone(OutcomeMerged, "h1", "", mergeMark(7, e.now()), e.now().Add(time.Hour))
			_, err := e.db.Exec(`UPDATE watchman_items SET choice = 'PR #7 into main', rationale = 'mc1' WHERE id = ?`, final)
			e.must(err)
			merged := c.mergedHead
			if merged == "" {
				merged = "h1"
			}
			landedPR := openPR(merged) // what PR #7 merged
			landedPR.State, landedPR.MergedAt = "MERGED", e.now().UTC().Format(time.RFC3339)
			e.gh.byNumber = map[int]*prRaw{7: landedPR}
			late := e.mergeOf(e.session, b, c.later, c.choice, "task/b")
			_, err = e.db.Exec(`UPDATE watchman_items SET decided_at = ? WHERE id = ?`, e.now().UTC().Add(2*time.Hour).Format(time.RFC3339), late)
			e.must(err)
			e.gh.mu.Lock()
			e.gh.noRemote = c.deleted
			e.gh.mu.Unlock()
			if c.remote != "" {
				e.setRemote(c.remote)
			}
			for range driveMaxFailures + 1 {
				e.drive()
				e.advance(driveLookEvery)
			}
			card, err := e.db.WatchmanItemByRef("target", -e.target, "drive")
			require.NoError(t, err)
			assert.Nil(t, card, "no read-failure card")
			if !c.finished {
				assert.Empty(t, e.finishedEntries())
				assert.Equal(t, columnComplete, e.columnOf(leaf))
				return
			}
			e.wantFinished("PR #7")
			e.wantStarts()
			assert.Equal(t, columnDone, e.columnOf(leaf), "the remaining Complete leaves land in Done")
			it := e.finalItem()
			wantOutcome(t, *it, OutcomeMerged)
			assert.Equal(t, "PR #7 into main", it.Choice)
			assert.Equal(t, "mc1", it.Rationale, "the landed item is not settled again")
			assert.Empty(t, e.gh.mergeCalls())
		})
	}
}

// The finished shortcut takes only this target's own final item: a child
// target's final merge that landed last does not finish the parent.
func TestDrive_ChildFinalItemDoesNotFinishTheParent(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	child := e.leaf("child", "done")
	e.leafUnder(child, "grandchild", "done")
	id, ok, err := queueItemAt(e.db, db.WatchmanItem{WorkbenchID: e.wb, TargetID: child, Kind: "merge", RefKind: "target", RefID: child,
		Question: "feature/c"}, e.now())
	e.must(err)
	require.True(t, ok)
	_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'merged', choice = 'PR #5 into feature/x', decided_at = ? WHERE id = ?`,
		e.now().Format(time.RFC3339), id)
	e.must(err)
	e.drive()
	assert.Empty(t, e.finishedEntries(), "the parent's umbrella has not landed")
	e.wantStarts(umbrellaBrief(e.target, "feature/x", "main"))
}

// The owner closed the umbrella's PR and deleted its branch: his park is
// honoured — no read-failure card, no start, nothing queued.
func TestDrive_OwnerClosedAndDeletedIsHisPark(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.approveUmbrella("h1")
	e.finalDone(OutcomeParked, "h1", reasonPRClosed, "", e.now().Add(time.Hour))
	pr := openPR("h1")
	pr.State, pr.ClosedAt = "CLOSED", e.now().UTC().Add(2*time.Hour).Format(time.RFC3339)
	e.gh.mu.Lock()
	e.gh.pr, e.gh.noRemote = pr, true
	e.gh.mu.Unlock()
	for range driveMaxFailures + 1 {
		e.drive()
		e.advance(driveLookEvery)
	}
	card, err := e.db.WatchmanItemByRef("target", -e.target, "drive")
	require.NoError(t, err)
	assert.Nil(t, card, "the owner's park, not a read failure")
	e.wantStarts()
	assert.Equal(t, OutcomeParked, e.finalItem().Outcome)
	assert.Empty(t, e.finishedEntries())
}

// Newer work on the umbrella branch itself after its landing — a later round
// of it approved on a newer head and deferred — keeps the target open: the
// umbrella's head is no longer the head the landed PR merged.
func TestDrive_NewerUmbrellaRoundAfterLandingKeepsItOpen(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.landedBoard()
	e.approveUmbrella("h1")
	final := e.finalDone(OutcomeMerged, "h1", "", mergeMark(7, e.now()), e.now().Add(time.Hour))
	_, err := e.db.Exec(`UPDATE watchman_items SET choice = 'PR #7 into main' WHERE id = ?`, final)
	e.must(err)
	landedPR := openPR("h1")
	landedPR.State, landedPR.MergedAt = "MERGED", e.now().UTC().Format(time.RFC3339)
	e.gh.byNumber = map[int]*prRaw{7: landedPR}
	later := e.mergeRef(e.session, e.target, 4242, OutcomeDeferredToEnd, "", "feature/x")
	_, err = e.db.Exec(`UPDATE watchman_items SET approved_head = 'h2', decided_at = ? WHERE id = ?`,
		e.now().UTC().Add(2*time.Hour).Format(time.RFC3339), later)
	e.must(err)
	e.setRemote("h2")
	e.drive()
	assert.Empty(t, e.finishedEntries(), "h2 is not in main")
}

// A PR whose merge call was settled on its close is never merged by another
// item, even reopened under the same number: only a new PR frees the branch.
func TestMerge_ReopenedClosedPRIsNeverMerged(t *testing.T) {
	e := newMergeEnv(t)
	_, _, other := e.umbrellaSession()
	_, prev := e.peerCall(other, "done", true)
	_, err := e.db.Exec(`UPDATE watchman_items SET park_reason = ? WHERE id = ?`, reasonPRClosed, prev)
	e.must(err)
	// gh.pr is #7 OPEN on h1 again: the owner reopened it.
	for range 3 {
		e.run()
		e.advance(ciDefer)
	}
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeParked)
	assert.Equal(t, reasonPRClosed, it.ParkReason)
	e.wantNoMerge()
}

// The umbrella landed on h1 (PR #7) and newer work on it was approved at h2:
// the drive queues a new final item for h2 and the merge step merges h2's PR,
// never calling a merge on h1's PR again (B3: no silent stall on a kept item).
func TestDrive_NewerApprovedHeadAfterLandingMergesIt(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.approveUmbrella("h1")
	landed := e.finalDone(OutcomeMerged, "h1", "", mergeMark(7, e.now()), e.now().Add(time.Hour))
	_, err := e.db.Exec(`UPDATE watchman_items SET choice = 'PR #7 into main' WHERE id = ?`, landed)
	e.must(err)
	landedPR := openPR("h1")
	landedPR.State, landedPR.MergedAt = "MERGED", e.now().Add(time.Hour).Format(time.RFC3339)
	e.gh.byNumber = map[int]*prRaw{7: landedPR}
	later := e.approveUmbrella("h2")
	_, err = e.db.Exec(`UPDATE watchman_items SET decided_at = ? WHERE id = ?`, e.now().Add(2*time.Hour).Format(time.RFC3339), later)
	e.must(err)
	e.setRemote("h2")
	next := openPR("h2")
	next.Number, next.URL = 8, "https://github.com/acme/app/pull/8"
	e.gh.pr = next

	e.drive()
	it := e.finalItem()
	require.NotNil(t, it)
	assert.NotEqual(t, landed, it.ID, "a new final item, the landed one kept as history")
	assert.Equal(t, "queued", it.State)
	assert.Equal(t, "h2", it.ApprovedHead)
	hist, err := e.db.WatchmanItemByRef("target", -landed, "merge")
	e.must(err)
	require.NotNil(t, hist)
	wantOutcome(t, *hist, OutcomeMerged)

	e.run()
	it = e.finalItem()
	wantOutcome(t, *it, OutcomeMerged)
	assert.Equal(t, "PR #8 into main", it.Choice)
	calls := e.gh.mergeCalls()
	require.Len(t, calls, 1)
	assert.Contains(t, calls[0], "gh pr merge 8")
	assert.Contains(t, calls[0], "--match-head-commit h2")
}

// A final item that merged its PR into another base than the default branch
// (retargeted by hand) never finishes the target (P1-5); into the default
// branch it does.
func TestDrive_FinalMergedElsewhereDoesNotFinish(t *testing.T) {
	for base, finished := range map[string]bool{"release": false, "main": true} {
		t.Run(base, func(t *testing.T) {
			e := newDriveEnv(t)
			e.umbrella()
			e.leaf("only", "done")
			e.approveUmbrella("h1")
			final := e.finalDone(OutcomeMerged, "h1", "", mergeMark(7, e.now()), e.now().Add(time.Hour))
			_, err := e.db.Exec(`UPDATE watchman_items SET choice = ? WHERE id = ?`, "PR #7 into "+base, final)
			e.must(err)
			e.drive()
			if finished {
				e.wantFinished("PR #7")
			} else {
				assert.Empty(t, e.finishedEntries())
			}
		})
	}
}

// The umbrella's final PR merged by the owner into another base than the
// default branch parks the final item on its first pass (no silent "merged",
// so no requeue on the same head): the next drive pass queues nothing and
// the merge step never reads that PR again.
func TestDrive_FinalPRMergedIntoAnotherBaseParksOnce(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.approveUmbrella("h1")
	pr := openPR("h1")
	pr.State, pr.BaseRef, pr.MergedAt = "MERGED", "release", e.now().UTC().Format(time.RFC3339)
	e.gh.mu.Lock()
	e.gh.pr = pr
	e.gh.mu.Unlock()
	e.drive()
	require.NotNil(t, e.finalItem())
	require.Equal(t, 1, e.run(), "one merge pass")
	it := e.finalItem()
	wantOutcome(t, *it, OutcomeParked)
	assert.Equal(t, mergedElsewhereReason("release", "main"), it.ParkReason)
	assert.Empty(t, e.gh.mergeCalls())

	for range 3 {
		e.advance(driveLookEvery)
		e.drive()
		assert.Zero(t, e.run(), "nothing queued again")
	}
	again := e.finalItem()
	assert.Equal(t, it.ID, again.ID)
	wantOutcome(t, *again, OutcomeParked)
	assert.Empty(t, e.finishedEntries(), "not in the default branch")
}

// --- silent spots (spec 2026-12-02-watchman-autofinish-tails §6b, §6d) ----

// driveCard is the target's place card (nil = none).
func (e *driveEnv) driveCard() *db.WatchmanItem {
	e.t.Helper()
	card, err := e.db.WatchmanItemByRef("session", -e.target, "drive")
	e.must(err)
	return card
}

// setMakeErr makes every worktree add fail with err (nil = succeed).
func (e *driveEnv) setMakeErr(err error) {
	e.gh.mu.Lock()
	defer e.gh.mu.Unlock()
	e.gh.makeErr = err
}

// placeFailCard is the drive card of an umbrella session place whose
// worktree add fails with "disk full".
const placeFailCard = "Watchman could not make a place for feature/x: making a worktree on feature/x: disk full"

// An umbrella session whose place cannot be made is tried on every look; the
// driveMaxFailures-th failure in a row parks the drive once with the place
// card, and nothing starts.
func TestDrive_PlaceFailureCardsAfterMaxFailures(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.setMakeErr(errors.New("disk full"))
	for i := 1; i < driveMaxFailures; i++ {
		e.drive()
		require.Nil(t, e.driveCard(), "no card after %d failures", i)
		e.advance(driveLookEvery)
	}
	e.drive()
	card := e.driveCard()
	require.NotNil(t, card, "parked for the owner")
	assert.Equal(t, OutcomeParked, card.Outcome)
	assert.Equal(t, placeFailCard, card.ParkReason)
	e.advance(driveLookEvery)
	e.drive()
	var n int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE kind = 'drive' AND ref_kind = 'session' AND ref_id = ?`, -e.target).Scan(&n))
	assert.Equal(t, 1, n, "one card")
	e.wantStarts()
}

// A place made resets the count: failures before it do not add up with the
// ones after it.
func TestDrive_PlaceSuccessResetsFailures(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.setMakeErr(errors.New("disk full"))
	for i := 1; i < driveMaxFailures; i++ {
		e.drive()
		e.advance(driveLookEvery)
	}
	e.setMakeErr(nil)
	e.drive()
	require.Len(t, e.starts(), 1, "the place is made and the session starts")
	var started int64
	e.must(e.db.QueryRow(`SELECT MAX(id) FROM terminal_sessions`).Scan(&started))
	e.finishSession(started)
	e.setMakeErr(errors.New("disk full"))
	for i := 1; i < driveMaxFailures; i++ {
		e.advance(driveLookEvery)
		e.drive()
		require.Nil(t, e.driveCard(), "no card after %d failures since the place was made", i)
	}
	e.advance(driveLookEvery)
	e.drive()
	require.NotNil(t, e.driveCard())
	assert.Equal(t, placeFailCard, e.driveCard().ParkReason)
}

// A target taken back gets no place card (WATCHMAN-04's "no drive" row).
func TestDrive_PlaceFailureUnarmedNoCard(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.setMakeErr(errors.New("disk full"))
	e.disarmTarget()
	for i := 0; i <= driveMaxFailures; i++ {
		e.drive()
		e.advance(driveLookEvery)
	}
	assert.Nil(t, e.driveCard())
	assert.Empty(t, e.gh.madeFor())
}

// moveTarget moves the target to a new workbench folder through
// update_target's write, and returns the folder.
func (e *driveEnv) moveTarget() int64 {
	e.t.Helper()
	res, err := e.db.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name) VALUES (?, '/tmp/other', 1, 'owner', 'other')`, e.wb)
	e.must(err)
	folder, _ := res.LastInsertId()
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		return e.db.SetTargetFolderTx(tx, e.target, sql.NullInt64{Int64: folder, Valid: true})
	}))
	return folder
}

// A final item queued before its target moved to another folder is never
// merged in the old folder's repository: superseded, and the next drive
// queues it again for the new folder once an Approve is there (§6d).
func TestMerge_FolderDriftSupersedesUnmarked(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	round := e.approveUmbrella("h1")
	e.gh.pr = openPR("h1")
	e.drive()
	it := e.finalItem()
	require.NotNil(t, it)
	require.Zero(t, it.WorkbenchFolderID, "queued for the home folder")

	folder := e.moveTarget()
	e.run()
	got := e.finalItem()
	wantOutcome(t, *got, OutcomeSuperseded)
	assert.Equal(t, rationaleFolderMoved, got.Rationale)
	assert.Empty(t, e.gh.mergeCalls())

	// The umbrella's Approve made in the new folder: its round item is moved
	// there by hand, as if its session worked in that folder (a round item
	// takes its session's folder when it is queued).
	_, err := e.db.Exec(`UPDATE watchman_items SET workbench_folder_id = ? WHERE id = ?`, folder, round)
	e.must(err)
	e.advance(driveLookEvery)
	e.drive()
	got = e.finalItem()
	assert.Equal(t, "queued", got.State, "queued again")
	assert.Equal(t, folder, got.WorkbenchFolderID, "for the new folder")
}

// Moved after Watchman called merge: parked for the owner, never merged
// again from either folder (§6d).
func TestMerge_FolderDriftMarkedParks(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.approveUmbrella("h1")
	e.gh.pr = openPR("h1")
	e.drive()
	it := e.finalItem()
	require.NotNil(t, it)
	_, err := e.db.Exec(`UPDATE watchman_items SET error = ? WHERE id = ?`, mergeMark(7, e.now()), it.ID)
	e.must(err)
	e.moveTarget()
	e.run()
	got := e.finalItem()
	wantOutcome(t, *got, OutcomeParked)
	assert.Equal(t, "the target moved to another folder after the merge call", got.ParkReason)
	assert.Empty(t, e.gh.mergeCalls())
}

// The home folder stored as NULL and the same folder named by its id are
// one folder: no drift.
func TestMerge_FolderHomeByIDIsNoDrift(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.approveUmbrella("h1")
	e.gh.pr = openPR("h1")
	e.drive()
	require.NotNil(t, e.finalItem())
	home, err := e.db.HomeFolderID(context.Background(), e.wb)
	e.must(err)
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		return e.db.SetTargetFolderTx(tx, e.target, sql.NullInt64{Int64: home, Valid: true})
	}))
	e.run()
	wantOutcome(t, *e.finalItem(), OutcomeMerged)
}

// An earlier read-failure card does not silence the place card: each has its
// own once-per-target key.
func TestDrive_PlaceCardAfterReadCard(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	_, err := e.db.ParkWatchmanDriveCard(context.Background(), e.wb, e.target, "Watchman could not read the umbrella", e.now())
	e.must(err)
	e.setMakeErr(errors.New("disk full"))
	for i := 0; i <= driveMaxFailures; i++ {
		e.drive()
		e.advance(driveLookEvery)
	}
	card := e.driveCard()
	require.NotNil(t, card)
	assert.Equal(t, placeFailCard, card.ParkReason)
	read, err := e.db.WatchmanItemByRef("target", -e.target, "drive")
	e.must(err)
	require.NotNil(t, read)
	assert.Equal(t, "Watchman could not read the umbrella", read.ParkReason)
}

// A marked final item whose target moved parks even when its approving
// round went stale meanwhile (never a silent supersede of a called merge).
func TestMerge_FolderDriftMarkedStaleRoundParks(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.approveUmbrella("h1")
	e.gh.pr = openPR("h1")
	e.drive()
	it := e.finalItem()
	require.NotNil(t, it)
	_, err := e.db.Exec(`UPDATE watchman_items SET error = ? WHERE id = ?`, mergeMark(7, e.now()), it.ID)
	e.must(err)
	e.newRound("h1")
	e.moveTarget()
	e.run()
	got := e.finalItem()
	wantOutcome(t, *got, OutcomeParked)
	assert.Equal(t, reasonFolderMoved, got.ParkReason)
}

// The target moves while gh pr merge is in flight: the item is parked with
// its mark, and no leaf is moved (the leaves read now are the new folder's).
func TestMerge_FolderMovedDuringMergeParksNoMoves(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	leaf := e.leaf("only", "done")
	e.approveUmbrella("h1")
	e.gh.pr = openPR("h1")
	e.drive()
	require.NotNil(t, e.finalItem())
	var before sql.NullInt64
	e.must(e.db.QueryRow(`SELECT board_column_id FROM targets WHERE id = ?`, leaf).Scan(&before))
	e.gh.onMerge = func() { e.moveTarget() }
	e.run()
	got := e.finalItem()
	wantOutcome(t, *got, OutcomeParked)
	assert.Equal(t, reasonFolderMoved, got.ParkReason)
	assert.True(t, strings.HasPrefix(got.Error, db.WatchmanMergeCallPrefix), "the mark is kept: error %q", got.Error)
	var after sql.NullInt64
	e.must(e.db.QueryRow(`SELECT board_column_id FROM targets WHERE id = ?`, leaf).Scan(&after))
	assert.Equal(t, before, after, "no leaf moved")
	assert.Empty(t, e.finishedEntries())
}

// Found merged by someone else after the target moved (Watchman never called
// the merge): superseded, not parked, so an Approve in the new folder can
// queue it again; no leaf moved.
func TestMerge_FolderMovedOwnerMergedSupersedes(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.approveUmbrella("h1")
	e.gh.pr = openPR("h1")
	e.drive()
	require.NotNil(t, e.finalItem())
	e.gh.pr.State = "MERGED"
	var once sync.Once
	e.gh.onList = func() { once.Do(func() { e.moveTarget() }) }
	e.run()
	got := e.finalItem()
	wantOutcome(t, *got, OutcomeSuperseded)
	assert.Equal(t, rationaleFolderMoved, got.Rationale)
	assert.Empty(t, got.ParkReason)
	assert.Empty(t, e.gh.mergeCalls())
	assert.Empty(t, e.finishedEntries())
}

// The target moves after mergeOwed's drift check passed and before the
// place is read (#2568 X2): the place comes from the item's pinned folder,
// so not one gh or git call runs in the new folder's repository on the old
// folder's approval.
func TestMerge_FolderMovedAfterOwedCheckStaysInThePinnedFolder(t *testing.T) {
	e := newDriveEnv(t)
	e.umbrella()
	e.leaf("only", "done")
	e.approveUmbrella("h1")
	e.gh.pr = openPR("h1")
	e.drive()
	require.NotNil(t, e.finalItem())
	var dirsMu sync.Mutex
	var dirs []string
	e.twin.d.Run = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		dirsMu.Lock()
		dirs = append(dirs, dir)
		dirsMu.Unlock()
		return e.gh.run(ctx, dir, name, args...)
	}
	moved := false
	beforeRoundOwed = func() {
		if !moved {
			moved = true
			e.moveTarget()
		}
	}
	t.Cleanup(func() { beforeRoundOwed = func() {} })
	e.run()
	require.True(t, moved, "the hook ran")
	dirsMu.Lock()
	defer dirsMu.Unlock()
	require.NotEmpty(t, dirs)
	for _, d := range dirs {
		assert.NotEqual(t, "/tmp/other", d, "a call ran in the new folder's repository")
	}
}

// The owner starts a session on a leaf after the drive claimed its start and
// before the start's row: his was there first, so the drive's is not made. It
// is no failed start and leaves no claim, and the next pass goes on with the
// next leaf.
func TestDrive_OwnersSessionBetweenTheClaimAndTheRow(t *testing.T) {
	e := newDriveEnv(t)
	first, second := e.leaf("one", "todo"), e.leaf("two", "todo")
	var owners int64
	e.twin.d.StartSession = func(ctx context.Context, _, target int64, _ string) (int64, error) {
		if target == first {
			owners = e.newSession(first)
		}
		// sessionstart writes the row and the link in one transaction: a
		// refused link leaves no row.
		id := e.newSession(target)
		if err := e.db.WithTx(func(tx *sql.Tx) error { return db.LinkWatchmanStartTx(ctx, tx, id) }); err != nil {
			_, derr := e.db.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, id)
			e.must(derr)
			return 0, err
		}
		return id, nil
	}
	on := func(target int64) (ids []int64) {
		t.Helper()
		rows, err := e.db.Query(`SELECT id FROM terminal_sessions WHERE target_id = ? AND finished_at IS NULL`, target)
		e.must(err)
		defer rows.Close()
		for rows.Next() {
			var id int64
			e.must(rows.Scan(&id))
			ids = append(ids, id)
		}
		e.must(rows.Err())
		return ids
	}
	e.drive()
	assert.Equal(t, []int64{owners}, on(first))
	n, err := e.db.CountWatchmanStartsUnder(e.target, e.now().Add(-startWindow))
	e.must(err)
	assert.Zero(t, n)
	e.drive()
	assert.Equal(t, []int64{owners}, on(first))
	assert.Len(t, on(second), 1)
}
