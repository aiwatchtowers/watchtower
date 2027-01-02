package daemon

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/ownerlines"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
)

// fakeTwin counts the worker's passes.
type fakeTwin struct {
	runs, held, stalls, starts, drives atomic.Int32
	prs, lines, blocks, settles        atomic.Int32
	planHolds                          atomic.Int32
	closes, closedAfterDrive           atomic.Int32
	closeErr                           error
	heldFirst                          atomic.Int32 // the drives given what the holds' pass right before checked
	waited                             atomic.Bool
	gen                                atomic.Value // the routing generation the last pass saw
}

type routingGenKey struct{}

func (f *fakeTwin) RunOnce(ctx context.Context) int {
	f.runs.Add(1)
	if g, ok := ctx.Value(routingGenKey{}).(int32); ok {
		f.gen.Store(g)
	}
	return 0
}
func (f *fakeTwin) Wait()                       { f.waited.Store(true) }
func (f *fakeTwin) RetryHeld(context.Context)   { f.held.Add(1) }
func (f *fakeTwin) CheckStalls(context.Context) { f.stalls.Add(1) }
func (f *fakeTwin) RelevancePass(context.Context) {
	f.starts.Add(1)
}
func (f *fakeTwin) HoldPlanTasks(context.Context) map[int64]string {
	return map[int64]string{1: strconv.Itoa(int(f.planHolds.Add(1)))}
}
func (f *fakeTwin) Drive(_ context.Context, checked map[int64]string) {
	if checked[1] == strconv.Itoa(int(f.drives.Add(1))) {
		f.heldFirst.Add(1)
	}
}
func (f *fakeTwin) ReadGuardPRs(context.Context) { f.prs.Add(1) }
func (f *fakeTwin) DeliverLines(context.Context) { f.lines.Add(1) }
func (f *fakeTwin) CheckBlocks(context.Context)  { f.blocks.Add(1) }
func (f *fakeTwin) SettleCloses(context.Context) { f.settles.Add(1) }
func (f *fakeTwin) CloseMerged(context.Context) (int, error) {
	if f.closes.Add(1) == f.drives.Load() {
		f.closedAfterDrive.Add(1)
	}
	return 0, f.closeErr
}

// The close of merged sessions is the last step of an allowed pass, right
// after the drive; paused background AI closes nothing, and a failed one is
// logged by its type alone and leaves the next pass alone.
func TestWatchmanTwinPhase_ClosesMergedAfterTheDrive(t *testing.T) {
	d, _, logged := newBackfillDaemon(t)
	twin := &fakeTwin{closeErr: errors.New("secret text")}
	d.watchmanTwin = twin
	d.SetConsent(newFakeConsent(consentPausedByOwner).read)
	d.phaseWatchmanTwin(context.Background())
	require.Zero(t, twin.closes.Load())
	d.SetConsent(newFakeConsent(consentAllowed).read)
	d.phaseWatchmanTwin(context.Background())
	d.phaseWatchmanTwin(context.Background())
	require.Equal(t, int32(2), twin.closedAfterDrive.Load())
	require.Contains(t, logged.String(), "closing merged sessions")
	require.NotContains(t, logged.String(), "secret")
}

// The pull requests of the owner's stopped merges are read, the lines his
// buttons left typed and the blocked tasks checked, on every pass and on the
// tick, background AI paused or not: no model is asked.
func TestWatchmanTwinPhase_ReadsStoppedMergesWhilePaused(t *testing.T) {
	d, _, _ := newBackfillDaemon(t)
	twin := &fakeTwin{}
	d.watchmanTwin = twin
	d.SetConsent(newFakeConsent(consentPausedByOwner).read)
	d.phaseWatchmanTwin(context.Background())
	require.Equal(t, int32(1), twin.prs.Load())
	require.Equal(t, int32(1), twin.lines.Load())
	require.Equal(t, int32(1), twin.blocks.Load())
	require.Equal(t, int32(1), twin.settles.Load(), "a session a dead close left hidden is shown")

	ctx, cancel := context.WithCancel(context.Background())
	tick, done := make(chan time.Time), make(chan struct{})
	go func() {
		defer close(done)
		d.awaitWatchmanTwinPass(ctx, tick)
	}()
	tick <- time.Now()
	tick <- time.Now() // taken: the first one is done
	cancel()
	<-done
	require.GreaterOrEqual(t, twin.prs.Load(), int32(2))
	require.GreaterOrEqual(t, twin.lines.Load(), int32(2))
	require.GreaterOrEqual(t, twin.blocks.Load(), int32(2))
}

