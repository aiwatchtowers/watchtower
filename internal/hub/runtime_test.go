package hub

import (
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/hub/hubtest"
	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/link"
	"watchtower/internal/hub/secure"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/slices/sources"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/hub/wire"
	"watchtower/internal/policy"
	"watchtower/internal/policy/policytest"
)

// ckShares is a CloudKit-kind memfake with the bridge's linking surface:
// the shared RelayZone, an available account, the shares' accepted
// participants, the share calls recorded (op, or op:zone:users for a
// removal), the first failing calls of an op and the ops held until
// released. Its events go through out; quiet drops the memfake's own (the
// zone events of the phones' writes) while inject still delivers.
type ckShares struct {
	*memfake.Fake
	out   chan transport.Event
	quiet atomic.Bool

	mu    sync.Mutex
	calls []string
	fail  map[string]int
	held  map[string]chan struct{}
	parts map[string][]string
}

func newCKShares() *ckShares { return newCKSharesAt(nil) }

// newCKSharesAt is newCKShares whose server time is clock (nil = time.Now).
func newCKSharesAt(clock func() time.Time) *ckShares {
	return &ckShares{
		Fake: memfake.New(transport.KindCloudKit, clock), out: make(chan transport.Event, 64),
		fail: map[string]int{}, held: map[string]chan struct{}{}, parts: map[string][]string{},
	}
}

// forward passes the memfake's events on until ctx ends.
func (c *ckShares) forward(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-c.Fake.Events():
			if c.quiet.Load() {
				continue
			}
			select {
			case c.out <- ev:
			case <-ctx.Done():
				return
			}
		}
	}
}

func (c *ckShares) Events() <-chan transport.Event { return c.out }

func (c *ckShares) inject(ev transport.Event) { c.out <- ev }

func (c *ckShares) call(ctx context.Context, op string) error {
	c.mu.Lock()
	c.calls = append(c.calls, op)
	gate := c.held[op]
	failing := c.fail[op] > 0
	if failing {
		c.fail[op]--
	}
	c.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if failing {
		return transport.ErrUnavailable
	}
	return nil
}

func (c *ckShares) failNext(op string, n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fail[op] = n
}

// hold holds every call of op until the returned release.
func (c *ckShares) hold(op string) (release func()) {
	gate := make(chan struct{})
	c.mu.Lock()
	c.held[op] = gate
	c.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(gate) }) }
}

func (c *ckShares) count(prefix string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, op := range c.calls {
		if strings.HasPrefix(op, prefix) {
			n++
		}
	}
	return n
}

// join puts user on the shares of zones as an accepted participant.
func (c *ckShares) join(user string, zones ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, z := range zones {
		c.parts[z] = append(c.parts[z], user)
	}
}

func (c *ckShares) members(zone string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.parts[zone])
}

func (c *ckShares) MailboxFor(hub, _ string) string { return transport.SharedMailboxZone(hub) }

func (c *ckShares) AccountStatus(ctx context.Context) (transport.Account, error) {
	return transport.AccountAvailable, c.call(ctx, "account_status")
}

func (c *ckShares) OwnerUser(ctx context.Context) (string, error) {
	return "_owner-acme", c.call(ctx, "owner_user")
}

func (c *ckShares) EnsureShares(ctx context.Context) (string, string, error) {
	return "https://share.example.com/d", "https://share.example.com/r", c.call(ctx, "ensure_shares")
}

func (c *ckShares) SetPublicLink(ctx context.Context, open bool) error {
	if open {
		return c.call(ctx, "set_public_link:open")
	}
	return c.call(ctx, "set_public_link:close")
}

func (c *ckShares) Participants(ctx context.Context, zone string) ([]transport.Participant, error) {
	if err := c.call(ctx, "participants"); err != nil {
		return nil, err
	}
	var out []transport.Participant
	for _, u := range c.members(zone) {
		out = append(out, transport.Participant{UserRecordName: u, Accepted: true})
	}
	return out, nil
}

func (c *ckShares) RemoveParticipants(ctx context.Context, zone string, users []string) error {
	if err := c.call(ctx, "remove_participants:"+zone+":"+strings.Join(users, ",")); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.parts[zone] = slices.DeleteFunc(c.parts[zone], func(u string) bool { return slices.Contains(users, u) })
	return nil
}

// ckHub is a running hub over ckShares, enabled, with its control client.
type ckHub struct {
	*rig
	ck     *ckShares
	c      *ControlClient
	status Status
	passes *atomic.Int64
}

