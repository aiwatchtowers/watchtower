package measure

import (
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"watchtower/internal/hub/state"
)

type fixture struct {
	t     *testing.T
	st    *state.Store
	r     *Recorder
	mu    sync.Mutex
	now   time.Time
	start time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f := &fixture{t: t, st: st, now: time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)}
	f.start = f.now
	f.r = New(st, f.clock)
	return f
}

func (f *fixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

// at is the fixture's start plus d.
func (f *fixture) at(d time.Duration) time.Time { return f.start.Add(d) }

// stats flushes and returns every row since the start, per action kind.
func (f *fixture) stats() []state.LatencyRow {
	f.t.Helper()
	if err := f.r.Flush(); err != nil {
		f.t.Fatal(err)
	}
	rows, err := f.st.LatencyStatsByKind(f.start.Add(-time.Hour))
	if err != nil {
		f.t.Fatal(err)
	}
	return rows
}

func one(step, tr string, ms int) state.LatencyRow {
	d := time.Duration(ms) * time.Millisecond
	return state.LatencyRow{Step: step, Transport: tr, P50: d, P90: d, Samples: 1}
}

func TestAppliedActionGivesReadAppliedSample(t *testing.T) {
	f := newFixture(t)
	f.r.Applied("relay", "", f.at(0), f.at(40*time.Millisecond), nil, "", false)
	if got, want := f.stats(), []state.LatencyRow{one(state.StepReadApplied, "relay", 40)}; !slices.Equal(got, want) {
		t.Fatalf("rows %+v, want %+v", got, want)
	}
}

func TestHeldThenAppliedGivesNoSample(t *testing.T) {
	f := newFixture(t)
	// A held action drained later has no read time of its own.
	f.r.Applied("relay", "", time.Time{}, f.at(time.Second), []string{"owner_ask"}, "", false)
	f.r.Handled("relay", "owner_ask", "", f.at(2*time.Second), f.at(3*time.Second), true)
	if got := f.stats(); len(got) != 0 {
		t.Fatalf("rows %+v, want none", got)
	}
}

func TestSliceSaveResolvesAppliedSaved(t *testing.T) {
	f := newFixture(t)
	// An ask_answer read at 0, applied at 30 ms, nudging owner_ask.
	f.r.Applied("relay", "", f.at(0), f.at(30*time.Millisecond), []string{"owner_ask"}, "", false)
	// A source read that began before the apply does not count; another kind
	// does not count.
	f.r.Handled("relay", "owner_ask", "", f.at(10*time.Millisecond), f.at(50*time.Millisecond), true)
	f.r.Handled("relay", "workbench", "", f.at(60*time.Millisecond), f.at(80*time.Millisecond), true)
	// The owner_ask save whose read began after it does.
	f.r.Handled("relay", "owner_ask", "", f.at(100*time.Millisecond), f.at(230*time.Millisecond), true)
	// Once resolved, a later save writes nothing more.
	f.r.Handled("relay", "owner_ask", "", f.at(300*time.Millisecond), f.at(400*time.Millisecond), true)
	want := []state.LatencyRow{
		one(state.StepAppliedSaved, "relay", 200),
		one(state.StepNudgeSaved, "relay", 200),
		one(state.StepReadApplied, "relay", 30),
		one(state.StepReadSaved, "relay", 230),
	}
	if got := f.stats(); !slices.Equal(got, want) {
		t.Fatalf("rows\n got  %+v\n want %+v", got, want)
	}
}

func TestNoSaveWithin60sGivesNoSample(t *testing.T) {
	f := newFixture(t)
	f.r.Applied("relay", "", f.at(0), f.at(10*time.Millisecond), []string{"owner_ask"}, "", false)
	f.r.Handled("relay", "owner_ask", "", f.at(time.Second), f.at(SaveWait+11*time.Millisecond), true)
	// A second apply left waiting is dropped by a flush past SaveWait, so a
	// later save resolves nothing.
	f.r.Applied("relay", "", f.at(0), f.at(20*time.Millisecond), []string{"board"}, "", false)
	f.mu.Lock()
	f.now = f.at(SaveWait + time.Second)
	f.mu.Unlock()
	if err := f.r.Flush(); err != nil {
		t.Fatal(err)
	}
	f.r.Handled("relay", "board", "", f.at(30*time.Millisecond), f.at(50*time.Millisecond), true)
	got := f.stats()
	want := []state.LatencyRow{{Step: state.StepReadApplied, Transport: "relay", P50: 10 * time.Millisecond, P90: 20 * time.Millisecond, Samples: 2}}
	if !slices.Equal(got, want) {
		t.Fatalf("rows %+v, want only the read_applied samples %+v", got, want)
	}
}

func TestSamplesTaggedWithTheActiveTransport(t *testing.T) {
	f := newFixture(t)
	f.r.Applied("cloudkit", "", f.at(0), f.at(5*time.Millisecond), []string{"owner_ask"}, "", false)
	f.r.Applied("relay", "", f.at(0), f.at(7*time.Millisecond), []string{"owner_ask"}, "", false)
	// A transport the table does not know records nothing.
	f.r.Applied("memfake", "", f.at(0), f.at(9*time.Millisecond), []string{"owner_ask"}, "", false)
	// The relay's save resolves only the relay's apply.
	f.r.Handled("relay", "owner_ask", "", f.at(10*time.Millisecond), f.at(17*time.Millisecond), true)
	f.r.Handled("memfake", "owner_ask", "", f.at(10*time.Millisecond), f.at(19*time.Millisecond), true)
	want := []state.LatencyRow{
		one(state.StepAppliedSaved, "relay", 10),
		one(state.StepNudgeSaved, "relay", 10),
		one(state.StepReadApplied, "cloudkit", 5),
		one(state.StepReadApplied, "relay", 7),
		one(state.StepReadSaved, "relay", 17),
	}
	if got := f.stats(); !slices.Equal(got, want) {
		t.Fatalf("rows\n got  %+v\n want %+v", got, want)
	}
}

// TestRecorderBuffersUntilFlush: Applied and Handled only buffer (they never
// touch the database, so a caller inside a transaction cannot meet a write
// of theirs); Flush writes.
func TestRecorderBuffersUntilFlush(t *testing.T) {
	f := newFixture(t)
	f.r.Applied("relay", "", f.at(0), f.at(time.Millisecond), []string{"owner_ask"}, "", false)
	f.r.Handled("relay", "owner_ask", "", f.at(2*time.Millisecond), f.at(3*time.Millisecond), true)
	rows, err := f.st.LatencyStats(f.start.Add(-time.Hour))
	if err != nil || len(rows) != 0 {
		t.Fatalf("written before Flush: %+v, %v", rows, err)
	}
	if got := f.stats(); len(got) != 4 {
		t.Fatalf("after Flush %+v, want 4 rows", got)
	}
}

func TestWaitingAppliesAreCapped(t *testing.T) {
	f := newFixture(t)
	for i := range maxWaiting + 1 {
		f.r.Applied("relay", "", f.at(0), f.at(time.Duration(i)*time.Millisecond), []string{"owner_ask"}, "", false)
	}
	f.r.mu.Lock()
	n, first := len(f.r.waiting), f.r.waiting[0].appliedAt
	f.r.mu.Unlock()
	if n != maxWaiting || !first.Equal(f.at(time.Millisecond)) {
		t.Fatalf("waiting %d (first applied at %v), want %d with the oldest dropped", n, first, maxWaiting)
	}
}

func TestNilRecorderIsANoOp(t *testing.T) {
	var r *Recorder
	r.Applied("relay", "", time.Now(), time.Now(), []string{"owner_ask"}, "", false)
	r.Handled("relay", "owner_ask", "", time.Now(), time.Now(), true)
	r.EventRead("relay", time.Now(), time.Now())
	if err := r.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := r.Prune(); err != nil {
		t.Fatal(err)
	}
}

func TestPruneKeepsTheWindow(t *testing.T) {
	f := newFixture(t)
	if err := f.st.AddLatencySamples([]state.LatencySample{
		{At: f.at(-Window - time.Hour), Transport: "relay", Step: state.StepReadSaved, MS: 1},
		{At: f.at(-time.Hour), Transport: "relay", Step: state.StepReadSaved, MS: 2},
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.r.Prune(); err != nil {
		t.Fatal(err)
	}
	rows, err := f.st.LatencyStats(f.at(-2 * Window))
	if err != nil {
		t.Fatal(err)
	}
	if want := []state.LatencyRow{one(state.StepReadSaved, "relay", 2)}; !slices.Equal(rows, want) {
		t.Fatalf("after prune %+v, want %+v", rows, want)
	}
}

// applyAt is one board_target_status of the relay, read 100 ms before it was
// applied at the fixture's start, waiting for kind "workbench" (its record
// item, "" = the kind as a whole).
func (f *fixture) applyAt(item string, needsWrite bool) {
	f.r.Applied("relay", "board_target_status", f.at(-100*time.Millisecond), f.at(0), []string{"workbench"}, item, needsWrite)
}

// handled is one handling of workbench (or its record item) on the relay.
func (f *fixture) handled(item string, readAt, doneAt time.Duration, wrote bool) {
	f.r.Handled("relay", "workbench", item, f.at(readAt), f.at(doneAt), wrote)
}

// wantClosed checks the samples the handlings gave (the apply's read_applied
// aside), as step → milliseconds, one sample each, and how many applies still
// wait.
func (f *fixture) wantClosed(want map[string]int, waits int) {
	f.t.Helper()
	f.r.mu.Lock()
	n := len(f.r.waiting)
	f.r.mu.Unlock()
	if n != waits {
		f.t.Fatalf("waiting %d, want %d", n, waits)
	}
	got := map[string]int{}
	for _, r := range f.stats() {
		if r.Step == state.StepReadApplied {
			continue
		}
		if r.Samples != 1 || r.Kind != "board_target_status" || r.Transport != "relay" {
			f.t.Fatalf("row %+v, want one relay sample tagged with the action kind", r)
		}
		got[r.Step] = int(r.P50.Milliseconds())
	}
	if !maps.Equal(got, want) {
		f.t.Fatalf("samples %v, want %v", got, want)
	}
}

// TestRecorder_UnchangedHandlingClosesTheWait: the first handling that saw the
// apply and wrote nothing (every hash unchanged) gives nudge_saved alone.
func TestRecorder_UnchangedHandlingClosesTheWait(t *testing.T) {
	f := newFixture(t)
	f.applyAt("", false)
	f.handled("", time.Second, 2*time.Second, false)
	f.wantClosed(map[string]int{state.StepNudgeSaved: 2000}, 0)
}

// TestRecorder_WrittenHandlingGivesAllThree: a handling that wrote gives
// nudge_saved, applied_saved (from the apply) and read_saved (from its read).
func TestRecorder_WrittenHandlingGivesAllThree(t *testing.T) {
	f := newFixture(t)
	f.applyAt("", false)
	f.handled("", time.Second, 2*time.Second, true)
	f.wantClosed(map[string]int{state.StepNudgeSaved: 2000, state.StepAppliedSaved: 2000, state.StepReadSaved: 2100}, 0)
}

// TestRecorder_LaterWriteClosesNothing: an unrelated write after the unchanged
// close is not the apply's.
func TestRecorder_LaterWriteClosesNothing(t *testing.T) {
	f := newFixture(t)
	f.applyAt("", false)
	f.handled("", time.Second, 2*time.Second, false)
	f.handled("", 31*time.Second, 32*time.Second, true)
	f.wantClosed(map[string]int{state.StepNudgeSaved: 2000}, 0)
}

// TestRecorder_ExpiredApplyGivesNoSample: a first handling past SaveWait drops
// the apply with no sample; one exactly at SaveWait still closes it.
func TestRecorder_ExpiredApplyGivesNoSample(t *testing.T) {
	f := newFixture(t)
	f.applyAt("", false)
	f.handled("", time.Second, SaveWait+time.Second, true)
	f.wantClosed(map[string]int{}, 0)

	f = newFixture(t)
	f.applyAt("", false)
	f.handled("", time.Second, SaveWait, false)
	f.wantClosed(map[string]int{state.StepNudgeSaved: int(SaveWait.Milliseconds())}, 0)
}

// TestRecorder_NewRecorderHasNoWaits: the open waits are memory only, so a
// restarted hub's recorder on the same store closes none of them.
func TestRecorder_NewRecorderHasNoWaits(t *testing.T) {
	f := newFixture(t)
	f.applyAt("", false)
	f.r = New(f.st, f.clock)
	f.handled("", time.Second, 2*time.Second, true)
	f.wantClosed(map[string]int{}, 0)
}

// TestRecorder_OtherRecordDoesNotClose: an apply of one record is closed by
// that record's handling only, not by another's, one of its history pages'
// or the kind's.
func TestRecorder_OtherRecordDoesNotClose(t *testing.T) {
	f := newFixture(t)
	f.applyAt("7", false)
	for _, item := range []string{"8", "7-a1", ""} {
		f.handled(item, time.Second, 2*time.Second, true)
	}
	f.wantClosed(map[string]int{}, 1)
	f.handled("7", 3*time.Second, 4*time.Second, true)
	f.wantClosed(map[string]int{state.StepNudgeSaved: 4000, state.StepAppliedSaved: 4000, state.StepReadSaved: 4100}, 0)
}

// TestRecorder_KindApplyIgnoresRecordStamps: an apply of no record waits for
// its kind's own handling.
func TestRecorder_KindApplyIgnoresRecordStamps(t *testing.T) {
	f := newFixture(t)
	f.applyAt("", false)
	f.handled("7", time.Second, 2*time.Second, true)
	f.wantClosed(map[string]int{}, 1)
	f.handled("", time.Second, 3*time.Second, false)
	f.wantClosed(map[string]int{state.StepNudgeSaved: 3000}, 0)
}

// TestRecorder_NeedsWriteIgnoresUnchanged: a needsWrite apply waits past an
// unchanged handling for the write, whose read may have begun before the
// outcome committed, but not before the action was read.
func TestRecorder_NeedsWriteIgnoresUnchanged(t *testing.T) {
	f := newFixture(t)
	f.applyAt("", true)
	f.handled("", time.Second, 2*time.Second, false)
	f.handled("", -100*time.Millisecond, 2*time.Second, true) // read with the action, not after it
	f.wantClosed(map[string]int{}, 1)
	f.handled("", -50*time.Millisecond, 3*time.Second, true)
	f.wantClosed(map[string]int{state.StepNudgeSaved: 3000, state.StepAppliedSaved: 3000, state.StepReadSaved: 3100}, 0)
}

// TestRecorder_StaleReadDoesNotClose: data read before the apply, at its very
// moment, or at no known time did not see it.
func TestRecorder_StaleReadDoesNotClose(t *testing.T) {
	f := newFixture(t)
	f.applyAt("", false)
	f.handled("", -time.Millisecond, 2*time.Second, true)
	f.handled("", 0, 2*time.Second, true)
	f.r.Handled("relay", "workbench", "", time.Time{}, f.at(2*time.Second), true)
	f.wantClosed(map[string]int{}, 1)
}

// TestRecorder_RecordReadDuringTheApplyCloses: an apply that waits for one
// record is shown by a read that began after the action's own, before the
// outcome committed (the apply starts that read itself), not by one that began
// with it. A handling done before the commit gives no negative time.
func TestRecorder_RecordReadDuringTheApplyCloses(t *testing.T) {
	f := newFixture(t)
	f.applyAt("7", false)
	f.handled("7", -100*time.Millisecond, 2*time.Second, true)
	f.wantClosed(map[string]int{}, 1)
	f.handled("7", -99*time.Millisecond, 2*time.Second, true)
	f.wantClosed(map[string]int{state.StepNudgeSaved: 2000, state.StepAppliedSaved: 2000, state.StepReadSaved: 2100}, 0)

	f = newFixture(t)
	f.applyAt("7", false)
	f.handled("7", -99*time.Millisecond, -10*time.Millisecond, true)
	f.wantClosed(map[string]int{state.StepNudgeSaved: 0, state.StepAppliedSaved: 0, state.StepReadSaved: 90}, 0)
}

// TestRecorder_OtherKindDoesNotClose: a handling of a kind the apply did not
// nudge is not its.
func TestRecorder_OtherKindDoesNotClose(t *testing.T) {
	f := newFixture(t)
	f.applyAt("", false)
	f.r.Handled("relay", "owner_ask", "", f.at(time.Second), f.at(2*time.Second), true)
	f.wantClosed(map[string]int{}, 1)
}

// TestRecorder_EventRead: event arrival → mailbox read, kind "" (no action
// is known yet); a zero arrival or an unmeasured transport records nothing.
func TestRecorder_EventRead(t *testing.T) {
	f := newFixture(t)
	f.r.EventRead("relay", f.at(0), f.at(15*time.Millisecond))
	f.r.EventRead("relay", time.Time{}, f.at(15*time.Millisecond))
	f.r.EventRead("memfake", f.at(0), f.at(15*time.Millisecond))
	if got, want := f.stats(), []state.LatencyRow{one(state.StepEventRead, "relay", 15)}; !slices.Equal(got, want) {
		t.Fatalf("rows %+v, want %+v", got, want)
	}
}
