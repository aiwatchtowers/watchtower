package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/llmusage"
	"watchtower/internal/ownerlines"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanblock"
)

const (
	unreadText  = "could not read what the owner wrote in this session; try again in a minute"
	writingText = "the owner is writing in this session; try again in a minute"
)

// guardLinesEnv is linesEnv for the calls the guard stopped.
func guardLinesEnv(t *testing.T, test func(t *testing.T, e *guardEnv, l *typedLines)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		e, l := &guardEnv{twinEnv: newTwinEnv(t)}, &typedLines{}
		e.now = time.Now()
		e.twin.d.OwnerLines = ownerlines.New(e.db, l, nil, time.Now)
		e.decideFn = guardSays(PermissionAllow, "a read of the build log")
		time.Sleep(time.Second)
		test(t, e, l)
	})
}

func (e *guardEnv) clockIsReal() { e.pass(time.Since(e.clock())) }

// recheck runs the same call again, as the guard hook does when neither a pass
// nor a refusal stands.
func (e *guardEnv) recheck(key, command string) (db.GuardState, int64) {
	e.t.Helper()
	e.clockIsReal()
	state, err := e.db.TakeGuardPass(e.session, []string{key}, db.GuardByWatchman, e.clock())
	e.must(err)
	if state.Passed || state.Refused != "" || state.Open != 0 {
		return state, 0
	}
	return state, stopCall(e.t, e.db, e.wb, e.session, key, GuardCheckedCall{Tool: "Bash", Cwd: "/tmp/acme", Word: "push", Call: command}, e.clock())
}

// failReads fails the first n reads.
func failReads(n int) func(int) error {
	return func(i int) error {
		if i <= n {
			return errors.New("disk")
		}
		return nil
	}
}

// writesDuring is a model beside whose first n answers the owner writes a line.
func (e *twinEnv) writesDuring(l *typedLines, n int, dec watchman.Decision) {
	calls := 0
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		if calls++; calls <= n {
			time.Sleep(time.Second)
			l.write(fmt.Sprint("line ", calls))
		}
		return dec, nil
	}
}

func (e *guardEnv) wantTryAgain(id int64, text, errText string) {
	e.t.Helper()
	it := e.full(id)
	wantOutcome(e.t, it, OutcomeAnswered)
	assert.Equal(e.t, "deny", it.Choice)
	assert.Equal(e.t, text, it.Rationale)
	assert.Equal(e.t, errText, it.Error)
	assert.Equal(e.t, 1, it.Attempts, "no pause and no second attempt")
	assert.Empty(e.t, it.GuardText)
}

func TestOwnerWait_Words(t *testing.T) {
	assert.Equal(t, unreadText, db.GuardOwnerUnread+tryAgain)
	assert.Equal(t, writingText, db.GuardOwnerWriting+tryAgain)
}

