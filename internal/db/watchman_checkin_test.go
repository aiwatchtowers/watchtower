package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"runtime"
	"strings"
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
	setCheckinEveryAt(t, d, wb, value, checkinT0)
}

func setCheckinEveryAt(t *testing.T, d *DB, wb int64, value string, now time.Time) {
	t.Helper()
	_, err := SetWatchmanProjectSetting(d, wb, "checkin_every", value, now)
	require.NoError(t, err)
}

func nullTime(at time.Time) sql.NullString { return sql.NullString{String: wmTime(at), Valid: true} }

// scheduled runs the first pass, which schedules the goal now + 5 min.
func scheduled(t *testing.T, d *DB, goal int64) time.Time {
	t.Helper()
	require.Empty(t, claimCheckins(t, d, checkinT0))
	due := checkinT0.Add(5 * time.Minute)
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
	assert.Equal(t, []string{"off", "6h", "4h", "3h", "2h", "1h", "30m", "15m"}, WatchmanProjectSettingKeys["checkin_every"])
	assert.Equal(t, "30m", watchmanProjectSettingDefault["checkin_every"])
}

func TestWatchmanCheckinInterval_Minutes(t *testing.T) {
	for v, want := range map[string]time.Duration{"15m": 15 * time.Minute, "30m": 30 * time.Minute} {
		got, ok := WatchmanCheckinInterval(v)
		assert.True(t, ok, v)
		assert.Equal(t, want, got, v)
	}
}

func TestWatchmanCheckinDigest_ClaimIsTheFence(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	ctx := context.Background()
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)

	empty, err := d.WatchmanCheckinDigest(ctx, goal)
	require.NoError(t, err)
	assert.Empty(t, empty)

	require.NoError(t, d.SetWatchmanCheckinDigest(ctx, got[0], "one"))
	stored, err := d.WatchmanCheckinDigest(ctx, goal)
	require.NoError(t, err)
	assert.Equal(t, "one", stored)

	// The run outlives its lease and another one takes the slot: its late
	// digest is dropped.
	again := claimCheckins(t, d, got[0].Lease)
	require.Len(t, again, 1)
	require.NoError(t, d.SetWatchmanCheckinDigest(ctx, got[0], "late"))
	stored, err = d.WatchmanCheckinDigest(ctx, goal)
	require.NoError(t, err)
	assert.Equal(t, "one", stored)

	_, err = d.WatchmanCheckinDigest(ctx, goal+1000)
	assert.ErrorIs(t, err, sql.ErrNoRows)
}

// A report whose digest was not stored ends the slot as any report does and
// forgets the digest of the one before it; a run that lost the slot forgets
// nothing.
func TestFinishWatchmanCheckinDigestLost(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	ctx := context.Background()
	due := scheduled(t, d, goal)
	stale := claimCheckins(t, d, due)
	require.Len(t, stale, 1)
	require.NoError(t, d.SetWatchmanCheckinDigest(ctx, stale[0], "one"))
	digest := func() string {
		t.Helper()
		stored, err := d.WatchmanCheckinDigest(ctx, goal)
		require.NoError(t, err)
		return stored
	}
	got := claimCheckins(t, d, stale[0].Lease)
	require.Len(t, got, 1)
	before := readCheckin(t, d, goal)
	require.NoError(t, d.FinishWatchmanCheckinDigestLost(ctx, stale[0], due, due, 7))
	assert.Equal(t, before, readCheckin(t, d, goal))
	assert.Equal(t, "one", digest())

	replyAt := got[0].Slot.Add(20 * time.Minute)
	require.NoError(t, d.FinishWatchmanCheckinDigestLost(ctx, got[0], replyAt, replyAt, 8))
	assert.Empty(t, digest())
	after := readCheckin(t, d, goal)
	assert.False(t, after.Slot.Valid)
	assert.Equal(t, nullTime(replyAt.Add(30*time.Minute)), after.Due)
}

// A new hand-over forgets the digest, so its first report always comes; a pass
// that only finds the same hand-over keeps it.
func TestWatchmanCheckinDigest_NewHandOverForgetsIt(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	ctx := context.Background()
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	require.NoError(t, d.SetWatchmanCheckinDigest(ctx, got[0], "one"))
	require.NoError(t, d.FinishWatchmanCheckin(ctx, got[0], due, due, 7))
	digest := func() string {
		t.Helper()
		stored, err := d.WatchmanCheckinDigest(ctx, goal)
		require.NoError(t, err)
		return stored
	}
	require.Empty(t, claimCheckins(t, d, due.Add(time.Minute)))
	require.Equal(t, "one", digest())

	armCheckinTarget(t, d, goal, due.Add(2*time.Minute))
	require.Empty(t, claimCheckins(t, d, due.Add(3*time.Minute)))
	require.Empty(t, digest())
}

// A quiet slot moves the due time by the interval from the slot, so the
// minute the pass was late does not add up; it says nothing of a report.
func TestSkipWatchmanCheckinQuiet(t *testing.T) {
	ctx := context.Background()
	claimed := func(t *testing.T) (d *DB, wb, goal int64, c WatchmanCheckinClaim) {
		t.Helper()
		d = openTestDB(t)
		wb, goal = checkinGoal(t, d)
		due := scheduled(t, d, goal)
		got := claimCheckins(t, d, due)
		require.Len(t, got, 1)
		require.NoError(t, d.SetWatchmanCheckinDigest(ctx, got[0], "one"))
		_, err := d.Exec(`UPDATE watchman_goals SET checkin_at = '2026-12-14T08:00:00Z', checkin_reply_id = 7, checkin_failures = 1`)
		require.NoError(t, err)
		return d, wb, goal, got[0]
	}
	t.Run("the next slot", func(t *testing.T) {
		d, wb, goal, c := claimed(t)
		setCheckinEvery(t, d, wb, "3h") // saved while the slot ran
		before := readCheckin(t, d, goal)
		require.NoError(t, d.SkipWatchmanCheckinQuiet(ctx, c, c.Slot.Add(time.Minute)))
		want := before
		want.Due, want.Slot, want.Failures = nullTime(c.Slot.Add(3*time.Hour)), sql.NullString{}, 0
		assert.Equal(t, want, readCheckin(t, d, goal))
		stored, err := d.WatchmanCheckinDigest(ctx, goal)
		require.NoError(t, err)
		assert.Equal(t, "one", stored)
	})
	t.Run("a slot long past starts from now", func(t *testing.T) {
		d, _, goal, c := claimed(t) // the Mac slept
		now := c.Slot.Add(5 * time.Hour)
		require.NoError(t, d.SkipWatchmanCheckinQuiet(ctx, c, now))
		assert.Equal(t, nullTime(now.Add(30*time.Minute)), readCheckin(t, d, goal).Due)
	})
	t.Run("switched off", func(t *testing.T) {
		d, wb, goal, c := claimed(t)
		setCheckinEvery(t, d, wb, "off")
		require.NoError(t, d.SkipWatchmanCheckinQuiet(ctx, c, c.Slot))
		assert.Equal(t, nullTime(c.Slot.Add(c.Interval)), readCheckin(t, d, goal).Due)
	})
	t.Run("another run has the slot", func(t *testing.T) {
		d, _, goal, c := claimed(t)
		require.Len(t, claimCheckins(t, d, c.Lease), 1)
		before := readCheckin(t, d, goal)
		require.NoError(t, d.SkipWatchmanCheckinQuiet(ctx, c, c.Lease))
		assert.Equal(t, before, readCheckin(t, d, goal))
	})
}

