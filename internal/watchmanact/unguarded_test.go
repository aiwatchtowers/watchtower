package watchmanact

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/workbenchfolders"
)

// --- starts of an agent nothing guards, through the callers of the start path ---

func unguardedErr(kind string) *workbenchfolders.Refusal {
	return &workbenchfolders.Refusal{Code: workbenchfolders.CodeAgentUnguarded, Agent: kind, Detail: "Watchman can't start sessions of " + kind}
}

// checkAgents is a CheckAgent that refuses kind, with *def the default agent.
func checkAgents(def *string, kind string) func(context.Context, string) error {
	return func(_ context.Context, asked string) error {
		if asked == "" {
			asked = *def
		}
		if asked == kind {
			return unguardedErr(kind)
		}
		return nil
	}
}

// A fix session runs the agent of the item's own session, so that agent is
// the one asked about, not the default.
func TestMerge_FixStartAsksAboutTheItemsAgent(t *testing.T) {
	t.Run("only the default agent is unguarded", func(t *testing.T) {
		e := newFixStartEnv(t)
		def := "acme"
		e.twin.d.CheckAgent = checkAgents(&def, "acme")
		e.run()
		require.Len(t, e.places, 1)
		assert.Equal(t, "claude", e.places[0].Agent)
		assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
		assert.Empty(t, e.driveCardsOf())
	})
	t.Run("only the session's agent is unguarded", func(t *testing.T) {
		e := newFixStartEnv(t)
		def := "codex"
		e.twin.d.CheckAgent = checkAgents(&def, "claude")
		e.run()
		assert.Empty(t, e.places)
		assert.Empty(t, e.gh.madeFor(), "no worktree for a start that is refused")
		assert.Zero(t, e.gh.called("git worktree list --porcelain"))
		assert.Zero(t, e.starts())
		e.wantParked(fixParkPrefix + conflictLine("main") + " (the session did not start: " + unguardedErr("claude").Error() + ")")
	})
}

// The owner takes the merge over while the pass asks about the agent, the
// cap or the spent tries: the item is his (released), never parked or
// superseded, and no card is written.
func TestWatchmanMerge_OffDuringRefusalReleases(t *testing.T) {
	takeOver := func(e *fixStartEnv) {
		live := e.twin.d.LiveForTarget
		e.twin.d.LiveForTarget = func(ctx context.Context, target, except int64) (int64, bool, error) {
			e.autoMerge("off")
			return live(ctx, target, except)
		}
	}
	released := func(t *testing.T, e *fixStartEnv) {
		t.Helper()
		assert.Empty(t, e.driveCardsOf())
		assert.Equal(t, "queued", e.full(e.itemID).State)
		e.advance(ReleaseBackoff)
		e.run()
		e.wantAtGate()
	}
	t.Run("the agent is refused", func(t *testing.T) {
		e := newFixStartEnv(t)
		e.task()
		def := "claude"
		e.twin.d.CheckAgent = checkAgents(&def, "claude")
		takeOver(e)
		e.run()
		released(t, e)
		assert.Empty(t, e.briefs)
	})
	t.Run("the start itself refuses the agent", func(t *testing.T) {
		e := newFixStartEnv(t)
		e.task()
		e.twin.d.StartSessionIn = func(context.Context, StartPlace) (int64, error) {
			e.autoMerge("off")
			return 0, unguardedErr("claude")
		}
		e.run()
		released(t, e)
		assert.Zero(t, e.starts(), "its claim is dropped")
	})
	t.Run("the cap is reached", func(t *testing.T) {
		e := newFixStartEnv(t)
		e.task()
		for range MaxStartsPerDay {
			_, ok, err := e.db.ClaimWatchmanStart(context.Background(),
				db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartDrive, StartedAt: e.now()}, MaxStartsPerDay, e.now().Add(-startWindow))
			e.must(err)
			require.True(t, ok)
		}
		takeOver(e)
		e.run()
		released(t, e)
	})
	t.Run("the tries are spent", func(t *testing.T) {
		e := newFixStartEnv(t)
		e.task()
		for range MaxAttempts {
			_, ok, err := e.db.ClaimWatchmanStart(context.Background(),
				db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartFix, ItemID: e.itemID, StartedAt: e.now()}, MaxStartsPerDay, e.now().Add(-startWindow))
			e.must(err)
			require.True(t, ok)
		}
		takeOver(e)
		e.run()
		released(t, e)
	})
}

type startCard struct {
	outcome, reason string
}

func (e *twinEnv) startCards() (cards []startCard) {
	e.t.Helper()
	rows, err := e.db.Query(`SELECT outcome, park_reason FROM watchman_items WHERE ref_kind = 'start' ORDER BY id`)
	e.must(err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var c startCard
		e.must(rows.Scan(&c.outcome, &c.reason))
		cards = append(cards, c)
	}
	e.must(rows.Err())
	return cards
}

func (e *twinEnv) attempts(id int64) (n int) {
	e.t.Helper()
	e.must(e.db.QueryRow(`SELECT attempts FROM watchman_items WHERE id = ?`, id).Scan(&n))
	return n
}

