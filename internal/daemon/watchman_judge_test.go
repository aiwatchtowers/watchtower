package daemon

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/watchmanact"
)

// A pass at start and on each tick, none while background AI is paused; a
// failed pass does not end the loop.
func TestWatchmanJudgePhase_OwnLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, _, _ := newBackfillDaemon(t)
		var passes atomic.Int32
		d.watchmanJudge = func(context.Context, time.Time) error {
			passes.Add(1)
			return errors.New("no model")
		}
		fc := newFakeConsent(consentAllowed)
		d.SetConsent(fc.read)
		stop := d.startWatchmanJudge(context.Background())
		synctest.Wait()
		require.Equal(t, int32(1), passes.Load(), "a pass at start")
		time.Sleep(watchmanJudgeTick)
		synctest.Wait()
		require.Equal(t, int32(2), passes.Load(), "the tick, after a failed pass")
		fc.set(consentPausedByOwner)
		time.Sleep(watchmanJudgeTick)
		synctest.Wait()
		require.Equal(t, int32(2), passes.Load(), "no pass while paused")
		fc.set(consentAllowed)
		time.Sleep(watchmanJudgeTick)
		synctest.Wait()
		require.Equal(t, int32(3), passes.Load())
		stop()
	})
}

// Stopping cancels the run in hand and waits for it.
func TestWatchmanJudgePhase_StopWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, _, _ := newBackfillDaemon(t)
		d.SetConsent(newFakeConsent(consentAllowed).read)
		var ended atomic.Bool
		d.watchmanJudge = func(ctx context.Context, _ time.Time) error {
			<-ctx.Done()
			time.Sleep(time.Second) // puts the run back
			ended.Store(true)
			return ctx.Err()
		}
		stop := d.startWatchmanJudge(context.Background())
		synctest.Wait()
		stop()
		require.True(t, ended.Load())
	})
}

// A wired judge runs on the daemon's own database.
func TestWatchmanJudge_Wired(t *testing.T) {
	d, _, _ := newBackfillDaemon(t)
	d.startWatchmanJudge(context.Background())() // not wired: nothing runs
	d.SetWatchmanJudge(watchmanact.JudgeDeps{})
	require.NoError(t, d.watchmanJudge(context.Background(), time.Now()), "nothing is due")
}
