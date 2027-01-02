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
	"watchtower/internal/ownerlines"
	"watchtower/internal/sessionfeed"
)

const wroteStop = "Watchman: The owner wrote after the review: do not merge task/export into feature/billing unless the owner tells you to."

// wroteEnv is an approved merge whose session has a sub-session, docs, with the
// transcripts of both. Its clock is the test's own.
type wroteEnv struct {
	*fixStartEnv
	s *setEnv
}

// steadyRun gives every live session one start time: the fake port's moves with
// the clock, and a report older than the run reads as stale.
type steadyRun struct {
	*twinSessions
	at time.Time
}

func (s steadyRun) Live(ctx context.Context, id int64) (askanswer.LiveRun, bool, error) {
	run, ok, err := s.twinSessions.Live(ctx, id)
	if ok {
		run.StartedAt = s.at
	}
	return run, ok, err
}

func newWroteEnv(t *testing.T, test func(t *testing.T, e *wroteEnv)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		e := &wroteEnv{fixStartEnv: newFixStartEnv(t)}
		e.gh.pr.Mergeable = "MERGEABLE"
		e.port.live[e.session] = true
		e.s = &setEnv{reviewEnv: &reviewEnv{twinEnv: e.twinEnv}, convs: map[int64]string{},
			l: &sessionLines{entries: map[string][]sessionfeed.Entry{}, convs: map[int64][]string{}, gone: map[string]bool{}, reads: map[string]int{}}}
		e.twin.d.Answerer = askanswer.New(askanswer.Deps{DB: e.db, Sessions: steadyRun{e.port, time.Now().Add(-time.Minute)}})
		e.twin.d.OwnerLines = ownerlines.New(e.db, e.s.l, nil, time.Now)
		e.exec(`UPDATE terminal_sessions SET agent_session_id = NULL, title = 'The export' WHERE id = ?`, e.session)
		e.s.docs = e.addSession("claude", e.target, e.session)
		e.exec(`UPDATE terminal_sessions SET agent_session_id = NULL, title = 'The docs' WHERE id = ?`, e.s.docs)
		time.Sleep(time.Second) // after the hand-over
		e.s.converse(e.session, "export-1")
		e.s.converse(e.s.docs, "docs-1")
		test(t, e)
	})
}

// sync brings the twin's clock and the test's together.
func (e *wroteEnv) sync() {
	if d := time.Until(e.now()); d > 0 {
		time.Sleep(d)
	}
	e.clkMu.Lock()
	defer e.clkMu.Unlock()
	e.clock = time.Now().UTC().Truncate(time.Second)
}

func (e *wroteEnv) run() int {
	e.t.Helper()
	e.sync()
	return e.fixStartEnv.run()
}

func (e *wroteEnv) advance(d time.Duration) {
	e.sync()
	time.Sleep(d)
	e.sync()
}

// approve is the approval the item rests on: Watchman's, or the owner's own. It
// has read every session up to now.
func (e *wroteEnv) approve(owners bool) {
	e.t.Helper()
	e.approveRound(e.session, e.round, owners)
}