func TestGuardCheck_OwnerLinesUnread(t *testing.T) {
	t.Run("one failure then a read", func(t *testing.T) {
		guardLinesEnv(t, func(t *testing.T, e *guardEnv, l *typedLines) {
			l.write("keep it small")
			l.before = failReads(1)
			id := e.check("a push")
			start := time.Now()
			e.run()
			assert.Zero(t, time.Since(start))
			wantOutcome(t, e.full(id), OutcomeAnswered)
			assert.Equal(t, "allow", e.full(id).Choice)
			assert.Equal(t, []string{"keep it small"}, e.ownerTexts(0))
		})
	})
	t.Run("three failures", func(t *testing.T) {
		guardLinesEnv(t, func(t *testing.T, e *guardEnv, l *typedLines) {
			l.before = failReads(99)
			id := e.check("a push")
			start := time.Now()
			e.run()
			assert.Zero(t, time.Since(start), "no pause")
			e.wantTryAgain(id, unreadText, db.GuardOwnerUnread)
			assert.Equal(t, 3, l.reads)
			assert.Zero(t, e.decideCalls())
			assert.Equal(t, []string{"Watchman: do not run this: a push. " + unreadText}, e.lines())
			assert.Empty(t, e.ownerItems())
		})
	})
	t.Run("before the answer is given", func(t *testing.T) {
		guardLinesEnv(t, func(t *testing.T, e *guardEnv, l *typedLines) {
			l.before = func(n int) error {
				if n > 1 {
					return errors.New("disk")
				}
				return nil
			}
			id := e.check("a push")
			e.run()
			e.wantTryAgain(id, unreadText, db.GuardOwnerUnread)
			assert.Equal(t, 1, e.decideCalls())
		})
	})
	t.Run("a disk that hangs", func(t *testing.T) {
		guardLinesEnv(t, func(t *testing.T, e *guardEnv, l *typedLines) {
			free := make(chan struct{})
			l.before = func(int) error { <-free; return errors.New("disk") }
			id := e.check("a push")
			start := time.Now()
			e.run()
			assert.Equal(t, 15*time.Second, time.Since(start), "three reads of 5 s")
			e.wantTryAgain(id, unreadText, db.GuardOwnerUnread)
			close(free)
		})
	})
}

// Five in a row get the owner one card; those the owner's typing ended count
// neither way.
func TestGuardCheck_FiveUnreadInARow(t *testing.T) {
	guardLinesEnv(t, func(t *testing.T, e *guardEnv, l *typedLines) {
		for n := range GuardFailuresToTell {
			assert.Empty(t, e.ownerItems(), n)
			if n == 3 {
				l.before = nil
				e.writesDuring(l, 3, permDecision(PermissionAllow))
				e.check("written over")
				e.run()
			}
			l.before = func(int) error { return errors.New("disk") }
			time.Sleep(time.Minute)
			e.clockIsReal()
			e.check(fmt.Sprint("a push ", n))
			e.run()
		}
		assert.Equal(t, []string{guardFailingReason + ": " + db.GuardOwnerUnread}, e.ownerItems())
	})
}

func TestGuardCheck_OwnerWritesMeanwhile(t *testing.T) {
	t.Run("one line", func(t *testing.T) {
		guardLinesEnv(t, func(t *testing.T, e *guardEnv, l *typedLines) {
			e.writesDuring(l, 1, permDecision(PermissionAllow))
			id := e.check("a push")
			e.run()
			assert.Equal(t, "allow", e.full(id).Choice)
			assert.Equal(t, 1, e.full(id).Attempts)
			require.Equal(t, 2, e.decideCalls())
			assert.Empty(t, e.ownerTexts(0))
			assert.Equal(t, []string{"line 1"}, e.ownerTexts(1))
		})
	})
	t.Run("three lines", func(t *testing.T) {
		guardLinesEnv(t, func(t *testing.T, e *guardEnv, l *typedLines) {
			dec, cost := permDecision(PermissionAllow), 0.25
			dec.Usage = &digest.Usage{Tokens: llmusage.Tokens{ReportedCostUSD: &cost}}
			e.writesDuring(l, 3, dec)
			id := e.check("a push")
			e.run()
			var spent float64
			e.must(e.db.QueryRow(`SELECT cost_usd FROM watchman_items WHERE id = ?`, id).Scan(&spent))
			assert.InDelta(t, 0.75, spent, 0.001, "every start is paid for")
			e.wantTryAgain(id, writingText, db.GuardOwnerWriting)
			assert.Equal(t, 3, e.decideCalls())
			assert.Nil(t, e.full(id).PassUntil)
		})
	})
	t.Run("no time for another start", func(t *testing.T) {
		guardLinesEnv(t, func(t *testing.T, e *guardEnv, l *typedLines) {
			e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
				time.Sleep(6 * time.Minute)
				l.write("wait")
				return permDecision(PermissionAllow), nil
			}
			id := e.check("a push")
			e.run()
			e.wantTryAgain(id, writingText, db.GuardOwnerWriting)
			assert.Equal(t, 1, e.decideCalls())
		})
	})
}

