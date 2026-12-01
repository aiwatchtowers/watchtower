package watchmanact

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// startEnv is a twinEnv whose target is armed itself, with a fake clock and
// a scripted StartSession.
type startEnv struct {
	*twinEnv
	now      time.Time
	startErr error
	calls    int
	live     int64 // the live session LiveForTarget reports (0 = none)
}

func newStartEnv(t *testing.T) *startEnv {
	t.Helper()
	e := &startEnv{twinEnv: newTwinEnv(t), now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	e.disarm()
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: e.now, ArmedBy: "cli"}))
	e.twin.d.Clock = func() time.Time { return e.now }
	e.twin.d.StartSession = func(context.Context, int64, int64, string) error {
		e.calls++
		return e.startErr
	}
	e.twin.d.LiveForTarget = func(context.Context, int64) (int64, bool, error) { return e.live, e.live != 0, nil }
	return e
}

func (e *startEnv) req(item int64) StartReq {
	return StartReq{WorkbenchID: e.wb, TargetID: e.target, ItemID: item, Cause: db.WatchmanStartDrive, Brief: "go", CapCause: "next leaf"}
}

func (e *startEnv) start(r StartReq) bool {
	e.t.Helper()
	ok, _ := e.twin.startForTarget(context.Background(), r)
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

// fill claims n starts of other causes, so the target sits n/10 of the cap.
func (e *startEnv) fill(n int) {
	e.t.Helper()
	for i := 0; i < n; i++ {
		_, ok, err := e.db.ClaimWatchmanStart(context.Background(),
			db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartRestart, StartedAt: e.now}, MaxStartsPerDay, e.now.Add(-startWindow))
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

func TestStart_OneLivePerTarget(t *testing.T) {
	e := newStartEnv(t)
	e.live = 77
	assert.False(t, e.start(e.req(0)))
	assert.Zero(t, e.calls)
	// A restart replaces its own session: that one does not count.
	r := e.req(0)
	r.Cause, r.Replacing = db.WatchmanStartRestart, 77
	assert.True(t, e.start(r))
	assert.Equal(t, 1, e.calls)
}

func TestDrive_CapHitParksOnceWithCause(t *testing.T) {
	e := newStartEnv(t)
	for i := 0; i < MaxStartsPerDay; i++ {
		require.True(t, e.start(e.req(0)), "start %d", i)
	}
	item := e.mergeItem(1)
	r := e.req(item)
	r.CapCause = "the next leaf"
	assert.False(t, e.start(r), "the 11th start is refused")
	assert.Equal(t, MaxStartsPerDay, e.calls)
	cards := e.driveCards(db.WatchmanCardCap)
	require.Len(t, cards, 1)
	assert.Equal(t, "parked", cards[0].Outcome)
	assert.Equal(t, "the target keeps restarting — last cause: the next leaf", cards[0].ParkReason)
	assert.Equal(t, "superseded", e.item(item).Outcome)

	second := e.mergeItem(2)
	assert.False(t, e.start(e.req(second)))
	assert.Len(t, e.driveCards(db.WatchmanCardCap), 1, "a second cap hit the same day adds no card")
	assert.Equal(t, "superseded", e.item(second).Outcome)
}

func TestStart_DisarmedTargetNoStart(t *testing.T) {
	e := newStartEnv(t)
	_, err := e.db.DeleteWatchmanArming("target", e.target)
	e.must(err)
	assert.False(t, e.start(e.req(0)))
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
	assert.False(t, e.start(e.req(0)))
	assert.Zero(t, e.calls)
}

func TestStart_FailedStartRetriesAfter10mThenParks(t *testing.T) {
	e := newStartEnv(t)
	item := e.mergeItem(1)
	e.startErr = errors.New("boom")
	r := e.req(item)

	ok, err := e.twin.startForTarget(context.Background(), r)
	assert.False(t, ok)
	assert.Error(t, err, "a failure with tries left is reported")
	assert.Equal(t, 1, e.calls)

	e.now = e.now.Add(StartRetryAfter - time.Second)
	assert.False(t, e.start(r), "no retry before 10 minutes")
	assert.Equal(t, 1, e.calls)

	e.now = e.now.Add(time.Second)
	assert.False(t, e.start(r))
	assert.Equal(t, 2, e.calls)
	assert.Empty(t, e.driveCards(db.WatchmanCardStartFailed))

	e.now = e.now.Add(StartRetryAfter)
	ok, err = e.twin.startForTarget(context.Background(), r)
	assert.False(t, ok)
	assert.NoError(t, err, "the final failure ends in a card")
	assert.Equal(t, 3, e.calls)
	cards := e.driveCards(db.WatchmanCardStartFailed)
	require.Len(t, cards, 1)
	assert.Equal(t, "parked", cards[0].Outcome)
	assert.Equal(t, "starting the next session: boom", cards[0].ParkReason)
	assert.Equal(t, "superseded", e.item(item).Outcome)

	e.now = e.now.Add(time.Hour)
	assert.False(t, e.start(r), "retries are spent")
	assert.Equal(t, 3, e.calls)
	assert.Len(t, e.driveCards(db.WatchmanCardStartFailed), 1)
}

func TestStart_CapCheckedBeforeRetryPark(t *testing.T) {
	e := newStartEnv(t)
	e.fill(8)
	item := e.mergeItem(1)
	e.startErr = errors.New("boom")
	r := e.req(item)
	r.Cause = db.WatchmanStartFix
	e.start(r) // the 9th start fails
	e.now = e.now.Add(StartRetryAfter)
	e.start(r) // the 10th fails: the cap is reached before a third try
	e.now = e.now.Add(StartRetryAfter)
	assert.False(t, e.start(r))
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
		e.start(r)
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
		e.start(failing)
		e.now = e.now.Add(StartRetryAfter)
	}
	require.Len(t, e.driveCards(db.WatchmanCardStartFailed), 1)
	e.fill(MaxStartsPerDay - MaxAttempts)

	item := e.mergeItem(1)
	r := e.req(item)
	r.Cause = db.WatchmanStartFix
	assert.False(t, e.start(r))
	require.Len(t, e.driveCards(db.WatchmanCardCap), 1, "the failure card does not suppress the cap card")
	assert.Equal(t, "superseded", e.item(item).Outcome)
}

func TestStart_CardsAreSeparateRows(t *testing.T) {
	e := newStartEnv(t)
	e.fill(MaxStartsPerDay)
	// A cap card from yesterday, outside the window.
	yesterday := e.now.Add(-25 * time.Hour)
	e.must(e.db.ParkWatchmanStartCard(context.Background(), db.WatchmanStartCard{WorkbenchID: e.wb, TargetID: e.target, RefID: -1,
		Category: db.WatchmanCardCap, ParkReason: "the target keeps restarting — last cause: old"}, yesterday))
	assert.False(t, e.start(e.req(0)), "today's cap hit")
	// The "Target finished" entry: ref ('target', T).
	_, err := e.db.Exec(`INSERT INTO watchman_items (workbench_id, target_id, kind, ref_kind, ref_id, state, outcome, category, created_at)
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
	assert.False(t, e.start(e.req(0)), "the retry rule applies to the orphan claim")
	assert.Zero(t, e.calls)
	e.now = e.now.Add(StartRetryAfter)
	assert.True(t, e.start(e.req(0)))
}

func TestStart_SuccessMarksTheStartMade(t *testing.T) {
	e := newStartEnv(t)
	require.True(t, e.start(e.req(0)))
	var ok int
	e.must(e.db.QueryRow(`SELECT ok FROM watchman_starts WHERE target_id = ?`, e.target).Scan(&ok))
	assert.Equal(t, 1, ok)
}
