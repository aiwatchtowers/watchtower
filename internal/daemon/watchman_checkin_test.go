package daemon

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
	"watchtower/internal/watchmangoal"
)

var checkinNow = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

// dueCheckinGoal is a goal on a new workbench handed over by its target row,
// its first check-in due at now (the default 30m interval).
func dueCheckinGoal(t *testing.T, database *db.DB, now time.Time) int64 {
	t.Helper()
	ctx := context.Background()
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	target := db.SeedTestWorkbenchTarget(t, database, wb, sql.NullInt64{}, "task")
	_, err = watchmangoal.Set(ctx, database, watchmangoal.SetRequest{TargetID: target, Goal: "ship it", Criteria: []string{"tests pass"}, By: "owner_ui"})
	require.NoError(t, err)
	require.NoError(t, database.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: target, ArmedAt: now, ArmedBy: "cli"}))
	claims, err := database.ClaimWatchmanCheckins(ctx, now.Add(-5*time.Minute)) // schedules now
	require.NoError(t, err)
	require.Empty(t, claims)
	return target
}

type checkinRow struct {
	Due, Slot, At sql.NullString
	Failures      int
	ReplyID       sql.NullInt64
}

func readCheckinRow(t *testing.T, database *db.DB, goal int64) checkinRow {
	t.Helper()
	var r checkinRow
	require.NoError(t, database.QueryRow(`SELECT checkin_due_at, checkin_slot, checkin_at, checkin_failures, checkin_reply_id
		FROM watchman_goals WHERE target_id = ?`, goal).Scan(&r.Due, &r.Slot, &r.At, &r.Failures, &r.ReplyID))
	return r
}

func rfc(at time.Time) sql.NullString {
	return sql.NullString{String: at.UTC().Format(time.RFC3339), Valid: true}
}

// The loop runs on its own, no sync: a pass at start and on the tick that
// follows the lease of a failed run, none while background AI is paused;
// the third failure skips the slot.
func TestWatchmanCheckin_OwnLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, database, logs := newBackfillDaemon(t)
		goal := dueCheckinGoal(t, database, time.Now())
		var runs atomic.Int32
		d.SetWatchmanCheckin(CheckinDeps{Run: func(context.Context, db.WatchmanCheckinClaim) (CheckinResult, error) {
			runs.Add(1)
			return CheckinResult{}, errors.New("no model")
		}})
		fc := newFakeConsent(consentAllowed)
		d.SetConsent(fc.read)
		stop := d.startWatchmanCheckin(context.Background())
		defer stop()
		synctest.Wait()
		require.Equal(t, int32(1), runs.Load(), "a pass at start")
		time.Sleep(watchmanCheckinTick)
		synctest.Wait()
		require.Equal(t, int32(1), runs.Load(), "the lease holds the failed slot")
		time.Sleep(db.WatchmanCheckinLease - watchmanCheckinTick)
		synctest.Wait()
		require.Equal(t, int32(2), runs.Load(), "the same slot again once the lease ended")
		fc.set(consentPausedByOwner)
		time.Sleep(2 * db.WatchmanCheckinLease)
		synctest.Wait()
		require.Equal(t, int32(2), runs.Load(), "no pass while paused")
		fc.set(consentAllowed)
		time.Sleep(watchmanCheckinTick)
		synctest.Wait()
		require.Equal(t, int32(3), runs.Load())
		stop()
		got := readCheckinRow(t, database, goal)
		assert.False(t, got.Slot.Valid, "the third failure skips the slot")
		assert.Zero(t, got.Failures)
		assert.Contains(t, logs.String(), "skipped after 3 failed runs")
	})
}

// Stopping cancels the run in hand and waits for it; the run writes nothing
// and the lease keeps the slot.
func TestWatchmanCheckin_StopWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, database, _ := newBackfillDaemon(t)
		goal := dueCheckinGoal(t, database, time.Now())
		d.SetConsent(newFakeConsent(consentAllowed).read)
		var ended atomic.Bool
		d.SetWatchmanCheckin(CheckinDeps{Run: func(ctx context.Context, _ db.WatchmanCheckinClaim) (CheckinResult, error) {
			<-ctx.Done()
			time.Sleep(time.Second) // puts the run back
			ended.Store(true)
			return CheckinResult{}, ctx.Err()
		}})
		stop := d.startWatchmanCheckin(context.Background())
		synctest.Wait()
		stop()
		require.True(t, ended.Load())
		got := readCheckinRow(t, database, goal)
		assert.True(t, got.Slot.Valid, "the slot stays in flight")
		assert.Zero(t, got.Failures, "a stop is not a failure")
	})
}

