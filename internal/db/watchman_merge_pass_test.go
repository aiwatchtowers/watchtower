package db

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wmMergePass gives Watchman's pass for the merge of pull request 48 by session 1.
func wmMergePass(t *testing.T, d *DB, now time.Time) (id, home int64) {
	t.Helper()
	home, err := d.HomeFolderID(context.Background(), 1)
	require.NoError(t, err)
	id, lease := wmMergeCheck(t, d, 1, now)
	ok, err := wmAllowMerge(t, d, id, lease, "pinned", GuardPR{Repo: "acme/x", Number: 48, Method: "squash", Head: "abc", Branch: "task/export"}, home, now)
	require.NoError(t, err)
	require.True(t, ok)
	return id, home
}

func TestMergeGuardPass(t *testing.T) {
	d, now, ctx := ownerStopDB(t), wmGuardNow, context.Background()
	find := func(session int64, key string, at time.Time) (int64, GuardPR) {
		id, pr, err := d.MergeGuardPass(ctx, session, key, at)
		require.NoError(t, err)
		return id, pr
	}
	id, home := wmMergePass(t, d, now)
	got, pr := find(1, "pinned", now)
	assert.Equal(t, id, got)
	assert.Equal(t, GuardPR{Repo: "acme/x", Number: 48, Method: "squash", Head: "abc", Branch: "task/export", Folder: home}, pr)
	for name, c := range map[string]struct {
		session int64
		key     string
		at      time.Time
	}{"another session": {2, "pinned", now}, "another command": {1, "other", now}, "no command": {1, "", now}, "it ran out": {1, "pinned", now.Add(GuardPassFor)}} {
		got, _ := find(c.session, c.key, c.at)
		assert.Zero(t, got, name)
	}
	require.True(t, wmTakePass(t, d, 1, GuardByWatchman, now, "pinned").Passed)
	got, _ = find(1, "pinned", now)
	assert.Zero(t, got, "used")
}

// A withdrawn pass is the owner's stop of the pinned merge: nothing takes it,
// and his Allow once gives a pass for that command.
func TestWithdrawMergePass(t *testing.T) {
	d, now := ownerStopDB(t), wmGuardNow
	id, _ := wmMergePass(t, d, now)
	later := now.Add(time.Minute)
	ok, err := d.WithdrawMergePass(id, "the owner wrote", later)
	require.NoError(t, err)
	require.True(t, ok)
	it := wmGuardItem(t, d, id)
	assert.Equal(t, []string{"done", "parked", "", "the owner wrote", "main_ref", "", ""},
		[]string{it.State, it.Outcome, it.Choice, it.Rationale, it.ParkReason, it.PassBy, it.Error})
	assert.Equal(t, "gh pr merge 48 -R acme/x --squash --match-head-commit abc", it.GuardText)
	assert.Nil(t, it.PassUntil)
	assert.Equal(t, later, it.CreatedAt)
	open, err := d.GuardStopOpen(context.Background(), id, later)
	require.NoError(t, err)
	assert.True(t, open)
	assert.False(t, wmTakePass(t, d, 1, GuardByWatchman, later, "pinned").Passed)
	ok, err = d.WithdrawMergePass(id, "again", later)
	require.NoError(t, err)
	assert.False(t, ok)

	require.False(t, allowStop(t, d, id, "pinned", later))
	assert.True(t, wmTakePass(t, d, 1, GuardByOwner, later, "pinned").Passed)
}

func TestWithdrawMergePass_NothingToWithdraw(t *testing.T) {
	now := wmGuardNow
	withdraw := func(t *testing.T, d *DB, id int64, at time.Time) {
		t.Helper()
		before := wmGuardItem(t, d, id)
		ok, err := d.WithdrawMergePass(id, "the owner wrote", at)
		require.NoError(t, err)
		assert.False(t, ok)
		assert.Equal(t, before, wmGuardItem(t, d, id))
	}
	t.Run("used", func(t *testing.T) {
		d := ownerStopDB(t)
		id, _ := wmMergePass(t, d, now)
		require.True(t, wmTakePass(t, d, 1, GuardByWatchman, now, "pinned").Passed)
		withdraw(t, d, id, now)
	})
	t.Run("ran out", func(t *testing.T) {
		d := ownerStopDB(t)
		id, _ := wmMergePass(t, d, now)
		withdraw(t, d, id, now.Add(GuardPassFor))
	})
	t.Run("the owner's", func(t *testing.T) {
		d := ownerStopDB(t)
		id := ownerStop(t, d, 1, "call", now, func(it *WatchmanItem) {
			it.MergePR = &GuardPR{Repo: "acme/x", Number: 48, Head: "abc", Method: "squash"}
		})
		allowStop(t, d, id, "pinned", now)
		withdraw(t, d, id, now)
	})
	t.Run("no merge", func(t *testing.T) {
		d := ownerStopDB(t)
		withdraw(t, d, wmGuardCheck(t, d, 1, "k", true, "", now), now)
	})
	t.Run("no item", func(t *testing.T) {
		ok, err := ownerStopDB(t).WithdrawMergePass(5, "x", now)
		require.NoError(t, err)
		assert.False(t, ok)
	})
}

// The newest approval of a branch counts in its own repository only.
func TestNewestApproval(t *testing.T) {
	d, ctx := ownerStopDB(t), context.Background()
	home, err := d.HomeFolderID(ctx, 1)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO workbench_folders (id, workbench_id, folder_path, position, added_by, name) VALUES (?, 1, '/tmp/b', 1, 'owner', 'b')`, home+1)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, workbench_folder_id) VALUES (1, 1, 'claude', 'a', '/tmp/a', NULL), (2, 1, 'claude', 'b', '/tmp/b', ?)`, home+1)
	require.NoError(t, err)
	approve := func(round, session int64, root, branch string) {
		_, err := d.Exec(`INSERT INTO review_rounds (id, project_id, session_id, folder_root, base_sha, tree_sha, status, outcome) VALUES (?, 1, NULLIF(?, 0), ?, 'b', 't', 'sent', 'approved')`, round, session, root)
		require.NoError(t, err)
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			return SaveOwnerReadsTx(tx, round, 1, root, branch, map[int64]time.Time{1: wmGuardNow})
		}))
	}
	newest := func(branch string, folder int64) int64 {
		r, err := d.NewestApproval(ctx, 1, branch, folder)
		require.NoError(t, err)
		if r == nil {
			return 0
		}
		return r.ID
	}
	assert.Zero(t, newest("task/export", home))
	approve(1, 1, "/tmp/a", "task/export")
	approve(2, 1, "/tmp/a", "task/export")
	approve(3, 2, "/tmp/b", "task/export")
	approve(4, 1, "/tmp/a", "task/other")
	assert.Equal(t, int64(2), newest("task/export", home))
	assert.Equal(t, int64(2), newest("task/export", 0), "not known: the home folder")
	assert.Equal(t, int64(3), newest("task/export", home+1))
	assert.Zero(t, newest("", home))
	_, err = d.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-31T10:00:00Z' WHERE id = 2`)
	require.NoError(t, err)
	assert.Equal(t, int64(3), newest("task/export", home+1), "its session is being deleted: the folder is still known")
	approve(5, 0, "/tmp/a", "task/export")
	assert.Equal(t, int64(2), newest("task/export", home), "a round of no session: whose repository is not known")
	_, err = d.Exec(`DELETE FROM workbench_folders WHERE id = ?`, home+1)
	require.NoError(t, err)
	assert.Equal(t, int64(5), newest("task/export", home), "the workbench has one folder")
}
