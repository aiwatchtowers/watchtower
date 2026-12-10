package cmd

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/watchmangoal"
)

func goalCLI(t *testing.T, args ...string) (watchmanGoalJSON, string, error) {
	t.Helper()
	_, out, err := armCLI(t, append([]string{"goal"}, args...)...)
	var r watchmanGoalJSON
	if out != "" && json.Valid([]byte(out)) {
		require.NoError(t, json.Unmarshal([]byte(out), &r))
	}
	return r, out, err
}

func countIn(t *testing.T, query string) int {
	t.Helper()
	var path string
	var n int
	require.NoError(t, openAgentsTestMain(t, &path).QueryRow(query).Scan(&n))
	return n
}

// An arm without a goal writes nothing, the first-time turn-on included; a
// --check stays open and says there is none.
func TestWatchmanArm_RefusedWithoutGoal(t *testing.T) {
	wb, _ := watchmanFixture(t)
	nudges, wakes := countArmingNudges(t), countLearnerWakes(t)
	target := plainTarget(t, wb)
	loose, _ := armSession(t, wb, "claude", nil, false)
	bound, _ := armSession(t, wb, "claude", target, false)
	for _, args := range [][]string{
		{"--session", strconv.FormatInt(loose, 10)},
		{"--session", strconv.FormatInt(bound, 10)},
		{"--target", strconv.FormatInt(target, 10)},
	} {
		r, out, err := armCLI(t, append([]string{"arm", "--json"}, args...)...)
		require.ErrorIs(t, err, watchmangoal.ErrEmpty, args)
		assert.Equal(t, "Hand over needs a goal and a criterion", r.Error, out)
		r, out, err = armCLI(t, append([]string{"arm", "--check", "--json"}, args...)...)
		require.NoError(t, err, out)
		assert.True(t, r.OK)
		assert.Nil(t, r.Goal)
	}

	// --all-running arms all or none, and names the sessions without a goal.
	ready, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
	_, _, err := armCLI(t, "arm", "--all-running")
	require.ErrorIs(t, err, watchmangoal.ErrEmpty)
	assert.Contains(t, err.Error(), strconv.FormatInt(loose, 10)+", "+strconv.FormatInt(bound, 10))
	assert.Empty(t, armingRows(t))
	enabled, _, analytics := watchmanState(t, wb)
	assert.False(t, enabled)
	assert.False(t, analytics)
	assert.Zero(t, *nudges)
	assert.Zero(t, *wakes)

	// The confirmed set has a goal each: it is armed.
	_, out, err := armCLI(t, "arm", "--all-running", "--only", strconv.FormatInt(ready, 10))
	require.NoError(t, err, out)
	assert.Len(t, armingRows(t), 1)
	r, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(ready, 10), "--check", "--json")
	require.NoError(t, err, out)
	require.NotNil(t, r.Goal)
	assert.Equal(t, "ship acme", r.Goal.Goal)
}

