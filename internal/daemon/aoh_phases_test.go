package daemon

import (
	"context"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
)

// The host runner's phase brackets (aoh_phases.go).

// fakeRunner is a writer lease that brackets phases (PhaseHooks) and hears
// wakes, recording each call in order.
type fakeRunner struct {
	held    atomic.Bool
	refuse  map[string]bool // PhaseStart refuses these names while held
	noCalls bool            // CallStart refuses even while held
	mu      sync.Mutex
	events  []string // "start:<name>", "end", "cycle"
	open    bool
	resumes atomic.Int32
	calls   atomic.Int32 // tower calls open (CallStart)
}

func (f *fakeRunner) HeldNow() (uint64, bool) { return 1, f.held.Load() }

func (f *fakeRunner) PhaseStart(name string) bool {
	if !f.held.Load() || f.refuse[name] {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, "start:"+name)
	f.open = true
	return true
}

func (f *fakeRunner) PhaseEnd() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, "end")
	f.open = false
}

func (f *fakeRunner) CycleEnd() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, "cycle")
}

func (f *fakeRunner) Resume() { f.resumes.Add(1) }

func (f *fakeRunner) CallStart() bool {
	if !f.held.Load() || f.noCalls {
		return false
	}
	f.calls.Add(1)
	return true
}

func (f *fakeRunner) CallEnd() { f.calls.Add(-1) }

func (f *fakeRunner) log() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.events)
}

// started is the names of the phases opened, in order.
func started(events []string) []string {
	var out []string
	for _, e := range events {
		if name, ok := strings.CutPrefix(e, "start:"); ok {
			out = append(out, name)
		}
	}
	return out
}

// cycleOrder is the order runSync asks the gated phases in.
var cycleOrder = []string{"slack", "reaction-commands", "calendar", "caldav", "gmail", "imap", "jira",
	"linear", "atlassian-pdr", "digests", "unsnooze", "approval-sweep", "watch-slot", "tracks", "people",
	"auto-mark-read", "inbox", "waiting-for-me", "stream-digests", "ideas", "next-step", "morning-brief",
	"history-backfill"}

// TestAOHCyclePhasesMatchGatedCalls: the bracketed phase set is exactly
// the gated phases TestAOHGatedPhasesWrapped finds in runSync, and the
// order list above names each once: a new gated phase is bracketed too.
func TestAOHCyclePhasesMatchGatedCalls(t *testing.T) {
	want := slices.Sorted(maps.Values(gatedPhaseCalls))
	assert.Equal(t, want, slices.Sorted(maps.Keys(cyclePhases)))
	assert.Equal(t, want, slices.Sorted(slices.Values(cycleOrder)))
	for name := range joinPhases {
		assert.True(t, cyclePhases[name], "join phase %s is a cycle phase", name)
	}
}

// TestAOHRunnerBracketsCyclePhases: a held runner hears each gated phase
// open in runSync's order; every phase but a join phase (caldav inside the
// calendar phase, people beside tracks) is preceded by a close of the one
// before it; the cycle ends with a close and a CycleEnd, so a hand-back
// never waits past the cycle. The phases ran (the brackets gate nothing
// while held).
func TestAOHRunnerBracketsCyclePhases(t *testing.T) {
	fr := &fakeRunner{}
	fr.held.Store(true)
	c := newAOHCycle(t, writeLinkFile(t, "", true), fr)
	c.cycle(t, time.Date(2026, 10, 14, 10, 0, 0, 0, time.Local))
	c.assertGatedRan(t, "runner held")

	ev := fr.log()
	got := started(ev)
	require.NotEmpty(t, got)
	for _, name := range []string{"slack", "calendar", "caldav", "jira", "digests", "inbox", "morning-brief"} {
		assert.Contains(t, got, name, "phase %s opened", name)
	}
	last := -1
	for _, name := range got {
		i := slices.Index(cycleOrder, name)
		assert.Greater(t, i, last, "phase %s opened out of order: %v", name, got)
		last = i
	}
	for i, e := range ev {
		name, ok := strings.CutPrefix(e, "start:")
		if !ok || joinPhases[name] {
			continue
		}
		require.Positive(t, i, "the first phase is preceded by a close")
		assert.Equal(t, "end", ev[i-1], "phase %s opens right after a close: %v", name, ev)
	}
	require.GreaterOrEqual(t, len(ev), 2)
	assert.Equal(t, []string{"end", "cycle"}, ev[len(ev)-2:], "the cycle closes its phase, then ends")
	assert.False(t, fr.open, "no phase left open after the cycle")
}

