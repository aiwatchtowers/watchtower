package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/workbenchfolders"
)

// startEnv is a twinEnv whose target is armed itself, with a fake clock and
// a scripted StartSession.
type startEnv struct {
	*twinEnv
	aborts   int // the triggers abort made
	now      time.Time
	startErr error
	calls    int
	live     map[int64]bool // the live sessions of the target (no rows: only LiveForTarget names them)
	nextSID  int64
	started  []int64 // the session ids StartSession returned
	// beforeLive runs inside LiveForTarget: the gap between canStart's arming
	// read and the claim.
	beforeLive func()
}

func newStartEnv(t *testing.T) *startEnv {
	t.Helper()
	e := &startEnv{twinEnv: newTwinEnv(t), now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	e.disarm()
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: e.now, ArmedBy: "cli"}))
	e.twin.d.Clock = func() time.Time { return e.now }
	e.live = map[int64]bool{}
	e.twin.d.StartSession = func(context.Context, int64, int64, string) (int64, error) {
		e.calls++
		if e.startErr != nil {
			return 0, e.startErr
		}
		e.nextSID++
		e.started = append(e.started, 500+e.nextSID)
		return 500 + e.nextSID, nil
	}
	e.twin.d.LiveForTarget = func(_ context.Context, _, except int64) ([]int64, error) {
		if e.beforeLive != nil {
			e.beforeLive()
		}
		var ids []int64
		for id := range e.live {
			if id != except {
				ids = append(ids, id)
			}
		}
		return ids, nil
	}
	return e
}

// parallel saves the project's parallel_sessions.
func (e *startEnv) parallel(value string) {
	e.t.Helper()
	_, err := db.SetWatchmanProjectSetting(e.db, e.wb, "parallel_sessions", value, e.now)
	e.must(err)
}