// startCloudKitHub runs a hub over a ckShares; before runs on the hub dir
// and the fake first (meta, a linked phone, failing calls), configure on
// the options.
func startCloudKitHub(t *testing.T, before func(dir string, ck *ckShares), configure func(*Options)) *ckHub {
	t.Helper()
	policytest.Set(t, nil)
	dir := shortDir(t)
	r := newBubbleRig(t, dir)
	// The fake's server time is the hub's clock (set once the options are
	// configured): mailbox hygiene ages records by server time against the
	// hub's now, so two clocks apart would age a fresh hello out.
	var hubClock atomic.Pointer[func() time.Time]
	ck := newCKSharesAt(func() time.Time {
		if c := hubClock.Load(); c != nil {
			return (*c)()
		}
		return time.Now()
	})
	fctx, fcancel := context.WithCancel(context.Background())
	t.Cleanup(fcancel)
	go ck.forward(fctx)
	r.fake = ck.Fake
	if before != nil {
		before(dir, ck)
	}
	passes := &atomic.Int64{}
	o := r.options()
	o.newTransport = func(context.Context, identity.Identity, *state.Store, []string) (transport.Transport, error) {
		return ck, nil
	}
	o.onPass = func() { passes.Add(1) }
	if configure != nil {
		configure(&o)
	}
	if o.Clock != nil {
		hubClock.Store(&o.Clock)
	}
	r.start(o)
	r.waitState(StateOff, ReasonDisabled)
	c := r.dial()
	t.Cleanup(func() { _ = c.Close() })
	if a, err := c.Do(ControlRequest{Op: OpEnable}); err != nil || !a.OK {
		t.Fatalf("enable: %+v, %v", a, err)
	}
	r.waitState(StateRunning, "")
	status, err := ReadStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	if status.Transport != string(transport.KindCloudKit) {
		t.Fatalf("status: %+v", status)
	}
	return &ckHub{rig: r, ck: ck, c: c, status: status, passes: passes}
}

// zones are the hub's two share zones (data, relay).
func (h *ckHub) zones() []string {
	return []string{transport.DataZone(h.status.RelayDeviceID), transport.SharedMailboxZone(h.status.RelayDeviceID)}
}

// sweepMark reads hub_meta's share_sweep_pending from a second handle.
func (h *ckHub) sweepMark() string {
	h.t.Helper()
	st, err := state.Open(h.dir)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	v, _, err := st.Meta(link.MetaShareSweepPending)
	if err != nil {
		h.t.Fatal(err)
	}
	return v
}

// next reads the control stream up to event.
func (h *ckHub) next(event string) ControlAnswer {
	h.t.Helper()
	for {
		a, err := h.c.Next()
		if err != nil {
			h.t.Fatalf("waiting for %s: %v", event, err)
		}
		if a.Error != "" {
			h.t.Fatalf("waiting for %s: %+v", event, a)
		}
		if a.Event == event {
			return a
		}
	}
}

// settle waits until no pass started for 200 ms.
func (h *ckHub) settle() int64 {
	settled := h.passes.Load()
	for {
		time.Sleep(200 * time.Millisecond)
		n := h.passes.Load()
		if n == settled {
			return n
		}
		settled = n
	}
}

// fakeCadence is a CloudKit hub's clock and pass ticker under the test's
// control (the link check's short-retry timer never fires).
type fakeCadence struct {
	now   atomic.Int64
	ticks chan time.Time
}

func newFakeCadence() *fakeCadence {
	f := &fakeCadence{ticks: make(chan time.Time)}
	f.now.Store(time.Unix(1_800_000_000, 0).UnixNano())
	return f
}

func (f *fakeCadence) clock() time.Time { return time.Unix(0, f.now.Load()).UTC() }

func (f *fakeCadence) advance(d time.Duration) { f.now.Add(int64(d)) }

func (f *fakeCadence) configure(o *Options) {
	o.Clock = f.clock
	o.passEvery, o.linkEvery = time.Hour, time.Hour
	o.passTicker = func(time.Duration) (<-chan time.Time, func()) { return f.ticks, func() {} }
	o.soonTimer = func(time.Duration) (<-chan time.Time, func()) { return nil, func() {} }
}

// tickPasses advances the clock by d, ticks, and reports whether the tick
// ran a pass: a second tick at the same instant (which passes no more than
// the first) is sent so the first was handled before the count is read.
func (h *ckHub) tickPasses(f *fakeCadence, d time.Duration) bool {
	h.t.Helper()
	before := h.passes.Load()
	f.advance(d)
	f.ticks <- time.Time{}
	f.ticks <- time.Time{}
	return h.passes.Load() > before
}

