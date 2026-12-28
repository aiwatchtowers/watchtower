package slices

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/transport"
	"watchtower/internal/logcanary"
)

func kept(id string) Item { return Item{ID: id, Keep: true} }

// A kept record (Item.Keep) is a failed source for its kind: the record
// stays as published, the kind is stuck from its first such cycle, and a
// key rotation's republish does not finish while the record waits for its
// reseal.
func TestKeptRecordCountsAsAFailedSource(t *testing.T) {
	logs := logcanary.Capture(t)
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "target"}
	src.set(item("1", `{"id":1}`), item("2", `{"id":2}`))
	p := r.publisher(src)
	r.cycle(p)
	if err := r.kr.Rotate(identity.ReasonManual); err != nil {
		t.Fatal(err)
	}
	r.advance(time.Second)
	first := r.clock()
	src.set(item("1", `{"id":1}`), kept("2"))
	rep := r.cycle(p)
	if !slices.Contains(rep.Failed, "target") || !slices.Equal(rep.Unfinished, []Kind{"target"}) || rep.Deleted != 0 {
		t.Fatalf("kept record: failed %v, unfinished %v, deleted %d", rep.Failed, rep.Unfinished, rep.Deleted)
	}
	if _, ok := r.live()[r.wireName("target-2")]; !ok {
		t.Fatal("the kept record was deleted")
	}
	if at, ok := p.StuckSince(); !ok || !at.Equal(first) {
		t.Fatalf("StuckSince = %v %v, want %v", at, ok, first)
	}
	done := regexp.MustCompile(`hub: rotation republish: complete`)
	if done.MatchString(logs.String()) {
		t.Fatal("the rotation republish finished with a record not resealed")
	}
	r.advance(time.Second)
	src.set(item("1", `{"id":1}`), item("2", `{"id":2}`))
	r.cycle(p)
	if _, ok := p.StuckSince(); ok {
		t.Fatal("still stuck after the record was rebuilt")
	}
	if !done.MatchString(logs.String()) {
		t.Fatalf("no complete republish once the record was rebuilt: %q", logs.String())
	}
}

// A kept record next to a sibling whose save failed is one failure: the
// kind backs off once (RetryFirst), not twice.
func TestKeptRecordAndAFailedSaveBackOffOnce(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	r.tr.FailNext("save", transport.ErrUnavailable)
	src := &fakeSource{kind: "target"}
	src.set(item("1", `{"v":1}`), kept("2"))
	ru := r.runFake(src)
	ru.step(RetryFirst)
	if n := len(src.readTimes()); n != 2 {
		t.Fatalf("read %d times after RetryFirst, want 2 (one backoff step)", n)
	}
}

// PublishPastRetry drops a kind's failure backoff: the kind goes on the next
// cycle (a revoked grant's records do not wait out the retry), where a
// PublishNow waits.
func TestPublishPastRetryDropsTheRetryHold(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "target"}
	src.set(kept("1"))
	ru := r.runFake(src) // the kept record: retried in RetryFirst
	ru.publishNow("target")
	if n := len(src.readTimes()); n != 1 {
		t.Fatalf("PublishNow read %d times inside the backoff, want 1", n)
	}
	src.set()
	n := ru.ft.armedCount()
	ru.p.PublishPastRetry("target")
	ru.settle(n)
	if n := len(src.readTimes()); n != 2 {
		t.Fatalf("PublishPastRetry read %d times, want 2", n)
	}
}

// A PublishPastRetry landing between Run's read of the past-retry marks and
// its take of the dirty kinds (the take spends the kind's dirty mark while
// its retry still holds it) still sends the kind on the next pass: the
// past-retry mark outlives that take until a cycle tried the kind.
func TestPublishPastRetryBetweenMarksAndTakeStillGoes(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "target"}
	src.set(kept("1"))
	ft := newFakeTime()
	p := r.publisherWith(Config{Clock: ft.Now}, src)
	var armed atomic.Bool
	p.pastRetryHook = func() {
		if armed.CompareAndSwap(true, false) {
			p.PublishPastRetry("target")
		}
	}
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
	ru.settle(0) // the kept record: retried in RetryFirst
	src.set()
	n := ft.armedCount()
	armed.Store(true)
	p.poke()
	ru.settle(n)
	if armed.Load() {
		t.Fatal("the hook never ran")
	}
	if n := len(src.readTimes()); n != 2 {
		t.Fatalf("a PublishPastRetry between the marks and the take read %d times, want 2", n)
	}
	n = ft.armedCount()
	p.poke()
	ru.settle(n)
	if n := len(src.readTimes()); n != 2 {
		t.Fatalf("the mark outlived the cycle that tried the kind: %d reads, want 2", n)
	}
}