func TestWatchmanCheckinPRSeen_FirstWriterWins(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	ctx := context.Background()

	seen, raw, err := d.WatchmanCheckinPRSeen(ctx, goal)
	require.NoError(t, err)
	assert.Empty(t, seen)
	assert.Empty(t, raw)

	require.NoError(t, d.SetWatchmanCheckinPRSeen(ctx, goal, raw, map[int64]string{7: "OPEN|green||0"}))
	require.NoError(t, d.SetWatchmanCheckinPRSeen(ctx, goal, raw, map[int64]string{7: "OPEN|red||0"}), "a lost race is no error")
	seen, raw, err = d.WatchmanCheckinPRSeen(ctx, goal)
	require.NoError(t, err)
	assert.Equal(t, map[int64]string{7: "OPEN|green||0"}, seen)

	require.NoError(t, d.SetWatchmanCheckinPRSeen(ctx, goal, raw, map[int64]string{}))
	seen, _, err = d.WatchmanCheckinPRSeen(ctx, goal)
	require.NoError(t, err)
	assert.Empty(t, seen)

	// A value no reader understands is an empty map, and the next write
	// replaces it.
	_, err = d.Exec(`UPDATE watchman_goals SET checkin_pr_seen = 'junk' WHERE target_id = ?`, goal)
	require.NoError(t, err)
	seen, raw, err = d.WatchmanCheckinPRSeen(ctx, goal)
	require.NoError(t, err)
	assert.Empty(t, seen)
	require.NoError(t, d.SetWatchmanCheckinPRSeen(ctx, goal, raw, map[int64]string{8: "MERGED|green||2"}))
	seen, _, err = d.WatchmanCheckinPRSeen(ctx, goal)
	require.NoError(t, err)
	assert.Equal(t, map[int64]string{8: "MERGED|green||2"}, seen)
}

func TestClaimWatchmanCheckins_SchedulesNullDue(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	assert.Empty(t, claimCheckins(t, d, due.Add(-time.Second)))

	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	assert.Equal(t, WatchmanCheckinClaim{TargetID: goal, WorkbenchID: wb, Slot: due, Lease: due.Add(WatchmanCheckinLease), Interval: 30 * time.Minute}, got[0])
	s := readCheckin(t, d, goal)
	assert.Equal(t, nullTime(due.Add(WatchmanCheckinLease)), s.Due)
	assert.Equal(t, nullTime(due), s.Slot)
}

func TestWatchmanCheckin_FirstDueFiveMinutes(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	assert.Empty(t, claimCheckins(t, d, checkinT0))
	assert.Equal(t, nullTime(checkinT0.Add(5*time.Minute)), readCheckin(t, d, goal).Due)
}

func TestWatchmanCheckin_SecondDueIsTheInterval(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	assert.Empty(t, claimCheckins(t, d, checkinT0))
	first := checkinT0.Add(5 * time.Minute)
	got := claimCheckins(t, d, first)
	require.Len(t, got, 1)
	replyAt := first.Add(time.Minute)
	require.NoError(t, d.FinishWatchmanCheckin(context.Background(), got[0], replyAt, replyAt, 7))
	assert.Equal(t, nullTime(replyAt.Add(30*time.Minute)), readCheckin(t, d, goal).Due)
}

// A goal handed over while reports were off has its start turn ahead: the
// first report comes as soon after switching them on as after a hand-over, and
// an interval change leaves that time alone. After the start turn the due time
// is an interval away.
func TestWatchmanCheckin_SwitchedOnStartTurnComesInFiveMinutes(t *testing.T) {
	for name, c := range map[string]struct {
		every, doneAt string
		wait          time.Duration
	}{
		"start turn ahead": {"6h", "", 5 * time.Minute},
		"start turn done":  {"6h", "2026-12-14T08:00:00Z", 6 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			wb, goal := checkinGoal(t, d)
			_, err := d.Exec(`UPDATE watchman_goals SET start_done_at = ? WHERE target_id = ?`, c.doneAt, goal)
			require.NoError(t, err)
			setCheckinEvery(t, d, wb, "off")
			assert.Empty(t, claimCheckins(t, d, checkinT0))
			off := checkinT0.Add(time.Hour)
			assert.Empty(t, claimCheckins(t, d, off))
			assert.False(t, readCheckin(t, d, goal).Due.Valid, "off: nothing is due")

			on := off.Add(time.Hour)
			setCheckinEveryAt(t, d, wb, c.every, on)
			assert.Empty(t, claimCheckins(t, d, on))
			due := on.Add(c.wait)
			assert.Equal(t, nullTime(due), readCheckin(t, d, goal).Due)
			assert.Empty(t, claimCheckins(t, d, due.Add(-time.Second)))
			if c.doneAt == "" {
				setCheckinEveryAt(t, d, wb, "1h", on.Add(time.Minute))
				assert.Equal(t, nullTime(due), readCheckin(t, d, goal).Due, "an interval change does not put it off")
			}
			assert.Len(t, claimCheckins(t, d, due), 1)
		})
	}
}

func TestWatchmanCheckin_OffSchedulesNothing(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	setCheckinEvery(t, d, wb, "off")
	assert.Empty(t, claimCheckins(t, d, checkinT0))
	s := readCheckin(t, d, goal)
	assert.False(t, s.Due.Valid)
	assert.True(t, s.ArmedAt.Valid, "the hand-over is recorded")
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
	assert.Equal(t, nullTime(now.Add(5*time.Minute)), readCheckin(t, d, goal).Due)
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
	assert.Equal(t, nullTime(now.Add(5*time.Minute)), s.Due)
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
	stamp := sql.NullString{String: watchmanCheckinSessionsKey + ":" + wmArmTime(checkinT0), Valid: true}
	assert.Equal(t, stamp, readCheckin(t, d, goal).ArmedAt)

	s2 := driveSession(t, d, wb, goal)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: s2, ArmedAt: checkinT0.Add(time.Minute), ArmedBy: "desktop"}))
	assert.Empty(t, claimCheckins(t, d, checkinT0.Add(time.Minute)))
	assert.Equal(t, nullTime(due), readCheckin(t, d, goal).Due)

	// The first session closes: the hand-over keeps its time, and a claim holds.
	_, err := d.DeleteWatchmanArming("session", s1)
	require.NoError(t, err)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	assert.Equal(t, stamp, readCheckin(t, d, goal).ArmedAt)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return CheckWatchmanCheckinHoldTx(context.Background(), tx, got[0]) }))
	at, err := WatchmanCheckinHandover(context.Background(), d, goal)
	require.NoError(t, err)
	assert.Equal(t, checkinT0, at)
}

