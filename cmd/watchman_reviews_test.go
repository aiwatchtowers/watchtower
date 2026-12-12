package cmd

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/watchmangoal"
)

// chooseReviews stores who approves on workbench wb, as its owner did
// before a hand-over.
func chooseReviews(t *testing.T, wb int64) {
	t.Helper()
	var path string
	d := openAgentsTestMain(t, &path)
	for _, key := range db.WatchmanReviewKeys {
		_, err := db.SetWatchmanProjectSetting(d, wb, key, "me", time.Now())
		require.NoError(t, err)
	}
}

// chooseMerge stores who merges on workbench wb, as its owner did before a
// hand-over.
func chooseMerge(t *testing.T, wb int64) {
	t.Helper()
	var path string
	_, err := db.SetWatchmanProjectSetting(openAgentsTestMain(t, &path), wb, "auto_merge", "umbrella", time.Now())
	require.NoError(t, err)
}

// forgetReview drops one choice (key) or all ("%") of workbench wb.
func forgetReview(t *testing.T, wb int64, key string) {
	t.Helper()
	var path string
	_, err := openAgentsTestMain(t, &path).Exec(`DELETE FROM watchman_project_settings WHERE workbench_id = ? AND key LIKE ?`, wb, key)
	require.NoError(t, err)
}

// handOverWrites counts every row an arm may write.
func handOverWrites(t *testing.T) int {
	t.Helper()
	return countIn(t, `SELECT (SELECT COUNT(*) FROM watchman_arming) + (SELECT COUNT(*) FROM watchman_instructions)
		+ (SELECT COUNT(*) FROM watchman_goals) + (SELECT COUNT(*) FROM targets) + (SELECT COUNT(*) FROM watchman_project_settings)
		+ (SELECT COUNT(*) FROM watchman_workbenches) + (SELECT COUNT(*) FROM projects WHERE agent_analytics = 1)`)
}