func (e *wroteEnv) approveRound(session, round int64, owners bool) {
	e.t.Helper()
	it := e.full(e.itemID)
	umbrellas, err := BranchTargets(context.Background(), e.db, e.gh.run, "/tmp/acme", it.Question)
	e.must(err)
	read, err := e.twin.d.OwnerLines.Unread(context.Background(), ownerlines.Place{WorkbenchID: e.wb, SessionID: session,
		UmbrellaTargets: umbrellas, FolderRoot: "/tmp/acme", Branch: it.Question})
	e.must(err)
	if owners {
		read.ReadTo = map[int64]time.Time{session: time.Now().Truncate(time.Second)}
	} else {
		e.exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, question, state, outcome, round_id, created_at)
			VALUES (?, ?, 'review_code', 'round', ?, '', 'done', 'approved', ?, ?)`, e.wb, session, 5000+round, round, time.Now().UTC().Format(time.RFC3339))
	}
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		return db.SaveOwnerReadsTx(tx, round, e.wb, "/tmp/acme", it.Question, read.ReadTo)
	}))
	time.Sleep(time.Second)
}

// failReads fails the reads of docs while on is true.
func (e *wroteEnv) failReads(on bool) {
	e.s.l.mu.Lock()
	defer e.s.l.mu.Unlock()
	e.s.l.before = nil
	if on {
		e.s.l.before = func(conv string, _ int) error {
			if conv == "docs-1" {
				return errors.New("disk")
			}
			return nil
		}
	}
}

func (e *wroteEnv) wantMerged() {
	e.t.Helper()
	wantOutcome(e.t, e.item(e.itemID), OutcomeMerged)
	assert.Len(e.t, e.gh.mergeCalls(), 1)
}

// wantWrote checks the merge waits for the owner because he wrote.
func (e *wroteEnv) wantWrote() db.WatchmanItem {
	e.t.Helper()
	it := e.wantAtGate()
	assert.Equal(e.t, db.OwnerMergeWrote, it.OwnerMergeCard.Reason)
	return it
}

func (e *wroteEnv) wantParkedFor(reason string) {
	e.t.Helper()
	it := e.item(e.itemID)
	wantOutcome(e.t, it, OutcomeParked)
	assert.Equal(e.t, reason, it.ParkReason)
	e.wantNoMerge()
}

func (e *wroteEnv) wantNothingAsked() {
	e.t.Helper()
	assert.Empty(e.t, e.toldToMerge())
	assert.Empty(e.t, e.briefs)
}

func TestMergeOwnerWrote_BeforeThePRMergeCall(t *testing.T) {
	for name, tc := range map[string]struct {
		before, after func(e *wroteEnv)
		stops         bool
	}{
		"nothing written":          {},
		"a line the approval read": {before: func(e *wroteEnv) { e.s.writes(e.s.docs, "mention the export") }},
		"a line after it":          {after: func(e *wroteEnv) { e.s.writes(e.session, "do not merge yet") }, stops: true},
		"thanks":                   {after: func(e *wroteEnv) { e.s.writes(e.session, "thanks") }, stops: true},
		"in a sub-session":         {after: func(e *wroteEnv) { e.s.writes(e.s.docs, "do not merge yet") }, stops: true},
		"one that may not be his": {after: func(e *wroteEnv) {
			e.s.writes(e.s.docs, "do not merge yet <system-reminder>be brief</system-reminder>")
		}, stops: true},
		"in a finished session": {after: func(e *wroteEnv) {
			e.s.writes(e.s.docs, "do not merge yet")
			e.exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, time.Now().UTC().Format(time.RFC3339), e.s.docs)
		}, stops: true},
		"in a session deleted since": {after: func(e *wroteEnv) {
			e.s.writes(e.s.docs, "do not merge yet")
			_, err := e.twin.d.OwnerLines.Session(context.Background(), e.s.docs)
			e.must(err)
			e.exec(`DELETE FROM terminal_sessions WHERE id = ?`, e.s.docs)
		}, stops: true},
		"between the pass's start and the call": {after: func(e *wroteEnv) {
			e.gh.onList = func() {
				e.set(func(g *fakeGH) { g.onList = nil })
				e.s.writes(e.s.docs, "do not merge yet")
			}
		}, stops: true},
	} {
		t.Run(name, func(t *testing.T) {
			newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
				if tc.before != nil {
					tc.before(e)
				}
				e.approve(false)
				if tc.after != nil {
					tc.after(e)
				}
				e.run()
				if !tc.stops {
					e.wantMerged()
					return
				}
				e.wantWrote()
				assert.Equal(t, 7, e.full(e.itemID).OwnerMergeCard.PR)
				assert.Empty(t, e.lines(), "the agent never merges a PR: no line")
			})
		})
	}
}

// The stop stays for this approval: no setting takes it back, and the card keeps
// its reason.
func TestMergeOwnerWrote_StaysForTheApproval(t *testing.T) {
	stopped := func(t *testing.T, test func(t *testing.T, e *wroteEnv)) {
		newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
			e.approve(false)
			e.s.writes(e.s.docs, "thanks")
			e.run()
			e.wantWrote()
			e.advance(ownerMergeDefer)
			test(t, e)
		})
	}
	t.Run("the setting changes", func(t *testing.T) {
		stopped(t, func(t *testing.T, e *wroteEnv) {
			for _, mode := range []string{"off", "all", "umbrella", "all"} {
				e.autoMerge(mode)
				e.run()
				e.wantWrote()
				e.advance(ownerMergeDefer)
			}
		})
	})
	t.Run("off the gate and back, his session gone from the work", func(t *testing.T) {
		stopped(t, func(t *testing.T, e *wroteEnv) {
			e.set(func(g *fakeGH) {
				g.pr.Rollup = []rollupEntry{{TypeName: "CheckRun", Name: "test", Status: "IN_PROGRESS"}}
			})
			e.run()
			assert.Nil(t, e.full(e.itemID).OwnerMergeSince, "no card while CI runs")
			e.exec(`UPDATE terminal_sessions SET parent_session_id = NULL, target_id = NULL WHERE id = ?`, e.s.docs)
			e.exec(`UPDATE watchman_owner_sessions SET parent_session_id = 0, target_id = 0 WHERE session_id = ?`, e.s.docs)
			e.set(func(g *fakeGH) { g.pr.Rollup = green() })
			e.advance(ciDefer)
			e.run()
			e.wantWrote()
		})
	})
	t.Run("GitHub judges the PR again", func(t *testing.T) {
		stopped(t, func(t *testing.T, e *wroteEnv) {
			e.set(func(g *fakeGH) {
				g.pr.Rollup = []rollupEntry{{TypeName: "CheckRun", Name: "test", Status: "IN_PROGRESS"}}
			})
			e.run()
			e.set(func(g *fakeGH) { g.pr.Rollup, g.pr.Mergeable = green(), "UNKNOWN" })
			e.advance(ciDefer)
			for range int(unknownMax/unknownRetry) + 1 {
				e.run()
				e.advance(unknownRetry)
			}
			assert.NotNil(t, e.full(e.itemID).OwnerMergeSince, "the card waits for GitHub up to its bound only")
			e.wantNoMerge()
		})
	})
	t.Run("the owner merges", func(t *testing.T) {
		stopped(t, func(t *testing.T, e *wroteEnv) {
			e.set(func(g *fakeGH) { g.pr.State = "MERGED" })
			e.run()
			it := e.item(e.itemID)
			wantOutcome(t, it, OutcomeMerged)
			assert.Equal(t, db.WatchmanMergedByOwner, it.Rationale)
			e.wantNoMerge()
			e.wantOffGate()
		})
	})
	// Its card is down while CI runs again, and only the owner could merge.
	t.Run("the owner merges while CI runs again", func(t *testing.T) {
		stopped(t, func(t *testing.T, e *wroteEnv) {
			e.set(func(g *fakeGH) {
				g.pr.Rollup = []rollupEntry{{TypeName: "CheckRun", Name: "test", Status: "IN_PROGRESS"}}
			})
			e.run()
			assert.Nil(t, e.full(e.itemID).OwnerMergeSince)
			e.set(func(g *fakeGH) { g.pr.State = "MERGED" })
			e.advance(ciDefer)
			e.run()
			it := e.item(e.itemID)
			wantOutcome(t, it, OutcomeMerged)
			assert.Equal(t, db.WatchmanMergedByOwner, it.Rationale)
		})
	})
	t.Run("a new approved round", func(t *testing.T) {
		stopped(t, func(t *testing.T, e *wroteEnv) {
			old := e.itemID
			e.round = e.approvedRound(e.session, "h1")
			e.itemID = e.queueMerge(e.session, e.target, e.round, "task/export", "h1")
			e.approve(false)
			e.run()
			wantOutcome(t, e.item(old), OutcomeSuperseded)
			e.wantMerged()
		})
	})
}

// The reason is there only when the setting alone would leave the merge to
// Watchman.
func TestMergeOwnerWrote_NoReasonWhenTheSettingStops(t *testing.T) {
	newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
		e.approve(false)
		e.s.writes(e.s.docs, "do not merge yet")
		e.autoMerge("off")
		before := e.s.l.reads["docs-1"]
		e.run()
		assert.Empty(t, e.wantAtGate().OwnerMergeCard.Reason)
		assert.Equal(t, before, e.s.l.reads["docs-1"], "nothing read")
		e.autoMerge("all")
		e.advance(ownerMergeDefer)
		e.run()
		e.wantWrote()
	})
}

func TestMergeOwnerWrote_AFailedRead(t *testing.T) {
	// Each fails where the merge would be called or asked for.
	for name, set := range map[string]func(e *wroteEnv){
		"PR":   func(*wroteEnv) {},
		"task": func(e *wroteEnv) { e.task() },
	} {
		t.Run(name, func(t *testing.T) {
			start := func(t *testing.T, test func(t *testing.T, e *wroteEnv)) {
				newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
					set(e)
					e.approve(false)
					e.s.turned(e.s.docs)
					e.failReads(true)
					e.run()
					it := e.full(e.itemID)
					require.Equal(t, "queued", it.State)
					assert.Equal(t, 1, it.Attempts)
					assert.Equal(t, reasonOwnerUnread, it.Error)
					assert.Equal(t, e.now().Add(mergeRetry), it.NotBefore.UTC())
					e.wantNothingAsked()
					e.advance(mergeRetry)
					test(t, e)
				})
			}
			t.Run("then a read", func(t *testing.T) {
				start(t, func(t *testing.T, e *wroteEnv) {
					e.failReads(false)
					e.run()
					if name == "PR" {
						e.wantMerged()
					} else {
						assert.Equal(t, []int64{e.session}, e.toldToMerge())
					}
				})
			})
			t.Run("three", func(t *testing.T) {
				start(t, func(t *testing.T, e *wroteEnv) {
					for range MaxAttempts - 1 {
						e.run()
						e.advance(mergeRetry)
					}
					e.wantParkedFor("could not read what you wrote in this session")
					e.wantNothingAsked()
				})
			})
		})
	}
}

// What only an approval of the owner's settles is never merged over.
func TestMergeOwnerWrote_FirstFoundHere(t *testing.T) {
	const gone = "the conversation of “The docs” is gone; check that you did not ask to wait"
	lose := func(e *wroteEnv) {
		e.s.converse(e.s.docs, "docs-2")
		e.s.l.gone["docs-1"] = true
		e.s.turned(e.s.docs)
	}
	leave := func(e *wroteEnv) { // a session once started to fix the branch, taken back since, at work
		tests := e.addSession("claude", e.newTarget(0), 0)
		e.exec(`INSERT INTO watchman_starts (target_id, item_id, cause, session_id, started_at) VALUES (?, ?, 'fix', ?, ?)`,
			e.target, e.itemID, tests, time.Now().UTC().Format(time.RFC3339))
		e.exec(`UPDATE terminal_sessions SET title = 'The tests', launch_gen = 2, agent_state = 'working' WHERE id = ?`, tests)
	}
	const notHanded = "“The tests” is not handed to Watchman; check that you did not ask to wait there"
	for name, tc := range map[string]struct {
		task, owners bool
		found        func(e *wroteEnv)
		reason       string // "" = goes on
	}{
		"a lost conversation": {found: lose, reason: gone},
		"and a line since": {found: func(e *wroteEnv) {
			lose(e)
			e.s.writes(e.s.docs, "go on")
		}, reason: gone},
		"a lost conversation, a task":             {task: true, found: lose, reason: gone},
		"not handed over":                         {found: leave, reason: notHanded},
		"a lost conversation, the owner approved": {owners: true, found: lose},
		"not handed over, the owner approved":     {owners: true, found: leave},
	} {
		t.Run(name, func(t *testing.T) {
			newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
				if tc.task {
					e.task()
				}
				e.approve(tc.owners)
				tc.found(e)
				e.run()
				if tc.reason == "" {
					e.wantMerged()
					return
				}
				e.wantParkedFor(tc.reason)
				assert.Equal(t, 1, e.item(e.itemID).Attempts, "at once")
				e.wantNothingAsked()
			})
		})
	}
	t.Run("then the owner approves", func(t *testing.T) {
		newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
			e.approve(false)
			lose(e)
			e.run()
			e.wantParkedFor(gone)
			e.round = e.approvedRound(e.session, "h1")
			e.itemID = e.queueMerge(e.session, e.target, e.round, "task/export", "h1")
			e.approve(true)
			e.run()
			e.wantMerged()
		})
	})
	t.Run("the owner approved, then wrote", func(t *testing.T) {
		newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
			e.approve(true)
			e.s.writes(e.s.docs, "wait")
			e.run()
			e.wantWrote()
		})
	})
}

// ---- a task merged into its umbrella by the agent

func TestMergeOwnerWrote_BeforeTheAgentIsAsked(t *testing.T) {
	for name, tc := range map[string]struct {
		write func(e *wroteEnv)
		stops bool
	}{
		"nothing written": {func(*wroteEnv) {}, false},
		"his session":     {func(e *wroteEnv) { e.s.writes(e.session, "wait") }, true},
		"its sub-session": {func(e *wroteEnv) { e.s.writes(e.s.docs, "wait") }, true},
		"no live session": {func(e *wroteEnv) { e.s.writes(e.s.docs, "wait"); e.port.live[e.session] = false }, true},
		"a branch gone":   {func(e *wroteEnv) { e.s.writes(e.s.docs, "wait"); e.gh.noLocal = true }, true},
		"a helper's words": {func(e *wroteEnv) {
			helper := e.addSession("claude", e.newTarget(0), 0)
			e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: helper, ArmedAt: time.Now(), ArmedBy: "cli"}))
			e.exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, question, state, outcome, round_id, error, created_at)
				VALUES (?, ?, 'review_code', 'round', 7000, '', 'done', 'approved', 7000, ?, ?)`, e.wb, helper, db.HelperMergeWaits(e.session, "task/export"), time.Now().UTC().Format(time.RFC3339))
			time.Sleep(time.Second)
			e.s.converse(helper, "helper-1")
			e.s.writes(helper, "wait")
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
				e.task()
				e.approve(false)
				tc.write(e)
				e.run()
				if !tc.stops {
					assert.Equal(t, []int64{e.session}, e.toldToMerge())
					assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
					return
				}
				e.wantNothingAsked()
				card := *e.wantWrote().OwnerMergeCard
				assert.Equal(t, db.OwnerMergeCard{Base: "feature/billing", Branch: "task/export", Title: "Ship the export", Reason: "owner_wrote"}, card)
				if e.port.live[e.session] {
					assert.Equal(t, []string{wroteStop}, e.lines())
				}
			})
		})
	}
}