// A row written before the sessions key had a time gets one at the next pass
// and goes on: no new hand-over, the due time and the digest kept.
func TestClaimWatchmanCheckins_SessionsKeyWithoutATimeIsStamped(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	goal := childTarget(t, d, wb, 0)
	plantGoal(t, d, goal)
	s := driveSession(t, d, wb, goal)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: s, ArmedAt: checkinT0, ArmedBy: "desktop"}))
	due := scheduled(t, d, goal)
	// A report older than the arming that is left: the hand-over was no later.
	reported := checkinT0.Add(-time.Hour)
	_, err := d.Exec(`UPDATE watchman_goals SET checkin_armed_at = ?, checkin_at = ?, checkin_digest = 'x' WHERE target_id = ?`,
		watchmanCheckinSessionsKey, wmTime(reported), goal)
	require.NoError(t, err)

	assert.Empty(t, claimCheckins(t, d, checkinT0.Add(time.Minute)))
	after := readCheckin(t, d, goal)
	assert.Equal(t, sql.NullString{String: watchmanCheckinSessionsKey + ":" + wmArmTime(reported), Valid: true}, after.ArmedAt)
	assert.Equal(t, nullTime(due), after.Due)
	digest, err := d.WatchmanCheckinDigest(context.Background(), goal)
	require.NoError(t, err)
	assert.Equal(t, "x", digest)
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
	assert.Empty(t, claimCheckins(t, d, checkinT0.Add(2*time.Minute)))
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
	assert.Equal(t, nullTime(now.Add(5*time.Minute)), readCheckin(t, d, goal).Due)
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

// checkinAsk files an ask, answered at when it is not zero.
func checkinAsk(t *testing.T, d *DB, wb, goal int64, at time.Time) int64 {
	t.Helper()
	status, answer, answeredAt := "open", "", ""
	if !at.IsZero() {
		status, answer, answeredAt = "answered", `{"note":"left"}`, wmTime(at)
	}
	res, err := d.Exec(`INSERT INTO owner_asks (project_id, target_id, kind, title, status, answer, answered_at)
		VALUES (?, ?, 'question', 'Which way?', ?, ?, ?)`, wb, goal, status, answer, answeredAt)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

// answeredCheckinAsk files claim c's check-in ask, answered at.
func answeredCheckinAsk(t *testing.T, d *DB, c WatchmanCheckinClaim, at time.Time) int64 {
	t.Helper()
	id := checkinAsk(t, d, c.WorkbenchID, c.TargetID, at)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return SetWatchmanCheckinAskTx(tx, c, id) }))
	return id
}

func TestClaimWatchmanCheckins_AnsweredAskClaimsEarlyOnce(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	replyAt := due.Add(time.Minute)
	answeredCheckinAsk(t, d, got[0], replyAt.Add(10*time.Minute))
	require.NoError(t, d.FinishWatchmanCheckin(context.Background(), got[0], replyAt, replyAt, 7))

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
	_, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	ask := answeredCheckinAsk(t, d, got[0], due.Add(-time.Hour))
	require.NoError(t, d.FinishWatchmanCheckin(context.Background(), got[0], due.Add(time.Minute), due.Add(time.Minute), 7))
	assert.Empty(t, claimCheckins(t, d, due.Add(20*time.Minute)))
	assert.Equal(t, sql.NullInt64{Int64: ask, Valid: true}, readCheckin(t, d, goal).AskID)
}

func TestClaimWatchmanCheckins_AnsweredAskWaitsForSlotInFlight(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	ask := answeredCheckinAsk(t, d, got[0], due.Add(time.Minute))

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

// A changed checkin_every moves a later report's pending due time by the
// difference (#3048 codex 6): the owner does not wait out the old interval.
func TestClaimWatchmanCheckins_IntervalChangeRetimesPendingDue(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	setCheckinEvery(t, d, wb, "6h")
	first := scheduled(t, d, goal)
	got := claimCheckins(t, d, first)
	require.Len(t, got, 1)
	firstReply := first.Add(time.Minute)
	require.NoError(t, d.FinishWatchmanCheckin(context.Background(), got[0], firstReply, firstReply, 6))
	require.Equal(t, nullTime(firstReply.Add(6*time.Hour)), readCheckin(t, d, goal).Due)

	setCheckinEvery(t, d, wb, "1h")
	due := firstReply.Add(time.Hour)
	require.Equal(t, nullTime(due), readCheckin(t, d, goal).Due)
	got = claimCheckins(t, d, due)
	require.Len(t, got, 1)
	assert.Equal(t, time.Hour, got[0].Interval)
	replyAt := due.Add(2 * time.Minute)
	require.NoError(t, d.FinishWatchmanCheckin(context.Background(), got[0], replyAt, replyAt, 7))
	assert.Equal(t, nullTime(replyAt.Add(time.Hour)), readCheckin(t, d, goal).Due)

	// The undo path (SetWatchmanProjectSettingIf) retimes the same way.
	applied, err := SetWatchmanProjectSettingIf(d, wb, "checkin_every", "1h", "3h", checkinT0)
	require.NoError(t, err)
	require.True(t, applied)
	assert.Equal(t, nullTime(replyAt.Add(3*time.Hour)), readCheckin(t, d, goal).Due)
}

// The pending first report of a hand-over is not moved by an interval change,
// a report of an earlier hand-over notwithstanding.
func TestWatchmanCheckin_IntervalChangeKeepsTheFirstDue(t *testing.T) {
	keeps := func(t *testing.T, d *DB, wb, goal int64, due time.Time) {
		t.Helper()
		for _, v := range []string{"6h", "1h"} {
			setCheckinEveryAt(t, d, wb, v, due.Add(-time.Minute))
			assert.Equal(t, nullTime(due), readCheckin(t, d, goal).Due, v)
		}
	}
	report := func(t *testing.T, d *DB, due time.Time) {
		t.Helper()
		got := claimCheckins(t, d, due)
		require.Len(t, got, 1)
		require.NoError(t, d.FinishWatchmanCheckin(context.Background(), got[0], due.Add(time.Minute), due.Add(time.Minute), 7))
	}
	t.Run("new hand-over", func(t *testing.T) {
		d := openTestDB(t)
		wb, goal := checkinGoal(t, d)
		keeps(t, d, wb, goal, scheduled(t, d, goal))
	})
	t.Run("handed over again after a report", func(t *testing.T) {
		d := openTestDB(t)
		wb, goal := checkinGoal(t, d)
		report(t, d, scheduled(t, d, goal))
		now := checkinT0.Add(time.Hour)
		armCheckinTarget(t, d, goal, now)
		require.Empty(t, claimCheckins(t, d, now))
		keeps(t, d, wb, goal, now.Add(5*time.Minute))
	})
	t.Run("handed over again through a session", func(t *testing.T) {
		d := openTestDB(t)
		wb, goal := checkinGoal(t, d)
		report(t, d, scheduled(t, d, goal))
		_, err := d.DeleteWatchmanArming("target", goal)
		require.NoError(t, err)
		require.Empty(t, claimCheckins(t, d, checkinT0.Add(30*time.Minute)))
		now := checkinT0.Add(time.Hour)
		s := driveSession(t, d, wb, goal)
		require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: s, ArmedAt: now, ArmedBy: "desktop"}))
		require.Empty(t, claimCheckins(t, d, now))
		keeps(t, d, wb, goal, now.Add(5*time.Minute))
	})
	t.Run("a later report of a session hand-over moves", func(t *testing.T) {
		d := openTestDB(t)
		wb := newTestWorkbench(t, d)
		goal := childTarget(t, d, wb, 0)
		plantGoal(t, d, goal)
		s := driveSession(t, d, wb, goal)
		require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: s, ArmedAt: checkinT0, ArmedBy: "desktop"}))
		due := scheduled(t, d, goal)
		report(t, d, due)
		setCheckinEvery(t, d, wb, "6h")
		assert.Equal(t, nullTime(due.Add(time.Minute+6*time.Hour)), readCheckin(t, d, goal).Due)
	})
}