func TestCloudKitPassIs3sWhileInTouchElse30s(t *testing.T) {
	bubble(t, func(t *testing.T) {
		if CloudKitActivePass != 3*time.Second || CloudKitIdlePass != 30*time.Second || cloudKitTouchWindow != 10*time.Minute {
			t.Fatalf("cadence = %v / %v, window %v", CloudKitActivePass, CloudKitIdlePass, cloudKitTouchWindow)
		}
		now := time.Unix(1_800_000_000, 0).UTC()
		for _, tc := range []struct {
			name      string
			lastTouch time.Time
			urgent    bool
			want      time.Duration
		}{
			{"no phone wrote since start", time.Time{}, false, CloudKitIdlePass},
			{"a phone wrote just now", now, false, CloudKitActivePass},
			{"a phone wrote 9m59s ago", now.Add(-cloudKitTouchWindow + time.Second), false, CloudKitActivePass},
			{"a phone wrote 10m ago", now.Add(-cloudKitTouchWindow), false, CloudKitIdlePass},
			{"a link is waiting", time.Time{}, true, CloudKitActivePass},
			{"a link is waiting, the phone long gone", now.Add(-time.Hour), true, CloudKitActivePass},
		} {
			if got := cloudKitPassEvery(now, tc.lastTouch, tc.urgent); got != tc.want {
				t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
			}
		}
		// A tick a few milliseconds early still passes (half a tick of slack).
		last := now.Add(-CloudKitActivePass + 5*time.Millisecond)
		if !cloudKitPassDue(now, last, now, false) {
			t.Error("an active pass skipped for a tick 5 ms early")
		}
		if cloudKitPassDue(now, now.Add(-CloudKitActivePass), time.Time{}, false) {
			t.Error("an idle hub passed after 3 s")
		}
	})
}

// The worker's cadence on the fake clock: idle, a pass every 30 s and none
// at the 3 s ticks between; in touch (a phone's write), one at every 3 s
// tick; ten minutes after the touch, idle again.
func TestCloudKitWorkerPassesOnTheCadence(t *testing.T) {
	bubble(t, func(t *testing.T) {
		f := newFakeCadence()
		h := startCloudKitHub(t, nil, f.configure)
		h.settle()
		for i := range 9 {
			if h.tickPasses(f, CloudKitActivePass) {
				t.Fatalf("idle: a pass at tick %d (%v after the last)", i+1, time.Duration(i+1)*CloudKitActivePass)
			}
		}
		if !h.tickPasses(f, CloudKitActivePass) {
			t.Fatal("idle: no pass 30 s after the last")
		}
		h.ck.inject(transport.Event{Zone: transport.SharedMailboxZone(h.status.RelayDeviceID)}) // a phone wrote
		eventually(t, "the pass of the phone's write", func() bool { return h.passes.Load() > 0 })
		h.settle()
		for i := range 5 {
			if !h.tickPasses(f, CloudKitActivePass) {
				t.Fatalf("in touch: no pass at tick %d", i+1)
			}
		}
		if !h.tickPasses(f, cloudKitTouchWindow) {
			t.Fatal("no pass after ten minutes")
		}
		if h.tickPasses(f, CloudKitActivePass) {
			t.Fatal("still active ten minutes after the touch")
		}
	})
}