func TestWatchmanArm_HandOverFile(t *testing.T) {
	wb, _ := watchmanFixture(t)
	nudges, wakes := countArmingNudges(t), countLearnerWakes(t)
	s1, folder := gitRepoSession(t, wb)
	var path string
	d := openAgentsTestMain(t, &path)
	_, err := d.Exec(`UPDATE terminal_sessions SET target_id = NULL WHERE id = ?`, s1)
	require.NoError(t, err)
	id := strconv.FormatInt(s1, 10)
	targets := countIn(t, `SELECT COUNT(*) FROM targets`)

	// Refused before anything is written, the first-time turn-on included.
	for file, want := range map[string]string{
		`{"goal": " ", "criteria": ["a"], "revision": 0}`:                                  "Hand over needs a goal and a criterion",
		`{"goal": "ship it", "criteria": ["a", "a"], "revision": 0}`:                       "Criterion repeats: a",
		`{"goal": "ship it", "criteria": ["a"], "revision": 3}`:                            "Changed elsewhere — reload",
		`{"goal": "ship it", "criteria": ["a"], "auto_merge": "acme"}`:                     "auto_merge",
		`{"goal": "ship it", "criteria": ["a"], "instruction": "cut\u0000", "revision":0}`: "NUL",
		`{"goal": "ship it", "done_when": ["a"]}`:                                          "done_when",
		`not json`: "hand-over file",
	} {
		r, out, err := armCLI(t, "arm", "--session", id, "--json", "--hand-over-file", instructionFile(t, file))
		require.Error(t, err, file)
		assert.Contains(t, r.Error, want, out)
	}
	enabled, _, analytics := watchmanState(t, wb)
	assert.False(t, enabled)
	assert.False(t, analytics)
	assert.Empty(t, armingRows(t))
	assert.Equal(t, targets, countIn(t, `SELECT COUNT(*) FROM targets`))
	assert.Zero(t, *nudges)

	rootCmd.SetIn(strings.NewReader(`{"goal": "ship it", "criteria": ["a", "b"], "instruction": "keep it small", "auto_merge": "umbrella", "revision": 0}`))
	t.Cleanup(func() { rootCmd.SetIn(nil) })
	r, out, err := armCLI(t, "arm", "--session", id, "--json", "--hand-over-file", "-")
	require.NoError(t, err, out)
	assert.True(t, r.OK)
	assert.True(t, r.FirstTime)
	assert.True(t, r.AnalyticsTurnedOn)
	assert.True(t, r.LearningStarted)
	assert.Equal(t, 1, *nudges)
	assert.Equal(t, 1, *wakes)
	require.NotNil(t, r.Goal)
	assert.Equal(t, "ship it", r.Goal.Goal)
	assert.Len(t, r.Goal.Criteria, 2)
	assert.Equal(t, []int64{s1}, r.Sessions)
	require.Len(t, r.Armed, 1)
	assert.Equal(t, "keep it small", storedInstruction(t, "session", s1))
	assert.Equal(t, testHooksDir(t), worktreeHooksPath(t, folder))
	assert.Equal(t, 1, countIn(t, `SELECT COUNT(*) FROM watchman_project_settings WHERE key = 'auto_merge' AND value = 'umbrella'`))
	var bound int64
	require.NoError(t, d.QueryRow(`SELECT target_id FROM terminal_sessions WHERE id = ?`, s1).Scan(&bound))
	assert.Equal(t, r.Goal.TargetID, bound)

	// The flags it does not go with.
	file := instructionFile(t, `{"goal": "ship it", "criteria": ["a"]}`)
	for _, args := range [][]string{
		{"--target", "1"}, {"--all-running"}, {"--session", id, "--check"},
		{"--session", id, "--instructions-file", file}, {"--session", id, "--undo-take-back"},
	} {
		_, _, err := armCLI(t, append([]string{"arm", "--hand-over-file", file}, args...)...)
		assert.ErrorContains(t, err, "goes with --session N alone", args)
	}
	t.Setenv(agentEnvMarkers[0], "1")
	_, _, err = armCLI(t, "arm", "--session", id, "--hand-over-file", file)
	require.ErrorContains(t, err, agentEnvMarkers[0])
}

func TestWatchmanArm_UndoTakeBack(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, folder := gitRepoSession(t, wb)
	id := strconv.FormatInt(s1, 10)
	_, _, err := armCLI(t, "arm", "--undo-take-back", "--session", id)
	require.ErrorIs(t, err, watchmangoal.ErrTooLateToUndo)

	_, out, err := armCLI(t, "arm", "--session", id)
	require.NoError(t, err, out)
	_, out, err = armCLI(t, "disarm", "--session", id)
	require.NoError(t, err, out)
	require.Empty(t, worktreeHooksPath(t, folder))

	nudges := countArmingNudges(t)
	t.Setenv(agentEnvMarkers[0], "1")
	_, _, err = armCLI(t, "arm", "--undo-take-back", "--session", id)
	require.ErrorContains(t, err, agentEnvMarkers[0])
	t.Setenv(agentEnvMarkers[0], "")
	_, _, err = armCLI(t, "arm", "--undo-take-back", "--all-running")
	require.ErrorContains(t, err, "goes with --session N alone")
	assert.Empty(t, armingRows(t))

	r, out, err := armCLI(t, "arm", "--undo-take-back", "--session", id, "--json")
	require.NoError(t, err, out)
	assert.True(t, r.OK)
	require.Len(t, r.Armed, 1)
	assert.Equal(t, []int64{s1}, r.Sessions)
	require.NotNil(t, r.Goal)
	assert.Equal(t, testHooksDir(t), worktreeHooksPath(t, folder))
	assert.Equal(t, []int64{s1}, readTestSidecar(t).Sessions)
	assert.Equal(t, 1, *nudges)
}

