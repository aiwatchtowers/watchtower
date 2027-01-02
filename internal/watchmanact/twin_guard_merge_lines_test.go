package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/ownerlines"
	"watchtower/internal/sessionfeed"
)

const mergeWroteLine = "Watchman: the merge of pull request #48 waits for the owner: the owner wrote in this session after the last review. Continue with other work."

// mergeLinesEnv is the agent's own merge of task/export, with the transcripts of
// its session and of a sub-session, docs.
type mergeLinesEnv struct {
	*mergeCheckEnv
	s *setEnv
}

func newMergeLinesEnv(t *testing.T, test func(t *testing.T, e *mergeLinesEnv)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		e := &mergeLinesEnv{mergeCheckEnv: newMergeCheckEnv(t)}
		e.pr["headRefName"] = "task/export"
		e.s = &setEnv{reviewEnv: &reviewEnv{twinEnv: e.twinEnv}, convs: map[int64]string{},
			l: &sessionLines{entries: map[string][]sessionfeed.Entry{}, convs: map[int64][]string{}, gone: map[string]bool{}, reads: map[string]int{}}}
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

// check queues the agent's merge and runs its check once.
func (e *mergeLinesEnv) check() *db.WatchmanItem {
	e.t.Helper()
	e.clockIsReal()
	id := e.merge("acme/x")
	return e.again(id)
}

func (e *mergeLinesEnv) again(id int64) *db.WatchmanItem {
	e.t.Helper()
	e.clockIsReal()
	require.Equal(e.t, 1, e.run())
	it := e.full(id)
	return &it
}

func (e *mergeLinesEnv) wantPass() {
	e.t.Helper()
	assert.Equal(e.t, db.GuardByWatchman, e.check().PassBy)
}

// wantStop checks that the merge is the owner's for why, and returns the stop.
func (e *mergeLinesEnv) wantStop(why string) int64 {
	e.t.Helper()
	it := e.check()
	wantOutcome(e.t, *it, OutcomeParked)
	assert.Equal(e.t, why, it.Rationale)
	assert.Empty(e.t, it.PassBy)
	open, err := e.db.GuardStopOpen(context.Background(), it.ID, e.clock())
	e.must(err)
	assert.True(e.t, open)
	return it.ID
}

// approves is an approval of task/export at head in the work's checkout, with
// what its review read.
func (e *mergeLinesEnv) approves(owners bool, head string) {
	e.t.Helper()
	time.Sleep(time.Second)
	res, err := e.db.Exec(`INSERT INTO review_rounds (project_id, session_id, folder_root, base_sha, tree_sha, status, outcome, head_sha)
		VALUES (?, ?, '/tmp/acme', 'b', 't', 'sent', 'approved', ?)`, e.wb, e.session, head)
	e.must(err)
	round, err := res.LastInsertId()
	e.must(err)
	read, err := e.twin.d.OwnerLines.Unread(context.Background(), ownerlines.Place{WorkbenchID: e.wb, SessionID: e.session, FolderRoot: "/tmp/acme", Branch: "task/export"})
	e.must(err)
	if owners {
		read.ReadTo = map[int64]time.Time{e.session: time.Now().Truncate(time.Second)}
	} else {
		e.exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, question, state, outcome, round_id, created_at)
			VALUES (?, ?, 'review_code', 'round', ?, '', 'done', 'approved', ?, ?)`, e.wb, e.session, 5000+round, round, time.Now().UTC().Format(time.RFC3339))
	}
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		return db.SaveOwnerReadsTx(tx, round, e.wb, "/tmp/acme", "task/export", read.ReadTo)
	}))
	time.Sleep(time.Second)
}

func (e *mergeLinesEnv) landed() {
	time.Sleep(time.Second)
	e.exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, question, state, outcome, choice, created_at, decided_at)
		VALUES (?1, ?2, 'merge', 'round', 7000, 'task/export', 'done', 'merged', 'PR #40 into main', ?3, ?3)`, e.wb, e.session, time.Now().UTC().Format(time.RFC3339))
	time.Sleep(time.Second)
}

