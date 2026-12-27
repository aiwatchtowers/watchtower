package db

import (
	"context"
	"database/sql"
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
	park := func(lease time.Time) (ok bool) {
		require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
			ok, err = d.ParkGuardCheckTx(tx, id, lease, WatchmanOutcome{Rationale: "it comes from a fork"}, wmGuardNow)
			return err
		}))
		return ok
	}
	assert.False(t, park(lease.Add(-time.Second)), "another daemon has the lease")
	require.True(t, park(lease))
	it := wmGuardItem(t, d, id)
	assert.Equal(t, []string{"parked", "main_ref", "gh pr merge 48", ""}, []string{it.Outcome, it.ParkReason, it.GuardText, it.PassBy})
	assert.Equal(t, 48, it.MergePR.Number)
	open, err := d.GuardStopOpen(context.Background(), id, wmGuardNow)
	require.NoError(t, err)
	assert.True(t, open)
}

func TestWatchmanAutoMerge(t *testing.T) {
	d := ownerStopDB(t)
	for _, c := range []struct{ stored, want string }{{"", "all"}, {"umbrella", "umbrella"}, {"bogus", "off"}} {
		if c.stored != "" {
			putProjectSetting(t, d, 1, "auto_merge", c.stored, wmGuardNow)
		}
		got, err := d.WatchmanAutoMerge(1)
		require.NoError(t, err)
		assert.Equal(t, c.want, got)
	}
	require.NoError(t, d.Close())
	_, err := d.WatchmanAutoMerge(1)
	assert.Error(t, err)
}
