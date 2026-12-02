package daemon

import (
	"context"
	"database/sql"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/asks"
	"watchtower/internal/db"
)

// fakeTwin counts the worker's passes.
type fakeTwin struct {
	runs, held, stalls, starts atomic.Int32
	waited                     atomic.Bool
	gen                        atomic.Value // the routing generation the last pass saw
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
func (f *fakeTwin) DeliverHeld(context.Context) { f.held.Add(1) }
func (f *fakeTwin) CheckStalls(context.Context) { f.stalls.Add(1) }
func (f *fakeTwin) RelevancePass(context.Context) {
	f.starts.Add(1)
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
		res, err := database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id)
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
	require.Equal(t, int32(1), twin.held.Load(), "held lines are still retried")

	fc.set(consentAllowed)
	d.phaseWatchmanTwin(context.Background())
	require.Equal(t, int32(1), twin.runs.Load())
	require.Equal(t, int32(0), twin.starts.Load(), "the relevance pass is not part of the twin's pass")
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

// liveArmedOnTarget names a live armed session of the target other than the
// one a restart replaces, and never one whose run exited.
func TestLiveArmedOnTarget(t *testing.T) {
	database := db.OpenTestDB(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	res, err := database.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id)
		VALUES ('Ship', 'custom', 'project', '2026-11-18', '2026-11-18', 'chat', ?)`, wb)
	require.NoError(t, err)
	target, _ := res.LastInsertId()
	var sessions []int64
	for i := 0; i < 2; i++ {
		res, err := database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, target_id)
			VALUES (?, 'claude', 'New session', '/tmp/acme', 'uuid', ?)`, wb, target)
		require.NoError(t, err)
		id, _ := res.LastInsertId()
		sessions = append(sessions, id)
		require.NoError(t, database.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: id, ArmedAt: time.Now(), ArmedBy: "cli"}))
	}
	runs := map[int64]askanswer.LiveRun{sessions[0]: {SessionID: sessions[0]}, sessions[1]: {SessionID: sessions[1]}}
	live := func(_ context.Context, id int64) (askanswer.LiveRun, bool, error) {
		r, ok := runs[id]
		return r, ok, nil
	}
	ctx := context.Background()

	id, ok, err := liveArmedOnTarget(ctx, database, live, target, sessions[0])
	require.NoError(t, err)
	require.True(t, ok, "two live sessions, one replaced: the other still blocks")
	require.Equal(t, sessions[1], id)

	_, ok, err = liveArmedOnTarget(ctx, database, nil, target, 0)
	require.NoError(t, err)
	require.False(t, ok, "no session host: nothing is live")

	for id, r := range runs {
		r.Exited = true
		runs[id] = r
	}
	_, ok, err = liveArmedOnTarget(ctx, database, live, target, 0)
	require.NoError(t, err)
	require.False(t, ok, "an exited run is not live")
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
