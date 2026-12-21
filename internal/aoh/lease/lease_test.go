package lease

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub"
	"watchtower/internal/hub/relaytest"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/hub/transport/relay"
	"watchtower/internal/hub/transport/relay/relayv1"
	"watchtower/internal/logcanary"
)

var (
	t0      = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	zone    = transport.PeerZone("link-1")
	testKey = peer.NewWorkspaceKey()
)

// ring is a Keys holding one key.
type ring struct{ k peer.WorkspaceKey }

func (r ring) Key(epoch uint32) (peer.WorkspaceKey, bool) { return r.k, epoch == r.k.Epoch }
func (r ring) Current() (peer.WorkspaceKey, bool)         { return r.k, true }

// fakeClock is one host's clocks: its wall clock is the relay's time plus
// skew; its boot clock counts every second of relay time since start; its
// Go monotonic clock stops while it sleeps.
type fakeClock struct {
	now   func() time.Time // the relay's clock
	start time.Time

	mu      sync.Mutex
	skew    time.Duration
	asleep  time.Duration
	unsync  bool
	bootErr error
}

func newClock(now func() time.Time) *fakeClock { return &fakeClock{now: now, start: now()} }

func (c *fakeClock) Synced() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.unsync
}

func (c *fakeClock) wall() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now().Add(c.skew)
}

func (c *fakeClock) boot() (time.Duration, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now().Sub(c.start), c.bootErr
}

func (c *fakeClock) mono() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now().Sub(c.start) - c.asleep
}

func (c *fakeClock) set(f func(c *fakeClock)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f(c)
}

// hooked wraps a transport: it counts saves, runs beforeSave first, can
// lose the answer of saves that land, and can be down.
type hooked struct {
	transport.Transport

	mu            sync.Mutex
	saves         int
	beforeSave    func()
	afterSave     func() // after the relay applied the save, before its answer arrives
	loseNext      int
	down          bool
	failSave      int // the next saves fail before reaching the relay
	beforeChanges func()
	fetched       int  // lease and other envelopes Changes returned
	expireOnce    bool // the next Changes after a cursor is ErrTokenExpired
}

var errDown = fmt.Errorf("relay gone: %w", transport.ErrUnavailable)

func (h *hooked) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	h.mu.Lock()
	h.saves++
	before, down := h.beforeSave, h.down
	if h.failSave > 0 {
		h.failSave--
		down = true
	}
	h.mu.Unlock()
	if before != nil {
		before()
	}
	if down {
		return nil, errDown
	}
	out, err := h.Transport.Save(ctx, items)
	h.mu.Lock()
	after := h.afterSave
	h.mu.Unlock()
	if after != nil {
		after()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err == nil && h.loseNext > 0 {
		h.loseNext--
		return nil, fmt.Errorf("answer lost: %w", transport.ErrUnavailable)
	}
	return out, err
}

func (h *hooked) Changes(ctx context.Context, zone string, since uint64) (transport.Batch, error) {
	h.mu.Lock()
	before := h.beforeChanges
	h.mu.Unlock()
	if before != nil {
		before()
	}
	h.mu.Lock()
	down, expire := h.down, h.expireOnce && since != 0
	if expire {
		h.expireOnce = false
	}
	h.mu.Unlock()
	if down {
		return transport.Batch{}, errDown
	}
	if expire {
		return transport.Batch{}, transport.ErrTokenExpired
	}
	b, err := h.Transport.Changes(ctx, zone, since)
	h.mu.Lock()
	h.fetched += len(b.Changed)
	h.mu.Unlock()
	return b, err
}

func (h *hooked) fetchedCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.fetched
}

func (h *hooked) set(f func(h *hooked)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f(h)
}

func (h *hooked) saveCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.saves
}

// world is a memfake relay with a peer zone that host-a created and host-b
// joined, and a relay clock the test moves.
type world struct {
	f  *memfake.Fake
	mu sync.Mutex
	at time.Time
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{f: memfake.New(transport.KindRelay, nil), at: t0}
	w.f.SetRelayNow(t0)
	ctx := t.Context()
	a := w.f.As("host-a")
	require.NoError(t, a.CreatePeerZone(ctx, zone))
	for _, id := range []string{"host-b", "host-c"} {
		tok, _, err := a.InvitePeerHost(ctx, zone)
		require.NoError(t, err)
		require.NoError(t, w.f.As(id).JoinPeerZone(ctx, zone, tok))
	}
	return w
}

