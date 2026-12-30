package db

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wmMergeCheck queues and leases a check of the merge of pull request 48.
func wmMergeCheck(t *testing.T, d *DB, session int64, now time.Time) (id int64, lease time.Time) {
	t.Helper()
	c := wmGuardCall(session, "check")
	c.Text, c.Limit, c.MergePR = "gh pr merge 48", "main_ref", &GuardPR{Repo: "acme/x", Number: 48}
	id, inserted, err := d.QueueGuardCheck(c, now)
	require.NoError(t, err)
	require.True(t, inserted)
	assert.Equal(t, c.MergePR, wmGuardItem(t, d, id).MergePR)
	it, err := d.leaseAnyWatchmanItem(now, time.Minute, func(it WatchmanItem) bool { return it.ID == id })
	require.NoError(t, err)
	require.NotNil(t, it)
	return id, *it.LeaseUntil
}

func wmAllowMerge(t *testing.T, d *DB, id int64, lease time.Time, key string, pr GuardPR, folder int64, now time.Time) (ok bool, err error) {
	t.Helper()
	err = d.WithTx(func(tx *sql.Tx) (err error) {
		ok, err = d.AllowGuardMergeTx(tx, id, lease, key, pr, folder, WatchmanOutcome{Outcome: "answered"}, now)
		return err
	})
	return ok, err
}

func TestAllowGuardMerge(t *testing.T) {
	d := ownerStopDB(t)
	ctx, now := context.Background(), wmGuardNow
	home, err := d.HomeFolderID(ctx, 1)
	require.NoError(t, err)
	stop := func(session int64, number int) int64 {
		return ownerStop(t, d, session, "call", now, func(it *WatchmanItem) { it.MergePR = &GuardPR{Repo: "Acme/x", Number: number} })
	}
	same, another, elsewhere := stop(1, 48), stop(1, 49), stop(2, 48)
	id, lease := wmMergeCheck(t, d, 1, now)
	pr := GuardPR{Repo: "acme/x", Number: 48, Method: "squash", Head: "abc"}

	for name, c := range map[string]struct {
		key    string
		pr     GuardPR
		folder int64
	}{"no command": {"", pr, home}, "no head": {"pinned", GuardPR{Repo: "acme/x", Number: 48}, home}, "no folder": {"pinned", pr, 0}} {
		_, err := wmAllowMerge(t, d, id, lease, c.key, c.pr, c.folder, now)
		assert.Error(t, err, name)
	}
	ok, err := wmAllowMerge(t, d, id, lease.Add(-time.Second), "pinned", pr, home, now)
	require.NoError(t, err)
	assert.False(t, ok, "another daemon has the lease")
	assert.Empty(t, wmGuardItem(t, d, id).PassBy)

	ok, err = wmAllowMerge(t, d, id, lease, "pinned", pr, home, now)
	require.NoError(t, err)
	require.True(t, ok)
	for stop, want := range map[int64]bool{same: false, another: true, elsewhere: true} {
		open, err := d.GuardStopOpen(ctx, stop, now)
		require.NoError(t, err)
		assert.Equal(t, want, open)
	}
	merged := func() map[int64]bool {
		got, err := d.WatchmanMergedPRNumbers(ctx, 1, home)
		require.NoError(t, err)
		return got
	}
	assert.Empty(t, merged(), "nothing was run yet")
	assert.False(t, wmTakePass(t, d, 1, GuardByWatchman, now, "check").Passed, "never the call as it was made")
	assert.False(t, wmTakePass(t, d, 2, GuardByWatchman, now, "pinned").Passed, "another session")
	assert.True(t, wmTakePass(t, d, 1, GuardByWatchman, now, "pinned").Passed)
	assert.False(t, wmTakePass(t, d, 1, GuardByWatchman, now, "pinned").Passed, "once")
	assert.Equal(t, map[int64]bool{48: true}, merged())
}

func TestParkGuardCheck(t *testing.T) {
	d := ownerStopDB(t)
	id, lease := wmMergeCheck(t, d, 1, wmGuardNow)
	parkedAt := wmGuardNow.Add(2 * time.Hour).UTC()
	park := func(lease time.Time) (ok bool) {
		require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
			ok, err = d.ParkGuardCheckTx(tx, id, lease, WatchmanOutcome{Rationale: "it comes from a fork"}, parkedAt)
			return err
		}))
		return ok
	}
	assert.False(t, park(lease.Add(-time.Second)), "another daemon has the lease")
	require.True(t, park(lease))
	it := wmGuardItem(t, d, id)
	assert.Equal(t, parkedAt, it.CreatedAt.UTC(), "a stop is as old as its park")
	assert.Equal(t, []string{"parked", "main_ref", "gh pr merge 48", ""}, []string{it.Outcome, it.ParkReason, it.GuardText, it.PassBy})
	assert.Equal(t, 48, it.MergePR.Number)
	open, err := d.GuardStopOpen(context.Background(), id, parkedAt)
	require.NoError(t, err)
	assert.True(t, open)
}

func TestEffectiveMerge_ProjectsSettingAlone(t *testing.T) {
	d := ownerStopDB(t)
	for _, c := range []struct{ stored, want string }{{"", "all"}, {"umbrella", "umbrella"}, {"bogus", "off"}} {
		if c.stored != "" {
			putProjectSetting(t, d, 1, "auto_merge", c.stored, wmGuardNow)
		}
		got, err := d.WatchmanEffectiveMerge(1, 0)
		require.NoError(t, err)
		assert.Equal(t, c.want, got)
	}
	require.NoError(t, d.Close())
	_, err := d.WatchmanEffectiveMerge(1, 0)
	assert.Error(t, err)
}