// A hello read before any phone is linked; the confirm closes the link
// (CloseUsed) in the background. While the answer grace runs the pass is
// active with no phone in touch (an urgent link) and no sweep runs; at the
// grace's end the sweep takes the stranger's participant off and clears the
// mark, and the cadence goes idle.
func TestCloudKitConfirmCloseKeepsTheParticipantsForTheGrace(t *testing.T) {
	bubble(t, func(t *testing.T) {
		f := newFakeCadence()
		var zones []string
		h := startCloudKitHub(t, func(dir string, ck *ckShares) {
			leftOpenFailingOnce(t)(dir, ck)
			ck.quiet.Store(true) // no zone events: passes come from the ticks only
		}, f.configure)
		zones = h.zones()
		h.ck.join("_stranger-acme", zones...)
		h.waitFailedRestartClose()
		qr := pairStep(t, h.c, ControlRequest{Op: OpPair}, link.EventQR, link.EventWaiting)[link.EventQR]
		lp, err := wire.ParseLinkURL(qr.URL)
		if err != nil {
			t.Fatal(err)
		}
		phone, err := hubtest.FromLink(lp, h.ck.Fake, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := phone.Hello(zones[1]); err != nil {
			t.Fatal(err)
		}
		h.settle()
		if !h.tickPasses(f, CloudKitIdlePass) {
			t.Fatal("no idle pass")
		}
		h.next(link.EventSAS)
		pairStep(t, h.c, ControlRequest{Op: OpConfirm, Device: phone.ID().String(), Confirm: true}, link.EventLinked)
		eventually(t, "the close after the confirm", func() bool { return h.ck.count("set_public_link:close") == 2 })
		h.settle()
		reads := h.ck.count("participants")
		for _, d := range []time.Duration{CloudKitActivePass, CloudKitActivePass, time.Minute} {
			if !h.tickPasses(f, d) {
				t.Fatal("no active pass while the answer grace runs")
			}
		}
		if n := h.ck.count("participants"); n != reads || h.ck.count("remove_participants") != 0 {
			t.Fatal("a sweep ran before the answer grace ended")
		}
		if !h.tickPasses(f, link.DefaultSweep.AnswerGrace) {
			t.Fatal("no pass at the grace's end")
		}
		eventually(t, "the sweep after the grace", func() bool { return h.sweepMark() == "0" })
		for _, z := range zones {
			if got := h.ck.members(z); len(got) != 0 {
				t.Errorf("%s still has %v", z, got)
			}
		}
		if h.tickPasses(f, CloudKitActivePass) {
			t.Fatal("still active after the grace")
		}
	})
}

// twin of MobileHubServiceTests.testIssuingACodeWakesTheRelayLoop: a new
// code runs a pass at once instead of waiting for the idle cadence's tick.
func TestIssuingACodeRunsAPassAtOnce(t *testing.T) {
	bubble(t, func(t *testing.T) {
		f := newFakeCadence()
		h := startCloudKitHub(t, func(_ string, ck *ckShares) {
			ck.quiet.Store(true) // no zone events: passes come from the ticks only
		}, f.configure)
		settled := h.settle()
		pairStep(t, h.c, ControlRequest{Op: OpPair}, link.EventQR, link.EventWaiting)
		synctest.Wait() // at once: no time passes on the bubble's clock
		if h.passes.Load() <= settled {
			t.Fatal("no pass at once after the code")
		}
	})
}

func TestPullNowRunsAPassAtOnce(t *testing.T) {
	bubble(t, func(t *testing.T) {
		var mu sync.Mutex
		var urgent bool
		h := startCloudKitHub(t, nil, func(o *Options) {
			o.passEvery, o.linkEvery = time.Hour, time.Hour
			o.published = func(kinds []hubslices.Kind) {
				if slices.Contains(kinds, hubslices.UrgentKinds[0]) {
					mu.Lock()
					urgent = true
					mu.Unlock()
				}
			}
		})
		// The start's passes settle; with no phone in touch the CloudKit
		// cadence is idle (30 s), so no tick passes meanwhile.
		settled := h.settle()
		mu.Lock()
		urgent = false
		mu.Unlock()
		h.ck.inject(transport.Event{PullNow: true})
		// A pass at once, and the link check's pass after it (the relay's resync).
		synctest.Wait() // at once: no time passes on the bubble's clock
		if n := h.passes.Load() - settled; n < 2 {
			t.Fatalf("%d passes at once after the push, want 2", n)
		}
		mu.Lock()
		defer mu.Unlock()
		if !urgent {
			t.Fatal("the push did not publish what the phones wait for")
		}
	})
}

// A link an earlier run left open (the sweep marked pending) is closed once
// at start, with no grace: the public link closes, the participants are
// swept, the mark clears.
func TestCloudKitHubClosesALinkLeftOpenAtStart(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := startCloudKitHub(t, func(dir string, _ *ckShares) { setMeta(t, dir, link.MetaShareSweepPending, "1") }, nil)
		eventually(t, "the restart close", func() bool { return h.sweepMark() == "0" })
		if h.ck.count("set_public_link:close") == 0 || h.ck.count("participants") == 0 {
			t.Fatalf("no restart close")
		}
		if n := h.ck.count("set_public_link:open"); n != 0 {
			t.Fatalf("the public link was opened %d times", n)
		}
	})
}

// With nothing marked the start makes no share call.
func TestCloudKitHubStartsWithNoShareCallWhenNothingIsLeftOpen(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := startCloudKitHub(t, nil, nil)
		time.Sleep(300 * time.Millisecond)
		synctest.Wait()
		if n := h.ck.count("set_public_link") + h.ck.count("participants") + h.ck.count("remove_participants"); n != 0 {
			t.Fatalf("%d share calls at start", n)
		}
	})
}

// leftOpenFailingOnce marks the sweep pending (a link an earlier run left
// open) and fails the restart close's public-link call once, so the mark is
// still pending after the start.
func leftOpenFailingOnce(t *testing.T) func(string, *ckShares) {
	return func(dir string, ck *ckShares) {
		setMeta(t, dir, link.MetaShareSweepPending, "1")
		ck.failNext("set_public_link:close", 1)
	}
}

// waitFailedRestartClose waits for the restart close that failed.
func (h *ckHub) waitFailedRestartClose() {
	h.t.Helper()
	eventually(h.t, "the failed restart close", func() bool { return h.ck.count("set_public_link:close") == 1 })
	if h.sweepMark() != "1" {
		h.t.Fatal("the failed restart close cleared the mark")
	}
}

// The bridge's account_changed closes the link the old iCloud user opened,
// with no grace: the sweep runs at once.
func TestCloudKitAccountChangedClosesTheLink(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := startCloudKitHub(t, leftOpenFailingOnce(t), nil)
		h.waitFailedRestartClose()
		h.ck.inject(transport.Event{AccountChanged: true})
		eventually(t, "the close after the account change", func() bool { return h.sweepMark() == "0" })
		if n := h.ck.count("set_public_link:close"); n != 2 {
			t.Fatalf("%d public-link closes, want 2", n)
		}
	})
}