// Paused, a pass claims nothing and the due time stands.
func TestWatchmanCheckin_PausedNoClaim(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	goal := dueCheckinGoal(t, database, checkinNow)
	before := readCheckinRow(t, database, goal)
	d.SetConsent(newFakeConsent(consentPausedByOwner).read)
	var runs int
	d.SetWatchmanCheckin(CheckinDeps{
		Run: func(context.Context, db.WatchmanCheckinClaim) (CheckinResult, error) {
			runs++
			return CheckinResult{Outcome: CheckinBusy}, nil
		},
		Now: func() time.Time { return checkinNow.Add(time.Hour) },
	})
	d.phaseWatchmanCheckin(context.Background())
	require.Zero(t, runs)
	require.Equal(t, before, readCheckinRow(t, database, goal))
	require.Equal(t, rfc(checkinNow), before.Due)
}

// The goal chats' lines cost no model turn, so a pass writes them while
// background AI is paused too; their failure does not stop the reports.
func TestPhaseWatchmanCheckin_RunsTheFeedWithoutConsent(t *testing.T) {
	d, database, logs := newBackfillDaemon(t)
	goal := dueCheckinGoal(t, database, checkinNow)
	before := readCheckinRow(t, database, goal)
	fc := newFakeConsent(consentPausedByOwner)
	d.SetConsent(fc.read)
	var feeds []time.Time
	var runs int
	d.SetWatchmanCheckin(CheckinDeps{
		Run: func(context.Context, db.WatchmanCheckinClaim) (CheckinResult, error) {
			runs++
			return CheckinResult{Outcome: CheckinBusy}, nil
		},
		Feed: func(_ context.Context, now time.Time) (int, error) {
			feeds = append(feeds, now)
			return 0, errors.New("the feed failed")
		},
		Now: func() time.Time { return checkinNow },
	})
	d.phaseWatchmanCheckin(context.Background())
	require.Equal(t, []time.Time{checkinNow}, feeds)
	require.Zero(t, runs)
	require.Equal(t, before, readCheckinRow(t, database, goal), "nothing is claimed")
	assert.Contains(t, logs.String(), "the feed failed")

	fc.set(consentAllowed)
	d.phaseWatchmanCheckin(context.Background())
	assert.Len(t, feeds, 2)
	assert.Equal(t, 1, runs)
}

// The consent is read again between the goals of one pass; a claim not run
// keeps its lease.
func TestWatchmanCheckin_ReadsConsentDuringThePass(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	goals := []int64{dueCheckinGoal(t, database, checkinNow), dueCheckinGoal(t, database, checkinNow)}
	fc := newFakeConsent(consentAllowed)
	d.SetConsent(fc.read)
	var ran []int64
	d.SetWatchmanCheckin(CheckinDeps{
		Run: func(ctx context.Context, c db.WatchmanCheckinClaim) (CheckinResult, error) {
			ran = append(ran, c.TargetID)
			fc.set(consentPausedByOwner)
			return CheckinResult{Outcome: CheckinBusy}, nil
		},
		Now: func() time.Time { return checkinNow },
	})
	d.phaseWatchmanCheckin(context.Background())
	require.Len(t, ran, 1)
	for _, g := range goals {
		if g == ran[0] {
			continue
		}
		got := readCheckinRow(t, database, g)
		assert.Equal(t, rfc(checkinNow), got.Slot, "claimed, not run")
		assert.Equal(t, rfc(checkinNow.Add(db.WatchmanCheckinLease)), got.Due, "the lease holds it")
	}
}

