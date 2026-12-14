package db

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var checkinT0 = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

// checkinGoal is a goal on a new target of a new workbench, handed over by
// its target row at checkinT0.
func checkinGoal(t *testing.T, d *DB) (wb, goal int64) {
	t.Helper()
	wb = newTestWorkbench(t, d)
	goal = childTarget(t, d, wb, 0)
	plantGoal(t, d, goal)
	armCheckinTarget(t, d, goal, checkinT0)
	return wb, goal
}

func armCheckinTarget(t *testing.T, d *DB, target int64, at time.Time) {
	t.Helper()
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: target, ArmedAt: at, ArmedBy: "desktop"}))
}

type checkinState struct {
	Due, Slot, ArmedAt, At sql.NullString
	Failures               int
	AskID, ReplyID         sql.NullInt64
}

func readCheckin(t *testing.T, d *DB, goal int64) checkinState {
	t.Helper()
	var s checkinState
	require.NoError(t, d.QueryRow(`SELECT checkin_due_at, checkin_slot, checkin_armed_at, checkin_at, checkin_failures, checkin_ask_id, checkin_reply_id
		FROM watchman_goals WHERE target_id = ?`, goal).Scan(&s.Due, &s.Slot, &s.ArmedAt, &s.At, &s.Failures, &s.AskID, &s.ReplyID))
	return s
}

func claimCheckins(t *testing.T, d *DB, now time.Time) []WatchmanCheckinClaim {
	t.Helper()
	got, err := d.ClaimWatchmanCheckins(context.Background(), now)
	require.NoError(t, err)
	return got
}

func setCheckinDue(t *testing.T, d *DB, goal int64, due time.Time) {
	t.Helper()
	_, err := d.Exec(`UPDATE watchman_goals SET checkin_due_at = ? WHERE target_id = ?`, wmTime(due), goal)
	require.NoError(t, err)
}

func setCheckinEvery(t *testing.T, d *DB, wb int64, value string) {
	t.Helper()
	_, err := SetWatchmanProjectSetting(d, wb, "checkin_every", value, checkinT0)
	require.NoError(t, err)
}

func nullTime(at time.Time) sql.NullString { return sql.NullString{String: wmTime(at), Valid: true} }

// scheduled runs the first pass, which schedules the goal now + 2h.
func scheduled(t *testing.T, d *DB, goal int64) time.Time {
	t.Helper()
	require.Empty(t, claimCheckins(t, d, checkinT0))
	due := checkinT0.Add(2 * time.Hour)
	require.Equal(t, nullTime(due), readCheckin(t, d, goal).Due)
	return due
}

func TestWatchmanCheckinInterval(t *testing.T) {
	for v, want := range map[string]time.Duration{"6h": 6 * time.Hour, "4h": 4 * time.Hour, "3h": 3 * time.Hour, "2h": 2 * time.Hour, "1h": time.Hour} {
		got, ok := WatchmanCheckinInterval(v)
		assert.True(t, ok, v)
		assert.Equal(t, want, got, v)
	}
	for _, v := range []string{"off", "", "5h"} {
		got, ok := WatchmanCheckinInterval(v)
		assert.False(t, ok, v)
		assert.Zero(t, got, v)
	}
	assert.Equal(t, []string{"off", "6h", "4h", "3h", "2h", "1h"}, WatchmanProjectSettingKeys["checkin_every"])
	assert.Equal(t, "2h", watchmanProjectSettingDefault["checkin_every"])
}

func TestClaimWatchmanCheckins_SchedulesNullDue(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	assert.Empty(t, claimCheckins(t, d, due.Add(-time.Second)))

	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	assert.Equal(t, WatchmanCheckinClaim{TargetID: goal, WorkbenchID: wb, Slot: due, Interval: 2 * time.Hour}, got[0])
	s := readCheckin(t, d, goal)
	assert.Equal(t, nullTime(due.Add(WatchmanCheckinLease)), s.Due)
	assert.Equal(t, nullTime(due), s.Slot)
}