// The request waits for the session's prompt when he writes: it is not typed.
func TestMergeOwnerWrote_WhileTheRequestIsHeld(t *testing.T) {
	held := func(t *testing.T, test func(t *testing.T, e *wroteEnv)) {
		newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
			e.task()
			e.approve(false)
			e.deliver(askanswer.DeliverHeld)
			e.run()
			require.Len(t, e.toldToMerge(), 1, "offered to the host, which held it")
			e.deliver(askanswer.DeliverSubmitted)
			test(t, e)
		})
	}
	t.Run("no line", func(t *testing.T) {
		held(t, func(t *testing.T, e *wroteEnv) {
			e.twin.DeliverHeld(t.Context())
			assert.Len(t, e.toldToMerge(), 2)
		})
	})
	t.Run("a line", func(t *testing.T) {
		held(t, func(t *testing.T, e *wroteEnv) {
			e.s.writes(e.s.docs, "wait")
			e.twin.DeliverHeld(t.Context())
			assert.Len(t, e.toldToMerge(), 1, "never typed")
			e.advance(mergeDefer)
			e.run()
			e.wantWrote()
			assert.Len(t, e.told(wroteStop), 1)
		})
	})
	t.Run("a failed read", func(t *testing.T) {
		held(t, func(t *testing.T, e *wroteEnv) {
			e.s.turned(e.s.docs)
			e.failReads(true)
			e.twin.DeliverHeld(t.Context())
			assert.Len(t, e.toldToMerge(), 1)
			e.failReads(false)
			e.advance(mergeDefer)
			e.run()
			assert.Len(t, e.toldToMerge(), 2, "asked again")
			assert.Equal(t, 1, e.full(e.itemID).FixRequests, "the dropped one is not counted")
		})
	})
}

