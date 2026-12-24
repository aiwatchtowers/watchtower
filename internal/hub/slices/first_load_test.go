package slices

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/logcanary"
)

// fillRig is a rig whose publisher runs on the rig's clock (Run's monotonic
// time too), with an urgent kind, the heartbeat and three bulk kinds, and
// counts the OnFirstLoad calls.
type fillRig struct {
	*rig
	p                                     *Publisher
	ask, heart, target, workbench, digest *fakeSource
	calls                                 int
}

func newFillRig(t *testing.T) *fillRig {
	t.Helper()
	return newFillRigOn(newRig(t, transport.KindRelay), nil)
}

// newFillRigOn is newFillRig over r and tr (nil: r's fake).
func newFillRigOn(r *rig, tr transport.Transport) *fillRig {
	f := &fillRig{rig: r,
		ask: &fakeSource{kind: "owner_ask"}, heart: &fakeSource{kind: KindHeartbeat},
		target: &fakeSource{kind: "target"}, workbench: &fakeSource{kind: "workbench"}, digest: &fakeSource{kind: "digest"}}
	f.ask.set(item("1", `{"id":1}`))
	f.heart.set(item("", `{"at":1}`))
	f.target.set(item("1", `{"id":1}`), item("2", `{"id":2}`))
	f.workbench.set(item("1", `{"id":1}`), item("2", `{"id":2}`), item("3", `{"id":3}`))
	f.digest.set(item("1", `{"id":1}`))
	f.p = f.newPublisher(tr)
	return f
}

// newPublisher is a publisher over the rig's store and sources (a restart).
func (f *fillRig) newPublisher(tr transport.Transport) *Publisher {
	p := f.publisherWith(Config{Transport: tr, OnFirstLoad: func() { f.calls++ }},
		f.workbench, f.digest, f.heart, f.target, f.ask)
	p.mono = f.clock
	return p
}

// link runs a cycle with no phone and links one: the next cycle is newly
// linked.
func (f *fillRig) link() {
	f.t.Helper()
	f.setLinked(false)
	f.cycle(f.p)
	f.setLinked(true)
}

// step moves the clock past every spacing and runs a full cycle whose error
// the test expects or not.
func (f *fillRig) step(d time.Duration) (CycleReport, error) {
	f.advance(d)
	return f.p.Cycle(context.Background(), nil)
}

func (f *fillRig) snap() FirstLoad {
	f.t.Helper()
	got, err := f.p.FirstLoad()
	if err != nil {
		f.t.Fatalf("FirstLoad: %v", err)
	}
	return got
}

// stateCounts is SliceCounts by Kind.
func (f *fillRig) stateCounts() map[Kind]int {
	f.t.Helper()
	counts, err := f.st.SliceCounts()
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[Kind]int{}
	for k, n := range counts {
		out[Kind(k)] = n
	}
	return out
}

func (f *fillRig) wantReady(ready bool, missing ...Kind) FirstLoad {
	f.t.Helper()
	got := f.snap()
	if got.Ready != ready || !slices.Equal(got.Missing, missing) || (len(missing) == 0 && got.Missing != nil) {
		f.t.Fatalf("FirstLoad = %+v, want ready %v missing %v", got, ready, missing)
	}
	return got
}

func (f *fillRig) rotate() {
	f.t.Helper()
	if err := f.kr.Rotate(identity.ReasonManual); err != nil {
		f.t.Fatal(err)
	}
}

// rotateDuring rotates once, inside the next Items of s.
func (f *fillRig) rotateDuring(s *fakeSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.during = func() {
		s.mu.Lock()
		s.during = nil
		s.mu.Unlock()
		f.rotate()
	}
}