func TestClaimWatchmanCheckins_TwoClaimersOneWins(t *testing.T) {
	d1, path := openTemp(t)
	d2, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d2.Close() })
	_, goal := checkinGoal(t, d1)
	due := scheduled(t, d1, goal)

	var wg sync.WaitGroup
	got := make([][]WatchmanCheckinClaim, 2)
	errs := make([]error, 2)
	start := make(chan struct{})
	for i, h := range []*DB{d1, d2} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			got[i], errs[i] = h.ClaimWatchmanCheckins(context.Background(), due)
		}()
	}
	close(start)
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	assert.Equal(t, 1, len(got[0])+len(got[1]), "exactly one claimer gets the slot")
}

func TestClaimWatchmanCheckins_SkipsReachedAndDisarmed(t *testing.T) {
	d := openTestDB(t)
	wb, reached := checkinGoal(t, d)
	disarmed := childTarget(t, d, wb, 0)
	plantGoal(t, d, disarmed)
	armCheckinTarget(t, d, disarmed, checkinT0)
	scheduled(t, d, reached)
	_, err := d.Exec(`UPDATE watchman_goals SET reached_at = ? WHERE target_id = ?`, wmTime(checkinT0), reached)
	require.NoError(t, err)
	_, err = d.DeleteWatchmanArming("target", disarmed)
	require.NoError(t, err)

	assert.Empty(t, claimCheckins(t, d, checkinT0.Add(10*time.Hour)))
	s := readCheckin(t, d, disarmed)
	assert.False(t, s.Due.Valid, "the disarmed goal is no longer scheduled")
	assert.False(t, s.ArmedAt.Valid)
}

func TestClaimWatchmanCheckins_RearmStartsFresh(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	_, err := d.DeleteWatchmanArming("target", goal)
	require.NoError(t, err)
	assert.Empty(t, claimCheckins(t, d, checkinT0.Add(time.Hour)))

	setCheckinDue(t, d, goal, due) // an old due time left behind
	now := checkinT0.Add(5 * time.Hour)
	armCheckinTarget(t, d, goal, now)
	assert.Empty(t, claimCheckins(t, d, now), "the old due time is past, but the new hand-over starts fresh")
	assert.Equal(t, nullTime(now.Add(2*time.Hour)), readCheckin(t, d, goal).Due)
}

func TestClaimWatchmanCheckins_RearmWithinOnePassStartsFresh(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	scheduled(t, d, goal)
	now := checkinT0.Add(5 * time.Hour) // the old due time is past
	_, err := d.DeleteWatchmanArming("target", goal)
	require.NoError(t, err)
	armCheckinTarget(t, d, goal, now.Add(-30*time.Second))

	assert.Empty(t, claimCheckins(t, d, now))
	s := readCheckin(t, d, goal)
	assert.Equal(t, nullTime(now.Add(2*time.Hour)), s.Due)
	assert.Equal(t, sql.NullString{String: wmArmTime(now.Add(-30 * time.Second)), Valid: true}, s.ArmedAt)
}

func TestClaimWatchmanCheckins_NewSessionArmKeepsDue(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	goal := childTarget(t, d, wb, 0)
	plantGoal(t, d, goal)
	s1 := driveSession(t, d, wb, goal)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: s1, ArmedAt: checkinT0, ArmedBy: "desktop"}))
	due := scheduled(t, d, goal)
	assert.Equal(t, sql.NullString{String: watchmanCheckinSessionsKey, Valid: true}, readCheckin(t, d, goal).ArmedAt)

	s2 := driveSession(t, d, wb, goal)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: s2, ArmedAt: checkinT0.Add(time.Hour), ArmedBy: "desktop"}))
	assert.Empty(t, claimCheckins(t, d, checkinT0.Add(time.Hour)))
	assert.Equal(t, nullTime(due), readCheckin(t, d, goal).Due)
}

