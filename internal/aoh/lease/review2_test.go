package lease

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// editState rewrites fields of the lease state file at path.
func editState(t *testing.T, path string, edit func(m map[string]any)) {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(raw, &m))
	edit(m)
	raw, err = json.Marshal(m)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, raw, 0o600))
}

// An idle release (a sleeping cloud AOH, spec §6.1) is taken back at the
// host's next wake; only a release that answered a hand-back request
// waits TTL for the primary, and the primary's own take is never held up.
func TestAOHLeaseReleaseReason(t *testing.T) {
	t.Run("idle", func(t *testing.T) {
		w := newWorld(t)
		a, _, _ := w.host("host-a")
		_, err := tick(t, a)
		require.NoError(t, err)
		require.NoError(t, a.Release(t.Context(), nil, ReleaseIdle))
		rec, _, _ := w.lease(t)
		assert.False(t, rec.ReleasedForHandback)
		a.Resume() // the next wake
		st, err := tick(t, a)
		require.NoError(t, err)
		require.Equal(t, Held, st, "taken again at the next wake")
		requireHeld(t, a, 2)
	})
	t.Run("handback", func(t *testing.T) {
		w := newWorld(t)
		a, _, ha := w.host("host-a")
		b, _, _ := w.host("host-b")
		_, err := tick(t, a)
		require.NoError(t, err)
		require.NoError(t, a.Release(t.Context(), nil, ReleaseHandback))
		rec, _, _ := w.lease(t)
		assert.True(t, rec.ReleasedForHandback, "other readers and a restart see the reason")
		saves := ha.saveCount()
		st, err := tick(t, a)
		require.NoError(t, err)
		require.Equal(t, Free, st)
		assert.Equal(t, saves, ha.saveCount())
		st, err = tick(t, b)
		require.NoError(t, err)
		require.Equal(t, Held, st, "the primary takes it at once")
		requireHeld(t, b, 2)
		rec, _, _ = w.lease(t)
		assert.False(t, rec.ReleasedForHandback, "a take clears the reason")
	})
}

// The state file belongs to one zone and one host: a file of another zone
// or host is ignored whole (the zone is read from the start).
func TestAOHLeaseStateFileBoundToZoneAndHost(t *testing.T) {
	for _, tc := range []struct{ name, key, value string }{
		{"zone", "zone", "peer/another-link"},
		{"host", "self", "host-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			path := filepath.Join(t.TempDir(), StateFileName)
			a, _, _ := w.host("host-a")
			require.NoError(t, a.Persist(path))
			_, err := tick(t, a)
			require.NoError(t, err)
			_, err = tick(t, a)
			require.NoError(t, err)
			editState(t, path, func(m map[string]any) { m[tc.key] = bindID(tc.value) })
			again, _, h := w.host("host-a")
			require.NoError(t, again.Persist(path))
			_, err = tick(t, again)
			require.NoError(t, err)
			assert.Equal(t, 1, h.fetchedCount(), "read from the start")
		})
	}
}

// A restart never holds again on a record that only its file says is its
// own: the re-hold is a renewal on the stored seq, and a newer foreign
// record on the relay (one the stored cursor no longer shows) refuses it.
// The restarted host never held, so it is not fenced: it simply is not
// holding, as when a fresh read shows the foreign record.
func TestAOHLeaseStaleFileNotHeld(t *testing.T) {
	w := newWorld(t)
	path := filepath.Join(t.TempDir(), StateFileName)
	a, _, _ := w.host("host-a")
	require.NoError(t, a.Persist(path))
	_, err := tick(t, a)
	require.NoError(t, err)
	ours, err := os.ReadFile(path)
	require.NoError(t, err)
	w.write(t, "host-b", Record{Holder: "host-b", Epoch: 2, LastWriter: "host-b"})
	_, err = tick(t, a)
	require.ErrorIs(t, err, ErrFenced)
	// The stale file: our record, with a cursor already past b's write.
	var old map[string]any
	require.NoError(t, json.Unmarshal(ours, &old))
	editState(t, path, func(m map[string]any) {
		for _, k := range []string{"seq", "saved_at", "envelope"} {
			m[k] = old[k]
		}
	})

	again, _, h := w.host("host-a")
	require.NoError(t, again.Persist(path))
	st, err := tick(t, again)
	require.NoError(t, err)
	require.Equal(t, HeldByOther, st)
	requireNotHeld(t, again)
	assert.Equal(t, 1, h.saveCount(), "the one conditional renewal, refused")
	rec, _, _ := w.lease(t)
	assert.Equal(t, "host-b", rec.Holder)
}

