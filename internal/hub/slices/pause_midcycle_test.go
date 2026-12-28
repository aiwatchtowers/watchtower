package slices

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

// A pause asked for while a cycle is reading one kind ends the cycle at once;
// the interrupted kind and the kinds still waiting are unfinished. Those
// waiting are not read (each source read may run to its own timeout), so
// PauseFor returns after one read, not after all.
func TestPauseForEndsTheRunningCycleAfterItsCurrentKind(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	var (
		once sync.Once
		done = make(chan struct{})
	)
	var p *Publisher
	// The first source read asks for the pause and stays in its read until
	// the pause is set, as a slow read does while the switcher asks.
	during := func() {
		once.Do(func() {
			go func() {
				p.PauseFor("switch")
				close(done)
			}()
			for {
				p.mu.Lock()
				paused := p.paused
				p.mu.Unlock()
				if paused {
					return
				}
				runtime.Gosched()
			}
		})
	}
	srcs := []*fakeSource{{kind: "target"}, {kind: "workbench"}, {kind: "owner_ask"}}
	for _, s := range srcs {
		s.set(item("1", `{"v":1}`))
		s.during = during
	}
	p = r.publisher(srcs[0], srcs[1], srcs[2])

	rep, err := p.Cycle(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	<-done
	reads := 0
	for _, s := range srcs {
		reads += len(s.readTimes())
	}
	if reads != 1 {
		t.Errorf("%d kinds were read in a cycle paused during its first, want 1", reads)
	}
	if !rep.Aborted || len(rep.Unfinished) != 3 {
		t.Errorf("cycle paused during its first kind = aborted %v, unfinished %v; want aborted with all 3 unfinished, the interrupted one too", rep.Aborted, rep.Unfinished)
	}
}

// pausedForTest reports whether a hold is set.
func (p *Publisher) pausedForTest() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.paused
}

// pauseOnce is a fakeSource.during that pauses *p at its first call and stays
// in the read until the hold is set; paused is closed once PauseFor returned.
func pauseOnce(p **Publisher) (during func(), paused chan struct{}) {
	var once sync.Once
	paused = make(chan struct{})
	return func() {
		once.Do(func() {
			go func() {
				(*p).PauseFor("switch")
				close(paused)
			}()
			for !(*p).pausedForTest() {
				runtime.Gosched()
			}
		})
	}, paused
}

// stuckSave is a transport whose first Save answers nothing until its context
// ends, as a socket or a bridge that went quiet; the later ones work. landed
// makes that first Save reach the zone, its answer lost.
type stuckSave struct {
	*memfake.Fake
	landed bool

	once   sync.Once
	saving chan struct{} // closed once the first Save is in progress
}

func newStuckSave(f *memfake.Fake, landed bool) *stuckSave {
	return &stuckSave{Fake: f, landed: landed, saving: make(chan struct{})}
}

func (s *stuckSave) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	first := false
	s.once.Do(func() { first = true })
	if !first {
		return s.Fake.Save(ctx, items)
	}
	defer func() { <-ctx.Done() }()
	defer close(s.saving)
	if s.landed {
		if _, err := s.Fake.Save(ctx, items); err != nil {
			return nil, err
		}
	}
	return nil, context.Canceled
}

// pauseDuringSave runs a cycle of p that hangs in tr's first Save, pauses p
// there and returns the cycle's result once PauseFor and Cycle have returned
// (a hang is bounded by go test -timeout).
func pauseDuringSave(p *Publisher, tr *stuckSave) (CycleReport, error) {
	paused := make(chan struct{})
	go func() {
		<-tr.saving
		p.PauseFor("switch")
		close(paused)
	}()
	rep, err := p.Cycle(context.Background(), nil)
	<-paused
	return rep, err
}

// A pause asked for while a save never answers ends that save's context:
// PauseFor returns, nothing of the save is recorded, and the cycle is a
// paused one, not a failed one.
func TestPauseForCancelsASaveThatNeverAnswers(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	src, later := &fakeSource{kind: "target"}, &fakeSource{kind: "workbench"}
	src.set(item("1", `{"v":1}`))
	later.set(item("1", `{"v":1}`))
	if slices.Index(publishOrder, "target") > slices.Index(publishOrder, "workbench") {
		src, later = later, src
	}
	tr := newStuckSave(r.tr, false)
	p := r.publisherWith(Config{Transport: tr}, src, later)

	rep, err := pauseDuringSave(p, tr)
	if err != nil {
		t.Fatalf("a cycle ended by a pause = %v, want no error", err)
	}
	if !rep.Aborted || len(rep.Unfinished) != 2 || rep.Stop != nil || len(rep.Errors) != 0 || len(rep.Failed) != 0 || rep.Saved != 0 {
		t.Errorf("cycle paused during a save = %+v; want aborted, both kinds unfinished, no failure", rep)
	}
	if n := len(later.readTimes()); n != 0 {
		t.Errorf("the kind after the interrupted one was read %d times", n)
	}
	hashes, err := r.st.SliceHashes(string(src.kind))
	if err != nil || len(hashes) != 0 {
		t.Errorf("slice state after a cancelled save = %v %v, want no row", hashes, err)
	}
	if at, ok := p.StuckSince(); ok {
		t.Errorf("the interrupted kind counts as stuck since %v", at)
	}
	if at, ok := p.LastPublishAt(); ok {
		t.Errorf("last publish = %v after a cycle that published nothing", at)
	}
}

