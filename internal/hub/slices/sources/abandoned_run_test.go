package sources

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/dbtest"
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
	const session = 1 // no read gets as far as finding none
	runs := map[string]func(ctx context.Context, d *db.DB, workbench int64) error{
		"session report: refs": func(ctx context.Context, d *db.DB, wb int64) error {
			_, err := buildReport(ctx, d, wb, session, false)
			return err
		},
		"session report: refresh": func(ctx context.Context, d *db.DB, wb int64) error {
			sessionreport.Refresh(ctx, d, wb, []string{"branch:acme"}, sessionreport.RefreshOptions{SessionID: session})
			return ctx.Err() // it reports a failed read in its note
		},
		"session report: build": func(ctx context.Context, d *db.DB, wb int64) error {
			_, err := sessionreport.Build(ctx, d, wb, session, sessionreport.Options{})
			return err
		},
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

// Past its first read too, each run's statements go to the driver under the
// run's ctx, down to the last one.
func TestReportReadsRunEveryStatementUnderTheRunsContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchtower.db")
	seed, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	wb := insertWorkbench(t, seed, "acme", t.TempDir())
	target := insertTarget(t, seed, wb, targetSeed{status: "in_progress"})
	session := insertSession(t, seed, wb, sessionSeed{})
	exec(t, seed, `INSERT INTO terminal_session_targets (session_id, target_id, first_at, last_at)
		VALUES (?, ?, '2026-09-29T10:00:00Z', '2026-09-29T10:00:00Z')`, session, target)
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	runs := map[string]struct {
		read func(ctx context.Context, d *db.DB) error
		last string // a part of the run's last statement
	}{
		"session report": {func(ctx context.Context, d *db.DB) error {
			_, err := buildReport(ctx, d, wb, session, false)
			return err
		}, "FROM owner_asks"},
		"session summaries": {func(ctx context.Context, d *db.DB) error {
			_, err := sessionreport.Summaries(ctx, d, wb)
			return err
		}, "FROM workbench_pr_states"},
		"git status": {func(ctx context.Context, d *db.DB) error {
			_, err := NewGitRefresher(d, GitRefresherOptions{}).readStatus(ctx, wb)
			return err
		}, "FROM projects"},
	}
	type runKey struct{}
	for name, c := range runs {
		t.Run(name, func(t *testing.T) {
			var last string
			var seen []context.Context
			d := &db.DB{DB: dbtest.OpenWatched(t, path, func(ctx context.Context, query string) {
				last = query
				seen = append(seen, ctx)
				if ctx.Value(runKey{}) == nil {
					t.Errorf("a statement ran without the run's ctx: %s", query)
				}
			})}
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), runKey{}, true))
			defer cancel()
			if err := c.read(ctx, d); err != nil {
				t.Fatal(err)
			}
			// A ctx that keeps the run's values but not its cancel would leave
			// the statement queued after the run gave up.
			cancel()
			for i, sc := range seen {
				if sc.Err() == nil {
					t.Errorf("statement %d ran under a ctx the run's cancel does not end", i)
				}
			}
			if !strings.Contains(last, c.last) {
				t.Errorf("the last statement is %q, want one with %q", last, c.last)
			}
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

// awaitAbandoned waits until every run f gave up on has returned: a cut run
// whose fake ends with its ctx may still be unwinding when the pass is over.
func awaitAbandoned(f *inflight) {
	f.mu.Lock()
	runs := slices.Collect(maps.Values(f.runs))
	f.mu.Unlock()
	for _, r := range runs {
		<-r.done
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

// The return of a run given up on wakes the loop when a run was skipped for
// its key: that one starts at once, not after Idle. All times are bubble time.
func TestTheSkippedRunStartsWhenTheAbandonedOneReturns(t *testing.T) {
	// Each case builds one runner whose fake run calls fetch; ask is what
	// makes a second run due while the first is still out.
	type rig struct {
		run func(context.Context) error
		ask func()
	}
	cases := map[string]struct {
		build func(t *testing.T, fetch func()) rig
		// askAt is when ask is called (the first run was given up on at its
		// timeout before), returnAt when that run returns: between the pass
		// that skips the second run and the next idle one.
		askAt, returnAt time.Duration
	}{
		"git status": {
			build: func(t *testing.T, fetch func()) rig {
				d := db.OpenTestDB(t)
				wb := insertWorkbench(t, d, "acme", "/tmp/acme")
				g := NewGitRefresher(d, GitRefresherOptions{Fetch: func(context.Context, int64) (workbenchgit.Status, error) {
					fetch()
					return okStatus("main", false, 0), nil
				}})
				return rig{run: g.Run, ask: func() { g.SessionStateChanged(wb) }}
			},
			askAt: 21 * time.Second, returnAt: 37 * time.Second, // skipped at 30 s, its spacing
		},
		"session report": {
			build: func(t *testing.T, fetch func()) rig {
				r := newReportRig(t)
				_, session := r.seed()
				r.setLive(session, true)
				run := r.runner(ReportTiming{}, func(context.Context, int64, int64, bool) (sessionreport.Report, error) {
					fetch()
					return cliReport(t, session), nil
				})
				return rig{run: run.Run, ask: func() { run.RequestReport(session) }}
			},
			askAt: 31 * time.Second, returnAt: 33 * time.Second, // skipped at once
		},
		"session summaries": {
			build: func(t *testing.T, fetch func()) rig {
				r := newReportRig(t)
				wb, session := r.seed()
				r.setLive(session, true)
				run := r.runner(ReportTiming{}, nil)
				run.o.Now = time.Now
				run.o.Summaries = func(context.Context, int64) ([]sessionreport.Summary, error) {
					fetch()
					return nil, nil
				}
				return rig{run: run.Run, ask: func() { run.SessionStateChanged(wb) }}
			},
			askAt: 21 * time.Second, returnAt: 28 * time.Second, // skipped at 25 s, the signal's gap
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			logs := captureLog(t)
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				var mu sync.Mutex
				var starts []time.Duration
				r := c.build(t, func() {
					mu.Lock()
					starts = append(starts, time.Since(start))
					first := len(starts) == 1
					mu.Unlock()
					if first { // ignores its ctx
						time.Sleep(c.returnAt - time.Since(start))
					}
				})
				ctx, stop := context.WithTimeout(context.Background(), c.returnAt+time.Second)
				defer stop()
				time.AfterFunc(c.askAt, r.ask)
				_ = r.run(ctx)
				synctest.Wait()
				mu.Lock()
				defer mu.Unlock()
				if !slices.Equal(starts, []time.Duration{0, c.returnAt}) {
					t.Errorf("runs started at %v, want 0 s and %v, when the first returned", starts, c.returnAt)
				}
				if got := strings.Count(logs(), "still running"); got != 1 {
					t.Errorf("%d \"still running\" lines, want 1:\n%s", got, logs())
				}
			})
		})
	}
}