// A newly linked cycle publishes the link's answer and the heartbeat, counts
// the rest, then publishes it.
func TestFirstLoad_OrderOfANewlyLinkedCycle(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	r.linkPhone()
	sources := []Source{}
	add := func(k Kind, items ...Item) {
		s := &fakeSource{kind: k}
		s.set(items...)
		sources = append(sources, s)
	}
	add("workbench", item("1", `{"id":1}`), item("2", `{"id":2}`), item("3", `{"id":3}`))
	add("digest", item("1", `{"id":1}`))
	add(KindHeartbeat, item("", `{"at":1}`))
	sources = append(sources, GrantSource(r.center()))
	var (
		p     *Publisher
		order []string
		snap  FirstLoad
	)
	p = r.publisherWith(Config{
		OnSaved: func(k Kind, _ string, _ time.Time, unchanged bool) {
			if !unchanged && (len(order) == 0 || order[len(order)-1] != string(k)) {
				order = append(order, string(k))
			}
		},
		OnFirstLoad: func() {
			if slices.Contains(order, "count") { // the later call is ready's
				order = append(order, "ready")
				return
			}
			order = append(order, "count")
			var err error
			if snap, err = p.FirstLoad(); err != nil {
				t.Error(err)
			}
		},
	}, sources...)
	p.mono = r.clock
	p.unlinkedSeen = true // no phone was linked until now
	r.cycle(p)
	if want := []string{"device_grant", "heartbeat", "count", "digest", "workbench", "ready"}; !slices.Equal(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	want := map[Kind]int{KindDeviceGrant: 1, KindHeartbeat: 1, "digest": 1, "workbench": 3}
	if snap.Ready || !maps.Equal(snap.Kinds, want) {
		t.Fatalf("snapshot at the count = %+v, want kinds %v, not ready", snap, want)
	}
}

func TestFirstLoad_CountsOncePerFill(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	tr := &refusingTransport{Fake: r.tr, refuse: map[string]error{r.wireName("target-1"): transport.ErrRecordTooLarge}}
	f := newFillRigOn(r, tr)
	f.link()
	if _, err := f.step(time.Second); err == nil {
		t.Fatal("the refused kind reported no error")
	}
	if n := len(f.workbench.readTimes()); n != 2 {
		t.Fatalf("workbench read %d times in the first cycle, want 2 (count + publish)", n)
	}
	if n := len(f.ask.readTimes()); n != 1 {
		t.Fatalf("an urgent kind read %d times, want 1 (never read for the count)", n)
	}
	if _, err := f.step(time.Second); err == nil {
		t.Fatal("the refused kind reported no error")
	}
	for _, s := range []*fakeSource{f.workbench, f.digest, f.target} {
		if n := len(s.readTimes()); n != 3 {
			t.Fatalf("%s read %d times after the second cycle, want 3 (one more)", s.kind, n)
		}
	}
	if f.calls != 1 {
		t.Fatalf("OnFirstLoad ran %d times, want 1", f.calls)
	}
}

func TestFirstLoad_FailedSourceIsLeftOutOfTheCount(t *testing.T) {
	logs := logcanary.Capture(t)
	f := newFillRig(t)
	f.workbench.fail(transport.ErrUnavailable)
	f.link()
	rep, err := f.step(time.Second)
	if err != nil || !slices.Equal(rep.Failed, []Kind{"workbench"}) {
		t.Fatalf("Cycle = %+v %v, want workbench failed once", rep, err)
	}
	want := map[Kind]int{"owner_ask": 1, KindHeartbeat: 1, "target": 2, "digest": 1}
	if got := f.wantReady(false); !maps.Equal(got.Kinds, want) {
		t.Fatalf("Kinds = %v, want %v", got.Kinds, want)
	}
	if !strings.Contains(logs.String(), "workbench source failed (unavailable") || !strings.Contains(logs.String(), "not counted") {
		t.Fatalf("the failed read is not logged with its class: %q", logs.String())
	}
}

// A stop during the count leaves no count.
func TestFirstLoad_StopDuringTheCount(t *testing.T) {
	f := newFillRig(t)
	f.link()
	ctx, cancel := context.WithCancel(context.Background())
	f.digest.during = cancel
	f.advance(time.Second)
	if _, err := f.p.Cycle(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Cycle = %v", err)
	}
	if n := len(f.workbench.readTimes()); n != 0 {
		t.Fatalf("workbench read %d times after the stop", n)
	}
	if got := f.wantReady(false); got.Kinds != nil || f.calls != 0 {
		t.Fatalf("FirstLoad = %+v with %d calls after a stopped count", got, f.calls)
	}
}

func TestFirstLoad_ReadyWhenEveryKindWentThrough(t *testing.T) {
	f := newFillRig(t)
	f.link()
	if _, err := f.step(time.Second); err != nil {
		t.Fatal(err)
	}
	got := f.wantReady(true)
	if len(got.Kinds) != 5 || !maps.Equal(got.Kinds, f.stateCounts()) {
		t.Fatalf("Kinds = %v, state %v", got.Kinds, f.stateCounts())
	}
	if f.calls != 2 {
		t.Fatalf("OnFirstLoad ran %d times, want 2 (count, ready)", f.calls)
	}
	if _, err := f.step(time.Second); err != nil {
		t.Fatal(err)
	}
	if f.calls != 2 {
		t.Fatalf("OnFirstLoad ran on a cycle that changed nothing (%d calls)", f.calls)
	}
}

// recordRefusingTransport refuses single records by outcome, as the relay
// does for an oversized one, and takes the rest of the batch.
type recordRefusingTransport struct {
	*memfake.Fake
	wire string
}

func (t *recordRefusingTransport) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	outs := make([]transport.Outcome, len(items))
	for i, it := range items {
		if it.Record.WireName() == t.wire {
			outs[i] = transport.Outcome{Refused: transport.ErrRecordTooLarge}
			continue
		}
		got, err := t.Fake.Save(ctx, []transport.SaveItem{it})
		if err != nil {
			return nil, err
		}
		outs[i] = got[0]
	}
	return outs, nil
}

