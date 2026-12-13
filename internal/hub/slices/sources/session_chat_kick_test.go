package sources

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionfeed"
)

// kickTiming is the standard cadence with its gap set explicitly.
var kickTiming = ChatTiming{Every: 3 * time.Second, Timeout: 30 * time.Second, Wake: 2 * time.Second, MinGap: 750 * time.Millisecond}

// kickRig is a live session 7 the phone watches, read once at t.
func kickRig(t *testing.T, fetch ChatFetch) (*chatRig, *SessionChatSource) {
	t.Helper()
	r := newChatRig(t)
	r.live[7] = time.Now()
	s := r.source(fetch, kickTiming)
	r.watch(7, "", "")
	s.RunDue(context.Background())
	if r.callCount() != 1 {
		t.Fatalf("the open read %d times, want 1", r.callCount())
	}
	return r, s
}

func TestSessionChatKickUnwatchedIsNoop(t *testing.T) {
	r := newChatRig(t)
	s := r.source(nil, kickTiming)
	s.Kick(99)
	if _, due := s.takeDue(); len(due) != 0 {
		t.Fatalf("an unwatched kick made %d runs due", len(due))
	}
	if r.callCount() != 0 {
		t.Fatal("an unwatched kick read a feed")
	}

	// A kick of another session leaves a watched one alone.
	r, s = kickRig(t, nil)
	r.clock.advance(time.Second)
	s.Kick(99)
	if _, due := s.takeDue(); len(due) != 0 || r.callCount() != 1 {
		t.Fatalf("a kick of session 99 made %d runs of session 7 due", len(due))
	}
}

func TestSessionChatKickAfterExpiryIsNoop(t *testing.T) {
	r, s := kickRig(t, nil)
	r.clock.advance(handlers.ChatWatchLength + time.Second)
	s.Kick(7)
	s.RunDue(context.Background())
	if r.callCount() != 1 || len(s.runs) != 0 {
		t.Fatalf("a kick past the watch read %d times, %d runs left", r.callCount(), len(s.runs))
	}
}

func TestSessionChatKickMakesDueNow(t *testing.T) {
	ctx := context.Background()
	r, s := kickRig(t, nil)

	r.clock.advance(time.Second) // t+1s: not due by Every
	s.RunDue(ctx)
	if r.callCount() != 1 {
		t.Fatal("a run was due at 1 s without a kick")
	}
	s.Kick(7)
	s.RunDue(ctx)
	if r.callCount() != 2 {
		t.Fatalf("a kick 1 s after the read gave %d reads, want 2", r.callCount())
	}

	// The read just began (t+1s): a kick half a second later waits for the
	// gap, then the run is due with no further kick.
	r.clock.advance(500 * time.Millisecond)
	s.Kick(7)
	s.RunDue(ctx)
	if r.callCount() != 2 {
		t.Fatal("a kick inside the gap read at once")
	}
	if d, ok := s.kickWait(); !ok || d != 250*time.Millisecond {
		t.Fatalf("kickWait = %v, %v; want 250ms", d, ok)
	}
	r.clock.advance(250 * time.Millisecond)
	s.RunDue(ctx)
	if r.callCount() != 3 {
		t.Fatalf("the kick at the gap's end gave %d reads, want 3", r.callCount())
	}
	if _, ok := s.kickWait(); ok {
		t.Fatal("the read did not clear the kick")
	}
}

func TestSessionChatKickRespectsMinGap(t *testing.T) {
	ctx := context.Background()
	r, s := kickRig(t, nil)
	for range 5 {
		r.clock.advance(100 * time.Millisecond)
		s.Kick(7)
		s.RunDue(ctx)
	}
	if r.callCount() != 1 {
		t.Fatalf("kicks inside the gap read %d times", r.callCount()-1)
	}
	r.clock.advance(250 * time.Millisecond) // t+0.75s
	s.RunDue(ctx)
	s.RunDue(ctx)
	r.clock.advance(100 * time.Millisecond)
	s.RunDue(ctx)
	if r.callCount() != 2 {
		t.Fatalf("five kicks in one gap gave %d reads, want one", r.callCount()-1)
	}
}

