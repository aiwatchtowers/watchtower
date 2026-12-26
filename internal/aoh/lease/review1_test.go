package lease

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
)

// stall makes the answer of h's next save arrive d of relay time after the
// relay applied it; asleep: the host was suspended meanwhile (its boot
// clock counts d, its Go monotonic clock does not).
func stall(w *world, c *fakeClock, h *hooked, d time.Duration, asleep bool) {
	h.set(func(h *hooked) {
		h.afterSave = func() {
			h.set(func(h *hooked) { h.afterSave = nil })
			w.advance(d)
			if asleep {
				c.set(func(c *fakeClock) { c.asleep += d })
			}
		}
	})
}

// The holder's own deadline counts from when it sent the save, not from
// when the answer arrived: a renewal whose answer stalls for minutes does
// not keep this host holding past the relay's expiry, where another host
// takes the lease.
func TestAOHLeaseSlowAnswerDeadlineFromSend(t *testing.T) {
	w := newWorld(t)
	a, aClk, ha := w.host("host-a")
	b, _, _ := w.host("host-b")
	_, err := tick(t, a)
	require.NoError(t, err)
	w.advance(Renew)
	stall(w, aClk, ha, 5*time.Minute, false)
	st, err := tick(t, a)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	_, renewed, _ := w.lease(t)

	w.advance(TTL - 5*time.Minute - time.Second)
	requireHeld(t, a, 1)
	w.advance(time.Second) // the relay's expiry of the renewal
	require.Equal(t, renewed.SavedAt.Add(TTL), w.now())
	requireNotHeld(t, a)
	st, err = tick(t, b)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	requireHeld(t, b, 2)
}

// A host that slept while its save was in flight cannot tell when the
// relay applied it: the answer counts as Unknown, the host is not held
// until the next answer, and that answer settles it without a second
// write.
func TestAOHLeaseAnswerAfterSleepIsUnknown(t *testing.T) {
	w := newWorld(t)
	a, aClk, ha := w.host("host-a")
	_, err := tick(t, a)
	require.NoError(t, err)
	w.advance(Renew)
	stall(w, aClk, ha, 30*time.Second, true) // past sleepSlack, under Renew
	st, err := tick(t, a)
	require.Error(t, err)
	require.Equal(t, Unknown, st)
	requireNotHeld(t, a)
	saves := ha.saveCount()

	st, err = tick(t, a)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	requireHeld(t, a, 1)
	assert.Equal(t, saves, ha.saveCount(), "the slept-through renewal landed: no second write")
}

// HeldNow follows the record this host last read, not only its own flag:
// once a read (here RequestHandback's) shows another holder, it is false
// even before the next Tick fences.
func TestAOHLeaseHeldNowFollowsCachedRecord(t *testing.T) {
	w := newWorld(t)
	a, _, _ := w.host("host-a")
	_, err := tick(t, a)
	require.NoError(t, err)
	requireHeld(t, a, 1)
	w.write(t, "host-b", Record{Holder: "host-b", Epoch: 2, LastWriter: "host-b"})
	_ = a.RequestHandback(t.Context())
	requireNotHeld(t, a)
	_, err = tick(t, a)
	require.ErrorIs(t, err, ErrFenced)
}

// After its own release a host does not take the free lease straight back
// (hand-back, spec §6.2 step 3: the primary takes it); it takes it only
// once TTL by relay time has passed since the release, so an AOH whose
// primary never comes recovers.
func TestAOHLeaseNoRetakeAfterOwnRelease(t *testing.T) {
	w := newWorld(t)
	a, _, ha := w.host("host-a")
	_, err := tick(t, a)
	require.NoError(t, err)
	require.NoError(t, a.Release(t.Context(), nil, ReleaseHandback))
	saves := ha.saveCount()

	st, err := tick(t, a)
	require.NoError(t, err)
	require.Equal(t, Free, st)
	w.advance(TTL - time.Second)
	again, _, hAgain := w.host("host-a") // a restart remembers it too
	st, err = tick(t, again)
	require.NoError(t, err)
	require.Equal(t, Free, st)
	_, err = tick(t, a)
	require.NoError(t, err)
	assert.Equal(t, saves, ha.saveCount(), "no take back")
	assert.Equal(t, 0, hAgain.saveCount())
	requireNotHeld(t, a)

	w.advance(time.Second)
	st, err = tick(t, a)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	requireHeld(t, a, 2)
}

