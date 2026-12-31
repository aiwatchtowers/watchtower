package slices

import (
	"context"
	"errors"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/logcanary"
)

// A pause asked for while a cycle is reading one kind ends the cycle at once;
// the interrupted kind and the kinds still waiting are unfinished. Those
// waiting are not read (each source read may run to its own timeout), so
// PauseFor returns after one read, not after all.
func TestPauseForEndsTheRunningCycleDuringItsCurrentKind(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	// The first source read asks for the pause and stays in its read until
	// the pause is set, as a slow read does while the switcher asks.
	var p *Publisher
	during, paused := pauseOnce(&p)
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
	<-paused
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

// stuckWrite is a transport whose first op ("save" or "delete") does not
// answer until answer is closed or its context ends, as a socket or a bridge
// that went quiet; every other call works. refuse is what an answered op
// fails with; landed makes the op reach the zone before it hangs, its answer
// lost if the context ends.
type stuckWrite struct {
	*memfake.Fake
	op     string
	landed bool
	refuse error
	// refuseRecord is the wire name of the one record an answered save refuses.
	refuseRecord string

	once    sync.Once
	writing chan struct{}   // closed once the op is in progress
	answer  chan struct{}   // closed by the test
	ctx     context.Context // the op's; read after writing
}

func newStuckWrite(f *memfake.Fake, op string) *stuckWrite {
	return &stuckWrite{Fake: f, op: op, writing: make(chan struct{}), answer: make(chan struct{})}
}

func (s *stuckWrite) do(ctx context.Context, op string, write func() ([]transport.Outcome, error)) ([]transport.Outcome, error) {
	first := false
	if op == s.op {
		s.once.Do(func() { first = true })
	}
	if !first {
		return write()
	}
	s.ctx = ctx
	var (
		outs []transport.Outcome
		err  error
	)
	if s.landed {
		outs, err = write()
	}
	close(s.writing)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.answer:
	}
	if s.refuse != nil {
		return nil, s.refuse
	}
	if !s.landed {
		outs, err = write()
	}
	return outs, err
}

func (s *stuckWrite) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	return s.do(ctx, "save", func() ([]transport.Outcome, error) {
		var (
			outs = make([]transport.Outcome, len(items))
			sent []transport.SaveItem
			at   []int
		)
		for i, it := range items {
			if s.refuseRecord != "" && it.Record.WireName() == s.refuseRecord {
				outs[i] = transport.Outcome{Refused: transport.ErrRecordTooLarge}
				continue
			}
			sent, at = append(sent, it), append(at, i)
		}
		got, err := s.Fake.Save(ctx, sent)
		for j, o := range got {
			outs[at[j]] = o
		}
		return outs, err
	})
}

func (s *stuckWrite) Delete(ctx context.Context, zone string, items []transport.DeleteItem) ([]transport.Outcome, error) {
	return s.do(ctx, "delete", func() ([]transport.Outcome, error) { return s.Fake.Delete(ctx, zone, items) })
}

// pauseDuringWrite runs a cycle of p that hangs in tr's write and pauses p
// there. Once PauseFor waits for the write (its grace timer armed, the write
// not cancelled), the write answers or, with answer false, the grace runs
// out. It returns the cycle's result once PauseFor and Cycle have returned (a
// hang is bounded by go test -timeout) and checks no grace timer is left.
func pauseDuringWrite(t *testing.T, p *Publisher, tr *stuckWrite, answer bool) (CycleReport, error) {
	t.Helper()
	grace := newFakeTime()
	p.graceTimer = grace.Timer
	type result struct {
		rep CycleReport
		err error
	}
	cycled, paused, armed := make(chan result, 1), make(chan struct{}), make(chan struct{})
	go func() {
		rep, err := p.Cycle(context.Background(), nil)
		cycled <- result{rep, err}
	}()
	<-tr.writing
	go func() {
		p.PauseFor("switch")
		close(paused)
	}()
	grace.mu.Lock()
	armedCh := grace.armedCh
	if grace.armed > 0 {
		close(armed)
		armedCh = armed
	}
	grace.mu.Unlock()
	select {
	case <-armedCh:
	case <-paused:
		t.Fatal("PauseFor did not give the write in progress its grace")
	}
	if grace.advance(pauseWriteGrace - 1); tr.ctx.Err() != nil {
		t.Fatal("the write was cancelled within its grace")
	}
	if answer {
		close(tr.answer)
	} else if !grace.advance(1) {
		t.Fatal("the grace did not run out after pauseWriteGrace")
	}
	<-paused
	got := <-cycled
	grace.mu.Lock()
	defer grace.mu.Unlock()
	if len(grace.timers) != 0 {
		t.Errorf("%d grace timers left after PauseFor", len(grace.timers))
	}
	return got.rep, got.err
}

