package automations_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/automations"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// effectTool is a fake External write ("post_note") that counts its
// effects. While hold is set, Execute makes its effect, signals entered and
// never returns (until the test ends): the process "crashed" after the
// effect and before its result was recorded. A crashed process writes
// nothing more, so the call stays put when its ctx ends too (the old
// executor's status watcher interrupts the run the new daemon ended) and
// only signals parked. settle, when set, is the
// tool's lookup (a keyed tool, like Slack's own-message lookup).
type effectTool struct {
	made    atomic.Int64
	hold    atomic.Bool
	entered chan struct{}
	// parked: the held Execute saw its ctx end (its sandbox was
	// interrupted) and stays put.
	parked  chan struct{}
	release chan struct{}
	once    sync.Once
	settle  func() (landed bool, err error)
	// badResult: a landed lookup returns a result that cannot be encoded,
	// so its applied write fails.
	badResult bool
	// onExecute, when set, runs inside Execute after the effect is made.
	onExecute func()
	// internal: the tool is not External (no barrier, no settle).
	internal bool
}

func newEffectTool(t *testing.T) *effectTool {
	t.Helper()
	et := &effectTool{entered: make(chan struct{}, 4), parked: make(chan struct{}, 4), release: make(chan struct{})}
	t.Cleanup(func() { et.once.Do(func() { close(et.release) }) })
	return et
}

func (et *effectTool) tool(t *testing.T) *tools.Tool {
	t.Helper()
	schema, err := jsonschema.For[noteArgs](nil)
	if err != nil {
		t.Fatal(err)
	}
	tl := &tools.Tool{
		Name: "post_note", Description: "fake external write", InputSchema: schema, Access: tools.AccessWrite,
		External: !et.internal, Surfaces: []string{tools.AutomationSurface},
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute: func(ctx context.Context, _ *db.DB, _ tools.Call) (any, error) {
			et.made.Add(1)
			if et.onExecute != nil {
				et.onExecute()
			}
			if et.hold.Load() {
				et.entered <- struct{}{}
				select {
				case <-et.release:
				case <-ctx.Done():
					et.parked <- struct{}{}
					<-et.release
				}
				return nil, errors.New("the process is gone")
			}
			return map[string]any{"posted": true}, nil
		},
	}
	if et.settle != nil {
		tl.Settle = func(context.Context, *db.DB, tools.Call) (any, bool, error) {
			landed, err := et.settle()
			if !landed || err != nil {
				return nil, false, err
			}
			if et.badResult {
				return func() {}, true, nil
			}
			return map[string]any{"posted": true, "found": true}, true, nil
		}
	}
	return tl
}

const postNoteScript = `return JSON.stringify(tool("post_note", {text: "hello", reason: "scheduled"}))`

// newEffectFixture is a write fixture whose registry holds et's tool, with
// an auto grant for it on the seeded recipe, a held lease at epoch 1 and
// ship as ExecutorOptions.ShipThrough.
func newEffectFixture(t *testing.T, et *effectTool, lease *epochLease, ship func(context.Context, []db.JournalRow, int64) error) (*writeFixture, db.Automation) {
	t.Helper()
	w := &writeFixture{}
	o := exOpts{fileDB: true, lease: lease.probe, shipThrough: ship}
	o.registry = func(d *db.DB) automations.ToolRegistry {
		w.reg = tools.New(d)
		if err := w.reg.Register(et.tool(t)); err != nil {
			t.Fatal(err)
		}
		return w.reg
	}
	w.exFixture = newExFixture(t, o)
	a := w.seedWrite(t, []string{"tool:post_note"}, "", postNoteScript)
	if err := w.d.SetAutomationToolGrant(a.ID, "post_note", a.ApprovalHash, exStart); err != nil {
		t.Fatal(err)
	}
	return w, a
}

// crashMidEffect runs a's run until its effect is made and its Execute
// hangs, then restarts the executor (a new daemon: the old process is gone),
// runs its start sweep (markInterrupted, as Run does) and steps it: the
// sweep ends the run and settles its stranded effect.
func crashMidEffect(t *testing.T, w *writeFixture, et *effectTool, a db.Automation) int64 {
	t.Helper()
	id := hangMidEffect(t, w, et, a)
	w.restart()
	if !automations.ExecutorMarkInterrupted(t.Context(), w.e) {
		t.Fatal("the start sweep failed")
	}
	w.step(t, 0)
	return id
}