func TestFirstLoad_RefusedRecordDoesNotHold(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	f := newFillRigOn(r, &recordRefusingTransport{Fake: r.tr, wire: r.wireName("target-1")})
	f.link()
	rep, err := f.step(time.Second)
	if err != nil || !slices.Equal(rep.Skipped, []string{"target-1"}) {
		t.Fatalf("Cycle = %+v %v", rep, err)
	}
	if got := f.wantReady(true); got.Kinds["target"] != 1 {
		t.Fatalf("Kinds = %v, want the one target published", got.Kinds)
	}
}

func TestFirstLoad_OwnFailureHoldsTwoMinutes(t *testing.T) {
	good := []Item{item("1", `{"id":1}`), item("2", `{"id":2}`)}
	for _, tc := range []struct {
		name       string
		brk, mend  func(f *fillRig, tr *refusingTransport)
		cycleFails bool
	}{
		{
			name: "source error",
			brk:  func(f *fillRig, _ *refusingTransport) { f.target.fail(errors.New("boom")) },
			mend: func(f *fillRig, _ *refusingTransport) { f.target.set(good...) },
		},
		{
			name: "kept record",
			brk:  func(f *fillRig, _ *refusingTransport) { f.target.set(good[0], kept("2")) },
			mend: func(f *fillRig, _ *refusingTransport) { f.target.set(good...) },
		},
		{
			name: "save error",
			brk: func(f *fillRig, tr *refusingTransport) {
				tr.refuse[f.wireName("target-1")] = transport.ErrRecordTooLarge
			},
			mend:       func(f *fillRig, tr *refusingTransport) { tr.allow(f.wireName("target-1")) },
			cycleFails: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, transport.KindRelay)
			tr := &refusingTransport{Fake: r.tr, refuse: map[string]error{}}
			f := newFillRigOn(r, tr)
			tc.brk(f, tr)
			f.link()
			step := func(d time.Duration, fails bool) {
				t.Helper()
				if _, err := f.step(d); (err != nil) != fails {
					t.Fatalf("Cycle error = %v, want one: %v", err, fails)
				}
			}
			step(time.Second, tc.cycleFails) // the fill begins
			f.wantReady(false)
			step(2*time.Minute-time.Second, tc.cycleFails)
			f.wantReady(false)
			calls := f.calls
			step(time.Second, tc.cycleFails)
			f.wantReady(true, "target")
			if f.calls != calls+1 {
				t.Fatalf("OnFirstLoad ran %d times at ready, want 1", f.calls-calls)
			}
			// After ready another kind's failure is not added.
			f.workbench.fail(errors.New("boom"))
			step(3*time.Minute, tc.cycleFails)
			f.wantReady(true, "target")
			if f.calls != calls+1 {
				t.Fatal("OnFirstLoad ran with nothing changed")
			}
			tc.mend(f, tr)
			step(time.Second, false)
			f.wantReady(true)
			if f.calls != calls+2 {
				t.Fatalf("OnFirstLoad ran %d times after the kind went through, want 1", f.calls-calls-1)
			}
		})
	}
}

