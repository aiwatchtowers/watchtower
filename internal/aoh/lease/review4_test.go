package lease

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An idle Release that is fenced without writing anything leaves no
// hold-off behind: a host that did not hold the lease goes on taking it.
func TestAOHLeaseFencedIdleReleaseNoHoldOff(t *testing.T) {
	w := newWorld(t)
	a, _, _ := w.host("host-a")
	require.ErrorIs(t, a.Release(t.Context(), nil, ReleaseIdle), ErrFenced)
	st, err := tick(t, a)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	requireHeld(t, a, 1)
}

// An idle Release that a Tick in flight fenced (the epoch it was called
// for ran out under that Tick) wrote nothing: no hold-off either.
func TestAOHLeaseIdleReleaseFencedByTickNoHoldOff(t *testing.T) {
	w := newWorld(t)
	a, _, ha := w.host("host-a")
	_, err := tick(t, a)
	require.NoError(t, err)
	w.advance(TTL)
	entered, gate := make(chan struct{}), make(chan struct{})
	ha.set(func(h *hooked) {
		h.beforeChanges = func() {
			h.set(func(h *hooked) { h.beforeChanges = nil })
			close(entered)
			<-gate
		}
	})
	ticked := make(chan error, 1)
	go func() { _, err := a.Tick(context.Background()); ticked <- err }()
	<-entered
	released := make(chan error, 1)
	go func() { released <- a.Release(context.Background(), nil, ReleaseIdle) }()
	require.Eventually(t, func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.releasing > 0
	}, 5*time.Second, time.Millisecond)
	close(gate)
	require.NoError(t, <-ticked)
	require.ErrorIs(t, <-released, ErrFenced)
	st, err := tick(t, a)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	requireHeld(t, a, 2)
}

// A pending release keeps the highest final_seq per writer: a retry with a
// lower value never lowers what an earlier attempt asked for.
func TestAOHLeasePendingFinalSeqNeverLowered(t *testing.T) {
	w := newWorld(t)
	a, _, ha := w.host("host-a")
	_, err := tick(t, a)
	require.NoError(t, err)
	ha.set(func(h *hooked) { h.loseNext = 1 })
	require.Error(t, a.Release(t.Context(), map[string]uint64{"host-a": 3}, ReleaseIdle)) // landed, answer lost
	ha.set(func(h *hooked) { h.failSave = 1 })
	require.Error(t, a.Release(t.Context(), map[string]uint64{"host-a": 5}, ReleaseIdle)) // never reached the relay
	require.NoError(t, a.Release(t.Context(), map[string]uint64{"host-a": 4}, ReleaseIdle))
	rec, _, _ := w.lease(t)
	assert.Equal(t, map[string]uint64{"host-a": 5}, rec.FinalSeq)
}

// An idle release taken while the boot clock fails has no sleep baseline:
// the hold-off stays, the first good reading is the baseline (not a wake,
// though the host slept long before), and a sleep after it is a wake.
func TestAOHLeaseIdleWithoutBaseline(t *testing.T) {
	w := newWorld(t)
	a, c, ha := w.host("host-a")
	w.advance(time.Minute)
	c.set(func(c *fakeClock) { c.asleep = time.Minute }) // slept before any of this
	_, err := tick(t, a)
	require.NoError(t, err)
	c.set(func(c *fakeClock) { c.bootErr = errors.New("clock gone") })
	require.Error(t, a.Release(t.Context(), nil, ReleaseIdle)) // pending
	c.set(func(c *fakeClock) { c.bootErr = nil })
	st, err := tick(t, a) // retries the release; the baseline
	require.NoError(t, err)
	require.Equal(t, Free, st)
	saves := ha.saveCount()
	st, err = tick(t, a)
	require.NoError(t, err)
	require.Equal(t, Free, st, "still idle")
	assert.Equal(t, saves, ha.saveCount())

	w.advance(time.Minute)
	c.set(func(c *fakeClock) { c.asleep += time.Minute })
	st, err = tick(t, a)
	require.NoError(t, err)
	require.Equal(t, Held, st, "woke")
}

// Two idle Releases overlap: the first sets idle and waits; the second
// lands the release; the first then finds its epoch gone. The landed idle
// release keeps the hold-off: no retake before a wake.
func TestAOHLeaseOverlappingIdleReleasesKeepHoldOff(t *testing.T) {
	w := newWorld(t)
	a, _, ha := w.host("host-a")
	_, err := tick(t, a)
	require.NoError(t, err)
	gate, waiting := make(chan struct{}), make(chan struct{})
	first := true
	a.beforeOp = func() {
		if first {
			first = false
			close(waiting)
			<-gate
		}
	}
	released := make(chan error, 1)
	go func() { released <- a.Release(context.Background(), nil, ReleaseIdle) }()
	<-waiting
	require.NoError(t, a.Release(t.Context(), nil, ReleaseIdle))
	close(gate)
	require.ErrorIs(t, <-released, ErrFenced)

	saves := ha.saveCount()
	st, err := tick(t, a)
	require.NoError(t, err)
	require.Equal(t, Free, st)
	assert.Equal(t, saves, ha.saveCount(), "still idle")
}

// A wake (Resume) ends a landed idle release's hold-off for good: a later
// idle Release that is fenced without writing still takes its own back.
func TestAOHLeaseResumeEndsLandedIdle(t *testing.T) {
	w := newWorld(t)
	a, _, _ := w.host("host-a")
	_, err := tick(t, a)
	require.NoError(t, err)
	require.NoError(t, a.Release(t.Context(), nil, ReleaseIdle))
	a.Resume()
	require.ErrorIs(t, a.Release(t.Context(), nil, ReleaseIdle), ErrFenced, "nothing held")
	st, err := tick(t, a)
	require.NoError(t, err)
	require.Equal(t, Held, st)
}

// A wake while an idle Release is still writing wins: the release lands,
// but the woken host takes the lease again on its next Tick.
func TestAOHLeaseResumeDuringIdleRelease(t *testing.T) {
	w := newWorld(t)
	a, _, ha := w.host("host-a")
	_, err := tick(t, a)
	require.NoError(t, err)
	entered, gate := make(chan struct{}), make(chan struct{})
	ha.set(func(h *hooked) {
		h.beforeSave = func() {
			h.set(func(h *hooked) { h.beforeSave = nil })
			close(entered)
			<-gate
		}
	})
	released := make(chan error, 1)
	go func() { released <- a.Release(context.Background(), nil, ReleaseIdle) }()
	<-entered
	a.Resume()
	close(gate)
	require.NoError(t, <-released)
	st, err := tick(t, a)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	requireHeld(t, a, 2)
}
