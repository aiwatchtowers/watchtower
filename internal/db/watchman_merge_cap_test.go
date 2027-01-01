package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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

// effectiveMerge is who merges the work of target on workbench (0 = no
// target), as the one reader says it.
func effectiveMerge(d *DB, workbench, target int64) (string, error) {
	r, err := d.WatchmanMergeRuleFor(context.Background(), workbench, 0, target)
	return r.Mode, err
}

func TestEffectiveMerge_NarrowestGoalUpTheTree(t *testing.T) {
	d := capTree(t)
	want := func(target int64, mode, why string) {
		t.Helper()
		got, err := effectiveMerge(d, 1, target)
		require.NoError(t, err)
		assert.Equal(t, mode, got, why)
	}
	want(3, "all", "no goal: the project's default")
	capGoal(t, d, 1, "off")
	want(3, "off", "the goal two levels up")
	capGoal(t, d, 2, "umbrella")
	want(3, "off", "a wider goal below does not hide the one above it")
	want(2, "off", "the goal's own target")
	want(1, "off", "the upper goal keeps its own")
	want(9, "all", "a target outside")
	want(0, "all", "no target: the project's")

	// The narrower of the two, whichever side it is on.
	putProjectSetting(t, d, 1, "auto_merge", "off", ownerMergeNow)
	want(3, "off", "the project narrowed later")
	putProjectSetting(t, d, 1, "auto_merge", "umbrella", ownerMergeNow)
	want(3, "off", "the cap above is narrower")
	want(1, "off", "the cap is narrower")
	_, err := d.Exec(`UPDATE watchman_goals SET merge_cap = '' WHERE target_id = 2`)
	require.NoError(t, err)
	want(3, "off", "an empty cap changes nothing and hides nothing")

	putProjectSetting(t, d, 1, "auto_merge", "all", ownerMergeNow)
	for _, c := range []struct{ outer, nested, mode string }{
		{"off", "", "off"}, {"umbrella", "off", "off"}, {"", "umbrella", "umbrella"}, {"umbrella", "", "umbrella"}, {"", "", "all"},
	} {
		_, err := d.Exec(`UPDATE watchman_goals SET merge_cap = CASE target_id WHEN 1 THEN ? ELSE ? END`, c.outer, c.nested)
		require.NoError(t, err)
		want(3, c.mode, fmt.Sprintf("outer %q, nested %q", c.outer, c.nested))
	}

	// The goal is gone: no cap from it, the others still count.
	_, err = d.Exec(`UPDATE watchman_goals SET merge_cap = CASE target_id WHEN 1 THEN 'off' ELSE 'umbrella' END`)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM watchman_goals WHERE target_id = 1`)
	require.NoError(t, err)
	want(1, "all", "a deleted goal holds nothing")
	want(3, "umbrella", "the goal that is left")
}

// The menu ticks the goal's own rule, also when one above it is in force.
func TestGoalMergeRule_CapIsTheGoalsOwn(t *testing.T) {
	d := capTree(t)
	capGoal(t, d, 1, "off")
	capGoal(t, d, 2, "umbrella")
	for _, stored := range []string{"umbrella", ""} {
		r, err := d.SetWatchmanMergeCap(context.Background(), 2, stored)
		require.NoError(t, err)
		assert.Equal(t, WatchmanMergeRule{Project: "all", Cap: stored, Mode: "off", Above: true}, r)
		r, err = d.WatchmanGoalMergeRule(context.Background(), 2)
		require.NoError(t, err)
		assert.Equal(t, WatchmanMergeRule{Project: "all", Cap: stored, Mode: "off", Above: true}, r)
	}
}

// Whose rule is in force: the project's, the one of the goal the work belongs
// to (the nearest over it), or only the one of a goal above that.
func TestEffectiveMerge_WhoseRule(t *testing.T) {
	type rule struct {
		byGoal, above bool
	}
	project, own, above := rule{}, rule{byGoal: true}, rule{byGoal: true, above: true}
	for _, c := range []struct {
		name, project, outer, nested string
		want                         rule
	}{
		{"no caps", "all", "", "", project},
		{"the nested goal's", "all", "", "umbrella", own},
		{"the outer goal's, the nested one as the project", "all", "off", "", above},
		{"the outer goal's, narrower than the nested one's", "all", "off", "umbrella", above},
		{"both goals'", "all", "umbrella", "umbrella", own},
		{"the nested goal's, narrower than the outer one's", "all", "umbrella", "off", own},
		{"the project is as narrow", "umbrella", "umbrella", "umbrella", project},
		{"the nested cap is wider than the project's", "umbrella", "off", "umbrella", above},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := capTree(t)
			putProjectSetting(t, d, 1, "auto_merge", c.project, ownerMergeNow)
			capGoal(t, d, 1, c.outer)
			capGoal(t, d, 2, c.nested)
			for _, target := range []int64{2, 3} { // the nested goal and a task of it
				r, err := d.WatchmanMergeRuleFor(context.Background(), 1, 0, target)
				require.NoError(t, err)
				assert.Equal(t, c.want, rule{r.ByGoal(), r.Above}, "target %d", target)
			}
		})
	}
	t.Run("a task of the outer goal alone", func(t *testing.T) {
		d := capTree(t)
		capGoal(t, d, 1, "off")
		r, err := d.WatchmanMergeRuleFor(context.Background(), 1, 0, 3)
		require.NoError(t, err)
		assert.Equal(t, own, rule{r.ByGoal(), r.Above}, "the nearest goal is the task's own")
	})
	t.Run("a sub-session under its parent's goal", func(t *testing.T) {
		d := capTree(t)
		capGoal(t, d, 1, "umbrella")
		capGoal(t, d, 9, "")
		wmSession(t, d, 10, 1, "claude", 2, false)
		subSession(t, d, 11, 1, 10, 9)
		armRow(t, d, "session", 10, ownerMergeNow)
		for session, want := range map[int64]rule{10: own, 11: above} {
			r, err := d.WatchmanMergeRuleFor(context.Background(), 1, session, 0)
			require.NoError(t, err)
			assert.Equal(t, want, rule{r.ByGoal(), r.Above}, "session %d", session)
		}
	})
}

// A goal past the end of the walk up the tree may narrow the rule: a walk that
// was cut gives off, a whole one and a parent loop do not.
func TestEffectiveMerge_CutWalkIsOff(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmTarget(t, d, 1, nil)
	for id := 2; id <= 66; id++ {
		wmTarget(t, d, int64(id), id-1)
	}
	_, err := d.Exec(`UPDATE targets SET project_id = 1`)
	require.NoError(t, err)
	mode := func(target int64) string {
		t.Helper()
		got, err := effectiveMerge(d, 1, target)
		require.NoError(t, err)
		return got
	}
	assert.Equal(t, "all", mode(65), "64 links reach the top")
	assert.Equal(t, "off", mode(66), "the top was not read")
	_, err = d.Exec(`UPDATE targets SET parent_id = 3 WHERE id = 1`)
	require.NoError(t, err)
	assert.Equal(t, "all", mode(3), "a loop is read whole")
}

func TestEffectiveMerge_ReadErrorIsOff(t *testing.T) {
	d := capTree(t)
	got, err := effectiveMerge(d, 404, 0)
	require.ErrorIs(t, err, ErrWorkbenchNotFound)
	assert.Equal(t, "off", got, "a project that is not there")

	_, err = d.Exec(`ALTER TABLE watchman_goals RENAME COLUMN merge_cap TO merge_cap_gone`)
	require.NoError(t, err)
	got, err = effectiveMerge(d, 1, 3)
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

// The rule says what finishes a goal (goal_reached.go), so a change of it makes
// the judge due in the same transaction: for the goal, and for those above and
// below it that the rule reaches. The same value again, a refused one and a
// write that is rolled back do not.
func TestMergeCap_ChangeMakesTheJudgeDue(t *testing.T) {
	ctx := context.Background()
	owner := func(d *DB, rule string) error { _, err := d.SetWatchmanMergeCap(ctx, 2, rule); return err }
	watchman := func(d *DB, rule string) error { return setCapAsWatchman(d, 2, rule) }
	for name, write := range map[string]func(*DB, string) error{"owner": owner, "Watchman": watchman} {
		t.Run(name, func(t *testing.T) {
			d := capTree(t)
			for _, id := range []int64{1, 2, 3, 9} {
				capGoal(t, d, id, "")
			}
			due := func() []int64 {
				t.Helper()
				ids, err := readSessionIDs(ctx, d, `SELECT target_id FROM watchman_goals WHERE judge_due_at IS NOT NULL AND target_id > ? ORDER BY target_id`, 0)
				require.NoError(t, err)
				return ids
			}
			require.NoError(t, write(d, "umbrella"))
			assert.Equal(t, []int64{1, 2, 3}, due())

			_, err := d.Exec(`UPDATE watchman_goals SET judge_due_at = NULL`)
			require.NoError(t, err)
			require.NoError(t, write(d, "umbrella"))
			require.Error(t, write(d, "bogus"))
			assert.Empty(t, due(), "nothing changed")

			failed := errors.New("later in the transaction")
			require.ErrorIs(t, d.WithTx(func(tx *sql.Tx) error {
				require.NoError(t, NarrowWatchmanMergeCapTx(ctx, tx, 2, "off"))
				return failed
			}), failed)
			assert.Empty(t, due())
			rule, _ := storedCap(t, d, 2)
			assert.Equal(t, "umbrella", rule)
		})
	}
}

// The rule is no edit of the goal: its revision stays, and a reached goal is
// not opened or judged again.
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
	var due sql.NullString
	require.NoError(t, d.QueryRow(`SELECT revision, reached_at, judge_due_at FROM watchman_goals WHERE target_id = 2`).Scan(&revision, &reached, &due))
	assert.False(t, due.Valid)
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

// The rule is read again in the transaction that uses Watchman's pass for a
// permission prompt: narrowed after the caller's own check, the pass is left and
// the prompt is the owner's; a rule that cannot be read leaves it too.
func TestAnswerPrompt_MergePassReadsTheRuleAgain(t *testing.T) {
	for name, c := range map[string]struct {
		change string
		taken  bool
		err    string
	}{
		"nothing changed": {`SELECT 1`, true, ""},
		"narrowed":        {`UPDATE watchman_goals SET merge_cap = 'umbrella'`, false, ""},
		"unreadable":      {`ALTER TABLE watchman_goals RENAME COLUMN merge_cap TO merge_cap_gone`, false, "merge rules"},
	} {
		t.Run(name, func(t *testing.T) {
			d, pid, row := openPermissionFixture(t)
			now := time.Now().UTC().Truncate(time.Second)
			putProjectSetting(t, d, pid, "auto_merge", "all", now)
			require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: row, ArmedAt: now, ArmedBy: "cli"}))
			wmTarget(t, d, 100, nil)
			capGoal(t, d, 100, "")
			_, err := d.Exec(`UPDATE terminal_sessions SET target_id = 100 WHERE id = ?`, row)
			require.NoError(t, err)
			_, err = d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, question, created_at,
				guard_key, pass_by, pass_used_at) VALUES (?, ?, 'guard', 'guard', 1, 'done', 'q', ?, 'k', ?, ?)`, pid, row, wmTime(now), GuardByWatchman, wmTime(now))
			require.NoError(t, err)

			req := PermissionRequest{TerminalSessionID: row, WorkbenchID: pid, ToolName: "Bash", Summary: "b"}
			taken, err := d.AnswerPromptByWatchmansMergePass(context.Background(), req, "k", func() (bool, error) {
				_, err := d.Exec(c.change)
				return true, err
			}, now)
			if c.err == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, c.err)
			}
			assert.Equal(t, c.taken, taken)
			used := 0
			if c.taken {
				used = 1
			}
			assert.Equal(t, used, countRows(t, d, `SELECT COUNT(*) FROM watchman_items WHERE prompt_used_at IS NOT NULL`))
			assert.Equal(t, used, countRows(t, d, `SELECT COUNT(*) FROM permission_requests`))
		})
	}
}