// Between the pass's read and the typing.
func TestMergeOwnerWrote_RightBeforeTyping(t *testing.T) {
	// during runs once, after the pass's own read and before the line is typed.
	start := func(t *testing.T, during func(e *wroteEnv), test func(t *testing.T, e *wroteEnv)) {
		newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
			e.task()
			e.approve(false)
			e.port.onLive = func() {
				e.port.onLive = nil
				during(e)
			}
			e.run()
			assert.Empty(t, e.toldToMerge())
			e.wantQueued(e.itemID, ReleaseBackoff)
			e.advance(ReleaseBackoff)
			test(t, e)
		})
	}
	t.Run("a line", func(t *testing.T) {
		start(t, func(e *wroteEnv) { e.s.writes(e.s.docs, "wait") }, func(t *testing.T, e *wroteEnv) {
			e.run()
			e.wantWrote()
			e.wantNothingAsked()
		})
	})
	t.Run("a failed read", func(t *testing.T) {
		start(t, func(e *wroteEnv) { e.s.turned(e.s.docs); e.failReads(true) }, func(t *testing.T, e *wroteEnv) {
			e.failReads(false)
			e.run()
			assert.Len(t, e.toldToMerge(), 1, "the next pass starts over")
		})
	})
	t.Run("taken back during the read", func(t *testing.T) {
		newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
			e.task()
			e.approve(false)
			e.port.onLive = func() {
				e.port.onLive = nil
				e.s.turned(e.s.docs)
				e.s.l.mu.Lock()
				defer e.s.l.mu.Unlock()
				e.s.l.before = func(string, int) error {
					_, err := e.db.ClearWatchmanArming()
					return err
				}
			}
			e.run()
			assert.Empty(t, e.toldToMerge())
		})
	})
}

