package watchmanact

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
)

// --- fix requests start a fix session (spec 2026-12-01-watchman-autofinish §1) ---

// fixStartEnv is a merge env whose PR conflicts, whose agent session is gone
// and whose target is armed, with a counting StartSession and a live-session
// table of the target.
type fixStartEnv struct {
	*mergeEnv
	briefs   []string
	places   []StartPlace // the placed starts (StartSessionIn), in order
	startErr error
	live     map[int64]bool
	nextSID  int64
}

func newFixStartEnv(t *testing.T) *fixStartEnv {
	t.Helper()
	e := &fixStartEnv{mergeEnv: newMergeEnv(t), live: map[int64]bool{}}
	e.gh.pr.Mergeable = "CONFLICTING"
	e.port.mu.Lock()
	e.port.live[e.session] = false
	e.port.mu.Unlock()
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: e.now(), ArmedBy: "cli"}))
	e.wire()
	return e
}

// wire (re)installs the start fakes on e.twin.
func (e *fixStartEnv) wire() {
	start := func(_ context.Context, _, _ int64, brief string) (int64, error) {
		e.briefs = append(e.briefs, brief)
		if e.startErr != nil {
			return 0, e.startErr
		}
		e.nextSID++
		e.live[600+e.nextSID] = true
		return 600 + e.nextSID, nil
	}
	e.twin.d.StartSession = start
	e.twin.d.StartSessionIn = func(ctx context.Context, p StartPlace) (int64, error) {
		e.places = append(e.places, p)
		return start(ctx, p.WorkbenchID, p.TargetID, p.Brief)
	}
	e.twin.d.LiveForTarget = func(_ context.Context, _, except int64) ([]int64, error) {
		var ids []int64
		// Production counts the item's own session when it is live too.
		e.port.mu.Lock()
		own := e.port.live[e.session]
		e.port.mu.Unlock()
		if own && e.session != except {
			ids = append(ids, e.session)
		}
		for id, ok := range e.live {
			if ok && id != except {
				ids = append(ids, id)
			}
		}
		return ids, nil
	}
}

// fillLive puts three other live sessions on the goal: parallel_sessions'
// default.
func (e *fixStartEnv) fillLive() {
	for id := int64(900); id < 903; id++ {
		e.live[id] = true
	}
}

func (e *fixStartEnv) wantParked(want string) {
	e.t.Helper()
	it := e.item(e.itemID)
	wantOutcome(e.t, it, OutcomeParked)
	assert.Equal(e.t, want, it.ParkReason)
}

func TestMerge_FixRequestStartsSessionWhenNoneLive(t *testing.T) {
	e := newFixStartEnv(t)
	e.run()
	require.Equal(t, []string{conflictLine("main") + " " + fixSuffix("task/export")}, e.briefs)
	assert.Empty(t, e.lines(), "no line goes to a session that is gone")
	it := e.full(e.itemID)
	assert.Equal(t, "waiting_fix", it.State)
	assert.Equal(t, 1, it.FixRequests)
	assert.Equal(t, "h1", it.FixHead)
	n, err := e.db.CountWatchmanStarts(e.target, e.now().Add(-startWindow))
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	e.wantNoMerge()
	// The wait does not start a second session.
	e.advance(mergeDefer)
	e.run()
	assert.Len(t, e.briefs, 1)
	assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
}

// A live session this host cannot type into parks the request at once: a
// fix session beside it could work in the same checkout.
func TestMerge_FixRequestCannotTypeParks(t *testing.T) {
	e := newFixStartEnv(t)
	e.port.mu.Lock()
	e.port.live[e.session] = true
	e.port.outcome = askanswer.DeliverNoPasteMode
	e.port.mu.Unlock()
	e.run()
	e.wantParked(fixParkPrefix + conflictLine("main"))
	assert.Empty(t, e.briefs)
}

// The item's own live session is one of the three the start path refuses on.
func TestMerge_FixStartRefusedByTheItemsOwnLiveSession(t *testing.T) {
	e := newFixStartEnv(t)
	e.port.mu.Lock()
	e.port.live[e.session] = true
	e.port.mu.Unlock()
	e.live[900], e.live[901] = true, true
	r := StartReq{WorkbenchID: e.wb, TargetID: e.target, Cause: db.WatchmanStartFix, Brief: "x", CapCause: "x"}
	ok, _, err := e.twin.startForTarget(context.Background(), r)
	require.NoError(t, err)
	assert.False(t, ok)
	e.port.mu.Lock()
	e.port.live[e.session] = false
	e.port.mu.Unlock()
	ok, _, err = e.twin.startForTarget(context.Background(), r)
	require.NoError(t, err)
	assert.True(t, ok, "two others leave a place")
}

// A target armed only through its session gets no automatic start: parked at once.
func TestMerge_FixSessionOnlyArmingParksAtOnce(t *testing.T) {
	e := newFixStartEnv(t)
	_, err := e.db.DeleteWatchmanArming("target", e.target)
	e.must(err)
	e.run()
	e.wantParked(fixParkPrefix + conflictLine("main"))
	assert.Empty(t, e.briefs)
}