// The holds from the plans are set before each drive, so it never starts a task
// whose hold was missing; with background AI paused neither runs.
func TestWatchmanTwinPhase_HoldsPlanTasksBeforeTheDrive(t *testing.T) {
	d, _, _ := newBackfillDaemon(t)
	twin := &fakeTwin{}
	d.watchmanTwin = twin
	d.phaseWatchmanTwin(context.Background())
	d.phaseWatchmanTwin(context.Background())
	require.Equal(t, int32(2), twin.drives.Load())
	require.Equal(t, int32(2), twin.heldFirst.Load())
	d.SetConsent(newFakeConsent(consentPausedByOwner).read)
	d.phaseWatchmanTwin(context.Background())
	require.Equal(t, int32(2), twin.planHolds.Load())
}

// A wait point's wake runs a pass at once — the scan queues what no writer
// queued, then the lease — with no sync cycle; stopping waits for the items.
func TestWatchmanTwinPhase_WakeRunsWithoutWaitingForCycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, database, _ := newBackfillDaemon(t)
		twin := &fakeTwin{}
		d.watchmanTwin = twin
		stop := d.startWatchmanTwin(context.Background())
		synctest.Wait()
		require.Equal(t, int32(1), twin.runs.Load(), "a pass at start")

		// An armed session's open ask that no writer queued.
		wb, err := database.CreateWorkbench("acme", t.TempDir())
		require.NoError(t, err)
		res, err := database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
			VALUES (?, 'claude', 'New session', '/tmp/acme', 'uuid')`, wb)
		require.NoError(t, err)
		session, _ := res.LastInsertId()
		require.NoError(t, database.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: session, ArmedAt: time.Now(), ArmedBy: "cli"}))
		var askID int64
		require.NoError(t, database.WithTx(func(tx *sql.Tx) error {
			askID, _, err = database.InsertOwnerAsk(tx, db.OwnerAsk{WorkbenchID: wb, SessionID: sql.NullInt64{Int64: session, Valid: true},
				Kind: asks.KindQuestion, Title: "Which store?", Payload: `{"questions":[]}`})
			return err
		}))

		d.watchmanWakeCh <- struct{}{}
		synctest.Wait()
		require.Equal(t, int32(2), twin.runs.Load(), "the wake ran a pass without a cycle")
		require.Equal(t, int32(2), twin.held.Load())
		it, err := database.WatchmanItemByRef("ask", askID, "ask")
		require.NoError(t, err)
		require.NotNil(t, it, "the pass scanned the wait points first")

		d.nudgeWatchmanTwin() // a cycle's nudge
		synctest.Wait()
		require.Equal(t, int32(3), twin.runs.Load())

		stop()
		require.True(t, twin.waited.Load(), "stop waits for the deciding items")
	})
}

// helperWithAsk is a covered session's live helper with no target and an open
// ask no writer queued; it answers the helper and the ask.
func helperWithAsk(t *testing.T, database *db.DB) (helper, askID int64) {
	t.Helper()
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	insert := func(query string, args ...any) int64 {
		res, err := database.Exec(query, args...)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	target := db.SeedTestWorkbenchTarget(t, database, wb, sql.NullInt64{}, "Export")
	require.NoError(t, database.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: target, ArmedAt: time.Now(), ArmedBy: "cli"}))
	parent := insert(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		VALUES (?, 'claude', 'Parent', '/tmp/acme', 'uuid-parent', ?)`, wb, target)
	helper = insert(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, parent_session_id)
		VALUES (?, 'claude', 'Helper', '/tmp/acme', 'uuid-helper', ?)`, wb, parent)
	require.NoError(t, database.WithTx(func(tx *sql.Tx) error {
		askID, _, err = database.InsertOwnerAsk(tx, db.OwnerAsk{WorkbenchID: wb, SessionID: sql.NullInt64{Int64: helper, Valid: true},
			Kind: asks.KindQuestion, Title: "Which store?", Payload: `{"questions":[]}`})
		return err
	}))
	return helper, askID
}

// A helper bound in a pass is covered in it: its open ask is queued by the
// same pass's scan (Watchman manager D16).
func TestWatchmanTwinPhase_BindsHelpersBeforeTheScan(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	d.watchmanTwin = &fakeTwin{}
	helper, askID := helperWithAsk(t, database)
	d.phaseWatchmanTwin(context.Background())
	it, err := database.WatchmanItemByRef("ask", askID, "ask")
	require.NoError(t, err)
	require.NotNil(t, it, "the ask waits for the next pass")
	// Through its parent the helper is covered without a target too, so the
	// item alone no longer shows that the pass binds.
	ticket, err := database.SessionTicket(helper)
	require.NoError(t, err)
	require.NotZero(t, ticket, "the pass did not bind the helper")
}

// A binding that fails stops nothing else of the pass; the next one makes up
// for it.
func TestWatchmanTwinPhase_BindFailureStopsNothing(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	twin := &fakeTwin{}
	d.watchmanTwin = twin
	helper, _ := helperWithAsk(t, database)
	_, err := database.Exec(`CREATE TRIGGER no_bind BEFORE UPDATE OF target_id ON terminal_sessions BEGIN SELECT RAISE(ABORT, 'no'); END`)
	require.NoError(t, err)
	d.phaseWatchmanTwin(context.Background())
	require.Equal(t, int32(1), twin.held.Load())
	require.Equal(t, int32(1), twin.runs.Load())
	require.Equal(t, int32(1), twin.drives.Load())
	ticket, err := database.SessionTicket(helper)
	require.NoError(t, err)
	require.Zero(t, ticket)

	_, err = database.Exec(`DROP TRIGGER no_bind`)
	require.NoError(t, err)
	d.phaseWatchmanTwin(context.Background())
	ticket, err = database.SessionTicket(helper)
	require.NoError(t, err)
	require.NotZero(t, ticket)
}

func TestWatchmanTwinPhase_NotWiredIsOff(t *testing.T) {
	d, _, _ := newBackfillDaemon(t)
	stop := d.startWatchmanTwin(context.Background())
	d.nudgeWatchmanTwin() // no channel: a no-op
	stop()
}

// Every pass binds the routing current at its start, so a reload between
// passes reaches the twin's next decisions.
func TestWatchmanTwinPhase_BindsRoutingEachPass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, _, _ := newBackfillDaemon(t)
		twin := &fakeTwin{}
		d.watchmanTwin = twin
		var generation atomic.Int32
		generation.Store(1)
		d.routingJob = func(ctx, fetchCtx context.Context) (context.Context, context.Context) {
			g := generation.Load()
			return context.WithValue(ctx, routingGenKey{}, g), context.WithValue(fetchCtx, routingGenKey{}, g)
		}
		stop := d.startWatchmanTwin(context.Background())
		defer stop()
		synctest.Wait()
		require.Equal(t, int32(1), twin.gen.Load())
		generation.Store(2) // a routing reload
		d.nudgeWatchmanTwin()
		synctest.Wait()
		require.Equal(t, int32(2), twin.gen.Load())
	})
}

// Deciding is background AI (BGAI-01): while it is paused a pass still scans
// and retries held lines, but leases nothing, so the items stay queued; the
// first allowed pass decides them.
func TestWatchmanTwinPhase_PausedLeavesItemsQueued(t *testing.T) {
	d, _, _ := newBackfillDaemon(t)
	twin := &fakeTwin{}
	d.watchmanTwin = twin
	fc := newFakeConsent(consentPausedByOwner)
	d.SetConsent(fc.read)

	d.phaseWatchmanTwin(context.Background())
	require.Equal(t, int32(0), twin.runs.Load(), "nothing leased while paused")
	require.Equal(t, int32(0), twin.drives.Load(), "no session started while paused")
	require.Equal(t, int32(1), twin.held.Load(), "held lines are still retried")

	fc.set(consentAllowed)
	d.phaseWatchmanTwin(context.Background())
	require.Equal(t, int32(1), twin.runs.Load())
	require.Equal(t, int32(0), twin.starts.Load(), "the relevance pass is not part of the twin's pass")
	require.Equal(t, int32(1), twin.drives.Load(), "the drive step runs after the lease")
}

// The twin's own wake (a decision ended, an item came due) runs a pass on
// the worker's loop, like a wait point's (final review B-I2); with no loop
// started it is a no-op.
func TestWatchmanTwinPhase_TwinWakeRunsAPass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, _, _ := newBackfillDaemon(t)
		d.wakeWatchmanTwin() // nothing started: no channel, no block
		twin := &fakeTwin{}
		d.watchmanTwin = twin
		stop := d.startWatchmanTwin(context.Background())
		synctest.Wait()
		require.Equal(t, int32(1), twin.runs.Load())
		d.wakeWatchmanTwin()
		synctest.Wait()
		require.Equal(t, int32(2), twin.runs.Load())
		stop()
	})
}

// A paused sync runs no cycle, and nothing wakes the twin when an agent
// leaves its prompt: the tick tries the held lines again, background AI
// allowed or not.
func TestWatchmanTwinPhase_TickRetriesHeldLines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, _, _ := newBackfillDaemon(t)
		twin := &fakeTwin{}
		d.watchmanTwin = twin
		d.SetConsent(newFakeConsent(consentPausedByOwner).read)
		ctx, cancel := context.WithCancel(context.Background())
		tick, more := make(chan time.Time), make(chan bool, 1)
		go func() { more <- d.awaitWatchmanTwinPass(ctx, tick) }()
		for n := int32(1); n <= 2; n++ {
			tick <- time.Time{}
			synctest.Wait()
			require.Equal(t, n, twin.held.Load())
			require.Equal(t, n, twin.stalls.Load())
		}
		require.Zero(t, twin.runs.Load(), "a tick runs no pass")
		cancel()
		require.False(t, <-more)
	})
}

// The stall watch runs every minute on the twin's goroutine (spec
// 2026-11-21-watchman-tuning §4b), apart from the passes: a tick is no pass.
func TestWatchmanTwinPhase_StallTickEveryMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, _, _ := newBackfillDaemon(t)
		twin := &fakeTwin{}
		d.watchmanTwin = twin
		stop := d.startWatchmanTwin(context.Background())
		synctest.Wait()
		require.Equal(t, int32(0), twin.stalls.Load(), "no check at start")
		time.Sleep(watchmanStallTick - time.Second)
		synctest.Wait()
		require.Equal(t, int32(0), twin.stalls.Load())
		time.Sleep(time.Second)
		synctest.Wait()
		require.Equal(t, int32(1), twin.stalls.Load(), "one check a minute")
		time.Sleep(2 * watchmanStallTick)
		synctest.Wait()
		require.Equal(t, int32(3), twin.stalls.Load())
		require.Equal(t, int32(1), twin.runs.Load(), "a tick runs no pass")
		d.nudgeWatchmanTwin() // a pass still runs between the ticks
		synctest.Wait()
		require.Equal(t, int32(2), twin.runs.Load())
		stop()
	})
}

// liveOnTarget names the live sessions of the target or its subtree, armed or
// not, other than the one a restart replaces, and never one whose run exited
// or that finished, nor one of another target.
func TestLiveOnTarget(t *testing.T) {
	database := db.OpenTestDB(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	target := db.SeedTestWorkbenchTarget(t, database, wb, sql.NullInt64{}, "group")
	leaf := db.SeedTestWorkbenchTarget(t, database, wb, sql.NullInt64{Int64: target, Valid: true}, "task")
	other := db.SeedTestWorkbenchTarget(t, database, wb, sql.NullInt64{}, "other")
	session := func(on int64) int64 {
		res, err := database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
			VALUES (?, 'claude', 'New session', '/tmp/acme', 'uuid', ?)`, wb, on)
		require.NoError(t, err)
		id, _ := res.LastInsertId()
		return id
	}
	runs := map[int64]askanswer.LiveRun{}
	live := func(_ context.Context, id int64) (askanswer.LiveRun, bool, error) {
		r, ok := runs[id]
		return r, ok, nil
	}
	ctx := context.Background()
	liveIDs := func(except int64) []int64 {
		t.Helper()
		ids, err := liveOnTarget(ctx, database, live, target, except)
		require.NoError(t, err)
		return ids
	}

	elsewhere := session(other)
	runs[elsewhere] = askanswer.LiveRun{SessionID: elsewhere}
	require.Empty(t, liveIDs(0), "another target's session does not count")

	onRoot := session(target) // not armed: counts all the same
	runs[onRoot] = askanswer.LiveRun{SessionID: onRoot}
	onLeaf := session(leaf) // the owner's session on a leaf of the subtree
	runs[onLeaf] = askanswer.LiveRun{SessionID: onLeaf}
	require.Equal(t, []int64{onRoot, onLeaf}, liveIDs(0))
	require.Equal(t, []int64{onLeaf}, liveIDs(onRoot), "one replaced: the session on the leaf still counts")

	child := session(leaf) // a sub-session never takes a place
	runs[child] = askanswer.LiveRun{SessionID: child}
	_, err = database.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, onLeaf, child)
	require.NoError(t, err)
	require.Equal(t, []int64{onRoot, onLeaf}, liveIDs(0))

	ids, err := liveOnTarget(ctx, database, nil, target, 0)
	require.NoError(t, err)
	require.Empty(t, ids, "no session host: nothing is live")

	_, err = database.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, db.AgentStateStamp(time.Now()), onLeaf)
	require.NoError(t, err)
	r := runs[onRoot]
	r.Exited = true
	runs[onRoot] = r
	require.Empty(t, liveIDs(0), "an exited run and a finished session are not live")
}

