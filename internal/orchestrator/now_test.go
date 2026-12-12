package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/llmusage"
	"watchtower/internal/prompts"
)

var nowT0 = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// nowClock is the fake clock of the Now tests.
type nowClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *nowClock) Now() time.Time   { c.mu.Lock(); defer c.mu.Unlock(); return c.at }
func (c *nowClock) Set(at time.Time) { c.mu.Lock(); c.at = at; c.mu.Unlock() }

// fakeGen counts the calls and answers with reply (or err).
type fakeGen struct {
	mu      sync.Mutex
	calls   int
	reply   string
	err     error
	system  string
	prompt  string
	purpose string
}

func (g *fakeGen) Generate(ctx context.Context, system, prompt string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls++
	g.system, g.prompt = system, prompt
	g.purpose, _ = llmusage.PurposeFrom(ctx)
	return g.reply, g.err
}

func (g *fakeGen) count() int { g.mu.Lock(); defer g.mu.Unlock(); return g.calls }

func nowDeps(d *db.DB, clock *nowClock, gen func(context.Context, string, string) (string, error)) NowDeps {
	return NowDeps{DB: d, Live: liveOf(), Generate: gen, Now: clock.Now}
}

func sweep(t *testing.T, deps NowDeps) {
	t.Helper()
	r := NewNowRefresher(deps, t.Logf)
	t.Cleanup(r.Close)
	require.NoError(t, r.Sweep(context.Background()))
}

func nowRow(t *testing.T, d *db.DB, wb int64) db.OrchestratorNow {
	t.Helper()
	row, ok, err := d.GetOrchestratorNow(context.Background(), wb)
	require.NoError(t, err)
	require.True(t, ok, "a Now row")
	return row
}

// Event fixtures with explicit times (the table defaults are the wall clock).

func sessionAt(t *testing.T, d *db.DB, wb int64, created time.Time) int64 {
	t.Helper()
	id := newSession(t, d, wb, "billing", 0)
	exec(t, d, `UPDATE terminal_sessions SET created_at = ? WHERE id = ?`, stamp(created), id)
	return id
}

func askAt(t *testing.T, d *db.DB, wb int64, created time.Time) int64 {
	t.Helper()
	session := sessionAt(t, d, wb, created.Add(-time.Hour))
	id := newAsk(t, d, wb, session, "Which plan?", "")
	exec(t, d, `UPDATE owner_asks SET created_at = ? WHERE id = ?`, stamp(created), id)
	return id
}