// writeOps are the two writes a pause can fall into.
var writeOps = []string{"save", "delete"}

// stuckKinds is a publisher of two kinds whose next cycle hangs in op of the
// first one, src; later is published after it. src is an urgent kind, so its
// save is its own on the relay (batch_pause_test.go has the batch's).
func stuckKinds(t *testing.T, op string) (r *rig, p *Publisher, tr *stuckWrite, src, later *fakeSource) {
	t.Helper()
	r = newRig(t, transport.KindRelay)
	src, later = &fakeSource{kind: "owner_ask"}, &fakeSource{kind: "workbench"}
	src.set(item("1", `{"v":1}`))
	later.set(item("1", `{"v":1}`))
	tr = newStuckWrite(r.tr, op)
	p = r.publisherWith(Config{Transport: tr}, src, later)
	if op == "delete" {
		r.cycle(p)
		src.set()
		later.set(item("1", `{"v":2}`))
		r.advance(time.Second)
	}
	return r, p, tr, src, later
}

// A pause asked for while a write is in progress lets it finish: a write
// that answers within the grace is recorded, and the cycle ends before its
// next read or write, a paused one with no error.
func TestPauseForLetsAWriteThatAnswersFinish(t *testing.T) {
	for _, op := range writeOps {
		t.Run(op, func(t *testing.T) {
			r, p, tr, src, later := stuckKinds(t, op)
			before := len(later.readTimes())
			rep, err := pauseDuringWrite(t, p, tr, true)
			if err != nil {
				t.Fatalf("a cycle ended by a pause = %v, want no error", err)
			}
			if !rep.Aborted || !slices.Equal(rep.Unfinished, []Kind{later.kind}) || rep.Saved+rep.Deleted != 1 {
				t.Errorf("cycle paused during a %s that answered = %+v; want it done, aborted before the later kind", op, rep)
			}
			if n := len(later.readTimes()); n != before {
				t.Errorf("the later kind was read %d times after the pause", n-before)
			}
			hashes, err := r.st.SliceHashes(string(src.kind))
			if err != nil {
				t.Fatal(err)
			}
			name := string(src.kind) + "-1"
			_, recorded := hashes[name]
			_, live := r.live()[r.wireName(name)]
			if want := op == "save"; recorded != want || live != want {
				t.Errorf("after an answered %s: recorded %v, in the zone %v; want both %v", op, recorded, live, want)
			}
		})
	}
}

// A write that never answers is cancelled once the grace is over: PauseFor
// returns, nothing of the write is recorded, and the cycle is a paused one,
// not a failed one.
func TestPauseForCancelsAWriteThatNeverAnswers(t *testing.T) {
	for _, op := range writeOps {
		t.Run(op, func(t *testing.T) {
			r, p, tr, src, later := stuckKinds(t, op)
			before := len(later.readTimes())
			at, _ := p.LastPublishAt()
			known, err := r.st.SliceHashes(string(src.kind))
			if err != nil {
				t.Fatal(err)
			}
			rep, err := pauseDuringWrite(t, p, tr, false)
			if err != nil {
				t.Fatalf("a cycle ended by a pause = %v, want no error", err)
			}
			if !rep.Aborted || len(rep.Unfinished) != 2 || rep.Stop != nil || len(rep.Errors) != 0 || len(rep.Failed) != 0 || rep.Saved+rep.Deleted != 0 {
				t.Errorf("cycle paused during a %s = %+v; want aborted, both kinds unfinished, no failure", op, rep)
			}
			if n := len(later.readTimes()); n != before {
				t.Errorf("the kind after the interrupted one was read %d times", n-before)
			}
			hashes, err := r.st.SliceHashes(string(src.kind))
			if err != nil || !maps.Equal(hashes, known) {
				t.Errorf("slice state after a cancelled %s = %v %v, want it as before: %v", op, hashes, err, known)
			}
			if at, ok := p.StuckSince(); ok {
				t.Errorf("the interrupted kind counts as stuck since %v", at)
			}
			if got, _ := p.LastPublishAt(); !got.Equal(at) {
				t.Errorf("last publish moved from %v to %v in a cycle that published nothing", at, got)
			}
		})
	}
}