func (w *world) now() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.at
}

func (w *world) advance(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.at = w.at.Add(d)
	w.f.SetRelayNow(w.at)
}

// host is a Lease of id over its own view, admitted, with a synced clock
// that agrees with the relay's.
func (w *world) host(id string) (*Lease, *fakeClock, *hooked) {
	h := &hooked{Transport: w.f.As(id)}
	l, c := newLease(h, id, w.now)
	return l, c, h
}

func newLease(t transport.Transport, id string, now func() time.Time) (*Lease, *fakeClock) {
	c := newClock(now)
	l := New(t, zone, ring{testKey}, id, c)
	l.wall, l.boot, l.mono = c.wall, c.boot, c.mono
	l.SetAdmitted(true)
	return l, c
}

// lease reads the relay's lease record as host-a's view sees it.
func (w *world) lease(t *testing.T) (Record, transport.Stored, bool) {
	t.Helper()
	return readLease(t, w.f.As("host-a"))
}

func readLease(t *testing.T, tr transport.Transport) (Record, transport.Stored, bool) {
	t.Helper()
	var since uint64
	var got *transport.Stored
	for {
		b, err := tr.Changes(t.Context(), zone, since)
		require.NoError(t, err)
		for _, s := range b.Changed {
			if s.Name == peer.LeaseName {
				s := s
				got = &s
			}
		}
		for _, n := range b.Deleted {
			if n == peer.LeaseName {
				got = nil
			}
		}
		since = b.NewSeq
		if !b.More {
			break
		}
	}
	if got == nil {
		return Record{}, transport.Stored{}, false
	}
	plain, err := peer.Open(ring{testKey}, peer.LeaseName, got.Envelope)
	require.NoError(t, err)
	var r Record
	require.NoError(t, json.Unmarshal(plain, &r))
	return r, *got, true
}

// write saves r as the lease record from id's view, unconditionally.
func (w *world) write(t *testing.T, id string, r Record) {
	t.Helper()
	w.writeRaw(t, id, testKey, mustJSON(t, r))
}

func (w *world) writeRaw(t *testing.T, id string, k peer.WorkspaceKey, plain []byte) {
	t.Helper()
	rec, err := peer.SealRecord(k, zone, peer.LeaseName, plain)
	require.NoError(t, err)
	out, err := w.f.As(id).Save(context.Background(), []transport.SaveItem{{Record: rec}})
	require.NoError(t, err)
	require.True(t, out[0].Saved)
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}

func tick(t *testing.T, l *Lease) (State, error) {
	t.Helper()
	return l.Tick(t.Context())
}

func requireHeld(t *testing.T, l *Lease, epoch uint64) {
	t.Helper()
	got, ok := l.HeldNow()
	require.True(t, ok, "held now")
	require.Equal(t, epoch, got)
}

func requireNotHeld(t *testing.T, l *Lease) {
	t.Helper()
	_, ok := l.HeldNow()
	require.False(t, ok, "held now")
}