func TestOrchestratorNow_RebuildsOnEvent(t *testing.T) {
	before := nowT0.Add(-time.Hour)
	after := nowT0.Add(time.Minute)
	kinds := []struct {
		name  string
		plant func(t *testing.T, d *db.DB, wb int64) string // returns the trigger
	}{
		{"session started", func(t *testing.T, d *db.DB, wb int64) string {
			return fmt.Sprintf("#%d started", sessionAt(t, d, wb, after))
		}},
		{"session finished", func(t *testing.T, d *db.DB, wb int64) string {
			id := sessionAt(t, d, wb, before)
			exec(t, d, `UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`,
				after.Add(789*time.Millisecond).Format("2006-01-02T15:04:05.000Z"), id)
			return fmt.Sprintf("#%d finished", id)
		}},
		{"ask opened", func(t *testing.T, d *db.DB, wb int64) string {
			return fmt.Sprintf("ask #%d opened", askAt(t, d, wb, after))
		}},
		{"ask answered", func(t *testing.T, d *db.DB, wb int64) string {
			id := askAt(t, d, wb, before)
			exec(t, d, `UPDATE owner_asks SET status = 'answered', answer = '{}', answered_at = ? WHERE id = ?`, stamp(after), id)
			return fmt.Sprintf("ask #%d answered", id)
		}},
		{"twin item done", func(t *testing.T, d *db.DB, wb int64) string {
			id := exec(t, d, `INSERT INTO watchman_items (workbench_id, kind, ref_kind, ref_id, state, outcome, created_at, decided_at)
				VALUES (?, 'ask', 'ask', 1, 'done', 'answered', ?, ?)`, wb, stamp(before), stamp(after))
			return fmt.Sprintf("Watchman item #%d done", id)
		}},
		{"target status change", func(t *testing.T, d *db.DB, wb int64) string {
			tgt := newTarget(t, d, wb, "Billing export", "in_progress")
			exec(t, d, `INSERT INTO target_status_history (target_id, from_status, to_status, changed_at, actor)
				VALUES (?, NULL, 'todo', ?, 'agent')`, tgt, stamp(before))
			exec(t, d, `INSERT INTO target_status_history (target_id, from_status, to_status, changed_at, actor)
				VALUES (?, 'todo', 'in_progress', ?, 'agent')`, tgt, stamp(after))
			return fmt.Sprintf("target #%d moved to in_progress", tgt)
		}},
	}
	for _, k := range kinds {
		t.Run(k.name, func(t *testing.T) {
			d := db.OpenTestDB(t)
			wb := newWorkbench(t, d)
			require.NoError(t, d.SaveOrchestratorNow(context.Background(), wb, "old", "Refresh", nowT0, nil))
			trigger := k.plant(t, d, wb)
			clock := &nowClock{at: nowT0.Add(6 * time.Minute)}
			gen := &fakeGen{reply: "Billing moves on."}

			sweep(t, nowDeps(d, clock, gen.Generate))

			assert.Equal(t, 1, gen.count())
			row := nowRow(t, d, wb)
			assert.Equal(t, "Billing moves on.", row.Body)
			assert.Equal(t, trigger, row.Trigger)
			assert.Equal(t, stamp(clock.Now()), row.BuiltAt, "built_at is when the brief was read")
			assert.Equal(t, prompts.OrchestratorNow, gen.purpose, "tagged for the ledger and the light tier")
			assert.Equal(t, prompts.Defaults[prompts.OrchestratorNow], gen.system)
			assert.True(t, strings.HasPrefix(gen.prompt, "=== DATA ===\n"), "the brief follows the data line")
		})
	}

	t.Run("no event, no call", func(t *testing.T) {
		d := db.OpenTestDB(t)
		wb := newWorkbench(t, d)
		require.NoError(t, d.SaveOrchestratorNow(context.Background(), wb, "old", "Refresh", nowT0, nil))
		sessionAt(t, d, wb, before) // read by the last build
		gen := &fakeGen{reply: "x"}
		sweep(t, nowDeps(d, &nowClock{at: nowT0.Add(time.Hour)}, gen.Generate))
		assert.Zero(t, gen.count())
	})

	t.Run("an event in the second of the last read", func(t *testing.T) {
		d := db.OpenTestDB(t)
		wb := newWorkbench(t, d)
		require.NoError(t, d.SaveOrchestratorNow(context.Background(), wb, "old", "Refresh", nowT0, nil))
		sessionAt(t, d, wb, nowT0)
		gen := &fakeGen{reply: "x"}
		clock := &nowClock{at: nowT0.Add(5*time.Minute - time.Second)}
		deps := nowDeps(d, clock, gen.Generate)
		sweep(t, deps)
		assert.Zero(t, gen.count(), "inside the floor")
		clock.Set(nowT0.Add(5 * time.Minute))
		sweep(t, deps)
		assert.Equal(t, 1, gen.count(), "due after the floor: the brief may have missed it")
		clock.Set(nowT0.Add(20 * time.Minute))
		sweep(t, deps)
		assert.Equal(t, 1, gen.count(), "read by the second build")
	})

	t.Run("no row", func(t *testing.T) {
		d := db.OpenTestDB(t)
		wb := newWorkbench(t, d)
		sessionAt(t, d, wb, nowT0.Add(-25*time.Hour))
		gen := &fakeGen{reply: "x"}
		clock := &nowClock{at: nowT0}
		deps := nowDeps(d, clock, gen.Generate)
		sweep(t, deps)
		assert.Zero(t, gen.count(), "only events older than 24h")
		_, ok, err := d.GetOrchestratorNow(context.Background(), wb)
		require.NoError(t, err)
		assert.False(t, ok)

		sessionAt(t, d, wb, nowT0.Add(-23*time.Hour))
		sweep(t, deps)
		assert.Equal(t, 1, gen.count(), "an event of the last 24 hours")
	})
}