// hangMidEffect runs a's run until its effect is made and its Execute
// hangs (the process "crashed" there). The test's end releases the call
// and, before the database closes, waits for the crashed executor's run
// and for its script goroutine if that run abandoned it (a test advancing
// the shared clock past AbandonGrace after the old watcher interrupted
// it): an abandoned goroutine ends only after its Apply wrote.
func hangMidEffect(t *testing.T, w *writeFixture, et *effectTool, a db.Automation) int64 {
	t.Helper()
	abandonedBefore := automations.AbandonedRuns()
	abandonedEnded := make(chan struct{}, 8)
	t.Cleanup(automations.OnAbandonedRunEnd(func() { abandonedEnded <- struct{}{} }))
	et.hold.Store(true)
	id := w.enqueue(t, a, db.TriggerManual)
	w.stepNoWait(t, 1)
	crashed := w.e
	t.Cleanup(func() {
		et.once.Do(func() { close(et.release) })
		ended, gaveUp := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(ended)
			crashed.Wait()
			for automations.AbandonedRuns() > abandonedBefore {
				select {
				case <-abandonedEnded:
				case <-gaveUp:
					return
				}
			}
		}()
		select {
		case <-ended:
		case <-time.After(20 * time.Second):
			close(gaveUp)
			t.Error("the crashed executor's run never ended after its call was released")
		}
	})
	select {
	case <-et.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the effect never started")
	}
	et.hold.Store(false)
	return id
}

// TestAOHEffectBegunIsNeverRepeated (spec §6.3, Task 20): an External
// write a run began — claimed executing and shipped — and whose process
// stopped before its result was recorded is never made again. Keyed (the
// tool can look its effect up): the found effect is recorded applied with
// the lookup's result. Unkeyed: the row is failed outcome_unknown with one
// Inbox card, and later sweeps neither repeat it nor add a card.
func TestAOHEffectBegunIsNeverRepeated(t *testing.T) {
	t.Run("keyed", func(t *testing.T) {
		et := newEffectTool(t)
		et.settle = func() (bool, error) { return true, nil }
		w, a := newEffectFixture(t, et, newEpochLease(1), nil)
		id := crashMidEffect(t, w, et, a)

		w.wantRun(t, id, db.RunFailed, db.ErrKindInterrupted)
		row := w.onlyAction(t)
		if row.Status != "applied" || !strings.Contains(row.ResultJSON, `"found":true`) {
			t.Fatalf("row = %s %q %q; want applied with the lookup's result", row.Status, row.ResultJSON, row.Error)
		}
		w.restart()
		w.step(t, 0)
		if n := et.made.Load(); n != 1 {
			t.Fatalf("effects made = %d; want 1", n)
		}
		wantNoUnknownCard(t, w, row.ID)
	})
	t.Run("keyed, not landed", func(t *testing.T) {
		// Not found is no proof: the old holder may still make it.
		et := newEffectTool(t)
		et.settle = func() (bool, error) { return false, nil }
		w, a := newEffectFixture(t, et, newEpochLease(1), nil)
		crashMidEffect(t, w, et, a)
		row := w.onlyAction(t)
		if row.Status != "failed" || !strings.HasPrefix(row.Error, db.OutcomeUnknownPrefix) || !strings.Contains(row.Error, "no trace") {
			t.Fatalf("row = %s %q; want failed outcome_unknown, no trace found", row.Status, row.Error)
		}
		if n := et.made.Load(); n != 1 {
			t.Fatalf("effects made = %d; want 1 (never retried)", n)
		}
		wantUnknownCards(t, w, row.ID, 1)
	})
	t.Run("keyed, lookup fails", func(t *testing.T) {
		et := newEffectTool(t)
		et.settle = func() (bool, error) { return false, errors.New("history unreadable") }
		w, a := newEffectFixture(t, et, newEpochLease(1), nil)
		crashMidEffect(t, w, et, a)
		row := w.onlyAction(t)
		if row.Status != "failed" || !strings.HasPrefix(row.Error, db.OutcomeUnknownPrefix) || !strings.Contains(row.Error, "history unreadable") {
			t.Fatalf("row = %s %q; want failed outcome_unknown naming the lookup's failure", row.Status, row.Error)
		}
		wantUnknownCards(t, w, row.ID, 1)
	})
	t.Run("unkeyed", func(t *testing.T) {
		et := newEffectTool(t)
		w, a := newEffectFixture(t, et, newEpochLease(1), nil)
		id := crashMidEffect(t, w, et, a)

		w.wantRun(t, id, db.RunFailed, db.ErrKindInterrupted)
		row := w.onlyAction(t)
		if row.Status != "failed" || !strings.HasPrefix(row.Error, db.OutcomeUnknownPrefix) {
			t.Fatalf("row = %s %q; want failed outcome_unknown", row.Status, row.Error)
		}
		wantUnknownCards(t, w, row.ID, 1)
		for range 2 {
			w.restart()
			w.step(t, 0)
		}
		if n := et.made.Load(); n != 1 {
			t.Fatalf("effects made = %d; want 1", n)
		}
		wantUnknownCards(t, w, row.ID, 1)
	})
}