// PublishPastRetry drops the publisher's own backoff, never the relay's
// RATE_LIMITED retry_after_s: the kind waits for the relay's time.
func TestPublishPastRetryKeepsTheRelaysRetryAfter(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "target"}
	src.set(item("1", `{"v":0}`))
	ru := r.runFake(src)
	ru.step(RelaySpacing)
	r.tr.FailNext("save", rateLimited(30))
	src.set(item("1", `{"v":1}`))
	ru.publishNow("target") // held for 30 s
	if n := len(src.readTimes()); n != 2 {
		t.Fatalf("read %d times, want 2 (start + the rate-limited save)", n)
	}
	n := ru.ft.armedCount()
	ru.p.PublishPastRetry("target")
	ru.settle(n)
	if n := len(src.readTimes()); n != 2 {
		t.Fatalf("PublishPastRetry went past the relay's retry_after_s: %d reads, want 2", n)
	}
	ru.step(30*time.Second - time.Millisecond)
	if n := len(src.readTimes()); n != 2 {
		t.Fatalf("read %d times before retry_after_s ran out", n)
	}
	ru.step(time.Millisecond)
	if n := len(src.readTimes()); n != 3 {
		t.Fatalf("read %d times when retry_after_s ran out, want 3", n)
	}
}

// runFakeHook is runFake with Run's past-retry hook set before Run starts.
func (r *rig) runFakeHook(hook func(*Publisher), sources ...Source) *runner {
	r.t.Helper()
	ft := newFakeTime()
	p := r.publisherWith(Config{Clock: ft.Now}, sources...)
	p.pastRetryHook = func() { hook(p) }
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
	ru.settle(0)
	return ru
}

// An epoch rotation that stops the cycle before a marked kind's turn
// keeps that kind's past-retry mark: it goes at once after the abort, not
// after the abort's backoff.
func TestPastRetryMarkSurvivesAnEpochAbortBeforeItsTurn(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	target, workbench := &fakeSource{kind: "target"}, &fakeSource{kind: "workbench"}
	target.set(item("1", `{"v":0}`))
	workbench.set(item("1", `{"v":0}`))
	var armed atomic.Bool
	ru := r.runFakeHook(func(p *Publisher) {
		if armed.CompareAndSwap(true, false) {
			p.PublishNow("target") // the same cycle as the marked workbench
		}
	}, target, workbench)
	ru.step(RelaySpacing)
	target.set(item("1", `{"v":1}`))
	target.during = func() {
		target.mu.Lock()
		target.during = nil
		target.mu.Unlock()
		if err := r.kr.Rotate(identity.ReasonManual); err != nil {
			t.Error(err)
		}
	}
	workbench.set(item("1", `{"v":1}`))
	armed.Store(true)
	n := ru.ft.armedCount()
	ru.p.PublishPastRetry("workbench")
	ru.settle(n)
	if n := len(target.readTimes()); n != 2 {
		t.Fatalf("target read %d times, want 2 (start + the aborted cycle)", n)
	}
	if n := len(workbench.readTimes()); n != 2 {
		t.Fatalf("the marked kind the abort never started read %d times, want 2 (start + at once after the abort)", n)
	}
}

// A past-retry mark set after Run read the marks, for a kind the cycle
// then joined, is spent by that cycle (no extra read); one set while the
// kind's own read runs survives it (the kind goes again).
func TestPastRetryMarkClearsOnlyWhatTheCycleStarted(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	target, track, workbench := &fakeSource{kind: "target"}, &fakeSource{kind: "track"}, &fakeSource{kind: "workbench"}
	target.set(item("1", `{"v":0}`))
	track.set(item("1", `{"v":0}`))
	workbench.set(item("1", `{"v":0}`))
	ru := r.runFake(target, track, workbench)
	ru.step(RelaySpacing)
	target.during = func() {
		target.mu.Lock()
		target.during = nil
		target.mu.Unlock()
		ru.p.PublishPastRetry("workbench") // joins this cycle before track
	}
	n := ru.ft.armedCount()
	ru.p.PublishNow("target", "track")
	ru.settle(n)
	if n := len(track.readTimes()); n != 2 {
		t.Fatalf("track read %d times, want 2", n)
	}
	if n := len(workbench.readTimes()); n != 2 {
		t.Fatalf("the joined kind read %d times, want 2", n)
	}
	n = ru.ft.armedCount()
	ru.p.poke()
	ru.settle(n)
	if n := len(workbench.readTimes()); n != 2 {
		t.Fatalf("the joined kind's mark outlived the cycle that read it: %d reads, want 2", n)
	}

	workbench.during = func() {
		workbench.mu.Lock()
		workbench.during = nil
		workbench.mu.Unlock()
		ru.p.PublishPastRetry("workbench") // a newer mark, mid-read
	}
	ru.publishNow("workbench")
	if n := len(workbench.readTimes()); n != 4 {
		t.Fatalf("a mark set during the kind's own read: %d reads, want 4 (it goes again)", n)
	}
}