func TestFirstLoad_CycleWideHoldsWithoutLimit(t *testing.T) {
	t.Run("hub quota", func(t *testing.T) {
		r := newRig(t, transport.KindRelay)
		wire := r.wireName("target-1")
		tr := &refusingTransport{Fake: r.tr, refuse: map[string]error{wire: transport.ErrHubQuota}}
		f := newFillRigOn(r, tr)
		f.link()
		for _, d := range []time.Duration{time.Second, 10 * time.Minute} {
			if _, err := f.step(d); !errors.Is(err, transport.ErrHubQuota) {
				t.Fatalf("Cycle = %v", err)
			}
			f.wantReady(false)
		}
		tr.allow(wire)
		if _, err := f.step(time.Second); err != nil {
			t.Fatal(err)
		}
		f.wantReady(true)
	})
	t.Run("pause", func(t *testing.T) {
		f := newFillRig(t)
		f.target.fail(errors.New("boom"))
		f.link()
		if _, err := f.step(time.Second); err != nil { // the fill begins, one kind failed
			t.Fatal(err)
		}
		f.p.Pause()
		if rep, err := f.step(10 * time.Minute); err != nil || !rep.Aborted {
			t.Fatalf("paused cycle = %+v %v", rep, err)
		}
		f.wantReady(false)
		f.target.set(item("1", `{"id":1}`))
		f.p.Resume()
		if _, err := f.step(time.Second); err != nil {
			t.Fatal(err)
		}
		f.wantReady(true)
	})
	t.Run("moved epoch", func(t *testing.T) {
		f := newFillRig(t)
		f.link()
		for _, d := range []time.Duration{time.Second, 10 * time.Minute} {
			f.rotateDuring(f.heart)
			if rep, err := f.step(d); err != nil || !rep.Aborted {
				t.Fatalf("Cycle = %+v %v, want an epoch abort", rep, err)
			}
			f.wantReady(false)
		}
		if _, err := f.step(time.Second); err != nil {
			t.Fatal(err)
		}
		f.wantReady(true)
	})
}

func TestFirstLoad_RestartStartsNotReady(t *testing.T) {
	f := newFillRig(t)
	f.link()
	if _, err := f.step(time.Second); err != nil {
		t.Fatal(err)
	}
	f.wantReady(true)
	f.p = f.newPublisher(nil)
	if got := f.wantReady(false); got.Kinds != nil || got.Epoch == 0 {
		t.Fatalf("FirstLoad after a restart = %+v, want an epoch and no kinds", got)
	}
	// A cycle over some kinds is not the whole fill.
	f.advance(time.Second)
	f.cycle(f.p, "target")
	if got := f.wantReady(false); got.Kinds != nil {
		t.Fatalf("Kinds = %v after a partial cycle, want none", got.Kinds)
	}
	if _, err := f.step(time.Second); err != nil {
		t.Fatal(err)
	}
	f.wantReady(true)
}

func TestFirstLoad_UnlinkedCycleClears(t *testing.T) {
	f := newFillRig(t)
	f.link()
	if _, err := f.step(time.Second); err != nil {
		t.Fatal(err)
	}
	f.wantReady(true)
	f.advance(time.Second)
	f.link()
	if got := f.wantReady(false); got.Kinds != nil {
		t.Fatalf("Kinds = %v with no phone linked, want none", got.Kinds)
	}
	calls, reads := f.calls, len(f.workbench.readTimes())
	if _, err := f.step(time.Second); err != nil {
		t.Fatal(err)
	}
	f.wantReady(true)
	if n := len(f.workbench.readTimes()) - reads; n != 2 || f.calls != calls+2 {
		t.Fatalf("the next link read workbench %d times with %d calls, want 2 and 2 (counted again)", n, f.calls-calls)
	}
}