func TestOrchestratorNow_FiveMinuteFloor(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	sessionAt(t, d, wb, nowT0.Add(-time.Minute))
	gen := &fakeGen{reply: "Billing moves on."}
	clock := &nowClock{at: nowT0}
	deps := nowDeps(d, clock, gen.Generate)

	sweep(t, deps)
	require.Equal(t, 1, gen.count())
	for i := range 10 { // 10 events in 4 minutes
		at := nowT0.Add(time.Duration(i+1) * 24 * time.Second)
		sessionAt(t, d, wb, at)
		clock.Set(at.Add(time.Second))
		sweep(t, deps)
	}
	assert.Equal(t, 1, gen.count(), "one build inside the floor")

	clock.Set(nowT0.Add(5 * time.Minute))
	sweep(t, deps)
	assert.Equal(t, 2, gen.count(), "the second build at 5 minutes")

	// A restart: a new refresher (a new value) reads the floor off the row.
	sessionAt(t, d, wb, nowT0.Add(5*time.Minute+30*time.Second))
	clock.Set(nowT0.Add(6 * time.Minute))
	sweep(t, nowDeps(d, clock, gen.Generate))
	assert.Equal(t, 2, gen.count(), "the floor survives a restart")
	clock.Set(nowT0.Add(10 * time.Minute))
	sweep(t, nowDeps(d, clock, gen.Generate))
	assert.Equal(t, 3, gen.count())
}

func TestOrchestratorNow_FailureKeepsBody(t *testing.T) {
	for _, fail := range []struct {
		name  string
		reply string
		err   error
	}{
		{"model error", "", errors.New("model down")},
		{"empty result", "  \n ", nil},
	} {
		t.Run(fail.name, func(t *testing.T) {
			d := db.OpenTestDB(t)
			wb := newWorkbench(t, d)
			require.NoError(t, d.SaveOrchestratorNow(context.Background(), wb, "old", "Refresh", nowT0, nil))
			sessionAt(t, d, wb, nowT0.Add(time.Minute))
			gen := &fakeGen{reply: fail.reply, err: fail.err}
			clock := &nowClock{at: nowT0.Add(6 * time.Minute)}
			deps := nowDeps(d, clock, gen.Generate)

			sweep(t, deps)
			row := nowRow(t, d, wb)
			assert.Equal(t, "old", row.Body, "a failed build keeps the body")
			assert.Equal(t, stamp(nowT0), row.BuiltAt)
			assert.Equal(t, "Refresh", row.Trigger, "the card keeps the trigger of the body it shows")
			assert.NotEmpty(t, row.Error)
			assert.Equal(t, stamp(clock.Now()), row.ErrorAt)

			clock.Set(nowT0.Add(10 * time.Minute))
			sweep(t, deps)
			assert.Equal(t, 1, gen.count(), "the floor counts from the failure")

			gen.mu.Lock()
			gen.reply, gen.err = "Billing moves on.", nil
			gen.mu.Unlock()
			clock.Set(nowT0.Add(11 * time.Minute))
			sweep(t, deps)
			assert.Equal(t, 2, gen.count())
			row = nowRow(t, d, wb)
			assert.Equal(t, "Billing moves on.", row.Body)
			assert.Empty(t, row.Error, "the next build clears the error")
			assert.Empty(t, row.ErrorAt)
		})
	}
}

