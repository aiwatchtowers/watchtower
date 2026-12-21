package hub

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/slices"
	"watchtower/internal/hub/transport"
)

// copyRig is a HeartbeatCopier over a copy whose answer the test sets,
// with every copy's stamp and every log line kept.
type copyRig struct {
	c *HeartbeatCopier

	mu     sync.Mutex
	copies []time.Time
	failed int
	err    error
	hold   chan struct{} // non-nil: each copy waits for it
	// cancelled: a copy whose context ended fails with its error, as the
	// processor's save does.
	cancelled bool
	entered   chan struct{} // a copy started (buffered)
	lines     []string
}

func newCopyRig() *copyRig {
	r := &copyRig{entered: make(chan struct{}, 16)}
	r.c = NewHeartbeatCopier(r.copy)
	r.c.logf = func(format string, args ...any) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.lines = append(r.lines, fmt.Sprintf(format, args...))
	}
	return r
}

func (r *copyRig) answer(failed int, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed, r.err = failed, err
}

func (r *copyRig) copy(ctx context.Context, at time.Time) (int, int, error) {
	r.mu.Lock()
	hold := r.hold
	r.mu.Unlock()
	r.entered <- struct{}{}
	if hold != nil {
		<-hold
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.copies = append(r.copies, at)
	if r.cancelled && ctx.Err() != nil {
		return 0, 1, ctx.Err()
	}
	return 1, r.failed, r.err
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
		saved := onSavedWith(nil, func() time.Time { return built }, r.c.Notify)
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