// The lease's age is relay time only: a host clock an hour ahead or behind
// neither takes a fresh lease nor keeps an expired one, and a host whose
// clock is off (or not synchronised, a Pi with no RTC) refuses to take a
// free lease (spec §6.1).
func TestAOHLeaseIgnoresHostClock(t *testing.T) {
	for _, skew := range []time.Duration{time.Hour, -time.Hour} {
		t.Run(skew.String(), func(t *testing.T) {
			w := newWorld(t)
			b, bClk, _ := w.host("host-b")
			st, err := tick(t, b)
			require.NoError(t, err)
			require.Equal(t, Held, st)

			w.advance(5 * time.Minute)
			a, aClk, aT := w.host("host-a")
			aClk.set(func(c *fakeClock) { c.skew = skew })
			st, err = tick(t, a)
			require.NoError(t, err)
			require.Equal(t, HeldByOther, st, "a fresh lease by relay time is not taken")
			requireNotHeld(t, a)

			// The holder's own clock jumps by an hour: relay time still
			// says fresh, so the lease is still held.
			bClk.set(func(c *fakeClock) { c.skew = skew })
			requireHeld(t, b, 1)

			// No renewal for 10 minutes of relay time: expired, whatever
			// either clock says.
			w.advance(5*time.Minute + time.Second)
			requireNotHeld(t, b)
			st, err = tick(t, b)
			require.ErrorIs(t, err, ErrClockUnsynced, "an expired own lease is not kept and not taken again with the clock off")
			require.Equal(t, Free, st)
			requireNotHeld(t, b)
			st, err = tick(t, a)
			require.ErrorIs(t, err, ErrClockUnsynced)
			require.Equal(t, Free, st)
			rec, _, ok := w.lease(t)
			require.True(t, ok)
			assert.Equal(t, Record{Holder: "host-b", Epoch: 1, LastWriter: "host-b"}, rec, "nothing written while refused")
			assert.Equal(t, 0, aT.saveCount())

			aClk.set(func(c *fakeClock) { c.skew = MaxSkew - time.Second })
			st, err = tick(t, a)
			require.NoError(t, err)
			require.Equal(t, Held, st)
			requireHeld(t, a, 2)
		})
	}
	t.Run("unsynced", func(t *testing.T) {
		w := newWorld(t)
		pi, clk, h := w.host("host-a")
		clk.set(func(c *fakeClock) { c.unsync = true })
		st, err := tick(t, pi)
		require.ErrorIs(t, err, ErrClockUnsynced)
		require.Equal(t, Free, st)
		_, _, ok := w.lease(t)
		require.False(t, ok, "an unsynced Pi writes no lease")
		assert.Equal(t, 0, h.saveCount())
		requireNotHeld(t, pi)

		clk.set(func(c *fakeClock) { c.unsync = false })
		st, err = tick(t, pi)
		require.NoError(t, err)
		require.Equal(t, Held, st)
		requireHeld(t, pi, 1)
	})
}

// Two hosts read the free lease and both try to take it at once: the
// relay's conditional write gives one Saved and one conflict. The loser is
// not fenced (it never held) and writes nothing after its failed take.
func TestAOHLeaseTakeRace(t *testing.T) {
	t.Run("absent", func(t *testing.T) { takeRace(t, newWorld(t), 1) })
	t.Run("expired", func(t *testing.T) {
		// A third host's lease ran out by relay time: the takers race on
		// its seq (ExpectSeq), not on an absent record.
		w := newWorld(t)
		w.write(t, "host-c", Record{Holder: "host-c", Epoch: 4, LastWriter: "host-c"})
		w.advance(TTL)
		takeRace(t, w, 5)
	})
}

func takeRace(t *testing.T, w *world, epoch uint64) {
	a, _, ha := w.host("host-a")
	b, _, hb := w.host("host-b")
	var arrived sync.WaitGroup
	arrived.Add(2)
	gate := func() { arrived.Done(); arrived.Wait() } // both read, then both save
	ha.set(func(h *hooked) { h.beforeSave = gate })
	hb.set(func(h *hooked) { h.beforeSave = gate })

	type result struct {
		st  State
		err error
	}
	res := make([]result, 2)
	var done sync.WaitGroup
	for i, l := range []*Lease{a, b} {
		done.Add(1)
		go func() {
			defer done.Done()
			st, err := l.Tick(context.Background())
			res[i] = result{st, err}
		}()
	}
	done.Wait()
	ha.set(func(h *hooked) { h.beforeSave = nil })
	hb.set(func(h *hooked) { h.beforeSave = nil })

	require.NoError(t, res[0].err)
	require.NoError(t, res[1].err)
	winner, loser, loserT := a, b, hb
	if res[1].st == Held {
		winner, loser, loserT = b, a, ha
	}
	require.ElementsMatch(t, []State{Held, HeldByOther}, []State{res[0].st, res[1].st}, "exactly one winner")
	requireHeld(t, winner, epoch)
	requireNotHeld(t, loser)
	require.Equal(t, 1, loserT.saveCount(), "the loser's one conditional take")

	rec, _, ok := w.lease(t)
	require.True(t, ok)
	assert.Equal(t, epoch, rec.Epoch)
	assert.Equal(t, winner.self, rec.Holder)

	for range 3 {
		w.advance(Renew)
		st, err := tick(t, loser)
		require.NoError(t, err)
		require.Equal(t, HeldByOther, st)
		_, err = tick(t, winner)
		require.NoError(t, err)
	}
	assert.Equal(t, 1, loserT.saveCount(), "the loser writes nothing")
	requireHeld(t, winner, epoch)
}

