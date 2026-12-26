package hub

import (
	"context"
	"errors"
	"fmt"
	stdslices "slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/slices"
	"watchtower/internal/hub/transport"
)

// copyRig is a HeartbeatCopier over a copy whose answer the test sets,
// with every copy's stamp and phones and every log line kept. Its retry timer
// is the test's: each wait asked for is kept and only fire ends one.
type copyRig struct {
	c *HeartbeatCopier

	mu     sync.Mutex
	copies []time.Time
	onlys  [][]string // the phones each copy named (nil = every phone)
	res    actions.HeartbeatCopyResult
	err    error
	waits  []time.Duration
	timer  chan time.Time // the wait running now (nil = none)
	hold   chan struct{}  // non-nil: each copy waits for it
	// cancelled: a copy whose context ended fails with its error, as the
	// processor's save does.
	cancelled bool
	entered   chan struct{} // a copy started (buffered)
	lines     []string
}

func newCopyRig() *copyRig {
	r := &copyRig{entered: make(chan struct{}, 16)}
	r.answer(0, nil)
	r.c = NewHeartbeatCopier(r.copy)
	r.c.after = r.after
	r.c.logf = func(format string, args ...any) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.lines = append(r.lines, fmt.Sprintf(format, args...))
	}
	return r
}

// answer makes the next copies write one phone and fail for failed others.
func (r *copyRig) answer(failed int, err error) {
	res := actions.HeartbeatCopyResult{Written: 1}
	for i := range failed {
		res.Failed = append(res.Failed, fmt.Sprintf("phone-%d", i+1))
	}
	r.answerWith(res, err)
}

func (r *copyRig) answerWith(res actions.HeartbeatCopyResult, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.res, r.err = res, err
}

// after is the copier's timer.
func (r *copyRig) after(d time.Duration) (<-chan time.Time, func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ch := make(chan time.Time, 1)
	r.waits, r.timer = append(r.waits, d), ch
	return ch, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.timer == ch {
			r.timer = nil
		}
	}
}

// fire ends the running wait and lets the copier finish its retry.
func (r *copyRig) fire(t *testing.T) {
	t.Helper()
	r.mu.Lock()
	ch := r.timer
	r.timer = nil
	r.mu.Unlock()
	if ch == nil {
		t.Fatal("no retry is waiting")
	}
	ch <- time.Now()
	synctest.Wait()
}

func (r *copyRig) waiting() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.timer != nil
}

// waited is every wait asked for so far.
func (r *copyRig) waited() []time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return stdslices.Clone(r.waits)
}

// named is the phones each copy named.
func (r *copyRig) named() [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return stdslices.Clone(r.onlys)
}

func (r *copyRig) copy(ctx context.Context, at time.Time, only []string) (actions.HeartbeatCopyResult, error) {
	r.mu.Lock()
	hold := r.hold
	r.mu.Unlock()
	r.entered <- struct{}{}
	if hold != nil {
		<-hold
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.copies, r.onlys = append(r.copies, at), append(r.onlys, only)
	if r.cancelled && ctx.Err() != nil {
		return actions.HeartbeatCopyResult{Failed: []string{"phone-1"}}, ctx.Err()
	}
	return r.res, r.err
}

func (r *copyRig) copied() []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]time.Time(nil), r.copies...)
}

func (r *copyRig) logLines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.lines...)
}

// run starts the copier; the returned stop cancels it and waits for Run.
func (r *copyRig) run() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.c.Run(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

// notify notifies a saved stamp and lets the copier finish what it took.
func (r *copyRig) notify(at time.Time) {
	r.c.Notify(at)
	synctest.Wait()
}

var stamp0 = time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)