// Each outcome ends the claim with its write.
func TestWatchmanCheckin_OutcomesMapToDB(t *testing.T) {
	replyAt := checkinNow.Add(3 * time.Minute)
	runAt := checkinNow.Add(4 * time.Minute)
	lease := checkinNow.Add(db.WatchmanCheckinLease)
	for _, tc := range []struct {
		name string
		res  CheckinResult
		err  error
		want checkinRow
	}{
		{"done", CheckinResult{Outcome: CheckinDone, ReplyAt: replyAt, ReplyID: 42}, nil,
			checkinRow{Due: rfc(replyAt.Add(30 * time.Minute)), At: rfc(replyAt), ReplyID: sql.NullInt64{Int64: 42, Valid: true}}},
		{"done with its digest time", CheckinResult{Outcome: CheckinDone, ReplyAt: replyAt, DigestAt: checkinNow.Add(time.Minute), ReplyID: 5}, nil,
			checkinRow{Due: rfc(replyAt.Add(30 * time.Minute)), At: rfc(checkinNow.Add(time.Minute)), ReplyID: sql.NullInt64{Int64: 5, Valid: true}}},
		{"busy", CheckinResult{Outcome: CheckinBusy}, nil,
			checkinRow{Due: rfc(runAt.Add(db.WatchmanCheckinBusyBackoff)), Slot: rfc(checkinNow)}},
		{"failed", CheckinResult{Outcome: CheckinFailed}, nil,
			checkinRow{Due: rfc(lease), Slot: rfc(checkinNow), Failures: 1}},
		{"gone", CheckinResult{Outcome: CheckinGone}, nil,
			checkinRow{Due: rfc(lease)}},
		{"stale", CheckinResult{Outcome: CheckinStale}, nil,
			checkinRow{Due: rfc(runAt.Add(30 * time.Minute))}},
		{"quiet", CheckinResult{Outcome: CheckinQuiet}, nil,
			checkinRow{Due: rfc(checkinNow.Add(30 * time.Minute))}},
		{"error", CheckinResult{Outcome: CheckinDone, ReplyAt: replyAt}, errors.New("exit status 1"),
			checkinRow{Due: rfc(lease), Slot: rfc(checkinNow), Failures: 1}},
		{"unset outcome", CheckinResult{}, nil,
			checkinRow{Due: rfc(lease), Slot: rfc(checkinNow), Failures: 1}},
		{"done, then an error", CheckinResult{Outcome: CheckinDone, ReplyAt: replyAt, ReplyID: 7}, errors.New("exit status 1"),
			checkinRow{Due: rfc(replyAt.Add(30 * time.Minute)), At: rfc(replyAt), ReplyID: sql.NullInt64{Int64: 7, Valid: true}}},
		{"done without a time", CheckinResult{Outcome: CheckinDone, ReplyID: 9}, nil,
			checkinRow{Due: rfc(runAt.Add(30 * time.Minute)), At: rfc(runAt), ReplyID: sql.NullInt64{Int64: 9, Valid: true}}},
		{"lease lost", CheckinResult{}, db.ErrWatchmanCheckinLeaseLost,
			checkinRow{Due: rfc(lease), Slot: rfc(checkinNow)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, database, _ := newBackfillDaemon(t)
			goal := dueCheckinGoal(t, database, checkinNow)
			d.SetConsent(newFakeConsent(consentAllowed).read)
			clock := checkinNow
			var runs int
			d.SetWatchmanCheckin(CheckinDeps{
				Run: func(ctx context.Context, c db.WatchmanCheckinClaim) (CheckinResult, error) {
					runs++
					require.Equal(t, goal, c.TargetID)
					origin, admitted := aiconsent.OriginOf(ctx)
					require.Equal(t, aiconsent.OriginBackground, origin)
					require.True(t, admitted, "the run is admitted")
					clock = runAt
					return tc.res, tc.err
				},
				Now: func() time.Time { return clock },
			})
			d.phaseWatchmanCheckin(context.Background())
			require.Equal(t, 1, runs)
			require.Equal(t, tc.want, readCheckinRow(t, database, goal))
		})
	}
}

// A report whose digest was not stored leaves none: the one stored is an older
// report's. Any other report's end leaves the digest alone.
func TestCheckinDone_DigestLostClearsTheOldOne(t *testing.T) {
	for _, tc := range []struct {
		lost bool
		want string
	}{{true, ""}, {false, "one"}} {
		d, database, _ := newBackfillDaemon(t)
		goal := dueCheckinGoal(t, database, checkinNow)
		_, err := database.Exec(`UPDATE watchman_goals SET checkin_digest = 'one' WHERE target_id = ?`, goal)
		require.NoError(t, err)
		d.SetConsent(newFakeConsent(consentAllowed).read)
		d.SetWatchmanCheckin(CheckinDeps{
			Run: func(context.Context, db.WatchmanCheckinClaim) (CheckinResult, error) {
				return CheckinResult{Outcome: CheckinDone, ReplyID: 7, DigestLost: tc.lost}, nil
			},
			Now: func() time.Time { return checkinNow },
		})
		d.phaseWatchmanCheckin(context.Background())
		require.Equal(t, rfc(checkinNow.Add(30*time.Minute)), readCheckinRow(t, database, goal).Due)
		stored, err := database.WatchmanCheckinDigest(context.Background(), goal)
		require.NoError(t, err)
		assert.Equal(t, tc.want, stored)
	}
}