// Switching checkin_every on after a hand-over made while off sets the due
// time of a goal past its start turn from the interval, so a later change
// moves it.
func TestWatchmanCheckin_IntervalChangeRetimesADueSetWhenSwitchedOn(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	_, err := d.Exec(`UPDATE watchman_goals SET start_done_at = '2026-12-14T08:00:00Z' WHERE target_id = ?`, goal)
	require.NoError(t, err)
	setCheckinEvery(t, d, wb, "off")
	assert.Empty(t, claimCheckins(t, d, checkinT0))
	on := checkinT0.Add(time.Hour)
	setCheckinEveryAt(t, d, wb, "6h", on)
	assert.Empty(t, claimCheckins(t, d, on))
	require.Equal(t, nullTime(on.Add(6*time.Hour)), readCheckin(t, d, goal).Due)

	setCheckinEveryAt(t, d, wb, "1h", on.Add(time.Minute))
	assert.Equal(t, nullTime(on.Add(time.Hour)), readCheckin(t, d, goal).Due)
}

// A skipped first slot leaves no report, and its next due time comes from
// the interval, so a change moves it.
func TestWatchmanCheckin_IntervalChangeRetimesADueSetBySkip(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	require.NoError(t, d.SkipWatchmanCheckin(context.Background(), got[0], due))
	require.Equal(t, nullTime(due.Add(30*time.Minute)), readCheckin(t, d, goal).Due)

	setCheckinEveryAt(t, d, wb, "6h", due.Add(time.Minute))
	assert.Equal(t, nullTime(due.Add(6*time.Hour)), readCheckin(t, d, goal).Due)
}

// A goal armed only through sessions whose sessions were swapped after a
// report has only arm rows newer than it; its periodic due time still moves.
func TestWatchmanCheckin_IntervalChangeRetimesAfterASessionSwap(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	goal := childTarget(t, d, wb, 0)
	plantGoal(t, d, goal)
	a, b := driveSession(t, d, wb, goal), driveSession(t, d, wb, goal)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: a, ArmedAt: checkinT0, ArmedBy: "desktop"}))
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	replyAt := due.Add(time.Minute)
	require.NoError(t, d.FinishWatchmanCheckin(context.Background(), got[0], replyAt, replyAt, 7))
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: b, ArmedAt: replyAt.Add(time.Minute), ArmedBy: "desktop"}))
	_, err := d.DeleteWatchmanArming("session", a)
	require.NoError(t, err)

	setCheckinEveryAt(t, d, wb, "6h", replyAt.Add(2*time.Minute))
	assert.Equal(t, nullTime(replyAt.Add(6*time.Hour)), readCheckin(t, d, goal).Due)
}

// A retime leaves a slot in flight, a busy back-off and a failure back-off
// alone, and off keeps the due time as before (the claim skips it).
func TestClaimWatchmanCheckins_IntervalChangeLeavesInFlightAlone(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	leased := readCheckin(t, d, goal)
	setCheckinEvery(t, d, wb, "6h")
	assert.Equal(t, leased, readCheckin(t, d, goal), "a leased slot keeps its lease")

	now := due.Add(time.Minute)
	require.NoError(t, d.DeferWatchmanCheckin(context.Background(), got[0], now))
	busy := readCheckin(t, d, goal)
	setCheckinEvery(t, d, wb, "1h")
	assert.Equal(t, busy, readCheckin(t, d, goal), "a busy back-off stands")

	again := claimCheckins(t, d, now.Add(WatchmanCheckinBusyBackoff))
	require.Len(t, again, 1)
	_, err := d.FailWatchmanCheckin(context.Background(), again[0], now.Add(WatchmanCheckinBusyBackoff))
	require.NoError(t, err)
	failed := readCheckin(t, d, goal)
	require.Equal(t, 1, failed.Failures)
	setCheckinEvery(t, d, wb, "4h")
	assert.Equal(t, failed, readCheckin(t, d, goal), "a failure back-off stands")
}

func TestClaimWatchmanCheckins_IntervalOffKeepsPendingDue(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	setCheckinEvery(t, d, wb, "off")
	assert.Equal(t, nullTime(due), readCheckin(t, d, goal).Due)
	assert.Empty(t, claimCheckins(t, d, due))
	setCheckinEvery(t, d, wb, "1h")
	assert.Equal(t, nullTime(due), readCheckin(t, d, goal).Due, "back on: the due time from before off fires")
	assert.Len(t, claimCheckins(t, d, due), 1)
}

func TestFinishWatchmanCheckin_RecordsReply(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	_, err := d.FailWatchmanCheckin(context.Background(), got[0], due)
	require.NoError(t, err)
	replyAt := due.Add(3 * time.Minute)
	require.NoError(t, d.FinishWatchmanCheckin(context.Background(), got[0], replyAt, replyAt, 42))
	s := readCheckin(t, d, goal)
	assert.Equal(t, checkinState{Due: nullTime(replyAt.Add(30 * time.Minute)), ArmedAt: s.ArmedAt, At: nullTime(replyAt),
		ReplyID: sql.NullInt64{Int64: 42, Valid: true}}, s)
}