// Three other live sessions of the goal refuse the start for now: the item is
// asked again without spending an attempt or a fix request, starts when one
// ends, and parks 6 h after the first refusal if none ever does.
func TestMerge_FixStartWaitsForOtherLiveSession(t *testing.T) {
	e := newFixStartEnv(t)
	e.fillLive()
	e.run()
	assert.Empty(t, e.briefs)
	e.wantQueued(e.itemID, StartRetryAfter)
	it := e.full(e.itemID)
	assert.Equal(t, 0, it.FixRequests, "a refused start is no fix request")
	require.NotNil(t, it.FixRequestedAt)

	e.advance(StartRetryAfter)
	e.run()
	assert.Empty(t, e.briefs)
	e.wantQueued(e.itemID, StartRetryAfter)

	e.live[900] = false
	e.advance(StartRetryAfter)
	e.run()
	assert.Len(t, e.briefs, 1)
	it = e.full(e.itemID)
	assert.Equal(t, "waiting_fix", it.State)
	assert.Equal(t, 1, it.FixRequests)
}

// A fix session is a new start: at the goal's limit the request is put aside
// with no claim made, and a later pass under the limit claims one.
func TestFixStart_AtTheLimitParks(t *testing.T) {
	e := newFixStartEnv(t)
	claims := func() (n int) {
		e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_starts WHERE cause = 'fix' AND target_id = ?`, e.target).Scan(&n))
		return n
	}
	e.fillLive()
	e.run()
	assert.Empty(t, e.briefs)
	e.wantQueued(e.itemID, StartRetryAfter)
	assert.Zero(t, claims())

	e.live[901] = false
	e.advance(StartRetryAfter)
	e.run()
	assert.Len(t, e.briefs, 1)
	assert.Equal(t, 1, claims())
}

func TestMerge_FixStartRefusedForeverParksAfter6h(t *testing.T) {
	e := newFixStartEnv(t)
	e.fillLive()
	e.run()
	e.advance(fixWaitMax)
	e.run()
	e.wantParked(fixParkPrefix + conflictLine("main"))
	assert.Empty(t, e.briefs)
}

func TestMerge_FixRequestDeliveredToLiveSession(t *testing.T) {
	e := newFixStartEnv(t)
	e.port.mu.Lock()
	e.port.live[e.session] = true
	e.port.mu.Unlock()
	e.run()
	assert.Empty(t, e.briefs, "a live session takes the line; nothing starts")
	assert.Equal(t, []string{fixLine(conflictLine("main"), "task/export")}, e.lines())
	assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
}

func TestMerge_FixNeverPushedParksAfter6h(t *testing.T) {
	e := newFixStartEnv(t)
	e.run()
	require.Len(t, e.briefs, 1)
	e.advance(fixWaitMax)
	e.run()
	e.wantParked(fixParkPrefix + conflictLine("main"))
	assert.Len(t, e.briefs, 1)
}

func TestMerge_FixStartedSessionPushSupersedes(t *testing.T) {
	e := newFixStartEnv(t)
	e.run()
	e.gh.mu.Lock()
	e.gh.pr.HeadOID, e.gh.pr.Mergeable = "h2", "MERGEABLE"
	e.gh.mu.Unlock()
	e.advance(mergeDefer)
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeSuperseded)
	assert.Len(t, e.briefs, 1)
}

func TestMerge_ThirdFixRequestNoLiveParksWithoutStart(t *testing.T) {
	e := newFixStartEnv(t)
	_, err := e.db.Exec(`UPDATE watchman_items SET fix_requests = 3 WHERE id = ?`, e.itemID)
	e.must(err)
	e.run()
	e.wantParked(fixParkPrefix + conflictLine("main"))
	assert.Empty(t, e.briefs)
}

func TestMerge_FixStartFailsThreeTimesParks(t *testing.T) {
	e := newFixStartEnv(t)
	e.startErr = errors.New("boom")
	e.run()
	assert.Len(t, e.briefs, 1)
	it := e.full(e.itemID)
	assert.Equal(t, "waiting_fix", it.State, "a failed start with tries left keeps the request waiting")
	assert.Equal(t, 1, it.FixRequests)

	e.advance(StartRetryAfter)
	e.run()
	assert.Len(t, e.briefs, 2)
	assert.Equal(t, "waiting_fix", e.full(e.itemID).State)

	e.advance(StartRetryAfter)
	e.run()
	assert.Len(t, e.briefs, 3)
	e.wantParked(fixParkPrefix + conflictLine("main") + " (the session did not start: boom)")
	assert.Empty(t, e.driveCardsOf(), "the item's park is the single card: no drive card is added")

	e.advance(time.Hour)
	e.run()
	assert.Len(t, e.briefs, 3)
}

// driveCardsOf lists the drive items the start path wrote.
func (e *fixStartEnv) driveCardsOf() []int64 {
	e.t.Helper()
	rows, err := e.db.Query(`SELECT id FROM watchman_items WHERE kind = 'drive'`)
	e.must(err)
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		e.must(rows.Scan(&id))
		ids = append(ids, id)
	}
	e.must(rows.Err())
	return ids
}

func TestMerge_FixStartRefusedAtCapSupersedesItem(t *testing.T) {
	e := newFixStartEnv(t)
	for i := 0; i < MaxStartsPerDay; i++ {
		_, ok, err := e.db.ClaimWatchmanStart(context.Background(),
			db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartDrive, StartedAt: e.now()}, MaxStartsPerDay, e.now().Add(-startWindow))
		e.must(err)
		require.True(t, ok)
	}
	e.run()
	assert.Empty(t, e.briefs)
	assert.Equal(t, OutcomeSuperseded, e.item(e.itemID).Outcome)
	assert.Len(t, e.driveCardsOf(), 1, "one cap card for the owner")
	e.advance(time.Hour)
	e.run()
	assert.Empty(t, e.briefs)
	assert.Len(t, e.driveCardsOf(), 1)
}

func TestMerge_FixStartOwnerDisarmsWhileWaiting(t *testing.T) {
	e := newFixStartEnv(t)
	e.startErr = errors.New("boom")
	e.run()
	require.Len(t, e.briefs, 1)
	// The session stays armed, so the item is still leased; only the target
	// is taken back, and canStart refuses.
	_, err := e.db.DeleteWatchmanArming("target", e.target)
	e.must(err)
	e.startErr = nil
	e.advance(StartRetryAfter)
	e.run()
	assert.Len(t, e.briefs, 1, "a taken-back target starts nothing")
	assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
}

func TestMerge_FixRestartAfterStartStartsNothingMore(t *testing.T) {
	e := newFixStartEnv(t)
	e.run()
	require.Len(t, e.briefs, 1)
	// The daemon restarts: a new twin on the same database and clock.
	e.twin = NewTwin(e.twin.d)
	e.wire()
	e.advance(mergeDefer)
	e.run()
	assert.Len(t, e.briefs, 1, "the fix session is live; the waiting item starts no second one")
	assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
}

// The daemon dies after the fix session started and before the request was
// recorded, and that session has exited since: the item is leased again, goes
// straight to the wait and starts no second session.
func TestMerge_FixCrashAfterStartDoesNotStartTwice(t *testing.T) {
	e := newFixStartEnv(t)
	id, ok, err := e.db.ClaimWatchmanStart(context.Background(),
		db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartFix, ItemID: e.itemID, StartedAt: e.now()}, MaxStartsPerDay, e.now().Add(-startWindow))
	e.must(err)
	require.True(t, ok)
	e.must(e.db.MarkWatchmanStartMade(context.Background(), id, 601, ""))
	e.run()
	assert.Empty(t, e.briefs)
	it := e.full(e.itemID)
	assert.Equal(t, "waiting_fix", it.State)
	assert.Equal(t, 1, it.FixRequests)
}

func TestMerge_FixRequestWithoutTargetParks(t *testing.T) {
	e := newFixStartEnv(t)
	_, err := e.db.Exec(`UPDATE watchman_items SET target_id = NULL WHERE id = ?`, e.itemID)
	e.must(err)
	e.run()
	e.wantParked(fixParkPrefix + conflictLine("main"))
	assert.Empty(t, e.briefs)
}

// The start asks the item's target, not the session's other targets: an item
// whose target is a leaf under an armed umbrella is covered by the ancestor.
func TestMerge_FixStartUnderArmedAncestor(t *testing.T) {
	e := newFixStartEnv(t)
	_, err := e.db.DeleteWatchmanArming("target", e.target)
	e.must(err)
	res, err := e.db.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id)
		VALUES ('Umbrella', 'custom', 'project', '2026-11-18', '2026-11-18', 'chat', ?)`, e.wb)
	e.must(err)
	root, _ := res.LastInsertId()
	_, err = e.db.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, root, e.target)
	e.must(err)
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: root, ArmedAt: e.now(), ArmedBy: "cli"}))
	e.run()
	assert.Len(t, e.briefs, 1)
}