// A kind with a record to save and one to delete, paused during its save:
// the save is recorded, the delete is not sent, the kind is unfinished.
func TestPauseForEndsAKindBetweenItsSaveAndItsDelete(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "target"}
	src.set(item("1", `{"v":1}`))
	r.cycle(r.publisher(src))
	src.set(item("2", `{"v":1}`))
	tr := newStuckWrite(r.tr, "save")
	lat := &fakeSaveLatency{}
	at := r.clock()

	rep, err := pauseDuringWrite(t, r.publisherWith(Config{Transport: tr, Latency: lat}, src), tr, true)
	if err != nil || !rep.Aborted || !slices.Equal(rep.Unfinished, []Kind{"target"}) || rep.Saved != 1 || rep.Deleted != 0 {
		t.Errorf("cycle paused before its delete = %+v %v; want target unfinished with its save done", rep, err)
	}
	hashes, err := r.st.SliceHashes("target")
	if err != nil || len(hashes) != 2 || len(r.live()) != 2 {
		t.Errorf("slice state = %v %v, %d live records; want both records in both", hashes, err, len(r.live()))
	}
	wantStamps(t, "kind stamps", lat.kinds, []kindStamp{{"relay", "target", at, at, true}})
	wantStamps(t, "record stamps", lat.records, []recordStamp{{"relay", "target", "2", at, at, true}})
}

// A kind with a record its source could not rebuild (Item.Keep) is unfinished
// with or without the pause: cut after its save, it has no kind stamp, the
// saved record has its own.
func TestPauseGivesNoKindStampToAKindWithAKeptRecord(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "target"}
	src.set(item("1", `{"v":1}`), item("kept", `{"v":1}`))
	r.cycle(r.publisher(src))
	src.set(item("2", `{"v":1}`), Item{ID: "kept", Keep: true})
	tr := newStuckWrite(r.tr, "save")
	lat := &fakeSaveLatency{}
	at := r.clock()

	rep, err := pauseDuringWrite(t, r.publisherWith(Config{Transport: tr, Latency: lat}, src), tr, true)
	if err != nil || rep.Saved != 1 || rep.Deleted != 0 || !slices.Contains(rep.Failed, "target") {
		t.Fatalf("cycle = %+v %v; want one record saved, no delete, target failed for the kept one", rep, err)
	}
	if len(lat.kinds) != 0 {
		t.Errorf("kind stamps %+v, want none", lat.kinds)
	}
	wantStamps(t, "record stamps", lat.records, []recordStamp{{"relay", "target", "2", at, at, true}})
}

// What a save did before the pause stopped the kind's delete counts as in any
// cycle: the latency recorder gets the saved record, and one the transport
// refused makes the kind stuck and leaves it without a stamp. Only the delete
// is left to the next diff.
func TestPauseAccountsTheSaveBeforeACutDelete(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "target"}
	src.set(item("1", `{"v":1}`))
	r.cycle(r.publisher(src))
	src.set(item("2", `{"v":1}`), item("3", `{"v":1}`))
	tr := newStuckWrite(r.tr, "save")
	tr.refuseRecord = r.wireName("target-3")
	lat := &fakeSaveLatency{}
	p := r.publisherWith(Config{Transport: tr, Latency: lat}, src)

	rep, err := pauseDuringWrite(t, p, tr, true)
	if err != nil || rep.Saved != 1 || rep.Deleted != 0 || len(rep.Skipped) != 1 {
		t.Fatalf("cycle = %+v %v; want one record saved, one refused, no delete", rep, err)
	}
	// No kind stamp: a kind with a skipped record (target-3, refused) gets none.
	if len(lat.kinds) != 0 {
		t.Errorf("kind stamps %+v, want none: a record of it was refused", lat.kinds)
	}
	wantStamps(t, "record stamps", lat.records, []recordStamp{{"relay", "target", "2", r.clock(), r.clock(), true}})
	if _, ok := p.StuckSince(); !ok {
		t.Error("a kind with a refused record is not stuck")
	}
}