// WATCHMAN-09: no way the CLI (and the Mac through it) arms something new
// goes through before the owner chose who approves the design, the spec and
// the plan; an arm --check never asks.
func TestWATCHMAN09_NoHandOverBeforeTheOwnerChose(t *testing.T) {
	const unset = "Choose who approves the design, the spec and the plan first"
	itoa := func(id int64) string { return strconv.FormatInt(id, 10) }
	for _, scope := range []string{"file", "session", "target", "all-running"} {
		t.Run(scope, func(t *testing.T) {
			wb, _ := watchmanFixture(t)
			nudges := countArmingNudges(t)
			target := goalTarget(t, wb)
			s1, _ := armSession(t, wb, "claude", target, false)
			forgetReview(t, wb, "review_plan") // two of three are no choice yet
			file := func(reviews string) string {
				return instructionFile(t, `{"target_id": `+itoa(target)+`, "goal": "ship it", "criteria": ["a"], "revision": 1`+reviews+`}`)
			}
			flags := map[string][]string{"session": {"--session", itoa(s1)}, "target": {"--target", itoa(target)}, "all-running": {"--all-running"}}[scope]
			args := append([]string{"--instructions-file", instructionFile(t, "be careful")}, flags...)
			want := unset
			switch scope {
			case "file":
				flags = []string{"--session", itoa(s1)}
				args = []string{"--session", itoa(s1), "--hand-over-file", file("")}
			case "all-running":
				want += "; sessions of projects without a choice: " + itoa(s1)
			}
			before := handOverWrites(t)
			r, out, err := armCLI(t, append([]string{"arm", "--json"}, args...)...)
			require.ErrorIs(t, err, watchmangoal.ErrReviewsUnset, out)
			assert.Equal(t, want, r.Error)
			r, out, err = armCLI(t, append([]string{"arm", "--check", "--json"}, flags...)...)
			require.NoError(t, err, out)
			assert.True(t, r.OK)
			assert.Equal(t, before, handOverWrites(t), "neither writes anything")
			assert.Zero(t, *nudges)

			if scope == "file" { // the file brings the choice; another one than the stored is refused
				r, _, err = armCLI(t, "arm", "--json", "--session", itoa(s1), "--hand-over-file", file(`, "reviews": {"spec": "watchman", "plan": "me"}`))
				require.ErrorIs(t, err, watchmangoal.ErrReviewsChanged)
				assert.Equal(t, "Who approves was set elsewhere. Check it, then hand over again", r.Error)
				assert.Equal(t, before, handOverWrites(t))
				args[3] = file(`, "reviews": {"plan": "watchman"}`)
			} else {
				chooseReviews(t, wb)
			}
			_, out, err = armCLI(t, append([]string{"arm"}, args...)...)
			require.NoError(t, err, out)
			assert.Len(t, armingRows(t), 1)

			// What Watchman already has is no new hand-over.
			if scope != "file" {
				forgetReview(t, wb, "%")
				_, out, err = armCLI(t, append([]string{"arm"}, args...)...)
				require.NoError(t, err, out)
				assert.Len(t, armingRows(t), 1)
			}
		})
	}

	t.Run("all-running over several projects", func(t *testing.T) {
		wb, _ := watchmanFixture(t)
		var path string
		res, err := openAgentsTestMain(t, &path).Exec(`INSERT INTO projects (name, folder_path) VALUES ('second', ?)`, t.TempDir())
		require.NoError(t, err)
		second, err := res.LastInsertId()
		require.NoError(t, err)
		chosen, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
		a, _ := armSession(t, second, "claude", goalTarget(t, second), false)
		b, _ := armSession(t, second, "codex", goalTarget(t, second), false)
		forgetReview(t, second, "review%")
		before := handOverWrites(t)
		_, _, err = armCLI(t, "arm", "--all-running")
		require.ErrorIs(t, err, watchmangoal.ErrReviewsUnset)
		require.ErrorContains(t, err, "; sessions of projects without a choice: "+itoa(a)+", "+itoa(b))
		assert.Equal(t, before, handOverWrites(t), "nothing is armed, the other project's session included")
		_, out, err := armCLI(t, "arm", "--all-running", "--only", itoa(chosen))
		require.NoError(t, err, out)
		rows := armingRows(t)
		require.Len(t, rows, 1)
		assert.Equal(t, chosen, rows[0].RefID)
	})

	t.Run("a missing goal comes first", func(t *testing.T) {
		wb, _ := watchmanFixture(t)
		target := plainTarget(t, wb)
		s1, _ := armSession(t, wb, "claude", target, false)
		for _, flags := range [][]string{{"--session", itoa(s1)}, {"--target", itoa(target)}, {"--all-running"}} {
			_, _, err := armCLI(t, append([]string{"arm"}, flags...)...)
			require.ErrorIs(t, err, watchmangoal.ErrEmpty, flags)
		}
	})

	// The learning estimate runs between the check and the transaction.
	t.Run("a choice removed after the check", func(t *testing.T) {
		for _, scope := range []string{"--session", "--target", "--all-running"} {
			wb, _ := watchmanFixture(t)
			target := goalTarget(t, wb)
			s1, _ := armSession(t, wb, "claude", target, false)
			removed, git := false, watchmanGit
			watchmanGit = func(ctx context.Context, dir string, args ...string) ([]byte, error) {
				forgetReview(t, wb, "review_spec")
				removed = true
				return git(ctx, dir, args...)
			}
			flags := map[string][]string{"--session": {scope, itoa(s1)}, "--target": {scope, itoa(target)}, "--all-running": {scope}}[scope]
			_, _, err := armCLI(t, append([]string{"arm"}, flags...)...)
			require.ErrorIs(t, err, watchmangoal.ErrReviewsUnset, scope)
			assert.True(t, removed, "the check before it saw the choice")
			assert.Empty(t, armingRows(t))
			enabled, _, analytics := watchmanState(t, wb)
			assert.False(t, enabled)
			assert.False(t, analytics)
		}
	})
}