// TestFinishWatchmanCheckin_DigestAtIsTheWatermark: checkin_at (where the
// next digest starts) is the digest time; the next due counts from the reply.
func TestFinishWatchmanCheckin_DigestAtIsTheWatermark(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	digestAt, replyAt := due.Add(time.Minute), due.Add(9*time.Minute)
	require.NoError(t, d.FinishWatchmanCheckin(context.Background(), got[0], replyAt, digestAt, 42))
	s := readCheckin(t, d, goal)
	assert.Equal(t, nullTime(digestAt), s.At)
	assert.Equal(t, nullTime(replyAt.Add(30*time.Minute)), s.Due)
}

func TestFinishWatchmanCheckin_OffKeepsClaimedInterval(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	setCheckinEvery(t, d, wb, "off")
	replyAt := due.Add(time.Minute)
	require.NoError(t, d.FinishWatchmanCheckin(context.Background(), got[0], replyAt, replyAt, 7))
	s := readCheckin(t, d, goal)
	next := replyAt.Add(30 * time.Minute)
	assert.Equal(t, nullTime(next), s.Due, "the next due time comes from the claimed interval")
	assert.False(t, s.Slot.Valid)
	assert.Empty(t, claimCheckins(t, d, next.Add(time.Hour)), "never claimed while off")

	setCheckinEvery(t, d, wb, "3h")
	now := next.Add(2 * time.Hour)
	again := claimCheckins(t, d, now)
	require.Len(t, again, 1, "switched back on, the past due time fires on the next pass")
	assert.Equal(t, next, again[0].Slot)
}

func TestWatchmanCheckin_ThirdFailureWhileOffKeepsClaimedInterval(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	now := scheduled(t, d, goal)
	ctx := context.Background()
	for range WatchmanCheckinMaxFailures - 1 {
		got := claimCheckins(t, d, now)
		require.Len(t, got, 1)
		_, err := d.FailWatchmanCheckin(ctx, got[0], now)
		require.NoError(t, err)
		now = now.Add(WatchmanCheckinLease)
	}
	got := claimCheckins(t, d, now)
	require.Len(t, got, 1)
	setCheckinEvery(t, d, wb, "off")
	skipped, err := d.FailWatchmanCheckin(ctx, got[0], now)
	require.NoError(t, err)
	assert.True(t, skipped)
	assert.Equal(t, nullTime(now.Add(30*time.Minute)), readCheckin(t, d, goal).Due)
}

func TestFinishWatchmanCheckin_StaleSlotNoop(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	before := readCheckin(t, d, goal)
	ctx := context.Background()
	stale := got[0]
	stale.Slot = due.Add(-2 * time.Hour)
	require.NoError(t, d.FinishWatchmanCheckin(ctx, stale, due.Add(time.Minute), due.Add(time.Minute), 7))
	require.NoError(t, d.DeferWatchmanCheckin(ctx, stale, due))
	require.NoError(t, d.DropWatchmanCheckin(ctx, stale))
	skipped, err := d.FailWatchmanCheckin(ctx, stale, due)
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
	require.NoError(t, d.DeferWatchmanCheckin(context.Background(), got[0], now))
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
	storedDigest := func() (digest string) {
		require.NoError(t, d.QueryRow(`SELECT checkin_digest FROM watchman_goals WHERE target_id = ?`, goal).Scan(&digest))
		return digest
	}
	_, err := d.Exec(`UPDATE watchman_goals SET checkin_digest = 'last-report' WHERE target_id = ?`, goal)
	require.NoError(t, err)
	var slot time.Time
	for i := range 2 {
		got := claimCheckins(t, d, now)
		require.Len(t, got, 1)
		assert.Equal(t, i, got[0].Failures)
		slot = got[0].Slot
		skipped, err := d.FailWatchmanCheckin(ctx, got[0], now.Add(time.Minute))
		require.NoError(t, err)
		assert.False(t, skipped)
		assert.Equal(t, nullTime(now.Add(WatchmanCheckinLease)), readCheckin(t, d, goal).Due, "the lease stays")
		assert.Equal(t, "last-report", storedDigest(), "the slot is still to run")
		now = now.Add(WatchmanCheckinLease)
	}
	require.NoError(t, d.Close())
	d, err = Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })

	got := claimCheckins(t, d, now)
	require.Len(t, got, 1)
	assert.Equal(t, 2, got[0].Failures, "the count survives a restart")
	skipped, err := d.FailWatchmanCheckin(ctx, got[0], now)
	require.NoError(t, err)
	assert.True(t, skipped)
	s := readCheckin(t, d, goal)
	assert.False(t, s.Slot.Valid)
	assert.Equal(t, 0, s.Failures)
	assert.Equal(t, nullTime(now.Add(30*time.Minute)), s.Due)
	assert.Equal(t, slot, got[0].Slot)
	assert.Empty(t, storedDigest(), "a skipped slot reported nothing: the next one is never quiet")
}

func TestDropWatchmanCheckin_ReachedInFlight(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	_, err := d.FailWatchmanCheckin(context.Background(), got[0], due)
	require.NoError(t, err)
	require.NoError(t, d.DropWatchmanCheckin(context.Background(), got[0]))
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

func TestFinishWatchmanCheckin_LateRunAfterReclaimIsNoop(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	ctx := context.Background()
	late := claimCheckins(t, d, due)
	require.Len(t, late, 1)
	reclaim := claimCheckins(t, d, due.Add(WatchmanCheckinLease))
	require.Len(t, reclaim, 1)
	require.Equal(t, late[0].Slot, reclaim[0].Slot, "the same slot, claimed again")
	before := readCheckin(t, d, goal)

	// The run that outlived its lease ends late: none of its writes land.
	require.NoError(t, d.FinishWatchmanCheckin(ctx, late[0], due.Add(16*time.Minute), due.Add(16*time.Minute), 7))
	require.NoError(t, d.DeferWatchmanCheckin(ctx, late[0], due.Add(16*time.Minute)))
	require.NoError(t, d.DropWatchmanCheckin(ctx, late[0]))
	skipped, err := d.FailWatchmanCheckin(ctx, late[0], due.Add(16*time.Minute))
	require.NoError(t, err)
	assert.False(t, skipped)
	ask := checkinAsk(t, d, late[0].WorkbenchID, goal, time.Time{})
	assert.ErrorIs(t, d.WithTx(func(tx *sql.Tx) error { return SetWatchmanCheckinAskTx(tx, late[0], ask) }), ErrWatchmanCheckinLeaseLost)
	assert.Equal(t, before, readCheckin(t, d, goal))

	replyAt := due.Add(20 * time.Minute)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return SetWatchmanCheckinAskTx(tx, reclaim[0], ask) }))
	require.NoError(t, d.FinishWatchmanCheckin(ctx, reclaim[0], replyAt, replyAt, 9))
	s := readCheckin(t, d, goal)
	assert.Equal(t, nullTime(replyAt), s.At)
	assert.Equal(t, sql.NullInt64{Int64: 9, Valid: true}, s.ReplyID)
	assert.Equal(t, sql.NullInt64{Int64: ask, Valid: true}, s.AskID)
	assert.False(t, s.Slot.Valid)
}