// PublishPastRetry keeps the relay's RATE_LIMITED hold but resets the
// publisher's own backoff: a failure after the relay's time retries after
// RetryFirst, not after the doubled backoff from before.
func TestPublishPastRetryResetsTheOwnBackoffUnderARateLimit(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "target"}
	src.set(item("1", `{"v":0}`))
	ru := r.runFake(src)
	ru.step(RelaySpacing)
	r.tr.FailNext("save", transport.ErrUnavailable)
	r.tr.FailNext("save", transport.ErrUnavailable)
	r.tr.FailNext("save", rateLimited(30))
	r.tr.FailNext("save", transport.ErrUnavailable)
	src.set(item("1", `{"v":1}`))
	ru.publishNow("target") // fails: backoff 1 s
	ru.step(RetryFirst)     // fails: backoff 2 s
	ru.step(2 * RetryFirst) // RATE_LIMITED: held 30 s
	if n := len(src.readTimes()); n != 4 {
		t.Fatalf("read %d times, want 4 (start + three failed saves)", n)
	}
	n := ru.ft.armedCount()
	ru.p.PublishPastRetry("target")
	ru.settle(n)
	if n := len(src.readTimes()); n != 4 {
		t.Fatalf("PublishPastRetry went past the relay's retry_after_s: %d reads", n)
	}
	ru.step(30 * time.Second) // fails again: the reset backoff waits RetryFirst
	if n := len(src.readTimes()); n != 5 {
		t.Fatalf("read %d times when retry_after_s ran out, want 5", n)
	}
	ru.step(RetryFirst)
	if n := len(src.readTimes()); n != 6 {
		t.Fatalf("read %d times RetryFirst after the failure, want 6 (the own backoff was reset)", n)
	}
}

// A link-state read that keeps failing while a past-retry mark waits backs
// off like any failure: the mark drops the kind's retry hold once, not the
// new hold every failed cycle installs (no hot loop), and it stays until a
// cycle actually starts the kind.
func TestPastRetryMarkBacksOffOnALinkedError(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "target"}
	src.set(kept("1"))
	ft := newFakeTime()
	p := r.publisherWith(Config{Clock: ft.Now}, src)
	var failing, calls atomic.Int32
	p.c.Linked = func() (bool, error) {
		calls.Add(1)
		if failing.Load() > 0 {
			failing.Add(-1)
			return false, errors.New("hubstate.db: disk I/O error")
		}
		return true, nil
	}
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
	ru.settle(0) // the kept record: retried in RetryFirst
	src.set()
	failing.Store(3)
	base := calls.Load()
	n := ft.armedCount()
	p.PublishPastRetry("target")
	ru.settle(n)
	if got := calls.Load() - base; got != 1 {
		t.Fatalf("link state read %d times before the first wait, want 1 (no hot loop)", got)
	}
	// Each later failure waits its backoff too: one link-state read per
	// step (the heartbeat kind's own retries share the reads).
	for range 2 {
		before := calls.Load()
		ru.step(RetryFirst)
		if got := calls.Load() - before; got > 1 {
			t.Fatalf("link state read %d times in one RetryFirst step, want at most 1", got)
		}
	}
	if n := len(src.readTimes()); n != 1 {
		t.Fatalf("source read %d times while the link state failed, want 1", n)
	}
	for range 8 {
		if failing.Load() == 0 && len(src.readTimes()) == 2 {
			break
		}
		ru.step(RetryFirst)
	}
	if n := len(src.readTimes()); n != 2 {
		t.Fatalf("source read %d times once the link state read, want 2 (the kind went once the link state read)", n)
	}
	n = ft.armedCount()
	p.poke()
	ru.settle(n)
	if n := len(src.readTimes()); n != 2 {
		t.Fatalf("the mark outlived the cycle that started the kind: %d reads, want 2", n)
	}
}

// ErrKeepPublished leaves the kind as published and is no failure: nothing is
// deleted, the kind is not stuck, no retry runs and the first load does not
// wait for it. A rotation's republish still does.
func TestKeepPublishedHoldsUpNothing(t *testing.T) {
	logs := logcanary.Capture(t)
	f := newFillRig(t)
	f.link()
	f.cycle(f.p)
	f.rotate()
	fail := func(err error) {
		f.digest.mu.Lock()
		defer f.digest.mu.Unlock()
		f.digest.err = err
	}
	fail(fmt.Errorf("%w: disk", ErrKeepPublished))
	rep, err := f.step(time.Second)
	if err != nil || rep.Deleted != 0 || len(rep.Failed) != 0 || len(rep.Unfinished) != 0 || !slices.Equal(rep.Kept, []Kind{"digest"}) {
		t.Fatalf("report %+v, error %v", rep, err)
	}
	if _, ok := f.live()[f.wireName("digest-1")]; !ok {
		t.Fatal("the published record was deleted")
	}
	if at, ok := f.p.StuckSince(); ok {
		t.Fatalf("stuck since %v", at)
	}
	f.wantReady(true)
	const done = "rotation republish: complete"
	if strings.Contains(logs.String(), done) {
		t.Fatal("the republish finished with a record not resealed")
	}
	fail(nil)
	if _, err := f.step(time.Second); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), done) {
		t.Fatalf("no complete republish once the source could be read: %q", logs.String())
	}
}