// The host closes mid-build: the cancelled build writes nothing, so the
// event is still newer than built_at and the next start rebuilds.
func TestOrchestratorNow_CancelledBuildLeavesRow(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	require.NoError(t, d.SaveOrchestratorNow(context.Background(), wb, "old", "Refresh", nowT0, nil))
	sessionAt(t, d, wb, nowT0.Add(time.Minute))
	clock := &nowClock{at: nowT0.Add(6 * time.Minute)}
	ctx, cancel := context.WithCancel(context.Background())
	gen := func(ctx context.Context, _, _ string) (string, error) {
		cancel()
		return "", ctx.Err()
	}
	r := NewNowRefresher(nowDeps(d, clock, gen), t.Logf)
	t.Cleanup(r.Close)
	require.ErrorIs(t, r.Sweep(ctx), context.Canceled)

	row := nowRow(t, d, wb)
	assert.Equal(t, "old", row.Body)
	assert.Empty(t, row.Error, "a shutdown is not a failed build")
	assert.Empty(t, row.ErrorAt)

	ok := &fakeGen{reply: "Billing moves on."}
	sweep(t, nowDeps(d, clock, ok.Generate))
	assert.Equal(t, 1, ok.count(), "the next start rebuilds")
}

// A workbench deleted while its build waits on the model gets no row back.
func TestOrchestratorNow_DeletedWorkbenchWritesNothing(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	sessionAt(t, d, wb, nowT0.Add(-time.Minute))
	gen := func(context.Context, string, string) (string, error) {
		_, err := d.Exec(`DELETE FROM projects WHERE id = ?`, wb)
		require.NoError(t, err)
		return "Billing moves on.", nil
	}
	sweep(t, nowDeps(d, &nowClock{at: nowT0}, gen))
	_, ok, err := d.GetOrchestratorNow(context.Background(), wb)
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestOrchestratorNow_ClipsAtWordEnd(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	long := strings.Repeat("billing ", 100) // 800 characters
	gen := &fakeGen{reply: long}
	require.NoError(t, BuildNow(context.Background(), nowDeps(d, &nowClock{at: nowT0}, gen.Generate), wb, "Refresh"))
	body := nowRow(t, d, wb).Body
	assert.LessOrEqual(t, len([]rune(body)), NowMaxChars)
	assert.True(t, strings.HasSuffix(body, "billing…"), "cut at a word end: %q", body[len(body)-20:])
}

// The sweep shares the one-build-per-workbench limit with Refresh: while a
// Refresh build runs, the sweep skips that workbench.
func TestOrchestratorNow_SweepSkipsRunningRefresh(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	sessionAt(t, d, wb, nowT0.Add(-time.Minute))
	release, entered := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	gen := func(context.Context, string, string) (string, error) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return "Billing moves on.", nil
	}
	r := NewNowRefresher(nowDeps(d, &nowClock{at: nowT0}, gen), t.Logf)
	t.Cleanup(r.Close)

	require.True(t, r.Refresh(wb))
	<-entered
	require.NoError(t, r.Sweep(context.Background()))
	assert.Equal(t, int32(1), calls.Load(), "the sweep skipped the workbench being refreshed")
	close(release)
	r.wg.Wait() // the build saved; Close would cancel it
	r.Close()
	assert.False(t, r.Refresh(wb), "closed: no new build")
	assert.Equal(t, "Refresh", nowRow(t, d, wb).Trigger)
}