// A new arming on a project that has not chosen who merges is refused before
// anything is written, as on the phone; `arm --check` is not refused for it.
func TestWatchmanArm_NoHandOverBeforeWhoMerges(t *testing.T) {
	const unset = "Choose who merges first"
	itoa := func(id int64) string { return strconv.FormatInt(id, 10) }
	for _, scope := range []string{"file", "session", "target", "all-running"} {
		t.Run(scope, func(t *testing.T) {
			wb, _ := watchmanFixture(t)
			nudges := countArmingNudges(t)
			target := goalTarget(t, wb)
			s1, _ := armSession(t, wb, "claude", target, false)
			forgetReview(t, wb, "auto_merge")
			file := func(merge string) string {
				return instructionFile(t, `{"target_id": `+itoa(target)+`, "goal": "ship it", "criteria": ["a"], "revision": 1`+merge+`}`)
			}
			flags := map[string][]string{"session": {"--session", itoa(s1)}, "target": {"--target", itoa(target)}, "all-running": {"--all-running"}}[scope]
			args := append([]string{"--instructions-file", instructionFile(t, "be careful")}, flags...)
			want := unset
			switch scope {
			case "file":
				flags = []string{"--session", itoa(s1)}
				args = []string{"--session", itoa(s1), "--hand-over-file", file("")}
			case "all-running":
				want += "; sessions of projects without a choice: " + itoa(s1)
			}
			before := handOverWrites(t)
			r, out, err := armCLI(t, append([]string{"arm", "--json"}, args...)...)
			require.ErrorIs(t, err, watchmangoal.ErrAutoMergeUnset, out)
			assert.Equal(t, want, r.Error)
			r, out, err = armCLI(t, append([]string{"arm", "--check", "--json"}, flags...)...)
			require.NoError(t, err, out)
			assert.True(t, r.OK)
			assert.Equal(t, before, handOverWrites(t), "neither writes anything")
			assert.Zero(t, *nudges)

			if scope == "file" { // the file brings the choice
				args[3] = file(`, "auto_merge": "off"`)
			} else {
				chooseMerge(t, wb)
			}
			_, out, err = armCLI(t, append([]string{"arm"}, args...)...)
			require.NoError(t, err, out)
			assert.Len(t, armingRows(t), 1)
		})
	}

	t.Run("both missing: who merges first", func(t *testing.T) {
		wb, _ := watchmanFixture(t)
		target := goalTarget(t, wb)
		s1, _ := armSession(t, wb, "claude", target, false)
		forgetReview(t, wb, "%")
		for _, flags := range [][]string{{"--session", itoa(s1)}, {"--target", itoa(target)}, {"--all-running"}} {
			_, _, err := armCLI(t, append([]string{"arm"}, flags...)...)
			require.ErrorIs(t, err, watchmangoal.ErrAutoMergeUnset, flags)
		}
		assert.Empty(t, armingRows(t))
	})

	// The learning estimate runs between the check and the transaction.
	t.Run("the choice removed after the check", func(t *testing.T) {
		for _, scope := range []string{"--session", "--target", "--all-running"} {
			wb, _ := watchmanFixture(t)
			target := goalTarget(t, wb)
			s1, _ := armSession(t, wb, "claude", target, false)
			removed, git := false, watchmanGit
			watchmanGit = func(ctx context.Context, dir string, args ...string) ([]byte, error) {
				forgetReview(t, wb, "auto_merge")
				removed = true
				return git(ctx, dir, args...)
			}
			flags := map[string][]string{"--session": {scope, itoa(s1)}, "--target": {scope, itoa(target)}, "--all-running": {scope}}[scope]
			_, _, err := armCLI(t, append([]string{"arm"}, flags...)...)
			watchmanGit = git
			require.ErrorIs(t, err, watchmangoal.ErrAutoMergeUnset, scope)
			assert.True(t, removed, "the check before it saw the choice")
			assert.Empty(t, armingRows(t))
		}
	})
}
