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

// capGoal gives target a goal with the merge rule rule.
func capGoal(t *testing.T, d *DB, target int64, rule string) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by, merge_cap)
		VALUES (?, 'ship it', '2026-12-10T09:00:00Z', 'owner_ui', ?)`, target, rule)
	require.NoError(t, err)
}

func storedCap(t *testing.T, d *DB, target int64) (rule, by string) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT merge_cap, updated_by FROM watchman_goals WHERE target_id = ?`, target).Scan(&rule, &by))
	return rule, by
}

// capTree is workbench 1 with target 1 > 2 > 3 and target 9 apart, 2 and the
// others on the workbench.
func capTree(t *testing.T) *DB {
	t.Helper()
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmTarget(t, d, 1, nil)
	wmTarget(t, d, 2, 1)
	wmTarget(t, d, 3, 2)
	wmTarget(t, d, 9, nil)
	_, err := d.Exec(`UPDATE targets SET project_id = 1`)
	require.NoError(t, err)
	return d
}

func setCapAsWatchman(d *DB, target int64, rule string) error {
	return d.WithTx(func(tx *sql.Tx) error {
		return NarrowWatchmanMergeCapTx(context.Background(), tx, target, rule)
	})
}

func TestEffectiveMerge_NearestGoalUpTheTree(t *testing.T) {
	d := capTree(t)
	want := func(target int64, mode, why string) {
		t.Helper()
		got, err := d.WatchmanEffectiveMerge(1, target)
		require.NoError(t, err)
		assert.Equal(t, mode, got, why)
	}
	want(3, "all", "no goal: the project's default")
	capGoal(t, d, 1, "off")
	want(3, "off", "the goal two levels up")
	capGoal(t, d, 2, "umbrella")
	want(3, "umbrella", "the nearest goal answers, not the one above it")
	want(2, "umbrella", "the goal's own target")
	want(1, "off", "the upper goal keeps its own")
	want(9, "all", "a target outside")
	want(0, "all", "no target: the project's")

	// The narrower of the two, whichever side it is on.
	putProjectSetting(t, d, 1, "auto_merge", "off", ownerMergeNow)
	want(3, "off", "the project narrowed later")
	putProjectSetting(t, d, 1, "auto_merge", "umbrella", ownerMergeNow)
	want(3, "umbrella", "both the same")
	want(1, "off", "the cap is narrower")
	_, err := d.Exec(`UPDATE watchman_goals SET merge_cap = '' WHERE target_id = 2`)
	require.NoError(t, err)
	want(3, "umbrella", "an empty cap changes nothing")

	// The goal is gone: no cap from it, the next one up answers.
	_, err = d.Exec(`DELETE FROM watchman_goals WHERE target_id = 1`)
	require.NoError(t, err)
	want(1, "umbrella", "a deleted goal holds nothing")
}

func TestEffectiveMerge_ReadErrorIsOff(t *testing.T) {
	d := capTree(t)
	got, err := d.WatchmanEffectiveMerge(404, 0)
	require.ErrorIs(t, err, ErrWorkbenchNotFound)
	assert.Equal(t, "off", got, "a project that is not there")

	_, err = d.Exec(`ALTER TABLE watchman_goals RENAME COLUMN merge_cap TO merge_cap_gone`)
	require.NoError(t, err)
	got, err = d.WatchmanEffectiveMerge(1, 3)
	require.Error(t, err)
	assert.Equal(t, "off", got, "a goal that cannot be read")
	rule, err := d.WatchmanMergeRuleFor(context.Background(), 1, 0, 3)
	require.Error(t, err)
	assert.Equal(t, "off", rule.Mode)
}