// TestAOHEffectCrashedProcessStaysSilent: the fixtures' "crashed" process
// is a live executor whose run hangs in Execute, and its status watcher
// still runs: once the new daemon's start sweep ended the run, the watcher
// interrupts the script and cancels the hung call's ctx. A crashed process
// writes nothing more, so the call must not return then — else the old
// Apply records its error under the settle and wins the compare-and-set
// from executing. The lookup forces the watcher's read into the window
// between the run's end and the settle's write (the run ended, the row
// still executing), the interleaving -race scheduled now and then.
func TestAOHEffectCrashedProcessStaysSilent(t *testing.T) {
	et := newEffectTool(t)
	var old *automations.Executor
	oldDone := make(chan struct{})
	et.settle = func() (bool, error) {
		old.Wake() // the old watcher reads the run's status: ended
		select {
		case <-et.parked:
		case <-oldDone:
		case <-time.After(10 * time.Second):
			t.Error("the old process's watcher never interrupted the run")
		}
		return true, nil
	}
	w, a := newEffectFixture(t, et, newEpochLease(1), nil)
	hangMidEffect(t, w, et, a)
	old = w.e
	go func() { old.Wait(); close(oldDone) }()
	w.restart()
	if !automations.ExecutorMarkInterrupted(t.Context(), w.e) {
		t.Fatal("the start sweep failed")
	}
	row := w.onlyAction(t)
	if row.Status != "applied" || !strings.Contains(row.ResultJSON, `"found":true`) {
		t.Fatalf("row = %s %q %q; want applied by the settle, nothing from the crashed process", row.Status, row.ResultJSON, row.Error)
	}
	if n := et.made.Load(); n != 1 {
		t.Fatalf("effects made = %d; want 1", n)
	}
	select {
	case <-oldDone:
		t.Fatal("the crashed process's run went on after its ctx ended")
	default:
	}
}

// TestAOHEffectUnlinkedHostLeavesItExecuting: an install with no
// workspace link (the lease held at epoch 0) keeps AGENT-05 as it was: a
// stranded row stays executing for the owner's `actions apply --force`,
// with no card.
func TestAOHEffectUnlinkedHostLeavesItExecuting(t *testing.T) {
	et := newEffectTool(t)
	w, a := newEffectFixture(t, et, newEpochLease(0), nil)
	crashMidEffect(t, w, et, a)
	row := w.onlyAction(t)
	if row.Status != "executing" {
		t.Fatalf("row = %s %q; want left executing", row.Status, row.Error)
	}
	wantNoUnknownCard(t, w, row.ID)
}

// TestAOHEffectSettleAfterTheLeaseCameBack: the lease is not held at the
// daemon's start (the other host holds it), so the start sweep leaves the
// journalled run; the first poll holding it under a new epoch ends the run
// (sweepOthers) and settles its stranded effect.
func TestAOHEffectSettleAfterTheLeaseCameBack(t *testing.T) {
	et := newEffectTool(t)
	lease := newEpochLease(1)
	w, a := newEffectFixture(t, et, lease, nil)
	hangMidEffect(t, w, et, a)
	lease.held.Store(false)
	w.restart()
	if !automations.ExecutorMarkInterrupted(t.Context(), w.e) {
		t.Fatal("the start sweep failed")
	}
	if row := w.onlyAction(t); row.Status != "executing" {
		t.Fatalf("row = %s; want executing while the lease is away", row.Status)
	}
	lease.epoch.Store(2)
	lease.held.Store(true)
	w.step(t, 0)
	row := w.onlyAction(t)
	if row.Status != "failed" || !strings.HasPrefix(row.Error, db.OutcomeUnknownPrefix) {
		t.Fatalf("row = %s %q; want failed outcome_unknown", row.Status, row.Error)
	}
	wantUnknownCards(t, w, row.ID, 1)
}

