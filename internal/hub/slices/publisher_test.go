package slices

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/link"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/hub/transport/relay"
	"watchtower/internal/hub/wire"
	"watchtower/internal/logcanary"
)

const testZone = "data/hubtest-acme"

// fakeSource is a settable slice that records when it was read.
type fakeSource struct {
	kind Kind

	mu     sync.Mutex
	items  []Item
	err    error
	calls  []time.Time
	during func() // run inside Items (a mid-cycle event)
}

func (s *fakeSource) Kind() Kind { return s.kind }

func (s *fakeSource) Items(context.Context) ([]Item, error) {
	s.mu.Lock()
	s.calls = append(s.calls, time.Now())
	items, err, during := slices.Clone(s.items), s.err, s.during
	s.mu.Unlock()
	if during != nil {
		during()
	}
	out := make([]Item, len(items))
	for i, it := range items {
		it.Payload = bytes.Clone(it.Payload)
		out[i] = it
	}
	return out, err
}

func (s *fakeSource) set(items ...Item) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items, s.err = items, nil
}

func (s *fakeSource) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

func (s *fakeSource) readTimes() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// rig is one hub: a sidecar, a keyring, a fake transport, a settable clock.
type rig struct {
	t      *testing.T
	st     *state.Store
	kr     *identity.Keyring
	tr     *memfake.Fake
	mu     sync.Mutex
	now    time.Time
	linked bool
}

func newRig(t *testing.T, kind transport.Kind) *rig {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "hub"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	id, err := identity.New()
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, st: st, now: time.Unix(1_800_000_000, 0).UTC(), linked: true}
	if r.kr, err = identity.NewKeyring(id, st, r.clock); err != nil {
		t.Fatalf("NewKeyring: %v", err)
	}
	r.tr = memfake.New(kind, r.clock)
	return r
}

func (r *rig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *rig) advance(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = r.now.Add(d)
}

func (r *rig) setLinked(on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.linked = on
}

func (r *rig) publisher(sources ...Source) *Publisher {
	return r.publisherWith(Config{}, sources...)
}

func (r *rig) publisherWith(c Config, sources ...Source) *Publisher {
	c.Store, c.Sealer, c.DataZone, c.Sources = r.st, secure.NewSealer(r.kr), testZone, sources
	if c.Transport == nil {
		c.Transport = r.tr
	}
	if c.Clock == nil {
		c.Clock = r.clock
	}
	c.Linked = func() (bool, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.linked, nil
	}
	return NewPublisher(c)
}

func (r *rig) cycle(p *Publisher, kinds ...Kind) CycleReport {
	r.t.Helper()
	if len(kinds) == 0 {
		kinds = nil
	}
	rep, err := p.Cycle(context.Background(), kinds)
	if err != nil {
		r.t.Fatalf("Cycle: %v", err)
	}
	return rep
}

// live is the zone's live records by wire name.
func (r *rig) live() map[string][]byte {
	r.t.Helper()
	out := map[string][]byte{}
	var since uint64
	for {
		b, err := r.tr.Changes(context.Background(), testZone, since)
		if err != nil {
			r.t.Fatal(err)
		}
		for _, s := range b.Changed {
			out[s.Name] = s.Envelope
		}
		for _, n := range b.Deleted {
			delete(out, n)
		}
		since = b.NewSeq
		if !b.More {
			return out
		}
	}
}

// opened opens a data record the way the phone does and returns its frame.
func (r *rig) opened(env []byte, wireName string) secure.InnerFrame {
	r.t.Helper()
	_, f, err := secure.OpenSymmetric(env, []secure.EnvelopeClass{secure.ClassData},
		secure.Context{Zone: secure.ZoneData, WireName: wireName}, r.kr.Signer().Public().(ed25519.PublicKey),
		func(h secure.Header) ([]byte, error) { return r.kr.DataKey(h.Epoch) })
	if err != nil {
		r.t.Fatalf("open %s: %v", wireName, err)
	}
	return f
}

func (r *rig) wireName(plain string) string {
	r.t.Helper()
	w, err := secure.NewSealer(r.kr).WireName(secure.ZoneData, plain)
	if err != nil {
		r.t.Fatal(err)
	}
	return w
}

func item(id, payload string) Item { return Item{ID: id, Payload: []byte(payload)} }

func TestUnchangedPayloadIsNotResaved(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "target"}
	src.set(item("1", `{"id":1,"title":"a"}`), item("2", `{"id":2}`))
	p := r.publisher(src)
	if rep := r.cycle(p); rep.Saved != 2 || len(rep.Skipped) != 0 {
		t.Fatalf("first cycle = %+v", rep)
	}
	frames := len(r.tr.Frames())
	r.advance(time.Second)
	if rep := r.cycle(p); rep.Saved != 0 || rep.Deleted != 0 {
		t.Fatalf("unchanged cycle = %+v", rep)
	}
	if got := len(r.tr.Frames()); got != frames {
		t.Fatalf("unchanged cycle saved %d records", got-frames)
	}
	src.set(item("1", `{"id":1,"title":"b"}`), item("2", `{"id":2}`))
	r.advance(time.Second)
	if rep := r.cycle(p); rep.Saved != 1 {
		t.Fatalf("changed cycle = %+v", rep)
	}
	w := r.wireName("target-1")
	env, ok := r.live()[w]
	if !ok {
		t.Fatalf("target-1 not live under %s", w)
	}
	if f := r.opened(env, w); f.Kind != "target" || f.ID != "target-1" || string(f.Payload) != `{"id":1,"title":"b"}` {
		t.Fatalf("frame = %+v", f)
	}
	hashes, err := r.st.SliceHashes("target")
	if err != nil || len(hashes) != 2 || hashes["target-1"].WireName != w {
		t.Fatalf("slice state = %+v %v", hashes, err)
	}
	// A rotation wipes the hashes: the next cycle reseals the window.
	if err := r.kr.Rotate(identity.ReasonManual); err != nil {
		t.Fatal(err)
	}
	r.advance(time.Second)
	if rep := r.cycle(p); rep.Saved != 2 {
		t.Fatalf("cycle after rotation = %+v", rep)
	}
}