func TestClaimWatchmanCheckins_EarliestSessionClosedKeepsDue(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	s1, s2 := driveSession(t, d, wb, goal), driveSession(t, d, wb, goal)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: s1, ArmedAt: checkinT0.Add(-time.Hour), ArmedBy: "desktop"}))
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: s2, ArmedAt: checkinT0.Add(time.Minute), ArmedBy: "desktop"}))
	due := scheduled(t, d, goal)
	before := readCheckin(t, d, goal)

	_, err := d.DeleteWatchmanArming("session", s1)
	require.NoError(t, err)
	assert.Empty(t, claimCheckins(t, d, checkinT0.Add(time.Hour)))
	after := readCheckin(t, d, goal)
	assert.Equal(t, nullTime(due), after.Due)
	assert.Equal(t, before.ArmedAt, after.ArmedAt)
	assert.Equal(t, sql.NullString{String: wmArmTime(checkinT0), Valid: true}, after.ArmedAt)
}

func TestClaimWatchmanCheckins_ArmedAncestorIsTheHandover(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	root := childTarget(t, d, wb, 0)
	goal := childTarget(t, d, wb, root)
	plantGoal(t, d, goal)
	armCheckinTarget(t, d, root, checkinT0)
	scheduled(t, d, goal)
	assert.Equal(t, sql.NullString{String: wmArmTime(checkinT0), Valid: true}, readCheckin(t, d, goal).ArmedAt)
}

func TestClaimWatchmanCheckins_RepressHandoverStartsFresh(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	scheduled(t, d, goal)
	now := checkinT0.Add(90 * time.Minute)
	armCheckinTarget(t, d, goal, now) // Hand over pressed again
	assert.Empty(t, claimCheckins(t, d, now))
	assert.Equal(t, nullTime(now.Add(2*time.Hour)), readCheckin(t, d, goal).Due)
}

func TestClaimWatchmanCheckins_OffNeverClaims(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	setCheckinEvery(t, d, wb, "off")
	for _, at := range []time.Duration{0, 3 * time.Hour, 30 * time.Hour} {
		assert.Empty(t, claimCheckins(t, d, checkinT0.Add(at)))
	}
	setCheckinDue(t, d, goal, checkinT0)
	assert.Empty(t, claimCheckins(t, d, checkinT0.Add(40*time.Hour)), "a past due time is not claimed while off")
}

func TestClaimWatchmanCheckins_AfterPauseOneSlot(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	scheduled(t, d, goal)
	now := checkinT0.Add(20 * time.Hour)
	setCheckinDue(t, d, goal, now.Add(-10*time.Hour))
	got := claimCheckins(t, d, now)
	require.Len(t, got, 1)
	assert.Equal(t, now.Add(-10*time.Hour), got[0].Slot)
	assert.Empty(t, claimCheckins(t, d, now))
}