func TestFirstLoad_TransportChangeStartsTheFillAgain(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	tr := &kindSwitchTransport{Fake: r.tr, kind: transport.KindRelay}
	f := newFillRigOn(r, tr)
	f.link()
	if _, err := f.step(time.Second); err != nil {
		t.Fatal(err)
	}
	f.wantReady(true)
	tr.switchTo(transport.KindCloudKit)
	if got := f.wantReady(false); got.Kinds != nil { // also before the next cycle
		t.Fatalf("Kinds = %v right after the switch, want none", got.Kinds)
	}
	f.advance(time.Second)
	f.cycle(f.p, "target")
	f.wantReady(false)
	if _, err := f.step(time.Second); err != nil {
		t.Fatal(err)
	}
	f.wantReady(true)
}

func TestFirstLoad_KeyRotationStartsTheFillAgain(t *testing.T) {
	f := newFillRig(t)
	f.link()
	if _, err := f.step(time.Second); err != nil {
		t.Fatal(err)
	}
	before := f.wantReady(true)
	f.rotate()
	got := f.wantReady(false)
	if got.Epoch <= before.Epoch || len(got.Kinds) != 5 || !maps.Equal(got.Kinds, f.stateCounts()) {
		t.Fatalf("right after the rotation = %+v (before %+v), want the new epoch and the state's counts", got, before)
	}
	f.target.fail(errors.New("boom"))
	// Past the first fill's two minutes: the new fill has its own.
	if _, err := f.step(3 * time.Minute); err != nil {
		t.Fatal(err)
	}
	if got := f.wantReady(false); !maps.Equal(got.Kinds, f.stateCounts()) {
		t.Fatalf("Kinds in the refill = %v, state %v", got.Kinds, f.stateCounts())
	}
	// A second rotation keeps the counts: their rows are still there.
	f.rotate()
	if _, err := f.step(time.Second); err != nil {
		t.Fatal(err)
	}
	if got := f.wantReady(false); !maps.Equal(got.Kinds, f.stateCounts()) {
		t.Fatalf("Kinds after a second rotation = %v, state %v", got.Kinds, f.stateCounts())
	}
	calls := f.calls
	f.target.set(item("1", `{"id":1}`), item("2", `{"id":2}`))
	if _, err := f.step(time.Second); err != nil {
		t.Fatal(err)
	}
	f.wantReady(true)
	if f.calls != calls+1 {
		t.Fatalf("OnFirstLoad ran %d times at the refill's end, want 1", f.calls-calls)
	}
}

func TestFirstLoad_RotationInsideTheFill(t *testing.T) {
	f := newFillRig(t)
	f.link()
	// The first read of workbench is the count's, the second the publish's.
	f.workbench.during = func() {
		if len(f.workbench.readTimes()) == 2 {
			f.rotate()
		}
	}
	rep, err := f.step(time.Second)
	if err != nil || !rep.Aborted {
		t.Fatalf("Cycle = %+v %v, want an epoch abort", rep, err)
	}
	f.wantReady(false)
	if _, err := f.step(time.Second); err != nil {
		t.Fatal(err)
	}
	f.wantReady(true)
}

// A rotation between two kinds stops nothing, but the kinds published before
// it are sealed under the old epoch: the cycle does not end the fill.
func TestFirstLoad_RotationBetweenKinds(t *testing.T) {
	f := newFillRig(t)
	rotated := false
	f.p.c.OnSaved = func(k Kind, _ string, _ time.Time, _ bool) {
		if k == "digest" && !rotated {
			rotated = true
			f.rotate()
		}
	}
	f.link()
	rep, err := f.step(time.Second)
	if err != nil || rep.Aborted {
		t.Fatalf("Cycle = %+v %v, want it to run to its end", rep, err)
	}
	f.wantReady(false)
	if _, err := f.step(time.Second); err != nil {
		t.Fatal(err)
	}
	f.wantReady(true)
}

// FirstLoad is safe beside a running cycle (go test -race).
func TestFirstLoad_SnapshotBesideACycle(t *testing.T) {
	f := newFillRig(t)
	f.link()
	done := make(chan struct{})
	started := make(chan struct{})
	go func() {
		defer close(done)
		close(started)
		for range 20 {
			if _, err := f.p.FirstLoad(); err != nil {
				t.Error(err)
			}
		}
	}()
	<-started
	for range 3 {
		if _, err := f.step(time.Second); err != nil {
			t.Error(err)
		}
	}
	<-done
	f.wantReady(true)
}