func TestClaimWatchmanCheckins_ReachedThenSessionRearmStartsFresh(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	goal := childTarget(t, d, wb, 0)
	plantGoal(t, d, goal)
	s1 := driveSession(t, d, wb, goal)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: s1, ArmedAt: checkinT0, ArmedBy: "desktop"}))
	scheduled(t, d, goal)
	_, err := d.Exec(`UPDATE watchman_goals SET reached_at = ? WHERE target_id = ?`, wmTime(checkinT0), goal)
	require.NoError(t, err)
	assert.Empty(t, claimCheckins(t, d, checkinT0.Add(time.Hour)))
	s := readCheckin(t, d, goal)
	assert.False(t, s.Due.Valid, "a reached goal's schedule is cleared")
	assert.False(t, s.ArmedAt.Valid)

	_, err = d.Exec(`UPDATE watchman_goals SET reached_at = NULL WHERE target_id = ?`, goal)
	require.NoError(t, err)
	now := checkinT0.Add(5 * time.Hour) // past the old due time
	s2 := driveSession(t, d, wb, goal)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: s2, ArmedAt: now, ArmedBy: "desktop"}))
	assert.Empty(t, claimCheckins(t, d, now), "the goal starts fresh, it does not fire at once")
	assert.Equal(t, nullTime(now.Add(5*time.Minute)), readCheckin(t, d, goal).Due)
}

func TestClaimWatchmanCheckins_IdlePassWritesNothing(t *testing.T) {
	d := openTestDB(t)
	wb, reached := checkinGoal(t, d)
	disarmed := childTarget(t, d, wb, 0)
	plantGoal(t, d, disarmed)
	armed := childTarget(t, d, wb, 0)
	plantGoal(t, d, armed)
	armCheckinTarget(t, d, armed, checkinT0)
	assert.Empty(t, claimCheckins(t, d, checkinT0)) // schedules both armed goals
	_, err := d.Exec(`UPDATE watchman_goals SET reached_at = ? WHERE target_id = ?`, wmTime(checkinT0), reached)
	require.NoError(t, err)
	assert.Empty(t, claimCheckins(t, d, checkinT0.Add(time.Minute))) // clears the reached goal once

	// Count every UPDATE of a goal row, a no-op one included.
	for _, q := range []string{
		`CREATE TABLE checkin_test_writes (n INTEGER NOT NULL)`,
		`INSERT INTO checkin_test_writes VALUES (0)`,
		`CREATE TRIGGER checkin_test_count AFTER UPDATE ON watchman_goals BEGIN UPDATE checkin_test_writes SET n = n + 1; END`,
	} {
		_, err := d.Exec(q)
		require.NoError(t, err)
	}
	assert.Empty(t, claimCheckins(t, d, checkinT0.Add(2*time.Minute)))
	assert.Empty(t, claimCheckins(t, d, checkinT0.Add(3*time.Minute)))
	assert.Equal(t, 0, countRows(t, d, `SELECT n FROM checkin_test_writes`), "an idle pass writes no goal row")
}

func TestClaimWatchmanCheckins_PersonalGoalDoesNotBlock(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	personal := childTarget(t, d, wb, 0)
	plantGoal(t, d, personal)
	armCheckinTarget(t, d, personal, checkinT0)
	_, err := d.Exec(`UPDATE targets SET project_id = NULL WHERE id = ?`, personal)
	require.NoError(t, err)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	assert.Equal(t, goal, got[0].TargetID)
	assert.False(t, readCheckin(t, d, personal).Due.Valid, "a personal goal has no check-in")
}

func TestClaimWatchmanCheckins_RearmKeepsOpenAsk(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	ask := checkinAsk(t, d, got[0].WorkbenchID, goal, time.Time{})
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return SetWatchmanCheckinAskTx(tx, got[0], ask) }))
	require.NoError(t, d.FinishWatchmanCheckin(context.Background(), got[0], due.Add(time.Minute), due.Add(time.Minute), 7))

	_, err := d.DeleteWatchmanArming("target", goal) // taken back ...
	require.NoError(t, err)
	now := due.Add(time.Hour)
	armCheckinTarget(t, d, goal, now) // ... and handed over again
	assert.Empty(t, claimCheckins(t, d, now))
	s := readCheckin(t, d, goal)
	assert.Equal(t, nullTime(now.Add(5*time.Minute)), s.Due, "the new hand-over starts fresh")
	assert.Equal(t, sql.NullInt64{Int64: ask, Valid: true}, s.AskID, "the open ask is still the check-in's")
}

func TestClaimWatchmanCheckins_RearmDropsAnsweredAsk(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	replyAt := due.Add(time.Minute)
	answeredCheckinAsk(t, d, got[0], replyAt.Add(10*time.Minute))
	require.NoError(t, d.FinishWatchmanCheckin(context.Background(), got[0], replyAt, replyAt, 7))

	_, err := d.DeleteWatchmanArming("target", goal) // taken back ...
	require.NoError(t, err)
	now := replyAt.Add(time.Hour)
	armCheckinTarget(t, d, goal, now) // ... and handed over again
	assert.Empty(t, claimCheckins(t, d, now))
	assert.Empty(t, claimCheckins(t, d, now.Add(time.Minute)), "the old answer does not bring the new hand-over forward")
	s := readCheckin(t, d, goal)
	assert.Equal(t, nullTime(now.Add(5*time.Minute)), s.Due)
	assert.False(t, s.AskID.Valid)
}

func TestFinishWatchmanCheckin_WorkbenchGoneUsesClaimedInterval(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	ctx := context.Background()
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	gone := got[0]
	gone.WorkbenchID = 1 << 40 // merged away while the slot ran
	replyAt := due.Add(time.Minute)
	require.NoError(t, d.FinishWatchmanCheckin(ctx, gone, replyAt, replyAt, 7))
	assert.Equal(t, nullTime(replyAt.Add(30*time.Minute)), readCheckin(t, d, goal).Due)

	now := replyAt.Add(30 * time.Minute)
	for range WatchmanCheckinMaxFailures {
		got = claimCheckins(t, d, now)
		require.Len(t, got, 1)
		gone = got[0]
		gone.WorkbenchID = 1 << 40
		_, err := d.FailWatchmanCheckin(ctx, gone, now)
		require.NoError(t, err)
		now = now.Add(WatchmanCheckinLease)
	}
	assert.Equal(t, nullTime(now.Add(-WatchmanCheckinLease).Add(30*time.Minute)), readCheckin(t, d, goal).Due, "the third failure skips with the claimed interval")
}

