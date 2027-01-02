package daemon

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
)

// fakeLines counts the saves; block holds one until ctx ends.
type fakeLines struct {
	runs  atomic.Int32
	block atomic.Bool
	ended atomic.Bool
}

func (f *fakeLines) SaveDue(ctx context.Context) error {
	f.runs.Add(1)
	if f.block.Load() {
		<-ctx.Done()
		f.ended.Store(true)
		return ctx.Err()
	}
	return errors.New("saving the owner's lines of session 7: other")
}

// A save is due at a start, at a twin pass and on its own tick, background AI
// paused or not; a failed one is logged and the next runs.
func TestWatchmanOwnerLines_SavesBesideTheTwin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, _, log := newBackfillDaemon(t)
		d.watchmanTwin = &fakeTwin{}
		d.consent = func() aiconsent.State { return aiconsent.State{} }
		lines := &fakeLines{}
		d.watchmanLines = lines
		stop := d.startWatchmanTwin(context.Background())
		synctest.Wait()
		n := lines.runs.Load()
		require.Positive(t, n)
		d.nudgeWatchmanTwin()
		synctest.Wait()
		require.Greater(t, lines.runs.Load(), n)
		n = lines.runs.Load()
		time.Sleep(watchmanLinesTick)
		synctest.Wait()
		require.Greater(t, lines.runs.Load(), n, "no twin pass needed")
		stop()
		require.Contains(t, log.String(), "session 7")
	})
}

// The twin decides on while a save runs, and a stop ends the save and waits
// for it.
func TestWatchmanOwnerLines_ASaveDoesNotBlockTheTwin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, _, _ := newBackfillDaemon(t)
		twin := &fakeTwin{}
		d.watchmanTwin = twin
		lines := &fakeLines{}
		lines.block.Store(true)
		d.watchmanLines = lines
		stop := d.startWatchmanTwin(context.Background())
		for range 3 {
			d.nudgeWatchmanTwin()
			synctest.Wait()
		}
		require.GreaterOrEqual(t, twin.runs.Load(), int32(3))
		require.Equal(t, int32(1), lines.runs.Load(), "one save at a time")
		require.False(t, lines.ended.Load())
		stop()
		require.True(t, lines.ended.Load())
	})
}

// A daemon wired with no reader of the lines saves none.
func TestWatchmanOwnerLines_NoReader(t *testing.T) {
	d, _, _ := newBackfillDaemon(t)
	d.SetWatchmanTwin(nil, nil, nil, nil, nil, nil, nil, nil, nil)
	require.NotPanics(t, func() { d.runWatchmanOwnerLines(context.Background()) })
}