// The cursor and the last lease record persist next to aoh.json: a
// restart resumes from the stored cursor instead of paging the whole
// zone; an expired cursor is read from the start once; a damaged file is
// a fresh start.
func TestAOHLeaseRestartResumesFromStoredCursor(t *testing.T) {
	w := newWorld(t)
	path := filepath.Join(t.TempDir(), StateFileName)
	a, _, _ := w.host("host-a")
	require.NoError(t, a.Persist(path))
	_, err := tick(t, a)
	require.NoError(t, err)
	k, _ := ring{testKey}.Current()
	for i := range 20 {
		rec, err := peer.SealRecord(k, zone, fmt.Sprintf("j-%d", i), []byte("x"))
		require.NoError(t, err)
		_, err = w.f.As("host-b").Save(t.Context(), []transport.SaveItem{{Record: rec}})
		require.NoError(t, err)
	}
	_, err = tick(t, a)
	require.NoError(t, err)
	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "host-a", "no plain text in the state file")

	again, _, h := w.host("host-a")
	require.NoError(t, again.Persist(path))
	st, err := tick(t, again)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	requireHeld(t, again, 1)
	assert.Equal(t, 0, h.fetchedCount(), "resumed from the stored cursor")
	assert.Equal(t, 1, h.saveCount(), "a re-hold from the file is confirmed by a renewal")

	third, _, h3 := w.host("host-a")
	require.NoError(t, third.Persist(path))
	h3.set(func(h *hooked) { h.expireOnce = true })
	st, err = tick(t, third)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	assert.Equal(t, 21, h3.fetchedCount(), "an expired cursor reads the zone from the start")

	require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o600))
	fourth, _, h4 := w.host("host-a")
	require.NoError(t, fourth.Persist(path))
	st, err = tick(t, fourth)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	assert.Equal(t, 21, h4.fetchedCount())
}

// Linux counts the clock as synchronised the way systemd does: the
// kernel's maximum error is below 16 s.
func TestAOHLeaseLinuxSyncRule(t *testing.T) {
	assert.True(t, maxErrorSynced(0))
	assert.True(t, maxErrorSynced(15_999_999))
	assert.False(t, maxErrorSynced(16_000_000))
	assert.False(t, maxErrorSynced(16_000_001))
}

// A release that finds the lease already expired by relay time (on its
// first read or after a conflict) writes nothing: the host is fenced.
func TestAOHLeaseReleaseAfterExpiryIsFenced(t *testing.T) {
	t.Run("first read", func(t *testing.T) {
		w := newWorld(t)
		a, _, ha := w.host("host-a")
		_, err := tick(t, a)
		require.NoError(t, err)
		w.advance(TTL)
		saves := ha.saveCount()
		require.ErrorIs(t, a.Release(t.Context(), map[string]uint64{"host-a": 2}, ReleaseIdle), ErrFenced)
		assert.Equal(t, saves, ha.saveCount())
	})
	t.Run("conflict retry", func(t *testing.T) {
		w := newWorld(t)
		a, _, ha := w.host("host-a")
		_, err := tick(t, a)
		require.NoError(t, err)
		ha.set(func(h *hooked) {
			h.beforeSave = func() {
				h.set(func(h *hooked) { h.beforeSave = nil })
				w.write(t, "host-b", Record{Holder: "host-a", Epoch: 1, LastWriter: "host-a", HandbackRequested: true})
				w.advance(TTL + time.Second)
			}
		})
		saves := ha.saveCount()
		require.ErrorIs(t, a.Release(t.Context(), nil, ReleaseIdle), ErrFenced)
		assert.Equal(t, saves+1, ha.saveCount(), "the one conflicting save, no retry")
	})
}

// A hand-back request to a holder that has gone quiet (no renewal for
// 2×Renew, not yet expired) is deferred by name, not silently dropped.
func TestAOHLeaseHandbackDeferred(t *testing.T) {
	w := newWorld(t)
	a, _, _ := w.host("host-a")
	b, _, hb := w.host("host-b")
	_, err := tick(t, a)
	require.NoError(t, err)
	w.advance(2 * Renew)
	require.ErrorIs(t, b.RequestHandback(t.Context()), ErrHandbackDeferred)
	assert.Equal(t, 0, hb.saveCount())
}

// A record that decodes to epoch 0 ("null", "{}") is no lease record:
// Unknown, never overwritten.
func TestAOHLeaseZeroEpochIsUnknown(t *testing.T) {
	for _, plain := range []string{"null", "{}", `{"holder":"host-b"}`} {
		t.Run(plain, func(t *testing.T) {
			w := newWorld(t)
			a, _, ha := w.host("host-a")
			w.writeRaw(t, "host-b", testKey, []byte(plain))
			st, err := tick(t, a)
			require.ErrorIs(t, err, peer.ErrMalformed)
			require.Equal(t, Unknown, st)
			assert.Equal(t, 0, ha.saveCount())
		})
	}
}

// Release stops this host writing before it waits for a Tick in flight:
// HeldNow is false while the Tick still runs, and stays false after it.
func TestAOHLeaseReleaseClearsHeldBeforeWaiting(t *testing.T) {
	w := newWorld(t)
	a, _, ha := w.host("host-a")
	_, err := tick(t, a)
	require.NoError(t, err)
	w.advance(Renew)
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
	go func() { released <- a.Release(context.Background(), nil, ReleaseIdle) }()
	assert.Eventually(t, func() bool { _, ok := a.HeldNow(); return !ok }, 5*time.Second, time.Millisecond)
	close(gate)
	require.NoError(t, <-ticked)
	require.NoError(t, <-released)
	requireNotHeld(t, a)
	rec, _, _ := w.lease(t)
	assert.Empty(t, rec.Holder)
	assert.False(t, strings.Contains(fmt.Sprint(rec), "host-a"))
}
