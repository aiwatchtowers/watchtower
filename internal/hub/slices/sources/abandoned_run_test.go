package sources

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/sessionreport"
	"watchtower/internal/workbenchgit"
)

// A run given up on at its timeout (spec
// docs/superpowers/specs/2026-12-28-switch-under-starved-hub-design.md §3):
// its reads leave the queue of the pool's one connection, and while it has
// not returned no second run starts for its session or workbench.

// holdConn takes the pool's one connection.
func holdConn(t *testing.T, d *db.DB) *sql.Conn {
	t.Helper()
	c, err := d.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestTimedOutReportReadLeavesNoWaiter(t *testing.T) {
	runs := map[string]func(ctx context.Context, d *db.DB, workbench int64) error{
		"session summaries": func(ctx context.Context, d *db.DB, wb int64) error {
			_, err := sessionreport.Summaries(ctx, d, wb)
			return err
		},
		"git status": func(ctx context.Context, d *db.DB, wb int64) error {
			_, err := NewGitRefresher(d, GitRefresherOptions{}).readStatus(ctx, wb)
			return err
		},
	}
	for name, read := range runs {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := db.OpenTestDB(t)
				wb := insertWorkbench(t, d, "acme", "/tmp/acme")
				held := holdConn(t, d)
				before := d.Stats().WaitCount
				returned := make(chan struct{})
				_, err := bounded(context.Background(), 20*time.Second, func(ctx context.Context) (struct{}, error) {
					defer close(returned)
					return struct{}{}, read(ctx, d, wb)
				})
				if !errors.Is(err, errRunTimedOut) {
					t.Errorf("the run ended with %v, want errRunTimedOut", err)
				}
				synctest.Wait()
				if !ended(returned) {
					t.Error("the timed-out read still waits for the connection")
				}
				if got := d.Stats().WaitCount - before; got != 1 {
					t.Errorf("%d waits for the connection, want the timed-out read's one", got)
				}
				if err := held.Close(); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if s := d.Stats(); s.WaitCount-before != 1 || s.InUse != 0 {
					t.Errorf("after the connection came back: %d waits, %d in use; want 1 and 0", s.WaitCount-before, s.InUse)
				}
			})
		})
	}
}

// captureLog collects the log of the test; the returned func reads it.
func captureLog(t *testing.T) func() string {
	t.Helper()
	var mu sync.Mutex
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&lockedWriter{mu: &mu, w: &buf})
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
}

// stubbornRun is a fake run that ignores its context while blocked, and
// counts its starts.
type stubbornRun struct {
	mu     sync.Mutex
	starts int
	block  chan struct{} // nil = returns at once
}

// run is one run; it returns its number.
func (s *stubbornRun) run() int {
	s.mu.Lock()
	s.starts++
	n, block := s.starts, s.block
	s.mu.Unlock()
	if block != nil {
		<-block
	}
	return n
}

func (s *stubbornRun) setBlock(block chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.block = block
}

func (s *stubbornRun) started() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.starts
}