// The same for the guard hook's pass.
func TestTakeMergeGuardPass_ReadsTheRuleAgain(t *testing.T) {
	d := capTree(t)
	capGoal(t, d, 1, "")
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: 5, ArmedAt: wmGuardNow, ArmedBy: "cli"}))
	ctx := context.Background()
	take := func(key string) (GuardState, error) {
		return d.TakeMergeGuardPass(ctx, 1, 5, 3, key, wmGuardNow)
	}
	state, err := take("k")
	require.NoError(t, err)
	assert.Equal(t, GuardState{}, state, "no pass")

	wmGuardCheck(t, d, 5, "k", true, "", wmGuardNow)
	unused := func() int { return countRows(t, d, `SELECT COUNT(*) FROM watchman_items WHERE pass_used_at IS NULL`) }
	for _, rule := range []string{"umbrella", "off"} {
		_, err = d.SetWatchmanMergeCap(ctx, 1, rule)
		require.NoError(t, err)
		state, err = take("k")
		require.NoError(t, err)
		assert.Equal(t, GuardState{OwnerMerges: true}, state, rule)
		assert.Equal(t, 1, unused(), rule)
	}
	_, err = d.SetWatchmanMergeCap(ctx, 1, "")
	require.NoError(t, err)
	_, err = d.Exec(`ALTER TABLE watchman_goals RENAME COLUMN merge_cap TO merge_cap_gone`)
	require.NoError(t, err)
	state, err = take("k")
	require.Error(t, err)
	assert.Equal(t, GuardState{}, state)
	assert.Equal(t, 1, unused(), "unreadable: not used")
	_, err = d.Exec(`ALTER TABLE watchman_goals RENAME COLUMN merge_cap_gone TO merge_cap`)
	require.NoError(t, err)
	state, err = take("k")
	require.NoError(t, err)
	assert.Equal(t, GuardState{Passed: true}, state)
	assert.Zero(t, unused())
}

