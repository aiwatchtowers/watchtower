package switcher_test

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/secure"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/switcher"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/logcanary"
)

const (
	kindAsk         hubslices.Kind = "owner_ask"
	kindBoardTarget hubslices.Kind = "workbench_target"
)

// stall blocks the first call made after arm until that call's context ends,
// as a read or a write on a starved or silent Mac does, or until release is
// closed (a call that answers late).
type stall struct {
	release chan struct{} // nil: the call never answers

	mu    sync.Mutex
	armed bool
	hit   bool
	ended error // the stalled call's context error, nil if it answered
}

func (s *stall) arm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armed = true
}

func (s *stall) wait(ctx context.Context) error {
	s.mu.Lock()
	first := s.armed
	s.armed, s.hit = false, s.hit || first
	s.mu.Unlock()
	if !first {
		return nil
	}
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
	}
	s.mu.Lock()
	s.ended = ctx.Err()
	s.mu.Unlock()
	return ctx.Err()
}

func (s *stall) state() (hit bool, ended error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hit, s.ended
}

// stallSource is one kind of one record whose read can stall.
type stallSource struct {
	kind  hubslices.Kind
	stall *stall

	mu      sync.Mutex
	payload string
}

func (s *stallSource) Kind() hubslices.Kind { return s.kind }

func (s *stallSource) Items(ctx context.Context) ([]hubslices.Item, error) {
	if err := s.stall.wait(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return []hubslices.Item{{ID: "1", Payload: []byte(s.payload)}}, nil
}

func (s *stallSource) set(payload string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.payload = payload
}

// stallSaves is the publisher's transport: a Save can stall.
type stallSaves struct {
	transport.Transport
	stall *stall
}

func (t stallSaves) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	if err := t.stall.wait(ctx); err != nil {
		return nil, err
	}
	return t.Transport.Save(ctx, items)
}

// midCycle is a world with a real publisher run over three kinds of one
// record each, in publish order: the asks, the phone's device_grant and
// workbench_target. The first two are urgent, so each goes in a save of its
// own on the relay too.
type midCycle struct {
	t     *testing.T
	w     *world
	logs  *logcanary.Sink
	phone string
	pub   *hubslices.Publisher

	ask, target *stallSource
	save        *stall
}

// newMidCycle starts the publisher, lets its first full diff publish on
// CloudKit and waits past the spacing. Call it inside a synctest bubble.
func newMidCycle(t *testing.T) *midCycle {
	t.Helper()
	m := &midCycle{t: t, logs: logcanary.Capture(t), w: virtualWorld(t), save: &stall{}}
	w := m.w
	// The production old-side timeout, not the rig's short one.
	w.rebuild(func(c *switcher.Config) { c.OldSideTimeout = 0 })
	m.phone = w.addPhone(true).ID().String()
	m.ask = &stallSource{kind: kindAsk, stall: &stall{}, payload: `{"v":1}`}
	m.target = &stallSource{kind: kindBoardTarget, stall: &stall{}, payload: `{"v":1}`}
	start := time.Now()
	m.pub = hubslices.NewPublisher(hubslices.Config{
		Store: w.st, Transport: stallSaves{Transport: w.sw.Front(), stall: m.save},
		Sealer: w.cfg.Actions.Sealer, DataZone: transport.DataZone(hubRelayID),
		Sources: []hubslices.Source{hubslices.GrantSource(w.center), m.ask, m.target},
		Clock:   func() time.Time { return w.clock().Add(time.Since(start)) },
	})
	w.sw.SetPublisher(m.pub)
	ctx, cancel := context.WithCancel(w.ctx)
	done := make(chan error, 1)
	go func() { done <- m.pub.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run ended with %v", err)
		}
	})

	synctest.Wait()
	m.wantResealed(w.ckFake, 3)
	m.pastSpacing()
	return m
}