// rowOn is a session row bound to target, live only where a test says so.
func (e *startEnv) rowOn(target int64) int64 {
	e.t.Helper()
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		VALUES (?, 'claude', 's', '/tmp/acme', 'uuid', ?)`, e.wb, target)
	e.must(err)
	id, _ := res.LastInsertId()
	return id
}

// liveRows makes LiveForTarget the daemon's own check over ids, the sessions
// with a live run.
func (e *startEnv) liveRows(ids ...int64) {
	e.twin.d.LiveForTarget = func(ctx context.Context, root, except int64) ([]int64, error) {
		return TargetLive(ctx, e.db, func(_ context.Context, sid int64) (askanswer.LiveRun, bool, error) {
			return askanswer.LiveRun{}, slices.Contains(ids, sid), nil
		}, root, except)
	}
}

func (e *startEnv) req(item int64) StartReq {
	return StartReq{WorkbenchID: e.wb, TargetID: e.target, ItemID: item, Cause: db.WatchmanStartDrive, Brief: "go", CapCause: "next leaf"}
}

// start runs the start path and returns whether it started and its error.
func (e *startEnv) start(r StartReq) (bool, error) {
	e.t.Helper()
	ok, _, err := e.twin.startForTarget(context.Background(), r)
	return ok, err
}

// failStart is start for a path whose session start is made to fail: the
// request is not started and the failure is reported.
func (e *startEnv) failStart(r StartReq) {
	e.t.Helper()
	ok, err := e.start(r)
	assert.False(e.t, ok)
	assert.Error(e.t, err)
}

// mustStart is start for a path that does not fail: an error fails the test.
func (e *startEnv) mustStart(r StartReq) bool {
	e.t.Helper()
	ok, err := e.start(r)
	require.NoError(e.t, err)
	return ok
}

// mergeItem queues an open merge item to stand for a requester.
func (e *startEnv) mergeItem(ref int64) int64 {
	e.t.Helper()
	id, inserted, err := queueItem(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: e.target,
		Kind: "merge", RefKind: "round", RefID: ref})
	e.must(err)
	require.True(e.t, inserted)
	return id
}

// fill claims n starts of other causes an hour ago, so the target sits at n of
// the cap and none of them is still in flight.
func (e *startEnv) fill(n int) {
	e.t.Helper()
	for i := 0; i < n; i++ {
		_, ok, err := e.db.ClaimWatchmanStart(context.Background(),
			db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartRestart, StartedAt: e.now.Add(-time.Hour)}, MaxStartsPerDay, e.now.Add(-startWindow))
		e.must(err)
		require.True(e.t, ok)
	}
}

func (e *startEnv) driveCards(category string) []db.WatchmanItem {
	e.t.Helper()
	rows, err := e.db.Query(`SELECT id, ref_id, outcome, park_reason FROM watchman_items WHERE kind = 'drive' AND category = ? ORDER BY id`, category)
	e.must(err)
	defer func() { _ = rows.Close() }()
	var out []db.WatchmanItem
	for rows.Next() {
		var it db.WatchmanItem
		e.must(rows.Scan(&it.ID, &it.RefID, &it.Outcome, &it.ParkReason))
		out = append(out, it)
	}
	e.must(rows.Err())
	return out
}

// Three live sessions of the goal (parallel_sessions' default) refuse a
// start, two do not.
func TestStart_OneLivePerTarget(t *testing.T) {
	e := newStartEnv(t)
	e.live[77], e.live[78], e.live[79] = true, true, true
	assert.False(t, e.mustStart(e.req(0)))
	assert.Zero(t, e.calls)
	// A restart replaces its own session: that one does not count.
	r := e.req(0)
	r.Cause, r.Replacing = db.WatchmanStartRestart, 77
	assert.True(t, e.mustStart(r))
	assert.Equal(t, 1, e.calls)
	delete(e.live, 79)
	assert.True(t, e.mustStart(e.req(0)), "allowed at two")
	assert.Equal(t, 2, e.calls)
}

// With parallel_sessions = 1 a goal has one live session, as before the
// setting: one live anywhere in the subtree refuses every start but a
// restart's, whose own session is not asked about.
func TestStart_SettingOneIsTodaysBehaviour(t *testing.T) {
	t.Run("one live session", func(t *testing.T) {
		e := newStartEnv(t)
		e.parallel("1")
		e.live[77] = true
		assert.False(t, e.mustStart(e.req(0)))
		fix := e.req(0)
		fix.Cause = db.WatchmanStartFix
		assert.False(t, e.mustStart(fix))
		assert.Zero(t, e.calls)
		r := e.req(0)
		r.Cause, r.Replacing = db.WatchmanStartRestart, 77
		assert.True(t, e.mustStart(r))
		assert.Equal(t, 1, e.calls)
		delete(e.live, 77)
		assert.True(t, e.mustStart(e.req(0)))
	})
	t.Run("on a sibling leaf", func(t *testing.T) {
		e := newStartEnv(t)
		e.parallel("1")
		l1, l2 := e.leafUnder(e.target, "leaf 1"), e.leafUnder(e.target, "leaf 2")
		e.liveRows(e.rowOn(l2))
		r := e.req(0)
		r.TargetID = l1
		assert.False(t, e.mustStart(r))
		assert.Zero(t, e.calls)
	})
	t.Run("under an armed child", func(t *testing.T) {
		e := newStartEnv(t)
		e.parallel("1")
		l1, c := e.leafUnder(e.target, "leaf 1"), e.leafUnder(e.target, "child")
		cl := e.leafUnder(c, "child's leaf")
		e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: c, ArmedAt: e.now, ArmedBy: "cli"}))
		e.liveRows(e.rowOn(cl))
		for _, target := range []int64{l1, cl} {
			r := e.req(0)
			r.TargetID = target
			assert.False(t, e.mustStart(r))
		}
		assert.Zero(t, e.calls)
	})
	t.Run("the drive", func(t *testing.T) {
		for _, onLeaf := range []bool{false, true} {
			e := newDriveEnv(t)
			_, err := db.SetWatchmanProjectSetting(e.db, e.wb, "parallel_sessions", "1", e.now())
			e.must(err)
			on := e.target
			if leaf := e.leaf("next", "todo"); onLeaf {
				on = leaf
			}
			live := e.newSession(on)
			e.drive()
			e.wantStarts()
			e.finishSession(live)
			e.drive()
			e.drive()
			e.wantStarts(e.group())
		}
	})
	t.Run("a fix session", func(t *testing.T) {
		e := newFixStartEnv(t)
		_, err := db.SetWatchmanProjectSetting(e.db, e.wb, "parallel_sessions", "1", e.now())
		e.must(err)
		e.live[900] = true
		e.run()
		assert.Empty(t, e.briefs)
		e.wantQueued(e.itemID, StartRetryAfter)
		e.live[900] = false
		e.advance(StartRetryAfter)
		e.run()
		assert.Len(t, e.briefs, 1)
	})
}

// While parallel_sessions cannot be read nothing starts and no try is spent; a
// restart, which it never limits, goes on.
func TestStart_SettingUnreadStartsNothing(t *testing.T) {
	e := newStartEnv(t)
	_, err := e.db.Exec(`ALTER TABLE watchman_project_settings RENAME TO held`)
	e.must(err)
	assert.False(t, e.mustStart(e.req(0)))
	assert.Zero(t, e.calls)
	r := e.req(0)
	r.Cause, r.Replacing = db.WatchmanStartRestart, 77
	assert.True(t, e.mustStart(r))
	_, err = e.db.Exec(`ALTER TABLE held RENAME TO watchman_project_settings`)
	e.must(err)
	assert.True(t, e.mustStart(e.req(0)))
	assert.Equal(t, 2, e.calls)
}

// Another process takes the last place between the live look and the claim:
// the claim refuses, with no card and nothing left behind.
func TestStart_AtLimitInTheClaimNoStartNoCard(t *testing.T) {
	e := newStartEnv(t)
	e.parallel("1")
	e.beforeLive = func() { e.rowOn(e.target) }
	_, err := e.db.Exec(`UPDATE terminal_sessions SET finished_at = '2026-12-01T10:00:00Z'`)
	e.must(err)
	item := e.mergeItem(1)
	assert.False(t, e.mustStart(e.req(item)))
	assert.Zero(t, e.calls)
	n, err := e.db.CountWatchmanStarts(e.target, e.now.Add(-startWindow))
	e.must(err)
	assert.Zero(t, n)
	assert.Empty(t, e.driveCards(db.WatchmanCardCap))
	assert.Equal(t, "", e.item(item).Outcome, "the item is left open")
}

func TestDrive_CapHitParksOnceWithCause(t *testing.T) {
	e := newStartEnv(t)
	for i := 0; i < MaxStartsPerDay; i++ {
		require.True(t, e.mustStart(e.req(0)), "start %d", i)
	}
	item := e.mergeItem(1)
	r := e.req(item)
	r.CapCause = "the next leaf"
	assert.False(t, e.mustStart(r), "one more start is refused")
	assert.Equal(t, MaxStartsPerDay, e.calls)
	cards := e.driveCards(db.WatchmanCardCap)
	require.Len(t, cards, 1)
	assert.Equal(t, "parked", cards[0].Outcome)
	assert.Equal(t, "the target keeps restarting — last cause: the next leaf", cards[0].ParkReason)
	assert.Equal(t, "superseded", e.item(item).Outcome)

	second := e.mergeItem(2)
	assert.False(t, e.mustStart(e.req(second)))
	assert.Len(t, e.driveCards(db.WatchmanCardCap), 1, "a second cap hit the same day adds no card")
	assert.Equal(t, "superseded", e.item(second).Outcome)
}

func TestStart_DisarmedTargetNoStart(t *testing.T) {
	e := newStartEnv(t)
	_, err := e.db.DeleteWatchmanArming("target", e.target)
	e.must(err)
	assert.False(t, e.mustStart(e.req(0)))
	assert.Zero(t, e.calls)
	n, err := e.db.CountWatchmanStarts(e.target, e.now.Add(-startWindow))
	e.must(err)
	assert.Zero(t, n, "a disarmed target claims nothing")
}

// The owner takes the target back after canStart said yes: the start path
// re-checks the arming and claims nothing.
func TestStart_DisarmedAfterCanStartNoStart(t *testing.T) {
	e := newStartEnv(t)
	ok, err := e.twin.canStart(context.Background(), e.req(0))
	e.must(err)
	require.True(t, ok)
	_, err = e.db.DeleteWatchmanArming("target", e.target)
	e.must(err)
	assert.False(t, e.mustStart(e.req(0)))
	assert.Zero(t, e.calls)
}

// A restart is not refused by the count, however many other sessions are
// live; the retry rule still holds it inside 10 minutes of a failed one.
func TestStart_SecondLiveSessionBlocksARestart(t *testing.T) {
	e := newStartEnv(t)
	for id := int64(77); id < 81; id++ {
		e.live[id] = true
	}
	r := e.req(0)
	r.Cause, r.Replacing = db.WatchmanStartRestart, 77
	e.startErr = errors.New("boom")
	e.failStart(r)
	e.startErr = nil
	e.now = e.now.Add(StartRetryAfter - time.Second)
	assert.False(t, e.mustStart(r), "the retry rule")
	assert.Equal(t, 1, e.calls)
	e.now = e.now.Add(time.Second)
	assert.True(t, e.mustStart(r))
	assert.Equal(t, 2, e.calls)
}

// The owner takes the target back after canStart read the arming, in the
// gap before the claim: nothing starts, no claim and no card.
func TestStart_DisarmBetweenCanStartAndClaim(t *testing.T) {
	e := newStartEnv(t)
	e.beforeLive = func() {
		_, err := e.db.DeleteWatchmanArming("target", e.target)
		e.must(err)
	}
	item := e.mergeItem(1)
	assert.False(t, e.mustStart(e.req(item)))
	assert.Zero(t, e.calls)
	n, err := e.db.CountWatchmanStarts(e.target, e.now.Add(-startWindow))
	e.must(err)
	assert.Zero(t, n)
	assert.Empty(t, e.driveCards(db.WatchmanCardCap))
	assert.Empty(t, e.driveCards(db.WatchmanCardStartFailed))
	assert.Equal(t, "", e.item(item).Outcome, "the item is left open")
}

// A disarm at the cap writes no cap card either.
func TestStart_DisarmedAtCapWritesNoCard(t *testing.T) {
	e := newStartEnv(t)
	e.fill(MaxStartsPerDay)
	e.beforeLive = func() {
		_, err := e.db.DeleteWatchmanArming("target", e.target)
		e.must(err)
	}
	assert.False(t, e.mustStart(e.req(0)))
	assert.Empty(t, e.driveCards(db.WatchmanCardCap))
}

// Failures older than a day still count toward the request's three tries.
func TestStart_RetriesCountOverTheRequestsLifetime(t *testing.T) {
	e := newStartEnv(t)
	item := e.mergeItem(1)
	old := e.now.Add(-48 * time.Hour)
	for i := 0; i < 2; i++ {
		_, ok, err := e.db.ClaimWatchmanStart(context.Background(),
			db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartDrive, ItemID: item, StartedAt: old.Add(time.Duration(i) * time.Hour)},
			MaxStartsPerDay, old)
		e.must(err)
		require.True(t, ok)
	}
	e.startErr = errors.New("boom")
	e.mustStart(e.req(item))
	assert.Equal(t, 1, e.calls)
	require.Len(t, e.driveCards(db.WatchmanCardStartFailed), 1, "the third failure writes the card")
}

// The daemon died after the third failed claim, before its card: the next
// pass writes the card once and starts nothing.
func TestStart_CrashBeforeFinalCardWritesItNextPass(t *testing.T) {
	e := newStartEnv(t)
	item := e.mergeItem(1)
	for i := 0; i < MaxAttempts; i++ {
		_, ok, err := e.db.ClaimWatchmanStart(context.Background(),
			db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartDrive, ItemID: item, StartedAt: e.now.Add(-time.Hour)},
			MaxStartsPerDay, e.now.Add(-startWindow))
		e.must(err)
		require.True(t, ok)
	}
	assert.False(t, e.mustStart(e.req(item)))
	assert.Zero(t, e.calls)
	cards := e.driveCards(db.WatchmanCardStartFailed)
	require.Len(t, cards, 1)
	assert.Equal(t, "starting the next session: "+unconfirmedStart, cards[0].ParkReason)
	assert.Equal(t, "superseded", e.item(item).Outcome)
	assert.False(t, e.mustStart(e.req(item)))
	assert.Len(t, e.driveCards(db.WatchmanCardStartFailed), 1, "once")
}

// Two cap hits at once: one card, both requesters settled.
func TestStart_ConcurrentCapHitsWriteOneCard(t *testing.T) {
	e := newStartEnv(t)
	e.fill(MaxStartsPerDay)
	a, b := e.mergeItem(1), e.mergeItem(2)
	var wg sync.WaitGroup
	for _, id := range []int64{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.twin.parkCap(context.Background(), e.req(id), e.now)
			require.NoError(t, err)
		}()
	}
	wg.Wait()
	assert.Len(t, e.driveCards(db.WatchmanCardCap), 1)
	assert.Equal(t, "superseded", e.item(a).Outcome)
	assert.Equal(t, "superseded", e.item(b).Outcome)
}

func TestStart_FailedStartRetriesAfter10mThenParks(t *testing.T) {
	e := newStartEnv(t)
	item := e.mergeItem(1)
	e.startErr = errors.New("boom")
	r := e.req(item)

	ok, _, err := e.twin.startForTarget(context.Background(), r)
	assert.False(t, ok)
	assert.Error(t, err, "a failure with tries left is reported")
	assert.Equal(t, 1, e.calls)

	e.now = e.now.Add(StartRetryAfter - time.Second)
	assert.False(t, e.mustStart(r), "no retry before 10 minutes")
	assert.Equal(t, 1, e.calls)

	e.now = e.now.Add(time.Second)
	e.failStart(r)
	assert.Equal(t, 2, e.calls)
	assert.Empty(t, e.driveCards(db.WatchmanCardStartFailed))

	e.now = e.now.Add(StartRetryAfter)
	ok, _, err = e.twin.startForTarget(context.Background(), r)
	assert.False(t, ok)
	assert.NoError(t, err, "the final failure ends in a card")
	assert.Equal(t, 3, e.calls)
	cards := e.driveCards(db.WatchmanCardStartFailed)
	require.Len(t, cards, 1)
	assert.Equal(t, "parked", cards[0].Outcome)
	assert.Equal(t, "starting the next session: boom", cards[0].ParkReason)
	assert.Equal(t, "superseded", e.item(item).Outcome)

	e.now = e.now.Add(time.Hour)
	assert.False(t, e.mustStart(r), "retries are spent")
	assert.Equal(t, 3, e.calls)
	assert.Len(t, e.driveCards(db.WatchmanCardStartFailed), 1)
}

func TestStart_CapCheckedBeforeRetryPark(t *testing.T) {
	e := newStartEnv(t)
	e.fill(MaxStartsPerDay - 2)
	item := e.mergeItem(1)
	e.startErr = errors.New("boom")
	r := e.req(item)
	r.Cause = db.WatchmanStartFix
	e.failStart(r) // the last but one start fails
	e.now = e.now.Add(StartRetryAfter)
	e.failStart(r) // the last fails: the cap is reached before a third try
	e.now = e.now.Add(StartRetryAfter)
	assert.False(t, e.mustStart(r))
	assert.Equal(t, 2, e.calls)
	assert.Len(t, e.driveCards(db.WatchmanCardCap), 1)
	assert.Empty(t, e.driveCards(db.WatchmanCardStartFailed), "a target at the cap never gets a start-failure card for the same cause")
	assert.Equal(t, "superseded", e.item(item).Outcome)
}

func TestStart_FailParkParksRequestingItemOnly(t *testing.T) {
	e := newStartEnv(t)
	item := e.mergeItem(1)
	e.startErr = errors.New("boom")
	r := e.req(item)
	r.Cause, r.FailPark = db.WatchmanStartFix, "the PR could not be fixed: lint"
	for i := 0; i < MaxAttempts; i++ {
		_, err := e.start(r)
		if i < MaxAttempts-1 {
			assert.Error(t, err)
		} else {
			assert.NoError(t, err, "the last try gives up and parks instead of reporting")
		}
		e.now = e.now.Add(StartRetryAfter)
	}
	assert.Equal(t, MaxAttempts, e.calls)
	got := e.item(item)
	assert.Equal(t, "parked", got.Outcome)
	assert.Equal(t, "the PR could not be fixed: lint (the session did not start: boom)", got.ParkReason)
	assert.Empty(t, e.driveCards(db.WatchmanCardStartFailed))
	assert.Empty(t, e.driveCards(db.WatchmanCardCap))
}

func TestStart_CapCardAfterStartFailureSameDay(t *testing.T) {
	e := newStartEnv(t)
	e.startErr = errors.New("boom")
	failing := e.req(0)
	for i := 0; i < MaxAttempts; i++ {
		_, err := e.start(failing)
		if i < MaxAttempts-1 {
			assert.Error(t, err)
		} else {
			assert.NoError(t, err, "the last try gives up and cards instead of reporting")
		}
		e.now = e.now.Add(StartRetryAfter)
	}
	require.Len(t, e.driveCards(db.WatchmanCardStartFailed), 1)
	e.fill(MaxStartsPerDay - MaxAttempts)

	item := e.mergeItem(1)
	r := e.req(item)
	r.Cause = db.WatchmanStartFix
	assert.False(t, e.mustStart(r))
	require.Len(t, e.driveCards(db.WatchmanCardCap), 1, "the failure card does not suppress the cap card")
	assert.Equal(t, "superseded", e.item(item).Outcome)
}

func TestStart_CardsAreSeparateRows(t *testing.T) {
	e := newStartEnv(t)
	e.fill(MaxStartsPerDay)
	// A cap card from yesterday, outside the window.
	yesterday := e.now.Add(-25 * time.Hour)
	_, err := e.db.ParkWatchmanStartCard(context.Background(), db.WatchmanStartCard{WorkbenchID: e.wb, TargetID: e.target, RefID: -1,
		Category: db.WatchmanCardCap, ParkReason: "the target keeps restarting — last cause: old"}, yesterday)
	e.must(err)
	assert.False(t, e.mustStart(e.req(0)), "today's cap hit")
	// The "Target finished" entry: ref ('target', T).
	_, err = e.db.Exec(`INSERT INTO watchman_items (workbench_id, target_id, kind, ref_kind, ref_id, state, outcome, category, created_at)
		VALUES (?, ?, 'drive', 'target', ?, 'done', 'parked', 'finished', ?)`, e.wb, e.target, e.target, e.now.Format(time.RFC3339))
	e.must(err)
	var n int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE kind = 'drive' AND target_id = ?`, e.target).Scan(&n))
	assert.Equal(t, 3, n)
	assert.Len(t, e.driveCards(db.WatchmanCardCap), 2)
}