func TestCheckinTriggerKey(t *testing.T) {
	slot := time.Date(2026, 12, 14, 12, 0, 0, 0, time.FixedZone("x", 2*3600))
	assert.Equal(t, "watchman:checkin:31:2026-12-14T10:00:00Z", CheckinTriggerKey(31, slot))
	assert.True(t, strings.HasPrefix(CheckinTriggerKey(31, slot), WatchmanChatKeyPrefix), "a keyed note: out of the replay")
}

// A sessions stamp whose time cannot be read is written again by the next
// pass from the arming below, within the same hand-over.
func TestClaimWatchmanCheckins_UnreadStampIsWrittenAgain(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	goal := childTarget(t, d, wb, 0)
	plantGoal(t, d, goal)
	s := driveSession(t, d, wb, goal)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: s, ArmedAt: checkinT0, ArmedBy: "desktop"}))
	due := scheduled(t, d, goal)
	_, err := d.Exec(`UPDATE watchman_goals SET checkin_armed_at = ? WHERE target_id = ?`, watchmanCheckinSessionsKey+":garbage", goal)
	require.NoError(t, err)

	at, err := WatchmanCheckinHandover(context.Background(), d, goal)
	require.NoError(t, err)
	assert.Equal(t, checkinT0, at, "the arming, until a pass writes the stamp")

	assert.Empty(t, claimCheckins(t, d, checkinT0.Add(time.Minute)))
	row := readCheckin(t, d, goal)
	assert.Equal(t, sql.NullString{String: watchmanCheckinSessionsStamp(checkinT0), Valid: true}, row.ArmedAt)
	assert.Equal(t, nullTime(due), row.Due)
}

// TestWatchmanCheckinHandover: the armed time, else the armed ancestor's, else
// (a goal armed through its sessions) the earliest arming below; zero without.
func TestWatchmanCheckinHandover(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d) // armed through watchman_arming at checkinT0
	handover := func() time.Time {
		t.Helper()
		got, err := WatchmanCheckinHandover(ctx, d, goal)
		require.NoError(t, err)
		return got
	}
	assert.Equal(t, checkinT0, handover(), "not stamped yet: the arming")
	_, err := d.Exec(`UPDATE watchman_goals SET checkin_armed_at = ? WHERE target_id = ?`, wmTime(checkinT0.Add(time.Hour)), goal)
	require.NoError(t, err)
	assert.Equal(t, checkinT0.Add(time.Hour), handover())

	_, err = d.Exec(`UPDATE watchman_goals SET checkin_armed_at = ? WHERE target_id = ?`, watchmanCheckinSessionsKey, goal)
	require.NoError(t, err)
	_, err = d.DeleteWatchmanArming("target", goal)
	require.NoError(t, err)
	assert.True(t, handover().IsZero(), "nothing arms it")
	for _, after := range []time.Duration{2 * time.Minute, time.Minute} {
		s := driveSession(t, d, wb, goal)
		require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: s, ArmedAt: checkinT0.Add(after), ArmedBy: "desktop"}))
	}
	assert.Equal(t, checkinT0.Add(time.Minute), handover(), "the earliest session's arming")

	_, err = d.Exec(`DELETE FROM watchman_goals`)
	require.NoError(t, err)
	assert.Equal(t, checkinT0.Add(time.Minute), handover(), "a target with no goal row is no error")
}

// TestWatchmanCheckinSince: the digest of a slot reads since the last report;
// the first one an interval back from the slot, never before the goal's target
// was made or its hand-over (#3048 §4).
func TestWatchmanCheckinSince(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d) // armed through watchman_arming at checkinT0
	created := checkinT0.Add(-24 * time.Hour)
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := d.Exec(q, args...)
		require.NoError(t, err)
	}
	exec(`UPDATE targets SET created_at = ? WHERE id = ?`, wmTime(created), goal)
	slot := checkinT0.Add(5 * time.Hour)
	setArmed := func(v any) { exec(`UPDATE watchman_goals SET checkin_armed_at = ? WHERE target_id = ?`, v, goal) }
	setLast := func(v any) { exec(`UPDATE watchman_goals SET checkin_at = ? WHERE target_id = ?`, v, goal) }
	since := func() time.Time {
		t.Helper()
		got, err := WatchmanCheckinSince(ctx, d, goal, slot)
		require.NoError(t, err)
		return got
	}

	// The hand-over: checkin_armed_at when it is a time, else the arming.
	setArmed(wmTime(slot.Add(-time.Hour)))
	assert.Equal(t, slot.Add(-time.Hour), since(), "no report yet: since the hand-over")
	setArmed(watchmanCheckinSessionsKey)
	assert.Equal(t, checkinT0, since(), "a sessions key is no time: the armed ancestor's arming")
	setArmed(nil)
	assert.Equal(t, checkinT0, since(), "the first slot skipped after failures: the next report still starts at the hand-over")

	// The later of the last report and the hand-over.
	setLast(wmTime(slot.Add(-90 * time.Minute)))
	assert.Equal(t, slot.Add(-90*time.Minute), since(), "since the last report")
	setArmed(wmTime(slot.Add(-30 * time.Minute)))
	assert.Equal(t, slot.Add(-30*time.Minute), since(), "a re-hand-over newer than the last report wins")
	setArmed(nil)
	setLast(wmTime(slot.Add(time.Minute)))
	assert.Equal(t, slot.Add(-30*time.Minute), since(),
		"a report at or after the slot (an owner's rerun of it): one interval back, the old report not counted")
	setArmed(wmTime(slot.Add(-10 * time.Minute)))
	assert.Equal(t, slot.Add(-10*time.Minute), since(), "... floored at the hand-over")
	setArmed(nil)
	setLast(nil)

	// Neither: one interval back from the slot, never before the making.
	exec(`DELETE FROM watchman_arming`)
	assert.Equal(t, slot.Add(-30*time.Minute), since(), "one interval (the default 30m) back")
	setCheckinEvery(t, d, wb, "4h")
	assert.Equal(t, slot.Add(-4*time.Hour), since())
	setCheckinEvery(t, d, wb, "off")
	assert.Equal(t, created, since(), "off: from the goal's making")
	exec(`UPDATE targets SET created_at = ? WHERE id = ?`, wmTime(slot.Add(-time.Minute)), goal)
	setCheckinEvery(t, d, wb, "1h")
	assert.Equal(t, slot.Add(-time.Minute), since(), "never before the target was made")

	_, err := WatchmanCheckinSince(ctx, d, goal+1000, slot)
	assert.ErrorIs(t, err, sql.ErrNoRows)
}

func TestParseCheckinTriggerKey(t *testing.T) {
	slot := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	goal, at, ok := ParseCheckinTriggerKey(CheckinTriggerKey(31, slot))
	assert.True(t, ok)
	assert.Equal(t, int64(31), goal)
	assert.Equal(t, slot, at)
	for _, key := range []string{"", "watchman:item:3", "watchman:checkin:x:2026-12-14T10:00:00Z", "watchman:checkin:0:2026-12-14T10:00:00Z",
		"watchman:checkin:31", "watchman:checkin:31:today"} {
		_, _, ok := ParseCheckinTriggerKey(key)
		assert.False(t, ok, key)
	}
}

