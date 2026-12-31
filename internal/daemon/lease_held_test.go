package daemon

import (
	"context"
	"errors"
	"log"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/inboxrules"
)

// epochLease is a writer lease the test holds or drops, with the epoch of
// the hold.
type epochLease struct {
	held  atomic.Bool
	epoch atomic.Uint64
}

func (l *epochLease) HeldNow() (uint64, bool) { return l.epoch.Load(), l.held.Load() }

// heldProbe is a daemon whose step and re-match only count: steps is how
// often the step of a new hold ran, rematches how often the open items were
// matched again, stored the fingerprint of the rules "in the database".
type heldProbe struct {
	d         *Daemon
	lease     *epochLease
	logs      *syncBuf
	steps     int
	rematches int
	stored    string
	stepErr   error
	matchErr  error
	// onStep runs inside the step, before its re-match.
	onStep func()
}

// newHeldProbe makes the daemon: linked with a lease when linked, else
// never linked. The step is the one cmd/sync.go sets, counted.
func newHeldProbe(t *testing.T, linked bool) *heldProbe {
	t.Helper()
	p := &heldProbe{lease: &epochLease{}, logs: &syncBuf{}, stored: "rules-1"}
	p.lease.epoch.Store(1)
	p.d = &Daemon{logger: log.New(p.logs, "", 0)}
	p.d.held.rematch = func(context.Context) (int, string, error) {
		if p.matchErr != nil {
			return 0, "", p.matchErr
		}
		p.rematches++
		return 0, p.stored, nil
	}
	p.d.held.rulesNow = func(context.Context) (string, error) { return p.stored, nil }
	p.d.SetOnLeaseHeld(func(ctx context.Context) error {
		p.steps++
		if p.onStep != nil {
			p.onStep()
		}
		if p.stepErr != nil {
			return p.stepErr
		}
		return p.d.RematchInbox(ctx)
	})
	if linked {
		p.d.UseWorkspaceLink(writeLinkFile(t, "", true))
		p.d.SetWriterLease(p.lease)
	}
	return p
}

// phases asks the gate for n gated phases and returns how many ran.
func (p *heldProbe) phases(n int) (ran int) {
	for _, name := range []string{"slack", "digests", "tracks", "people", "inbox"}[:n] {
		if p.d.leaseAllows(name) {
			ran++
		}
	}
	return ran
}

// TestLeaseBack_RematchesOnce (P2): each time this process begins to hold
// the writer lease, the open items are matched again once, before the first
// gated phase: held at start, lost, back.
func TestLeaseBack_RematchesOnce(t *testing.T) {
	ctx := context.Background()

	t.Run("held at start, lost, back", func(t *testing.T) {
		p := newHeldProbe(t, true)
		p.lease.held.Store(true)
		p.d.RunLeaseHeldStep(ctx)
		assert.Equal(t, 1, p.rematches, "held at start: before wireBuiltins")
		assert.Equal(t, 5, p.phases(5))
		assert.Equal(t, 1, p.rematches, "one hold, one re-match")

		p.lease.held.Store(false)
		assert.Zero(t, p.phases(5))
		p.d.RunLeaseHeldStep(ctx)
		assert.Equal(t, 1, p.rematches, "lost: nothing runs while the lease is not held")

		// Back: the step runs inside the first gated check, before its phase.
		p.lease.held.Store(true)
		var order []string
		p.onStep = func() { order = append(order, "step") }
		if p.d.leaseAllows("slack") {
			order = append(order, "phase")
		}
		assert.Equal(t, []string{"step", "phase"}, order)
		assert.Equal(t, 2, p.rematches)
		assert.Equal(t, 4, p.phases(4))
		assert.Equal(t, 2, p.rematches, "once per hold")
		assert.Equal(t, 2, p.steps)
	})

	t.Run("not held at start", func(t *testing.T) {
		p := newHeldProbe(t, true)
		p.d.RunLeaseHeldStep(ctx)
		assert.Zero(t, p.steps)
		p.lease.held.Store(true)
		assert.Equal(t, 3, p.phases(3))
		assert.Equal(t, 1, p.steps, "at the first gated phase of the hold")
	})

	t.Run("lost and taken again between two checks", func(t *testing.T) {
		// No check saw the lease lost; the epoch of the hold says it was.
		p := newHeldProbe(t, true)
		p.lease.held.Store(true)
		p.d.RunLeaseHeldStep(ctx)
		assert.Equal(t, 2, p.phases(2))
		require.Equal(t, 1, p.steps)
		p.lease.epoch.Store(2)
		assert.Equal(t, 3, p.phases(3))
		assert.Equal(t, 2, p.steps, "another epoch is another hold")
		assert.Equal(t, 2, p.rematches)
	})

	t.Run("an unlinked daemon holds it from the start", func(t *testing.T) {
		p := newHeldProbe(t, false)
		p.d.RunLeaseHeldStep(ctx)
		assert.Equal(t, 1, p.steps)
		assert.Equal(t, 5, p.phases(5))
		p.d.RunLeaseHeldStep(ctx)
		assert.Equal(t, 1, p.steps, "one hold for good")
	})

	t.Run("the automations' lease check runs it too", func(t *testing.T) {
		p := newHeldProbe(t, true)
		p.d.builtinsSwept.Store(true) // this test is not about the built-in sweep
		writer := p.d.AutomationsWriter()
		require.NotNil(t, writer)
		assert.False(t, writer())
		assert.Zero(t, p.steps)
		p.lease.held.Store(true)
		assert.True(t, writer(), "a paused sync runs no gated phase; the executor's check is the first")
		assert.Equal(t, 1, p.steps)
		assert.True(t, writer())
		assert.Equal(t, 3, p.phases(3))
		assert.Equal(t, 1, p.steps, "the two callers share one hold")
	})

	t.Run("the lease is asked again after the step", func(t *testing.T) {
		p := newHeldProbe(t, true)
		p.lease.held.Store(true)
		p.onStep = func() { p.lease.held.Store(false) } // lost while the step ran
		assert.False(t, p.d.leaseAllows("slack"), "the phase does not run on the answer from before the step")
		p.onStep = nil
		p.lease.held.Store(true)
		assert.True(t, p.d.leaseAllows("slack"))
		assert.Equal(t, 2, p.steps, "a hold lost during its step is a new hold when it is back")
	})
}