// The daemon died between the claim and the start: the orphan claim counts
// toward the cap and the retry rule, so a restart does not start at once.
func TestStart_ClaimWithoutStartCountsAfterRestart(t *testing.T) {
	e := newStartEnv(t)
	_, ok, err := e.db.ClaimWatchmanStart(context.Background(),
		db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartDrive, StartedAt: e.now}, MaxStartsPerDay, e.now.Add(-startWindow))
	e.must(err)
	require.True(t, ok)
	assert.False(t, e.mustStart(e.req(0)), "the retry rule applies to the orphan claim")
	assert.Zero(t, e.calls)
	e.now = e.now.Add(StartRetryAfter)
	assert.True(t, e.mustStart(e.req(0)))
}

func TestStart_SuccessMarksTheStartMade(t *testing.T) {
	e := newStartEnv(t)
	require.True(t, e.mustStart(e.req(0)))
	var ok int
	var sid int64
	e.must(e.db.QueryRow(`SELECT ok, session_id FROM watchman_starts WHERE target_id = ?`, e.target).Scan(&ok, &sid))
	assert.Equal(t, 1, ok)
	require.Len(t, e.started, 1)
	assert.Equal(t, e.started[0], sid, "the session StartSession made is recorded")
}

// A disarm between canStart's arming read and the recovery's transaction
// writes no card and leaves the item as it was (card path and FailPark path).
func TestStart_DisarmBeforeRecoveryWritesNothing(t *testing.T) {
	for _, failPark := range []string{"", "the PR could not be fixed: lint"} {
		e := newStartEnv(t)
		item := e.mergeItem(1)
		for i := 0; i < MaxAttempts; i++ {
			_, ok, err := e.db.ClaimWatchmanStart(context.Background(),
				db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartDrive, ItemID: item, StartedAt: e.now.Add(-time.Hour)},
				MaxStartsPerDay, e.now.Add(-startWindow))
			e.must(err)
			require.True(t, ok)
		}
		e.beforeLive = func() {
			_, err := e.db.DeleteWatchmanArming("target", e.target)
			e.must(err)
		}
		r := e.req(item)
		r.FailPark = failPark
		assert.False(t, e.mustStart(r))
		assert.Empty(t, e.driveCards(db.WatchmanCardStartFailed), "failPark %q", failPark)
		assert.Equal(t, "", e.item(item).Outcome, "the item is untouched (failPark %q)", failPark)
	}
}