// A sub-session obeys the rule of the goal its cover comes from, also when its
// own target has another goal or none (4.3a).
func TestSubSession_MergeRuleIsNeverWiderThanTheParents(t *testing.T) {
	d := capTree(t)
	ctx := context.Background()
	capGoal(t, d, 1, "umbrella")
	wmSession(t, d, 10, 1, "claude", 2, false)
	subSession(t, d, 11, 1, 10, 9)
	subSession(t, d, 12, 1, 11, nil)
	armRow(t, d, "session", 10, ownerMergeNow)
	want := func(session, target int64, mode, why string) {
		t.Helper()
		r, err := d.WatchmanMergeRuleFor(ctx, 1, session, target)
		require.NoError(t, err)
		assert.Equal(t, mode, r.Mode, why)
	}
	want(10, 2, "umbrella", "the parent")
	want(11, 9, "umbrella", "a sub-session on a target outside the goal")
	want(12, 0, "umbrella", "two levels down, with no target")
	capGoal(t, d, 9, "off")
	want(11, 9, "off", "its own goal is narrower")
	want(12, 0, "off", "a sub-session of it")
	want(10, 2, "umbrella", "the parent is not touched by it")
	_, err := d.Exec(`UPDATE watchman_goals SET merge_cap = '' WHERE target_id = 9`)
	require.NoError(t, err)
	want(11, 9, "umbrella", "its own goal says as the project: the parent's still holds")

	// The walk stops at the covering session: one above it covers nothing here.
	wmSession(t, d, 20, 1, "claude", 3, false)
	setSub(t, d, 10, "parent_session_id = 20")
	capGoal(t, d, 3, "off")
	want(11, 9, "umbrella", "the session above the covering one is not asked")

	// A loop of parents ends.
	setSub(t, d, 20, "parent_session_id = 11")
	want(12, 0, "umbrella", "a loop")
}

func TestMergeCap_OwnerWritesOnlyWhatTheProjectAllows(t *testing.T) {
	d := capTree(t)
	ctx := context.Background()
	capGoal(t, d, 2, "")
	for _, tc := range []struct {
		project string
		allowed []string
	}{
		{"all", []string{"", "umbrella", "off"}},
		{"umbrella", []string{"", "umbrella", "off"}},
		{"off", []string{"", "off"}},
		{"bogus", []string{"", "off"}},
	} {
		putProjectSetting(t, d, 1, "auto_merge", tc.project, ownerMergeNow)
		for _, rule := range []string{"", "umbrella", "off"} {
			_, err := d.Exec(`UPDATE watchman_goals SET merge_cap = 'off', updated_by = 'orchestrator' WHERE target_id = 2`)
			require.NoError(t, err)
			r, err := d.SetWatchmanMergeCap(ctx, 2, rule)
			got, by := storedCap(t, d, 2)
			if !assert.Equal(t, tc.allowed, r.Allowed(), tc.project) {
				continue
			}
			if rule == "umbrella" && len(tc.allowed) == 2 {
				require.ErrorIs(t, err, ErrMergeCapWider, "%s under %s", rule, tc.project)
				assert.Equal(t, "off", got, "nothing written")
				assert.Equal(t, "orchestrator", by)
				continue
			}
			require.NoError(t, err, "%q under %s", rule, tc.project)
			assert.Equal(t, rule, got)
			assert.Equal(t, "owner_ui", by)
			assert.Equal(t, rule, r.Cap)
		}
	}
	_, err := d.SetWatchmanMergeCap(ctx, 2, "all")
	require.Error(t, err, "no such rule of a goal")
	_, err = d.SetWatchmanMergeCap(ctx, 9, "off")
	require.ErrorIs(t, err, ErrNoWatchmanGoal)
	_, err = d.SetWatchmanMergeCap(ctx, 404, "off")
	require.ErrorIs(t, err, ErrNoWatchmanGoal)
}

// The rule is no edit of the goal: its revision, what the judge has due and a
// reached goal stay.
func TestMergeCap_WriteLeavesTheGoalAlone(t *testing.T) {
	d := capTree(t)
	capGoal(t, d, 2, "")
	_, err := d.Exec(`UPDATE watchman_goals SET reached_at = '2026-12-11T09:00:00Z', revision = 4 WHERE target_id = 2`)
	require.NoError(t, err)
	_, err = d.SetWatchmanMergeCap(context.Background(), 2, "umbrella")
	require.NoError(t, err)
	require.NoError(t, setCapAsWatchman(d, 2, "off"))
	var revision int
	var reached string
	require.NoError(t, d.QueryRow(`SELECT revision, reached_at FROM watchman_goals WHERE target_id = 2`).Scan(&revision, &reached))
	assert.Equal(t, 4, revision)
	assert.Equal(t, "2026-12-11T09:00:00Z", reached)
}