// allows is the owner's Allow once on stop id; it returns whether the pinned
// merge then has his pass.
func (e *mergeLinesEnv) allows(id int64) bool {
	e.t.Helper()
	time.Sleep(time.Second)
	e.clockIsReal()
	e.twin.ReadGuardPRs(context.Background())
	e.twin.Wait()
	_, _, err := AllowGuardStop(context.Background(), e.db, e.run48, func(string) error { return nil }, id, "", "", e.clock)
	e.must(err)
	state, err := e.db.TakeGuardPass(e.session, []string{MergePassKey(pinned48 + headOne)}, db.GuardByOwner, e.clock())
	e.must(err)
	time.Sleep(time.Second)
	return state.Passed
}

const wroteWhy = "the owner wrote in this session after the last review"

func TestGuardMerge_OwnerWrote(t *testing.T) {
	t.Run("no line", func(t *testing.T) {
		newMergeLinesEnv(t, func(t *testing.T, e *mergeLinesEnv) { e.wantPass() })
	})
	t.Run("no review at all", func(t *testing.T) {
		newMergeLinesEnv(t, func(t *testing.T, e *mergeLinesEnv) {
			e.s.writes(e.session, "wait with this one")
			e.wantStop(wroteWhy)
			assert.Equal(t, []string{mergeWroteLine}, e.lines())
			assert.Equal(t, 2, e.reads, "GitHub is asked first")
		})
	})
	t.Run("in a sub-session", func(t *testing.T) {
		newMergeLinesEnv(t, func(t *testing.T, e *mergeLinesEnv) {
			e.s.writes(e.s.docs, "wait with this one")
			e.wantStop(wroteWhy)
		})
	})
	for name, moment := range map[string]func(e *mergeLinesEnv){
		"Watchman's approval":  func(e *mergeLinesEnv) { e.approves(false, headOne) },
		"the owner's approval": func(e *mergeLinesEnv) { e.approves(true, headOne) },
		"an approval before":   func(e *mergeLinesEnv) { e.approves(true, headTwo) },
		"a merge that landed":  (*mergeLinesEnv).landed,
		"the owner's yes":      func(e *mergeLinesEnv) { e.allows(e.wantStop(wroteWhy)) },
	} {
		t.Run(name, func(t *testing.T) {
			newMergeLinesEnv(t, func(t *testing.T, e *mergeLinesEnv) {
				e.s.writes(e.s.docs, "start with the parser")
				moment(e)
				e.wantPass()
				e.s.writes(e.s.docs, "wait with this one")
				e.wantStop(wroteWhy)
			})
		})
	}
	t.Run("another session of the umbrella", func(t *testing.T) {
		newMergeLinesEnv(t, func(t *testing.T, e *mergeLinesEnv) {
			e.pr["headRefName"] = "feature/billing"
			e.exec(`UPDATE targets SET branch = 'feature/billing' WHERE id = ?`, e.target)
			other := e.addSession("claude", e.target, 0)
			e.exec(`UPDATE terminal_sessions SET agent_session_id = NULL WHERE id = ?`, other)
			e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: other, ArmedAt: time.Now(), ArmedBy: "cli"}))
			time.Sleep(time.Second)
			e.s.converse(other, "other-1")
			e.wantPass()
			e.s.writes(other, "do not merge the billing yet")
			e.pr["headRefName"] = "task/another"
			e.wantPass()
			e.pr["headRefName"] = "feature/billing"
			e.wantStop(wroteWhy)
		})
	})
}

func TestGuardMerge_TheOwnersYesLetsItThrough(t *testing.T) {
	newMergeLinesEnv(t, func(t *testing.T, e *mergeLinesEnv) {
		e.s.writes(e.session, "wait with this one")
		id := e.wantStop(wroteWhy)
		assert.True(t, e.allows(id))
	})
}