// confirmedFixStart records a fix start of the item made at `at` and marked ok.
func (e *fixStartEnv) confirmedFixStart(at time.Time) {
	e.t.Helper()
	id, ok, err := e.db.ClaimWatchmanStart(context.Background(),
		db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartFix, ItemID: e.itemID, StartedAt: at}, MaxStartsPerDay, at.Add(-time.Hour))
	e.must(err)
	require.True(e.t, ok)
	e.must(e.db.MarkWatchmanStartMade(context.Background(), id, 650, ""))
}

// A later cycle (the first fix was pushed, the new head is red again) is a
// new merge item: the earlier item's fix session and 7 h old stamp do not
// hold it back or park it.
func TestMerge_FixSecondCycleStartsAgain(t *testing.T) {
	e := newFixStartEnv(t)
	old := e.now().Add(-7 * time.Hour)
	e.confirmedFixStart(old)
	_, err := e.db.Exec(`UPDATE watchman_items SET state = 'waiting_fix', fix_head = 'h0', fix_requests = 1, fix_requested_at = ?,
		fix_reason = 'older', not_before = ? WHERE id = ?`, old.UTC().Format(time.RFC3339), old.UTC().Format(time.RFC3339), e.itemID)
	e.must(err)
	e.gh.pr.HeadOID = "h2"
	e.run() // the head moved: the cycle-1 item is superseded
	wantOutcome(t, e.item(e.itemID), OutcomeSuperseded)
	e.round = e.approvedRound(e.session, "h2")
	second := e.queueMerge(e.session, e.target, e.round, "task/export", "h2")
	e.run()
	require.Len(t, e.briefs, 1, "the new item starts its own fix session")
	it := e.full(second)
	assert.Equal(t, "waiting_fix", it.State, "not parked by the old cycle's stamp")
	assert.Equal(t, "h2", it.FixHead)
	require.NotNil(t, it.FixRequestedAt)
	assert.True(t, it.FixRequestedAt.Equal(e.now()))
}