func TestGoneRecordIsDeleted(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "target"}
	src.set(item("1", `{"id":1}`), item("2", `{"id":2}`))
	p := r.publisher(src)
	r.cycle(p)
	gone := r.wireName("target-2")
	if _, ok := r.live()[gone]; !ok {
		t.Fatal("target-2 never published")
	}

	// A failing source deletes nothing.
	src.fail(errors.New("boom"))
	r.advance(time.Second)
	if rep := r.cycle(p); rep.Deleted != 0 || !slices.Equal(rep.Failed, []Kind{"target"}) {
		t.Fatalf("failed-source cycle = %+v", rep)
	}

	src.set(item("1", `{"id":1}`))
	r.advance(time.Second)
	if rep := r.cycle(p); rep.Deleted != 1 || rep.Saved != 0 {
		t.Fatalf("cycle = %+v", rep)
	}
	live := r.live()
	if _, ok := live[gone]; ok || len(live) != 1 {
		t.Fatalf("live after delete = %d records, gone still there: %v", len(live), ok)
	}
	hashes, err := r.st.SliceHashes("target")
	if _, ok := hashes["target-2"]; err != nil || ok || len(hashes) != 1 {
		t.Fatalf("slice state = %+v %v", hashes, err)
	}
}

// phone is a linked phone's agreement key.
type phone struct {
	kx *ecdh.PrivateKey
	id secure.ID
}

// linkPhone writes a linked phone with keys into the sidecar.
func (r *rig) linkPhone() phone {
	r.t.Helper()
	_, sig, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		r.t.Fatal(err)
	}
	kx, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		r.t.Fatal(err)
	}
	p := phone{kx: kx, id: secure.DeviceID(sig.Public().(ed25519.PublicKey))}
	nonce := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0xa}, 16))
	if err := r.st.WithTx(context.Background(), func(tx *sql.Tx) error {
		return state.LinkDevice(tx, state.Device{
			ID: p.id.String(), Name: "iPhone", Scope: wire.ScopePrivate, LinkedAt: r.clock(),
			SigningKey: sig.Public().(ed25519.PublicKey), AgreementKey: kx.PublicKey().Bytes(), LinkNonce: nonce,
		})
	}); err != nil {
		r.t.Fatal(err)
	}
	return p
}

func (r *rig) center() *link.Center {
	return link.NewCenter(link.Config{
		Store: r.st, Keys: r.kr, Opener: secure.NewOpener(r.kr, r.kr), Clock: r.clock,
		Host: link.HostInfo{Name: "acme-host", Transports: []string{wire.TransportRelay},
			RelayDeviceID: "relaydeviceidacme", RelayAuthPub: "cmVsYXktYXV0aC1wdWItYWNtZQ"},
	})
}

func TestOnlyUnlinkedKindsWhileNoPhone(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	ph := r.linkPhone()
	target := &fakeSource{kind: "target"}
	target.set(item("1", `{"id":1}`))
	r.setLinked(false)
	p := r.publisher(target, GrantSource(r.center()))

	rep := r.cycle(p)
	if rep.Saved != 1 {
		t.Fatalf("unlinked cycle = %+v", rep)
	}
	if len(target.readTimes()) != 0 {
		t.Fatal("a normal kind was read with no phone linked")
	}
	box := "keybox-" + ph.id.String()
	env, ok := r.live()[box]
	if !ok || len(r.live()) != 1 {
		t.Fatalf("live = %d records, keybox there: %v", len(r.live()), ok)
	}
	hub := r.kr.HubID()
	_, f, err := secure.OpenHPKE(env, secure.ClassKeybox, ph.kx, secure.KeyboxInfo(hub, ph.id),
		secure.Context{Zone: secure.ZoneData, WireName: box}, r.kr.Signer().Public().(ed25519.PublicKey))
	if err != nil {
		t.Fatalf("open keybox: %v", err)
	}
	var kb wire.Keybox
	if err := json.Unmarshal(f.Payload, &kb); err != nil {
		t.Fatal(err)
	}
	if f.ID != "device_grant-"+ph.id.String() || !kb.Grant.Linked || kb.Keys == nil ||
		!slices.Equal(kb.Grant.Transports, []string{wire.TransportRelay}) || kb.Grant.RelayDeviceID != "relaydeviceidacme" ||
		kb.Grant.RelayAuthPub != "cmVsYXktYXV0aC1wdWItYWNtZQ" || kb.Grant.OrderedActions == nil || *kb.Grant.OrderedActions != 1 {
		t.Fatalf("keybox = %s %+v", f.ID, kb.Grant)
	}

	// The first cycle that sees a phone diffs every kind, whatever it was asked.
	r.setLinked(true)
	r.advance(time.Second)
	if rep := r.cycle(p, KindDeviceGrant); rep.Saved != 1 {
		t.Fatalf("newly linked cycle = %+v", rep)
	}
	if _, ok := r.live()[r.wireName("target-1")]; !ok {
		t.Fatal("target not published once a phone is linked")
	}
	// Then a cycle diffs only what it is asked.
	target.set(item("1", `{"id":1,"v":2}`))
	r.advance(time.Second)
	if rep := r.cycle(p, KindDeviceGrant); rep.Saved != 0 {
		t.Fatalf("device_grant-only cycle = %+v", rep)
	}
}