// The sweep checks a workbench's due state only while it holds the
// workbench, and an owner's Refresh clicked meanwhile is never lost: it waits
// for the sweep's claim and builds after it.
func TestOrchestratorNow_RefreshDuringSweepIsQueued(t *testing.T) {
	for _, tc := range []struct {
		name   string
		due    bool
		builds int
	}{
		{"due: the sweep builds, then the Refresh", true, 2},
		{"not due: the Refresh still builds", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := db.OpenTestDB(t)
			wb := newWorkbench(t, d)
			if tc.due {
				sessionAt(t, d, wb, nowT0.Add(-time.Minute))
			}
			gen := &fakeGen{reply: "Billing moves on."}
			var r *NowRefresher
			var refreshed []bool
			deps := nowDeps(d, &nowClock{at: nowT0}, gen.Generate)
			deps.Now = func() time.Time {
				if len(refreshed) == 0 {
					refreshed = append(refreshed, r.Refresh(wb)) // the owner's click as the sweep reads the clock
				}
				return nowT0
			}
			r = NewNowRefresher(deps, t.Logf)
			t.Cleanup(r.Close)

			require.NoError(t, r.Sweep(context.Background()))
			r.wg.Wait()
			assert.Equal(t, []bool{true}, refreshed, "the click is taken while the sweep holds the workbench")
			assert.Equal(t, tc.builds, gen.count())
			assert.Equal(t, NowRefreshTrigger, nowRow(t, d, wb).Trigger, "the Refresh built last")
		})
	}
}

// With the cap, a sweep resumes after the last workbench it built and wraps
// around, so workbenches that are due every cycle cannot starve the rest.
func TestOrchestratorNow_SweepRotates(t *testing.T) {
	d := db.OpenTestDB(t)
	var wbs []int64
	for range NowSweepMax + 1 {
		wb := newWorkbench(t, d)
		wbs = append(wbs, wb)
		sessionAt(t, d, wb, nowT0.Add(-time.Minute))
	}
	clock := &nowClock{at: nowT0}
	deps := nowDeps(d, clock, func(context.Context, string, string) (string, error) {
		return "Billing moves on.", nil
	})
	r := NewNowRefresher(deps, t.Logf)
	t.Cleanup(r.Close)
	rows := func() map[int64]string {
		out := map[int64]string{}
		for _, wb := range wbs {
			if n, ok, err := d.GetOrchestratorNow(context.Background(), wb); err == nil && ok {
				out[wb] = n.BuiltAt
			}
		}
		return out
	}
	cycle := func(at time.Time) []int64 {
		before := rows()
		clock.Set(at)
		require.NoError(t, r.Sweep(context.Background()))
		var got []int64
		for _, wb := range wbs {
			if rows()[wb] != before[wb] {
				got = append(got, wb)
			}
		}
		return got
	}
	a, b, c, last := wbs[0], wbs[1], wbs[2], wbs[3]
	assert.Equal(t, []int64{a, b, c}, cycle(nowT0))
	// Every workbench has a new event each cycle.
	for i, want := range [][]int64{{a, b, last}, {a, c, last}} {
		at := nowT0.Add(time.Duration(i+1) * 10 * time.Minute)
		for _, wb := range wbs {
			sessionAt(t, d, wb, at.Add(-time.Minute))
		}
		assert.ElementsMatch(t, want, cycle(at), "cycle %d resumes after the last one built and wraps around", i+2)
	}
}

// A build whose model call outruns NowBuildTimeout fails like any model
// error: the body stays, the error is recorded and the floor holds.
func TestOrchestratorNow_BuildTimeout(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	require.NoError(t, d.SaveOrchestratorNow(context.Background(), wb, "old", "Refresh", nowT0, nil))
	sessionAt(t, d, wb, nowT0.Add(time.Minute))
	var deadline time.Duration
	var hasDeadline bool
	gen := func(ctx context.Context, _, _ string) (string, error) {
		dl, ok := ctx.Deadline()
		hasDeadline, deadline = ok, time.Until(dl)
		return "", context.DeadlineExceeded // what the timed-out call returns
	}
	clock := &nowClock{at: nowT0.Add(6 * time.Minute)}
	sweep(t, nowDeps(d, clock, gen))

	require.True(t, hasDeadline, "the model call runs under a deadline")
	assert.LessOrEqual(t, deadline, NowBuildTimeout)
	assert.Positive(t, deadline)
	row := nowRow(t, d, wb)
	assert.Equal(t, "old", row.Body)
	assert.Contains(t, row.Error, "deadline exceeded", "the parent ctx is alive: a timeout is a recorded failure")
	assert.Equal(t, stamp(clock.Now()), row.ErrorAt)
}