func TestStart_FailParkRecoveryUsesUnconfirmedWording(t *testing.T) {
	e := newStartEnv(t)
	item := e.mergeItem(1)
	for i := 0; i < MaxAttempts; i++ {
		_, ok, err := e.db.ClaimWatchmanStart(context.Background(),
			db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartFix, ItemID: item, StartedAt: e.now.Add(-time.Hour)},
			MaxStartsPerDay, e.now.Add(-startWindow))
		e.must(err)
		require.True(t, ok)
	}
	r := e.req(item)
	r.Cause, r.FailPark = db.WatchmanStartFix, "the PR could not be fixed: lint"
	assert.False(t, e.mustStart(r))
	got := e.item(item)
	assert.Equal(t, "parked", got.Outcome)
	assert.Equal(t, "the PR could not be fixed: lint ("+unconfirmedStart+")", got.ParkReason)
}

// leafUnder makes a sub-target of parent on the env's workbench.
func (e *startEnv) leafUnder(parent int64, title string) int64 {
	e.t.Helper()
	return db.SeedTestWorkbenchTarget(e.t, e.db, e.wb, sql.NullInt64{Int64: parent, Valid: true}, title)
}

// seedStarts writes n starts claimed an hour ago, spread over targets in turn.
func (e *startEnv) seedStarts(n int, targets ...int64) {
	e.t.Helper()
	for i := 0; i < n; i++ {
		_, err := e.db.Exec(`INSERT INTO watchman_starts (target_id, cause, started_at) VALUES (?, 'restart', ?)`,
			targets[i%len(targets)], e.now.Add(-time.Hour).UTC().Format(time.RFC3339))
		e.must(err)
	}
}