func TestNoSecondRunWhileAnAbandonedOneLives(t *testing.T) {
	const line = "still running"
	// Each case drives one runner: pass runs its due work after moving the
	// clock past every cadence, good reports whether the first run's value is
	// the stored one.
	type rig struct {
		pass func()
		good func() bool
	}
	cases := map[string]func(t *testing.T, s *stubbornRun) rig{
		"git status": func(t *testing.T, s *stubbornRun) rig {
			r := newGitRig(t)
			wb := insertWorkbench(t, r.d, "acme", "/tmp/acme")
			r.fetch = func(int64) (workbenchgit.Status, error) {
				return okStatus("main", false, s.run()), nil
			}
			g := r.refresher(GitTiming{})
			return rig{
				pass: func() { r.advance(10 * time.Minute); g.RefreshDue(context.Background()) },
				good: func() bool { v, ok := g.Status(wb); return ok && v.Changes == 1 },
			}
		},
		"session report": func(t *testing.T, s *stubbornRun) rig {
			r := newReportRig(t)
			_, session := r.seed()
			r.setLive(session, true)
			run := r.runner(ReportTiming{}, func(context.Context, int64, int64, bool) (sessionreport.Report, error) {
				rep := cliReport(t, session)
				rep.Progress.Done = 100 + s.run()
				return rep, nil
			})
			return rig{
				pass: func() { r.advance(10 * time.Minute); run.RunDue(context.Background()) },
				good: func() bool {
					all, err := run.Reports(context.Background())
					return err == nil && all[session].Progress.Done == 101
				},
			}
		},
		"session summaries": func(t *testing.T, s *stubbornRun) rig {
			r, run := summaryRig(t, func(context.Context, int64) ([]sessionreport.Summary, error) {
				return []sessionreport.Summary{{SessionID: 1, Done: s.run()}}, nil
			})
			wb, session := r.seed()
			r.setLive(session, true)
			return rig{
				pass: func() { r.advance(10 * time.Minute); run.RunDue(context.Background()) },
				good: func() bool { v, ok := run.Summary(wb, 1); return ok && v.Done == 1 },
			}
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			logs := captureLog(t)
			synctest.Test(t, func(t *testing.T) {
				s := &stubbornRun{}
				r := build(t, s)
				r.pass()
				if s.started() != 1 || !r.good() {
					t.Fatalf("first pass: %d starts, stored %v", s.started(), r.good())
				}
				block := make(chan struct{})
				s.setBlock(block)
				for range 4 { // the first times out, the rest find it alive
					r.pass()
				}
				if s.started() != 2 {
					t.Errorf("%d runs started, want 2: none beside the abandoned one", s.started())
				}
				if !r.good() {
					t.Error("the stored value was not kept")
				}
				if got := strings.Count(logs(), line); got != 1 {
					t.Errorf("%d %q lines, want 1:\n%s", got, line, logs())
				}
				close(block)
				s.setBlock(nil)
				synctest.Wait()
				if !r.good() {
					t.Error("the abandoned run's late result was stored")
				}
				r.pass()
				if s.started() != 3 || r.good() {
					t.Errorf("after the abandoned run returned: %d starts, old value %v; want a third run's value", s.started(), r.good())
				}
			})
		})
	}
}

// A skipped run stays due: it starts on the first pass after the abandoned
// one returned, with no wait for its cadence, and is not reported as started.
func TestARunSkippedForAnAbandonedOneStaysDue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newGitRig(t)
		stuck := insertWorkbench(t, r.d, "acme", "/tmp/acme")
		other := insertWorkbench(t, r.d, "beta", "/tmp/beta")
		block := make(chan struct{})
		release := sync.OnceFunc(func() { close(block) })
		defer release()
		r.fetch = func(id int64) (workbenchgit.Status, error) {
			if id == stuck {
				<-block
			}
			return okStatus("main", false, 0), nil
		}
		g := r.refresher(GitTiming{})
		g.RefreshDue(context.Background())
		r.advance(120 * time.Second)
		if got := g.RefreshDue(context.Background()); !slices.Equal(got, []int64{other}) {
			t.Fatalf("started %v beside the abandoned run, want the other workbench %d only", got, other)
		}
		release()
		synctest.Wait()
		if got := g.RefreshDue(context.Background()); !slices.Equal(got, []int64{stuck}) {
			t.Fatalf("started %v once the abandoned run returned, want %d at once", got, stuck)
		}
	})
}

// A run cut by a stop is on its way out: the next pass (a restarted loop)
// waits for it instead of skipping, and gives it up at the run's timeout.
func TestARunCutByAStopIsWaitedForThenGivenUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newGitRig(t)
		wb := insertWorkbench(t, r.d, "acme", "/tmp/acme")
		block := make(chan struct{})
		release := sync.OnceFunc(func() { close(block) })
		defer release()
		r.fetch = func(int64) (workbenchgit.Status, error) {
			<-block
			return okStatus("main", false, 0), nil
		}
		g := r.refresher(GitTiming{})
		ctx, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()
		g.RefreshDue(ctx)

		start := time.Now()
		if got := g.RefreshDue(context.Background()); len(got) != 0 || time.Since(start) != StandardGitTiming.Timeout {
			t.Fatalf("started %v after %v, want nothing after the %v timeout", got, time.Since(start), StandardGitTiming.Timeout)
		}
		start = time.Now()
		if got := g.RefreshDue(context.Background()); len(got) != 0 || time.Since(start) != 0 {
			t.Fatalf("a given-up run: started %v after %v, want a skip at once", got, time.Since(start))
		}
		release()
		synctest.Wait()
		if got := g.RefreshDue(context.Background()); !slices.Equal(got, []int64{wb}) {
			t.Fatalf("started %v once it returned, want %d", got, wb)
		}
	})
}