func TestSessionChatKickDuringReadRunsOnceMore(t *testing.T) {
	ctx := context.Background()
	entered, release := make(chan struct{}), make(chan struct{})
	n := 0
	r, s := kickRig(t, func(_ context.Context, _ int64, _ string) ([]sessionfeed.Entry, error) {
		n++ // reads run one at a time, on RunDue's goroutine
		if n == 2 {
			entered <- struct{}{}
			<-release
		}
		return []sessionfeed.Entry{feedEntry(n, "read "+itoa(n))}, nil
	})

	r.clock.advance(3 * time.Second) // the regular read, which blocks
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.RunDue(ctx)
	}()
	<-entered
	s.Kick(7)
	r.clock.advance(time.Second)
	close(release)
	<-done
	if got := chatEntries(t, chatItems(t, s)["7"]); len(got) != 1 || got[0]["text"] != "read 2" {
		t.Fatalf("the read in flight stored %v, want its own entry", got)
	}

	s.RunDue(ctx) // the kick landed after that read began: once more
	s.RunDue(ctx)
	r.clock.advance(time.Second)
	s.RunDue(ctx)
	if r.callCount() != 3 {
		t.Fatalf("%d reads, want the open, the blocked one and one more", r.callCount())
	}
	if got := chatEntries(t, chatItems(t, s)["7"]); got[0]["text"] != "read 3" {
		t.Fatalf("stored %v, want the kicked read's", got)
	}
}

func TestSessionChatKickStormBounded(t *testing.T) {
	ctx := context.Background()
	r, s := kickRig(t, nil)
	for range 1000 {
		r.clock.advance(10 * time.Millisecond)
		s.Kick(7)
		s.RunDue(ctx)
	}
	if reads := r.callCount() - 1; reads > 14 || reads < 13 {
		t.Fatalf("1000 kicks over 10 s gave %d reads, want 13 or 14", reads)
	}
	// The kicks stop: the last gap's kick reads once, then the regular
	// cadence goes on.
	before := r.callCount()
	r.clock.advance(kickTiming.MinGap)
	s.RunDue(ctx)
	if r.callCount() != before+1 {
		t.Fatal("the storm's last kick was not read")
	}
	before = r.callCount()
	r.clock.advance(time.Second)
	s.RunDue(ctx)
	if r.callCount() != before {
		t.Fatal("a run read without a kick before Every")
	}
	r.clock.advance(2 * time.Second)
	s.RunDue(ctx)
	if r.callCount() != before+1 {
		t.Fatal("the regular cadence did not fire after the storm")
	}
}

// A run holding a cold open's full payload is not read on a kick: the pass
// releases the full payload without a read, and the kick reads after.
func TestSessionChatKickWaitsForTheHeldFullPayload(t *testing.T) {
	ctx := context.Background()
	r := newChatRig(t)
	r.live[7] = time.Now()
	s := r.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
		return longFeed(100), nil
	}, kickTiming)
	r.watch(7, "", "")
	s.RunDue(ctx) // the tail, the full payload held
	r.clock.advance(time.Second)
	s.Kick(7)
	if _, ok := s.kickWait(); ok {
		t.Fatal("a run holding its full payload waits on a kick timer")
	}
	s.RunDue(ctx) // neither saved nor a Wake later: nothing
	if r.callCount() != 1 {
		t.Fatal("a kick read over a held full payload")
	}
	r.clock.advance(time.Second) // a Wake after the tail
	s.RunDue(ctx)
	if _, _, n := entryIDs(t, stored(t, s, "7")); n != 100 || r.callCount() != 1 {
		t.Fatalf("the release stored %d entries after %d reads, want the full one and no read", n, r.callCount())
	}
	s.RunDue(ctx)
	if r.callCount() != 2 {
		t.Fatalf("the kick after the release gave %d reads, want 2", r.callCount())
	}
}