// One sweep builds at most NowSweepMax workbenches; the rest stay due and
// the next cycle takes them.
func TestOrchestratorNow_SweepCap(t *testing.T) {
	d := db.OpenTestDB(t)
	for range NowSweepMax + 1 {
		sessionAt(t, d, newWorkbench(t, d), nowT0.Add(-time.Minute))
	}
	gen := &fakeGen{reply: "Billing moves on."}
	deps := nowDeps(d, &nowClock{at: nowT0}, gen.Generate)
	sweep(t, deps)
	assert.Equal(t, NowSweepMax, gen.count())
	sweep(t, deps)
	assert.Equal(t, NowSweepMax+1, gen.count(), "the next sweep takes the one left")
}

// A broken stored template is logged and the build goes on with the default.
func TestOrchestratorNow_BrokenStoredPromptLogged(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	sessionAt(t, d, wb, nowT0.Add(-time.Minute))
	exec(t, d, `INSERT INTO prompts (id, template) VALUES (?, '')`, prompts.OrchestratorNow)
	gen := &fakeGen{reply: "Billing moves on."}
	var logs []string
	deps := nowDeps(d, &nowClock{at: nowT0}, gen.Generate)
	deps.Logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }

	require.NoError(t, BuildNow(context.Background(), deps, wb, "x"))
	assert.Equal(t, prompts.Defaults[prompts.OrchestratorNow], gen.system, "the default stands in")
	require.Len(t, logs, 1)
	assert.Contains(t, logs[0], "orchestrator.now")
}

const msStamp = "2006-01-02T15:04:05.000Z"

// A resume is a session finished at the last good build and not finished
// now (spec §6.4 "a session started"): the set of finished sessions is
// saved with the build. last_active_at plays no part.
func TestOrchestratorNow_Resume(t *testing.T) {
	finish := func(t *testing.T, d *db.DB, id int64, at time.Time) {
		exec(t, d, `UPDATE terminal_sessions SET finished_at = ?, agent_state = 'waiting', agent_state_at = ? WHERE id = ?`,
			at.Format(msStamp), at.Format(msStamp), id)
	}
	t.Run("relaunched and working before the sweep", func(t *testing.T) {
		d := db.OpenTestDB(t)
		wb := newWorkbench(t, d)
		s := sessionAt(t, d, wb, nowT0.Add(-2*time.Hour))
		finish(t, d, s, nowT0.Add(-time.Minute))
		gen := &fakeGen{reply: "Billing moves on."}
		clock := &nowClock{at: nowT0}
		deps := nowDeps(d, clock, gen.Generate)
		sweep(t, deps) // the build after the finish saves {s}
		require.Equal(t, 1, gen.count())

		// Relaunched: the first 'working' write clears finished_at.
		exec(t, d, `UPDATE terminal_sessions SET finished_at = NULL, agent_state = 'working', agent_state_at = ? WHERE id = ?`,
			nowT0.Add(time.Minute).Format(msStamp), s)
		clock.Set(nowT0.Add(6 * time.Minute))
		sweep(t, deps)
		assert.Equal(t, 2, gen.count())
		assert.Equal(t, fmt.Sprintf("#%d resumed", s), nowRow(t, d, wb).Trigger)

		clock.Set(nowT0.Add(12 * time.Minute))
		sweep(t, deps)
		assert.Equal(t, 2, gen.count(), "the build saved the new set: the resume is read once")
	})
	t.Run("a focus-only touch of a finished session", func(t *testing.T) {
		d := db.OpenTestDB(t)
		wb := newWorkbench(t, d)
		s := sessionAt(t, d, wb, nowT0.Add(-2*time.Hour))
		finish(t, d, s, nowT0.Add(-time.Minute))
		gen := &fakeGen{reply: "Billing moves on."}
		clock := &nowClock{at: nowT0}
		deps := nowDeps(d, clock, gen.Generate)
		sweep(t, deps)
		exec(t, d, `UPDATE terminal_sessions SET last_active_at = ? WHERE id = ?`, stamp(nowT0.Add(time.Minute)), s)
		clock.Set(nowT0.Add(6 * time.Minute))
		sweep(t, deps)
		assert.Equal(t, 1, gen.count(), "no event")
		brief, err := Brief(context.Background(), d, liveOf(s), wb)
		require.NoError(t, err)
		assert.Contains(t, brief, fmt.Sprintf(`- #%d "billing" · finished`+"\n", s), "finished_at is authoritative")
	})
	t.Run("no previous set: no false resumes", func(t *testing.T) {
		d := db.OpenTestDB(t)
		wb := newWorkbench(t, d)
		running := sessionAt(t, d, wb, nowT0.Add(-72*time.Hour))
		exec(t, d, `UPDATE terminal_sessions SET last_active_at = ? WHERE id = ?`, stamp(nowT0.Add(-time.Minute)), running)
		old := sessionAt(t, d, wb, nowT0.Add(-72*time.Hour))
		finish(t, d, old, nowT0.Add(-48*time.Hour))
		exec(t, d, `UPDATE terminal_sessions SET last_active_at = ? WHERE id = ?`, stamp(nowT0.Add(-time.Minute)), old)
		gen := &fakeGen{reply: "x"}
		sweep(t, nowDeps(d, &nowClock{at: nowT0}, gen.Generate))
		assert.Zero(t, gen.count(), "no row, no set: nothing reads as resumed")

		require.NoError(t, d.FailOrchestratorNow(context.Background(), wb, "x", "model down", nowT0.Add(-time.Hour)))
		sweep(t, nowDeps(d, &nowClock{at: nowT0}, gen.Generate))
		assert.Zero(t, gen.count(), "a failure-only row has no set either")
	})
}

