package watchmanact

import (
	"context"
	"errors"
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
	e.twin.d.StartSession = func(_ context.Context, _, _ int64, brief string) (int64, error) {
		e.briefs = append(e.briefs, brief)
		if e.startErr != nil {
			return 0, e.startErr
		}
		e.nextSID++
		e.live[600+e.nextSID] = true
		return 600 + e.nextSID, nil
	}
	e.twin.d.LiveForTarget = func(_ context.Context, _, except int64) (int64, bool, error) {
		for id, ok := range e.live {
			if ok && id != except {
				return id, true, nil
			}
		}
		return 0, false, nil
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

func TestMerge_FixRequestCannotTypeStartsSession(t *testing.T) {
	e := newFixStartEnv(t)
	e.port.mu.Lock()
	e.port.live[e.session] = true
	e.port.outcome = askanswer.DeliverNoPasteMode
	e.port.mu.Unlock()
	e.run()
	assert.Len(t, e.briefs, 1, "a session this host cannot type into is replaced by a fix session")
	assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
}

func TestMerge_FixRequestDeliveredToLiveSession(t *testing.T) {
	e := newFixStartEnv(t)
	e.port.mu.Lock()
	e.port.live[e.session] = true
	e.port.mu.Unlock()
	e.run()
	assert.Empty(t, e.briefs, "a live session takes the line; nothing starts")
	assert.Equal(t, []string{conflictLine("main") + " " + fixSuffix("task/export")}, e.lines())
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
	e.disarm()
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
// recorded: the item is leased again, the live fix session blocks a second
// start, and the request is recorded.
func TestMerge_FixCrashAfterStartDoesNotStartTwice(t *testing.T) {
	e := newFixStartEnv(t)
	e.live[601] = true
	_, ok, err := e.db.ClaimWatchmanStart(context.Background(),
		db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartFix, ItemID: e.itemID, StartedAt: e.now()}, MaxStartsPerDay, e.now().Add(-startWindow))
	e.must(err)
	require.True(t, ok)
	e.run()
	assert.Empty(t, e.briefs)
	assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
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