// No session is started to make the merge, on the first try and on a retry.
func TestMergeOwnerWrote_BeforeTheStart(t *testing.T) {
	for _, retry := range []bool{false, true} {
		for name, tc := range map[string]struct {
			during func(e *wroteEnv)
			starts bool
		}{
			"no line":       {func(*wroteEnv) {}, true},
			"a line":        {func(e *wroteEnv) { e.s.writes(e.s.docs, "wait") }, false},
			"a failed read": {func(e *wroteEnv) { e.s.turned(e.s.docs); e.failReads(true) }, false},
		} {
			t.Run(fmt.Sprintf("%s, retry %v", name, retry), func(t *testing.T) {
				newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
					e.task()
					e.port.live[e.session] = false
					e.approve(false)
					if retry {
						e.startErr = errors.New("no terminal")
						e.run()
						require.Len(t, e.briefs, 1)
						e.startErr, e.briefs = nil, nil
						e.advance(StartRetryAfter)
					}
					live, once := e.twin.d.LiveForTarget, false
					e.twin.d.LiveForTarget = func(ctx context.Context, target, except int64) ([]int64, error) {
						if !once { // after the pass's own read
							once = true
							tc.during(e)
						}
						return live(ctx, target, except)
					}
					before := e.starts()
					e.run()
					if tc.starts {
						assert.Len(t, e.briefs, 1)
						return
					}
					assert.Empty(t, e.briefs)
					assert.Equal(t, before, e.starts(), "no start is counted")
					e.failReads(false)
					e.advance(ReleaseBackoff)
					e.run()
					if name == "a line" {
						e.wantWrote()
						assert.Empty(t, e.briefs)
					} else {
						assert.Len(t, e.briefs, 1, "the next pass starts over")
					}
				})
			})
		}
	}
	t.Run("a retry finds a line written before it", func(t *testing.T) {
		newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
			e.task()
			e.port.live[e.session] = false
			e.approve(false)
			e.startErr = errors.New("no terminal")
			e.run()
			e.startErr, e.briefs = nil, nil
			e.s.writes(e.s.docs, "wait")
			e.advance(StartRetryAfter)
			e.run()
			e.wantWrote()
			assert.Empty(t, e.briefs)
		})
	})
}