func TestHeartbeatCopy_NotifyNeverBlocksThePublisher(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCopyRig()
		r.hold = make(chan struct{})
		stop := r.run()
		defer stop()
		r.c.Notify(stamp0)
		<-r.entered // the first copy runs and waits
		latest := stamp0
		for i := range 100 {
			latest = stamp0.Add(time.Duration(i+1) * time.Minute)
			r.c.Notify(latest) // returns at once: a blocked send would hang the bubble
		}
		r.mu.Lock()
		close(r.hold)
		r.hold = nil
		r.mu.Unlock()
		synctest.Wait()
		got := r.copied()
		if len(got) == 0 || len(got) > 2 {
			t.Fatalf("%d copies for 101 notifies, want 1 or 2", len(got))
		}
		if !got[len(got)-1].Equal(latest) {
			t.Fatalf("last copy of %v, want the latest stamp %v", got[len(got)-1], latest)
		}
	})
}

func TestHeartbeatCopy_DataSavedCopyFailedKeepsDataTruth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCopyRig()
		r.answer(0, transport.ErrUnavailable)
		stop := r.run()
		defer stop()
		r.notify(stamp0)
		next := stamp0.Add(15 * time.Minute)
		r.answer(0, nil)
		r.notify(next)
		got := r.copied()
		if len(got) != 2 || !got[1].Equal(next) {
			t.Fatalf("copies %v: the restamp after a failed copy was not copied", got)
		}
	})
}

func TestHeartbeatCopy_WrittenAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCopyRig()
		stop := r.run()
		r.notify(stamp0)
		stop()
		// A new copier (the hub restarted) copies on its first notify: it
		// keeps no state of what the last one wrote.
		again := newCopyRig()
		stop = again.run()
		defer stop()
		again.notify(stamp0)
		if got := again.copied(); len(got) != 1 || !got[0].Equal(stamp0) {
			t.Fatalf("after a restart: copies %v", got)
		}
	})
}

func TestHeartbeatCopy_NoStampNoCopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCopyRig()
		stop := r.run()
		defer stop()
		r.notify(time.Time{})
		if got := r.copied(); len(got) != 0 {
			t.Fatalf("copied %v before the heartbeat was built", got)
		}
	})
}

func TestHeartbeatCopy_LogsOncePerFailureStreak(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCopyRig()
		stop := r.run()
		defer stop()
		r.answer(0, errors.New("relay down"))
		for range 3 {
			r.notify(stamp0)
		}
		if n := len(r.logLines()); n != 1 {
			t.Fatalf("%d lines for one failing streak: %q", n, r.logLines())
		}
		r.answer(0, nil)
		r.notify(stamp0) // a clean copy ends the streak
		r.answer(1, nil)
		for range 3 {
			r.notify(stamp0)
		}
		lines := r.logLines()
		if len(lines) != 2 {
			t.Fatalf("%d lines, want a second one for the new streak: %q", len(lines), lines)
		}
		for _, l := range lines {
			if !strings.HasPrefix(l, "hub: heartbeat copy to mailbox failed") {
				t.Fatalf("line %q", l)
			}
		}
		r.answer(0, nil)
		r.notify(stamp0)
		r.answer(0, errors.New("relay down"))
		r.notify(stamp0)
		if n := len(r.logLines()); n != 3 {
			t.Fatalf("%d lines after a clean copy and a failure, want 3", n)
		}
	})
}

func TestHeartbeatCopy_StopWaitsForTheCopyInFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCopyRig()
		r.hold = make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.c.Run(ctx)
		}()
		r.c.Notify(stamp0)
		<-r.entered
		cancel()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("Run returned while its copy was still running")
		default:
		}
		close(r.hold)
		<-done
		if got := r.copied(); len(got) != 1 {
			t.Fatalf("copies %v", got)
		}
	})
}

// The copy carries the stamp of the heartbeat that saved (read at OnSaved),
// never a newer one built since whose save is pending or failed.
func TestHeartbeatCopy_CopiesTheSavedStampNotANewerBuiltOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCopyRig()
		built := stamp0
		saved := onSavedWith(nil, func() time.Time { return built }, r.c.Notify, r.c.Refresh)
		saved(slices.KindHeartbeat, "heartbeat", stamp0, false)
		built = stamp0.Add(15 * time.Minute) // built, its save not done
		stop := r.run()
		defer stop()
		synctest.Wait()
		if got := r.copied(); len(got) != 1 || !got[0].Equal(stamp0) {
			t.Fatalf("copies %v, want the saved stamp %v only", got, stamp0)
		}
	})
}