func (e *startEnv) capCardTargets() []int64 {
	e.t.Helper()
	rows, err := e.db.Query(`SELECT target_id FROM watchman_items WHERE kind = 'drive' AND category = ? ORDER BY id`, db.WatchmanCardCap)
	e.must(err)
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		e.must(rows.Scan(&id))
		out = append(out, id)
	}
	e.must(rows.Err())
	return out
}

// A start on leaf L1 of armed R while three sessions live on its sibling L2:
// the live check asks about R's subtree, so nothing starts. A restart there
// asks too, and starts.
func TestStart_SiblingLeafLiveBlocksRestart(t *testing.T) {
	e := newStartEnv(t)
	l1, l2 := e.leafUnder(e.target, "leaf 1"), e.leafUnder(e.target, "leaf 2")
	var asked []int64
	e.twin.d.LiveForTarget = func(_ context.Context, target, _ int64) ([]int64, error) {
		asked = append(asked, target)
		// The live sessions are on L2: visible from L2 and from R.
		if target == l2 || target == e.target {
			return []int64{600, 601, 602}, nil
		}
		return nil, nil
	}
	r := e.req(0)
	r.TargetID, r.Cause = l1, db.WatchmanStartFix
	ok, err := e.twin.canStart(context.Background(), r)
	require.NoError(t, err)
	assert.False(t, ok)
	assert.False(t, e.mustStart(r))
	assert.Zero(t, e.calls)
	assert.Equal(t, []int64{e.target, e.target}, asked, "the live check runs on the armed root")
	r.Cause, r.Replacing = db.WatchmanStartRestart, 77
	assert.True(t, e.mustStart(r))
	assert.Equal(t, 1, e.calls)
}

// A day's starts split over R and L1 cap a fix start on L2, with one cap card on R.
func TestStart_CapSharedAcrossLeaves(t *testing.T) {
	e := newStartEnv(t)
	l1, l2 := e.leafUnder(e.target, "leaf 1"), e.leafUnder(e.target, "leaf 2")
	e.seedStarts(MaxStartsPerDay, e.target, l1)
	item := e.mergeItem(1)
	r := e.req(item)
	r.TargetID, r.Cause = l2, db.WatchmanStartFix
	assert.False(t, e.mustStart(r))
	assert.Zero(t, e.calls)
	assert.Equal(t, []int64{e.target}, e.capCardTargets(), "one cap card, keyed on the armed root")
	assert.Equal(t, "superseded", e.item(item).Outcome)

	r2 := e.req(e.mergeItem(2))
	r2.TargetID, r2.Cause = l1, db.WatchmanStartRestart
	assert.False(t, e.mustStart(r2))
	assert.Len(t, e.capCardTargets(), 1, "a cap hit on a sibling leaf the same day adds no card")
}

// D3: R and its child C both armed; R's spent budget does not block C's leaf.
func TestStart_NestedArmedKeepsOwnBudget(t *testing.T) {
	e := newStartEnv(t)
	l1 := e.leafUnder(e.target, "leaf 1")
	c := e.leafUnder(e.target, "child")
	cl := e.leafUnder(c, "child's leaf")
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: c, ArmedAt: e.now, ArmedBy: "cli"}))
	e.seedStarts(MaxStartsPerDay, e.target, l1)
	r := e.req(0)
	r.TargetID = cl
	assert.True(t, e.mustStart(r))
	assert.Equal(t, 1, e.calls)
	assert.Empty(t, e.capCardTargets())
}

// The armed-ancestor read fails: no start, no card, the error is returned.
func TestStart_ArmedAncestorReadErrorNoStart(t *testing.T) {
	e := newStartEnv(t)
	l1 := e.leafUnder(e.target, "leaf 1")
	e.seedStarts(MaxStartsPerDay, e.target)
	_, err := e.db.Exec(`DROP TABLE watchman_arming`)
	e.must(err)
	r := e.req(e.mergeItem(1))
	r.TargetID = l1
	ok, _, err := e.twin.startForTarget(context.Background(), r)
	require.Error(t, err)
	assert.False(t, ok)
	assert.Zero(t, e.calls)
	assert.Empty(t, e.capCardTargets())
}

// L1 moves under another armed root between the resolve and the claim: the
// claim refuses ("moved"), nothing starts, no card; the next pass counts
// under the new root.
func TestStart_MovedBetweenResolveAndClaimNoStart(t *testing.T) {
	e := newStartEnv(t)
	l1 := e.leafUnder(e.target, "leaf 1")
	r2 := db.SeedTestWorkbenchTarget(t, e.db, e.wb, sql.NullInt64{}, "root 2")
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: r2, ArmedAt: e.now, ArmedBy: "cli"}))
	e.beforeLive = func() {
		_, err := e.db.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, r2, l1)
		e.must(err)
		e.beforeLive = nil
	}
	r := e.req(0)
	r.TargetID = l1
	ok, _, err := e.twin.startForTarget(context.Background(), r)
	require.ErrorIs(t, err, errStartStale, "a retryable deferral, not a refusal")
	assert.False(t, ok)
	assert.Zero(t, e.calls)
	assert.Empty(t, e.capCardTargets())
	n, err := e.db.CountWatchmanStartsUnder(r2, e.now.Add(-startWindow))
	require.NoError(t, err)
	assert.Zero(t, n, "R2 is not charged")

	assert.True(t, e.mustStart(r), "the next pass resolves R2")
	n, err = e.db.CountWatchmanStartsUnder(r2, e.now.Add(-startWindow))
	require.NoError(t, err)
	assert.Equal(t, 1, n)
}

// D3: the live check reads the nearest armed target's whole subtree. Three
// sessions live under armed child C defer a start on R's other leaf (C is
// in R's subtree) and one on C's own leaf (same nearest armed target, C);
// nothing launches.
func TestStart_LiveInArmedChildBlocksParent(t *testing.T) {
	e := newStartEnv(t)
	l1 := e.leafUnder(e.target, "leaf 1")
	c := e.leafUnder(e.target, "child")
	cl := e.leafUnder(c, "child's leaf")
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: c, ArmedAt: e.now, ArmedBy: "cli"}))
	onC := []int64{e.rowOn(cl), e.rowOn(cl), e.rowOn(cl)}
	e.liveRows(onC...)
	r := e.req(0)
	r.TargetID = l1
	assert.False(t, e.mustStart(r), "R's leaf waits for the sessions under armed C")
	r.TargetID = cl
	assert.False(t, e.mustStart(r), "C's own leaf waits too")
	assert.Zero(t, e.calls)
	assert.Empty(t, e.capCardTargets())
	e.liveRows(onC[:2]...) // one of them exited
	r.TargetID = l1
	assert.True(t, e.mustStart(r), "two live leave a place")
}