func TestGuardMerge_LinesUnread(t *testing.T) {
	fail := func(e *mergeLinesEnv, on bool) {
		e.s.l.mu.Lock()
		defer e.s.l.mu.Unlock()
		e.s.l.before = nil
		if on {
			e.s.l.before = func(string, int) error { return errors.New("disk") }
		}
	}
	t.Run("once", func(t *testing.T) {
		newMergeLinesEnv(t, func(t *testing.T, e *mergeLinesEnv) {
			fail(e, true)
			it := e.check()
			assert.Equal(t, "queued", it.State)
			assert.Equal(t, 1, it.Attempts)
			assert.Equal(t, db.GuardOwnerUnread, it.Error)
			fail(e, false)
			time.Sleep(guardMergeSoon)
			assert.Equal(t, db.GuardByWatchman, e.again(it.ID).PassBy)
		})
	})
	t.Run("three times", func(t *testing.T) {
		newMergeLinesEnv(t, func(t *testing.T, e *mergeLinesEnv) {
			fail(e, true)
			it := e.check()
			for range MaxAttempts - 1 {
				require.Equal(t, "queued", it.State)
				time.Sleep(guardMergeSoon)
				it = e.again(it.ID)
			}
			wantOutcome(t, *it, OutcomeAnswered)
			assert.Equal(t, []string{"deny", unreadText, db.GuardOwnerUnread, ""}, []string{it.Choice, it.Rationale, it.Error, it.PassBy})
			require.Len(t, e.lines(), 1)
			assert.Contains(t, e.lines()[0], unreadText)
			assert.Empty(t, e.ownerItems())
			fail(e, false)
			e.wantPass()
		})
	})
}

func TestGuardMerge_ConversationGone(t *testing.T) {
	const gone = "the conversation of “The docs” is gone; check that you did not ask to wait"
	lose := func(e *mergeLinesEnv) {
		e.s.l.mu.Lock()
		defer e.s.l.mu.Unlock()
		e.s.l.gone["docs-1"] = true
	}
	t.Run("only his approval settles it", func(t *testing.T) {
		newMergeLinesEnv(t, func(t *testing.T, e *mergeLinesEnv) {
			lose(e)
			e.wantStop(gone)
			e.s.converse(e.s.docs, "docs-2")
			e.s.writes(e.s.docs, "go on")
			id := e.wantStop(gone)
			assert.True(t, e.allows(id))
			e.wantStop(gone)
			e.approves(false, headOne)
			e.wantStop(gone)
			e.approves(true, headOne)
			e.wantPass()
		})
	})
	t.Run("his approval of this very head, a turn since", func(t *testing.T) {
		newMergeLinesEnv(t, func(t *testing.T, e *mergeLinesEnv) {
			e.approves(true, headOne)
			e.s.converse(e.s.docs, "docs-2")
			e.s.l.mu.Lock()
			e.s.l.gone["docs-2"] = true
			e.s.l.mu.Unlock()
			e.wantPass()
			e.approves(false, headOne)
			e.wantStop(gone)
		})
	})
	t.Run("a session not handed over", func(t *testing.T) {
		newMergeLinesEnv(t, func(t *testing.T, e *mergeLinesEnv) {
			e.pr["headRefName"] = "feature/billing"
			e.exec(`UPDATE targets SET branch = 'feature/billing' WHERE id = ?`, e.target)
			other := e.addSession("claude", e.target, 0)
			e.exec(`UPDATE terminal_sessions SET title = 'The notes' WHERE id = ?`, other)
			e.exec(`DELETE FROM watchman_arming WHERE scope = 'target'`)
			e.s.turned(other)
			e.wantStop("“The notes” is not handed to Watchman; check that you did not ask to wait there")
		})
	})
}

// A merge that is the owner's for another reason reads no line.
func TestGuardMerge_ThroughItsParentReadsNoLine(t *testing.T) {
	newMergeLinesEnv(t, func(t *testing.T, e *mergeLinesEnv) {
		e.s.writes(e.s.docs, "wait with this one")
		e.session = e.s.docs
		e.wantStop("this session is handed over through its parent only, and Watchman merges nothing for it")
		assert.Empty(t, e.s.l.reads)
	})
}