// startedToMerge is a session started for the merge, up, with its first prompt
// in its transcript.
func startedToMerge(t *testing.T, test func(t *testing.T, e *wroteEnv)) {
	newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
		e.task()
		e.port.live[e.session] = false
		e.approve(false)
		e.run()
		require.Len(t, e.briefs, 1)
		e.fixSessionUp()
		e.exec(`UPDATE terminal_sessions SET agent_session_id = NULL WHERE id = 601`)
		e.s.converse(601, "fix-1")
		e.s.writes(601, e.briefs[0])
		test(t, e)
	})
}

func TestMergeOwnerWrote_AfterTheRequest(t *testing.T) {
	asked := func(t *testing.T, test func(t *testing.T, e *wroteEnv)) {
		newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
			e.task()
			e.approve(false)
			e.run()
			require.Len(t, e.toldToMerge(), 1)
			test(t, e)
		})
	}
	t.Run("no line", func(t *testing.T) {
		asked(t, func(t *testing.T, e *wroteEnv) {
			e.advance(mergeDefer)
			e.run()
			assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
			assert.Len(t, e.lines(), 1)
		})
	})
	t.Run("a line", func(t *testing.T) {
		asked(t, func(t *testing.T, e *wroteEnv) {
			e.s.writes(e.session, "wait")
			e.advance(mergeDefer)
			for range 2 {
				e.run()
				it := e.wantWrote()
				assert.Empty(t, it.FixHead)
				e.advance(ownerMergeDefer)
			}
			assert.Equal(t, []int64{e.session}, e.told(wroteStop), "told once")
		})
	})
	t.Run("the branch landed first", func(t *testing.T) {
		asked(t, func(t *testing.T, e *wroteEnv) {
			e.s.writes(e.session, "wait")
			e.set(func(g *fakeGH) { g.inUmb = true })
			e.advance(mergeDefer)
			e.run()
			wantOutcome(t, e.item(e.itemID), OutcomeMerged)
			assert.Empty(t, e.told(wroteStop))
		})
	})
	t.Run("three failed reads", func(t *testing.T) {
		asked(t, func(t *testing.T, e *wroteEnv) {
			e.s.turned(e.s.docs)
			e.failReads(true)
			e.advance(mergeDefer)
			for range MaxAttempts {
				e.run()
				e.advance(mergeRetry)
			}
			e.wantParkedFor(reasonOwnerUnread)
		})
	})
	t.Run("the started session's prompt is not his line", func(t *testing.T) {
		startedToMerge(t, func(t *testing.T, e *wroteEnv) {
			e.advance(mergeDefer)
			e.run()
			assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
			assert.Empty(t, e.lines())
		})
	})
	t.Run("a line in the started session", func(t *testing.T) {
		startedToMerge(t, func(t *testing.T, e *wroteEnv) {
			e.port.live[e.session] = true
			e.s.writes(601, "wait")
			e.advance(mergeDefer)
			e.run()
			e.wantWrote()
			assert.ElementsMatch(t, []int64{e.session, 601}, e.told(wroteStop))
		})
	})
	t.Run("the owner merges after the stop", func(t *testing.T) {
		asked(t, func(t *testing.T, e *wroteEnv) {
			e.s.writes(e.session, "wait")
			e.advance(mergeDefer)
			e.run()
			e.wantWrote()
			e.set(func(g *fakeGH) { g.inUmb = true })
			e.advance(ownerMergeDefer)
			e.run()
			it := e.item(e.itemID)
			wantOutcome(t, it, OutcomeMerged)
			assert.Equal(t, db.WatchmanMergedByOwner, it.Rationale)
		})
	})
	t.Run("his word that it is merged, not there yet", func(t *testing.T) {
		asked(t, func(t *testing.T, e *wroteEnv) {
			e.s.writes(e.session, "wait")
			e.advance(mergeDefer)
			e.run()
			e.ask("check")
			e.run()
			assert.NotEmpty(t, e.wantWrote().OwnerMergeCard.NotLandedAt)
		})
	})
}

// A held "do not merge" goes whatever the setting is, and not once the approval
// it was about is over.
func TestMergeOwnerWrote_HeldStopLine(t *testing.T) {
	for _, over := range []bool{false, true} {
		t.Run(fmt.Sprint("over ", over), func(t *testing.T) {
			newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
				e.task()
				e.approve(false)
				e.s.writes(e.s.docs, "wait")
				e.deliver(askanswer.DeliverHeld)
				e.run()
				e.wantWrote()
				e.deliver(askanswer.DeliverSubmitted)
				want := 2
				if over {
					want = 1
					e.approvedRound(e.session, "h1")
					e.advance(ownerMergeDefer)
					e.run()
					wantOutcome(t, e.item(e.itemID), OutcomeSuperseded)
				}
				e.twin.DeliverHeld(t.Context())
				assert.Len(t, e.told(wroteStop), want)
			})
		})
	}
}