func TestAKindIsSavedAtMostOncePerSpacing(t *testing.T) {
	if RelaySpacing != 150*time.Millisecond || CloudKitSpacing != 2*time.Second {
		t.Fatalf("spacing constants = %v / %v", RelaySpacing, CloudKitSpacing)
	}
	for _, tc := range []struct {
		kind    transport.Kind
		spacing time.Duration
	}{{transport.KindRelay, RelaySpacing}, {transport.KindCloudKit, CloudKitSpacing}} {
		t.Run(string(tc.kind), func(t *testing.T) {
			r := newRig(t, tc.kind)
			src := &fakeSource{kind: "target"}
			src.set(item("1", `{"v":1}`))
			p := r.publisher(src)
			start := r.clock()
			if rep := r.cycle(p); rep.Saved != 1 {
				t.Fatalf("first = %+v", rep)
			}
			src.set(item("1", `{"v":2}`))
			r.advance(tc.spacing - time.Millisecond)
			rep := r.cycle(p)
			if rep.Saved != 0 || !rep.Deferred["target"].Equal(start.Add(tc.spacing)) {
				t.Fatalf("within spacing = %+v", rep)
			}
			r.advance(time.Millisecond)
			if rep := r.cycle(p); rep.Saved != 1 || len(rep.Deferred) != 0 {
				t.Fatalf("at spacing = %+v", rep)
			}
		})
	}
}

// fakeTime is Run's clock and timers under the test's control.
type fakeTime struct {
	mu     sync.Mutex
	now    time.Time
	timers map[int]fakeTimer
	nextID int
	armed  int
	// armedCh is closed (and replaced) on every arm: waitArmed blocks on it.
	armedCh chan struct{}
	// woken reports a wake already pending for the driven Run (nil: never).
	// An arm made while one is pending is not counted: the pending wake
	// makes Run's select return without sleeping (on the wake, or on a
	// d<=0 timer with the wake still queued), so an uncounted arm is always
	// followed by another arm, and only an arm with no wake pending is a
	// settled sleep. Run pokes itself from inside its own cycle: a kind
	// turning stuck or recovering marks the heartbeat dirty
	// (noteKindOutcome, stuck.go), and the alerts re-signalled after a
	// transport switch mark the ask alerts dirty (PublishSoon in
	// publisher.go). A settle counting that arm let a step advance the
	// clock while no timer was armed (#1918).
	woken func() bool
}

type fakeTimer struct {
	at time.Time
	ch chan time.Time
}

func newFakeTime() *fakeTime {
	return &fakeTime{now: time.Unix(1_800_000_000, 0).UTC(), timers: map[int]fakeTimer{}, armedCh: make(chan struct{})}
}

func (f *fakeTime) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fakeTime) Timer(d time.Duration) (<-chan time.Time, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch := make(chan time.Time, 1)
	id := f.nextID
	f.nextID++
	if f.woken == nil || !f.woken() {
		f.armed++
		close(f.armedCh)
		f.armedCh = make(chan struct{})
	}
	if d <= 0 {
		ch <- f.now
	} else {
		f.timers[id] = fakeTimer{at: f.now.Add(d), ch: ch}
	}
	return ch, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.timers, id)
	}
}

// drive puts p's Run on f: its monotonic clock and timers, and a pending
// wake keeps an arm from counting as settled. Called before Run starts.
func (f *fakeTime) drive(p *Publisher) {
	p.mono, p.timer = f.Now, f.Timer
	f.woken = func() bool { return len(p.wake) > 0 }
}

func (f *fakeTime) armedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.armed
}

// waitArmed blocks until more than n timers were armed with no wake pending
// (an event wait: a hang is bounded by go test -timeout).
func (f *fakeTime) waitArmed(n int) {
	for {
		f.mu.Lock()
		armed, ch := f.armed, f.armedCh
		f.mu.Unlock()
		if armed > n {
			return
		}
		<-ch
	}
}

// advance moves the clock and fires the timers due; true when one fired.
func (f *fakeTime) advance(d time.Duration) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
	fired := false
	for id, t := range f.timers {
		if !t.at.After(f.now) {
			t.ch <- f.now
			delete(f.timers, id)
			fired = true
		}
	}
	return fired
}

