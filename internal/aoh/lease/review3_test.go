package lease

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An idle release (spec §6.1) is a sleeping AOH's last write: the same
// process takes the lease back only at its next wake — Resume, a sleep the
// clocks show, or a new process — never on the next Tick.
func TestAOHLeaseIdleReleaseStaysReleased(t *testing.T) {
	t.Run("same process", func(t *testing.T) {
		w := newWorld(t)
		a, _, ha := w.host("host-a")
		_, err := tick(t, a)
		require.NoError(t, err)
		require.NoError(t, a.Release(t.Context(), nil, ReleaseIdle))
		saves := ha.saveCount()
		st, err := tick(t, a)
		require.NoError(t, err)
		require.Equal(t, Free, st)
		assert.Equal(t, saves, ha.saveCount())
		requireNotHeld(t, a)

		a.Resume()
		st, err = tick(t, a)
		require.NoError(t, err)
		require.Equal(t, Held, st)
		requireHeld(t, a, 2)
	})
	t.Run("tick queued behind the release", func(t *testing.T) {
		w := newWorld(t)
		a, _, ha := w.host("host-a")
		_, err := tick(t, a)
		require.NoError(t, err)
		// The release's save blocks; a Tick queues behind it on op.
		entered, gate := make(chan struct{}), make(chan struct{})
		var once sync.Once
		ha.set(func(h *hooked) {
			h.beforeSave = func() {
				once.Do(func() { close(entered); <-gate })
			}
		})
		released := make(chan error, 1)
		go func() { released <- a.Release(context.Background(), nil, ReleaseIdle) }()
		<-entered
		ticked := make(chan State, 1)
		go func() { st, _ := a.Tick(context.Background()); ticked <- st }()
		close(gate)
		require.NoError(t, <-released)
		assert.Equal(t, Free, <-ticked)
		assert.Equal(t, 2, ha.saveCount(), "the take and the release only")
		requireNotHeld(t, a)
	})
	t.Run("woken by a sleep", func(t *testing.T) {
		w := newWorld(t)
		a, c, _ := w.host("host-a")
		_, err := tick(t, a)
		require.NoError(t, err)
		require.NoError(t, a.Release(t.Context(), nil, ReleaseIdle))
		w.advance(time.Minute)
		c.set(func(c *fakeClock) { c.asleep += time.Minute })
		st, err := tick(t, a)
		require.NoError(t, err)
		require.Equal(t, Held, st)
	})
	t.Run("new process", func(t *testing.T) {
		w := newWorld(t)
		path := filepath.Join(t.TempDir(), StateFileName)
		a, _, _ := w.host("host-a")
		require.NoError(t, a.Persist(path))
		_, err := tick(t, a)
		require.NoError(t, err)
		require.NoError(t, a.Release(t.Context(), nil, ReleaseIdle))
		again, _, _ := w.host("host-a")
		require.NoError(t, again.Persist(path))
		st, err := tick(t, again)
		require.NoError(t, err)
		require.Equal(t, Held, st)
		requireHeld(t, again, 2)
	})
}

// A release replacing a record that carries handback_requested answers
// that request, whatever reason the caller gave.
func TestAOHLeaseReleaseAnswersPendingRequest(t *testing.T) {
	t.Run("request before the read", func(t *testing.T) {
		w := newWorld(t)
		a, _, _ := w.host("host-a")
		b, _, _ := w.host("host-b")
		_, err := tick(t, a)
		require.NoError(t, err)
		require.NoError(t, b.RequestHandback(t.Context()))
		require.NoError(t, a.Release(t.Context(), nil, ReleaseIdle))
		rec, _, _ := w.lease(t)
		assert.True(t, rec.ReleasedForHandback)
	})
	t.Run("request between the read and the save", func(t *testing.T) {
		w := newWorld(t)
		a, _, ha := w.host("host-a")
		b, _, _ := w.host("host-b")
		_, err := tick(t, a)
		require.NoError(t, err)
		_, err = tick(t, b)
		require.NoError(t, err)
		ha.set(func(h *hooked) {
			h.beforeSave = func() {
				h.set(func(h *hooked) { h.beforeSave = nil })
				require.NoError(t, b.RequestHandback(context.Background()))
			}
		})
		require.NoError(t, a.Release(t.Context(), nil, ReleaseIdle))
		rec, _, _ := w.lease(t)
		assert.Empty(t, rec.Holder)
		assert.True(t, rec.ReleasedForHandback)
	})
}

