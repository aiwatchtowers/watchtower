package slices

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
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
	f.wantReady(false) // also before the next cycle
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

// SliceCounts takes a record's kind from its name up to the first "-".
func TestAllKindsHaveNoHyphen(t *testing.T) {
	for _, k := range AllKinds {
		if strings.Contains(string(k), "-") {
			t.Errorf("kind %s contains a hyphen", k)
		}
	}
}