// TestSkipWatchmanCheckin_NextIntervalNoFailure: a stale slot (the owner
// chatted past its failed run) is skipped to the project's interval after
// now, its failures cleared; a claim that lost its slot changes nothing.
func TestSkipWatchmanCheckin_NextIntervalNoFailure(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)
	ctx := context.Background()
	_, err := d.FailWatchmanCheckin(ctx, got[0], due)
	require.NoError(t, err)
	stale := got[0]
	stale.Slot = due.Add(-2 * time.Hour)
	before := readCheckin(t, d, goal)
	require.NoError(t, d.SkipWatchmanCheckin(ctx, stale, due))
	assert.Equal(t, before, readCheckin(t, d, goal))

	setCheckinEvery(t, d, wb, "3h")
	now := due.Add(time.Minute)
	require.NoError(t, d.SkipWatchmanCheckin(ctx, got[0], now))
	s := readCheckin(t, d, goal)
	assert.Equal(t, nullTime(now.Add(3*time.Hour)), s.Due)
	assert.False(t, s.Slot.Valid)
	assert.Zero(t, s.Failures)
	assert.False(t, s.At.Valid, "no report")
}

// TestCheckWatchmanCheckinHoldTx: a claim holds while its lease, the goal's
// hand-over and the goal's open state stand.
func TestCheckWatchmanCheckinHoldTx(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, d *DB, goal int64, due time.Time)
		want   error
	}{
		{"holds", func(*testing.T, *DB, int64, time.Time) {}, nil},
		{"reached", func(t *testing.T, d *DB, goal int64, _ time.Time) {
			_, err := d.Exec(`UPDATE watchman_goals SET reached_at = '2026-12-14T09:00:00Z' WHERE target_id = ?`, goal)
			require.NoError(t, err)
		}, ErrWatchmanCheckinGone},
		{"taken back", func(t *testing.T, d *DB, goal int64, _ time.Time) {
			_, err := d.Exec(`DELETE FROM watchman_arming WHERE ref_id = ?`, goal)
			require.NoError(t, err)
		}, ErrWatchmanCheckinGone},
		{"handed over again", func(t *testing.T, d *DB, goal int64, due time.Time) {
			armCheckinTarget(t, d, goal, due.Add(time.Minute))
		}, ErrWatchmanCheckinGone},
		{"lease lost", func(t *testing.T, d *DB, goal int64, due time.Time) {
			setCheckinDue(t, d, goal, due.Add(time.Hour))
		}, ErrWatchmanCheckinLeaseLost},
		{"goal gone", func(t *testing.T, d *DB, goal int64, _ time.Time) {
			_, err := d.Exec(`DELETE FROM watchman_goals WHERE target_id = ?`, goal)
			require.NoError(t, err)
		}, ErrWatchmanCheckinGone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := openTestDB(t)
			_, goal := checkinGoal(t, d)
			due := scheduled(t, d, goal)
			got := claimCheckins(t, d, due)
			require.Len(t, got, 1)
			tc.change(t, d, goal, due)
			err := d.WithTx(func(tx *sql.Tx) error { return CheckWatchmanCheckinHoldTx(context.Background(), tx, got[0]) })
			if tc.want == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.want)
		})
	}
}

// A new interval saved while a check-in runs is not lost: the retime skips
// the slot in flight, and finishing it reads the interval inside the write
// transaction that writes the next due time, so it waits behind the save. The
// save is another process's (the Desktop app), so a second handle on the file.
func TestFinishWatchmanCheckin_IntervalSavedMidFlightIsUsed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	d, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	other, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close() })
	wb, goal := checkinGoal(t, d)
	due := scheduled(t, d, goal)
	got := claimCheckins(t, d, due)
	require.Len(t, got, 1)

	// The save holds the write lock; the finish starts meanwhile.
	tx, err := other.BeginTx(context.Background(), nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = SetWatchmanProjectSetting(tx, wb, "checkin_every", "1h", checkinT0)
	require.NoError(t, err)
	replyAt := due.Add(time.Minute)
	done := make(chan error, 1)
	go func() { done <- d.FinishWatchmanCheckin(context.Background(), got[0], replyAt, replyAt, 7) }()
	// Yield until the finish holds its connection, then a while longer for
	// its read to be done (before the fix, it blocks on its write): no wall clock.
	for i := 0; d.Stats().InUse < 1 && i < 1_000_000; i++ {
		runtime.Gosched()
	}
	for range 10_000 {
		runtime.Gosched()
	}
	require.NoError(t, tx.Commit())
	require.NoError(t, <-done)
	assert.Equal(t, nullTime(replyAt.Add(time.Hour)), readCheckin(t, d, goal).Due)
}

// TestWatchmanCheckinIntervalsOf_OneReadMatchesEffectiveSettings: the claim's
// one-query interval read gives each workbench what WatchmanEffectiveSettings
// does: the default with no row, a stored value, and the default's
// first listed value for an unlisted stored one, "" included.
func TestWatchmanCheckinIntervalsOf_OneReadMatchesEffectiveSettings(t *testing.T) {
	d := openTestDB(t)
	wbDefault, _ := checkinGoal(t, d)
	wbHourly, _ := checkinGoal(t, d)
	setCheckinEvery(t, d, wbHourly, "1h")
	wbOff, _ := checkinGoal(t, d)
	setCheckinEvery(t, d, wbOff, "off")
	wbJunk, _ := checkinGoal(t, d)
	_, err := d.Exec(`INSERT INTO watchman_project_settings (workbench_id, key, value, updated_at) VALUES (?, 'checkin_every', '7h', ?)`,
		wbJunk, wmTime(checkinT0))
	require.NoError(t, err)
	wbEmpty, _ := checkinGoal(t, d) // a stored "" (no API writes one) reads as an unlisted value
	_, err = d.Exec(`INSERT INTO watchman_project_settings (workbench_id, key, value, updated_at) VALUES (?, 'checkin_every', '', ?)`,
		wbEmpty, wmTime(checkinT0))
	require.NoError(t, err)

	got, err := watchmanCheckinIntervalsOf(context.Background(), d)
	require.NoError(t, err)
	assert.Equal(t, map[int64]time.Duration{wbDefault: 30 * time.Minute, wbHourly: time.Hour, wbOff: 0, wbJunk: 0, wbEmpty: 0}, got)
	for wb, want := range got {
		viaSettings, err := watchmanCheckinIntervalOf(d, wb)
		require.NoError(t, err)
		assert.Equal(t, viaSettings, want, "workbench %d", wb)
	}
}