// TestLeaseHeld_RematchesWhenTheRulesChange (P2): while the lease stays
// held, the open items are matched again when the rules are not the ones of
// the last re-match. This is how the always-on host follows rules that reach
// it later. The step of the hold is not run again by it.
func TestLeaseHeld_RematchesWhenTheRulesChange(t *testing.T) {
	ctx := context.Background()

	t.Run("other rules, the same rules, not held", func(t *testing.T) {
		p := newHeldProbe(t, true)
		p.lease.held.Store(true)
		p.d.RunLeaseHeldStep(ctx)
		require.Equal(t, 1, p.rematches)

		p.stored = "rules-2"
		assert.Equal(t, 1, p.phases(1))
		assert.Equal(t, 2, p.rematches, "other rules: one more at the next gated phase")
		assert.Equal(t, 4, p.phases(4))
		assert.Equal(t, 2, p.rematches, "the same rules: none")
		assert.Equal(t, 1, p.steps, "the step of the hold ran once")

		p.lease.held.Store(false)
		p.stored = "rules-3"
		assert.Zero(t, p.phases(5))
		assert.Equal(t, 2, p.rematches, "not held: none")

		p.lease.held.Store(true)
		assert.Equal(t, 5, p.phases(5))
		assert.Equal(t, 3, p.rematches, "back: the step's own re-match, with the rules of now")
		assert.Equal(t, 2, p.steps)
	})

	t.Run("a failed step runs again, and the phase still runs", func(t *testing.T) {
		p := newHeldProbe(t, true)
		p.lease.held.Store(true)
		p.stepErr = errors.New("database is locked")
		p.d.RunLeaseHeldStep(ctx)
		assert.Equal(t, 1, p.steps)
		assert.Equal(t, 1, p.phases(1), "the phase is left to run")
		assert.Equal(t, 2, p.steps, "tried again at the next gated phase")
		assert.Contains(t, p.logs.String(), "the step of a new hold failed")
		assert.Contains(t, p.logs.String(), "database is locked")
		assert.Zero(t, p.rematches)

		p.stepErr = nil
		assert.Equal(t, 4, p.phases(4))
		assert.Equal(t, 3, p.steps, "until it succeeds, then no more")
		assert.Equal(t, 1, p.rematches)
	})

	t.Run("a failed re-match of the step runs again", func(t *testing.T) {
		p := newHeldProbe(t, true)
		p.lease.held.Store(true)
		p.matchErr = errors.New("database is locked")
		p.d.RunLeaseHeldStep(ctx)
		assert.Equal(t, 2, p.phases(2))
		assert.Equal(t, 3, p.steps)
		p.matchErr = nil
		assert.Equal(t, 2, p.phases(2))
		assert.Equal(t, 4, p.steps)
		assert.Equal(t, 1, p.rematches)
	})

	t.Run("a failed re-match for other rules is tried again", func(t *testing.T) {
		p := newHeldProbe(t, true)
		p.lease.held.Store(true)
		p.d.RunLeaseHeldStep(ctx)
		p.stored, p.matchErr = "rules-2", errors.New("database is locked")
		assert.Equal(t, 2, p.phases(2), "the phases run")
		assert.Equal(t, 1, p.rematches)
		assert.Contains(t, p.logs.String(), "matching the open items again failed")
		p.matchErr = nil
		assert.Equal(t, 3, p.phases(3))
		assert.Equal(t, 2, p.rematches, "once it works, once")
		assert.Equal(t, 1, p.steps)
	})

	t.Run("a save that lands right after the re-match is not missed", func(t *testing.T) {
		// The re-match says which rules it used; the daemon never reads
		// them a second time and takes that for what was matched.
		p := newHeldProbe(t, true)
		p.lease.held.Store(true)
		orig := p.d.held.rematch
		p.d.held.rematch = func(ctx context.Context) (int, string, error) {
			n, used, err := orig(ctx)
			p.stored = "rules-saved-right-after"
			return n, used, err
		}
		p.d.RunLeaseHeldStep(ctx)
		require.Equal(t, 1, p.rematches)
		p.d.held.rematch = orig
		assert.Equal(t, 3, p.phases(3))
		assert.Equal(t, 2, p.rematches)
	})

	t.Run("an unlinked daemon follows the rules too", func(t *testing.T) {
		p := newHeldProbe(t, false)
		p.d.RunLeaseHeldStep(ctx)
		p.stored = "rules-2"
		assert.Equal(t, 3, p.phases(3))
		assert.Equal(t, 2, p.rematches)
		assert.Equal(t, 1, p.steps)
	})

	t.Run("no step set, no read", func(t *testing.T) {
		d := &Daemon{logger: log.New(&syncBuf{}, "", 0)}
		d.held.rulesNow = func(context.Context) (string, error) {
			t.Error("the rules are read only after a re-match of this process")
			return "", nil
		}
		d.RunLeaseHeldStep(ctx)
		assert.True(t, d.leaseAllows("slack"))
	})
}