// A pass reads its feeds one after the other, so the gap of each counts from
// its own read's start: a kick landing during the second read, after a slow
// first one, waits MinGap from that second read's start.
func TestSessionChatKickGapCountsFromEachReadStart(t *testing.T) {
	ctx := context.Background()
	r := newChatRig(t)
	r.live[7], r.live[8] = time.Now(), time.Now()
	var mu sync.Mutex
	block := false
	entered := map[int64]chan struct{}{7: make(chan struct{}), 8: make(chan struct{})}
	release := map[int64]chan struct{}{7: make(chan struct{}), 8: make(chan struct{})}
	s := r.source(func(_ context.Context, id int64, _ string) ([]sessionfeed.Entry, error) {
		mu.Lock()
		b := block
		mu.Unlock()
		if b {
			entered[id] <- struct{}{}
			<-release[id]
		}
		return []sessionfeed.Entry{feedEntry(1, "read")}, nil
	}, kickTiming)
	r.watch(7, "", "")
	r.watch(8, "", "")
	s.RunDue(ctx)
	if r.callCount() != 2 {
		t.Fatalf("the opens read %d times, want 2", r.callCount())
	}

	mu.Lock()
	block = true
	mu.Unlock()
	r.clock.advance(3 * time.Second) // both due by Every
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.RunDue(ctx)
	}()
	waitEntered(t, entered[7], done)
	r.clock.advance(800 * time.Millisecond) // the first read is slow
	close(release[7])
	waitEntered(t, entered[8], done) // the second read starts 800 ms into the pass
	s.Kick(8)
	close(release[8])
	<-done
	mu.Lock()
	block = false
	mu.Unlock()
	if r.callCount() != 4 {
		t.Fatalf("the pass read %d times, want 4", r.callCount())
	}

	s.RunDue(ctx) // at the second read's start: the gap has not passed
	r.clock.advance(700 * time.Millisecond)
	s.RunDue(ctx)
	if r.callCount() != 4 {
		t.Fatal("the kicked feed was read before MinGap from its own read's start")
	}
	if d, ok := s.kickWait(); !ok || d != 50*time.Millisecond {
		t.Fatalf("kickWait %v %v, want 50ms", d, ok)
	}
	r.clock.advance(50 * time.Millisecond)
	s.RunDue(ctx)
	if r.callCount() != 5 || r.calls[4] != "8/" {
		t.Fatalf("calls %v, want one more read of session 8 at MinGap", r.calls)
	}
}

// A second kick of an already kicked run does not wake the loop again: its
// gap timer or read is already pending.
func TestSessionChatKickWakesOnce(t *testing.T) {
	r, s := kickRig(t, nil)
	drain := func() bool {
		select {
		case <-s.wake:
			return true
		default:
			return false
		}
	}
	drain()
	s.Kick(7)
	if !drain() {
		t.Fatal("the first kick did not wake the loop")
	}
	s.Kick(7)
	if drain() {
		t.Fatal("a second kick of a kicked run woke the loop")
	}
	r.clock.advance(kickTiming.MinGap)
	s.RunDue(context.Background())
	if r.callCount() != 2 {
		t.Fatalf("%d reads, want the open and one kicked", r.callCount())
	}
	s.Kick(7)
	if !drain() {
		t.Fatal("a kick after the kicked read did not wake the loop")
	}
}

// waitEntered waits for a blocked fetch to start, failing if the pass ended
// without starting it (instead of hanging until the package timeout).
func waitEntered(t *testing.T, entered <-chan struct{}, done <-chan struct{}) {
	t.Helper()
	select {
	case <-entered:
	case <-done:
		t.Fatal("the pass ended without starting the blocked read")
	}
}

// Every counts from the pass that took a run, not from its read's start: a
// slow read of the first feed does not stretch the second feed's cadence.
func TestSessionChatEveryCountsFromThePass(t *testing.T) {
	ctx := context.Background()
	r := newChatRig(t)
	r.live[7], r.live[8] = time.Now(), time.Now()
	var mu sync.Mutex
	block := false
	entered, release := make(chan struct{}), make(chan struct{})
	s := r.source(func(_ context.Context, id int64, _ string) ([]sessionfeed.Entry, error) {
		mu.Lock()
		b := block && id == 7
		block = block && id != 7
		mu.Unlock()
		if b {
			entered <- struct{}{}
			<-release
		}
		return []sessionfeed.Entry{feedEntry(1, "read")}, nil
	}, kickTiming)
	r.watch(7, "", "")
	r.watch(8, "", "")
	s.RunDue(ctx)

	mu.Lock()
	block = true
	mu.Unlock()
	r.clock.advance(kickTiming.Every) // the pass at Every
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.RunDue(ctx)
	}()
	waitEntered(t, entered, done)
	r.clock.advance(kickTiming.Every) // feed 7's read takes a whole Every
	close(release)
	<-done
	if r.callCount() != 4 {
		t.Fatalf("the pass read %d times, want 4", r.callCount())
	}

	// One Every after that pass's stamp both feeds are due again. Feed 7
	// reads now; feed 8's read began only now, so the MinGap floor holds it
	// until MinGap after that start — not until Every after it.
	s.RunDue(ctx)
	if r.callCount() != 5 || r.calls[4] != "7/" {
		t.Fatalf("calls %v, want feed 7 read again and feed 8 held by the floor", r.calls)
	}
	if d, ok := s.kickWait(); !ok || d != kickTiming.MinGap {
		t.Fatalf("kickWait = %v, %v; want the floor's %v", d, ok, kickTiming.MinGap)
	}
	r.clock.advance(kickTiming.MinGap - time.Millisecond)
	s.RunDue(ctx)
	if r.callCount() != 5 {
		t.Fatalf("calls %v, want feed 8 held until the floor ends", r.calls)
	}
	r.clock.advance(time.Millisecond)
	s.RunDue(ctx)
	s.RunDue(ctx)
	if r.callCount() != 6 || r.calls[5] != "8/" {
		t.Fatalf("calls %v, want feed 8 read once at the floor's end", r.calls)
	}
	if _, ok := s.kickWait(); ok {
		t.Fatal("a floor wait is left after the held read")
	}
}