func TestMergeCap_WatchmanOnlyNarrows(t *testing.T) {
	d := capTree(t)
	capGoal(t, d, 2, "")
	for _, wrong := range []string{"", "all", "bogus"} {
		require.ErrorIs(t, setCapAsWatchman(d, 2, wrong), ErrMergeCapOwnerOnly, "%q", wrong)
	}
	require.NoError(t, setCapAsWatchman(d, 2, "umbrella"))
	rule, by := storedCap(t, d, 2)
	assert.Equal(t, "umbrella", rule)
	assert.Equal(t, "owner_chat", by)
	require.NoError(t, setCapAsWatchman(d, 2, "umbrella"), "the same rule again")
	require.NoError(t, setCapAsWatchman(d, 2, "off"))
	require.ErrorIs(t, setCapAsWatchman(d, 2, "umbrella"), ErrMergeCapOwnerOnly, "wider than what is set")
	rule, _ = storedCap(t, d, 2)
	assert.Equal(t, "off", rule)
	require.ErrorIs(t, setCapAsWatchman(d, 9, "off"), ErrNoWatchmanGoal)
}

// Two writers at once: whatever the order, Watchman's write never leaves the
// goal wider than the owner's one.
func TestMergeCap_RaceNeverWidensTheOwnersRule(t *testing.T) {
	d := capTree(t)
	capGoal(t, d, 2, "")
	for range 20 {
		_, err := d.Exec(`UPDATE watchman_goals SET merge_cap = '' WHERE target_id = 2`)
		require.NoError(t, err)
		var wg sync.WaitGroup
		var ownerErr, watchmanErr error
		wg.Go(func() { _, ownerErr = d.SetWatchmanMergeCap(context.Background(), 2, "off") })
		wg.Go(func() { watchmanErr = setCapAsWatchman(d, 2, "umbrella") })
		wg.Wait()
		require.NoError(t, ownerErr)
		if watchmanErr != nil {
			require.ErrorIs(t, watchmanErr, ErrMergeCapOwnerOnly)
		}
		rule, by := storedCap(t, d, 2)
		assert.Equal(t, "off", rule)
		assert.Equal(t, "owner_ui", by)
	}
	// The owner's later write wins over Watchman's, wider included.
	require.NoError(t, setCapAsWatchman(d, 2, "off"))
	_, err := d.SetWatchmanMergeCap(context.Background(), 2, "")
	require.NoError(t, err)
	rule, _ := storedCap(t, d, 2)
	assert.Empty(t, rule)
}

// The call mark reads the rule in its own transaction: a cap set after the
// gate's read stops the call, through the item's target and its session.
func TestNoteWatchmanMergeCall_ObeysTheGoalsCap(t *testing.T) {
	d := ownerStopDB(t)
	wb, it := leasedMergeItem(t, d)
	target := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "billing")
	_, err := d.Exec(`UPDATE watchman_items SET target_id = ? WHERE id = ?`, target, it.ID)
	require.NoError(t, err)
	capGoal(t, d, target, "umbrella")
	mark := WatchmanMergeCallPrefix + "#7 at x"
	res, err := d.NoteWatchmanMergeCall(it.ID, *it.LeaseUntil, mark, []string{"all"})
	require.NoError(t, err)
	assert.Equal(t, MergeCallRefused, res, "into main under umbrella")
	res, err = d.NoteWatchmanMergeCall(it.ID, it.LeaseUntil.Add(time.Second), mark, []string{"all"})
	require.NoError(t, err)
	assert.Equal(t, MergeCallLeaseLost, res)
	res, err = d.NoteWatchmanMergeCall(it.ID, *it.LeaseUntil, mark, []string{"umbrella", "all"})
	require.NoError(t, err)
	assert.Equal(t, MergeCallMarked, res, "a task")
}