// The next session of a "Continue" handover stays owed while nothing guards
// the default agent: no try, one card. The first pass after only the default
// agent changed starts it, also in a daemon started meanwhile.
func TestTwin_HandoverStartWaitsForAGuardedAgent(t *testing.T) {
	for name, restart := range map[string]bool{"same daemon": false, "daemon restarted between": true} {
		t.Run(name, func(t *testing.T) {
			e, itemID := continueEnv(t, func() error { return nil })
			def := "acme"
			e.twin.d.CheckAgent = checkAgents(&def, "acme")
			for range MaxAttempts + 2 {
				e.run()
			}
			if restart {
				e.twin = NewTwin(e.twin.d)
				e.run()
			}
			assert.Zero(t, e.startCount())
			assert.Equal(t, pendingStart, e.item(itemID).Error)
			assert.Zero(t, e.attempts(itemID))
			require.Equal(t, []startCard{{"parked", startFailedPrefix + unguardedErr("acme").Error() + defaultAgentHint}}, e.startCards())

			def = "claude"
			e.run()
			assert.Equal(t, 1, e.startCount())
			assert.Empty(t, e.item(itemID).Error)
			assert.Equal(t, "superseded", e.startCards()[0].outcome)
			e.run()
			assert.Equal(t, 1, e.startCount())
		})
	}
}

// The agent changes between the check and the start: the start's own refusal
// puts the claimed step back, its try unspent, also when the card cannot be
// written; an earlier failure's try stays counted.
func TestTwin_HandoverStartRefusedByTheStartItself(t *testing.T) {
	var startErr error = unguardedErr("acme")
	e, itemID := continueEnv(t, func() error { return startErr })
	_, err := e.db.Exec(`CREATE TRIGGER crash BEFORE INSERT ON watchman_items WHEN NEW.ref_kind = 'start' BEGIN SELECT RAISE(ABORT, 'crash'); END`)
	e.must(err)
	e.run()
	assert.Positive(t, e.startCount())
	assert.Equal(t, pendingStart, e.item(itemID).Error)
	assert.Zero(t, e.attempts(itemID))
	assert.Empty(t, e.startCards())
	_, err = e.db.Exec(`DROP TRIGGER crash`)
	e.must(err)
	for range MaxAttempts + 1 {
		e.run()
	}
	assert.Equal(t, pendingStart, e.item(itemID).Error)
	assert.Zero(t, e.attempts(itemID))
	assert.Len(t, e.startCards(), 1)

	startErr = context.DeadlineExceeded
	e.run()
	assert.Equal(t, 1, e.attempts(itemID))
	startErr = unguardedErr("acme")
	e.run()
	assert.Equal(t, 1, e.attempts(itemID))
}

// Take back ends the owed start and its card.
func TestTwin_HandoverRefusalCardEndsWithTheStart(t *testing.T) {
	e, itemID := continueEnv(t, func() error { return nil })
	def := "acme"
	e.twin.d.CheckAgent = checkAgents(&def, "acme")
	e.run()
	require.Len(t, e.startCards(), 1)
	e.finishSession()
	e.prune()
	e.disarm()
	e.run()
	assert.Zero(t, e.startCount())
	assert.Equal(t, startTakenBack, e.item(itemID).Error)
	assert.Equal(t, "superseded", e.startCards()[0].outcome)
}

// A stall restart whose replacement is refused by the start itself while the
// refusal cannot be settled: with the claim deleted on its own the owed
// restart is asked again and told as refused; a claim left behind reads, as
// for any start the daemon died in, as one that may have started.
func TestStall_RefusedReplacementNotSettled(t *testing.T) {
	for _, stuck := range []bool{false, true} {
		e := newRestartEnv(t)
		e.twin.d.StartSessionIn = func(context.Context, StartPlace) (int64, error) { return 0, unguardedErr("claude") }
		_, err := e.db.Exec(`CREATE TRIGGER crash BEFORE INSERT ON watchman_items BEGIN SELECT RAISE(ABORT, 'crash'); END`)
		e.must(err)
		if stuck {
			_, err = e.db.Exec(`CREATE TRIGGER crash2 BEFORE DELETE ON watchman_starts BEGIN SELECT RAISE(ABORT, 'crash'); END`)
			e.must(err)
		}
		at := e.decide(e.stalledAfterThreePings())
		_, err = e.db.Exec(`DROP TRIGGER crash`)
		e.must(err)
		if stuck {
			require.Equal(t, 1, e.startRows())
			_, err = e.db.Exec(`DROP TRIGGER crash2`)
			e.must(err)
			e.check(at.Add(time.Second))
			require.Equal(t, "The agent stalled and the restart failed: "+unconfirmedStart, e.parkedReason())
			continue
		}
		require.Zero(t, e.startRows())
		e.check(at.Add(time.Second))
		require.Equal(t, 1, e.capCards(), "the start-failure card")
		require.Equal(t, "The agent stalled and the restart failed: it was not started", e.parkedReason())
	}
}