// Notifies pending together copy the newest saved stamp, whatever their order.
func TestHeartbeatCopy_PendingNotifiesCopyTheNewestSaved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCopyRig()
		later := stamp0.Add(15 * time.Minute)
		r.c.Notify(later)
		r.c.Notify(stamp0)
		stop := r.run()
		defer stop()
		synctest.Wait()
		if got := r.copied(); len(got) != 1 || !got[0].Equal(later) {
			t.Fatalf("copies %v, want %v once", got, later)
		}
	})
}

// A notify still pending when the hub stops is not copied on the ended context.
func TestHeartbeatCopy_PendingNotifyAtShutdownCopiesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for range 20 { // select picks at random between a ready ctx and channel
			r := newCopyRig()
			r.c.Notify(stamp0)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			r.c.Run(ctx)
			if got := r.copied(); len(got) != 0 {
				t.Fatalf("copied %v on an ended context", got)
			}
		}
	})
}

// A copy cut by the hub's stop is not a failure to log.
func TestHeartbeatCopy_CopyCutByShutdownLogsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCopyRig()
		r.hold = make(chan struct{})
		r.cancelled = true
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.c.Run(ctx)
		}()
		r.c.Notify(stamp0)
		<-r.entered
		cancel()
		close(r.hold)
		<-done
		if lines := r.logLines(); len(lines) != 0 {
			t.Fatalf("logged %q for a copy cut by the stop", lines)
		}
	})
}

// Refresh copies the last saved stamp once more: the hint moved, the
// heartbeat did not.
func TestHeartbeatCopy_RefreshCarriesTheLastSavedStamp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCopyRig()
		stop := r.run()
		defer stop()
		r.notify(stamp0)
		r.c.Refresh()
		synctest.Wait()
		if got := r.copied(); len(got) != 2 || !got[0].Equal(stamp0) || !got[1].Equal(stamp0) {
			t.Fatalf("copies %v, want %v twice", got, stamp0)
		}
		if named := r.named(); named[1] != nil {
			t.Fatalf("the refresh named %v, want every phone", named[1])
		}
	})
}

// With no heartbeat saved there is no stamp to copy: Refresh asks for
// nothing, and the first Notify copies as ever.
func TestHeartbeatCopy_RefreshWithNothingSavedCopiesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCopyRig()
		stop := r.run()
		defer stop()
		r.c.Refresh()
		synctest.Wait()
		if got := r.copied(); len(got) != 0 {
			t.Fatalf("copied %v with no heartbeat saved", got)
		}
		r.notify(stamp0)
		if got := r.copied(); len(got) != 1 || !got[0].Equal(stamp0) {
			t.Fatalf("copies %v, want %v once", got, stamp0)
		}
	})
}

func TestHeartbeatCopy_RetriesOnTheSchedule(t *testing.T) {
	schedule := []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute}
	for _, tc := range []struct {
		name  string
		res   actions.HeartbeatCopyResult
		err   error
		lines int // logged for the streak
	}{
		{"failed", actions.HeartbeatCopyResult{Failed: []string{"B"}}, transport.ErrUnavailable, 1},
		{"skipped", actions.HeartbeatCopyResult{Skipped: []string{"B"}}, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newCopyRig()
				r.answerWith(tc.res, tc.err)
				stop := r.run()
				defer stop()
				r.notify(stamp0)
				for range schedule {
					r.fire(t)
				}
				if got := r.waited(); !stdslices.Equal(got, schedule) || r.waiting() {
					t.Fatalf("waits %v (one more running: %v), want %v", got, r.waiting(), schedule)
				}
				if got := r.copied(); len(got) != 4 || !got[3].Equal(stamp0) {
					t.Fatalf("copies %v, want %v four times", got, stamp0)
				}

				// A notify starts the schedule again; one that comes during a
				// wait copies at once, and the next failure waits 5 s again.
				r.notify(stamp0.Add(time.Minute))
				r.fire(t)
				later := stamp0.Add(2 * time.Minute)
				r.notify(later)
				want := append(stdslices.Clone(schedule), schedule[0], schedule[1], schedule[0])
				if got := r.waited(); !stdslices.Equal(got, want) {
					t.Fatalf("waits %v, want %v", got, want)
				}
				if got := r.copied(); len(got) != 7 || !got[6].Equal(later) {
					t.Fatalf("copies %v, want the 7th of %v at once", got, later)
				}
				if n := len(r.logLines()); n != tc.lines {
					t.Fatalf("%d lines, want %d: %q", n, tc.lines, r.logLines())
				}

				r.answer(0, nil) // a retry that reaches the phone ends them
				r.fire(t)
				if got := r.copied(); len(got) != 8 || r.waiting() {
					t.Fatalf("%d copies, a retry waiting: %v, want 8 and none", len(got), r.waiting())
				}
			})
		})
	}
}