// D3 the other way: a day's starts under armed child C do not spend R's budget.
func TestStart_ArmedChildBudgetIsNotParents(t *testing.T) {
	e := newStartEnv(t)
	l1 := e.leafUnder(e.target, "leaf 1")
	c := e.leafUnder(e.target, "child")
	cl := e.leafUnder(c, "child's leaf")
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: c, ArmedAt: e.now, ArmedBy: "cli"}))
	e.seedStarts(MaxStartsPerDay, cl)
	r := e.req(0)
	r.TargetID = l1
	assert.True(t, e.mustStart(r))
	assert.Equal(t, 1, e.calls)
	assert.Empty(t, e.capCardTargets())
}

// A leaf moved under another armed target while its start is launching: a
// second start for it waits for the first (the leaf's own lock).
func TestStart_LeafMovedDuringLaunchNoDuplicate(t *testing.T) {
	e := newStartEnv(t)
	l1 := e.leafUnder(e.target, "leaf 1")
	r2 := db.SeedTestWorkbenchTarget(t, e.db, e.wb, sql.NullInt64{}, "root 2")
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: r2, ArmedAt: e.now, ArmedBy: "cli"}))
	r := e.req(0)
	r.TargetID = l1
	var second bool
	launches := 0
	e.twin.d.StartSession = func(context.Context, int64, int64, string) (int64, error) {
		launches++
		if launches == 1 {
			_, err := e.db.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, r2, l1)
			e.must(err)
			fix := r
			fix.Cause = db.WatchmanStartFix // its own retry key: only the lock can refuse it
			second = e.mustStart(fix)
		}
		return 500 + int64(launches), nil
	}
	assert.True(t, e.mustStart(r))
	assert.False(t, second, "the second start for the leaf waits for the first")
	assert.Equal(t, 1, launches)
}

// D3: a nested armed target checks its own nearest armed target only. Armed
// parent R's sessions are live on R itself and on its leaf L1 (outside C's
// subtree), three in all: a start on a leaf of armed child C does not wait for them,
// while a start on R's other leaf L2 does.
func TestStart_LiveInArmedParentDoesNotBlockChild(t *testing.T) {
	e := newStartEnv(t)
	l1 := e.leafUnder(e.target, "leaf 1")
	l2 := e.leafUnder(e.target, "leaf 2")
	c := e.leafUnder(e.target, "child")
	cl := e.leafUnder(c, "child's leaf")
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: c, ArmedAt: e.now, ArmedBy: "cli"}))
	e.liveRows(e.session, e.rowOn(l1), e.rowOn(l1)) // the first is bound to R itself
	r := e.req(0)
	r.TargetID = l2
	assert.False(t, e.mustStart(r), "R's other leaf waits for R's live sessions")
	assert.Zero(t, e.calls)
	r.TargetID, r.Cause = cl, db.WatchmanStartFix
	assert.True(t, e.mustStart(r), "C's leaf starts beside them")
	assert.Equal(t, 1, e.calls)
	assert.Empty(t, e.capCardTargets())
}

// D3: armed C is moved under another armed target (R3) between the live
// check and the claim. Its nearest armed target is still C, so the claim is
// made and the start launches; only C was checked.
func TestStart_NewArmedParentAboveNearestStillStarts(t *testing.T) {
	e := newStartEnv(t)
	c := e.leafUnder(e.target, "child")
	cl := e.leafUnder(c, "child's leaf")
	r3 := db.SeedTestWorkbenchTarget(t, e.db, e.wb, sql.NullInt64{}, "root 3")
	for _, id := range []int64{c, r3} {
		e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: id, ArmedAt: e.now, ArmedBy: "cli"}))
	}
	var asked []int64
	e.twin.d.LiveForTarget = func(_ context.Context, target, _ int64) ([]int64, error) {
		asked = append(asked, target)
		if len(asked) == 1 { // the gap between the live check and the claim
			_, err := e.db.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, r3, c)
			e.must(err)
		}
		if target == r3 { // R3 is at the limit
			return []int64{700, 701, 702}, nil
		}
		return nil, nil
	}
	r := e.req(0)
	r.TargetID, r.Cause = cl, db.WatchmanStartFix
	assert.True(t, e.mustStart(r))
	assert.Equal(t, 1, e.calls)
	assert.Equal(t, []int64{c}, asked)
	n, err := e.db.CountWatchmanStartsUnder(c, e.now.Add(-startWindow))
	e.must(err)
	assert.Equal(t, 1, n, "charged to C")
}

// M2: an armed parent cycle gets no automatic start.
func TestStart_CyclicAncestryNoStart(t *testing.T) {
	e := newStartEnv(t)
	x := db.SeedTestWorkbenchTarget(t, e.db, e.wb, sql.NullInt64{}, "A")
	y := e.leafUnder(x, "B")
	_, err := e.db.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, y, x)
	e.must(err)
	for _, id := range []int64{x, y} {
		e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: id, ArmedAt: e.now, ArmedBy: "cli"}))
	}
	for _, id := range []int64{x, y} {
		r := e.req(0)
		r.TargetID = id
		ok, err := e.twin.canStart(context.Background(), r)
		require.NoError(t, err)
		assert.False(t, ok)
		assert.False(t, e.mustStart(r))
	}
	assert.Zero(t, e.calls)
}

// A start error with git's words in it (sessionstart's unattended worktree
// refusal, a logredact.DetailError) reaches the owner's card whole, while
// the error the caller logs fingerprints them (FILES-01, #2568).
func TestStart_FailedStartCardKeepsTheFullReason(t *testing.T) {
	e := newStartEnv(t)
	item := e.mergeItem(1)
	e.startErr = logredact.Errorf("the session's worktree could not be made: %s", logredact.Text("/planted-dir/planted-file"))
	r := e.req(item)
	ok, _, err := e.twin.startForTarget(context.Background(), r)
	assert.False(t, ok)
	require.Error(t, err)
	assert.NotContains(t, fmt.Sprintf("%v", err), "planted", "the logged form")
	for i := 1; i < MaxAttempts; i++ {
		e.now = e.now.Add(StartRetryAfter)
		_, _, _ = e.twin.startForTarget(context.Background(), r)
	}
	cards := e.driveCards(db.WatchmanCardStartFailed)
	require.Len(t, cards, 1)
	assert.Contains(t, cards[0].ParkReason, "/planted-dir/planted-file")
}

// unguarded refuses every start of kind while *agent is it, as the wired
// check does.
func (e *startEnv) unguarded(agent *string, kind string) *workbenchfolders.Refusal {
	refusal := &workbenchfolders.Refusal{Code: workbenchfolders.CodeAgentUnguarded, Agent: kind, Detail: "Watchman can't start sessions of " + kind}
	e.twin.d.CheckAgent = func(_ context.Context, asked string) error {
		if asked == "" {
			asked = *agent
		}
		if asked == kind {
			return refusal
		}
		return nil
	}
	return refusal
}