// relayHost is a hub's relay transport over relaytest, connected and
// owning the peer zone; the relay's clock is nowMs.
func relayHost(t *testing.T) (*relaytest.Server, *relay.Transport, *atomic.Int64) {
	t.Helper()
	ctx := t.Context()
	srv := relaytest.Start(t)
	var nowMs atomic.Int64
	nowMs.Store(t0.UnixMilli())
	srv.SetNow(func() time.Time { return time.UnixMilli(nowMs.Load()) })
	_, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	st, err := state.Open(filepath.Join(t.TempDir(), "hub"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	c := relay.NewClient(srv.URL, key)
	tr := relay.New(c, relay.Options{
		Origin: srv.URL, HubRelayID: c.DeviceID(), Store: st, AssetDir: t.TempDir(),
		Clock: func() time.Time { return time.UnixMilli(nowMs.Load()) },
	})
	t.Cleanup(func() { _ = tr.Close() })
	srv.SetAccountState(&relayv1.AccountState{Phones: []*relayv1.SlotHolder{{PhoneDeviceId: "phone1", Paying: true}}})
	data := transport.DataZone(c.DeviceID())
	require.NoError(t, tr.Connect(ctx, []string{data}))
	for ev := range tr.Events() { // the socket is up once its zone reports
		if ev.Zone == data && ev.Err == nil {
			break
		}
	}
	require.NoError(t, tr.CreatePeerZone(ctx, zone))
	return srv, tr, &nowMs
}

// A renewal that lands on the relay but whose answer is lost (the socket
// cut after the save ran): the conditional save is resent and comes back
// as a conflict on the host's own record, so the lease stays held at the
// same epoch and is not counted as fenced.
func TestAOHLeaseRenewalLostAnswerKeepsEpoch(t *testing.T) {
	srv, tr, nowMs := relayHost(t)
	now := func() time.Time { return time.UnixMilli(nowMs.Load()) }
	l, _ := newLease(tr, "host-a", now)
	st, err := tick(t, l)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	_, before, ok := readLease(t, tr)
	require.True(t, ok)

	nowMs.Add((Renew + time.Second).Milliseconds())
	srv.DropAfterNext("save")
	st, err = tick(t, l)
	require.NoError(t, err)
	require.Equal(t, Held, st, "the renewal landed: a conflict on our own record")
	requireHeld(t, l, 1)

	rec, after, ok := readLease(t, tr)
	require.True(t, ok)
	assert.Equal(t, Record{Holder: "host-a", Epoch: 1, LastWriter: "host-a"}, rec)
	assert.Greater(t, after.RecordSeq, before.RecordSeq, "the renewal is on the relay")
	assert.Equal(t, now(), after.SavedAt)

	// Its age now counts from the renewal: still held past the first
	// save's TTL.
	nowMs.Add((TTL - Renew).Milliseconds())
	requireHeld(t, l, 1)
}

// Fencing: once another host holds the lease (an epoch bump in the middle
// of this host's phase), the next Tick or renewal says ErrFenced and
// HeldNow is false at once.
func TestAOHLeaseFencedOnForeignConflict(t *testing.T) {
	t.Run("read", func(t *testing.T) {
		w := newWorld(t)
		a, _, ha := w.host("host-a")
		_, err := tick(t, a)
		require.NoError(t, err)
		w.write(t, "host-b", Record{Holder: "host-b", Epoch: 2, LastWriter: "host-b"})
		requireHeld(t, a, 1) // not known yet: still within relay-time TTL
		saves := ha.saveCount()
		st, err := tick(t, a)
		require.ErrorIs(t, err, ErrFenced)
		require.Equal(t, HeldByOther, st)
		requireNotHeld(t, a)
		assert.Equal(t, saves, ha.saveCount(), "a fenced host writes nothing")
	})
	t.Run("renewal conflict", func(t *testing.T) {
		w := newWorld(t)
		a, _, ha := w.host("host-a")
		_, err := tick(t, a)
		require.NoError(t, err)
		w.advance(Renew)
		ha.set(func(h *hooked) {
			h.beforeSave = func() { w.write(t, "host-b", Record{Holder: "host-b", Epoch: 2, LastWriter: "host-b"}) }
		})
		st, err := tick(t, a)
		require.ErrorIs(t, err, ErrFenced)
		require.Equal(t, HeldByOther, st)
		requireNotHeld(t, a)
		rec, _, _ := w.lease(t)
		assert.Equal(t, "host-b", rec.Holder, "the renewal did not overwrite the other holder")
		ha.set(func(h *hooked) { h.beforeSave = nil })
	})
	t.Run("own name another epoch", func(t *testing.T) {
		w := newWorld(t)
		a, _, _ := w.host("host-a")
		_, err := tick(t, a)
		require.NoError(t, err)
		w.write(t, "host-a", Record{Holder: "host-a", Epoch: 5, LastWriter: "host-a"})
		_, err = tick(t, a)
		require.ErrorIs(t, err, ErrFenced, "held only when holder and epoch are both ours")
		requireNotHeld(t, a)
	})
	t.Run("release", func(t *testing.T) {
		w := newWorld(t)
		a, _, _ := w.host("host-a")
		_, err := tick(t, a)
		require.NoError(t, err)
		w.write(t, "host-b", Record{Holder: "host-b", Epoch: 2, LastWriter: "host-b"})
		require.ErrorIs(t, a.Release(t.Context(), map[string]uint64{"host-a": 3}, ReleaseIdle), ErrFenced)
		rec, _, _ := w.lease(t)
		assert.Equal(t, "host-b", rec.Holder)
	})
}

// A hub without a paying phone (PayingWatch: paused / needs_relay; the
// runner also says not admitted on vouch_revoked) does not take the lease;
// neither does one before PayingWatch's first answer.
func TestAOHLeaseRefusedWhilePaused(t *testing.T) {
	w := newWorld(t)
	l, _, h := w.host("host-a")
	fresh := New(h, zone, ring{testKey}, "host-a", SystemClock())
	_, err := fresh.Tick(t.Context())
	require.ErrorIs(t, err, ErrRefusedNotAdmitted, "no answer from PayingWatch yet")

	var paying atomic.Bool
	pw := hub.NewPayingWatch(func(context.Context) (*relayv1.AccountState, error) {
		return &relayv1.AccountState{Phones: []*relayv1.SlotHolder{{PhoneDeviceId: "phone1", Paying: paying.Load()}}}, nil
	})
	changed := make(chan bool, 4)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_ = pw.Run(ctx, func(p bool) { l.SetAdmitted(p); changed <- p })
	}()
	t.Cleanup(func() { cancel(); <-stopped })
	require.False(t, <-changed)

	st, err := tick(t, l)
	require.ErrorIs(t, err, ErrRefusedNotAdmitted)
	require.Equal(t, Free, st)
	_, _, ok := w.lease(t)
	require.False(t, ok, "nothing written while paused")
	assert.Equal(t, 0, h.saveCount())

	paying.Store(true)
	pw.Recheck()
	require.True(t, <-changed)
	st, err = tick(t, l)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	requireHeld(t, l, 1)
}

// A host restart re-reads the lease: its own fresh record is held again at
// the same epoch (a Pi restart keeps the lease); an own record that expired
// while it was down is taken anew at the next epoch.
func TestAOHLeaseRestartKeepsOwnFreshLease(t *testing.T) {
	w := newWorld(t)
	a, _, _ := w.host("host-a")
	_, err := tick(t, a)
	require.NoError(t, err)
	w.advance(3 * time.Minute)

	again, _, h := w.host("host-a")
	requireNotHeld(t, again) // nothing read yet
	st, err := tick(t, again)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	requireHeld(t, again, 1)
	rec, _, _ := w.lease(t)
	assert.Equal(t, uint64(1), rec.Epoch, "the renewal keeps the epoch")
	assert.Equal(t, 1, h.saveCount(), "renewed once: the record was older than Renew")

	w.advance(TTL + time.Second)
	third, _, _ := w.host("host-a")
	st, err = tick(t, third)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	requireHeld(t, third, 2)
}

// TestFILES01_AOHLeaseLogsNoRecordText runs the package's paths, failures
// included, and checks that no log line and no error text carries the
// lease record's text, a holder or writer host name or the workspace key.
func TestFILES01_AOHLeaseLogsNoRecordText(t *testing.T) {
	sink := logcanary.Capture(t)
	hostA, hostB := logcanary.Text("lease.holder"), logcanary.Text("lease.other")
	var errs []error
	note := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	tickNote := func(l *Lease) {
		_, err := l.Tick(context.Background())
		note(err)
	}

	w := newWorld(t)
	tokB, _, err := w.f.As("host-a").InvitePeerHost(t.Context(), zone)
	require.NoError(t, err)
	require.NoError(t, w.f.As(hostB).JoinPeerZone(t.Context(), zone, tokB))
	tokA, _, err := w.f.As("host-a").InvitePeerHost(t.Context(), zone)
	require.NoError(t, err)
	require.NoError(t, w.f.As(hostA).JoinPeerZone(t.Context(), zone, tokA))
	a, aClk, ha := w.host(hostA)
	b, bClk, _ := w.host(hostB)

	bClk.set(func(c *fakeClock) { c.unsync = true })
	tickNote(b) // refused: clock
	b.SetAdmitted(false)
	tickNote(b) // refused: not admitted
	b.SetAdmitted(true)
	bClk.set(func(c *fakeClock) { c.unsync = false })
	tickNote(a) // taken
	tickNote(b) // held by other
	note(b.RequestHandback(t.Context()))
	w.advance(Renew)
	tickNote(a) // renewed, hand-back seen
	fmt.Fprintf(sink, "%v %+v %#v\n", a.recordOrZero(), a.recordOrZero(), a.recordOrZero())
	note(a.Release(t.Context(), map[string]uint64{hostA: 9, hostB: 4}, ReleaseHandback))
	note(a.Release(t.Context(), nil, ReleaseHandback)) // fenced: not held
	tickNote(b)                                        // taken after release
	w.write(t, hostA, Record{Holder: hostA, Epoch: 9, LastWriter: hostA})
	tickNote(b) // fenced
	w.advance(TTL + time.Second)
	ha.set(func(h *hooked) { h.loseNext = 1 })
	tickNote(a) // take, answer lost
	ha.set(func(h *hooked) { h.down = true })
	tickNote(a) // relay gone
	ha.set(func(h *hooked) { h.down = false })
	aClk.set(func(c *fakeClock) { c.bootErr = errors.New("clock gone") })
	a.HeldNow()
	aClk.set(func(c *fakeClock) { c.bootErr = nil })
	other := peer.NewWorkspaceKey()
	other.Epoch = 7
	w.writeRaw(t, hostB, other, mustJSON(t, Record{Holder: hostB, Epoch: 10}))
	tickNote(a) // sealed under a key not in the ring
	w.writeRaw(t, hostB, testKey, []byte(`{"holder":"`+hostB+`","epoch":"x"}`))
	tickNote(a) // malformed
	if len(errs) < 8 {
		t.Fatalf("only %d failure paths ran", len(errs))
	}

	var text strings.Builder
	text.WriteString(sink.String())
	for _, e := range errs {
		text.WriteString(e.Error())
		text.WriteByte('\n')
	}
	all := text.String()
	if strings.Contains(all, logcanary.Marker) {
		t.Fatalf("FILES-01: a host name or lease text reached a log or an error:\n%s", all)
	}
	for _, k := range []peer.WorkspaceKey{testKey, other} {
		if strings.Contains(strings.ToLower(all), hex.EncodeToString(k.Secret[:8])) {
			t.Fatal("FILES-01: a workspace secret reached a log or an error")
		}
	}
	sink.AssertClean(t)
}

// recordOrZero is the last record read, for the FILES-01 formatting check.
func (l *Lease) recordOrZero() Record {
	r, _ := l.Record()
	return r
}

// Relay gone (Decision 31): the holder keeps its lease until it expires by
// relay time, measured on its boot clock from the last answer; then nobody
// holds it, and the other host does not take it while the relay is down.
func TestAOHLeaseRelayDownNobodyWritesAfterTTL(t *testing.T) {
	w := newWorld(t)
	a, _, ha := w.host("host-a")
	b, _, hb := w.host("host-b")
	_, err := tick(t, a)
	require.NoError(t, err)
	ha.set(func(h *hooked) { h.down = true })
	hb.set(func(h *hooked) { h.down = true })

	w.advance(Renew)
	st, err := tick(t, a)
	require.ErrorIs(t, err, transport.ErrUnavailable)
	require.Equal(t, Unknown, st)
	requireHeld(t, a, 1)
	w.advance(TTL - Renew - time.Second)
	requireHeld(t, a, 1)
	w.advance(time.Second)
	requireNotHeld(t, a)

	st, err = tick(t, b)
	require.ErrorIs(t, err, transport.ErrUnavailable)
	require.Equal(t, Unknown, st)
	requireNotHeld(t, b)
	assert.Equal(t, 0, hb.saveCount(), "no take without the relay")

	hb.set(func(h *hooked) { h.down = false })
	st, err = tick(t, b)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	requireHeld(t, b, 2)
	ha.set(func(h *hooked) { h.down = false })
	st, err = tick(t, a)
	require.ErrorIs(t, err, ErrFenced, "a's rows after its lost lease are void")
	require.Equal(t, HeldByOther, st)
}

// A wake from sleep with no relay answer since is Unknown, not held, even
// while the record would still be fresh; the next answer settles it.
func TestAOHLeaseWakeFromSleepIsNotHeld(t *testing.T) {
	w := newWorld(t)
	a, aClk, _ := w.host("host-a")
	_, err := tick(t, a)
	require.NoError(t, err)
	w.advance(2 * time.Minute)
	aClk.set(func(c *fakeClock) { c.asleep += 2 * time.Minute })
	requireNotHeld(t, a)
	st, err := tick(t, a)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	requireHeld(t, a, 1)

	aClk.set(func(c *fakeClock) { c.bootErr = errors.New("no boot clock") })
	requireNotHeld(t, a) // no way to measure the time since the answer
}

// Crash mid-way: a take that landed but whose answer was lost. The next
// Tick (or a restart) reads the host's own fresh record and holds it at the
// same epoch, writing nothing more.
func TestAOHLeaseTakeLostAnswerHeldAfterRead(t *testing.T) {
	w := newWorld(t)
	a, _, ha := w.host("host-a")
	ha.set(func(h *hooked) { h.loseNext = 1 })
	st, err := tick(t, a)
	require.ErrorIs(t, err, transport.ErrUnavailable)
	require.Equal(t, Unknown, st)
	requireNotHeld(t, a)
	rec, _, ok := w.lease(t)
	require.True(t, ok)
	require.Equal(t, uint64(1), rec.Epoch)

	st, err = tick(t, a)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	requireHeld(t, a, 1)
	assert.Equal(t, 1, ha.saveCount(), "no second take")
}

// Release writes holder none, last_writer self and final_seq at the same
// epoch; the next taker bumps the epoch and keeps final_seq. A release
// whose answer was lost is recognised on the retry.
func TestAOHLeaseReleaseAndTakeOver(t *testing.T) {
	w := newWorld(t)
	a, _, ha := w.host("host-a")
	b, _, _ := w.host("host-b")
	_, err := tick(t, a)
	require.NoError(t, err)
	_, err = tick(t, b)
	require.NoError(t, err)

	ha.set(func(h *hooked) { h.loseNext = 1 })
	require.ErrorIs(t, a.Release(t.Context(), map[string]uint64{"host-a": 7}, ReleaseIdle), transport.ErrUnavailable)
	requireNotHeld(t, a) // stops writing at once
	require.NoError(t, a.Release(t.Context(), map[string]uint64{"host-a": 7}, ReleaseIdle), "the landed release is recognised")
	rec, _, _ := w.lease(t)
	assert.Equal(t, Record{Epoch: 1, LastWriter: "host-a", FinalSeq: map[string]uint64{"host-a": 7}}, rec)

	st, err := tick(t, b)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	requireHeld(t, b, 2)
	got, ok := b.Record()
	require.True(t, ok)
	assert.Equal(t, Record{Holder: "host-b", Epoch: 2, LastWriter: "host-b", FinalSeq: map[string]uint64{"host-a": 7}}, got)

	require.ErrorIs(t, a.Release(t.Context(), nil, ReleaseIdle), ErrFenced, "a host that does not hold cannot release")
	st, err = tick(t, a)
	require.NoError(t, err, "released earlier, not fenced now")
	require.Equal(t, HeldByOther, st)
}

// handback_requested: a non-holder sets it on the holder's record. The
// holder's renewal on a stale seq comes back as a conflict on its own
// record (holder and epoch its own): still held, flag seen. Its release
// clears the flag, retrying on the new seq when a request lands meanwhile.
func TestAOHLeaseHandbackRequested(t *testing.T) {
	w := newWorld(t)
	a, _, ha := w.host("host-a")
	b, _, hb := w.host("host-b")
	require.NoError(t, b.RequestHandback(t.Context()), "a free lease needs no request")
	assert.Equal(t, 0, hb.saveCount())
	_, err := tick(t, a)
	require.NoError(t, err)

	w.advance(Renew)
	ha.set(func(h *hooked) {
		h.beforeSave = func() {
			h.set(func(h *hooked) { h.beforeSave = nil })
			require.NoError(t, b.RequestHandback(context.Background()))
		}
	})
	st, err := tick(t, a)
	require.NoError(t, err)
	require.Equal(t, Held, st, "a conflict on our own record is not a fence")
	requireHeld(t, a, 1)
	rec, ok := a.Record()
	require.True(t, ok)
	require.True(t, rec.HandbackRequested)

	w.advance(Renew)
	_, err = tick(t, a)
	require.NoError(t, err)
	stored, _, _ := w.lease(t)
	assert.True(t, stored.HandbackRequested, "renewals keep the flag")

	require.NoError(t, b.RequestHandback(t.Context()), "already requested: no write")
	ha.set(func(h *hooked) {
		h.beforeSave = func() {
			h.set(func(h *hooked) { h.beforeSave = nil })
			w.write(t, "host-b", Record{Holder: "host-a", Epoch: 1, LastWriter: "host-a", HandbackRequested: true})
		}
	})
	require.NoError(t, a.Release(t.Context(), map[string]uint64{"host-a": 3}, ReleaseHandback))
	stored, _, _ = w.lease(t)
	assert.Equal(t, Record{Epoch: 1, LastWriter: "host-a", FinalSeq: map[string]uint64{"host-a": 3}, ReleasedForHandback: true}, stored)
	st, err = tick(t, b)
	require.NoError(t, err)
	require.Equal(t, Held, st)
}

// A lease record this host cannot open (another link's key, a newer epoch
// not in the ring, a tampered or malformed record) is Unknown: never held,
// never overwritten.
func TestAOHLeaseUnreadableRecordIsUnknown(t *testing.T) {
	w := newWorld(t)
	a, _, ha := w.host("host-a")
	other := peer.NewWorkspaceKey()
	w.writeRaw(t, "host-b", other, mustJSON(t, Record{Holder: "host-b", Epoch: 1}))
	st, err := tick(t, a)
	require.ErrorIs(t, err, peer.ErrUnknownEpoch)
	require.Equal(t, Unknown, st)
	requireNotHeld(t, a)
	assert.Equal(t, 0, ha.saveCount())

	w.writeRaw(t, "host-b", testKey, []byte(`{"holder":`))
	st, err = tick(t, a)
	require.Error(t, err)
	require.Equal(t, Unknown, st)
	assert.Equal(t, 0, ha.saveCount())
}

// The system clock check answers without starting a process, and the boot
// clock moves forward.
func TestAOHLeaseSystemClocks(t *testing.T) {
	_ = SystemClock().Synced()
	a, err := bootClock()
	require.NoError(t, err)
	b, err := bootClock()
	require.NoError(t, err)
	assert.GreaterOrEqual(t, b, a)
	assert.True(t, synced(0, 0))
	assert.False(t, synced(timeError, 0))
	assert.False(t, synced(0, staUnsync))
}