// A refused start whose PR head moves meanwhile ends superseded, not parked
// by its own stale 6 h stamp.
func TestMerge_FixRefusedStartThenPushSupersedes(t *testing.T) {
	e := newFixStartEnv(t)
	e.fillLive()
	e.run()
	e.wantQueued(e.itemID, StartRetryAfter)
	e.gh.mu.Lock()
	e.gh.pr.HeadOID, e.gh.pr.Mergeable = "h2", "MERGEABLE"
	e.gh.mu.Unlock()
	e.advance(fixWaitMax)
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeSuperseded)
	assert.Empty(t, e.briefs)
}

// A crash after the start leaves the wait counting from the start itself, so
// a daemon down for hours does not extend the deadline.
func TestMerge_FixCrashWaitCountsFromTheStart(t *testing.T) {
	e := newFixStartEnv(t)
	at := e.now()
	e.confirmedFixStart(at)
	e.advance(7 * time.Hour) // the daemon was down
	e.run()
	assert.Empty(t, e.briefs)
	it := e.full(e.itemID)
	require.Equal(t, "waiting_fix", it.State)
	require.NotNil(t, it.FixRequestedAt)
	assert.True(t, it.FixRequestedAt.Equal(at), "got %v want %v", it.FixRequestedAt, at)
	e.advance(mergeDefer)
	e.run()
	e.wantParked(fixParkPrefix + conflictLine("main"))
}

// A fix session already started for the request is checked before any line
// goes into the original session: a session that cannot be typed into does
// not park the request, and nothing is delivered twice.
func TestMerge_FixStartedBeforeDeliveryNoSecondDelivery(t *testing.T) {
	e := newFixStartEnv(t)
	e.port.mu.Lock()
	e.port.live[e.session] = true
	e.port.outcome = askanswer.DeliverNoPasteMode
	e.port.mu.Unlock()
	e.confirmedFixStart(e.now())
	e.run()
	assert.Empty(t, e.briefs)
	assert.Empty(t, e.lines())
	assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
}

// An earlier refusal's stamp is past 6 h, but the fix session started since
// (the daemon died before the wait was recorded): the request waits from the
// start, it is not parked.
func TestMerge_FixRefusalStampThenStartThenCrashWaits(t *testing.T) {
	e := newFixStartEnv(t)
	refused := e.now().Add(-6*time.Hour - 10*time.Minute)
	_, err := e.db.Exec(`UPDATE watchman_items SET fix_requested_at = ?, fix_reason = ? WHERE id = ?`,
		refused.UTC().Format(time.RFC3339), conflictLine("main"), e.itemID)
	e.must(err)
	started := e.now().Add(-10 * time.Minute)
	e.confirmedFixStart(started)
	e.run()
	assert.Empty(t, e.briefs)
	it := e.full(e.itemID)
	require.Equal(t, "waiting_fix", it.State, "not parked by the refusal stamp")
	require.NotNil(t, it.FixRequestedAt)
	assert.True(t, it.FixRequestedAt.Equal(started), "the wait counts from the start, got %v", it.FixRequestedAt)
}

// A fix start made for an earlier cycle of the same item (a final item
// requeued on a new head keeps its id) is not this request's: the request
// starts its own fix session instead of reading that start as delivered.
func TestMerge_EarlierCycleFixStartIsNotThisRequests(t *testing.T) {
	e := newFixStartEnv(t)
	it := e.full(e.itemID)
	_, err := e.db.Exec(`INSERT INTO watchman_starts (target_id, cause, item_id, session_id, started_at, ok) VALUES (?, ?, ?, 4242, ?, 1)`,
		e.target, db.WatchmanStartFix, e.itemID, it.CreatedAt.Add(-time.Hour).UTC().Format(time.RFC3339))
	e.must(err)
	e.run()
	require.Len(t, e.places, 1, "a fix session of its own")
	got := e.full(e.itemID)
	assert.Equal(t, "waiting_fix", got.State)
	require.NotNil(t, got.FixRequestedAt)
	assert.False(t, got.FixRequestedAt.Before(it.CreatedAt), "the wait counts from this cycle's start")
}

// A fix session whose place cannot be made (the worktree add keeps failing)
// is refused like any start; past fixWaitMax the park names the place error
// (spec 2026-12-02 §6b). A refusal that is not a place error keeps the fix
// reason (TestMerge_FixStartRefusedForeverParksAfter6h).
func TestMerge_FixPlaceFailureCardNamesPlace(t *testing.T) {
	e := newFixStartEnv(t)
	e.gh.makeErr = errors.New("disk full")
	e.run()
	assert.Empty(t, e.briefs, "no place, no start")
	e.wantQueued(e.itemID, StartRetryAfter)
	card := "Watchman could not make a place for task/export: making a worktree on task/export: disk full"
	it := e.full(e.itemID)
	assert.Equal(t, card, it.FixReason, "the refusal's reason is the place error")
	assert.Zero(t, it.FixRequests)

	e.advance(fixWaitMax)
	e.run()
	e.wantParked(fixParkPrefix + card)
	assert.Empty(t, e.briefs)
}