// runner drives p.Run on a fake clock, one settled step at a time: every
// step waits until Run has gone back to sleep on a new timer.
type runner struct {
	t  *testing.T
	ft *fakeTime
	p  *Publisher
}

func (r *rig) runFake(sources ...Source) *runner {
	r.t.Helper()
	ft := newFakeTime()
	p := r.publisherWith(Config{Clock: ft.Now}, sources...)
	ft.drive(p)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	r.t.Cleanup(func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			r.t.Errorf("Run = %v", err)
		}
	})
	ru := &runner{t: r.t, ft: ft, p: p}
	ru.settle(0) // the full cycle at start
	return ru
}

// settle waits until Run armed more than n timers.
func (ru *runner) settle(n int) {
	ru.ft.waitArmed(n)
}

func (ru *runner) publishSoon(k Kind) {
	n := ru.ft.armedCount()
	ru.p.PublishSoon(k)
	ru.settle(n)
}

// step advances the fake clock and lets Run handle what fell due.
func (ru *runner) step(d time.Duration) {
	n := ru.ft.armedCount()
	if ru.ft.advance(d) {
		ru.settle(n)
	}
}

func TestDebounceCoalescesBurst(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "target"}
	src.set(item("1", `{"v":1}`))
	ru := r.runFake(src)
	if n := len(src.readTimes()); n != 1 {
		t.Fatalf("start read %d times", n)
	}
	for range 5 {
		ru.publishSoon("target")
		ru.step(20 * time.Millisecond)
	}
	if n := len(src.readTimes()); n != 1 {
		t.Fatalf("read %d times inside the burst", n)
	}
	ru.step(MaxDebounceWait - 100*time.Millisecond) // the window counts from the first mark
	ru.step(Debounce)
	if n := len(src.readTimes()); n != 2 {
		t.Fatalf("source read %d times after a burst, want 1 + 1", n)
	}
}

func TestDebounceMaxWaitBoundsAContinuousBurst(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "target"}
	src.set(item("1", `{"v":1}`))
	ru := r.runFake(src)
	last, reads, cycles := ru.ft.Now(), 1, 0
	for range 30 { // PublishSoon every 100 ms for 3 s: the trailing debounce never comes
		ru.publishSoon("target")
		ru.step(100 * time.Millisecond)
		if n := len(src.readTimes()); n > reads {
			reads, cycles, last = n, cycles+1, ru.ft.Now()
		}
		if gap := ru.ft.Now().Sub(last); gap > MaxDebounceWait {
			t.Fatalf("a dirty kind waited %v, more than %v", gap, MaxDebounceWait)
		}
	}
	if cycles < 3 {
		t.Fatalf("%d cycles in a 3 s burst, want one every %v", cycles, MaxDebounceWait)
	}
}

// A failed save is retried after RetryFirst, then after a doubled delay,
// well before the full diff.
func TestFailedSaveIsRetriedWithBackoff(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	r.tr.FailNext("save", transport.ErrUnavailable)
	r.tr.FailNext("save", transport.ErrUnavailable)
	src := &fakeSource{kind: "owner_ask"}
	src.set(item("1", `{"id":1}`))
	ru := r.runFake(src)
	w := r.wireName("owner_ask-1")
	if _, ok := r.live()[w]; ok {
		t.Fatal("saved through a failing transport")
	}
	ru.step(RetryFirst) // second attempt fails: the next waits 2 s
	if n := len(src.readTimes()); n != 2 {
		t.Fatalf("read %d times after the first retry", n)
	}
	ru.step(RetryFirst)
	if n := len(src.readTimes()); n != 2 {
		t.Fatalf("retried before the doubled delay: %d reads", n)
	}
	ru.step(RetryFirst)
	if _, ok := r.live()[w]; !ok {
		t.Fatal("owner_ask not published by the retry")
	}
	if RetryFirst != time.Second || RetryMax != 10*time.Second {
		t.Fatalf("retry bounds = %v / %v", RetryFirst, RetryMax)
	}
}

// An arm made while a wake is pending for the driven Publisher is no
// settled sleep and is not counted; once the wake is drained, the next arm
// counts (#1918).
func TestFakeTimeSkipsArmWithWakePending(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	ft := newFakeTime()
	p := r.publisher()
	ft.drive(p)
	p.poke()
	_, stop := ft.Timer(time.Second)
	stop()
	if n := ft.armedCount(); n != 0 {
		t.Fatalf("an arm with a wake pending counted: armed = %d", n)
	}
	<-p.wake
	_, stop = ft.Timer(time.Second)
	stop()
	if n := ft.armedCount(); n != 1 {
		t.Fatalf("an arm with no wake pending: armed = %d, want 1", n)
	}
}

func TestFailedSourceIsRetried(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "permission_request"}
	src.set(item("1", `{"id":1}`))
	src.fail(errors.New("db busy"))
	ru := r.runFake(src)
	src.set(item("1", `{"id":1}`))
	ru.step(RetryFirst)
	if _, ok := r.live()[r.wireName("permission_request-1")]; !ok {
		t.Fatal("kind with a failed source not retried")
	}
}