// loopPasses runs s.Run in the caller's synctest bubble until the loop
// blocks, then stops it and returns how many passes it made. Run calls
// Active once per pass; past maxLoopPasses the loop is cancelled, so a loop
// that keeps passing fails the test instead of hanging it. The rig's own
// clock does not move: only a read that advances it does.
func loopPasses(t *testing.T, s *SessionChatSource) int {
	t.Helper()
	const maxLoopPasses = 20
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var passes atomic.Int64
	active := s.o.Active
	s.o.Active = func() bool {
		if passes.Add(1) > maxLoopPasses {
			cancel()
		}
		return active()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = s.Run(ctx)
	}()
	synctest.Wait()
	cancel()
	<-done
	return int(passes.Load())
}

// takeWake is the loop's select taking the pending wake before a pass.
func takeWake(t *testing.T, s *SessionChatSource) {
	t.Helper()
	select {
	case <-s.wake:
	default:
		t.Fatal("no wake was pending")
	}
}

// A kick inside its run's floor, whose floor ends while the same pass reads
// another feed, is read by the next pass at once: the wake that started the
// pass is gone and no gap timer is left to arm, so it must not wait for the
// tick.
func TestSessionChatKickFloorEndingInAPassReadsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newChatRig(t)
		r.live[7], r.live[8] = time.Now(), time.Now()
		var slow atomic.Bool
		s := r.source(func(_ context.Context, id int64, _ string) ([]sessionfeed.Entry, error) {
			if id == 8 && slow.Load() {
				r.clock.advance(700 * time.Millisecond)
			}
			return []sessionfeed.Entry{feedEntry(1, "read")}, nil
		}, kickTiming)
		r.watch(7, "", "")
		s.RunDue(context.Background()) // feed 7 read at t0
		r.clock.advance(100 * time.Millisecond)
		r.watch(8, "", "") // its open read takes 700 ms
		slow.Store(true)
		s.Kick(7) // inside feed 7's floor
		takeWake(t, s)

		if n := loopPasses(t, s); n != 2 {
			t.Fatalf("the loop made %d passes, want 2 (feed 8, then the kicked feed 7)", n)
		}
		if got := r.callCount(); got != 3 || r.calls[1] != "8/" || r.calls[2] != "7/" {
			t.Fatalf("calls %v, want feed 7 read again right after feed 8's slow read", r.calls)
		}
	})
}

// A run the not-live hold keeps back (a finished session, its payload
// stored) is past Every and its floor, yet the loop does not pass again
// for it: one pass, no read, then the loop waits for the tick.
func TestSessionChatNotLiveHoldDoesNotSpin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newChatRig(t)
		s := r.source(nil, kickTiming)
		r.watch(7, "", "")
		s.RunDue(context.Background()) // stored, not live
		r.clock.advance(kickTiming.Every + time.Second)

		if n := loopPasses(t, s); n != 1 {
			t.Fatalf("the loop made %d passes over a held run, want 1", n)
		}
		if r.callCount() != 1 {
			t.Fatalf("calls %v, want only the open read", r.calls)
		}
	})
}

// A kick that waited for a held full payload is read in the pass right
// after the one that stored it, the floor having ended long before.
func TestSessionChatKickReadsRightAfterTheFullRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newChatRig(t)
		r.live[7] = time.Now()
		s := r.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
			return longFeed(100), nil
		}, kickTiming)
		r.watch(7, "", "")
		s.RunDue(context.Background()) // the tail, the full payload held
		r.clock.advance(time.Second)
		s.Kick(7)
		takeWake(t, s)
		r.clock.advance(time.Second) // a Wake after the tail: the release is due

		if n := loopPasses(t, s); n != 2 {
			t.Fatalf("the loop made %d passes, want 2 (the release, then the kicked read)", n)
		}
		if r.callCount() != 2 {
			t.Fatalf("calls %v, want the open and the kicked read", r.calls)
		}
	})
}