func TestWatchmanDisarm_SessionStoresUndoCopy(t *testing.T) {
	wb, _ := watchmanFixture(t)
	target := goalTarget(t, wb)
	s1, _ := armSession(t, wb, "claude", target, false)
	id := strconv.FormatInt(s1, 10)
	var path string
	d := openAgentsTestMain(t, &path)
	_, err := d.Exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('session', ?, '2026-11-17T23:40:00Z', 'phone')`, s1)
	require.NoError(t, err)

	_, out, err := armCLI(t, "disarm", "--session", id)
	require.NoError(t, err, out)
	assert.Equal(t, 1, countIn(t, `SELECT COUNT(*) FROM watchman_takebacks`))
	_, out, err = armCLI(t, "arm", "--undo-take-back", "--session", id)
	require.NoError(t, err, out)
	rows := armingRows(t)
	require.Len(t, rows, 1)
	assert.Equal(t, "phone", rows[0].ArmedBy)

	// A target's Take back is a plain delete.
	_, out, err = armCLI(t, "arm", "--target", strconv.FormatInt(target, 10))
	require.NoError(t, err, out)
	_, out, err = armCLI(t, "disarm", "--target", strconv.FormatInt(target, 10))
	require.NoError(t, err, out)
	assert.Zero(t, countIn(t, `SELECT COUNT(*) FROM watchman_takebacks`))
}

func TestWatchmanGoal_GetSetJSON(t *testing.T) {
	wb, _ := watchmanFixture(t)
	target := plainTarget(t, wb)
	id := strconv.FormatInt(target, 10)

	r, out, err := goalCLI(t, "get", "--target", id, "--json")
	require.NoError(t, err, out)
	assert.Equal(t, watchmanGoalJSON{OK: true}, r, "no goal yet")

	file := instructionFile(t, `{"goal": "ship it", "criteria": ["a", "b"]}`)
	r, out, err = goalCLI(t, "set", "--target", id, "--file", file, "--json")
	require.NoError(t, err, out)
	assert.Equal(t, []string{"error", "goal", "ok"}, jsonKeys(t, out))
	require.NotNil(t, r.Goal)
	assert.Equal(t, 1, r.Goal.Revision)
	assert.Equal(t, "owner_ui", r.Goal.UpdatedBy)
	var raw struct {
		Goal struct {
			Criteria []map[string]json.RawMessage `json:"criteria"`
		} `json:"goal"`
	}
	var keys struct {
		Goal map[string]json.RawMessage `json:"goal"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &raw))
	require.NoError(t, json.Unmarshal([]byte(out), &keys))
	assert.Equal(t, []string{"criteria", "goal", "judge_due_at", "judge_failures", "judge_runs", "judged_at", "reached_at", "revision",
		"target_id", "updated_at", "updated_by"}, mapKeys(keys.Goal))
	require.Len(t, raw.Goal.Criteria, 2)
	assert.Equal(t, []string{"evidence", "id", "judged_at", "pos", "text", "verdict", "why"}, mapKeys(raw.Goal.Criteria[0]))
	assert.JSONEq(t, `[]`, string(raw.Goal.Criteria[0]["evidence"]))

	got, out, err := goalCLI(t, "get", "--target", id, "--json")
	require.NoError(t, err, out)
	assert.Equal(t, r, got)

	// Without the revision that is stored now nothing is overwritten.
	r, out, err = goalCLI(t, "set", "--target", id, "--file", file, "--json")
	require.ErrorIs(t, err, watchmangoal.ErrStale)
	assert.Equal(t, "Changed elsewhere — reload", r.Error, out)
	rootCmd.SetIn(strings.NewReader(`{"goal": "ship it all", "criteria": ["b"]}`))
	t.Cleanup(func() { rootCmd.SetIn(nil) })
	_, out, err = goalCLI(t, "set", "--target", id, "--file", "-", "--revision", "1")
	require.NoError(t, err, out)
	_, out, err = goalCLI(t, "get", "--target", id)
	require.NoError(t, err)
	assert.Contains(t, out, "ship it all")
	assert.Contains(t, out, "[open] b")

	_, _, err = goalCLI(t, "set", "--target", "999", "--file", file)
	require.Error(t, err)
	assert.False(t, errors.Is(err, watchmangoal.ErrStale))
	_, _, err = goalCLI(t, "set", "--target", id)
	require.ErrorContains(t, err, "--file")
	_, _, err = goalCLI(t, "get")
	require.ErrorContains(t, err, "--target")
}

// Reading stays open under an agent; the goal is the owner's to write.
func TestWatchmanGoalSet_RefusedUnderAgent(t *testing.T) {
	wb, _ := watchmanFixture(t)
	id := strconv.FormatInt(goalTarget(t, wb), 10)
	t.Setenv(agentEnvMarkers[0], "1")
	_, _, err := goalCLI(t, "set", "--target", id, "--revision", "1", "--file", instructionFile(t, `{"goal": "easier", "criteria": ["a"]}`))
	require.ErrorContains(t, err, agentEnvMarkers[0])
	r, out, err := goalCLI(t, "get", "--target", id, "--json")
	require.NoError(t, err, out)
	require.NotNil(t, r.Goal)
	assert.Equal(t, "ship acme", r.Goal.Goal)
}