// pastSpacing moves the bubble's clock 5 s, more than either transport's
// spacing between two writes of one kind (CloudKit's is the longer, 2 s), so
// a kind the publisher deferred goes, and waits for it to settle. It is far
// below the 60 s full diff, which would hide a missed one.
func (m *midCycle) pastSpacing() {
	time.Sleep(5 * time.Second)
	synctest.Wait()
}

// stick starts a cycle over the two source kinds and returns once it is
// stuck in s.
func (m *midCycle) stick(s *stall) {
	m.t.Helper()
	s.arm()
	m.pub.PublishNow(kindAsk, kindBoardTarget)
	m.wantStuck(s)
}

func (m *midCycle) wantStuck(s *stall) {
	m.t.Helper()
	synctest.Wait()
	if hit, ended := s.state(); !hit || ended != nil {
		m.t.Fatalf("no cycle is stuck: hit %v, ended %v", hit, ended)
	}
}

// switchTo asks for target and carries the switch out; took is the bubble
// time Step needed.
func (m *midCycle) switchTo(target transport.Kind) (took time.Duration) {
	m.t.Helper()
	m.request(target)
	asked := time.Now()
	if err := m.w.sw.Step(m.w.ctx); err != nil {
		m.t.Fatal(err)
	}
	took = time.Since(asked)
	m.w.wantActive(target)
	return took
}

func (m *midCycle) request(target transport.Kind) {
	m.t.Helper()
	w := m.w
	if err := w.sw.Request(w.ctx, w.sw.Active().Kind(), m.phone, target, ""); err != nil {
		m.t.Fatal(err)
	}
}

// wantResealed checks how many of the three records f itself holds sealed in
// the current epoch.
func (m *midCycle) wantResealed(f *memfake.Fake, want int) {
	m.t.Helper()
	published := map[string]bool{} // by wire name
	for _, k := range []hubslices.Kind{hubslices.KindDeviceGrant, kindAsk, kindBoardTarget} {
		rows, err := m.w.st.SliceHashes(string(k))
		if err != nil {
			m.t.Fatal(err)
		}
		for _, r := range rows {
			published[r.WireName] = true
		}
	}
	got, since := 0, uint64(0)
	for {
		b, err := f.Changes(m.w.ctx, transport.DataZone(hubRelayID), since)
		if err != nil {
			m.t.Fatal(err)
		}
		for _, rec := range b.Changed {
			if !published[rec.Name] {
				continue
			}
			h, err := secure.ParseHeader(rec.Envelope)
			if err != nil {
				m.t.Fatal(err)
			}
			if h.Epoch == m.w.epoch() {
				got++
			}
		}
		if since = b.NewSeq; !b.More {
			break
		}
	}
	if got != want {
		m.t.Errorf("%d records sealed in epoch %d on the %s store, want %d", got, m.w.epoch(), f.Kind(), want)
	}
}

// wantRepublished checks the rotation republish lines, in order, each given
// as its outcome and record count, and that no cycle failed on the way (a
// line reached only by a retry would not do).
func (m *midCycle) wantRepublished(want ...string) {
	m.t.Helper()
	logs := m.logs.String()
	var got []string
	// Every republish line counts: one that does not parse is kept whole, so
	// it fails the comparison.
	outcome := regexp.MustCompile(`^\w+, \d+ records`)
	for _, l := range regexp.MustCompile(`hub: rotation republish: (.*)`).FindAllStringSubmatch(logs, -1) {
		if o := outcome.FindString(l[1]); o != "" {
			got = append(got, o)
		} else {
			got = append(got, l[1])
		}
	}
	if !slices.Equal(got, want) {
		m.t.Errorf("republish lines %q, want %q", got, want)
	}
	if failed := regexp.MustCompile(`hub slices: (publish cycle failed|\S+ source failed).*`).FindAllString(logs, -1); failed != nil {
		m.t.Errorf("failures logged: %q", failed)
	}
}