// A hello in the shared RelayZone reaches the link center before any phone
// is linked; the owner's confirm links it and closes the link (CloseUsed:
// the public link closes now, the participants wait for the grace).
func TestCloudKitHelloInTheRelayZoneLinksAndTheConfirmClosesTheLink(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := startCloudKitHub(t, leftOpenFailingOnce(t), nil)
		h.waitFailedRestartClose()
		qr := pairStep(t, h.c, ControlRequest{Op: OpPair}, link.EventQR, link.EventWaiting)[link.EventQR]
		lp, err := wire.ParseLinkURL(qr.URL)
		if err != nil {
			t.Fatal(err)
		}
		phone, err := hubtest.FromLink(lp, h.ck.Fake, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := phone.Hello(transport.SharedMailboxZone(h.status.RelayDeviceID)); err != nil {
			t.Fatal(err)
		}
		sas := h.next(link.EventSAS)
		if sas.DeviceID != phone.ID().String() {
			t.Fatalf("sas for %s, want %s", sas.DeviceID, phone.ID())
		}
		pairStep(t, h.c, ControlRequest{Op: OpConfirm, Device: phone.ID().String(), Confirm: true}, link.EventLinked)
		eventually(t, "the close after the confirm", func() bool { return h.ck.count("set_public_link:close") == 2 })
		if n := h.ck.count("remove_participants"); n != 0 {
			t.Fatalf("participants swept before the answer grace (%d calls)", n)
		}
	})
}

// F1/F2: with the bridge hanging, the owner's confirm and Remove are
// answered once their database change is made, and the hub stops without
// waiting for the hung share calls.
func TestCloudKitConfirmAndRemoveNeverWaitOnTheBridge(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := startCloudKitHub(t, func(dir string, ck *ckShares) {
			leftOpenFailingOnce(t)(dir, ck)
			linkSharedPhone(t, dir, sharedPhoneID, "_colleague-a")
		}, nil)
		h.waitFailedRestartClose()
		h.ck.join("_colleague-a", h.zones()...)
		release := h.ck.hold("set_public_link:close")
		defer release()
		defer h.ck.hold("remove_participants:" + h.zones()[0] + ":_colleague-a")()
		qr := pairStep(t, h.c, ControlRequest{Op: OpPair}, link.EventQR, link.EventWaiting)[link.EventQR]
		lp, err := wire.ParseLinkURL(qr.URL)
		if err != nil {
			t.Fatal(err)
		}
		phone, err := hubtest.FromLink(lp, h.ck.Fake, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := phone.Hello(h.zones()[1]); err != nil {
			t.Fatal(err)
		}
		h.next(link.EventSAS)

		answered := func(what string, do func() ControlAnswer) {
			t.Helper()
			start := time.Now()
			if a := do(); !a.OK {
				t.Fatalf("%s: %+v", what, a)
			}
			if d := time.Since(start); d > 2*time.Second {
				t.Fatalf("%s answered after %v: it waited on the bridge", what, d)
			}
		}
		c2 := h.rig.dial()
		defer func() { _ = c2.Close() }()
		// Up to the answer only: its latency is what is timed. At most the
		// linked event is left, one writer alone on the pipe (durably
		// blocked), and h.c is not read again.
		answered("confirm", func() ControlAnswer {
			if err := h.c.Send(ControlRequest{Op: OpConfirm, Device: phone.ID().String(), Confirm: true}); err != nil {
				t.Fatal(err)
			}
			for {
				a, err := h.c.Next()
				if err != nil {
					t.Fatal(err)
				}
				if a.Event == "" || a.Error != "" {
					return a
				}
			}
		})
		eventually(t, "the held close", func() bool { return h.ck.count("set_public_link:close") == 2 })
		answered("unlink", func() ControlAnswer {
			a, err := c2.Do(ControlRequest{Op: OpUnlink, Device: sharedPhoneID})
			if err != nil {
				t.Fatal(err)
			}
			return a
		})
		eventually(t, "the held removal", func() bool {
			return h.ck.count("remove_participants:"+h.zones()[0]+":_colleague-a") == 1
		})
		start := time.Now()
		if err := h.stop(); err != nil {
			t.Fatalf("stop: %v", err)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Fatalf("the stop waited %v on the hung share calls", d)
		}
	})
}

const sharedPhoneID = "6F9619FF-8B86-D011-B42D-00C04FC964FF"