// An alert and its signal are one write to a pause: a pause between them
// would leave an alert in the zone that nothing records and no phone hears.
func TestPauseForLetsAnAlertsSignalFollowIt(t *testing.T) {
	r := newRig(t, transport.KindCloudKit)
	src := &fakeSource{kind: KindAskAlert}
	src.set(alertItem(t, "ask-7", "x"))
	tr := newStuckWrite(r.tr, "save")
	if _, err := pauseDuringWrite(t, r.publisherWith(Config{Transport: tr}, src), tr, true); err != nil {
		t.Fatal(err)
	}
	hashes, err := r.st.SliceHashes(string(KindAskAlert))
	if err != nil || len(hashes) != 1 || r.signalCount() != 1 {
		t.Errorf("slice state = %v %v, %d signals; want the alert recorded with its signal", hashes, err, r.signalCount())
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
			tr := newStuckWrite(r.tr, "save")
			tr.landed = landed
			if _, err := pauseDuringWrite(t, r.publisherWith(Config{Transport: tr}, src), tr, false); err != nil {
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

// startFake runs p on ft until the test ends; it does not wait for the first
// cycle.
func startFake(t *testing.T, p *Publisher, ft *fakeTime) *runner {
	t.Helper()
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
	return &runner{t: t, ft: ft, p: p}
}

// wantFailure is the one error OnError got.
func wantFailure(t *testing.T, failed <-chan error, want error) {
	t.Helper()
	select {
	case err := <-failed:
		if !errors.Is(err, want) {
			t.Errorf("OnError got %v, want %v", err, want)
		}
	default:
		t.Errorf("OnError was not called, want %v", want)
	}
	if len(failed) != 0 {
		t.Errorf("%d more errors", len(failed))
	}
}

// A kind that failed before the pause keeps its error and its backoff; the
// kinds the pause cut off have neither and go with Resume's full diff.
func TestPauseKeepsTheFailureOfAKindBeforeIt(t *testing.T) {
	logs := logcanary.Capture(t)
	r := newRig(t, transport.KindRelay)
	r.tr.FailNext("save", transport.ErrRecordTooLarge)
	var p *Publisher
	during, paused := pauseOnce(&p)
	// owner_ask is urgent: a cycle reads it first.
	ask := &fakeSource{kind: "owner_ask"}
	cut := []*fakeSource{{kind: "target", during: during}, {kind: "workbench", during: during}}
	for _, s := range append([]*fakeSource{ask}, cut...) {
		s.set(item("1", `{"v":1}`))
	}
	reads := func() [2]int { return [2]int{len(ask.readTimes()), len(cut[0].readTimes()) + len(cut[1].readTimes())} }
	failed := make(chan error, 16)
	ft := newFakeTime()
	p = r.publisherWith(Config{Clock: ft.Now, OnError: func(err error) { failed <- err }}, ask, cut[0], cut[1])
	ru := startFake(t, p, ft)
	<-paused
	ru.settle(0)
	if got, want := reads(), [2]int{1, 1}; got != want {
		t.Fatalf("reads [ask, the others] at the pause = %v, want %v", got, want)
	}
	wantFailure(t, failed, transport.ErrRecordTooLarge)
	if !strings.Contains(logs.String(), "kinds retried: owner_ask\n") {
		t.Errorf("the log does not name owner_ask alone as retried: %q", logs.String())
	}

	n := ft.armedCount()
	p.ResumeFor("switch")
	ru.settle(n)
	if got, want := reads(), [2]int{1, 3}; got != want {
		t.Errorf("reads after Resume = %v, want %v: the cut-off kinds at once, owner_ask on its backoff", got, want)
	}
	ru.step(RetryFirst)
	if got, want := reads(), [2]int{2, 3}; got != want {
		t.Errorf("reads after the backoff = %v, want %v", got, want)
	}
}

// A refusal that arrives with the pause is the transport's, not the pause's:
// it is reported, and the relay's retry_after_s holds after Resume.
func TestPauseKeepsARefusalThatArrivesWithIt(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	ask, target := &fakeSource{kind: "owner_ask"}, &fakeSource{kind: "target"}
	ask.set(item("1", `{"v":1}`))
	target.set(item("1", `{"v":1}`))
	reads := func() [2]int { return [2]int{len(ask.readTimes()), len(target.readTimes())} }
	tr := newStuckWrite(r.tr, "save")
	tr.refuse = rateLimited(3)
	failed := make(chan error, 16)
	ft := newFakeTime()
	p := r.publisherWith(Config{Transport: tr, Clock: ft.Now, OnError: func(err error) { failed <- err }}, ask, target)
	p.graceTimer = newFakeTime().Timer // never runs out
	ru := startFake(t, p, ft)
	<-tr.writing
	paused := make(chan struct{})
	go func() {
		p.PauseFor("switch")
		close(paused)
	}()
	for !p.pausedForTest() {
		runtime.Gosched()
	}
	close(tr.answer)
	<-paused
	ru.settle(0)
	wantFailure(t, failed, transport.ErrRateLimited)

	n := ft.armedCount()
	p.ResumeFor("switch")
	ru.settle(n)
	if got, want := reads(), [2]int{1, 0}; got != want {
		t.Errorf("reads after Resume = %v, want %v: the relay's 3 s hold", got, want)
	}
	ru.step(3 * time.Second)
	if got, want := reads(), [2]int{2, 1}; got != want {
		t.Errorf("reads after the relay's 3 s = %v, want %v", got, want)
	}
}

// A pause during one source of a kind ends the cycle before the kind's next
// source, though the read itself went well: in the publish and in the first
// load's count.
func TestPauseForEndsAKindBetweenItsSources(t *testing.T) {
	for name, counting := range map[string]bool{"publish": false, "count": true} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, transport.KindRelay)
			var p *Publisher
			during, paused := pauseOnce(&p)
			a, b := &fakeSource{kind: "target", during: during}, &fakeSource{kind: "target", during: during}
			p = r.publisher(a, b)
			if counting {
				r.setLinked(false)
				r.cycle(p)
				r.setLinked(true)
				r.advance(time.Second)
			}
			rep := r.cycle(p)
			<-paused
			if n := len(a.readTimes()) + len(b.readTimes()); n != 1 {
				t.Errorf("%d reads in a cycle paused during its first, want 1", n)
			}
			if !rep.Aborted || !slices.Equal(rep.Unfinished, []Kind{"target"}) {
				t.Errorf("cycle = %+v, want aborted with target left", rep)
			}
		})
	}
}

// A kind the pause cut off during the first load has neither gone through
// nor failed: the fill goes on after Resume and ends with nothing missing.
func TestPauseLeavesTheFirstLoadOfACutOffKindOpen(t *testing.T) {
	f := newFillRig(t)
	f.link()
	during, paused := pauseOnce(&f.p)
	// The first read of target is the count's, the second the publish's.
	f.target.during = func() {
		if len(f.target.readTimes()) == 2 {
			during()
		}
	}
	rep, err := f.step(time.Second)
	if err != nil || !rep.Aborted || !slices.Contains(rep.Unfinished, "target") {
		t.Fatalf("Cycle = %+v %v, want target cut off by the pause", rep, err)
	}
	<-paused
	f.wantReady(false)
	f.p.mu.Lock()
	through, bad := f.p.fill.through["target"], f.p.fill.failed["target"]
	f.p.mu.Unlock()
	if through || bad {
		t.Errorf("the cut-off kind counts as through %v, failed %v; want neither", through, bad)
	}
	f.p.ResumeFor("switch")
	if _, err := f.step(time.Second); err != nil {
		t.Fatal(err)
	}
	f.wantReady(true)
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
	ru := startFake(t, p, ft)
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