// A fix of CI or a conflict merges nothing: it is asked for as before.
func TestMergeOwnerWrote_AFixIsStillAskedFor(t *testing.T) {
	for _, live := range []bool{true, false} {
		t.Run(fmt.Sprint("live ", live), func(t *testing.T) {
			newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
				e.approve(false)
				e.s.writes(e.s.docs, "wait")
				e.failReads(true)
				e.port.live[e.session] = live
				e.gh.pr.Rollup = redCI()
				e.run()
				assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
				assert.Equal(t, 1, len(e.lines())+len(e.briefs))
				e.advance(mergeDefer)
				e.run()
				assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
			})
		})
	}
}

// ---- the umbrella into the default branch

// umbrellaMerge makes the item the umbrella's final merge, which has no session
// and another folder's item, and rests on the session's round.
func (e *wroteEnv) umbrellaMerge() (root int64) {
	e.t.Helper()
	root, mine, other := e.umbrellaSession()
	e.exec(`UPDATE targets SET status = 'done' WHERE id IN (?, ?)`, mine, other)
	e.exec(`UPDATE watchman_items SET ref_kind = 'target', ref_id = ?, session_id = NULL, target_id = ?, round_id = ? WHERE id = ?`, root, root, e.round, e.itemID)
	return root
}

func TestMergeOwnerWrote_TheUmbrella(t *testing.T) {
	// inner adds a session of a goal of its own under the umbrella.
	inner := func(e *wroteEnv, root int64) int64 {
		e.t.Helper()
		goal := e.newTarget(root)
		e.armTargetRow(goal)
		id := e.addSession("claude", e.newTarget(goal), 0)
		e.exec(`UPDATE targets SET status = 'done' WHERE parent_id IN (?, ?)`, root, goal)
		e.exec(`UPDATE terminal_sessions SET agent_session_id = NULL, title = 'Inner' WHERE id = ?`, id)
		time.Sleep(time.Second)
		e.s.converse(id, "inner-1")
		return id
	}
	for name, tc := range map[string]struct {
		before func(e *wroteEnv, root int64) int64
		after  func(e *wroteEnv, root, session int64)
		stops  bool
	}{
		"nothing written": {before: inner},
		"a line the approval read": {before: func(e *wroteEnv, root int64) int64 {
			id := inner(e, root)
			e.s.writes(id, "fine")
			return id
		}},
		"an inner goal": {before: inner, after: func(e *wroteEnv, _, id int64) { e.s.writes(id, "not into main yet") }, stops: true},
		"an inner goal, its session finished": {before: inner, after: func(e *wroteEnv, _, id int64) {
			e.s.writes(id, "not into main yet")
			e.exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, time.Now().UTC().Format(time.RFC3339), id)
		}, stops: true},
		"a session that joins with an older line": {before: func(e *wroteEnv, _ int64) int64 {
			id := e.addSession("claude", e.newTarget(0), 0)
			e.exec(`UPDATE terminal_sessions SET agent_session_id = NULL WHERE id = ?`, id)
			e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: id, ArmedAt: time.Now(), ArmedBy: "cli"}))
			time.Sleep(time.Second)
			e.s.converse(id, "late-1")
			e.s.writes(id, "not into main yet")
			return id
		}, after: func(e *wroteEnv, root, id int64) {
			e.exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, root, id)
		}, stops: true},
		"one that joins with none": {after: func(e *wroteEnv, root, _ int64) { inner(e, root) }},
	} {
		t.Run(name, func(t *testing.T) {
			newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
				root := e.umbrellaMerge()
				var session int64
				if tc.before != nil {
					session = tc.before(e, root)
				}
				e.approveRound(e.session, e.round, false)
				if tc.after != nil {
					tc.after(e, root, session)
				}
				e.run()
				if tc.stops {
					e.wantWrote()
				} else {
					e.wantMerged()
				}
			})
		})
	}
	// The item was queued for the workbench's home folder; the approvals are
	// found by the folder of the approving round.
	t.Run("queued for another folder", func(t *testing.T) {
		newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
			e.umbrellaMerge()
			e.s.writes(e.s.docs, "fine")
			e.approveRound(e.session, e.round, false)
			e.run()
			e.wantMerged()
		})
	})
	// The checkout still says develop is the default branch; GitHub says main.
	t.Run("the checkout's default branch is stale", func(t *testing.T) {
		newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
			root := e.umbrellaMerge()
			e.exec(`UPDATE targets SET branch = 'develop' WHERE branch = 'feature/x'`)
			e.exec(`UPDATE watchman_items SET question = 'develop' WHERE id = ?`, e.itemID)
			id := inner(e, root)
			run := e.twin.d.Run
			e.twin.d.Run = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
				if strings.HasSuffix(strings.Join(args, " "), "refs/remotes/origin/HEAD") {
					return []byte("origin/develop\n"), nil
				}
				return run(ctx, dir, name, args...)
			}
			e.approveRound(e.session, e.round, false)
			e.s.writes(id, "not into main yet")
			e.run()
			e.wantWrote()
		})
	})
}