// The relevance pass runs on its own goroutine, off the twin's dispatch
// pass: once at start, on its wake and on its tick, never while background
// AI is paused; stopping waits for it.
func TestWatchmanRelevancePhase_OwnLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, _, _ := newBackfillDaemon(t)
		twin := &fakeTwin{}
		d.watchmanTwin = twin
		fc := newFakeConsent(consentAllowed)
		d.SetConsent(fc.read)
		stop := d.startWatchmanTwin(context.Background())
		synctest.Wait()
		require.Equal(t, int32(1), twin.starts.Load(), "a pass at start")
		d.wakeWatchmanRelevance()
		synctest.Wait()
		require.Equal(t, int32(2), twin.starts.Load(), "the wake ran a pass")
		require.Equal(t, int32(1), twin.runs.Load(), "without a twin pass")
		time.Sleep(watchmanRelevanceTick)
		synctest.Wait()
		require.Equal(t, int32(3), twin.starts.Load(), "the tick ran a pass")
		fc.set(consentPausedByOwner)
		d.wakeWatchmanRelevance()
		synctest.Wait()
		require.Equal(t, int32(3), twin.starts.Load(), "no pass while paused")
		stop()
	})
}

// The twin's wiring carries every seam the drive, the starts and the stall
// watch call: a nil one would be a nil-function panic on a live install.
func TestWatchmanTwinDeps_Wired(t *testing.T) {
	d, _, _ := newBackfillDaemon(t)
	live := func(context.Context, int64) (askanswer.LiveRun, bool, error) { return askanswer.LiveRun{}, false, nil }
	start := func(context.Context, int64, int64, string) (int64, error) { return 0, nil }
	stop := func(context.Context, int64, uint64) error { return nil }
	startIn := func(context.Context, watchmanact.StartPlace) (int64, error) { return 0, nil }
	checkAgent := func(context.Context, string) error { return nil }
	feed := func(context.Context, int64, int) ([]string, error) { return nil, nil }
	d.SetWatchmanClose(func(context.Context, watchmanact.CloseRequest) error { return nil })
	deps := d.watchmanTwinDeps(nil, live, start, stop, startIn, checkAgent, feed,
		func(context.Context, int64) watchmangoal.Activity { return watchmangoal.Activity{} },
		ownerlines.New(d.db, nil, nil, time.Now))
	for name, wired := range map[string]bool{
		"OwnerLines":   deps.OwnerLines != nil,
		"CloseSession": deps.CloseSession != nil,
		"ReadRun":      deps.ReadRun != nil, "BranchWorktree": deps.BranchWorktree != nil, "PRBase": deps.PRBase != nil,
		"ReviewPlace": deps.ReviewPlace != nil, "Live": deps.Live != nil, "LiveForTarget": deps.LiveForTarget != nil,
		"Relevance": deps.Relevance != nil, "WakeRelevance": deps.WakeRelevance != nil, "Wake": deps.Wake != nil,
		"StartSession": deps.StartSession != nil, "StartSessionIn": deps.StartSessionIn != nil,
		"CheckAgent":  deps.CheckAgent != nil,
		"StopSession": deps.StopSession != nil, "Feed": deps.Feed != nil, "Activity": deps.Activity != nil, "AIAllowed": deps.AIAllowed != nil,
	} {
		require.True(t, wired, name)
	}
}