func TestGuardMergeChecks_LeaveRoomForOthers(t *testing.T) {
	d := ownerStopDB(t)
	queue := func(key string, pr *GuardPR) error {
		c := wmGuardCall(1, key)
		c.MergePR = pr
		_, _, err := d.QueueGuardCheck(c, wmGuardNow)
		return err
	}
	for i := range guardChecksOpen + 1 {
		require.NoError(t, queue(fmt.Sprintf("merge %d", i), &GuardPR{Repo: "acme/x", Number: i + 1}))
	}
	for i := range guardChecksOpen {
		require.NoError(t, queue(fmt.Sprintf("call %d", i), nil))
	}
	require.ErrorIs(t, queue("one more", nil), ErrTooManyChecks)
	require.NoError(t, queue("a merge", &GuardPR{Repo: "acme/x", Number: 99}))
}

// A check that waits for CI holds the stall watch off for an hour, not a day.
func TestGuardMergeCheck_StallWatch(t *testing.T) {
	d := ownerStopDB(t)
	wmMergeCheck(t, d, 1, wmGuardNow)
	for after, want := range map[time.Duration]bool{mergeCheckHolds - time.Second: true, mergeCheckHolds: false} {
		got, err := d.WatchmanSessionItemsPending(1, wmGuardNow.Add(after))
		require.NoError(t, err)
		assert.Equal(t, want, got, after)
	}
}

// A lost answer about a pull request is not told once a newer one exists, also
// after the pass took the key of its command.
func TestUntoldGuardAnswers_NewerCheckOfThePullRequest(t *testing.T) {
	d := ownerStopDB(t)
	home, err := d.HomeFolderID(context.Background(), 1)
	require.NoError(t, err)
	old, lease := wmMergeCheck(t, d, 1, wmGuardNow)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		_, err := d.AnswerGuardCheckTx(tx, old, lease, false, WatchmanOutcome{Rationale: "CI failed"}, wmGuardNow)
		return err
	}))
	untold := func() (ids []int64) {
		got, err := d.UntoldGuardAnswers(1, wmGuardNow)
		require.NoError(t, err)
		for _, a := range got {
			ids = append(ids, a.ID)
		}
		return ids
	}
	require.Equal(t, []int64{old}, untold())
	id, lease := wmMergeCheck(t, d, 1, wmGuardNow)
	ok, err := wmAllowMerge(t, d, id, lease, "pinned", GuardPR{Repo: "Acme/x", Number: 48, Head: "abc"}, home, wmGuardNow)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, []int64{id}, untold())
	require.True(t, wmTakePass(t, d, 1, GuardByWatchman, wmGuardNow, "pinned").Passed)
	assert.Empty(t, untold())
}

// The owner's no wins over a check of the same merge under way, and over a
// pass not used yet; another pull request's stay.
func TestDenyGuardStop_EndsWatchmansMerge(t *testing.T) {
	d := ownerStopDB(t)
	home, err := d.HomeFolderID(context.Background(), 1)
	require.NoError(t, err)
	stop := func() int64 {
		return ownerStop(t, d, 1, "call", wmGuardNow, func(it *WatchmanItem) { it.MergePR = &GuardPR{Repo: "Acme/x", Number: 48} })
	}
	deny := func(id int64) {
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error { _, err := d.DenyGuardStopTx(tx, id, wmGuardNow); return err }))
	}
	pr := GuardPR{Repo: "acme/x", Number: 48, Head: "abc"}

	other := wmGuardCall(1, "other")
	other.MergePR = &GuardPR{Repo: "acme/x", Number: 49}
	otherID, _, err := d.QueueGuardCheck(other, wmGuardNow)
	require.NoError(t, err)
	id, lease := wmMergeCheck(t, d, 1, wmGuardNow)
	deny(stop())
	ok, err := wmAllowMerge(t, d, id, lease, "pinned", pr, home, wmGuardNow)
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Equal(t, "superseded", wmGuardItem(t, d, id).Outcome)
	assert.Equal(t, "queued", wmGuardItem(t, d, otherID).State)

	id, lease = wmMergeCheck(t, d, 1, wmGuardNow)
	ok, err = wmAllowMerge(t, d, id, lease, "pinned", pr, home, wmGuardNow)
	require.NoError(t, err)
	require.True(t, ok)
	deny(stop())
	assert.False(t, wmTakePass(t, d, 1, GuardByWatchman, wmGuardNow, "pinned").Passed)
	lost, err := d.UntoldGuardAnswers(1, wmGuardNow)
	require.NoError(t, err)
	assert.Empty(t, lost)
}

// A stop the agent went on without is settled with no word about the merge:
// Watchman's check and pass of it stay.
func TestSettleGuardStop_KeepsWatchmansMerge(t *testing.T) {
	d := ownerStopDB(t)
	home, err := d.HomeFolderID(context.Background(), 1)
	require.NoError(t, err)
	settle := func() {
		id := ownerStop(t, d, 1, "call", wmGuardNow, func(it *WatchmanItem) { it.MergePR = &GuardPR{Repo: "acme/x", Number: 48} })
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error { _, err := d.SettleGuardStopTx(tx, id, wmGuardNow); return err }))
		open, err := d.GuardStopOpen(context.Background(), id, wmGuardNow)
		require.NoError(t, err)
		assert.False(t, open)
	}
	id, lease := wmMergeCheck(t, d, 1, wmGuardNow)
	settle()
	ok, err := wmAllowMerge(t, d, id, lease, "pinned", GuardPR{Repo: "acme/x", Number: 48, Head: "abc"}, home, wmGuardNow)
	require.NoError(t, err)
	require.True(t, ok)
	settle()
	assert.True(t, wmTakePass(t, d, 1, GuardByWatchman, wmGuardNow, "pinned").Passed)
}