// answeredCheckinAsk files an ask for goal's check-in, answered at.
func answeredCheckinAsk(t *testing.T, d *DB, wb, goal int64, at time.Time) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO owner_asks (project_id, target_id, kind, title, status, answer, answered_at)
		VALUES (?, ?, 'question', 'Which way?', 'answered', '{"note":"left"}', ?)`, wb, goal, wmTime(at))
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return SetWatchmanCheckinAskTx(tx, goal, id) }))
	return id
}

func TestClaimWatchmanCheckins_AnsweredAskClaimsEarlyOnce(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	replyAt := due.Add(time.Minute)
	require.NoError(t, d.FinishWatchmanCheckin(context.Background(), goal, got[0].Slot, replyAt, 7))
	answeredCheckinAsk(t, d, wb, goal, replyAt.Add(10*time.Minute))

	now := replyAt.Add(20 * time.Minute)
	got = claimCheckins(t, d, now)
	require.Len(t, got, 1, "the answer brings the check-in forward")
	assert.Equal(t, now, got[0].Slot)
	s := readCheckin(t, d, goal)
	assert.False(t, s.AskID.Valid, "the trigger is consumed")
	assert.Empty(t, claimCheckins(t, d, now))
	assert.Empty(t, claimCheckins(t, d, now.Add(time.Minute)))
}

func TestClaimWatchmanCheckins_AnsweredAskBeforeLastCheckinIgnored(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	ask := answeredCheckinAsk(t, d, wb, goal, due.Add(-time.Hour))
	require.NoError(t, d.FinishWatchmanCheckin(context.Background(), goal, got[0].Slot, due.Add(time.Minute), 7))
	assert.Empty(t, claimCheckins(t, d, due.Add(20*time.Minute)))
	assert.Equal(t, sql.NullInt64{Int64: ask, Valid: true}, readCheckin(t, d, goal).AskID)
}

func TestClaimWatchmanCheckins_AnsweredAskWaitsForSlotInFlight(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	ask := answeredCheckinAsk(t, d, wb, goal, due.Add(time.Minute))

	assert.Empty(t, claimCheckins(t, d, due.Add(5*time.Minute)))
	s := readCheckin(t, d, goal)
	assert.Equal(t, sql.NullInt64{Int64: ask, Valid: true}, s.AskID, "the ask id stays while a slot is in flight")
	assert.Equal(t, nullTime(due.Add(WatchmanCheckinLease)), s.Due)
}

func TestClaimWatchmanCheckins_LeaseExpiryReclaimsSameSlot(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	first := claimCheckins(t, d, due)
	require.Len(t, first, 1)
	assert.Empty(t, claimCheckins(t, d, due.Add(WatchmanCheckinLease-time.Second)))
	again := claimCheckins(t, d, due.Add(WatchmanCheckinLease))
	require.Len(t, again, 1)
	assert.Equal(t, first[0].Slot, again[0].Slot)
}

func TestClaimWatchmanCheckins_IntervalChangeAppliesAfterNextFinish(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	setCheckinEvery(t, d, wb, "6h")
	assert.Empty(t, claimCheckins(t, d, checkinT0))
	due := checkinT0.Add(6 * time.Hour)
	require.Equal(t, nullTime(due), readCheckin(t, d, goal).Due)

	setCheckinEvery(t, d, wb, "1h")
	assert.Empty(t, claimCheckins(t, d, checkinT0.Add(time.Hour+time.Minute)), "the stored due time stands")
	require.Equal(t, nullTime(due), readCheckin(t, d, goal).Due)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	assert.Equal(t, time.Hour, got[0].Interval)
	replyAt := due.Add(2 * time.Minute)
	require.NoError(t, d.FinishWatchmanCheckin(context.Background(), goal, got[0].Slot, replyAt, 7))
	assert.Equal(t, nullTime(replyAt.Add(time.Hour)), readCheckin(t, d, goal).Due)
}

func TestFinishWatchmanCheckin_RecordsReply(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	_, err := d.FailWatchmanCheckin(context.Background(), goal, got[0].Slot, due)
	require.NoError(t, err)
	replyAt := due.Add(3 * time.Minute)
	require.NoError(t, d.FinishWatchmanCheckin(context.Background(), goal, got[0].Slot, replyAt, 42))
	s := readCheckin(t, d, goal)
	assert.Equal(t, checkinState{Due: nullTime(replyAt.Add(2 * time.Hour)), ArmedAt: s.ArmedAt, At: nullTime(replyAt),
		ReplyID: sql.NullInt64{Int64: 42, Valid: true}}, s)
}

func TestFinishWatchmanCheckin_OffLeavesDueUnset(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	setCheckinEvery(t, d, wb, "off")
	require.NoError(t, d.FinishWatchmanCheckin(context.Background(), goal, got[0].Slot, due.Add(time.Minute), 7))
	s := readCheckin(t, d, goal)
	assert.False(t, s.Due.Valid)
	assert.False(t, s.Slot.Valid)

	setCheckinEvery(t, d, wb, "3h")
	now := due.Add(time.Hour)
	assert.Empty(t, claimCheckins(t, d, now))
	assert.Equal(t, nullTime(now.Add(3*time.Hour)), readCheckin(t, d, goal).Due)
}

func TestFinishWatchmanCheckin_StaleSlotNoop(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	require.Len(t, claimCheckins(t, d, due), 1)
	before := readCheckin(t, d, goal)
	ctx := context.Background()
	stale := due.Add(-2 * time.Hour)
	require.NoError(t, d.FinishWatchmanCheckin(ctx, goal, stale, due.Add(time.Minute), 7))
	require.NoError(t, d.DeferWatchmanCheckin(ctx, goal, stale, due))
	require.NoError(t, d.DropWatchmanCheckin(ctx, goal, stale))
	skipped, err := d.FailWatchmanCheckin(ctx, goal, stale, due)
	require.NoError(t, err)
	assert.False(t, skipped)
	assert.Equal(t, before, readCheckin(t, d, goal))
}

func TestWatchmanCheckin_BusyRetriesWithoutCounting(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	now := due.Add(time.Minute)
	require.NoError(t, d.DeferWatchmanCheckin(context.Background(), goal, got[0].Slot, now))
	s := readCheckin(t, d, goal)
	assert.Equal(t, nullTime(now.Add(WatchmanCheckinBusyBackoff)), s.Due)
	assert.Equal(t, 0, s.Failures)
	assert.Equal(t, nullTime(due), s.Slot)

	again := claimCheckins(t, d, now.Add(WatchmanCheckinBusyBackoff))
	require.Len(t, again, 1)
	assert.Equal(t, got[0].Slot, again[0].Slot)
	assert.Equal(t, 0, again[0].Failures)
}

func TestWatchmanCheckin_ThirdFailureSkipsSlot(t *testing.T) {
	d, path := openTemp(t)
	_, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	ctx := context.Background()
	now := due
	var slot time.Time
	for i := range 2 {
		got := claimCheckins(t, d, now)
		require.Len(t, got, 1)
		assert.Equal(t, i, got[0].Failures)
		slot = got[0].Slot
		skipped, err := d.FailWatchmanCheckin(ctx, goal, slot, now.Add(time.Minute))
		require.NoError(t, err)
		assert.False(t, skipped)
		assert.Equal(t, nullTime(now.Add(WatchmanCheckinLease)), readCheckin(t, d, goal).Due, "the lease stays")
		now = now.Add(WatchmanCheckinLease)
	}
	require.NoError(t, d.Close())
	d, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })

	got := claimCheckins(t, d, now)
	require.Len(t, got, 1)
	assert.Equal(t, 2, got[0].Failures, "the count survives a restart")
	skipped, err := d.FailWatchmanCheckin(ctx, goal, got[0].Slot, now)
	require.NoError(t, err)
	assert.True(t, skipped)
	s := readCheckin(t, d, goal)
	assert.False(t, s.Slot.Valid)
	assert.Equal(t, 0, s.Failures)
	assert.Equal(t, nullTime(now.Add(2*time.Hour)), s.Due)
	assert.Equal(t, slot, got[0].Slot)
}

func TestDropWatchmanCheckin_ReachedInFlight(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	_, err := d.FailWatchmanCheckin(context.Background(), goal, got[0].Slot, due)
	require.NoError(t, err)
	require.NoError(t, d.DropWatchmanCheckin(context.Background(), goal, got[0].Slot))
	s := readCheckin(t, d, goal)
	assert.False(t, s.Slot.Valid)
	assert.Equal(t, 0, s.Failures)
	assert.Equal(t, nullTime(due.Add(WatchmanCheckinLease)), s.Due, "the due time is untouched")
}

func TestClaimWatchmanCheckins_DisarmedWithLeaseKeepsSlotForDrop(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	_, err := d.DeleteWatchmanArming("target", goal)
	require.NoError(t, err)

	assert.Empty(t, claimCheckins(t, d, due.Add(time.Minute)))
	s := readCheckin(t, d, goal)
	assert.Equal(t, nullTime(due), s.Slot, "the run in flight still ends its slot")
	assert.False(t, s.ArmedAt.Valid)

	// The run was lost: once its lease is over, the slot goes.
	assert.Empty(t, claimCheckins(t, d, due.Add(WatchmanCheckinLease)))
	s = readCheckin(t, d, goal)
	assert.False(t, s.Slot.Valid)
	assert.False(t, s.Due.Valid)
}