func TestHeartbeatCopy_RetryGoesOnlyToThePhoneThatMissedIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCopyRig()
		r.answerWith(actions.HeartbeatCopyResult{Written: 1, Skipped: []string{"B"}}, nil)
		stop := r.run()
		defer stop()
		r.notify(stamp0)
		r.answerWith(actions.HeartbeatCopyResult{Skipped: []string{"B"}}, nil)
		r.fire(t)
		r.fire(t)
		r.notify(stamp0.Add(time.Minute))
		want := [][]string{nil, {"B"}, {"B"}, nil}
		if got := r.named(); !stdslices.EqualFunc(got, want, func(a, b []string) bool {
			return (a == nil) == (b == nil) && stdslices.Equal(a, b)
		}) {
			t.Fatalf("copies named %v, want %v (nil = every phone)", got, want)
		}
	})
}

// A copy that went without its hint, and one that failed as a whole, is tried
// again for every phone, those written included and one also skipped or failed.
func TestHeartbeatCopy_NoHintIsRetriedForEveryPhone(t *testing.T) {
	for name, res := range map[string]actions.HeartbeatCopyResult{
		"every phone written": {Written: 2, NoHint: true},
		"one also failed":     {Written: 1, Failed: []string{"B"}, NoHint: true},
		"nothing copied":      {},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newCopyRig()
				r.answerWith(res, errors.New("state unreadable"))
				stop := r.run()
				defer stop()
				r.notify(stamp0)
				r.answer(0, nil)
				r.fire(t)
				if named := r.named(); len(named) != 2 || named[1] != nil || r.waiting() {
					t.Fatalf("copies named %v (a retry waiting: %v), want one retry for every phone", named, r.waiting())
				}
				if n := len(r.logLines()); n != 1 {
					t.Fatalf("%d lines: %q", n, r.logLines())
				}
			})
		})
	}
}

func TestHeartbeatCopy_StopDuringARetryWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCopyRig()
		r.answerWith(actions.HeartbeatCopyResult{Skipped: []string{"B"}}, nil)
		stop := r.run()
		defer stop()
		r.notify(stamp0)
		if !r.waiting() {
			t.Fatal("no retry is waiting")
		}
		stop() // returns once Run has
		if got := r.copied(); len(got) != 1 || r.waiting() || len(r.logLines()) != 0 {
			t.Fatalf("after the stop: copies %v, timer running %v, lines %q", got, r.waiting(), r.logLines())
		}
	})
}

// A notify taken together with an earlier wake leaves its own wake behind:
// that one copies nothing and leaves the running wait alone.
func TestHeartbeatCopy_ALeftoverWakeChangesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCopyRig()
		r.answerWith(actions.HeartbeatCopyResult{Skipped: []string{"B"}}, nil)
		stop := r.run()
		defer stop()
		r.notify(stamp0)
		r.c.ch <- struct{}{}
		synctest.Wait()
		if n := len(r.copied()); n != 1 || !r.waiting() || len(r.waited()) != 1 {
			t.Fatalf("%d copies, waits %v (running: %v), want one copy and its first wait", n, r.waited(), r.waiting())
		}
	})
}