// A release that landed but whose answer was lost, retried with more:
// the record is brought up to the retry's final_seq and reason while it is
// still our free record.
func TestAOHLeaseLandedReleaseCoversRetry(t *testing.T) {
	t.Run("retry asks for more", func(t *testing.T) {
		w := newWorld(t)
		a, _, ha := w.host("host-a")
		_, err := tick(t, a)
		require.NoError(t, err)
		ha.set(func(h *hooked) { h.loseNext = 1 })
		require.Error(t, a.Release(t.Context(), map[string]uint64{"host-a": 3}, ReleaseIdle))
		require.NoError(t, a.Release(t.Context(), map[string]uint64{"host-a": 5, "host-b": 1}, ReleaseHandback))
		rec, _, _ := w.lease(t)
		assert.Equal(t, Record{Epoch: 1, LastWriter: "host-a", FinalSeq: map[string]uint64{"host-a": 5, "host-b": 1}, ReleasedForHandback: true}, rec)
	})
	t.Run("retry covered", func(t *testing.T) {
		w := newWorld(t)
		a, _, ha := w.host("host-a")
		_, err := tick(t, a)
		require.NoError(t, err)
		ha.set(func(h *hooked) { h.loseNext = 1 })
		require.Error(t, a.Release(t.Context(), map[string]uint64{"host-a": 5}, ReleaseHandback))
		saves := ha.saveCount()
		require.NoError(t, a.Release(t.Context(), map[string]uint64{"host-a": 4}, ReleaseIdle))
		assert.Equal(t, saves, ha.saveCount(), "covered: nothing to write")
		rec, _, _ := w.lease(t)
		assert.Equal(t, Record{Epoch: 1, LastWriter: "host-a", FinalSeq: map[string]uint64{"host-a": 5}, ReleasedForHandback: true}, rec)
	})
	t.Run("expired meanwhile", func(t *testing.T) {
		w := newWorld(t)
		a, _, ha := w.host("host-a")
		_, err := tick(t, a)
		require.NoError(t, err)
		ha.set(func(h *hooked) { h.loseNext = 1 })
		require.Error(t, a.Release(t.Context(), map[string]uint64{"host-a": 3}, ReleaseIdle))
		w.advance(TTL)
		saves := ha.saveCount()
		require.ErrorIs(t, a.Release(t.Context(), map[string]uint64{"host-a": 5}, ReleaseIdle), ErrFenced)
		assert.Equal(t, saves, ha.saveCount(), "an expired record is not rewritten")
	})
	t.Run("taken over meanwhile", func(t *testing.T) {
		w := newWorld(t)
		a, _, ha := w.host("host-a")
		b, _, _ := w.host("host-b")
		_, err := tick(t, a)
		require.NoError(t, err)
		ha.set(func(h *hooked) { h.loseNext = 1 })
		require.Error(t, a.Release(t.Context(), map[string]uint64{"host-a": 3}, ReleaseIdle))
		_, err = tick(t, b)
		require.NoError(t, err)
		require.ErrorIs(t, a.Release(t.Context(), map[string]uint64{"host-a": 5}, ReleaseIdle), ErrFenced)
		rec, _, _ := w.lease(t)
		assert.Equal(t, uint64(2), rec.Epoch)
		assert.Equal(t, map[string]uint64{"host-a": 3}, rec.FinalSeq)
	})
}

// The state file write that carries a pending release is durable (the
// directory synced too); cursor-only writes are not.
func TestAOHLeasePendingReleaseDurable(t *testing.T) {
	w := newWorld(t)
	dir := t.TempDir()
	a, _, ha := w.host("host-a")
	var mu sync.Mutex
	var synced []string
	a.syncDir = func(d string) error {
		mu.Lock()
		defer mu.Unlock()
		synced = append(synced, d)
		return nil
	}
	require.NoError(t, a.Persist(filepath.Join(dir, StateFileName)))
	_, err := tick(t, a)
	require.NoError(t, err)
	mu.Lock()
	assert.Empty(t, synced, "cursor and record writes stay best-effort")
	mu.Unlock()
	ha.set(func(h *hooked) { h.failSave = 1 })
	require.Error(t, a.Release(t.Context(), nil, ReleaseIdle))
	mu.Lock()
	defer mu.Unlock()
	require.NotEmpty(t, synced)
	assert.Equal(t, dir, synced[0])
}

// A fence that drops a pending release drops it from the state file too.
func TestAOHLeaseFenceDropsStoredPending(t *testing.T) {
	w := newWorld(t)
	path := filepath.Join(t.TempDir(), StateFileName)
	a, _, ha := w.host("host-a")
	require.NoError(t, a.Persist(path))
	_, err := tick(t, a)
	require.NoError(t, err)
	ha.set(func(h *hooked) { h.failSave = 1 })
	require.Error(t, a.Release(t.Context(), nil, ReleaseIdle))
	w.write(t, "host-b", Record{Holder: "host-b", Epoch: 2, LastWriter: "host-b"})
	a.op.Lock()
	err = a.fence(1)
	a.op.Unlock()
	require.ErrorIs(t, err, ErrFenced)
	again, _, hb := w.host("host-a")
	require.NoError(t, again.Persist(path))
	st, err := tick(t, again)
	require.NoError(t, err, "no pending release left to retry")
	require.Equal(t, HeldByOther, st)
	assert.Equal(t, 0, hb.saveCount())
}