// A refusal of a moment is not remembered, an ordinary one is, and a pass
// given before holds through both.
func TestGuardCheck_RepeatAfterARefusal(t *testing.T) {
	for name, tc := range map[string]struct {
		set   func(e *guardEnv, l *typedLines)
		anew  bool
		again string
	}{
		"unread":   {func(_ *guardEnv, l *typedLines) { l.before = failReads(3) }, true, "allow"},
		"writing":  {func(e *guardEnv, l *typedLines) { e.writesDuring(l, 3, permDecision(PermissionAllow)) }, true, "allow"},
		"ordinary": {func(e *guardEnv, _ *typedLines) { e.decideFn = guardSays(PermissionDeny, "not now") }, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			guardLinesEnv(t, func(t *testing.T, e *guardEnv, l *typedLines) {
				tc.set(e, l)
				_, id := e.recheck("k", "a push")
				e.run()
				require.Equal(t, "deny", e.full(id).Choice)
				time.Sleep(time.Minute)
				state, id := e.recheck("k", "a push")
				if !tc.anew {
					assert.Equal(t, "not now", state.Refused)
					return
				}
				require.NotZero(t, id)
				e.run()
				assert.Equal(t, tc.again, e.full(id).Choice)
			})
		})
		t.Run(name+" with a pass", func(t *testing.T) {
			guardLinesEnv(t, func(t *testing.T, e *guardEnv, l *typedLines) {
				_, first := e.recheck("k", "a push")
				e.run()
				require.NotNil(t, e.full(first).PassUntil)
				id := stopCall(t, e.db, e.wb, e.session, "k", GuardCheckedCall{Tool: "Bash", Call: "a push"}, e.clock())
				l.reads = 0
				tc.set(e, l)
				e.run()
				require.Equal(t, "deny", e.full(id).Choice)
				state, _ := e.recheck("k", "a push")
				assert.True(t, state.Passed)
			})
		})
	}
}

func TestGuardCheck_ConversationGone(t *testing.T) {
	guardLinesEnv(t, func(t *testing.T, e *guardEnv, l *typedLines) {
		l.write("start")
		l.lose()
		e.agentState("waiting") // it had a turn
		id := e.check("a push")
		e.run()
		it := e.full(id)
		wantOutcome(t, it, OutcomeParked)
		assert.Equal(t, goneReason, it.ParkReason)
		assert.Equal(t, db.OwnerLinesGone, it.Error)
		assert.Equal(t, "a push", it.GuardText, "as the hook stores an owner's stop")
		assert.Equal(t, []string{"Bash: a push"}, e.ownerItems())
		assert.Equal(t, []string{"Watchman: a push waits for the owner: a conversation of this session is gone. Continue with other work."}, e.lines())
		assert.Zero(t, e.decideCalls())
		e.must(e.db.WithTx(func(tx *sql.Tx) error {
			n, err := e.db.GuardChecksFailedTx(tx, e.session, LearningReason)
			assert.Zero(t, n)
			return err
		}))

		var cards []watchmanblock.StopBlock
		e.must(e.db.WithTx(func(tx *sql.Tx) (err error) {
			cards, err = watchmanblock.LoadStops(context.Background(), tx, []int64{id}, e.clock())
			return err
		}))
		require.Len(t, cards, 1)
		card := cards[0].Block
		assert.Equal(t, []string{"Run this command?"}, card.Lines)
		assert.Equal(t, "a push", card.Command)
		assert.Contains(t, card.Reason, goneReason)
		assert.Equal(t, []watchmanblock.Button{watchmanblock.ButtonAllow, watchmanblock.ButtonDeny}, card.Buttons)

		time.Sleep(time.Minute)
		e.clockIsReal()
		res, _, err := AllowGuardStop(context.Background(), e.db, nil, func(string) error { return nil }, id, "", "", e.clock)
		e.must(err)
		require.False(t, res.Settled)
		state, err := e.db.TakeGuardPass(e.session, []string{it.GuardKey}, db.GuardByOwner, e.clock())
		e.must(err)
		assert.True(t, state.Passed)
		next := e.check("another push")
		e.run()
		assert.Equal(t, "allow", e.full(next).Choice, "he dealt with the loss")
	})
}