// The step cmd/sync.go sets, on a real database: a stale result is repaired
// at the start, and rules that arrive later (the always-on host receives the
// Mac's rows) are followed at the next gated phase.
func TestLeaseHeld_RematchInboxOnADatabase(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	d := &Daemon{logger: log.New(&syncBuf{}, "", 0)}
	d.SetDB(database)
	d.SetOnLeaseHeld(d.RematchInbox)

	_, err = database.SaveInboxSetup(ctx, "rules", "", 0, []inboxrules.Rule{
		{Key: "quiet-a", Action: inboxrules.ActionFold, Origin: "words", Senders: []string{"1:UA"}}})
	require.NoError(t, err)
	id, err := database.CreateInboxItem(db.InboxItem{ChannelID: "1:C1", MessageTS: "1.0", SenderUserID: "1:UA", TriggerType: "mention"})
	require.NoError(t, err)
	result := func() string {
		var action, key string
		require.NoError(t, database.QueryRow(`SELECT rule_action, rule_key FROM inbox_items WHERE id = ?`, id).Scan(&action, &key))
		return action + ":" + key
	}
	// A row the other host wrote under older rules.
	_, err = database.Exec(`UPDATE inbox_items SET rule_action = '', rule_key = '' WHERE id = ?`, id)
	require.NoError(t, err)

	d.RunLeaseHeldStep(ctx)
	assert.Equal(t, "fold:quiet-a", result(), "the step of the hold repairs it")

	// Other rules arrive without a save on this host.
	_, err = database.Exec(`UPDATE inbox_rules SET action = 'top', rule_key = 'top-a'`)
	require.NoError(t, err)
	assert.Equal(t, "fold:quiet-a", result())
	assert.True(t, d.leaseAllows("slack"))
	assert.Equal(t, "top:top-a", result(), "followed at the next gated phase")

	_, err = database.Exec(`DELETE FROM inbox_rules`)
	require.NoError(t, err)
	assert.True(t, d.leaseAllows("digests"))
	assert.Equal(t, ":", result())
}

// TestLeaseHeld_WaiterAsksAgain: the automations' check and a sync slot ask
// at once. The step runs once, and the one that waited for it asks the lease
// again, so a hold lost during the step lets neither of them write.
func TestLeaseHeld_WaiterAsksAgain(t *testing.T) {
	p := newHeldProbe(t, true)
	p.lease.held.Store(true)
	inStep, release := make(chan struct{}), make(chan struct{})
	p.onStep = func() { close(inStep); <-release }

	answers := make(chan bool, 2)
	go func() { answers <- p.d.leaseAllows("slack") }()
	<-inStep
	writer := p.d.AutomationsWriter()
	started := make(chan struct{})
	go func() { close(started); answers <- writer() }()
	<-started
	p.lease.held.Store(false)
	close(release)

	assert.False(t, <-answers)
	assert.False(t, <-answers)
	assert.Equal(t, 1, p.steps)
}

// TestLeaseHeldStep_WaitingMakesTheAnswerOld: a call that waited for another
// goroutine's step says so even when it had nothing to run itself.
func TestLeaseHeldStep_WaitingMakesTheAnswerOld(t *testing.T) {
	p := newHeldProbe(t, true)
	p.lease.held.Store(true)
	p.d.RunLeaseHeldStep(context.Background())
	first, _ := p.d.leaseHeldStep()
	assert.False(t, first, "nothing to run, nobody to wait for")

	p.d.held.mu.Lock()
	ran := make(chan bool, 1)
	go func() { r, _ := p.d.leaseHeldStep(); ran <- r }()
	select {
	case <-ran:
		t.Fatal("it did not wait")
	case <-time.After(50 * time.Millisecond):
	}
	p.d.held.mu.Unlock()
	assert.True(t, <-ran)
}
