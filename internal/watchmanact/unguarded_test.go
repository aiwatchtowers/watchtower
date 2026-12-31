package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/asks"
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
	for _, def := range []string{"acme", "agy"} {
		t.Run("only the default agent is unguarded: "+def, func(t *testing.T) {
			e := newFixStartEnv(t)
			e.twin.d.CheckAgent = checkAgents(&def, def)
			e.run()
			require.Len(t, e.places, 1)
			assert.Equal(t, "claude", e.places[0].Agent)
			assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
			assert.Empty(t, e.driveCardsOf())
		})
	}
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
		e.twin.d.LiveForTarget = func(ctx context.Context, target, except int64) ([]int64, error) {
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

// owedStart is a handover whose next session was refused once: owed, with its
// card. *def is the default agent.
func owedStart(t *testing.T) (e *twinEnv, itemID int64, def *string) {
	t.Helper()
	e, itemID = continueEnv(t, func() error { return nil })
	def = new(string)
	*def = "acme"
	e.twin.d.CheckAgent = checkAgents(def, "acme")
	e.run()
	require.Equal(t, pendingStart, e.item(itemID).Error)
	require.Len(t, e.startCards(), 1)
	require.True(t, e.busy())
	return e, itemID, def
}

func (e *twinEnv) busy() bool {
	e.t.Helper()
	busy, err := e.db.WatchmanLeafBusy(context.Background(), e.target)
	if errors.Is(err, sql.ErrNoRows) {
		return false // the target is gone
	}
	e.must(err)
	return busy
}

// waits reports whether the item is under Waiting for you.
func (e *twinEnv) waits(id int64) (yes bool) {
	e.t.Helper()
	e.must(e.db.QueryRow(`SELECT `+db.WatchmanWaitingClause+` FROM watchman_items WHERE id = ?`, id).Scan(&yes))
	return yes
}

func (e *twinEnv) exec(q string, args ...any) {
	e.t.Helper()
	_, err := e.db.Exec(q, args...)
	e.must(err)
}

// ownerSession is a session the owner starts on target, created after d.
func (e *twinEnv) ownerSession(target int64, d time.Duration, set string) int64 {
	e.t.Helper()
	at := time.Now().Add(d)
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id, created_at)
		VALUES (?, 'claude', 'mine', '/tmp/acme', 'uuid-owner', ?, ?)`, e.wb, target, at.UTC().Format(time.RFC3339))
	e.must(err)
	id, _ := res.LastInsertId()
	if set != "" {
		e.exec(`UPDATE terminal_sessions SET `+set+` WHERE id = ?`, id)
	}
	return id
}

const (
	stateNow  = "agent_state = 'waiting', agent_state_at = '2099-01-01T00:00:00.000000Z'"
	failedNow = stateNow + ", agent_failed_at = '2099-01-01T00:00:00.000000Z'"
)

// What the owner did ends a refused start with a reason on the item: a later
// switch of the default agent starts nothing, the target is free and the card
// is closed. Also when the daemon was restarted before he acted.
func TestTwin_OwedStartEndsWithItsReason(t *testing.T) {
	for name, c := range map[string]struct {
		act  func(e *twinEnv)
		want db.WatchmanStartOver
	}{
		"his session is starting": {func(e *twinEnv) { e.ownerSession(e.target, 0, "") }, db.WatchmanOverOtherSession},
		"his session is live":     {func(e *twinEnv) { e.ownerSession(e.target, 0, stateNow) }, db.WatchmanOverOtherSession},
		"his session finished": {func(e *twinEnv) {
			e.ownerSession(e.target, 0, stateNow+", finished_at = '2099-01-01T00:00:00.000000Z'")
		}, db.WatchmanOverOtherSession},
		"his session failed after it worked": {func(e *twinEnv) {
			e.ownerSession(e.target, 0, failedNow+", agent_cwd = '/tmp/acme'")
		}, db.WatchmanOverOtherSession},
		"card marked done": {func(e *twinEnv) {
			e.exec(`UPDATE watchman_items SET owner_done_at = '2099-01-01T00:00:00Z' WHERE ref_kind = 'start'`)
		}, db.WatchmanOverCardClosed},
		"card marked done, then superseded": {func(e *twinEnv) {
			e.exec(`UPDATE watchman_items SET owner_done_at = '2099-01-01T00:00:00Z', outcome = 'superseded' WHERE ref_kind = 'start'`)
		}, db.WatchmanOverCardClosed},
		"card marked done, then the target": {func(e *twinEnv) {
			e.exec(`UPDATE watchman_items SET owner_done_at = '2099-01-01T00:00:00Z' WHERE ref_kind = 'start'`)
			e.exec(`UPDATE targets SET status = 'done' WHERE id = ?`, e.target)
		}, db.WatchmanOverCardClosed},
		"card marked done, then the ask deleted": {func(e *twinEnv) {
			e.exec(`UPDATE watchman_items SET owner_done_at = '2099-01-01T00:00:00Z' WHERE ref_kind = 'start'`)
			e.exec(`DELETE FROM owner_asks`)
		}, db.WatchmanOverCardClosed},
		"target done":      {func(e *twinEnv) { e.exec(`UPDATE targets SET status = 'done' WHERE id = ?`, e.target) }, db.WatchmanOverTargetClosed},
		"target dismissed": {func(e *twinEnv) { e.exec(`UPDATE targets SET status = 'dismissed' WHERE id = ?`, e.target) }, db.WatchmanOverTargetClosed},
		"target deleted":   {func(e *twinEnv) { e.exec(`DELETE FROM targets WHERE id = ?`, e.target) }, db.WatchmanOverTargetGone},
		"target moved to another workbench": {func(e *twinEnv) {
			other, err := e.db.CreateWorkbench("other", e.t.TempDir())
			e.must(err)
			e.exec(`UPDATE targets SET project_id = ? WHERE id = ?`, other, e.target)
		}, db.WatchmanOverTargetGone},
		"Watchman's fix session, its claim not linked yet": {func(e *twinEnv) {
			e.exec(`INSERT INTO watchman_starts (target_id, cause, started_at) VALUES (?, 'fix', '2099-01-01T00:00:00Z')`, e.target)
			e.ownerSession(e.target, 0, "")
		}, db.WatchmanOverOtherSession},
	} {
		for _, restart := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", after a restart"}[restart], func(t *testing.T) {
				e, itemID, def := owedStart(t)
				if restart {
					e.twin = NewTwin(e.twin.d)
				}
				c.act(e)
				*def = "claude"
				e.run()
				e.run()
				assert.Zero(t, e.startCount())
				assert.False(t, e.busy())
				assert.Equal(t, string(c.want), e.item(itemID).Error)
				assert.Equal(t, "superseded", e.startCards()[0].outcome)
				assert.Equal(t, c.want != db.WatchmanOverCardClosed, e.waits(itemID), "waits for the owner")
			})
		}
	}
}

// The end does not wait for the switch: the default agent is still refused,
// and the target is free for the drive with the card closed.
func TestTwin_OwedStartEndsWithoutASwitch(t *testing.T) {
	e, itemID, _ := owedStart(t)
	e.ownerSession(e.target, 0, "")
	e.run()
	assert.False(t, e.busy())
	assert.Equal(t, string(db.WatchmanOverOtherSession), e.item(itemID).Error)
	require.Len(t, e.startCards(), 1)
	assert.Equal(t, "superseded", e.startCards()[0].outcome)
}

// subSession is a live session on a sub-target of the handover's target.
func (e *twinEnv) subSession(set string) int64 {
	child := db.SeedTestWorkbenchTarget(e.t, e.db, e.wb, sql.NullInt64{Int64: e.target, Valid: true}, "part")
	return e.ownerSession(child, 0, set)
}

// What is not an owner's start on the target itself leaves the start owed,
// and the pass after the switch makes it, beside that session when it is
// live: it was there before the
// handover, is being deleted, is a plain shell, never launched, is the
// handover's own, or is on another target, a sub-target included.
func TestTwin_OwedStartOutlivesOtherSessions(t *testing.T) {
	for name, act := range map[string]func(e *twinEnv){
		"older":                     func(e *twinEnv) { e.ownerSession(e.target, -time.Hour, stateNow) },
		"being deleted":             func(e *twinEnv) { e.ownerSession(e.target, 0, "delete_requested_at = '2099-01-01T00:00:00Z'") },
		"shell":                     func(e *twinEnv) { e.ownerSession(e.target, 0, "kind = 'shell'") },
		"its launch failed":         func(e *twinEnv) { e.ownerSession(e.target, 0, failedNow) },
		"on a sub-target":           func(e *twinEnv) { e.subSession(stateNow) },
		"on a sub-target, no agent": func(e *twinEnv) { e.subSession("kind = 'codex'") },
		"on a sub-target, Watchman's fix": func(e *twinEnv) {
			e.exec(`INSERT INTO watchman_starts (target_id, cause, session_id, started_at, ok)
				SELECT target_id, 'fix', id, created_at, 1 FROM terminal_sessions WHERE id = ?`, e.subSession(stateNow))
		},
		"another target's": func(e *twinEnv) {
			e.ownerSession(db.SeedTestWorkbenchTarget(e.t, e.db, e.wb, sql.NullInt64{}, "x"), 0, stateNow)
		},
		"its own, restarted": func(e *twinEnv) {
			e.exec(`UPDATE terminal_sessions SET created_at = '2099-01-01T00:00:00Z' WHERE id = ?`, e.session)
		},
		"its own, row erased": func(e *twinEnv) { e.exec(`DELETE FROM terminal_sessions WHERE id = ?`, e.session) },
	} {
		t.Run(name, func(t *testing.T) {
			e, itemID, def := owedStart(t)
			act(e)
			e.twin.d.LiveForTarget = func(context.Context, int64, int64) ([]int64, error) { return []int64{9}, nil }
			e.twin.d.Live = func(context.Context, int64) (askanswer.LiveRun, bool, error) { return askanswer.LiveRun{}, true, nil }
			e.run()
			assert.True(t, e.busy(), "still owed before the switch")
			*def = "claude"
			e.run()
			assert.Equal(t, 1, e.startCount())
			assert.Empty(t, e.item(itemID).Error)
		})
	}
}

// A handover whose agent was guarded all along knows none of this: beside a
// live session on the target or under it, on a closed target, also on the
// retry after a start that failed, it starts.
func TestTwin_GuardedStartIsNeverHeldBack(t *testing.T) {
	for name, act := range map[string]func(e *twinEnv){
		"session on a sub-target": func(e *twinEnv) { e.subSession(stateNow) },
		"session on the target":   func(e *twinEnv) { e.ownerSession(e.target, 0, stateNow) },
		"target closed":           func(e *twinEnv) { e.exec(`UPDATE targets SET status = 'done' WHERE id = ?`, e.target) },
	} {
		for _, retry := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", after a failed start"}[retry], func(t *testing.T) {
				var err error
				if retry {
					err = errors.New("host busy")
				}
				e, itemID := continueEnv(t, func() error { return err })
				def := "claude"
				e.twin.d.CheckAgent = checkAgents(&def, "acme")
				e.twin.d.LiveForTarget = func(context.Context, int64, int64) ([]int64, error) { return []int64{9}, nil }
				e.twin.d.Live = func(context.Context, int64) (askanswer.LiveRun, bool, error) { return askanswer.LiveRun{}, true, nil }
				starts := 1
				if retry {
					e.run()
					require.Equal(t, pendingStart, e.item(itemID).Error)
					starts, err = 2, nil
				}
				act(e)
				e.run()
				assert.Equal(t, starts, e.startCount())
				assert.Empty(t, e.item(itemID).Error)
			})
		}
	}
}

// The owner acts between the checks and the claim: he wins. After the claim
// the start wins: it goes on beside his session.
func TestTwin_OwedStartAgainstTheOwnersStart(t *testing.T) {
	t.Run("before the claim", func(t *testing.T) {
		e, itemID, def := owedStart(t)
		*def = "claude"
		beforeStartClaim = func() { e.ownerSession(e.target, 0, "") }
		t.Cleanup(func() { beforeStartClaim = func() {} })
		e.run()
		assert.Zero(t, e.startCount())
		assert.Zero(t, e.attempts(itemID))
		assert.False(t, e.busy())
		assert.Equal(t, string(db.WatchmanOverOtherSession), e.item(itemID).Error)
	})
	t.Run("after the claim", func(t *testing.T) {
		e, itemID, def := owedStart(t)
		*def = "claude"
		start := e.twin.d.StartSession
		e.twin.d.StartSession = func(ctx context.Context, wb, target int64, brief string) (int64, error) {
			e.ownerSession(e.target, 0, "")
			return start(ctx, wb, target, brief)
		}
		e.run()
		assert.Equal(t, 1, e.startCount())
		assert.Empty(t, e.item(itemID).Error)
	})
}

// The end of a start is one transaction: when its card cannot be closed the
// start stays owed, nothing is started, and the next pass ends both.
func TestTwin_OwedStartEndHalfWay(t *testing.T) {
	e, itemID, def := owedStart(t)
	e.ownerSession(e.target, 0, "")
	*def = "claude"
	e.exec(`CREATE TRIGGER crash BEFORE UPDATE ON watchman_items WHEN OLD.ref_kind = 'start' BEGIN SELECT RAISE(ABORT, 'crash'); END`)
	e.run()
	assert.Zero(t, e.startCount())
	assert.Equal(t, pendingStart, e.item(itemID).Error)
	e.exec(`DROP TRIGGER crash`)
	e.run()
	assert.Zero(t, e.startCount())
	assert.False(t, e.busy())
	assert.Equal(t, "superseded", e.startCards()[0].outcome)
}

// Taken back and handed over again before any pass saw it: the start is
// owed as before. Once a pass saw the take back it is over for good.
func TestTwin_OwedStartTakenBackAndHandedOver(t *testing.T) {
	for name, seen := range map[string]bool{"unseen": false, "seen": true} {
		t.Run(name, func(t *testing.T) {
			e, itemID, def := owedStart(t)
			e.disarm()
			if seen {
				e.run()
				assert.Equal(t, startTakenBack, e.item(itemID).Error)
			}
			e.arm()
			*def = "claude"
			e.run()
			e.run()
			assert.Equal(t, map[bool]int{false: 1, true: 0}[seen], e.startCount())
		})
	}
}

// The deletion of what the start came from: the handover's text ends it, the
// workbench takes the row with it.
func TestTwin_OwedStartWithoutItsHandover(t *testing.T) {
	t.Run("ask", func(t *testing.T) {
		e, itemID, def := owedStart(t)
		e.exec(`DELETE FROM owner_asks`)
		*def = "claude"
		e.run()
		assert.Zero(t, e.startCount())
		assert.Equal(t, string(db.WatchmanOverHandoverGone), e.item(itemID).Error)
		assert.False(t, e.busy())
		assert.Equal(t, "superseded", e.startCards()[0].outcome)
	})
	t.Run("ask, never refused", func(t *testing.T) {
		e, itemID := continueEnv(t, func() error { return errors.New("host busy") })
		def := "claude"
		e.twin.d.CheckAgent = checkAgents(&def, "acme")
		e.run()
		require.Equal(t, pendingStart, e.item(itemID).Error)
		require.True(t, e.busy())
		e.exec(`DELETE FROM owner_asks`)
		e.run()
		assert.Equal(t, 1, e.startCount())
		assert.Equal(t, string(db.WatchmanOverHandoverGone), e.item(itemID).Error)
		assert.False(t, e.busy())
	})
	t.Run("ask, never refused, before the claim", func(t *testing.T) {
		e, itemID := continueEnv(t, func() error { return nil })
		beforeStartClaim = func() { e.exec(`DELETE FROM owner_asks`) }
		t.Cleanup(func() { beforeStartClaim = func() {} })
		e.run()
		assert.Zero(t, e.startCount())
		assert.Zero(t, e.attempts(itemID))
		assert.Equal(t, string(db.WatchmanOverHandoverGone), e.item(itemID).Error)
	})
	t.Run("workbench", func(t *testing.T) {
		e, _, def := owedStart(t)
		e.exec(`DELETE FROM projects WHERE id = ?`, e.wb)
		*def = "claude"
		e.run()
		assert.Zero(t, e.startCount())
		assert.Empty(t, e.startCards())
		assert.False(t, e.busy())
	})
}

// Two owed handovers on one target: the older starts, and its session ends
// the newer.
func TestTwin_SecondOwedHandoverOnTheTarget(t *testing.T) {
	e, first, def := owedStart(t)
	_, second := e.fileAsk(asks.KindQuestion, "Left: the JSON import", oneQuestion, "handover")
	e.run()
	require.Equal(t, pendingStart, e.item(second).Error)
	e.twin.d.StartSession = func(_ context.Context, wb, target int64, brief string) (int64, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.started = append(e.started, startCall{wb, target, brief})
		return e.ownerSession(e.target, 0, ""), nil
	}
	*def = "claude"
	e.run()
	e.run()
	require.Equal(t, 1, e.startCount())
	assert.Contains(t, e.started[0].brief, "CSV")
	assert.Empty(t, e.item(first).Error)
	assert.Equal(t, string(db.WatchmanOverOtherSession), e.item(second).Error)
	assert.True(t, e.waits(second))
	assert.False(t, e.busy())
	for _, c := range e.startCards() {
		assert.Equal(t, "superseded", c.outcome)
	}
}

// A pass that read the start as owed and was refused after another pass had
// made it writes no card.
func TestTwin_StaleRefusalWritesNoCard(t *testing.T) {
	for name, now := range map[string]string{"started": "", "being started": startingMark} {
		t.Run(name, func(t *testing.T) {
			e, itemID := continueEnv(t, func() error { return nil })
			e.twin.d.CheckAgent = func(ctx context.Context, _ string) error {
				e.exec(`UPDATE watchman_items SET error = ? WHERE id = ?`, now, itemID)
				return unguardedErr("acme")
			}
			e.run()
			assert.Empty(t, e.startCards())
			assert.Equal(t, now, e.item(itemID).Error)
		})
	}
}

// The first refusal of a start the owner made needless between the pass's
// reads and the card: no card, the start ends with its reason. The same when
// the start itself refuses, after the claim.
func TestTwin_RefusalOfAnOverStartWritesNoCard(t *testing.T) {
	for _, claimed := range []bool{false, true} {
		t.Run(map[bool]string{false: "by the check", true: "by the start"}[claimed], func(t *testing.T) {
			e, itemID := continueEnv(t, func() error { return nil })
			refuse := func() error {
				e.exec(`UPDATE targets SET status = 'done' WHERE id = ?`, e.target)
				return unguardedErr("acme")
			}
			if claimed {
				e.twin.d.StartSession = func(context.Context, int64, int64, string) (int64, error) { return 0, refuse() }
			} else {
				e.twin.d.CheckAgent = func(context.Context, string) error { return refuse() }
			}
			e.run()
			assert.Empty(t, e.startCards())
			assert.Equal(t, string(db.WatchmanOverTargetClosed), e.item(itemID).Error)
			assert.False(t, e.busy())
		})
	}
}

// finalItem replaces the round's item by the umbrella's final one, which has
// no session.
func (e *fixStartEnv) finalItem() {
	e.t.Helper()
	e.exec(`UPDATE targets SET branch = 'feature/x' WHERE id = ?`, e.target)
	child := db.SeedTestWorkbenchTarget(e.t, e.db, e.wb, sql.NullInt64{Int64: e.target, Valid: true}, "done one")
	e.exec(`UPDATE targets SET status = 'done' WHERE id = ?`, child)
	e.exec(`UPDATE watchman_items SET state = 'done', outcome = 'superseded' WHERE id = ?`, e.itemID)
	e.must(e.db.WithTx(func(tx *sql.Tx) (err error) {
		e.itemID, _, err = db.QueueWatchmanMergeTx(tx, db.WatchmanItem{WorkbenchID: e.wb, TargetID: e.target,
			RefKind: "target", RefID: e.target, ApprovedHead: "h1", CreatedAt: e.now()})
		return err
	}))
	e.exec(`UPDATE watchman_items SET round_id = ? WHERE id = ?`, e.round, e.itemID)
	e.advance(mergeGrace)
}

func (e *fixStartEnv) refuse() (def *string) {
	def = new(string)
	*def = "acme"
	e.twin.d.CheckAgent = checkAgents(def, "acme")
	return def
}

var refusedFix = []startCard{{"parked", startFailedPrefix + unguardedErr("acme").Error() + defaultAgentHint}}

// A fix that runs the default agent (its session's kind is not known, or an
// umbrella's final item has no session) waits for another default agent with
// one card, past the 6 h deadline and a restart too, and the pass after the
// switch starts it.
func TestMerge_DefaultAgentFixWaitsForAGuardedAgent(t *testing.T) {
	for name, set := range map[string]func(e *fixStartEnv){
		"unknown kind": func(e *fixStartEnv) {
			e.exec(`UPDATE terminal_sessions SET kind = 'gone-agent' WHERE id = ?`, e.session)
		},
		"final item": func(e *fixStartEnv) { e.finalItem() },
	} {
		t.Run(name, func(t *testing.T) {
			e := newFixStartEnv(t)
			set(e)
			def := e.refuse()
			for range MaxAttempts + 1 {
				e.run()
				e.advance(StartRetryAfter)
			}
			e.twin = NewTwin(e.twin.d)
			e.advance(fixWaitMax)
			e.run()
			assert.Equal(t, "queued", e.full(e.itemID).State)
			assert.Equal(t, refusedFix, e.startCards())
			assert.Empty(t, e.places)
			assert.Empty(t, e.gh.madeFor())
			assert.Zero(t, e.starts())

			*def = "claude"
			e.advance(StartRetryAfter)
			e.run()
			require.Len(t, e.places, 1)
			assert.Empty(t, e.places[0].Agent)
			assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
			assert.Equal(t, "superseded", e.startCards()[0].outcome)
			e.advance(mergeDefer)
			e.run()
			assert.Len(t, e.places, 1)
		})
	}
}

// The start itself refuses the default agent on a retry, past the check: the
// item goes on waiting, past the deadline of that wait too.
func TestMerge_DefaultAgentFixRefusedOnRetry(t *testing.T) {
	e := newFixStartEnv(t)
	e.exec(`UPDATE terminal_sessions SET kind = 'gone-agent' WHERE id = ?`, e.session)
	e.startErr = context.DeadlineExceeded
	e.run()
	require.Equal(t, "waiting_fix", e.full(e.itemID).State)
	e.startErr = unguardedErr("acme")
	e.advance(StartRetryAfter)
	e.run()
	require.Equal(t, refusedFix, e.startCards())
	require.Equal(t, 1, e.starts(), "the refused claim is dropped")
	e.advance(fixWaitMax)
	e.run()
	require.Equal(t, "waiting_fix", e.full(e.itemID).State)
	e.startErr = nil
	e.advance(StartRetryAfter)
	e.run()
	assert.Equal(t, "superseded", e.startCards()[0].outcome)
	assert.Len(t, e.live, 1)
}

// The session's row is deleted while the pass runs: the fix is deferred, not
// parked by the refusal; the next pass parks the item for the deletion, as
// any round's item, and closes the card.
func TestMerge_DefaultAgentFixOfADeletedSession(t *testing.T) {
	e := newFixStartEnv(t)
	e.refuse()
	e.gh.onList = func() { e.exec(`DELETE FROM terminal_sessions WHERE id = ?`, e.session) }
	e.run()
	assert.Equal(t, "queued", e.full(e.itemID).State)
	assert.Equal(t, refusedFix, e.startCards())
	e.advance(StartRetryAfter)
	e.run()
	e.wantParked(reasonSessionDeleted)
	e.run()
	assert.Equal(t, "superseded", e.startCards()[0].outcome)
	assert.Empty(t, e.places)
}

// What ends a deferred fix closes its card and starts nothing after the
// switch.
func TestMerge_DeferredFixEndsWithItsReason(t *testing.T) {
	for name, c := range map[string]struct {
		act         func(e *fixStartEnv)
		state, card string
	}{
		"PR closed":     {func(e *fixStartEnv) { e.prState("CLOSED") }, "done", "superseded"},
		"PR merged":     {func(e *fixStartEnv) { e.prState("MERGED") }, "done", "superseded"},
		"taken back":    {func(e *fixStartEnv) { e.exec(`DELETE FROM watchman_arming`) }, "queued", "superseded"},
		"conflict over": {func(e *fixStartEnv) { e.set(func(f *fakeGH) { f.pr.Mergeable = "MERGEABLE" }) }, "done", "superseded"},
		"card closed, 6 h over": {func(e *fixStartEnv) {
			e.exec(`UPDATE watchman_items SET owner_done_at = '2099-01-01T00:00:00Z' WHERE ref_kind = 'start'`)
			e.advance(fixWaitMax)
		}, "done", "parked"}, // his own mark closed it
	} {
		t.Run(name, func(t *testing.T) {
			e := newFixStartEnv(t)
			e.exec(`UPDATE terminal_sessions SET kind = 'gone-agent' WHERE id = ?`, e.session)
			def := e.refuse()
			e.run()
			require.Len(t, e.startCards(), 1)
			c.act(e)
			*def = "claude"
			for range 3 {
				e.advance(StartRetryAfter)
				e.run()
			}
			assert.Equal(t, c.state, e.full(e.itemID).State)
			assert.Equal(t, c.card, e.startCards()[0].outcome)
			assert.Empty(t, e.places)
		})
	}
}

// The switch ends the wait for it, whatever blocks the fix next: the card is
// closed at once and 6 h later the item parks with the real reason. Also
// when the daemon restarts in between.
func TestMerge_SwitchedFixHasItsDeadline(t *testing.T) {
	for name, c := range map[string]struct {
		block func(e *fixStartEnv)
		want  string
	}{
		"no worktree": {func(e *fixStartEnv) { e.gh.makeErr = errors.New("disk full") },
			fixParkPrefix + placeCardPrefix + "task/export: making a worktree on task/export: disk full"},
		"three other live sessions": {func(e *fixStartEnv) { e.fillLive() }, fixParkPrefix + conflictLine("main")},
		"final item, no worktree": {func(e *fixStartEnv) { e.gh.makeErr = errors.New("disk full") },
			fixParkPrefix + placeCardPrefix + "feature/x: making a worktree on feature/x: disk full"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newFixStartEnv(t)
			e.exec(`UPDATE terminal_sessions SET kind = 'gone-agent' WHERE id = ?`, e.session)
			if strings.HasPrefix(name, "final item") {
				e.finalItem()
			}
			def := e.refuse()
			e.run()
			e.advance(2 * fixWaitMax)
			e.run()
			require.Equal(t, refusedFix, e.startCards())

			*def = "claude"
			c.block(e)
			e.advance(StartRetryAfter)
			e.run()
			assert.Equal(t, "queued", e.full(e.itemID).State)
			assert.Equal(t, "superseded", e.startCards()[0].outcome)
			e.twin = NewTwin(e.twin.d)
			e.advance(fixWaitMax - time.Minute)
			e.run()
			assert.Equal(t, "queued", e.full(e.itemID).State)
			e.advance(StartRetryAfter)
			e.run()
			e.wantParked(c.want)
			assert.Len(t, e.startCards(), 1)
			assert.Empty(t, e.places)
		})
	}
}

// A retry that starts a session gives the fix its own 6 h, no fix request
// counted: after a refusal and the switch, and without any refusal.
func TestMerge_RetriedFixStartHasItsOwnWait(t *testing.T) {
	for _, refused := range []bool{true, false} {
		t.Run(map[bool]string{true: "refused, switched", false: "never refused"}[refused], func(t *testing.T) {
			e := newFixStartEnv(t)
			e.exec(`UPDATE terminal_sessions SET kind = 'gone-agent' WHERE id = ?`, e.session)
			e.startErr = context.DeadlineExceeded
			e.run()
			require.Equal(t, "waiting_fix", e.full(e.itemID).State)
			if refused {
				def := e.refuse()
				e.advance(StartRetryAfter)
				e.run()
				require.Equal(t, refusedFix, e.startCards())
				e.advance(fixWaitMax)
				*def = "claude"
			} else {
				e.advance(fixWaitMax - time.Minute)
			}
			e.startErr = nil
			e.run()
			require.Len(t, e.live, 1)
			for _, d := range []time.Duration{StartRetryAfter, fixWaitMax - 2*StartRetryAfter} {
				e.advance(d)
				e.twin = NewTwin(e.twin.d)
				e.run()
				assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
			}
			assert.Equal(t, 1, e.full(e.itemID).FixRequests)
			e.advance(2 * StartRetryAfter)
			e.run()
			e.wantParked(fixParkPrefix + conflictLine("main"))
			assert.Len(t, e.live, 1)
		})
	}
}

// A card the owner marked done stays so over a take back: the same refusal
// after he handed the target over again is not told twice.
func TestMerge_ClosedFixCardOutlivesATakeBack(t *testing.T) {
	e := newFixStartEnv(t)
	e.exec(`UPDATE terminal_sessions SET kind = 'gone-agent' WHERE id = ?`, e.session)
	e.refuse()
	e.run()
	e.exec(`UPDATE watchman_items SET owner_done_at = '2099-01-01T00:00:00Z' WHERE ref_kind = 'start'`)
	e.exec(`DELETE FROM watchman_arming`)
	e.advance(StartRetryAfter)
	e.run()
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: e.now(), ArmedBy: "cli"}))
	e.advance(StartRetryAfter)
	e.run()
	assert.Equal(t, "queued", e.full(e.itemID).State)
	assert.Equal(t, refusedFix, e.startCards())
}

// A card the owner marked done speaks of that request only. The same final
// item queued again for a new head, or an item he took over and gave back, is
// a new one: refused again it has a new card, and the deadline waits for him.
func TestMerge_ClosedFixCardIsOfItsCycle(t *testing.T) {
	for name, next := range map[string]func(e *fixStartEnv){
		"final item, new head": func(e *fixStartEnv) {
			e.advance(fixWaitMax)
			e.run()
			require.Equal(e.t, "done", e.full(e.itemID).State)
			id, res, err := e.db.QueueWatchmanFinalMerge(context.Background(), db.WatchmanItem{WorkbenchID: e.wb, TargetID: e.target, ApprovedHead: "h1"},
				e.now(), func(db.WatchmanItem) bool { return true })
			e.must(err)
			require.Equal(e.t, db.WatchmanFinalQueued, res)
			require.Equal(e.t, e.itemID, id)
			e.exec(`UPDATE watchman_items SET round_id = ? WHERE id = ?`, e.round, id)
			e.advance(mergeGrace)
		},
		"given back by the owner": func(e *fixStartEnv) {
			e.autoMerge("off")
			e.advance(StartRetryAfter)
			e.run()
			e.wantAtGate()
			e.autoMerge("all")
			e.advance(StartRetryAfter)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newFixStartEnv(t)
			if strings.HasPrefix(name, "final item") {
				e.finalItem()
			} else {
				e.task()
				e.exec(`UPDATE terminal_sessions SET kind = 'gone-agent' WHERE id = ?`, e.session)
			}
			e.refuse()
			e.run()
			e.exec(`UPDATE watchman_items SET owner_done_at = '2099-01-01T00:00:00Z' WHERE ref_kind = 'start'`)
			next(e)
			e.run()
			require.Equal(t, []startCard{{"superseded", refusedFix[0].reason}, refusedFix[0]}, e.startCards())
			e.advance(2 * fixWaitMax)
			e.run()
			assert.Equal(t, "queued", e.full(e.itemID).State)
			assert.Len(t, e.startCards(), 2)
		})
	}
}

// The owner marks the card done while the pass checks the switched agent: his
// mark stays and the deadline is not restarted.
func TestMerge_CardClosedDuringTheSwitchCheck(t *testing.T) {
	e := newFixStartEnv(t)
	e.exec(`UPDATE terminal_sessions SET kind = 'gone-agent' WHERE id = ?`, e.session)
	e.refuse()
	e.run()
	asked := e.full(e.itemID).FixRequestedAt
	e.gh.makeErr = errors.New("disk full")
	e.twin.d.CheckAgent = func(context.Context, string) error {
		e.exec(`UPDATE watchman_items SET owner_done_at = '2099-01-01T00:00:00Z' WHERE ref_kind = 'start'`)
		return nil
	}
	e.advance(StartRetryAfter)
	e.run()
	assert.Equal(t, asked, e.full(e.itemID).FixRequestedAt)
	assert.Equal(t, refusedFix, e.startCards())
}

// The same past the deadline: that very pass ends the wait.
func TestMerge_CardClosedDuringTheCheckPastTheDeadline(t *testing.T) {
	e := newFixStartEnv(t)
	e.exec(`UPDATE terminal_sessions SET kind = 'gone-agent' WHERE id = ?`, e.session)
	e.refuse()
	e.run()
	e.twin.d.CheckAgent = func(context.Context, string) error {
		e.exec(`UPDATE watchman_items SET owner_done_at = '2099-01-01T00:00:00Z' WHERE ref_kind = 'start'`)
		return nil
	}
	e.advance(fixWaitMax)
	e.run()
	e.wantParked(fixParkPrefix + conflictLine("main"))
	assert.Empty(t, e.places)
}

// Left to the owner, the merge needs no session: the card is closed while the
// item waits at his gate.
func TestWatchmanMerge_OffClosesTheDeferredFixCard(t *testing.T) {
	e := newFixStartEnv(t)
	e.task()
	e.exec(`UPDATE terminal_sessions SET kind = 'gone-agent' WHERE id = ?`, e.session)
	e.refuse()
	e.run()
	require.Len(t, e.startCards(), 1)
	e.autoMerge("off")
	e.advance(StartRetryAfter)
	e.run()
	e.wantAtGate()
	e.run()
	assert.Equal(t, "superseded", e.startCards()[0].outcome)
	assert.Empty(t, e.places)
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