// savedSet is workbench wb's orchestrator_now.finished_ids.
func savedSet(t *testing.T, d *db.DB, wb int64) string {
	t.Helper()
	var ids string
	require.NoError(t, d.QueryRow(`SELECT finished_ids FROM orchestrator_now WHERE workbench_id = ?`, wb).Scan(&ids))
	return ids
}

// A relaunch whose launch failed (SetTerminalSessionLaunchError clears
// finished_at) is no resume: it rebuilds as a failure, the session stays in
// the saved set, and the resume is read once the agent works.
func TestOrchestratorNow_FailedRelaunchIsNoResume(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	s := sessionAt(t, d, wb, nowT0.Add(-2*time.Hour))
	exec(t, d, `UPDATE terminal_sessions SET finished_at = ?, agent_state = 'waiting', agent_state_at = ? WHERE id = ?`,
		nowT0.Add(-time.Minute).Format(msStamp), nowT0.Add(-time.Minute).Format(msStamp), s)
	gen := &fakeGen{reply: "Billing moves on."}
	clock := &nowClock{at: nowT0}
	deps := nowDeps(d, clock, gen.Generate)
	sweep(t, deps)
	require.Equal(t, 1, gen.count())

	require.NoError(t, d.SetTerminalSessionLaunchError(context.Background(), s, "claude not found", nowT0.Add(time.Minute)))
	clock.Set(nowT0.Add(6 * time.Minute))
	sweep(t, deps)
	require.Equal(t, 2, gen.count())
	assert.Equal(t, fmt.Sprintf("#%d failed", s), nowRow(t, d, wb).Trigger, "a launch that never ran is a failure, no resume")
	assert.Equal(t, fmt.Sprintf("[%d]", s), savedSet(t, d, wb), "a failed relaunch keeps its place in the set")

	// The next relaunch runs: its 'working' write clears the error (as
	// SetTerminalAgentState's does).
	exec(t, d, `UPDATE terminal_sessions SET agent_state = 'working', agent_state_at = ?, agent_failed_at = NULL, agent_error = '' WHERE id = ?`,
		nowT0.Add(7*time.Minute).Format(msStamp), s)
	clock.Set(nowT0.Add(12 * time.Minute))
	sweep(t, deps)
	assert.Equal(t, 3, gen.count())
	assert.Equal(t, fmt.Sprintf("#%d resumed", s), nowRow(t, d, wb).Trigger)
}