// No live session (a confirmed absence, nothing typed): the note is taken
// back, so the request is a fresh one and the fix session path decides it.
func TestMerge_FixNoSessionTakesNoteBack(t *testing.T) {
	e := newFixStartEnv(t)
	e.fillLive() // the start is refused for now
	e.run()
	assert.Empty(t, e.lines())
	it := e.full(e.itemID)
	assert.Equal(t, "queued", it.State)
	assert.Empty(t, it.FixHead, "not noted")
	assert.Zero(t, it.FixRequests)
}

// The note cannot be taken back after nothing was typed: the item stays
// noted, types nothing and starts nothing, and ends in the fix park.
func TestMerge_FixUnnoteFailureEndsInPark(t *testing.T) {
	e := newFixStartEnv(t)
	_, err := e.db.Exec(`CREATE TRIGGER unnote_fails BEFORE UPDATE ON watchman_items
		WHEN NEW.fix_head = '' AND OLD.fix_head <> '' BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	e.must(err)
	e.run()
	it := e.full(e.itemID)
	assert.Equal(t, "deciding", it.State)
	assert.Equal(t, "h1", it.FixHead, "left noted")
	assert.Empty(t, e.briefs)
	_, err = e.db.Exec(`DROP TRIGGER unnote_fails`)
	e.must(err)
	e.advance(LeaseFor + time.Second)
	e.run()
	assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
	e.advance(fixWaitMax)
	e.run()
	e.wantParked(fixParkPrefix + conflictLine("main"))
	assert.Empty(t, e.briefs)
	assert.Empty(t, e.lines())
}

// A fix session's retry on the wait that cannot make its place is kept as
// the latest refusal: the 6 h park names it, the prompt stays the fix.
func TestMerge_FixRetryPlaceFailureNamedInPark(t *testing.T) {
	e := newFixStartEnv(t)
	e.startErr = errors.New("boom")
	e.run()
	require.Len(t, e.briefs, 1)
	require.Equal(t, "waiting_fix", e.full(e.itemID).State)

	e.startErr = nil
	e.gh.mu.Lock()
	e.gh.makeErr = errors.New("disk full")
	e.gh.mu.Unlock()
	e.advance(StartRetryAfter)
	e.run()
	it := e.full(e.itemID)
	require.Equal(t, "waiting_fix", it.State)
	card := "Watchman could not make a place for task/export: making a worktree on task/export: disk full"
	assert.Equal(t, card, it.Error)
	assert.Equal(t, conflictLine("main"), it.FixReason, "the prompt is kept")

	e.advance(fixWaitMax)
	e.run()
	e.wantParked(fixParkPrefix + card)
}

// An unmarked item whose session is being deleted parks at once: no PR read
// or opened, no fix line, no fix session (fix round 2, D3).
func TestMerge_DeletingSessionUnmarkedParksAtOnce(t *testing.T) {
	e := newFixStartEnv(t)
	_, err := e.db.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-01T10:00:00Z' WHERE id = ?`, e.session)
	e.must(err)
	e.run()
	e.wantParked(reasonSessionDeleted)
	assert.Empty(t, e.briefs, "no fix session")
	assert.Empty(t, e.lines(), "no fix line")
	assert.Zero(t, e.gh.called("gh"), "no PR read or opened")
}

// fixDir is the checkout the env's fix sessions start in.
const fixDir = "/tmp/acme/.claude/worktrees/br-task-export"

// sessionIn adds a live session on target (0 = none) working in dir, its row
// written at created.
func (e *fixStartEnv) sessionIn(target int64, dir string, created time.Time) int64 {
	e.t.Helper()
	e.twin.d.Live = e.port.Live
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id, created_at)
		VALUES (?, 'claude', 'Other', ?, 'uuid9', NULLIF(?, 0), ?)`, e.wb, dir, target, created.UTC().Format(time.RFC3339))
	e.must(err)
	id, _ := res.LastInsertId()
	e.setRun(id, true)
	return id
}

func (e *fixStartEnv) setRun(id int64, live bool) {
	e.port.mu.Lock()
	defer e.port.mu.Unlock()
	e.port.live[id] = live
}

// cwdIn records that id's agent reported dir at `at`, in a run begun at since.
func (e *fixStartEnv) cwdIn(id int64, dir string, at, since time.Time) {
	e.t.Helper()
	_, err := e.db.Exec(`UPDATE terminal_sessions SET agent_cwd = ?, agent_cwd_at = ?, agent_turns = json_object('since', ?) WHERE id = ?`,
		dir, db.AgentStateStamp(at), db.AgentStateStamp(since), id)
	e.must(err)
}

// fixClaim claims a fix start for the env's item now, with no outcome.
func (e *fixStartEnv) fixClaim() int64 {
	e.t.Helper()
	id, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartFix,
		ItemID: e.itemID, StartedAt: e.now()}, MaxStartsPerDay, e.now().Add(-startWindow))
	e.must(err)
	require.True(e.t, ok)
	return id
}

func (e *fixStartEnv) claims() (n int) {
	e.t.Helper()
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_starts`).Scan(&n))
	return n
}