// The owner's Remove of a shared phone on CloudKit takes its iCloud user
// off both shares at once (RemoveCloudKit).
func TestCloudKitRemoveTakesThePhonesParticipant(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := startCloudKitHub(t, func(dir string, _ *ckShares) { linkSharedPhone(t, dir, sharedPhoneID, "_colleague-a") }, nil)
		h.ck.join("_colleague-a", h.zones()...)
		if a, err := h.c.Do(ControlRequest{Op: OpUnlink, Device: sharedPhoneID}); err != nil || !a.OK {
			t.Fatalf("unlink: %+v, %v", a, err)
		}
		for _, zone := range h.zones() {
			eventually(t, "the removal from "+zone, func() bool {
				return h.ck.count("remove_participants:"+zone+":_colleague-a") > 0 && len(h.ck.members(zone)) == 0
			})
		}
	})
}

// The sweep fallback: the removal fails, the Remove still answers OK, the
// mark stays pending, and a later pass's sweep removes the participant and
// clears the mark. Which call meets the failure is a race — the background
// removal, or the sweep of the link check's pass, which then retries after
// 60 s of the hub's clock — so the passes run on the fake clock: each probe
// moves it past any retry and ticks a pass.
func TestCloudKitAFailedRemovalIsLeftToTheSweep(t *testing.T) {
	bubble(t, func(t *testing.T) {
		f := newFakeCadence()
		h := startCloudKitHub(t, func(dir string, _ *ckShares) { linkSharedPhone(t, dir, sharedPhoneID, "_colleague-a") }, f.configure)
		h.ck.join("_colleague-a", h.zones()...)
		removal := "remove_participants:" + h.zones()[0] + ":_colleague-a"
		h.ck.failNext(removal, 1)
		if a, err := h.c.Do(ControlRequest{Op: OpUnlink, Device: sharedPhoneID}); err != nil || !a.OK {
			t.Fatalf("unlink: %+v, %v", a, err)
		}
		if a, err := h.c.Do(ControlRequest{Op: OpUnlink, Device: sharedPhoneID}); err != nil || a.Error != ErrClassNoDevice {
			t.Fatalf("a second unlink: %+v, %v", a, err)
		}
		eventually(t, "the sweep's removal", func() bool {
			if h.ck.count(removal) >= 2 && h.sweepMark() == "0" {
				return true
			}
			h.tickPasses(f, 2*time.Minute) // past the 60 s sweep retry, and an idle pass due
			return false
		})
		for _, z := range h.zones() {
			if got := h.ck.members(z); len(got) != 0 {
				t.Errorf("%s still has %v", z, got)
			}
		}
	})
}