// A set whose every read hangs: the pass ends within the set's own limit, as a
// failed read, with most of its lease left.
func TestMergeOwnerWrote_AHangingSetEndsInItsLimit(t *testing.T) {
	newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
		e.approve(false)
		e.s.turned(e.s.docs)
		e.s.l.before = func(string, int) error { time.Sleep(time.Hour); return nil }
		e.sync()
		start := time.Now()
		e.fixStartEnv.run()
		assert.LessOrEqual(t, time.Since(start), time.Minute)
		assert.Equal(t, 1, e.full(e.itemID).Attempts)
		e.wantNoMerge()
		time.Sleep(3 * time.Hour) // the readers end
	})
}

// The daemon stops while the lines are read before the typing: the request does
// not count as made, and the next process asks anew.
func TestMergeOwnerWrote_AStopWhileItReads(t *testing.T) {
	newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
		e.task()
		e.approve(false)
		ctx, stop := context.WithCancel(t.Context())
		e.port.onLive = func() {
			e.port.onLive = nil
			e.s.turned(e.s.docs)
			e.s.l.mu.Lock()
			defer e.s.l.mu.Unlock()
			e.s.l.before = func(string, int) error { stop(); return ctx.Err() }
		}
		e.sync()
		e.twin.RunOnce(ctx)
		e.twin.Wait()
		assert.Empty(t, e.toldToMerge())
		it := e.full(e.itemID)
		assert.Empty(t, it.FixHead)
		assert.Zero(t, it.FixRequests)
		e.failReads(false)
		e.advance(ReleaseBackoff)
		e.run()
		assert.Len(t, e.toldToMerge(), 1)
	})
}

// restart is a finished session that took the place of old, with the rows of its
// worktrees, handed over as old is, as a stall restart leaves it.
func (e *twinEnv) restart(old int64) int64 {
	e.t.Helper()
	id := e.addSession("claude", e.target, 0)
	for _, q := range []string{
		`UPDATE terminal_sessions SET agent_session_id = NULL, agent_state = NULL, agent_state_at = NULL, finished_at = '2026-12-31T10:00:00Z' WHERE id = ?1 AND ?2`,
		`INSERT INTO watchman_starts (target_id, cause, session_id, replaces_session_id, started_at, ok) SELECT target_id, 'restart', ?1, ?2, '2026-12-31T10:00:00Z', 1 FROM terminal_sessions WHERE id = ?1`,
		`UPDATE terminal_session_worktrees SET session_id = ?1 WHERE session_id = ?2`,
	} {
		_, err := e.db.Exec(q, id, old)
		e.must(err)
	}
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: id, ArmedAt: time.Now(), ArmedBy: "cli"}))
	return id
}

// The approved session is a helper whose parent, on the same branch, is over: a
// line in the parent or in another helper of his stops the merge too.
func TestMergeOwnerWrote_InTheParentOfAHelper(t *testing.T) {
	for name, c := range map[string]struct {
		where     func(lead, other int64) int64
		restarted bool
	}{
		"the parent":                             {func(lead, _ int64) int64 { return lead }, false},
		"another helper":                         {func(_, other int64) int64 { return other }, false},
		"the restarted parent":                   {func(lead, _ int64) int64 { return lead }, true},
		"another helper of the restarted parent": {func(_, other int64) int64 { return other }, true},
	} {
		t.Run(name, func(t *testing.T) {
			newWroteEnv(t, func(t *testing.T, e *wroteEnv) {
				lead := e.addSession("claude", e.target, 0)
				other := e.addSession("claude", e.target, lead)
				e.exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, lead, e.session)
				e.exec(`INSERT INTO terminal_session_worktrees (session_id, root, branch, first_at) VALUES (?, '/tmp/acme', ?, '2026-12-31T09:00:00.000Z')`, lead, e.full(e.itemID).Question)
				e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: lead, ArmedAt: time.Now(), ArmedBy: "cli"}))
				time.Sleep(time.Second)
				e.s.converse(lead, "lead-1")
				e.s.converse(other, "other-1")
				e.exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, time.Now().UTC().Format(time.RFC3339), lead)
				if c.restarted {
					e.restart(lead)
				}
				e.approve(false)
				e.s.writes(c.where(lead, other), "do not merge yet")
				e.run()
				e.wantWrote()
			})
		})
	}
}