// A hard limit's stop is not read for, and learning refuses as before.
func TestGuardCheck_LearningReadsNoLines(t *testing.T) {
	guardLinesEnv(t, func(t *testing.T, e *guardEnv, l *typedLines) {
		l.before = failReads(99)
		e.unlearn(false)
		id := e.check("a push")
		e.run()
		e.wantNotChecked(id, LearningReason)
		assert.Zero(t, l.reads)
	})
}

// The session was taken back right before the read, and nothing was saved of
// it: that it has no lines says nothing, so there is no pass.
func TestOwnerWait_SessionNotCovered(t *testing.T) {
	guardLinesEnv(t, func(t *testing.T, e *guardEnv, l *typedLines) {
		id := e.check("a push")
		it, err := e.db.LeaseArmedWatchmanItem(e.clock(), LeaseFor, nil)
		e.must(err)
		require.NotNil(t, it)
		e.disarm()
		j := &job{t: e.twin, parent: context.Background(), it: *it, lease: *it.LeaseUntil}
		j.guardCheck(context.Background())
		assert.Equal(t, "queued", e.full(id).State)
		assert.Zero(t, e.decideCalls())
	})
}

// Taken back while the model decides, with lines saved of it: what he wrote since
// is not read, so the same lines are no "nothing new" and the yes is dropped.
func TestOwnerWait_TakenBackWithSavedLines(t *testing.T) {
	t.Run("a stopped call", func(t *testing.T) {
		guardLinesEnv(t, func(t *testing.T, e *guardEnv, l *typedLines) {
			l.write("keep it small")
			e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
				e.disarm()
				l.write("stop")
				return permDecision(PermissionAllow), nil
			}
			id := e.check("a push")
			e.run()
			assert.Equal(t, 1, e.decideCalls())
			assert.Equal(t, 1, l.reads, "not read once taken back")
			assert.Equal(t, "queued", e.full(id).State)
			assert.Nil(t, e.full(id).PassUntil)
		})
	})
	t.Run("a permission prompt", func(t *testing.T) {
		linesEnv(t, func(t *testing.T, e *twinEnv, l *typedLines) {
			l.write("keep it small")
			e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
				e.disarm()
				l.write("stop")
				return permDecision(PermissionAllow), nil
			}
			reqID, itemID := e.permission("Bash", "go test ./...", false)
			e.run()
			assert.Equal(t, 1, l.reads, "not read once taken back")
			assert.Equal(t, "queued", e.item(itemID).State)
			e.wantPermission(reqID, db.PermissionPending, "")
		})
	})
}

func TestPermission_OwnerLinesUnread(t *testing.T) {
	t.Run("one failure then a read", func(t *testing.T) {
		linesEnv(t, func(t *testing.T, e *twinEnv, l *typedLines) {
			l.write("keep it small")
			l.before = failReads(1)
			e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
				return permDecision(PermissionAllow), nil
			}
			reqID, _ := e.permission("Bash", "go test ./...", false)
			e.run()
			e.wantPermission(reqID, db.PermissionAllowed, askanswer.ByWatchman)
			assert.Equal(t, []string{"keep it small"}, e.ownerTexts(0))
		})
	})
	t.Run("three failures", func(t *testing.T) {
		linesEnv(t, func(t *testing.T, e *twinEnv, l *typedLines) {
			l.before = failReads(99)
			reqID, itemID := e.permission("Bash", "go test ./...", false)
			start := time.Now()
			e.run()
			assert.Zero(t, time.Since(start))
			e.wantPermission(reqID, db.PermissionDenied, askanswer.ByWatchman)
			e.wantSentBack(itemID, unreadText, db.GuardOwnerUnread)
			assert.Equal(t, 3, l.reads)
			assert.Zero(t, e.decideCalls())
		})
	})
}