// TestAOHEffectSettleFencedThenRetried: the lease is not held when the
// settle is about to write (here: it drops during the lookup), so nothing
// is written; the next poll holding the lease under the same epoch tries
// again and settles it.
func TestAOHEffectSettleFencedThenRetried(t *testing.T) {
	et := newEffectTool(t)
	lease := newEpochLease(1)
	var lookups atomic.Int64
	et.settle = func() (bool, error) {
		if lookups.Add(1) == 1 {
			lease.held.Store(false)
		}
		return true, nil
	}
	w, a := newEffectFixture(t, et, lease, nil)
	hangMidEffect(t, w, et, a)
	w.restart()
	if !automations.ExecutorMarkInterrupted(t.Context(), w.e) {
		t.Fatal("the start sweep failed")
	}
	if row := w.onlyAction(t); row.Status != "executing" {
		t.Fatalf("row = %s %q; want nothing written under a lost lease", row.Status, row.Error)
	}
	lease.held.Store(true)
	w.step(t, 0)
	row := w.onlyAction(t)
	if row.Status != "applied" || lookups.Load() != 2 {
		t.Fatalf("row = %s %q after %d lookups; want applied on the retry", row.Status, row.Error, lookups.Load())
	}
	wantNoUnknownCard(t, w, row.ID)
}

// TestAOHEffectSettleRetryBacksOff: a settle whose write fails leaves the
// row executing and is tried again only after settleRetryGap, not at every
// poll (each pass reruns the lookups).
func TestAOHEffectSettleRetryBacksOff(t *testing.T) {
	et := newEffectTool(t)
	et.badResult = true
	var lookups atomic.Int64
	et.settle = func() (bool, error) {
		lookups.Add(1)
		return true, nil
	}
	w, a := newEffectFixture(t, et, newEpochLease(1), nil)
	crashMidEffect(t, w, et, a)
	if n := lookups.Load(); n != 1 {
		t.Fatalf("lookups = %d; want 1", n)
	}
	if row := w.onlyAction(t); row.Status != "executing" {
		t.Fatalf("row = %s %q; want executing after the failed write", row.Status, row.Error)
	}
	w.step(t, 0)
	if n := lookups.Load(); n != 1 {
		t.Fatalf("lookups = %d after the next poll; want no retry before the gap", n)
	}
	w.clock.Advance(5*time.Minute + time.Second)
	w.step(t, 0)
	if n := lookups.Load(); n != 2 {
		t.Fatalf("lookups = %d after the gap; want one retry", n)
	}
}

// TestAOHEffectSettleFreshPassDropsTheBackoff: a failed pass's backoff
// belongs to that pass. The sweep of a new epoch runs a fresh pass; one
// stopped by the lease (lost during the lookup) is retried at the next
// poll holding it, not after the old pass's gap.
func TestAOHEffectSettleFreshPassDropsTheBackoff(t *testing.T) {
	et := newEffectTool(t)
	et.badResult = true
	lease := newEpochLease(1)
	var lookups atomic.Int64
	var loseOnce atomic.Bool
	et.settle = func() (bool, error) {
		lookups.Add(1)
		if loseOnce.CompareAndSwap(true, false) {
			lease.held.Store(false)
		}
		return true, nil
	}
	w, a := newEffectFixture(t, et, lease, nil)
	crashMidEffect(t, w, et, a) // the write fails: backoff
	et.badResult = false
	loseOnce.Store(true)
	lease.epoch.Store(2)
	w.step(t, 0) // the new epoch's sweep: its pass stops on the lease
	if n := lookups.Load(); n != 2 {
		t.Fatalf("lookups = %d; want the sweep's", n)
	}
	lease.held.Store(true)
	w.step(t, 0)
	if n := lookups.Load(); n != 3 {
		t.Fatalf("lookups = %d; want a retry at once, no old backoff", n)
	}
	if row := w.onlyAction(t); row.Status != "applied" {
		t.Fatalf("row = %s %q; want applied", row.Status, row.Error)
	}
}