// The saved set comes from the rows the brief renders: a session that
// finishes while the build reads is both described and saved as finished.
func TestOrchestratorNow_SetMatchesBrief(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	s := sessionAt(t, d, wb, nowT0.Add(-time.Minute))
	gen := &fakeGen{reply: "Billing moves on."}
	clock := &nowClock{at: nowT0}
	deps := nowDeps(d, clock, gen.Generate)
	var once sync.Once
	deps.Live = func(ctx context.Context) (map[int64]bool, error) {
		// The brief's own session read comes after the live read.
		once.Do(func() {
			exec(t, d, `UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, nowT0.Format(msStamp), s)
		})
		return map[int64]bool{s: true}, nil
	}
	sweep(t, deps)
	require.Equal(t, 1, gen.count())
	assert.Contains(t, gen.prompt, fmt.Sprintf(`#%d "billing" · finished`, s))
	assert.Equal(t, fmt.Sprintf("[%d]", s), savedSet(t, d, wb), "the set holds what the brief says")
}

// A resume whose first turn fails before the sweep is an event of its own:
// nowResumed skips it, the failure rebuilds Now.
func TestOrchestratorNow_FailedResumeIsEvent(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	s := sessionAt(t, d, wb, nowT0.Add(-2*time.Hour))
	exec(t, d, `UPDATE terminal_sessions SET finished_at = ?, agent_state = 'waiting', agent_state_at = ? WHERE id = ?`,
		nowT0.Add(-time.Minute).Format(msStamp), nowT0.Add(-time.Minute).Format(msStamp), s)
	gen := &fakeGen{reply: "Billing moves on."}
	clock := &nowClock{at: nowT0}
	sweep(t, nowDeps(d, clock, gen.Generate))
	require.Equal(t, 1, gen.count())

	// Relaunched, working, then the turn fails, all before the sweep.
	exec(t, d, `UPDATE terminal_sessions SET finished_at = NULL, agent_state = 'working', agent_state_at = ? WHERE id = ?`,
		nowT0.Add(time.Minute).Format(msStamp), s)
	failedAt := nowT0.Add(2 * time.Minute).Format(msStamp)
	exec(t, d, `UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ?, agent_failed_at = ?, agent_error = 'overloaded' WHERE id = ?`,
		failedAt, failedAt, s)
	trigger, due, err := NowDue(context.Background(), d, wb, nowT0.Add(6*time.Minute))
	require.NoError(t, err)
	assert.True(t, due)
	assert.Equal(t, fmt.Sprintf("#%d failed", s), trigger)
}

// A session whose last state is a failure reads as failed in the brief, and
// the paragraph's prompt carries it.
func TestOrchestratorBrief_FailedSession(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	s := sessionAt(t, d, wb, nowT0.Add(-time.Minute))
	failedAt := nowT0.Add(-30 * time.Second).Format(msStamp)
	exec(t, d, `UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ?, agent_failed_at = ?, agent_error = 'overloaded' WHERE id = ?`,
		failedAt, failedAt, s)
	gen := &fakeGen{reply: "Billing failed."}
	deps := nowDeps(d, &nowClock{at: nowT0}, gen.Generate)
	deps.Live = liveOf(s)
	sweep(t, deps)
	require.Equal(t, 1, gen.count())
	assert.Contains(t, gen.prompt, fmt.Sprintf(`- #%d "billing" · failed`+"\n", s))
}