// linkSharedPhone writes a shared-scope linked phone of user into the hub
// dir before the hub runs.
func linkSharedPhone(t *testing.T, dir, id, user string) {
	t.Helper()
	st, err := state.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	sig, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	kx, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	d := state.Device{ID: id, Name: "acme phone", Scope: wire.ScopeShared, LinkedAt: time.Now().UTC(),
		SigningKey: sig, AgreementKey: kx.PublicKey().Bytes(), LinkNonce: "nonce-acme"}
	if err := st.WithTx(context.Background(), func(tx *sql.Tx) error {
		if err := state.LinkDevice(tx, d); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE devices SET user_record_name = ? WHERE device_id = ?`, user, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if devices, err := st.Devices(); err != nil || !slices.ContainsFunc(devices, func(d state.Device) bool { return d.ID == id }) {
		t.Fatalf("devices: %v, %v", devices, err)
	}
}

// TestHubKindOf: a desktop host's live mode is a Mac, every other hub a
// server (#1783).
func TestHubKindOf(t *testing.T) {
	if got := hubKindOf(&Desktop{}); got != wire.HubKindMac {
		t.Fatalf("desktop: %q", got)
	}
	if got := hubKindOf(nil); got != wire.HubKindServer {
		t.Fatalf("headless: %q", got)
	}
}

// TestHandlerDepsServerHostFollowsTheHubKind: the handlers word a
// device_not_allowed refusal for a server hub only when no desktop host runs
// it (#1783, ask #1322).
func TestHandlerDepsServerHostFollowsTheHubKind(t *testing.T) {
	if d := handlerDeps(Options{Desktop: &Desktop{}}, nil, &sources.Set{}, nil, nil, nil, nil); d.ServerHost {
		t.Fatal("a desktop host's hub reads as a server")
	}
	if d := handlerDeps(Options{}, nil, &sources.Set{}, nil, nil, nil, nil); !d.ServerHost {
		t.Fatal("a headless hub reads as a Mac")
	}
}

// TestHandlerDepsCarryWatchman: without it the watchman_* kinds are refused.
func TestHandlerDepsCarryWatchman(t *testing.T) {
	w := &handlers.WatchmanDeps{Workspace: "ws"}
	if d := handlerDeps(Options{Watchman: w}, nil, &sources.Set{}, nil, nil, nil, nil); d.Watchman != w {
		t.Fatalf("Watchman deps %+v", d.Watchman)
	}
}

// TestWatchmanStartCapabilityFollowsTheDeps: the phone offers Start with
// Watchman only to a hub that has Watchman.
func TestWatchmanStartCapabilityFollowsTheDeps(t *testing.T) {
	for name, w := range map[string]*handlers.WatchmanDeps{"on": {Workspace: "ws"}, "off": nil} {
		t.Run(name, func(t *testing.T) {
			r := newChatRigWith(t, policy.MobileAllowed, transport.KindRelay, func(o *Options) { o.Watchman = w })
			if got := r.h.heartbeat(r.st, "Hub").WatchmanStart; got != (w != nil) {
				t.Fatalf("WatchmanStart = %v", got)
			}
		})
	}
}

// nudgeRecorder is a source that records how its kind was nudged.
type nudgeRecorder struct {
	hubslices.Source
	kind hubslices.Kind
	hard []bool
}

func (n *nudgeRecorder) Kind() hubslices.Kind { return n.kind }
func (n *nudgeRecorder) Nudged(hard bool)     { n.hard = append(n.hard, hard) }

// TestEventDeps_NudgeSlicesPublishesNow: a handler's NudgeSlices publishes its
// kinds through the hub's publisher at once; before it exists, nothing.
func TestEventDeps_NudgeSlicesPublishesNow(t *testing.T) {
	r := newChatRig(t, policy.MobileAllowed, transport.KindRelay)
	var deps handlers.Deps
	r.h.eventDeps(&deps)
	if deps.NudgeSlices == nil {
		t.Fatal("no NudgeSlices")
	}
	deps.NudgeSlices([]string{"workbench"})
	named, other := &nudgeRecorder{kind: "workbench"}, &nudgeRecorder{kind: hubslices.KindTuneFeed}
	r.h.pub = hubslices.NewPublisher(hubslices.Config{
		Store: r.st, Transport: r.h.tr, Sealer: secure.NewSealer(r.h.kr),
		DataZone: "data/hubtest-acme", Sources: []hubslices.Source{named, other},
	})
	deps.NudgeSlices([]string{"workbench"})
	if !slices.Equal(named.hard, []bool{true}) || len(other.hard) != 0 {
		t.Fatalf("nudged %v, the other kind %v", named.hard, other.hard)
	}
}

// laneFake is the memfake read the hosted relay's way (an
// actions.EventPuller keeping its own zone tokens), with one zone's next
// page read held: hold arms it, entered closes as that read starts, and
// the read waits for release.
type laneFake struct {
	*memfake.Fake
	mu       sync.Mutex
	tokens   map[string]uint64
	slowZone string
	entered  chan struct{}
	release  chan struct{}
}

func (l *laneFake) hold(zone string) (entered, release chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.slowZone, l.entered, l.release = zone, make(chan struct{}), make(chan struct{})
	return l.entered, l.release
}

func (l *laneFake) Changes(ctx context.Context, zone string, since uint64) (transport.Batch, error) {
	l.mu.Lock()
	slow := zone == l.slowZone
	entered, release := l.entered, l.release
	if slow {
		l.slowZone = ""
	}
	l.mu.Unlock()
	if slow {
		close(entered)
		<-release
	}
	return l.Fake.Changes(ctx, zone, since)
}

func (l *laneFake) OwnWrites(transport.Event) bool { return false }

func (l *laneFake) PullEvent(ctx context.Context, ev transport.Event, apply func(transport.Batch) error) error {
	return l.Pull(ctx, ev.Zone, apply)
}

func (l *laneFake) Pull(ctx context.Context, zone string, apply func(transport.Batch) error) error {
	l.mu.Lock()
	since := l.tokens[zone]
	l.mu.Unlock()
	for {
		b, err := l.Changes(ctx, zone, since)
		if err != nil {
			return err
		}
		if err := apply(b); err != nil {
			return err
		}
		l.mu.Lock()
		l.tokens[zone] = b.NewSeq
		l.mu.Unlock()
		since = b.NewSeq
		if !b.More {
			return nil
		}
	}
}

// TestRuntime_MailboxEventNotQueuedBehindBackstopPass: while the backstop
// pass waits on a slow read of one phone's mailbox, another phone's action
// is read from its mailbox event and applied (the event lane, live link R4)
// before that pass returns.
func TestRuntime_MailboxEventNotQueuedBehindBackstopPass(t *testing.T) {
	bubble(t, func(t *testing.T) { laneWhileBackstopWaits(t, 0) })
}

// TestRuntime_DataZoneEchoesDoNotBlockTheLane: the hub's own data-zone
// writes come back as events (one per slice save); far more of them than
// work() takes while a backstop pass waits never hold up a mailbox event.
func TestRuntime_DataZoneEchoesDoNotBlockTheLane(t *testing.T) {
	bubble(t, func(t *testing.T) { laneWhileBackstopWaits(t, 200) })
}

// laneHub is a hub over a laneFake with a paired phone that can send
// lane_probe (each apply lands on applied) and a second phone, linked
// directly, whose mailbox the backstop pass is reading when it returns:
// that read waits for release.
type laneHub struct {
	e       endToEnd
	lf      *laneFake
	relayID string
	// slowZone is the second phone's mailbox.
	slowZone string
	applied  chan struct{}
	release  chan struct{}
}

func newLaneHub(t *testing.T) laneHub {
	t.Helper()
	h := laneHub{applied: make(chan struct{}, 4)}
	h.e = runEndToEnd(t, "", func(o *Options) {
		newTransport := o.newTransport
		o.newTransport = func(ctx context.Context, id identity.Identity, st *state.Store, zones []string) (transport.Transport, error) {
			tr, err := newTransport(ctx, id, st, zones)
			if err != nil {
				return nil, err
			}
			h.lf = &laneFake{Fake: tr.(*memfake.Fake), tokens: map[string]uint64{}}
			return h.lf, nil
		}
		o.Register = func(d *actions.Dispatcher) {
			d.Register("lane_probe", func(context.Context, actions.Request) actions.Outcome {
				h.applied <- struct{}{}
				return actions.Outcome{Status: wire.StatusApplied}
			}, actions.KindOptions{})
		}
	})
	status, err := ReadStatus(h.e.dir)
	if err != nil {
		t.Fatal(err)
	}
	h.relayID = status.RelayDeviceID
	slow := linkPhoneDirectly(t, h.e.dir) // a second phone, whose mailbox the backstop reads slowly
	var entered chan struct{}
	h.slowZone = transport.MailboxZone(h.relayID, slow.RelayDeviceID())
	entered, h.release = h.lf.hold(h.slowZone)
	<-entered // a backstop pass (the pass ticker's) is reading it
	return h
}

// laneWhileBackstopWaits sends echoes data-zone write events while the
// backstop's read waits, then has the paired phone act: its action must be
// applied before the read is released.
func laneWhileBackstopWaits(t *testing.T, echoes int) {
	h := newLaneHub(t)
	for range echoes {
		h.lf.SendEvent(transport.Event{Zone: transport.DataZone(h.relayID), Seq: 1})
	}
	if _, err := h.e.phone.Act("lane_probe"); err != nil {
		t.Fatal(err)
	}
	<-h.applied // the phone's mailbox event, applied while the pass still waits
	close(h.release)
}

// TestRuntime_EventPassPastTheBatchLimitStaysOnItsMailbox: a mailbox event
// whose pass stops at the batch limit goes on with that mailbox only, on the
// lane, and kicks the worker's pass over the others at once: a slow read of
// another phone's mailbox then waits on the worker, and the phone's next
// action is applied from its event with no wait.
func TestRuntime_EventPassPastTheBatchLimitStaysOnItsMailbox(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newLaneHub(t)
		close(h.release)
		synctest.Wait() // the hub is idle
		// The lane's read of the phone's first action waits while the phone
		// writes past one pass's batch limit.
		entered, release := h.lf.hold(h.e.phone.Zone())
		act := func() {
			t.Helper()
			if _, err := h.e.phone.Act("lane_probe"); err != nil {
				t.Fatal(err)
			}
		}
		act()
		<-entered
		for range actions.BatchLimit {
			act()
		}
		slowRead, slowRelease := h.lf.hold(h.slowZone) // whoever reads the other mailbox next waits
		defer close(slowRelease)
		start := time.Now()
		close(release)
		for range actions.BatchLimit + 1 {
			<-h.applied
		}
		<-slowRead
		if d := time.Since(start); d != 0 {
			t.Fatalf("the pass over the other mailboxes came %s later, want a kick at once", d)
		}
		synctest.Wait()
		act()
		<-h.applied
		if d := time.Since(start); d != 0 {
			t.Fatalf("the phone's next action waited %s behind another mailbox's read", d)
		}
	})
}

// TestRuntime_ReachabilityFollowsEventOrder: a transport error handed to
// work() while a backstop pass runs, then a zone write the lane takes at
// once: the hub reads reachable once work() caught up — the later event
// wins, whichever goroutine handled it.
func TestRuntime_ReachabilityFollowsEventOrder(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newLaneHub(t)
		h.lf.SendEvent(transport.Event{Err: transport.ErrUnavailable})
		h.lf.SendEvent(transport.Event{Zone: transport.DataZone(h.relayID), Seq: 1})
		synctest.Wait()
		close(h.release)
		synctest.Wait()
		if s := h.e.rig.rec.last(); s.Reason != "" {
			t.Fatalf("status %s/%s after the later zone write, want running", s.State, s.Reason)
		}
	})
}