// A switch asked for while a publish cycle is stuck in a source read or in a
// save does not wait for the cycle: a read is cancelled at once, a save after
// the publisher's write grace, which production keeps equal to the old-side
// timeout (the switcher does not pass its own bound to the pause). The
// publisher then runs again, and its full diff on the new transport reseals
// everything (the rotation republish ends "complete"). Time is the bubble's:
// a pause that only waited for the cycle would never return here, and go
// test's timeout would report it in PauseFor.
func TestASwitchDoesNotWaitForTheRunningPublishCycle(t *testing.T) {
	bubble := func(name string, fn func(t *testing.T, m *midCycle)) {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { fn(t, newMidCycle(t)) })
		})
	}

	bubble("stuck in a source read", func(t *testing.T, m *midCycle) {
		m.stick(m.ask.stall)
		if took := m.switchTo(transport.KindRelay); took != 0 {
			t.Errorf("the switch waited %v for a read", took)
		}
		wantCancelled(t, m.ask.stall)
		m.pastSpacing()
		m.wantResealed(m.w.relay, 3)
		m.wantRepublished("complete, 3 records")
	})

	bubble("stuck in a save", func(t *testing.T, m *midCycle) {
		m.ask.set(`{"v":2}`)
		m.stick(m.save)
		if took := m.switchTo(transport.KindRelay); took != switcher.OldSideTimeout {
			t.Errorf("the switch waited %v for a save, want the publisher's write grace, "+
				"which production keeps equal to the old-side timeout %v", took, switcher.OldSideTimeout)
		}
		wantCancelled(t, m.save)
		m.pastSpacing()
		m.wantResealed(m.w.relay, 3)
		m.wantRepublished("complete, 3 records")
	})

	// The save answers within the grace: the kind counts as just written, so
	// the resumed full diff defers it for its spacing and reseals it later.
	bubble("a save that answers within the grace", func(t *testing.T, m *midCycle) {
		m.save.release = make(chan struct{})
		m.ask.set(`{"v":2}`)
		m.stick(m.save)
		before := m.w.epoch()
		m.request(transport.KindRelay)
		asked := time.Now()
		stepped := make(chan error, 1)
		go func() { stepped <- m.w.sw.Step(m.w.ctx) }()
		synctest.Wait()
		select {
		case err := <-stepped:
			t.Fatalf("the switch did not wait for the save in progress: %v", err)
		default:
		}
		// The wait is the pause, ahead of the rotation: a save that answers
		// lands in the epoch it was sealed in.
		if now := m.w.epoch(); now != before {
			t.Fatalf("the epoch moved from %d to %d while the save was in progress", before, now)
		}
		close(m.save.release)
		if err := <-stepped; err != nil {
			t.Fatal(err)
		}
		if took := time.Since(asked); took != 0 {
			t.Errorf("the switch waited %v past the save's answer", took)
		}
		m.w.wantActive(transport.KindRelay)
		if _, ended := m.save.state(); ended != nil {
			t.Fatalf("the save ended with %v, want it answered", ended)
		}
		synctest.Wait()
		m.wantResealed(m.w.relay, 2)
		m.pastSpacing()
		m.wantResealed(m.w.relay, 3)
		m.wantRepublished("complete, 3 records")
	})

	// A second switch cuts the first one's republish part way through.
	bubble("switched back during the republish", func(t *testing.T, m *midCycle) {
		m.target.stall.arm()
		m.switchTo(transport.KindRelay)
		m.wantStuck(m.target.stall)
		m.wantResealed(m.w.relay, 2) // all but the stuck kind
		if took := m.switchTo(transport.KindCloudKit); took != 0 {
			t.Errorf("the switch back waited %v for a read", took)
		}
		wantCancelled(t, m.target.stall)
		m.pastSpacing()
		m.wantResealed(m.w.ckFake, 3)
		m.wantRepublished("interrupted, 2 records", "complete, 3 records")
	})
}

func wantCancelled(t *testing.T, s *stall) {
	t.Helper()
	if _, ended := s.state(); !errors.Is(ended, context.Canceled) {
		t.Fatalf("the stuck call ended with %v, want it cancelled by the pause", ended)
	}
}