// A fix session never starts in a checkout another live session works in: the
// request is deferred with no try spent and starts once that session ends.
func TestMerge_FixStartWaitsForTheSessionInItsCheckout(t *testing.T) {
	for _, c := range []struct {
		name   string
		cwd    bool // the agent moved into the checkout from another folder
		launch bool // its row is there, its run not yet
	}{{name: "started there"}, {name: "moved there", cwd: true}, {name: "launching there", launch: true}} {
		t.Run(c.name, func(t *testing.T) {
			e := newFixStartEnv(t)
			created := e.now().Add(-time.Hour)
			dir := fixDir
			if c.cwd {
				dir = "/tmp/elsewhere"
			}
			if c.launch {
				created = e.now()
			}
			other := e.sessionIn(0, dir, created)
			if c.cwd {
				e.cwdIn(other, fixDir, created.Add(time.Minute), created)
			}
			e.setRun(other, !c.launch)
			e.run()
			assert.Empty(t, e.briefs)
			e.wantQueued(e.itemID, StartRetryAfter)
			assert.Zero(t, e.claims(), "no try spent")

			e.setRun(other, false)
			e.advance(StartRetryAfter)
			e.run()
			require.Len(t, e.places, 1)
			assert.Equal(t, fixDir, e.places[0].Dir)
		})
	}
}

// A live session in another checkout of the repository holds no fix start.
func TestMerge_FixStartNotHeldByAnotherCheckout(t *testing.T) {
	e := newFixStartEnv(t)
	e.sessionIn(e.target, "/tmp/acme/.claude/worktrees/br-other", e.now().Add(-time.Hour))
	e.run()
	assert.Len(t, e.places, 1)
}

// The daemon died after a fix session launched and before its claim was
// marked: while that session may run, no second one starts for the item, also
// when the branch's checkout is another one by now.
func TestMerge_FixStartWaitsForTheUnmarkedStartsSession(t *testing.T) {
	for name, dir := range map[string]string{"in the checkout": fixDir, "in an earlier checkout": "/tmp/acme-old"} {
		t.Run(name, func(t *testing.T) {
			e := newFixStartEnv(t)
			claim := e.fixClaim()
			crashed := e.sessionIn(e.target, dir, e.now().Add(time.Second))
			_, err := e.db.Exec(`UPDATE watchman_starts SET session_id = ? WHERE id = ?`, crashed, claim)
			e.must(err)
			for range 3 { // the first passes wait for the retry rule, the next for the session
				e.advance(StartRetryAfter)
				e.run()
				require.Empty(t, e.briefs)
				e.wantQueued(e.itemID, StartRetryAfter)
				require.Equal(t, 1, e.claims(), "no try spent")
			}
			e.setRun(crashed, false)
			e.advance(StartRetryAfter)
			e.run()
			assert.Len(t, e.briefs, 1)
		})
	}
}

// The daemon died before the fix session's row was written: another session
// started on the target later, in another checkout, is not taken for it.
func TestMerge_FixStartNotHeldByAnUnrelatedLaterSession(t *testing.T) {
	e := newFixStartEnv(t)
	e.fixClaim()
	e.sessionIn(e.target, "/tmp/acme/.claude/worktrees/br-other", e.now().Add(time.Second))
	e.advance(StartRetryAfter)
	e.run()
	assert.Len(t, e.places, 1)
}

// A stall restart owed in the checkout holds the fix: the old run is stopped,
// and the replacement will work there.
func TestMerge_FixStartWaitsForAnOwedRestartInItsCheckout(t *testing.T) {
	e := newFixStartEnv(t)
	created := e.now().Add(-time.Hour)
	stalled := e.sessionIn(e.target, fixDir, created)
	e.setRun(stalled, false)
	owe := func(marker string) {
		t.Helper()
		e.must(e.db.UpsertWatchmanStall(db.WatchmanStallRow{SessionID: stalled, StoppedAt: created, LastDelivery: marker}))
	}
	owe(stallRestarting)
	e.run()
	assert.Empty(t, e.briefs)
	e.wantQueued(e.itemID, StartRetryAfter)
	assert.Zero(t, e.claims(), "no try spent")

	owe("")
	e.advance(StartRetryAfter)
	e.run()
	assert.Len(t, e.places, 1)
}