// TestAOHEffectShipFailsBeforeTheEffect: the begun record could not ship
// (the relay is down, the barrier gave up): the effect is not made and the
// row fails with EffectNotMadePrefix — safe to make again later.
func TestAOHEffectShipFailsBeforeTheEffect(t *testing.T) {
	et := newEffectTool(t)
	ship := func(context.Context, []db.JournalRow, int64) error { return errors.New("relay down") }
	w, a := newEffectFixture(t, et, newEpochLease(1), ship)
	w.runToEnd(t, a)
	row := w.onlyAction(t)
	if row.Status != "failed" || !strings.HasPrefix(row.Error, tools.EffectNotMadePrefix) || !strings.Contains(row.Error, "relay down") {
		t.Fatalf("row = %s %q; want failed, not made, naming the ship failure", row.Status, row.Error)
	}
	if n := et.made.Load(); n != 0 {
		t.Fatalf("effects made = %d; want none", n)
	}
}

// TestAOHEffectShipsTheBegunRecordFirst: the barrier runs with the row
// already executing, over the run row and that agent_actions row, and the
// effect follows it.
func TestAOHEffectShipsTheBegunRecordFirst(t *testing.T) {
	et := newEffectTool(t)
	var w *writeFixture
	var shipped [][]db.JournalRow
	var status string
	ship := func(_ context.Context, rows []db.JournalRow, _ int64) error {
		shipped = append(shipped, rows)
		if err := w.d.QueryRow(`SELECT status FROM agent_actions`).Scan(&status); err != nil {
			return err
		}
		if et.made.Load() != 0 {
			return errors.New("the effect ran before the ship")
		}
		return nil
	}
	w, a := newEffectFixture(t, et, newEpochLease(1), ship)
	w.runToEnd(t, a)
	if row := w.onlyAction(t); row.Status != "applied" {
		t.Fatalf("row = %s %q; want applied", row.Status, row.Error)
	}
	if len(shipped) != 1 || status != "executing" {
		t.Fatalf("ships = %v, row at ship = %q; want one ship of an executing row", shipped, status)
	}
	act := w.onlyAction(t)
	runID, err := strconv.ParseInt(act.ContextID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	want := []db.JournalRow{{Table: "automation_runs", ID: runID}, {Table: "agent_actions", ID: act.ID}}
	if !reflect.DeepEqual(shipped[0], want) {
		t.Fatalf("ship rows %v; want %v", shipped[0], want)
	}
}

// TestAOHEffectLeaseMovedDuringTheShip: the lease moved while the barrier
// waited (the void reads as shipped): the effect is not made.
func TestAOHEffectLeaseMovedDuringTheShip(t *testing.T) {
	et := newEffectTool(t)
	lease := newEpochLease(1)
	ship := func(context.Context, []db.JournalRow, int64) error { lease.epoch.Store(2); return nil }
	w, a := newEffectFixture(t, et, lease, ship)
	w.enqueue(t, a, db.TriggerManual)
	w.step(t, 1)
	if n := et.made.Load(); n != 0 {
		t.Fatalf("effects made = %d; want none", n)
	}
	row := w.onlyAction(t)
	if row.Status != "failed" || !strings.HasPrefix(row.Error, tools.EffectNotMadePrefix) {
		t.Fatalf("row = %s %q; want failed, not made", row.Status, row.Error)
	}
}

// TestAOHEffectResultFencedAfterTheLeaseMoved: the lease moved while the
// effect was under way. agent_actions ships whoever holds the lease, so
// the fenced run's result write would land over the holder's settle: it
// writes nothing, the row stays executing, and the holder (here the same
// host, back under a new epoch) settles it once — outcome_unknown with one
// card — and never makes the effect again.
func TestAOHEffectResultFencedAfterTheLeaseMoved(t *testing.T) {
	et := newEffectTool(t)
	lease := newEpochLease(1)
	et.onExecute = func() { lease.epoch.Store(2) }
	w, a := newEffectFixture(t, et, lease, nil)
	w.enqueue(t, a, db.TriggerManual)
	w.step(t, 1)
	row := w.onlyAction(t)
	if row.Status != "executing" || row.AppliedAt != "" {
		t.Fatalf("row = %s %q; want executing, the fenced result unwritten", row.Status, row.Error)
	}
	et.onExecute = nil
	w.step(t, 0)
	w.step(t, 0)
	row = w.onlyAction(t)
	if row.Status != "failed" || !strings.HasPrefix(row.Error, db.OutcomeUnknownPrefix) {
		t.Fatalf("row = %s %q; want failed outcome_unknown", row.Status, row.Error)
	}
	wantUnknownCards(t, w, row.ID, 1)
	if n := et.made.Load(); n != 1 {
		t.Fatalf("effects made = %d; want 1", n)
	}
}

// TestAOHEffectSlotRunChecksTheEffectLease: an executor without a run
// lease (the daemon's slot executor: inline claims at epoch 0) checks
// EffectLease against the epoch its inline claim recorded. The lease lost
// or moved while the begun record shipped refuses the effect (not made); a
// lease that stayed lets it through. Moved while the effect ran: the made
// effect's end is not written (the row stays executing for the holder to
// settle) and the script gets an error, never a pending receipt it could
// wait on, with or without wait. An unlink meanwhile (held at epoch 0)
// fences nothing: the result is recorded. A non-External tool's end is
// never fenced (no settle would ever end its row).
func TestAOHEffectSlotRunChecksTheEffectLease(t *testing.T) {
	moved := func(l *epochLease) { l.epoch.Store(2) }
	for _, tc := range []struct {
		name     string
		ship     func(*epochLease)
		exec     func(*epochLease)
		internal bool
		wait     bool
		made     int64
		status   string
	}{
		{name: "stayed", made: 1, status: "applied"},
		{name: "moved", ship: moved, status: "failed"},
		{name: "lost", ship: func(l *epochLease) { l.held.Store(false) }, status: "failed"},
		{name: "moved during the effect", exec: moved, made: 1, status: "executing"},
		{name: "moved during the effect, wait", exec: moved, wait: true, made: 1, status: "executing"},
		{name: "unlinked during the effect", exec: func(l *epochLease) { l.epoch.Store(0) }, made: 1, status: "applied"},
		{name: "not external", exec: moved, internal: true, made: 1, status: "applied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			et := newEffectTool(t)
			et.internal = tc.internal
			lease := newEpochLease(1)
			if tc.exec != nil {
				et.onExecute = func() { tc.exec(lease) }
			}
			w := &writeFixture{}
			o := exOpts{fileDB: true, effectLease: lease.probe,
				shipThrough: func(context.Context, []db.JournalRow, int64) error {
					if tc.ship != nil {
						tc.ship(lease)
					}
					return nil
				}}
			o.registry = func(d *db.DB) automations.ToolRegistry {
				w.reg = tools.New(d)
				if err := w.reg.Register(et.tool(t)); err != nil {
					t.Fatal(err)
				}
				return w.reg
			}
			w.exFixture = newExFixture(t, o)
			script := postNoteScript
			if tc.wait {
				script = `return JSON.stringify(tool("post_note", {text: "hello", reason: "scheduled"}, {wait: true}))`
			}
			a := w.seedWrite(t, []string{"tool:post_note"}, "", script)
			if err := w.d.SetAutomationToolGrant(a.ID, "post_note", a.ApprovalHash, exStart); err != nil {
				t.Fatal(err)
			}
			id := w.enqueue(t, a, db.TriggerManual)
			done := make(chan error, 1)
			go func() { _, err := w.e.ExecuteInline(t.Context(), id); done <- err }()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("the run never ended (waiting on its own unrecorded action?)")
			}
			if n := et.made.Load(); n != tc.made {
				t.Fatalf("effects made = %d; want %d", n, tc.made)
			}
			row := w.onlyAction(t)
			if row.Status != tc.status {
				t.Fatalf("row = %s %q; want %s", row.Status, row.Error, tc.status)
			}
			if tc.status == "failed" && !strings.HasPrefix(row.Error, tools.EffectNotMadePrefix) {
				t.Fatalf("row error = %q; want not made", row.Error)
			}
			if tc.status == "executing" {
				if run := w.run(t, id); run.Status != db.RunFailed {
					t.Fatalf("run = %s; want failed (the script got an error)", run.Status)
				}
			}
		})
	}
}