// TestAOHRunnerRefusedPhaseSkipped: a runner that refuses one phase while
// held (a hand-back begun between HeldNow and the start) skips just it:
// Jira does not sync, Slack and the digests still run; nothing opens Jira.
func TestAOHRunnerRefusedPhaseSkipped(t *testing.T) {
	fr := &fakeRunner{refuse: map[string]bool{"jira": true}}
	fr.held.Store(true)
	c := newAOHCycle(t, writeLinkFile(t, "", true), fr)
	c.cycle(t, time.Date(2026, 10, 14, 10, 0, 0, 0, time.Local))

	assert.Zero(t, c.jiraSyncs.Load(), "the refused phase did not run")
	assert.Positive(t, c.slackCalls.Load(), "Slack before it ran")
	assert.Contains(t, pipelineRunNames(t, c.database), "digests", "the digests after it ran")
	got := started(fr.log())
	assert.NotContains(t, got, "jira")
	assert.Contains(t, got, "digests")
	assert.Contains(t, c.logs.String(), "does not hold the writer lease; the sync, derive and automation phases are skipped (from jira)")
}

// TestAOHRunnerNotHeldOpensNothing: not held, the runner is never asked to
// open a phase; each cycle phase still closes (a no-op on the runner) and
// the cycle ends, so a ship is kicked after it either way.
func TestAOHRunnerNotHeldOpensNothing(t *testing.T) {
	fr := &fakeRunner{}
	c := newAOHCycle(t, writeLinkFile(t, "", true), fr)
	c.cycle(t, time.Date(2026, 10, 14, 10, 0, 0, 0, time.Local))
	c.assertNothingGatedRan(t, "runner not held")
	ev := fr.log()
	assert.Empty(t, started(ev))
	assert.Equal(t, "cycle", ev[len(ev)-1])
}

// TestAOHRunnerLostMidCycleThenBack: the lease goes mid-cycle (after the
// mail phase) and returns for the next cycle: the phases after the loss do
// not open, the next cycle opens them again, and the automations' writer
// probe follows each state (held → not → held), so the executor's probe
// re-asks after a regain rather than keeping its last answer.
func TestAOHRunnerLostMidCycleThenBack(t *testing.T) {
	fr := &fakeRunner{}
	fr.held.Store(true)
	c := newAOHCycle(t, writeLinkFile(t, "", true), fr)
	probe := c.d.AutomationsWriter()
	require.NotNil(t, probe)
	assert.True(t, probe(), "held: the probe allows")

	c.mail.onSync = func() { fr.held.Store(false) }
	c.cycle(t, time.Date(2026, 10, 14, 10, 0, 0, 0, time.Local))
	got := started(fr.log())
	assert.Contains(t, got, "slack")
	assert.NotContains(t, got, "jira", "after the loss Jira does not open")
	assert.NotContains(t, got, "digests")
	assert.False(t, probe(), "lost: the probe refuses")
	assert.False(t, fr.open, "no phase left open")

	c.mail.onSync = nil
	fr.held.Store(true)
	assert.True(t, probe(), "back: the probe allows again")
	c.cycle(t, time.Date(2026, 10, 14, 10, 5, 0, 0, time.Local))
	assert.Contains(t, started(fr.log()), "jira", "held again: the next cycle opens Jira")
}

// TestAOHStartupCalendarBrackets: the startup calendar pass opens the
// calendar phase (caldav joins it) and ends as a cycle does.
func TestAOHStartupCalendarBrackets(t *testing.T) {
	fr := &fakeRunner{}
	fr.held.Store(true)
	c := newAOHCycle(t, writeLinkFile(t, "", true), fr)
	c.d.startupCalendarSync(context.Background())
	ev := fr.log()
	assert.Equal(t, []string{"calendar", "caldav"}, started(ev))
	assert.Equal(t, []string{"end", "cycle"}, ev[len(ev)-2:])
}

// TestAOHPlainLeaseNotBracketed: a lease without PhaseHooks (Task 12's
// LeaseSource contract) still gates; the cycle runs held and nothing calls
// a hook it lacks.
func TestAOHPlainLeaseNotBracketed(t *testing.T) {
	fl := &fakeLease{}
	fl.held.Store(true)
	c := newAOHCycle(t, writeLinkFile(t, "", true), fl)
	assert.Nil(t, c.d.phaseHooks())
	c.cycle(t, time.Date(2026, 10, 14, 10, 0, 0, 0, time.Local))
	c.assertGatedRan(t, "plain lease")
	c.d.aohResume() // no Resume: no call, no panic
}