// An owed restart holds the one checkout its replacement will start in: the
// worktree the agent moved to, not the one the session was started in — unless
// the old run is still live, which holds both.
func TestMerge_OwedRestartHoldsOnlyItsReplacementsCheckout(t *testing.T) {
	home := realDir(t, t.TempDir())
	gitInit(t, home)
	started, moved := filepath.Join(home, "wt-a"), filepath.Join(home, "wt-b")
	gitCmd(t, home, "worktree", "add", "-q", "-b", "a", started)
	gitCmd(t, home, "worktree", "add", "-q", "-b", "b", moved)

	e := newFixStartEnv(t)
	_, err := e.db.Exec(`UPDATE projects SET folder_path = ? WHERE id = ?`, home, e.wb)
	e.must(err)
	created := e.now().Add(-time.Hour)
	stalled := e.sessionIn(e.target, started, created)
	e.cwdIn(stalled, moved, created, created)
	e.must(e.db.UpsertWatchmanStall(db.WatchmanStallRow{SessionID: stalled, StoppedAt: created, LastDelivery: stallRestarting}))
	fixIn := func(dir string) error {
		return e.twin.fixPlaceTaken(context.Background(), StartReq{TargetID: e.target, ItemID: e.itemID, Dir: dir}, e.now())
	}
	held := checkoutBusyError{Session: stalled}
	require.Equal(t, held, fixIn(started), "the old run is still live")

	e.setRun(stalled, false)
	require.NoError(t, fixIn(started))
	require.Equal(t, held, fixIn(moved))

	_, err = e.db.Exec(`PRAGMA foreign_keys = OFF`)
	e.must(err)
	_, err = e.db.Exec(`UPDATE terminal_sessions SET workbench_folder_id = 99 WHERE id = ?`, stalled)
	e.must(err)
	require.Equal(t, held, fixIn(started), "its place cannot be read")
}

// Two spellings of one folder that differ in case are one checkout on a volume
// that ignores case (the macOS default): for a session started there, one that
// moved there and one whose restart is owed there.
func TestMerge_CheckoutIsComparedAsTheDiskReadsIt(t *testing.T) {
	home := realDir(t, t.TempDir())
	gitInit(t, home)
	wt := filepath.Join(home, "wt-a")
	gitCmd(t, home, "worktree", "add", "-q", "-b", "a", wt)
	spelled := filepath.Join(home, "WT-A")
	if _, err := os.Stat(spelled); err != nil {
		t.Skip("the volume tells case apart")
	}
	e := newFixStartEnv(t)
	_, err := e.db.Exec(`UPDATE projects SET folder_path = ? WHERE id = ?`, home, e.wb)
	e.must(err)
	created := e.now().Add(-time.Hour)
	place := func() error {
		return e.twin.fixPlaceTaken(context.Background(), StartReq{TargetID: e.target, ItemID: e.itemID, Dir: spelled}, e.now())
	}
	started := e.sessionIn(0, wt, created)
	require.Equal(t, checkoutBusyError{Session: started}, place(), "started there")
	e.setRun(started, false)

	moved := e.sessionIn(e.target, home, created)
	e.cwdIn(moved, wt, created.Add(time.Minute), created)
	require.Equal(t, checkoutBusyError{Session: moved}, place(), "moved there")

	e.setRun(moved, false)
	require.NoError(t, place())
	e.must(e.db.UpsertWatchmanStall(db.WatchmanStallRow{SessionID: moved, StoppedAt: created, LastDelivery: stallRestarting}))
	require.Equal(t, checkoutBusyError{Session: moved}, place(), "its restart is owed there")
}

// While git cannot list the worktrees, or the workbench folder cannot be read,
// the place of an owed restart is not known: it holds the checkout the agent
// moved to and the one it was started in. Once the agent's directory is gone
// the place is known (the session's folder), and the moved-to checkout is free.
func TestMerge_OwedRestartOfUnknownPlaceHoldsTheCheckout(t *testing.T) {
	home, wts := realDir(t, t.TempDir()), realDir(t, t.TempDir())
	gitInit(t, home)
	started, moved := filepath.Join(wts, "a"), filepath.Join(wts, "b")
	gitCmd(t, home, "worktree", "add", "-q", "-b", "a", started)
	gitCmd(t, home, "worktree", "add", "-q", "-b", "b", moved)

	e := newFixStartEnv(t)
	_, err := e.db.Exec(`UPDATE projects SET folder_path = ? WHERE id = ?`, home, e.wb)
	e.must(err)
	created := e.now().Add(-time.Hour)
	stalled := e.sessionIn(e.target, started, created)
	e.cwdIn(stalled, moved, created, created)
	e.setRun(stalled, false)
	e.must(e.db.UpsertWatchmanStall(db.WatchmanStallRow{SessionID: stalled, StoppedAt: created, LastDelivery: stallRestarting}))
	fixIn := func(dir string) error {
		return e.twin.fixPlaceTaken(context.Background(), StartReq{TargetID: e.target, ItemID: e.itemID, Dir: dir}, e.now())
	}
	held := checkoutBusyError{Session: stalled}

	config := filepath.Join(home, ".git", "config")
	good, err := os.ReadFile(config)
	e.must(err)
	for _, c := range []struct {
		name         string
		spoil, mend  func() error
		rootReadsAll bool
	}{
		{"git fails", func() error { return os.WriteFile(config, []byte("[broken"), 0o600) },
			func() error { return os.WriteFile(config, good, 0o600) }, false},
		{"unreadable workbench folder", func() error { return os.Chmod(home, 0) },
			func() error { return os.Chmod(home, 0o700) }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.rootReadsAll && os.Geteuid() == 0 {
				t.Skip("root reads every folder")
			}
			t.Cleanup(func() { e.must(c.mend()) })
			e.must(c.spoil())
			assert.Equal(t, held, fixIn(moved), "the replacement may start there")
			assert.Equal(t, held, fixIn(started), "or there")
			s, _, err := e.db.WatchmanArmedSession(stalled)
			e.must(err)
			out := captureLog(t)
			dir, _, err := RestartPlace(context.Background(), e.db, s)
			require.NoError(t, err)
			assert.Contains(t, out.String(), "starts in its own folder: its agent's directory cannot be resolved (other)")
			assert.NotContains(t, out.String(), "agent's directory:", "not the error's text (FILES-01)")
			assert.Equal(t, started, dir, "the fallback: the session's folder")
			_, _, err = knownRestartPlace(context.Background(), e.db, s)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "fatal:", "git's words stay out of the log (FILES-01)")
			assert.NotContains(t, err.Error(), home)
		})
	}

	require.NoError(t, fixIn(started))
	require.Equal(t, held, fixIn(moved))

	e.must(os.RemoveAll(moved))
	assert.NoError(t, fixIn(moved), "a directory that is gone is no failure")
	assert.Equal(t, held, fixIn(started))
}