// A quiet slot is no report and no failure: only the next slot is scheduled,
// an interval after this one, and not a line is logged. A stop right after it
// still writes that.
func TestCheckinQuiet_SchedulesTheNextSlot(t *testing.T) {
	d, database, logs := newBackfillDaemon(t)
	goal := dueCheckinGoal(t, database, checkinNow)
	d.SetConsent(newFakeConsent(consentAllowed).read)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.SetWatchmanCheckin(CheckinDeps{
		Run: func(context.Context, db.WatchmanCheckinClaim) (CheckinResult, error) {
			cancel()
			return CheckinResult{Outcome: CheckinQuiet}, nil
		},
		Now: func() time.Time { return checkinNow.Add(time.Minute) },
	})
	d.phaseWatchmanCheckin(ctx)
	require.Equal(t, checkinRow{Due: rfc(checkinNow.Add(30 * time.Minute))}, readCheckinRow(t, database, goal))
	assert.NotContains(t, logs.String(), "check-in")
}

// The claims of a pass share one lease: a claim whose lease ran out while
// the one before it ran is not run, and its row is left to the next claim.
func TestWatchmanCheckin_StaleQueuedClaimSkipped(t *testing.T) {
	d, database, logs := newBackfillDaemon(t)
	goals := []int64{dueCheckinGoal(t, database, checkinNow), dueCheckinGoal(t, database, checkinNow)}
	d.SetConsent(newFakeConsent(consentAllowed).read)
	clock := checkinNow
	var ran []int64
	d.SetWatchmanCheckin(CheckinDeps{
		Run: func(_ context.Context, c db.WatchmanCheckinClaim) (CheckinResult, error) {
			ran = append(ran, c.TargetID)
			clock = c.Lease // the run took the whole lease
			return CheckinResult{Outcome: CheckinBusy}, nil
		},
		Now: func() time.Time { return clock },
	})
	d.phaseWatchmanCheckin(context.Background())
	require.Len(t, ran, 1)
	for _, g := range goals {
		if g == ran[0] {
			continue
		}
		assert.Equal(t, checkinRow{Due: rfc(checkinNow.Add(db.WatchmanCheckinLease)), Slot: rfc(checkinNow)},
			readCheckinRow(t, database, g), "untouched")
	}
	assert.Contains(t, logs.String(), "the lease ended before its turn")
}

// A stop never counts a failure, however the runner reports it: the last
// allowed failure would skip the slot.
func TestWatchmanCheckin_StopNeverFails(t *testing.T) {
	for _, tc := range []struct {
		name string
		res  CheckinResult
		err  error
	}{
		{"failed outcome", CheckinResult{Outcome: CheckinFailed}, nil},
		{"error", CheckinResult{}, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, database, _ := newBackfillDaemon(t)
			goal := dueCheckinGoal(t, database, checkinNow)
			_, err := database.Exec(`UPDATE watchman_goals SET checkin_failures = ? WHERE target_id = ?`, db.WatchmanCheckinMaxFailures-1, goal)
			require.NoError(t, err)
			d.SetConsent(newFakeConsent(consentAllowed).read)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			d.SetWatchmanCheckin(CheckinDeps{
				Run: func(context.Context, db.WatchmanCheckinClaim) (CheckinResult, error) {
					cancel()
					return tc.res, tc.err
				},
				Now: func() time.Time { return checkinNow },
			})
			d.phaseWatchmanCheckin(ctx)
			assert.Equal(t, checkinRow{Due: rfc(checkinNow.Add(db.WatchmanCheckinLease)), Slot: rfc(checkinNow), Failures: db.WatchmanCheckinMaxFailures - 1},
				readCheckinRow(t, database, goal), "not skipped, not counted")
		})
	}
}

// Without a runner the loop does not start; a wired one gets the daemon's
// clock when none is given.
func TestWatchmanCheckin_Wired(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	goal := dueCheckinGoal(t, database, time.Now().Add(-time.Hour))
	d.SetConsent(newFakeConsent(consentAllowed).read)
	d.SetWatchmanCheckin(CheckinDeps{})
	require.Nil(t, d.watchmanCheckin)
	d.startWatchmanCheckin(context.Background())() // not wired: nothing runs
	assert.False(t, readCheckinRow(t, database, goal).Slot.Valid, "nothing claimed")

	d.SetWatchmanCheckin(CheckinDeps{Run: func(context.Context, db.WatchmanCheckinClaim) (CheckinResult, error) {
		return CheckinResult{Outcome: CheckinBusy}, nil
	}})
	require.NotNil(t, d.watchmanCheckin)
	require.NotNil(t, d.watchmanCheckin.Now)
	d.phaseWatchmanCheckin(context.Background())
	assert.True(t, readCheckinRow(t, database, goal).Slot.Valid, "claimed on the daemon's clock")
}