// An unavailable transport leaves the failing kind and every kind after it
// unfinished (a refused record leaves only its kind: partial_cycle_test.go).
func TestCycleReportsUnfinishedKinds(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	ask, target := &fakeSource{kind: "owner_ask"}, &fakeSource{kind: "target"}
	ask.set(item("1", `{"id":1}`))
	target.set(item("1", `{"id":1}`))
	r.tr.FailNext("save", transport.ErrUnavailable)
	rep, err := r.publisher(target, ask).Cycle(context.Background(), nil)
	if !errors.Is(err, transport.ErrUnavailable) || !slices.Equal(rep.Unfinished, []Kind{"owner_ask", "target"}) {
		t.Fatalf("Cycle = %+v %v", rep, err)
	}
}

func TestOversizedRecordIsSkippedAndLogged(t *testing.T) {
	sink := logcanary.Capture(t)
	r := newRig(t, transport.KindRelay)
	canary := logcanary.Text("target.title")
	big := `{"title":"` + canary + strings.Repeat("a", secure.MaxEnvelopeBytes) + `"}`
	src := &fakeSource{kind: "target"}
	src.set(item("big", big), item("1", `{"title":"`+canary+`"}`))
	p := r.publisher(src)
	rep := r.cycle(p)
	if rep.Saved != 1 || !slices.Equal(rep.Skipped, []string{"target-big"}) {
		t.Fatalf("cycle = %+v", rep)
	}
	if _, ok := r.live()[r.wireName("target-big")]; ok {
		t.Fatal("oversized record saved")
	}
	hashes, _ := r.st.SliceHashes("target")
	if _, ok := hashes["target-big"]; ok {
		t.Fatal("oversized record hashed: it would never be retried")
	}
	if n := strings.Count(sink.String(), "target-big"); n != 1 || !strings.Contains(sink.String(), "oversized") {
		t.Fatalf("log = %q", sink.String())
	}
	// Unchanged, it is skipped again without another line; shrunk, it goes.
	r.advance(time.Second)
	r.cycle(p)
	if n := strings.Count(sink.String(), "target-big"); n != 1 {
		t.Fatalf("logged %d times for one payload", n)
	}
	src.set(item("big", `{"title":"small"}`), item("1", `{"title":"`+canary+`"}`))
	r.advance(time.Second)
	if rep := r.cycle(p); rep.Saved != 1 {
		t.Fatalf("shrunk cycle = %+v", rep)
	}
	sink.AssertClean(t)
}

// A rotation committed while a kind is sealed records nothing; the next
// cycle reseals under the new epoch.
func TestRotationMidCycleRecordsNothing(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "target"}
	src.set(item("1", `{"v":1}`))
	src.during = func() {
		src.mu.Lock()
		src.during = nil
		src.mu.Unlock()
		if err := r.kr.Rotate(identity.ReasonManual); err != nil {
			t.Error(err)
		}
	}
	p := r.publisher(src)
	if rep := r.cycle(p); !rep.Aborted || rep.Saved != 0 {
		t.Fatalf("cycle = %+v", rep)
	}
	if hashes, _ := r.st.SliceHashes("target"); len(hashes) != 0 {
		t.Fatalf("hashes recorded across a rotation: %+v", hashes)
	}
	r.advance(time.Second)
	if rep := r.cycle(p); rep.Saved != 1 || rep.Aborted {
		t.Fatalf("next cycle = %+v", rep)
	}
}