// A pass for a merge into the default branch counts only while the session is
// handed over in its own right (spec 4.3a, D34): one that is left with its
// parent's cover, or with none, leaves the pass and the merge to the owner, for
// the guard hook and for the permission prompt.
func TestMergePass_NeedsTheSessionsOwnRight(t *testing.T) {
	d, pid, parent := openPermissionFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	putProjectSetting(t, d, pid, "auto_merge", "all", now)
	arm := func(session int64) {
		require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: session, ArmedAt: now, ArmedBy: "cli"}))
	}
	arm(parent)
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, parent_session_id)
		SELECT project_id, kind, 'Sub', folder_path, id FROM terminal_sessions WHERE id = ?`, parent)
	require.NoError(t, err)
	sub, err := res.LastInsertId()
	require.NoError(t, err)
	arm(sub)
	require.Positive(t, wmGuardCheck(t, d, sub, "k", true, "", now))
	_, err = d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, question, created_at,
		guard_key, pass_by, pass_used_at) VALUES (?, ?, 'guard', 'guard', 9999, 'done', 'q', ?, 'p', ?, ?)`, pid, sub, wmTime(now), GuardByWatchman, wmTime(now))
	require.NoError(t, err)
	take := func() GuardState {
		state, err := d.TakeMergeGuardPass(context.Background(), pid, sub, 0, "k", now)
		require.NoError(t, err)
		return state
	}
	prompt := func() bool {
		taken, err := d.AnswerPromptByWatchmansMergePass(context.Background(), PermissionRequest{TerminalSessionID: sub, WorkbenchID: pid,
			ToolName: "Bash", Summary: "b"}, "p", nil, now)
		require.NoError(t, err)
		return taken
	}

	_, err = d.Exec(`DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, sub)
	require.NoError(t, err)
	covered, err := d.WatchmanSessionArmed(sub)
	require.NoError(t, err)
	require.True(t, covered, "still covered through its parent")
	assert.Equal(t, GuardState{OwnerMerges: true}, take())
	assert.False(t, prompt())

	arm(sub)
	assert.Equal(t, GuardState{Passed: true}, take())
	assert.True(t, prompt())
}