// A reopened session's directory is its earlier run's until the new run
// reports one: it does not hold a checkout the agent may have left.
func TestMerge_FixStartNotHeldByAnEarlierRunsDirectory(t *testing.T) {
	e := newFixStartEnv(t)
	created := e.now().Add(-time.Hour)
	reopened := e.sessionIn(0, "/tmp/elsewhere", created)
	e.cwdIn(reopened, fixDir, created, created.Add(time.Minute))
	e.run()
	assert.Len(t, e.places, 1)
}

// With the last place held by a start still in flight the fix is refused
// before its worktree is made.
func TestMerge_FixRefusedByAStartInFlightMakesNoWorktree(t *testing.T) {
	e := newFixStartEnv(t)
	_, err := db.SetWatchmanProjectSetting(e.db, e.wb, "parallel_sessions", "1", e.now())
	e.must(err)
	_, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartDrive,
		StartedAt: e.now()}, MaxStartsPerDay, e.now().Add(-startWindow))
	e.must(err)
	require.True(t, ok)
	e.run()
	assert.Empty(t, e.briefs)
	assert.Empty(t, e.gh.madeFor(), "no worktree for a refused start")
	e.wantQueued(e.itemID, StartRetryAfter)

	e.advance(StartRetryAfter)
	e.run()
	assert.Len(t, e.places, 1)
}

// The 6 h park names the session that held the checkout, on a first request
// and on a failed start's retry alike.
func TestMerge_FixParkNamesTheSessionInItsCheckout(t *testing.T) {
	for _, retry := range []bool{false, true} {
		t.Run("retry "+strconv.FormatBool(retry), func(t *testing.T) {
			e := newFixStartEnv(t)
			if retry {
				e.startErr = errors.New("boom")
				e.run()
				e.startErr = nil
				e.advance(StartRetryAfter)
			}
			other := e.sessionIn(0, fixDir, e.now().Add(-time.Hour))
			e.run()
			e.advance(fixWaitMax)
			e.run()
			e.wantParked(fixParkPrefix + "Waiting for session #" + strconv.FormatInt(other, 10) + " before a fix of task/export")
		})
	}
}

// The start is told its claim, which the session's insert links to the row.
func TestMerge_FixStartCarriesItsClaim(t *testing.T) {
	e := newFixStartEnv(t)
	start := e.twin.d.StartSessionIn
	var carried int64
	e.twin.d.StartSessionIn = func(ctx context.Context, p StartPlace) (int64, error) {
		carried = db.WatchmanStartClaim(ctx)
		return start(ctx, p)
	}
	e.run()
	require.Len(t, e.places, 1)
	var claim int64
	e.must(e.db.QueryRow(`SELECT id FROM watchman_starts`).Scan(&claim))
	assert.Equal(t, claim, carried)
}

// The retry of a failed fix start waits for the checkout like the first one.
func TestMerge_FixRetryWaitsForTheSessionInItsCheckout(t *testing.T) {
	e := newFixStartEnv(t)
	e.startErr = errors.New("boom")
	e.run()
	require.Len(t, e.briefs, 1)
	e.startErr = nil
	other := e.sessionIn(0, fixDir, e.now().Add(-time.Hour))
	e.advance(StartRetryAfter)
	e.run()
	assert.Len(t, e.briefs, 1)
	assert.Equal(t, 1, e.claims())
	assert.Equal(t, "waiting_fix", e.full(e.itemID).State)

	e.setRun(other, false)
	e.advance(StartRetryAfter)
	e.run()
	assert.Len(t, e.briefs, 2)
}

// Whether the checkout is free cannot be read: no fix session starts.
func TestMerge_FixStartHeldWhenTheRunCannotBeRead(t *testing.T) {
	e := newFixStartEnv(t)
	e.sessionIn(0, fixDir, e.now().Add(-time.Hour))
	e.twin.d.Live = func(context.Context, int64) (askanswer.LiveRun, bool, error) {
		return askanswer.LiveRun{}, false, errors.New("host closed")
	}
	e.run()
	assert.Empty(t, e.briefs)
	assert.Zero(t, e.claims())
}