func (e *twinEnv) wantSentBack(itemID int64, text, errText string) {
	e.t.Helper()
	it := e.item(itemID)
	wantOutcome(e.t, it, OutcomeAnswered)
	assert.Equal(e.t, db.GuardRewrite, it.Choice)
	assert.Equal(e.t, text, it.Rationale)
	assert.Equal(e.t, errText, it.Error)
	assert.Equal(e.t, 1, it.Attempts)
}

func TestPermission_OwnerWritesMeanwhile(t *testing.T) {
	t.Run("one line", func(t *testing.T) {
		linesEnv(t, func(t *testing.T, e *twinEnv, l *typedLines) {
			e.writesDuring(l, 1, permDecision(PermissionAllow))
			reqID, _ := e.permission("Bash", "go test ./...", false)
			e.run()
			e.wantPermission(reqID, db.PermissionAllowed, askanswer.ByWatchman)
			assert.Equal(t, []string{"line 1"}, e.ownerTexts(1))
		})
	})
	t.Run("three lines", func(t *testing.T) {
		linesEnv(t, func(t *testing.T, e *twinEnv, l *typedLines) {
			e.writesDuring(l, 3, permDecision(PermissionAllow))
			reqID, itemID := e.permission("Bash", "go test ./...", false)
			e.run()
			e.wantPermission(reqID, db.PermissionDenied, askanswer.ByWatchman)
			e.wantSentBack(itemID, writingText, db.GuardOwnerWriting)
			assert.Equal(t, 3, e.decideCalls())
		})
	})
	t.Run("the owner answers the prompt first", func(t *testing.T) {
		linesEnv(t, func(t *testing.T, e *twinEnv, l *typedLines) {
			reqID, itemID := e.permission("Bash", "go test ./...", false)
			calls := 0
			e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
				time.Sleep(time.Second)
				l.write("I am here")
				if calls++; calls == 3 {
					_, err := e.twin.d.Answerer.ClosePermission(context.Background(), askanswer.PermissionDecision{
						RequestID: reqID, SessionID: e.session, Allow: true, DecidedBy: "phone"})
					e.must(err)
				}
				return permDecision(PermissionAllow), nil
			}
			e.run()
			e.wantPermission(reqID, db.PermissionAllowed, "phone")
			it := e.item(itemID)
			wantOutcome(t, it, OutcomeOwnerFirst)
			assert.Empty(t, it.Error)
			assert.Empty(t, it.Rationale)
		})
	})
}

// afterAClear is a session whose conversation before the current one is gone.
type afterAClear struct{ *typedLines }

func (afterAClear) Conversations(context.Context, int64) ([]sessionfeed.Conversation, error) {
	return []sessionfeed.Conversation{{AgentSessionID: "uuid"}, {AgentSessionID: "uuid-2", Path: "/tmp/acme/uuid-2.jsonl"}}, nil
}