// recorded makes the publisher note each kind it saves (once in a row) and
// each OnFirstLoad: "count", or "ready" once the fill is ready. Set before
// the first cycle.
func (f *fillRig) recorded(onSaved func(Kind)) *[]string {
	order := &[]string{}
	f.p.c.OnSaved = func(k Kind, _ string, _ time.Time, unchanged bool) {
		if !unchanged && (len(*order) == 0 || (*order)[len(*order)-1] != string(k)) {
			*order = append(*order, string(k))
		}
		if onSaved != nil {
			onSaved(k)
		}
	}
	f.p.c.OnFirstLoad = func() {
		got, err := f.p.FirstLoad()
		switch {
		case err != nil:
			f.t.Error(err)
		case got.Ready:
			*order = append(*order, "ready")
		case got.Kinds["workbench"] == 3:
			*order = append(*order, "count")
		default:
			f.t.Errorf("OnFirstLoad with neither a count nor ready: %+v", got)
		}
	}
	return order
}

// runHeld starts Run on a held publisher, as the hub does while no relay has
// vouched for it, and waits until Run sleeps in the hold.
func (f *fillRig) runHeld() *runner {
	f.t.Helper()
	ft := newFakeTime()
	f.p.clock = ft.Now
	ft.drive(f.p)
	f.p.PauseFor("gate")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.p.Run(ctx) }()
	f.t.Cleanup(func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			f.t.Errorf("Run = %v", err)
		}
	})
	ru := &runner{t: f.t, ft: ft, p: f.p}
	ru.settle(0)
	return ru
}

// release ends the hold and waits for the full diff it starts.
func (ru *runner) release() {
	ru.t.Helper()
	n := ru.ft.armedCount()
	ru.p.ResumeFor("gate")
	ru.settle(n)
}

// A fresh hub is held until its first phone is linked and vouches for it, so
// no cycle ever ran without a phone: the first one after the hold is a newly
// linked one all the same.
func TestFirstLoad_FirstPhoneLinkedDuringAHold(t *testing.T) {
	counted := []string{"owner_ask", "heartbeat", "count", "target", "digest", "workbench", "ready"}
	t.Run("no phone, then linked", func(t *testing.T) {
		f := newFillRig(t)
		order := f.recorded(nil)
		f.setLinked(false)
		ru := f.runHeld()
		f.setLinked(true)
		ru.release()
		if !slices.Equal(*order, counted) {
			t.Fatalf("order = %v, want %v", *order, counted)
		}
	})
	t.Run("linked all along (a restart)", func(t *testing.T) {
		f := newFillRig(t)
		order := f.recorded(nil)
		f.runHeld().release()
		if slices.Contains(*order, "count") || len(f.workbench.readTimes()) != 1 {
			t.Fatalf("order = %v with workbench read %d times, want no count", *order, len(f.workbench.readTimes()))
		}
		f.wantReady(true)
	})
	t.Run("link state unreadable at first", func(t *testing.T) {
		f := newFillRig(t)
		order := f.recorded(nil)
		var broken atomic.Bool
		linked := f.p.c.Linked
		f.p.c.Linked = func() (bool, error) {
			if broken.Load() {
				return false, errors.New("disk I/O error")
			}
			return linked()
		}
		broken.Store(true)
		f.setLinked(false)
		ru := f.runHeld()
		broken.Store(false)
		ru.step(FullDiffEvery) // the hold's next look
		f.setLinked(true)
		ru.release()
		if !slices.Equal(*order, counted) {
			t.Fatalf("order = %v, want %v", *order, counted)
		}
	})
	t.Run("unlinked and linked in one hold", func(t *testing.T) {
		f := newFillRig(t)
		ru := f.runHeld()
		ru.release()
		f.wantReady(true)
		f.p.PauseFor("gate")
		f.setLinked(false)
		ru.publishSoon(KindDeviceGrant) // the unlink's nudge
		if got := f.wantReady(false); got.Kinds != nil {
			t.Fatalf("Kinds = %v with no phone linked, want none", got.Kinds)
		}
		f.setLinked(true)
		calls := f.calls
		ru.ft.advance(time.Second)
		ru.release()
		f.wantReady(true)
		if f.calls != calls+2 {
			t.Fatalf("OnFirstLoad ran %d times for the new phone, want 2 (count, ready)", f.calls-calls)
		}
	})
}

