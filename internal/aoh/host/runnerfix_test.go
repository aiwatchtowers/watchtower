package host_test

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/lease"
	"watchtower/internal/aoh/simtest"
)

// The bugs a parallel runner (#3126) was reviewed for, checked on this one.

// TestAOHVoidPassSavedBeforeGateOpens (#3126 item 2): the spent void cut is
// on disk before the gate opens. The process dies right after the void
// pass, before the tick's end saves the state (the state file is put back
// to what it held then), while the new epoch's phase already wrote: the
// restart owes no void pass and the new epoch's row ships. The same when
// the first void pass failed (the takeover gate saved by that tick, the
// retry's void pass the one that spends the cut). Writers: the void pass,
// the gate's save and the end-of-tick save are the runner's own, one
// goroutine.
func TestAOHVoidPassSavedBeforeGateOpens(t *testing.T) {
	for name, failFirst := range map[string]bool{"first void pass ran": false, "first void pass failed": true} {
		t.Run(name, func(t *testing.T) {
			w, a, b := pair(t, nil)
			b.Tick()
			write(t, b, "e1")
			b.Tick()
			b.View.SetDown(true)
			w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
			b.Tick()
			require.False(t, held(b))
			simtest.Emoji(t, "late")(b.DB)

			path := filepath.Join(b.Dir, host.StateFileName)
			var atCrash []byte
			host.SetAfterPull(b.Host, func() error {
				var err error
				atCrash, err = os.ReadFile(path) // after the void pass, before the tick's end
				return err
			})
			// The gate at the first save after a void pass started: the
			// save that puts the spent cut on disk, seen from inside it.
			var passStarted, checked bool
			var shutWhileSaving []bool
			fail := failFirst
			host.SetBeforeVoid(b.Host, func() error {
				if fail {
					fail = false
					return errors.New("void pass failed")
				}
				passStarted = true
				return nil
			})
			host.SetSyncDir(b.Host, func(string) error {
				if passStarted && !checked {
					checked = true
					_, ok := b.Host.HeldNow()
					shutWhileSaving = append(shutWhileSaving, !ok)
				}
				return nil
			})
			b.View.SetDown(false)
			b.Tick()
			if failFirst {
				require.False(t, held(b), "shut while the void pass is owed")
				b.Tick()
			}
			require.True(t, held(b), "regained, the void pass ran")
			assert.Equal(t, []bool{true}, shutWhileSaving, "the gate stays shut until the spent cut is saved")
			require.NotNil(t, atCrash)
			write(t, b, "new")

			require.NoError(t, os.WriteFile(path, atCrash, 0o600))
			b.Restart()
			b.Tick()
			require.True(t, held(b))
			b.Tick()
			a.Tick()
			assert.Equal(t, []string{"e1", "new"}, simtest.Emojis(t, a.DB), "the gap row is void, the new epoch's row ships")
		})
	}
}

// TestAOHRetakeAfterReleaseVoidsNoRow (#3126 item 4): the always-on host
// keeps its held epoch and void cut through a hand-back release on
// purpose: its gated rows all shipped before the release (the hand-back
// drains first), so the void pass at its next hold drops only what it
// wrote while not holding. Every row written under a hold reaches both
// hosts across hand-back, the primary going away and the retake.
func TestAOHRetakeAfterReleaseVoidsNoRow(t *testing.T) {
	w, a, b := pair(t, nil)
	b.Tick()
	write(t, b, "b1")
	b.Tick()
	a.Tick() // caught up: asks for the lease
	write(t, b, "b2")
	b.Tick() // ships b2 and hands back
	require.True(t, w.Lease(t, aohID).ReleasedForHandback)
	a.Tick()
	require.True(t, held(a))
	write(t, a, "a1")
	a.Tick()
	b.Tick()
	simtest.Emoji(t, "stray")(b.DB) // written while not holding: void

	w.Advance(lease.TTL + lease.MaxSkew + lease.Renew) // the Mac goes away
	b.Tick()
	b.Tick()
	require.True(t, held(b), "retaken by expiry")
	write(t, b, "b3")
	b.Tick()
	a.Tick()
	a.Tick()
	assert.Equal(t, []string{"a1", "b1", "b2", "b3"}, simtest.Emojis(t, a.DB))
}

// TestAOHCycleEndKeepsOpenPhase (#3126 item 5, the runner's side):
// CycleEnd only kicks a tick; it never closes a phase. A phase opened
// after it (the next cycle's) stays open, and a hand-back waits for it.
func TestAOHCycleEndKeepsOpenPhase(t *testing.T) {
	w, a, b := pair(t, nil)
	b.Tick()
	require.True(t, held(b))
	require.True(t, b.Host.PhaseStart("next"))
	b.Host.CycleEnd() // a cycle end landing after the next phase opened
	a.Tick()
	require.True(t, w.Lease(t, aohID).HandbackRequested)
	b.Tick()
	assert.False(t, w.Lease(t, aohID).ReleasedForHandback, "the open phase holds the hand-back")
	b.Host.PhaseEnd()
	b.Tick()
	assert.True(t, w.Lease(t, aohID).ReleasedForHandback)
}

// TestAOHHeldNowNeverWaitsOnARelaySave (#3126 item 6, timeouts): the
// daemon's gate (HeldNow, PhaseStart, PhaseEnd, CycleEnd) answers from
// memory while a tick sits inside a relay save, a journal ship's or the
// lease renewal's: a relay that hangs never stalls a cycle phase.
func TestAOHHeldNowNeverWaitsOnARelaySave(t *testing.T) {
	for name, renew := range map[string]bool{"a ship": false, "the lease renewal": true} {
		t.Run(name, func(t *testing.T) {
			w, _, b := pair(t, nil)
			b.Tick()
			require.True(t, held(b))
			if renew {
				w.Advance(lease.Renew) // the next tick renews first
			} else {
				write(t, b, "x") // a row to ship
			}
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			b.View.SetBeforeSave(func() {
				once.Do(func() { close(entered) })
				<-release
			})
			done := make(chan struct{})
			t.Cleanup(func() {
				select {
				case <-release:
				default:
					close(release)
				}
				select {
				case <-done:
				case <-time.After(time.Minute):
					t.Error("the tick never returned")
				}
			})
			go func() { defer close(done); b.Tick() }()
			// Bounds for a broken build only: a passing run never waits on them.
			select {
			case <-entered: // the tick is inside a save
			case <-done:
				t.Fatal("the tick saved nothing")
			case <-time.After(time.Minute):
				t.Fatal("the tick never reached a save")
			}
			answered := make(chan bool, 1)
			go func() {
				_, ok := b.Host.HeldNow()
				ok = ok && b.Host.PhaseStart("p")
				b.Host.PhaseEnd()
				b.Host.CycleEnd()
				answered <- ok
			}()
			select {
			case ok := <-answered:
				assert.True(t, ok, "held and the phase opened, answered from memory")
			case <-time.After(time.Minute):
				t.Fatal("the gate waited on the relay save")
			}
		})
	}
}

// TestAOHHeldGoesStaleWithoutATick (#3126 item 6, freshness): the gate
// reads the lease's own deadline, not the last tick's answer: with no
// renewal (the runner stalled, the relay gone) the host stops holding
// once the TTL runs out, and PhaseStart refuses.
func TestAOHHeldGoesStaleWithoutATick(t *testing.T) {
	w, _, b := pair(t, nil)
	b.Tick()
	require.True(t, held(b))
	w.Advance(lease.TTL)
	assert.False(t, held(b), "stale past the TTL with no renewal")
	assert.False(t, b.Host.PhaseStart("p"))
}