// TestAOHEffectFencedSlotResultSettledByThePoll: a slot run's result write
// fenced by a lease answer that blinked (not held, then held again under
// the same epoch) leaves the made effect's row executing with no sweep to
// follow; the polling executor's periodic settle pass settles it within
// settleRetryGap — once, never making the effect again.
func TestAOHEffectFencedSlotResultSettledByThePoll(t *testing.T) {
	et := newEffectTool(t)
	lease := newEpochLease(1)
	et.onExecute = func() { lease.held.Store(false) }
	w := &writeFixture{}
	o := exOpts{fileDB: true, effectLease: lease.probe}
	o.registry = func(d *db.DB) automations.ToolRegistry {
		w.reg = tools.New(d)
		if err := w.reg.Register(et.tool(t)); err != nil {
			t.Fatal(err)
		}
		return w.reg
	}
	w.exFixture = newExFixture(t, o)
	a := w.seedWrite(t, []string{"tool:post_note"}, "", postNoteScript)
	if err := w.d.SetAutomationToolGrant(a.ID, "post_note", a.ApprovalHash, exStart); err != nil {
		t.Fatal(err)
	}
	// Two executors over one database, as in the daemon: the slot executor
	// (EffectLease, no run lease, never polls) and the polling one (Lease).
	slot := w.e
	w.opts.effectLease, w.opts.lease = nil, lease.probe
	w.restart()
	w.step(t, 0) // the polling executor's start sweep under epoch 1: nothing stranded
	id := w.enqueue(t, a, db.TriggerManual)
	if _, err := slot.ExecuteInline(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	lease.held.Store(true)
	if row := w.onlyAction(t); row.Status != "executing" {
		t.Fatalf("row = %s %q; want executing, the fenced result unwritten", row.Status, row.Error)
	}
	w.step(t, 0)
	if row := w.onlyAction(t); row.Status != "executing" {
		t.Fatalf("row = %s; want no pass before the gap", row.Status)
	}
	w.clock.Advance(automations.SettleRetryGap + time.Second)
	w.step(t, 0)
	row := w.onlyAction(t)
	if row.Status != "failed" || !strings.HasPrefix(row.Error, db.OutcomeUnknownPrefix) {
		t.Fatalf("row = %s %q; want failed outcome_unknown", row.Status, row.Error)
	}
	wantUnknownCards(t, w, row.ID, 1)
	if n := et.made.Load(); n != 1 {
		t.Fatalf("effects made = %d; want 1", n)
	}
}

// TestAOHEffectVoidMarkIsReadBeforeTheClaim: the barrier gets the
// hand-back skip mark the run read before its claim, the same for each of
// its effects — a void written while the run goes on (here: at its first
// ship) stays above it, so a later effect's barrier still counts it.
func TestAOHEffectVoidMarkIsReadBeforeTheClaim(t *testing.T) {
	et := newEffectTool(t)
	var w *writeFixture
	var marks []int64
	ship := func(_ context.Context, _ []db.JournalRow, mark int64) error {
		marks = append(marks, mark)
		_, err := w.d.Exec(`INSERT INTO handback_skipped (tbl, nkey, reason) VALUES ('automation_runs', json_array(0), 'fenced_void')`)
		return err
	}
	w, _ = newEffectFixture(t, et, newEpochLease(1), ship)
	if _, err := w.d.Exec(`INSERT INTO handback_skipped (tbl, nkey, reason) VALUES ('automation_runs', json_array(0), 'oversize')`); err != nil {
		t.Fatal(err)
	}
	before, err := w.d.HandbackSkipMark()
	if err != nil || before == 0 {
		t.Fatalf("mark = %d, %v; want the seeded skip", before, err)
	}
	a := w.seedWrite(t, []string{"tool:post_note"}, "",
		`tool("post_note", {text: "one", reason: "scheduled"}); return JSON.stringify(tool("post_note", {text: "two", reason: "scheduled"}))`)
	if err := w.d.SetAutomationToolGrant(a.ID, "post_note", a.ApprovalHash, exStart); err != nil {
		t.Fatal(err)
	}
	w.runToEnd(t, a)
	if !reflect.DeepEqual(marks, []int64{before, before}) {
		t.Fatalf("barrier marks = %v; want [%d %d], read before the claim", marks, before, before)
	}
}

// TestAOHEffectPollLeavesALiveSlotRunAlone: a slot run's effect is in
// flight when the owner cancels its run (the row ends, the goroutine goes
// on); the polling executor's periodic settle pass leaves its executing
// row alone — the run is live in this process — and the run records its
// own result.
func TestAOHEffectPollLeavesALiveSlotRunAlone(t *testing.T) {
	et := newEffectTool(t)
	lease := newEpochLease(1)
	inEffect, letGo := make(chan struct{}), make(chan struct{})
	et.onExecute = func() {
		close(inEffect)
		<-letGo
	}
	w := &writeFixture{}
	o := exOpts{fileDB: true, effectLease: lease.probe}
	o.registry = func(d *db.DB) automations.ToolRegistry {
		w.reg = tools.New(d)
		if err := w.reg.Register(et.tool(t)); err != nil {
			t.Fatal(err)
		}
		return w.reg
	}
	w.exFixture = newExFixture(t, o)
	a := w.seedWrite(t, []string{"tool:post_note"}, "", postNoteScript)
	if err := w.d.SetAutomationToolGrant(a.ID, "post_note", a.ApprovalHash, exStart); err != nil {
		t.Fatal(err)
	}
	slot := w.e
	w.opts.effectLease, w.opts.lease = nil, lease.probe
	w.restart()
	w.step(t, 0)
	id := w.enqueue(t, a, db.TriggerManual)
	done := make(chan struct{})
	release := sync.OnceFunc(func() { close(letGo) })
	go func() {
		defer close(done)
		_, _ = slot.ExecuteInline(context.Background(), id)
	}()
	// Registered after the fixture's cleanups, so it runs first: a failing
	// check still lets the slot run end before its database closes.
	t.Cleanup(func() {
		release()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Error("the slot run never returned")
		}
	})
	select {
	case <-inEffect:
	case <-time.After(10 * time.Second):
		t.Fatal("the effect never started")
	}
	if _, err := w.d.Exec(`UPDATE automation_runs SET status = 'cancelled' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	w.clock.Advance(automations.SettleRetryGap + time.Second)
	w.step(t, 0)
	if row := w.onlyAction(t); row.Status != "executing" {
		t.Fatalf("row = %s %q; want left to its live run", row.Status, row.Error)
	}
	release()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the slot run never returned")
	}
	row := w.onlyAction(t)
	if row.Status != "applied" {
		t.Fatalf("row = %s %q; want applied by its own run", row.Status, row.Error)
	}
	wantNoUnknownCard(t, w, row.ID)
}

// TestAOHEffectNoClaimAfterTheLeaseMovedInTheSettle: the lease moves while
// the poll's settle pass runs its lookup; that poll claims nothing under
// its old answer, and the next one sweeps and settles under the new epoch
// before it claims.
func TestAOHEffectNoClaimAfterTheLeaseMovedInTheSettle(t *testing.T) {
	et := newEffectTool(t)
	lease := newEpochLease(1)
	var lookups atomic.Int64
	et.settle = func() (bool, error) {
		if lookups.Add(1) == 1 {
			lease.epoch.Store(3)
		}
		return true, nil
	}
	w, a := newEffectFixture(t, et, lease, nil)
	hangMidEffect(t, w, et, a)
	stranded := w.onlyAction(t).ID
	lease.held.Store(false)
	w.restart()
	if !automations.ExecutorMarkInterrupted(t.Context(), w.e) {
		t.Fatal("the start sweep failed")
	}
	next := w.enqueue(t, a, db.TriggerManual)
	lease.epoch.Store(2)
	lease.held.Store(true)
	w.step(t, 0)
	if r := w.run(t, next); r.Status != db.RunQueued {
		t.Fatalf("run = %s; want still queued after the lease moved in the settle", r.Status)
	}
	w.step(t, 1)
	row, err := w.d.GetAgentAction(stranded)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "applied" || lookups.Load() != 2 {
		t.Fatalf("row = %s %q after %d lookups; want applied under the new epoch", row.Status, row.Error, lookups.Load())
	}
}

// wantUnknownCards fails unless action id has n outcome_unknown cards.
func wantUnknownCards(t *testing.T, w *writeFixture, id int64, n int) {
	t.Helper()
	var got int
	if err := w.d.QueryRow(`SELECT COUNT(*) FROM automation_outputs WHERE output_key = ?`,
		automations.OutcomeUnknownCardKey(id)).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != n {
		t.Fatalf("outcome_unknown cards of #%d = %d; want %d", id, got, n)
	}
}

func wantNoUnknownCard(t *testing.T, w *writeFixture, id int64) {
	t.Helper()
	wantUnknownCards(t, w, id, 0)
}