// TestAOHLinkedHookFiresWithoutLease: on a linked daemon with no lease set
// each gate check calls the linked hook (the lease runner's lazy start);
// once a lease is set it is not called again; unlinked, never.
func TestAOHLinkedHookFiresWithoutLease(t *testing.T) {
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	var calls atomic.Int32
	d := &Daemon{logger: log.New(os.Stderr, "", 0)}
	d.aoh.now = func() time.Time { return now }
	d.SetLinkedHook(func() { calls.Add(1) })
	d.UseWorkspaceLink(writeLinkFile(t, "", true))
	assert.False(t, d.leaseAllows("slack"), "no lease: nothing runs")
	assert.GreaterOrEqual(t, calls.Load(), int32(2), "UseWorkspaceLink's check and the phase's both fire it")

	fr := &fakeRunner{}
	fr.held.Store(true)
	d.SetWriterLease(fr)
	before := calls.Load()
	assert.True(t, d.leaseAllows("slack"))
	assert.Equal(t, before, calls.Load(), "a lease set: the hook is not called")

	u := &Daemon{logger: log.New(os.Stderr, "", 0)}
	var ucalls atomic.Int32
	u.SetLinkedHook(func() { ucalls.Add(1) })
	u.UseWorkspaceLink(t.TempDir())
	assert.True(t, u.leaseAllows("slack"))
	assert.Zero(t, ucalls.Load(), "unlinked: never")
}

// TestAOHWakeResumesRunner: a wake from sleep tells the runner (its idle
// release hold-off ends), linked or not.
func TestAOHWakeResumesRunner(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var syncCount atomic.Int32
	orch, _ := newTestOrchestrator(t, &syncCount)
	cfg := &config.Config{Sync: config.SyncConfig{PollInterval: 10 * time.Second, SyncOnWake: true}}
	shortenWakeSettle(t)
	d := newDaemon(orch, cfg)
	d.SetLogger(log.New(os.Stderr, "[test-daemon] ", 0))
	fr := &fakeRunner{}
	d.SetWriterLease(fr)
	wakeCh := make(chan time.Duration, 1)
	d.wakeCh = wakeCh

	woke := false
	err := runDaemonUntil(t, d, func() bool {
		if !woke && syncCount.Load() >= 1 {
			wakeCh <- time.Hour
			woke = true
		}
		return fr.resumes.Load() >= 1
	})
	require.NoError(t, err)
	assert.Equal(t, int32(1), fr.resumes.Load(), "one wake, one Resume")
}

// TestAOHCycleEndLandsBeforeTheCycleIsDone (#3126 item 5): a cycle's end
// (the close of its open phase, then CycleEnd) runs inside runSync, on the
// cycle's goroutine, before the cycle reports done; runLoop starts the
// next cycle only after done. So no cycle's end can land after the next
// cycle opened a phase and clear that phase's mark.
func TestAOHCycleEndLandsBeforeTheCycleIsDone(t *testing.T) {
	fr := &fakeRunner{}
	fr.held.Store(true)
	c := newAOHCycle(t, writeLinkFile(t, "", true), fr)
	c.clock.Set(time.Date(2026, 10, 14, 10, 0, 0, 0, time.Local))
	cyc := c.d.startCycle(context.Background(), false)
	require.NotNil(t, cyc)
	<-cyc.done
	ev := fr.log()
	require.GreaterOrEqual(t, len(ev), 2)
	assert.Equal(t, []string{"end", "cycle"}, ev[len(ev)-2:], "the cycle's end landed before done")
	fr.mu.Lock()
	defer fr.mu.Unlock()
	assert.False(t, fr.open)
}

// TestAOHTowerCallWindow: the tower's settle window is nil without a hub
// dir and a no-op while unlinked; linked, it opens a call on the runner
// while it holds and returns its close, and refuses (nil) while the lease
// does not hold or the runner refuses the call after the lease check; a
// lease without a call window lets the call go on.
func TestAOHTowerCallWindow(t *testing.T) {
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	fl := &fakeLease{}
	d := gateOnly(t, fl, &now)
	assert.Nil(t, d.TowerCall(), "never linked: no window")
	d.UseWorkspaceLink(t.TempDir()) // no aoh.json yet
	unlinked := d.TowerCall()()
	require.NotNil(t, unlinked, "unlinked: a no-op close, the call goes on")
	unlinked()
	d.UseWorkspaceLink(writeLinkFile(t, "", true))
	assert.Nil(t, d.TowerCall()(), "linked, lease not held: refused")
	fl.held.Store(true)
	held := d.TowerCall()()
	require.NotNil(t, held, "held lease without a call window: the call goes on")
	held()
	fr := &fakeRunner{noCalls: true}
	fr.held.Store(true)
	d.SetWriterLease(fr)
	assert.Nil(t, d.TowerCall()(), "held, the runner refuses the call: refused")
	assert.Zero(t, fr.calls.Load())
	fr.noCalls = false
	fr.held.Store(false)
	call := d.TowerCall()
	require.NotNil(t, call)
	assert.Nil(t, call(), "not held: nothing opened")
	assert.Zero(t, fr.calls.Load())
	fr.held.Store(true)
	end := call()
	require.NotNil(t, end, "held: a call is open")
	assert.Equal(t, int32(1), fr.calls.Load())
	end()
	assert.Zero(t, fr.calls.Load(), "closed")
}
