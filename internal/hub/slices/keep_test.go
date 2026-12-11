package slices

import (
	"context"
	"errors"
	"regexp"
	"slices"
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