// A bulk kind nudged before the count is not published ahead of the
// heartbeat and the count: it waits, marked, and joins right after them.
func TestFirstLoad_NudgedBulkKindWaitsForTheCount(t *testing.T) {
	f := newFillRig(t)
	order := f.recorded(func(k Kind) {
		if k == "owner_ask" {
			f.p.PublishNow("workbench")
		}
	})
	f.setLinked(false)
	ru := f.runHeld()
	f.setLinked(true)
	ru.release()
	want := []string{"owner_ask", "heartbeat", "count", "workbench", "target", "digest", "ready"}
	if !slices.Equal(*order, want) {
		t.Fatalf("order = %v, want %v", *order, want)
	}
	if n := len(f.workbench.readTimes()); n != 2 || f.p.DirtyForTest("workbench") {
		t.Fatalf("workbench read %d times, want 2 (count, publish) and its mark spent", n)
	}
}

// A refusal of the whole transport makes every older own failure void: a
// kind that failed before it must be tried again before the fill can end
// without it, also when the cycle stopped before its turn.
func TestFirstLoad_RefusalVoidsOlderOwnFailures(t *testing.T) {
	for _, own := range []string{"target", "workbench"} { // the refused kind itself, one after it
		t.Run(own, func(t *testing.T) {
			r := newRig(t, transport.KindRelay)
			tr := &refusingTransport{Fake: r.tr, refuse: map[string]error{}}
			f := newFillRigOn(r, tr)
			src := map[string]*fakeSource{"target": f.target, "workbench": f.workbench}[own]
			src.fail(errors.New("boom"))
			f.link()
			if _, err := f.step(time.Second); err != nil {
				t.Fatal(err)
			}
			wire := r.wireName("target-1")
			f.target.set(item("1", `{"id":1,"v":2}`))
			tr.refuse[wire] = transport.ErrHubQuota
			if _, err := f.step(3 * time.Minute); !errors.Is(err, transport.ErrHubQuota) {
				t.Fatalf("Cycle = %v", err)
			}
			tr.allow(wire)
			f.advance(time.Second)
			f.cycle(f.p, "digest") // a clean cycle that does not try them
			f.wantReady(false)
			src.fail(errors.New("boom"))
			if _, err := f.step(time.Second); err != nil {
				t.Fatal(err)
			}
			f.wantReady(true, Kind(own))
		})
	}
}

// SliceCounts takes a record's kind from its name up to the first "-".
func TestAllKindsHaveNoHyphen(t *testing.T) {
	for _, k := range AllKinds {
		if strings.Contains(string(k), "-") {
			t.Errorf("kind %s contains a hyphen", k)
		}
	}
}

// heldTransport is refusingTransport that counts the saves of each record,
// the refused ones too.
type heldTransport struct {
	*refusingTransport
	tries map[string]int // guarded by refusingTransport.mu
}

func (t *heldTransport) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	t.mu.Lock()
	for _, it := range items {
		t.tries[it.Record.WireName()]++
	}
	t.mu.Unlock()
	return t.refusingTransport.Save(ctx, items)
}

func (t *heldTransport) triesOf(wire string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.tries[wire]
}

// firstLinkRefusing is a hub whose first phone was linked during a hold and
// whose transport refuses record name with err; the first cycle has run.
func firstLinkRefusing(t *testing.T, name string, err error) (f *fillRig, ru *runner, tr *heldTransport, wire string, order *[]string) {
	t.Helper()
	r := newRig(t, transport.KindRelay)
	wire = r.wireName(name)
	tr = &heldTransport{tries: map[string]int{},
		refusingTransport: &refusingTransport{Fake: r.tr, refuse: map[string]error{wire: err}}}
	f = newFillRigOn(r, tr)
	order = f.recorded(nil)
	f.setLinked(false)
	ru = f.runHeld()
	f.setLinked(true)
	ru.release()
	if n := tr.triesOf(wire); n != 1 {
		t.Fatalf("%s sent %d times in the first cycle, want 1", name, n)
	}
	return f, ru, tr, wire, order
}

