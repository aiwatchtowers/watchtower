package switcher_test

import (
	"context"
	"errors"
	"regexp"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/switcher"
	"watchtower/internal/hub/transport"
	"watchtower/internal/logcanary"
)

const (
	kindWorkbench   hubslices.Kind = "workbench"
	kindBoardTarget hubslices.Kind = "workbench_target"
)

// stall blocks the first call made after arm until that call's context ends,
// as a read or a write on a starved or silent Mac does. Nothing else ends it.
type stall struct {
	mu    sync.Mutex
	armed bool
	hit   bool
	ended error // the stalled call's context error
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
	<-ctx.Done()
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

// stallSaves is the publisher's transport: a Save can stall, and the records
// it saved are counted by the transport that was active for them.
type stallSaves struct {
	transport.Transport
	stall *stall

	mu    sync.Mutex
	saved map[transport.Kind]int
}

func (t *stallSaves) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	if err := t.stall.wait(ctx); err != nil {
		return nil, err
	}
	kind := t.Kind()
	outs, err := t.Transport.Save(ctx, items)
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, o := range outs {
		if o.Saved {
			t.saved[kind]++
		}
	}
	return outs, err
}

func (t *stallSaves) savedOn(k transport.Kind) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.saved[k]
}

// A switch asked for while a publish cycle is stuck in a source read or in a
// save does not wait for the cycle: the read is cancelled at once, the save
// within the old-side timeout. The publisher then runs again, and its full
// diff on the new transport reseals everything (the rotation republish ends
// "complete"). Time is the bubble's: a pause that only waited for the cycle
// would never return here, and go test's timeout would report it in PauseFor.
func TestASwitchDoesNotWaitForTheRunningPublishCycle(t *testing.T) {
	for _, tc := range []struct {
		name    string
		inWrite bool
	}{
		{name: "stuck in a source read"},
		{name: "stuck in a save", inWrite: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { switchMidCycle(t, tc.inWrite) })
		})
	}
}

func switchMidCycle(t *testing.T, inWrite bool) {
	logs := logcanary.Capture(t)
	w := virtualWorld(t)
	a := w.addPhone(true)

	read, write := &stall{}, &stall{}
	target := &stallSource{kind: kindBoardTarget, stall: read, payload: `{"v":1}`}
	bench := &stallSource{kind: kindWorkbench, stall: read, payload: `{"v":1}`}
	tr := &stallSaves{Transport: w.sw.Front(), stall: write, saved: map[transport.Kind]int{}}
	start := time.Now()
	pub := hubslices.NewPublisher(hubslices.Config{
		Store: w.st, Transport: tr, Sealer: w.cfg.Actions.Sealer, DataZone: transport.DataZone(hubRelayID),
		Sources: []hubslices.Source{hubslices.GrantSource(w.center), target, bench},
		Clock:   func() time.Time { return w.clock().Add(time.Since(start)) },
	})
	w.sw.SetPublisher(pub)
	ctx, cancel := context.WithCancel(w.ctx)
	done := make(chan error, 1)
	go func() { done <- pub.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run ended with %v", err)
		}
	})

	// The first full diff publishes a record of each of the three kinds.
	synctest.Wait()
	if n := tr.savedOn(transport.KindCloudKit); n != 3 {
		t.Fatalf("%d records published before the switch, want 3", n)
	}
	time.Sleep(5 * time.Second) // past the spacing, on the bubble's clock

	stuck := read
	if inWrite {
		stuck = write
		target.set(`{"v":2}`)
		bench.set(`{"v":2}`)
	}
	stuck.arm()
	pub.PublishNow(kindBoardTarget, kindWorkbench)
	synctest.Wait()
	if hit, ended := stuck.state(); !hit || ended != nil {
		t.Fatalf("no cycle is stuck: hit %v, ended %v", hit, ended)
	}

	if err := w.sw.Request(w.ctx, w.sw.Active().Kind(), a.ID().String(), transport.KindRelay, ""); err != nil {
		t.Fatal(err)
	}
	asked := time.Now()
	if err := w.sw.Step(w.ctx); err != nil {
		t.Fatal(err)
	}
	took := time.Since(asked)
	switch {
	case !inWrite && took != 0:
		t.Errorf("the switch waited %v for a read", took)
	case inWrite && (took <= 0 || took > switcher.OldSideTimeout):
		t.Errorf("the switch waited %v for a save, want its grace, at most %v", took, switcher.OldSideTimeout)
	}
	w.wantActive(transport.KindRelay)
	if _, ended := stuck.state(); !errors.Is(ended, context.Canceled) {
		t.Fatalf("the stuck call ended with %v, want it cancelled by the pause", ended)
	}

	// Resumed: the full diff reseals all three under the new epoch, on the
	// new transport, to its end.
	time.Sleep(5 * time.Second)
	synctest.Wait()
	if n := tr.savedOn(transport.KindRelay); n != 3 {
		t.Errorf("%d records published on the relay after the switch, want 3", n)
	}
	lines := regexp.MustCompile(`hub: rotation republish: .*`).FindAllString(logs.String(), -1)
	want := regexp.MustCompile(`^hub: rotation republish: complete, 3 records, `)
	if len(lines) != 1 || !want.MatchString(lines[0]) {
		t.Errorf("republish lines %q, want one complete line with 3 records", lines)
	}
}