// blockedTwin's held native line never gets the host's answer: each retry
// leaves a delivery running in the background until its context ends, and
// Wait waits for them (askanswer's contract).
type blockedTwin struct {
	fakeTwin
	bg      sync.WaitGroup
	running atomic.Int32
}

func (b *blockedTwin) RetryHeld(ctx context.Context) {
	b.held.Add(1)
	b.running.Add(1)
	b.bg.Go(func() {
		defer b.running.Add(-1)
		<-ctx.Done()
	})
}

func (b *blockedTwin) Wait() {
	b.bg.Wait()
	b.waited.Store(true)
}

// P23: a held answer whose delivery blocks stops neither the stall watch
// nor the next pass; stopping ends it and waits for it.
func TestBlockedHeldAnswerDoesNotStopTheTwin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, _, _ := newBackfillDaemon(t)
		twin := &blockedTwin{}
		d.watchmanTwin = twin
		stop := d.startWatchmanTwin(context.Background())
		synctest.Wait()
		require.Equal(t, int32(1), twin.runs.Load())
		require.Equal(t, int32(1), twin.running.Load(), "a delivery is blocked")

		time.Sleep(watchmanStallTick)
		synctest.Wait()
		require.Equal(t, int32(1), twin.stalls.Load(), "the stall watch still runs")
		d.nudgeWatchmanTwin()
		synctest.Wait()
		require.Equal(t, int32(2), twin.runs.Load(), "the next pass still runs")

		stop()
		require.True(t, twin.waited.Load())
		require.Zero(t, twin.running.Load(), "stopping ended every blocked delivery")
	})
}