// Release releases the epoch held when it was called, never one a Tick in
// flight took meanwhile; while a Release waits, Tick writes nothing.
func TestAOHLeaseReleaseOnlyItsEpoch(t *testing.T) {
	t.Run("tick in flight takes a new epoch", func(t *testing.T) {
		w := newWorld(t)
		a, _, ha := w.host("host-a")
		_, err := tick(t, a)
		require.NoError(t, err)
		w.advance(TTL)
		entered, gate := make(chan struct{}), make(chan struct{})
		ha.set(func(h *hooked) {
			h.beforeSave = func() {
				h.set(func(h *hooked) { h.beforeSave = nil })
				close(entered)
				<-gate
			}
		})
		ticked := make(chan error, 1)
		go func() { _, err := a.Tick(context.Background()); ticked <- err }()
		<-entered
		released := make(chan error, 1)
		go func() { released <- a.Release(context.Background(), map[string]uint64{"host-a": 5}, ReleaseIdle) }()
		require.Eventually(t, func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.releasing > 0
		}, 5*time.Second, time.Millisecond)
		close(gate)
		require.NoError(t, <-ticked)
		require.ErrorIs(t, <-released, ErrFenced, "Release was called for epoch 1, which ran out")
		rec, _, _ := w.lease(t)
		assert.Equal(t, uint64(2), rec.Epoch)
		assert.Empty(t, rec.FinalSeq, "epoch 1's final seqs not published on epoch 2")
		// The idle release wrote nothing: epoch 2 is kept and renewed.
		saves := ha.saveCount()
		w.advance(Renew)
		st, err := tick(t, a)
		require.NoError(t, err)
		require.Equal(t, Held, st)
		assert.Equal(t, saves+1, ha.saveCount(), "renewed")
		requireHeld(t, a, 2)
	})
	t.Run("no renewal while releasing", func(t *testing.T) {
		w := newWorld(t)
		a, _, ha := w.host("host-a")
		_, err := tick(t, a)
		require.NoError(t, err)
		w.advance(Renew)
		a.mu.Lock()
		a.releasing++
		a.held = false // as Release does before it waits
		a.mu.Unlock()
		_, err = tick(t, a)
		require.NoError(t, err)
		assert.Equal(t, 1, ha.saveCount(), "the take only")
		a.mu.Lock()
		held := a.held
		a.releasing--
		a.mu.Unlock()
		assert.False(t, held)
	})
	t.Run("no write while releasing", func(t *testing.T) {
		w := newWorld(t)
		a, _, ha := w.host("host-a")
		a.mu.Lock()
		a.releasing++
		a.mu.Unlock()
		_, err := tick(t, a)
		require.NoError(t, err)
		assert.Equal(t, 0, ha.saveCount())
		a.mu.Lock()
		a.releasing--
		a.mu.Unlock()
	})
}

// A Release that failed (here its save never reached the relay) is
// pending, in memory and in the state file: the next Tick, or a restart's,
// retries the release instead of holding the lease again.
func TestAOHLeaseReleasePendingRetried(t *testing.T) {
	t.Run("next tick", func(t *testing.T) {
		w := newWorld(t)
		a, _, ha := w.host("host-a")
		_, err := tick(t, a)
		require.NoError(t, err)
		ha.set(func(h *hooked) { h.failSave = 1 })
		require.Error(t, a.Release(t.Context(), map[string]uint64{"host-a": 4}, ReleaseHandback))
		requireNotHeld(t, a)
		st, err := tick(t, a)
		require.NoError(t, err)
		require.Equal(t, Free, st)
		requireNotHeld(t, a)
		rec, _, _ := w.lease(t)
		assert.Equal(t, Record{Epoch: 1, LastWriter: "host-a", FinalSeq: map[string]uint64{"host-a": 4}, ReleasedForHandback: true}, rec)
	})
	t.Run("restart", func(t *testing.T) {
		w := newWorld(t)
		path := filepath.Join(t.TempDir(), StateFileName)
		a, _, ha := w.host("host-a")
		require.NoError(t, a.Persist(path))
		_, err := tick(t, a)
		require.NoError(t, err)
		ha.set(func(h *hooked) { h.failSave = 1 })
		require.Error(t, a.Release(t.Context(), map[string]uint64{"host-a": 4}, ReleaseIdle))

		again, _, _ := w.host("host-a")
		require.NoError(t, again.Persist(path))
		st, err := tick(t, again)
		require.NoError(t, err)
		require.Equal(t, Free, st)
		requireNotHeld(t, again)
		rec, _, _ := w.lease(t)
		assert.Equal(t, Record{Epoch: 1, LastWriter: "host-a", FinalSeq: map[string]uint64{"host-a": 4}}, rec)
	})
}