func TestNoKeysPublishesNothing(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	if err := r.st.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM hub_epochs`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	src := &fakeSource{kind: "target"}
	src.set(item("1", `{"v":1}`))
	if _, err := r.publisher(src).Cycle(context.Background(), nil); !errors.Is(err, ErrNoKeys) {
		t.Fatalf("Cycle = %v, want ErrNoKeys", err)
	}
	if len(r.tr.Frames()) != 0 {
		t.Fatal("published without keys")
	}
}

// outcomeTransport is the fake refusing single records in their outcomes (as
// the CloudKit bridge does): each wire name of refuse with its error, on a
// Save and on a Delete, the rest handled by the fake. before runs at the
// start of each Save.
type outcomeTransport struct {
	*memfake.Fake
	refuse map[string]error
	before func()
}

func (t *outcomeTransport) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	if t.before != nil {
		t.before()
	}
	outs := make([]transport.Outcome, len(items))
	var (
		rest []transport.SaveItem
		at   []int
	)
	for i, it := range items {
		if err, ok := t.refuse[it.Record.WireName()]; ok {
			outs[i] = transport.Outcome{Refused: err}
			continue
		}
		rest, at = append(rest, it), append(at, i)
	}
	if len(rest) == 0 {
		return outs, nil
	}
	saved, err := t.Fake.Save(ctx, rest)
	if err != nil {
		return nil, err
	}
	for j, o := range saved {
		outs[at[j]] = o
	}
	return outs, nil
}

// #3866: a save that refuses every record `unavailable` is the transport not
// answering: the cycle stops at that kind, the later ones are not read, and
// all of them wait for the backed-off retry.
func TestEveryRecordRefusedUnavailableStopsTheCycle(t *testing.T) {
	// The heartbeat's save is its one record, so its refusal stops the cycle
	// at the first kind.
	for _, first := range []Kind{"owner_ask", KindHeartbeat} {
		t.Run(string(first), func(t *testing.T) {
			r := newRig(t, transport.KindRelay)
			a, later := &fakeSource{kind: first}, &fakeSource{kind: "target"}
			if first == KindHeartbeat {
				a.set(item("", `{"v":1}`))
			} else {
				a.set(item("1", `{"id":1}`), item("2", `{"id":2}`))
			}
			later.set(item("1", `{"id":1}`))
			r.tr.RefuseWrites(testZone, transport.ErrUnavailable)
			rep, err := r.publisher(later, a).Cycle(context.Background(), nil)
			if !errors.Is(err, transport.ErrUnavailable) || !errors.Is(rep.Stop, transport.ErrUnavailable) {
				t.Fatalf("Cycle = %+v, %v; want a cycle-wide unavailable stop", rep, err)
			}
			if !slices.Equal(rep.Unfinished, []Kind{first, "target"}) || len(rep.Skipped) != 0 || rep.Saved != 0 {
				t.Errorf("Cycle = %+v", rep)
			}
			if n := len(later.readTimes()); n != 0 {
				t.Errorf("the later kind was read %d times", n)
			}
		})
	}

	// The error reaches OnError and callers: it carries the refusal's class,
	// never the transport's own text.
	t.Run("the error has no transport text", func(t *testing.T) {
		r := newRig(t, transport.KindRelay)
		ask := &fakeSource{kind: "owner_ask"}
		ask.set(item("1", `{"id":1}`))
		const canary = "transport-text-canary"
		r.tr.RefuseWrites(testZone, fmt.Errorf("%s: %w", canary, transport.ErrUnavailable))
		_, err := r.publisher(ask).Cycle(context.Background(), nil)
		if !errors.Is(err, transport.ErrUnavailable) {
			t.Fatalf("Cycle = %v, want unavailable", err)
		}
		if strings.Contains(err.Error(), canary) {
			t.Errorf("the error carries the transport's text: %v", err)
		}
	})

	t.Run("Run backs off", func(t *testing.T) {
		r := newRig(t, transport.KindRelay)
		ask, target := &fakeSource{kind: "owner_ask"}, &fakeSource{kind: "target"}
		ask.set(item("1", `{"id":1}`))
		target.set(item("1", `{"id":1}`))
		r.tr.RefuseWrites(testZone, transport.ErrUnavailable)
		ru := r.runFake(ask, target)
		wantReads := func(what string, asks, targets int) {
			t.Helper()
			if a, g := len(ask.readTimes()), len(target.readTimes()); a != asks || g != targets {
				t.Fatalf("%s: owner_ask read %d times, target %d; want %d and %d", what, a, g, asks, targets)
			}
		}
		wantReads("first cycle", 1, 0)
		ru.step(RetryFirst)
		wantReads("first retry", 2, 0)
		ru.step(RetryFirst)
		wantReads("within the doubled wait", 2, 0)
		ru.step(RetryFirst)
		wantReads("second retry", 3, 0)
		r.tr.RefuseWrites(testZone, nil)
		ru.step(4 * RetryFirst)
		wantReads("once the transport answers", 4, 1)
		if len(r.live()) != 2 {
			t.Fatalf("%d records live, want both", len(r.live()))
		}
	})
}

func (t *outcomeTransport) Delete(ctx context.Context, zone string, items []transport.DeleteItem) ([]transport.Outcome, error) {
	outs := make([]transport.Outcome, len(items))
	for i, it := range items {
		if err, ok := t.refuse[it.Name]; ok {
			outs[i] = transport.Outcome{Refused: err}
			continue
		}
		out, err := t.Fake.Delete(ctx, zone, []transport.DeleteItem{it})
		if err != nil {
			return nil, err
		}
		outs[i] = out[0]
	}
	return outs, nil
}

// wantRefusedWhole checks a cycle over kinds first and "target" stopped at
// first by a write refused whole, whose error names the record refused first.
func wantRefusedWhole(t *testing.T, rep CycleReport, err error, first Kind, record string) {
	t.Helper()
	if !errors.Is(err, transport.ErrUnavailable) || !errors.Is(rep.Stop, transport.ErrUnavailable) {
		t.Fatalf("Cycle = %+v, %v; want a cycle-wide unavailable stop", rep, err)
	}
	if !slices.Equal(rep.Unfinished, []Kind{first, "target"}) || len(rep.Skipped) != 0 {
		t.Errorf("Cycle = %+v", rep)
	}
	if rep.FirstRefused != record || !strings.Contains(err.Error(), "record "+record+" ") {
		t.Errorf("first refused %q in %q, want %s", rep.FirstRefused, err, record)
	}
}

// #3866: a delete refused `unavailable` for every record stops the cycle as
// a save does; the records stay known, so the next cycle deletes them.
func TestEveryDeleteRefusedUnavailableStopsTheCycle(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	ask, target := &fakeSource{kind: "owner_ask"}, &fakeSource{kind: "target"}
	ask.set(item("1", `{"id":1}`), item("2", `{"id":2}`))
	tr := &outcomeTransport{Fake: r.tr, refuse: map[string]error{}}
	p := r.publisherWith(Config{Transport: tr}, ask, target)
	r.cycle(p)
	ask.set()
	target.set(item("1", `{"id":1}`))
	tr.refuse[r.wireName("owner_ask-1")] = transport.ErrUnavailable
	tr.refuse[r.wireName("owner_ask-2")] = transport.ErrUnavailable
	r.advance(time.Second)
	rep, err := p.Cycle(context.Background(), nil)
	wantRefusedWhole(t, rep, err, "owner_ask", "owner_ask-1")

	delete(tr.refuse, r.wireName("owner_ask-1"))
	r.advance(time.Second)
	if rep := r.cycle(p); rep.Deleted != 1 || rep.Saved != 1 || !slices.Equal(rep.Skipped, []string{"owner_ask-2"}) {
		t.Fatalf("one delete refused = %+v, want it skipped and the cycle done", rep)
	}
}

// #3866: signals refused `unavailable` one and all stop the cycle. Their
// alerts are not recorded, so the next cycle writes both again; an alert of
// the same save that needed no signal is.
func TestEverySignalRefusedUnavailableStopsTheCycle(t *testing.T) {
	r := newRig(t, transport.KindCloudKit)
	alert, target := &fakeSource{kind: KindAskAlert}, &fakeSource{kind: "target"}
	alert.set(alertItem(t, "ask-1", "x"))
	tr := &outcomeTransport{Fake: r.tr, refuse: map[string]error{}}
	p := r.publisherWith(Config{Transport: tr}, alert, target)
	r.cycle(p)
	before, err := r.st.SliceHashes(string(KindAskAlert))
	if err != nil {
		t.Fatal(err)
	}
	alert.set(alertItem(t, "ask-1", "changed"), alertItem(t, "ask-2", "x"))
	target.set(item("1", `{"id":1}`))
	signal := secure.SignalName(r.wireName("ask_alert-ask-2"))
	tr.refuse[signal] = transport.ErrUnavailable
	r.advance(CloudKitSpacing)
	rep, err := p.Cycle(context.Background(), nil)
	wantRefusedWhole(t, rep, err, KindAskAlert, "ask_alert-ask-2")
	hashes, err := r.st.SliceHashes(string(KindAskAlert))
	if err != nil || len(hashes) != 1 || hashes["ask_alert-ask-1"].Hash == before["ask_alert-ask-1"].Hash {
		t.Errorf("slice state = %+v, %v; want the changed alert alone recorded", hashes, err)
	}

	delete(tr.refuse, signal)
	r.advance(CloudKitSpacing)
	if rep := r.cycle(p); rep.Saved != 2 || r.signalCount() != 2 {
		t.Fatalf("after the refusal = %+v, %d signals; want ask-2 with its signal and the target", rep, r.signalCount())
	}
}

// #1872: the relay's own failure of an op is `unavailable` and not
// cycle-wide, whichever place it has among the outcomes.
func TestRelayInternalOutcomesDoNotStopTheCycle(t *testing.T) {
	for name, refuse := range map[string][2]error{
		"first": {relay.ErrRelayInternal, transport.ErrUnavailable},
		"last":  {transport.ErrUnavailable, relay.ErrRelayInternal},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, transport.KindRelay)
			ask, target := &fakeSource{kind: "owner_ask"}, &fakeSource{kind: "target"}
			ask.set(item("1", `{"id":1}`), item("2", `{"id":2}`))
			target.set(item("1", `{"id":1}`))
			tr := &outcomeTransport{Fake: r.tr, refuse: map[string]error{
				r.wireName("owner_ask-1"): refuse[0], r.wireName("owner_ask-2"): refuse[1]}}
			if rep := r.cycle(r.publisherWith(Config{Transport: tr}, ask, target)); rep.Saved != 1 || len(rep.Skipped) != 2 {
				t.Errorf("Cycle = %+v, want the target saved and both asks skipped", rep)
			}
		})
	}
}

// The publisher's failure line names the record a write refused whole began
// with.
func TestRefusedWholeIsLoggedWithItsRecord(t *testing.T) {
	logs := logcanary.Capture(t)
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "target"}
	src.set(item("1", `{"id":1}`))
	r.tr.RefuseWrites(testZone, transport.ErrUnavailable)
	r.runFake(src)
	if want := "first refused: record target-1"; !strings.Contains(logs.String(), want) {
		t.Errorf("no %q in the hub log:\n%s", want, logs)
	}
}

// A write refused whole is logged beside an earlier failed call of the same
// class: the record it names is not held back as a repeat of that line.
func TestRefusedWholeIsLoggedAfterAFailedCallOfItsClass(t *testing.T) {
	logs := logcanary.Capture(t)
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "target"}
	src.set(item("1", `{"id":1}`))
	r.tr.FailNext("save", transport.ErrUnavailable)
	ru := r.runFake(src)
	const failed, first = "publish cycle failed (unavailable: untyped)", "; first refused: record target-1"
	if got := logs.String(); strings.Count(got, failed) != 1 || strings.Contains(got, first) {
		t.Fatalf("after the failed call:\n%s", got)
	}
	r.tr.RefuseWrites(testZone, transport.ErrUnavailable)
	ru.step(RetryFirst)
	if got := logs.String(); strings.Count(got, failed+first) != 1 {
		t.Errorf("no %q in the hub log:\n%s", failed+first, got)
	}
}

// A save with any record saved, or refused for another reason, keeps the
// per-record path: the refused records are skipped and the cycle goes on.
func TestASaveNotWhollyUnavailableGoesOn(t *testing.T) {
	for name, refuse := range map[string][2]error{
		"one unavailable, one saved":          {transport.ErrUnavailable, nil},
		"every record another reason":         {transport.ErrForbidden, transport.ErrForbidden},
		"one unavailable, one another reason": {transport.ErrUnavailable, transport.ErrRecordTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, transport.KindRelay)
			tr := &outcomeTransport{Fake: r.tr, refuse: map[string]error{}}
			want := []string{}
			for i, err := range refuse {
				if plain := fmt.Sprintf("owner_ask-%d", i+1); err != nil {
					tr.refuse[r.wireName(plain)] = err
					want = append(want, plain)
				}
			}
			ask, target := &fakeSource{kind: "owner_ask"}, &fakeSource{kind: "target"}
			ask.set(item("1", `{"id":1}`), item("2", `{"id":2}`))
			target.set(item("1", `{"id":1}`))
			rep := r.cycle(r.publisherWith(Config{Transport: tr}, ask, target))
			if !slices.Equal(rep.Skipped, want) || len(rep.Unfinished) != 0 || rep.Stop != nil {
				t.Errorf("Cycle = %+v, want %v skipped", rep, want)
			}
			if _, ok := r.live()[r.wireName("target-1")]; !ok {
				t.Error("the later kind was not saved")
			}
		})
	}
}

// A kind the transport refused whole is not counted as republished after a
// rotation: the republish waits and counts it when it goes.
func TestRepublishWaitsForAKindRefusedUnavailable(t *testing.T) {
	logs := logcanary.Capture(t)
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "target"}
	src.set(item("1", `{"id":1}`))
	p := r.publisher(src)
	r.cycle(p)
	if err := r.kr.Rotate(identity.ReasonManual); err != nil {
		t.Fatal(err)
	}
	r.tr.RefuseWrites(testZone, transport.ErrUnavailable)
	r.advance(time.Second)
	if _, err := p.Cycle(context.Background(), nil); !errors.Is(err, transport.ErrUnavailable) {
		t.Fatalf("Cycle = %v", err)
	}
	line := regexp.MustCompile(`hub: rotation republish: .*`)
	if got := line.FindAllString(logs.String(), -1); len(got) != 0 {
		t.Fatalf("republish lines %q while the kind was refused", got)
	}
	r.tr.RefuseWrites(testZone, nil)
	r.advance(time.Second)
	r.cycle(p)
	got := line.FindAllString(logs.String(), -1)
	if len(got) != 1 || !strings.HasPrefix(got[0], "hub: rotation republish: complete, 1 records,") {
		t.Fatalf("republish lines %q, want one complete line with 1 record", got)
	}
}

// A pause that lands during a save refused whole: PauseFor returns, the
// refusal keeps its error (as a whole-call one does), nothing is recorded and
// the resume's diff saves every kind.
func TestPauseDuringASaveRefusedUnavailable(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	ask, target := &fakeSource{kind: "owner_ask"}, &fakeSource{kind: "target"}
	ask.set(item("1", `{"id":1}`))
	target.set(item("1", `{"id":1}`))
	tr := &outcomeTransport{Fake: r.tr, refuse: map[string]error{r.wireName("owner_ask-1"): transport.ErrUnavailable}}
	var p *Publisher
	during, paused := pauseOnce(&p)
	tr.before = during
	p = r.publisherWith(Config{Transport: tr}, ask, target)
	rep, err := p.Cycle(context.Background(), nil)
	<-paused
	if !errors.Is(err, transport.ErrUnavailable) || !slices.Equal(rep.Unfinished, []Kind{"owner_ask", "target"}) {
		t.Fatalf("Cycle = %+v, %v", rep, err)
	}
	if n := len(target.readTimes()); n != 0 {
		t.Errorf("the later kind was read %d times", n)
	}
	if hashes, err := r.st.SliceHashes("owner_ask"); err != nil || len(hashes) != 0 {
		t.Errorf("slice state = %+v, %v; want nothing recorded", hashes, err)
	}
	delete(tr.refuse, r.wireName("owner_ask-1"))
	p.ResumeFor("switch")
	if rep := r.cycle(p); rep.Saved != 2 {
		t.Fatalf("after the resume = %+v", rep)
	}
}

// Item.ReadAt is not part of the published hash: a later read of the same
// bytes saves nothing.
func TestReadAtIsNotPartOfThePublishedHash(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "target"}
	it := item("1", `{"id":1}`)
	it.ReadAt = r.clock()
	src.set(it)
	p := r.publisher(src)
	if rep := r.cycle(p); rep.Saved != 1 {
		t.Fatalf("first cycle = %+v", rep)
	}
	frames := len(r.tr.Frames())
	r.advance(time.Second)
	it = item("1", `{"id":1}`)
	it.ReadAt = r.clock()
	src.set(it)
	if rep := r.cycle(p); rep.Saved != 0 || rep.Deleted != 0 || len(r.tr.Frames()) != frames {
		t.Fatalf("a newer ReadAt alone: cycle = %+v", rep)
	}
}