func TestPermission_ConversationGone(t *testing.T) {
	linesEnv(t, func(t *testing.T, e *twinEnv, l *typedLines) {
		e.twin.d.OwnerLines = ownerlines.New(e.db, afterAClear{l}, nil, time.Now)
		_, err := e.db.Exec(`UPDATE terminal_sessions SET agent_session_id = 'uuid-2', agent_state = 'working', agent_state_at = ? WHERE id = ?`,
			db.AgentStateStamp(time.Now()), e.session)
		e.must(err)
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
			return permDecision(PermissionAllow), nil
		}
		_, itemID := e.permission("Bash", "go test ./...", false)
		e.run()
		it := e.item(itemID)
		wantOutcome(t, it, OutcomeParked)
		assert.Equal(t, goneReason, it.ParkReason)
		assert.Equal(t, db.OwnerLinesGone, it.Error)
		assert.Zero(t, e.decideCalls())

		// His answer to any item left for this loss settles it.
		text, err := GuardCheckedCall{Tool: "Bash", Call: "a push"}.StoredText()
		e.must(err)
		stop, _, err := e.db.QueueGuardCheck(db.GuardCall{WorkbenchID: e.wb, SessionID: e.session, Key: "k", Text: text,
			Question: "unreadable — Bash: a push", Limit: "unreadable"}, time.Now())
		e.must(err)
		e.run()
		wantOutcome(t, e.item(stop), OutcomeParked)
		time.Sleep(time.Minute)
		res, err := DenyGuardStop(context.Background(), e.db, func(string) error { return nil }, stop, "", "", time.Now)
		e.must(err)
		require.False(t, res.Settled)
		reqID, again := e.permission("Bash", "go test ./...", false)
		e.run()
		wantOutcome(t, e.item(again), OutcomeAnswered)
		assert.Empty(t, e.item(again).Error)
		e.wantPermission(reqID, db.PermissionAllowed, askanswer.ByWatchman)
	})
}

// What Go settles alone reads no lines.
func TestPermission_HardLimitReadsNoLines(t *testing.T) {
	linesEnv(t, func(t *testing.T, e *twinEnv, l *typedLines) {
		l.before = failReads(99)
		_, itemID := e.permission("Bash", "gh release create v1", false)
		e.run()
		wantOutcome(t, e.item(itemID), OutcomeParked)
		assert.Equal(t, limitReason(watchman.LimitRelease), e.item(itemID).ParkReason)
		assert.Zero(t, l.reads)
	})
}

// The owner's no to a check that was left to him stands for the same call: no
// new check can allow it while it does, and the model hears of it later.
func TestGuardCheck_AfterTheOwnersNo(t *testing.T) {
	guardLinesEnv(t, func(t *testing.T, e *guardEnv, l *typedLines) {
		l.write("start")
		l.lose()
		e.agentState("waiting")
		_, stop := e.recheck("k", "a push")
		e.run()
		wantOutcome(t, e.full(stop), OutcomeParked)
		time.Sleep(time.Minute)
		at := time.Now()
		res, err := DenyGuardStop(context.Background(), e.db, func(string) error { return nil }, stop, "", "", time.Now)
		e.must(err)
		require.False(t, res.Settled)

		state, _ := e.recheck("k", "a push")
		assert.Equal(t, db.GuardOwnerRefused, state.Refused)
		// A hook that looked right before the no queues its check after it.
		late := stopCall(t, e.db, e.wb, e.session, "k", GuardCheckedCall{Tool: "Bash", Call: "a push"}, e.clock())
		e.run()
		assert.Equal(t, "deny", e.full(late).Choice)
		assert.Equal(t, db.GuardOwnerRefused, e.full(late).Rationale)
		assert.Zero(t, e.decideCalls())

		time.Sleep(GuardPassFor)
		state, again := e.recheck("k", "a push")
		require.Empty(t, state.Refused)
		e.run()
		assert.Equal(t, "allow", e.full(again).Choice)
		require.Equal(t, 1, e.decideCalls())
		got := e.decided[0]
		fact := "The owner was asked about this same call in this session at " + at.UTC().Format(time.RFC3339) + ": the owner did not allow it."
		assert.Contains(t, got.Situation, fact)
		assert.True(t, strings.HasPrefix(got.Situation, guardFactPrefix))
		assert.Less(t, strings.Index(got.Situation, fact), strings.Index(got.Situation, "The whole call:"))
		assert.Empty(t, e.ownerTexts(0), "it is no line of his")

		other := e.check("another push")
		e.run()
		require.Equal(t, "allow", e.full(other).Choice)
		assert.NotContains(t, e.decided[1].Situation, "did not allow")
	})
}