// kickWait is nextPass's floor timer, for tests that pin it.
func (s *SessionChatSource) kickWait() (time.Duration, bool) {
	_, d, ok := s.nextPass()
	return d, ok
}

// A floor that ends exactly when the pass ends counts as ended: the run is
// read by the next pass at once, not left between "still held" and "no
// timer to arm" until the tick.
func TestSessionChatKickFloorEndingWithThePassReadsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newChatRig(t)
		r.live[7], r.live[8] = time.Now(), time.Now()
		var slow atomic.Bool
		s := r.source(func(_ context.Context, id int64, _ string) ([]sessionfeed.Entry, error) {
			if id == 8 && slow.Load() {
				r.clock.advance(650 * time.Millisecond) // to feed 7's floor end
			}
			return []sessionfeed.Entry{feedEntry(1, "read")}, nil
		}, kickTiming)
		r.watch(7, "", "")
		s.RunDue(context.Background()) // feed 7 read at t0
		r.clock.advance(100 * time.Millisecond)
		r.watch(8, "", "")
		slow.Store(true)
		s.Kick(7)
		takeWake(t, s)

		if n := loopPasses(t, s); n != 2 {
			t.Fatalf("the loop made %d passes, want 2", n)
		}
		if got := r.callCount(); got != 3 || r.calls[2] != "7/" {
			t.Fatalf("calls %v, want feed 7 read again at its floor's end", r.calls)
		}
	})
}

// With no floor and no cadence (MinGap and Every zero) nothing holds a
// just-read live run, so the loop does not pass again on its own: one pass
// per wake, not a spin.
func TestSessionChatZeroTimingDoesNotSpin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newChatRig(t)
		r.live[7] = time.Now()
		s := r.source(nil, ChatTiming{Timeout: 30 * time.Second, Wake: 2 * time.Second})
		r.watch(7, "", "")

		if n := loopPasses(t, s); n != 1 {
			t.Fatalf("the loop made %d passes with zero timings, want 1", n)
		}
		if r.callCount() != 1 {
			t.Fatalf("calls %v, want the one open read", r.calls)
		}
	})
}

// A run whose watchAt is not its key's open watch's ReceivedAt (a watch
// without one, replaced by a new request after it ended) could never store
// again; prune drops it, so the new watch reads as an open instead of
// re-passing a held full payload that store keeps refusing.
func TestSessionChatPruneDropsARunOfAnotherWatch(t *testing.T) {
	ctx := context.Background()
	r := newChatRig(t)
	r.live[7] = time.Now()
	s := r.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
		return longFeed(100), nil
	}, kickTiming)
	r.watches.Watch(handlers.ChatWatch{SessionID: 7, Expires: r.clock.Now().Add(handlers.ChatWatchLength)})
	s.RunDue(ctx) // the tail, the full payload held, watchAt zero
	if r.callCount() != 1 {
		t.Fatalf("the open read %d times, want 1", r.callCount())
	}
	r.clock.advance(handlers.ChatWatchLength)
	now := r.clock.Now()
	r.watches.Watch(handlers.ChatWatch{SessionID: 7, Expires: now.Add(handlers.ChatWatchLength), ReceivedAt: now})

	s.RunDue(ctx)
	if r.callCount() != 2 {
		t.Fatalf("calls %v, want the new watch read as an open", r.calls)
	}
	if run := s.runs[chatKey{session: 7}]; run == nil || !run.watchAt.Equal(now) {
		t.Fatal("the run is not the new watch's")
	}
	if again, _, _ := s.nextPass(); again {
		t.Fatal("a pass is still owed right after the new watch's open")
	}
}

// nextPass decides from one clock read. With a clock that moves on every
// read, a kicked run whose floor ends between two reads must either be read
// in this pass or get a timer no longer than the floor's remainder at the
// decision's read; a second read that sees the floor over, after a first
// that saw it held, would leave the run with neither and wait for the tick.
func TestSessionChatNextPassReadsTheClockOnce(t *testing.T) {
	r, s := kickRig(t, nil) // feed 7 read at t0
	r.clock.advance(700 * time.Millisecond)
	s.Kick(7)                               // the floor has 50 ms left
	r.clock.stepping(60 * time.Millisecond) // past the floor's 50 ms by the next read

	again, wait, timed := s.nextPass()
	if !again && (!timed || wait > 50*time.Millisecond) {
		t.Fatalf("nextPass = again %v, wait %v, timed %v; want the kicked run read now or within its 50 ms floor", again, wait, timed)
	}
}