// The outcome of a cancelled save is unknown. A publisher that starts on the
// same state (the daemon restarted) saves the record again with its first
// full diff, whether or not the cancelled save reached the zone.
func TestRecordOfACancelledSaveIsSavedByTheNextFullDiff(t *testing.T) {
	for name, landed := range map[string]bool{"never sent": false, "answer lost": true} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, transport.KindRelay)
			src := &fakeSource{kind: "target"}
			src.set(item("1", `{"v":1}`))
			tr := newStuckSave(r.tr, landed)
			if _, err := pauseDuringSave(r.publisherWith(Config{Transport: tr}, src), tr); err != nil {
				t.Fatal(err)
			}

			restarted := r.publisherWith(Config{Transport: tr}, src)
			if rep := r.cycle(restarted); rep.Saved != 1 || len(rep.Unfinished) != 0 {
				t.Fatalf("full diff after a cancelled save = %+v, want the record saved", rep)
			}
			w := r.wireName("target-1")
			if live := r.live(); len(live) != 1 || live[w] == nil {
				t.Errorf("%d live records, want target-1 alone", len(live))
			}
			hashes, err := r.st.SliceHashes("target")
			if err != nil || hashes["target-1"].Hash == "" || hashes["target-1"].WireName != w {
				t.Errorf("slice state = %+v %v, want target-1 recorded", hashes, err)
			}
		})
	}
}

// A pause during a read, then a resume on the same transport: one full diff
// reads every kind at once. The interrupted cycle left no retry backoff (a
// held kind would miss that diff) and reported no error.
func TestResumeAfterACancelledCycleRunsOneFullDiff(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	// owner_ask is urgent: a cycle reads it first.
	ask, target, bench := &fakeSource{kind: "owner_ask"}, &fakeSource{kind: "target"}, &fakeSource{kind: "workbench"}
	for _, s := range []*fakeSource{ask, target, bench} {
		s.set(item("1", `{"v":1}`))
	}
	reads := func() [3]int {
		return [3]int{len(ask.readTimes()), len(target.readTimes()), len(bench.readTimes())}
	}
	failed := make(chan error, 16)
	ft := newFakeTime()
	p := r.publisherWith(Config{Clock: ft.Now, OnError: func(err error) { failed <- err }}, ask, target, bench)
	ft.drive(p)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v", err)
		}
	})
	ru := &runner{t: t, ft: ft, p: p}
	ru.settle(0) // the full cycle at start

	during, paused := pauseOnce(&p)
	ask.mu.Lock()
	ask.during = during
	ask.mu.Unlock()
	ru.step(FullDiffEvery) // the next full diff, paused during its first read
	<-paused
	if got, want := reads(), [3]int{2, 1, 1}; got != want {
		t.Errorf("reads after the pause = %v, want %v", got, want)
	}

	n := ft.armedCount()
	p.ResumeFor("switch")
	ru.settle(n)
	if got, want := reads(), [3]int{3, 2, 2}; got != want {
		t.Errorf("reads after Resume = %v, want %v: one full diff at once", got, want)
	}
	ru.step(RetryMax)
	if got, want := reads(), [3]int{3, 2, 2}; got != want {
		t.Errorf("reads a while after Resume = %v, want %v: no further cycle", got, want)
	}
	select {
	case err := <-failed:
		t.Errorf("OnError got %v from a paused cycle", err)
	default:
	}
}

// A pause during the first load's count ends the cycle too: the other kinds
// are neither counted nor published.
func TestPauseForEndsACycleThatCountsTheFirstLoad(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	r.setLinked(false)
	var p *Publisher
	during, paused := pauseOnce(&p)
	a, b := &fakeSource{kind: "target", during: during}, &fakeSource{kind: "workbench", during: during}
	p = r.publisher(a, b)
	r.cycle(p) // no phone linked: nothing is read
	at, _ := p.LastPublishAt()
	r.setLinked(true)
	r.advance(time.Second)

	rep := r.cycle(p)
	<-paused
	if n := len(a.readTimes()) + len(b.readTimes()); n != 1 {
		t.Errorf("%d reads in a cycle paused during its first count read, want 1", n)
	}
	if !rep.Aborted || len(rep.Unfinished) != 2 {
		t.Errorf("cycle paused during the count = %+v, want aborted with both kinds left", rep)
	}
	if got, _ := p.LastPublishAt(); !got.Equal(at) {
		t.Errorf("a cycle that published nothing moved the last publish time from %v to %v", at, got)
	}
}