// abort makes every write of kind (a trigger's "INSERT ON t") fail, as a
// crash in the middle of its transaction would leave it; mend undoes it.
func (e *startEnv) abort(kind string) {
	e.t.Helper()
	e.aborts++
	_, err := e.db.Exec(fmt.Sprintf(`CREATE TRIGGER abort_%d BEFORE %s BEGIN SELECT RAISE(ABORT, 'crash'); END`, e.aborts, kind))
	e.must(err)
}

func (e *startEnv) mend() {
	e.t.Helper()
	for ; e.aborts > 0; e.aborts-- {
		_, err := e.db.Exec(fmt.Sprintf(`DROP TRIGGER abort_%d`, e.aborts))
		e.must(err)
	}
}

func (e *startEnv) startRows() (n int) {
	e.t.Helper()
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_starts`).Scan(&n))
	return n
}

// A start of an agent nothing guards is refused on every pass and leaves one
// card, no claim and no failed start.
func TestStart_UnguardedAgentRefusal(t *testing.T) {
	const kind = "acme"
	t.Run("one card over many passes, then only the default agent changes", func(t *testing.T) {
		e := newStartEnv(t)
		agent := kind
		refusal := e.unguarded(&agent, kind)
		for _, later := range []time.Duration{0, time.Second, StartRetryAfter, startWindow + time.Hour} {
			e.now = e.now.Add(later)
			for range MaxStartsPerDay + 1 {
				assert.False(t, e.mustStart(e.req(0)), "after %s", later)
			}
		}
		assert.Zero(t, e.calls, "refused before a claim")
		assert.Zero(t, e.startRows())
		cards := e.driveCards(db.WatchmanCardStartFailed)
		require.Len(t, cards, 1)
		assert.Equal(t, "parked", cards[0].Outcome)
		assert.Equal(t, startFailedPrefix+refusal.Error()+defaultAgentHint, cards[0].ParkReason)
		assert.Empty(t, e.driveCards(db.WatchmanCardCap))

		agent = "claude" // the same second, no re-arm
		assert.True(t, e.mustStart(e.req(0)))
		assert.Equal(t, "superseded", e.driveCards(db.WatchmanCardStartFailed)[0].Outcome, "the stale card is closed")

		agent = kind // a new refusal is told anew
		assert.False(t, e.mustStart(e.req(0)))
		cards = e.driveCards(db.WatchmanCardStartFailed)
		require.Len(t, cards, 2)
		assert.Equal(t, "parked", cards[1].Outcome)
	})
	t.Run("a closed card stays closed", func(t *testing.T) {
		e := newStartEnv(t)
		agent := kind
		_ = e.unguarded(&agent, kind)
		_, carded, err := e.twin.canStartCarded(context.Background(), e.req(0))
		require.NoError(t, err)
		assert.True(t, carded)
		_, err = e.db.Exec(`UPDATE watchman_items SET owner_done_at = ? WHERE kind = 'drive'`, e.now.Format(time.RFC3339))
		e.must(err)
		for range 3 {
			e.now = e.now.Add(startWindow)
			_, carded, err = e.twin.canStartCarded(context.Background(), e.req(0))
			require.NoError(t, err)
			assert.False(t, carded, "no open card stands for the request")
		}
		assert.Len(t, e.driveCards(db.WatchmanCardStartFailed), 1)
	})
	t.Run("one card per cause and agent", func(t *testing.T) {
		e := newStartEnv(t)
		e.twin.d.StartSessionIn = func(context.Context, StartPlace) (int64, error) {
			panic("a refused agent was started")
		}
		agent := kind
		_ = e.unguarded(&agent, kind)
		restart := e.req(0)
		restart.Cause, restart.Agent = db.WatchmanStartRestart, kind
		for range 2 {
			assert.False(t, e.mustStart(e.req(0)))
			assert.False(t, e.mustStart(restart))
		}
		require.Len(t, e.driveCards(db.WatchmanCardStartFailed), 2)
		agent = "claude"
		assert.True(t, e.mustStart(e.req(0)))
		cards := e.driveCards(db.WatchmanCardStartFailed)
		assert.Equal(t, []string{"superseded", "parked"}, []string{cards[0].Outcome, cards[1].Outcome},
			"the restart's agent is still refused")
		assert.NotContains(t, cards[1].ParkReason, "default agent", "a switch of the default does not start it")
	})
	// The default agent goes from one unguarded agent to another: the card of
	// the first is ended with the card of the second, and back again.
	t.Run("another unguarded agent takes the card over", func(t *testing.T) {
		e := newStartEnv(t)
		agent := kind
		e.twin.d.CheckAgent = func(context.Context, string) error {
			return &workbenchfolders.Refusal{Code: workbenchfolders.CodeAgentUnguarded, Agent: agent, Detail: "not " + agent}
		}
		assert.False(t, e.mustStart(e.req(0)))
		other := e.req(0)
		other.Cause = db.WatchmanStartFix // another request keeps its card
		assert.False(t, e.mustStart(other))
		open := func() (texts []string) {
			for _, c := range e.driveCards(db.WatchmanCardStartFailed) {
				if c.Outcome == "parked" {
					texts = append(texts, c.ParkReason)
				}
			}
			return texts
		}
		text := func(a string) string {
			return startFailedPrefix + workbenchfolders.CodeAgentUnguarded + ": not " + a + defaultAgentHint
		}
		agent = "other"
		for range 2 {
			assert.False(t, e.mustStart(e.req(0)))
			assert.Equal(t, []string{text(kind), text("other")}, open())
		}
		// The owner closes the second card; the first agent's refusal is told anew.
		_, err := e.db.Exec(`UPDATE watchman_items SET owner_done_at = ? WHERE park_reason = ?`, e.now.Format(time.RFC3339), text("other"))
		e.must(err)
		agent = kind
		assert.False(t, e.mustStart(e.req(0)))
		assert.Equal(t, []string{text(kind), text(kind)}, open())
	})
	// The old card's end and the new card are one write.
	t.Run("the first card stays when the second is not written", func(t *testing.T) {
		e := newStartEnv(t)
		agent := kind
		e.twin.d.CheckAgent = func(context.Context, string) error {
			return &workbenchfolders.Refusal{Code: workbenchfolders.CodeAgentUnguarded, Agent: agent, Detail: "no"}
		}
		assert.False(t, e.mustStart(e.req(0)))
		agent = "other"
		e.abort("INSERT ON watchman_items")
		e.failStart(e.req(0))
		cards := e.driveCards(db.WatchmanCardStartFailed)
		require.Len(t, cards, 1)
		assert.Equal(t, "parked", cards[0].Outcome)
	})
	// The refusal's settling fails after the claim: the claim goes on its
	// own, so the next pass asks again at once. Only when that fails too does
	// the claim stay, and it costs one wait and one slot of the cap.
	t.Run("the settling fails", func(t *testing.T) {
		for _, stuck := range []bool{false, true} {
			e := newStartEnv(t)
			e.startErr = &workbenchfolders.Refusal{Code: workbenchfolders.CodeAgentUnguarded, Agent: kind, Detail: "no"}
			e.abort("INSERT ON watchman_items")
			if stuck {
				e.abort("DELETE ON watchman_starts")
			}
			e.failStart(e.req(0))
			e.mend()
			e.startErr = nil
			if !stuck {
				assert.Zero(t, e.startRows())
				assert.True(t, e.mustStart(e.req(0)), "no wait")
				continue
			}
			assert.Equal(t, 1, e.startRows())
			assert.False(t, e.mustStart(e.req(0)))
			e.now = e.now.Add(StartRetryAfter)
			assert.True(t, e.mustStart(e.req(0)), "one wait, then it starts")
		}
	})
	// The start's mark and the end of its refusal cards are one write.
	t.Run("the mark and the cards", func(t *testing.T) {
		e := newStartEnv(t)
		agent := kind
		_ = e.unguarded(&agent, kind)
		assert.False(t, e.mustStart(e.req(0)))
		agent = "claude"
		e.abort("UPDATE OF outcome ON watchman_items")
		started, sid, err := e.twin.startForTarget(context.Background(), e.req(0))
		assert.True(t, started)
		assert.NotZero(t, sid)
		require.Error(t, err)
		var ok int
		e.must(e.db.QueryRow(`SELECT ok FROM watchman_starts`).Scan(&ok))
		assert.Zero(t, ok, "not marked made while its card says it was refused")
		assert.Equal(t, "parked", e.driveCards(db.WatchmanCardStartFailed)[0].Outcome)
	})
	// The daemon dies between the refusal and the card: nothing is kept but
	// the refusal itself, so the next pass writes the card.
	t.Run("crash before the card", func(t *testing.T) {
		e := newStartEnv(t)
		agent := kind
		_ = e.unguarded(&agent, kind)
		_, err := e.db.Exec(`CREATE TRIGGER crash BEFORE INSERT ON watchman_items BEGIN SELECT RAISE(ABORT, 'crash'); END`)
		e.must(err)
		e.failStart(e.req(0))
		assert.Empty(t, e.driveCards(db.WatchmanCardStartFailed))
		assert.Zero(t, e.startRows(), "no retry state")
		_, err = e.db.Exec(`DROP TRIGGER crash`)
		e.must(err)
		assert.False(t, e.mustStart(e.req(0)))
		assert.Len(t, e.driveCards(db.WatchmanCardStartFailed), 1)
		agent = "claude"
		assert.True(t, e.mustStart(e.req(0)), "and no wait after it")
	})
	// The default agent changes between the check and the start: the start's
	// own refusal wins and its claim is dropped, also while the daemon stops.
	t.Run("refused by the start itself", func(t *testing.T) {
		e := newStartEnv(t)
		ctx, cancel := context.WithCancel(context.Background())
		start := e.twin.d.StartSession
		e.twin.d.StartSession = func(c context.Context, wb, target int64, brief string) (int64, error) {
			cancel()
			return start(c, wb, target, brief)
		}
		e.startErr = &workbenchfolders.Refusal{Code: workbenchfolders.CodeAgentUnguarded, Agent: kind, Detail: "no"}
		ok, _, err := e.twin.startForTarget(ctx, e.req(0))
		require.NoError(t, err)
		assert.False(t, ok)
		assert.Zero(t, e.startRows())
		assert.False(t, e.mustStart(e.req(0)))
		assert.Equal(t, 2, e.calls)
		assert.Len(t, e.driveCards(db.WatchmanCardStartFailed), 1)
		e.startErr = nil
		assert.True(t, e.mustStart(e.req(0)), "no wait")
	})
	t.Run("the target taken back", func(t *testing.T) {
		e := newStartEnv(t)
		e.twin.d.StartSession = func(context.Context, int64, int64, string) (int64, error) {
			_, err := e.db.DeleteWatchmanArming("target", e.target)
			e.must(err)
			return 0, &workbenchfolders.Refusal{Code: workbenchfolders.CodeAgentUnguarded, Agent: kind, Detail: "no"}
		}
		assert.False(t, e.mustStart(e.req(0)))
		assert.Zero(t, e.startRows())
		assert.Empty(t, e.driveCards(db.WatchmanCardStartFailed))
	})
	t.Run("an item without a park is superseded by the card", func(t *testing.T) {
		e := newStartEnv(t)
		item := e.mergeItem(1)
		agent := kind
		_ = e.unguarded(&agent, kind)
		assert.False(t, e.mustStart(e.req(item)))
		assert.Equal(t, "superseded", e.item(item).Outcome)
		assert.Len(t, e.driveCards(db.WatchmanCardStartFailed), 1)
	})
	t.Run("an item parks once", func(t *testing.T) {
		e := newStartEnv(t)
		item := e.mergeItem(1)
		agent := kind
		refusal := e.unguarded(&agent, kind)
		r := e.req(item)
		r.Cause, r.FailPark, r.Agent = db.WatchmanStartFix, "the PR could not be fixed: lint", kind
		e.twin.d.StartSessionIn = func(ctx context.Context, p StartPlace) (int64, error) {
			return e.twin.d.StartSession(ctx, p.WorkbenchID, p.TargetID, p.Brief)
		}
		assert.False(t, e.mustStart(r))
		parked := e.item(item)
		assert.Equal(t, "parked", parked.Outcome)
		assert.Equal(t, r.FailPark+" (the session did not start: "+refusal.Error()+")", parked.ParkReason)
		e.now = e.now.Add(StartRetryAfter)
		_, carded, err := e.twin.canStartCarded(context.Background(), r)
		require.NoError(t, err)
		assert.False(t, carded, "parked already")
		assert.Equal(t, parked, e.item(item))
		assert.Empty(t, e.driveCards(db.WatchmanCardStartFailed))
		assert.Zero(t, e.startRows())
	})
	// Another failure stays a failure: the key is retried after StartRetryAfter.
	t.Run("other failures retry", func(t *testing.T) {
		e := newStartEnv(t)
		e.startErr = errors.New("host refused")
		_, err := e.start(e.req(0))
		require.Error(t, err)
		assert.False(t, e.mustStart(e.req(0)), "not at once")
		e.now = e.now.Add(StartRetryAfter)
		e.startErr = nil
		assert.True(t, e.mustStart(e.req(0)))
		assert.Equal(t, 2, e.calls)
	})
}