// The newly linked cycle covers every kind but those that wait out a retry:
// the relay's retry_after_s holds in the first fill too.
func TestFirstLoad_NewlyLinkedCycleKeepsRetryHolds(t *testing.T) {
	f, ru, tr, wire, order := firstLinkRefusing(t, "target-1", rateLimited(30))
	ru.step(Debounce) // the heartbeat target's failure marked
	ru.publishNow("owner_ask")
	ru.step(20 * time.Second)
	if n := tr.triesOf(wire); n != 1 {
		t.Fatalf("target sent %d times before its retry time, want 1", n)
	}
	f.wantReady(false)
	tr.allow(wire)
	ru.step(10 * time.Second)
	if n := tr.triesOf(wire); n != 2 {
		t.Fatalf("target sent %d times once its hold ended, want 2", n)
	}
	want := []string{"owner_ask", "heartbeat", "count", "target", "digest", "workbench", "ready"}
	if !slices.Equal(*order, want) {
		t.Fatalf("order = %v, want %v", *order, want)
	}
	f.wantReady(true)

	// The window went whole: the next nudge is a cycle of its own kind.
	ru.step(3 * time.Second)
	reads := len(f.workbench.readTimes())
	ru.publishNow("digest")
	if n := len(f.workbench.readTimes()); n != reads {
		t.Fatal("a nudge of digest still covers every kind after the first diff completed")
	}
}

// A kind left out for its hold keeps the cycle from counting as the new
// phone's completed first diff.
func TestFirstLoad_LeftOutKindKeepsTheCycleNewlyLinked(t *testing.T) {
	f, ru, tr, wire, _ := firstLinkRefusing(t, "target-1", transport.ErrRecordTooLarge)
	ru.publishNow("owner_ask")
	if n := tr.triesOf(wire); n != 1 {
		t.Fatalf("target sent %d times before its retry time, want 1", n)
	}
	f.p.cycleMu.Lock()
	defer f.p.cycleMu.Unlock()
	if !f.p.unlinkedSeen {
		t.Fatal("a cycle without the held kind ended the new phone's first diff")
	}
}

func TestFirstLoad_HeartbeatHeld(t *testing.T) {
	// The relay refused the heartbeat, so every kind after it waits too:
	// the count waits with them and follows the heartbeat's retry.
	t.Run("by the relay's retry_after_s", func(t *testing.T) {
		f, ru, tr, wire, order := firstLinkRefusing(t, string(KindHeartbeat), rateLimited(30))
		ru.publishNow("owner_ask")
		ru.step(20 * time.Second)
		if n := tr.triesOf(wire); n != 1 || !slices.Equal(*order, []string{"owner_ask"}) {
			t.Fatalf("heartbeat sent %d times, order %v before its retry time", n, *order)
		}
		tr.allow(wire)
		ru.step(10 * time.Second)
		want := []string{"owner_ask", "heartbeat", "count", "target", "digest", "workbench", "ready"}
		if !slices.Equal(*order, want) {
			t.Fatalf("order = %v, want %v", *order, want)
		}
		f.wantReady(true)
	})
	// A bulk kind may go before the held heartbeat (its hold was dropped):
	// the count does not wait for the heartbeat, it still precedes the
	// first bulk kind.
	t.Run("while a bulk kind may go", func(t *testing.T) {
		f, ru, tr, wire, order := firstLinkRefusing(t, string(KindHeartbeat), transport.ErrUnavailable)
		n := ru.ft.armedCount()
		f.p.PublishPastRetry("target")
		ru.settle(n)
		if got, want := *order, []string{"owner_ask", "count", "target"}; !slices.Equal(got, want) || tr.triesOf(wire) != 1 {
			t.Fatalf("order = %v with the heartbeat sent %d times, want %v and 1", got, tr.triesOf(wire), want)
		}
		tr.allow(wire)
		ru.step(RetryFirst)
		if want := []string{"owner_ask", "count", "target", "heartbeat", "digest", "workbench", "ready"}; !slices.Equal(*order, want) {
			t.Fatalf("order = %v, want %v", *order, want)
		}
		f.wantReady(true)
	})
}
