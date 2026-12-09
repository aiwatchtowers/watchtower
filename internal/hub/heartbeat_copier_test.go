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

	"watchtower/internal/hub/transport"
)

// copyRig is a HeartbeatCopier over a settable stamp and a copy whose
// answer the test sets, with every copy's stamp and every log line kept.
type copyRig struct {
	c *HeartbeatCopier

	mu      sync.Mutex
	stamp   time.Time
	copies  []time.Time
	failed  int
	err     error
	hold    chan struct{} // non-nil: each copy waits for it
	entered chan struct{} // a copy started (buffered)
	lines   []string
}

func newCopyRig() *copyRig {
	r := &copyRig{entered: make(chan struct{}, 16)}
	r.c = NewHeartbeatCopier(r.stamped, r.copy)
	r.c.logf = func(format string, args ...any) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.lines = append(r.lines, fmt.Sprintf(format, args...))
	}
	return r
}

func (r *copyRig) stamped() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stamp
}

func (r *copyRig) setStamp(at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stamp = at
}

func (r *copyRig) answer(failed int, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed, r.err = failed, err
}

func (r *copyRig) copy(_ context.Context, at time.Time) (int, int, error) {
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

// notify notifies and lets the copier finish what it took.
func (r *copyRig) notify() {
	r.c.Notify()
	synctest.Wait()
}

var stamp0 = time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)

func TestHeartbeatCopy_NotifyNeverBlocksThePublisher(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCopyRig()
		r.hold = make(chan struct{})
		r.setStamp(stamp0)
		stop := r.run()
		defer stop()
		r.c.Notify()
		<-r.entered // the first copy runs and waits
		latest := stamp0
		for i := range 100 {
			latest = stamp0.Add(time.Duration(i+1) * time.Minute)
			r.setStamp(latest)
			r.c.Notify() // returns at once: a blocked send would hang the bubble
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
		r.setStamp(stamp0)
		r.answer(0, transport.ErrUnavailable)
		stop := r.run()
		defer stop()
		r.notify()
		next := stamp0.Add(15 * time.Minute)
		r.setStamp(next)
		r.answer(0, nil)
		r.notify()
		got := r.copied()
		if len(got) != 2 || !got[1].Equal(next) {
			t.Fatalf("copies %v: the restamp after a failed copy was not copied", got)
		}
	})
}

func TestHeartbeatCopy_WrittenAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCopyRig()
		r.setStamp(stamp0)
		stop := r.run()
		r.notify()
		stop()
		// A new copier (the hub restarted) copies on its first notify: it
		// keeps no state of what the last one wrote.
		again := newCopyRig()
		again.setStamp(stamp0)
		stop = again.run()
		defer stop()
		again.notify()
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
		r.notify()
		if got := r.copied(); len(got) != 0 {
			t.Fatalf("copied %v before the heartbeat was built", got)
		}
	})
}

func TestHeartbeatCopy_LogsOncePerFailureStreak(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCopyRig()
		r.setStamp(stamp0)
		stop := r.run()
		defer stop()
		r.answer(0, errors.New("relay down"))
		for range 3 {
			r.notify()
		}
		if n := len(r.logLines()); n != 1 {
			t.Fatalf("%d lines for one failing streak: %q", n, r.logLines())
		}
		r.answer(0, nil)
		r.notify() // a clean copy ends the streak
		r.answer(1, nil)
		for range 3 {
			r.notify()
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
		r.notify()
		r.answer(0, errors.New("relay down"))
		r.notify()
		if n := len(r.logLines()); n != 3 {
			t.Fatalf("%d lines after a clean copy and a failure, want 3", n)
		}
	})
}

func TestHeartbeatCopy_StopWaitsForTheCopyInFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCopyRig()
		r.hold = make(chan struct{})
		r.setStamp(stamp0)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.c.Run(ctx)
		}()
		r.c.Notify()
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
