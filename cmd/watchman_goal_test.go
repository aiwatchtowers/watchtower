package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentfiles"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/sessionfeed"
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
	other := strconv.FormatInt(goalTarget(t, wb), 10)
	targets := countIn(t, `SELECT COUNT(*) FROM targets`)

	// Refused before anything is written, the first-time turn-on included.
	for file, want := range map[string]string{
		`{"target_id": 0, "goal": " ", "criteria": ["a"], "revision": 0}`:                                   "Hand over needs a goal and a criterion",
		`{"target_id": 0, "goal": "ship it", "criteria": ["a", "a"], "revision": 0}`:                        "Criterion repeats: a",
		`{"target_id": 0, "goal": "ship it", "criteria": ["a"], "revision": 3}`:                             "Changed elsewhere — reload",
		`{"target_id": ` + other + `, "goal": "ship it", "criteria": ["a"], "revision": 0}`:                 "Changed elsewhere — reload",
		`{"target_id": 0, "goal": "ship it", "criteria": ["a"], "auto_merge": "acme"}`:                      "auto_merge",
		`{"target_id": 0, "goal": "ship it", "criteria": ["a"], "instruction": "cut\u0000", "revision": 0}`: "NUL",
		`{"target_id": 0, "goal": "ship it", "criteria": ["a"], "only_armed": true}`:                        "This session was taken back",
		`{"target_id": 0, "goal": "ship it", "criteria": ["a"], "reviews": {"code": "me"}}`:                 `unknown document type "code"`,
		`{"target_id": 0, "goal": "ship it", "criteria": ["a"], "reviews": {"spec": "acme"}}`:               "review_spec",
		`{"target_id": 0, "goal": "ship it", "done_when": ["a"]}`:                                           "done_when",
		`{"target_id": 0, "goal": "ship it", "criteria": ["a"], "drafted_from": -1}`:                        "drafted_from -1",
		`{"goal": "ship it", "criteria": ["a"], "revision": 0}`:                                             "target_id",
		`{"target_id": 0, "goal": "ship it", "criteria": ["a"]}{"goal": "or not"}`:                          "hand-over file",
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

	rootCmd.SetIn(strings.NewReader(`{"target_id": 0, "goal": "ship it", "criteria": ["a", "b"], "instruction": "keep it small", "auto_merge": "umbrella", "revision": 0}`))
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

// disarm names its Take back and --taken-at passes the name on: a newer one
// is not undone. Without the flag the last one is.
func TestWatchmanArm_UndoNamesItsTakeBack(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, _ := gitRepoSession(t, wb)
	id := strconv.FormatInt(s1, 10)
	takeBack := func() string {
		t.Helper()
		_, out, err := armCLI(t, "arm", "--session", id)
		require.NoError(t, err, out)
		_, out, err = armCLI(t, "disarm", "--session", id, "--json")
		require.NoError(t, err, out)
		var r struct {
			TakenAt string `json:"taken_at"`
		}
		require.NoError(t, json.Unmarshal([]byte(out), &r))
		require.NotEmpty(t, r.TakenAt)
		return r.TakenAt
	}
	first, second := takeBack(), takeBack()
	for _, args := range [][]string{{"--undo-take-back", "--taken-at", "yesterday"}, {"--undo-take-back", "--taken-at", ""},
		{"--undo-take-back", "--taken-at", "0001-01-01T00:00:00Z"}, {"--taken-at", second}} {
		_, _, err := armCLI(t, append([]string{"arm", "--session", id}, args...)...)
		require.ErrorContains(t, err, "--taken-at", args)
	}
	_, _, err := armCLI(t, "arm", "--undo-take-back", "--session", id, "--taken-at", first)
	require.ErrorIs(t, err, watchmangoal.ErrStale)
	assert.Empty(t, armingRows(t))
	_, out, err := armCLI(t, "arm", "--undo-take-back", "--session", id, "--taken-at", second)
	require.NoError(t, err, out)
	assert.Len(t, armingRows(t), 1)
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
	assert.Equal(t, []string{"evidence", "id", "judged_at", "pos", "text", "uncheckable", "verdict", "why"}, mapKeys(raw.Goal.Criteria[0]))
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

	two := instructionFile(t, `{"goal": "ship it", "criteria": ["a"]} {"goal": "or not", "criteria": ["a"]}`)
	_, _, err = goalCLI(t, "set", "--target", id, "--file", two, "--revision", "2")
	require.ErrorContains(t, err, "goal file")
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

// The session is on another target than the sheet was opened on, with the
// same revision: refused before the first-time turn-on.
func TestWatchmanArm_HandOverFileReboundSession(t *testing.T) {
	wb, _ := watchmanFixture(t)
	seen, now := goalTarget(t, wb), goalTarget(t, wb)
	s1, _ := armSession(t, wb, "claude", now, false)
	file := instructionFile(t, `{"target_id": `+strconv.FormatInt(seen, 10)+`, "goal": "ship it", "criteria": ["a"], "revision": 1}`)
	_, _, err := armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10), "--hand-over-file", file)
	require.ErrorIs(t, err, watchmangoal.ErrStale)
	enabled, _, _ := watchmanState(t, wb)
	assert.False(t, enabled)
	assert.Equal(t, 2, countIn(t, `SELECT COUNT(*) FROM watchman_goals WHERE goal = 'ship acme' AND revision = 1`))
}

// Once a session is handed over again, or everything is taken back, an
// older Take back cannot be undone.
func TestWatchmanArm_DropsUndoCopy(t *testing.T) {
	for _, route := range []string{"--session", "--target", "--all-running", "none"} {
		t.Run(route, func(t *testing.T) {
			wb, _ := watchmanFixture(t)
			target := goalTarget(t, wb)
			s1, _ := armSession(t, wb, "claude", target, false)
			id := strconv.FormatInt(s1, 10)
			run := func(args ...string) {
				t.Helper()
				_, out, err := armCLI(t, args...)
				require.NoError(t, err, out)
			}
			run("arm", "--session", id)
			run("disarm", "--session", id)
			require.Equal(t, 1, countIn(t, `SELECT COUNT(*) FROM watchman_takebacks`))
			switch route {
			case "--session":
				run("arm", "--session", id)
			case "--target":
				run("arm", "--target", strconv.FormatInt(target, 10))
			case "--all-running":
				run("arm", "--all-running")
			}
			if route != "none" {
				assert.Zero(t, countIn(t, `SELECT COUNT(*) FROM watchman_takebacks`), "the arm drops it")
			}
			run("disarm", "--all")
			_, _, err := armCLI(t, "arm", "--undo-take-back", "--session", id)
			require.ErrorIs(t, err, watchmangoal.ErrTooLateToUndo)
			assert.Empty(t, armingRows(t))
		})
	}
}

// A session that loses its goal between the check and the write refuses the
// whole batch, the first-time turn-on included. The trigger moves it at the
// turn-on, the transaction's first write: the check before it saw the goal,
// and the rollback gave it back, so only the one inside can have refused.
func TestWatchmanArm_GoalRecheckedInTransaction(t *testing.T) {
	for _, to := range []string{"goalless target", "no target"} {
		for _, all := range []bool{false, true} {
			t.Run(to+" all="+strconv.FormatBool(all), func(t *testing.T) {
				wb, _ := watchmanFixture(t)
				moved, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
				_, _ = armSession(t, wb, "claude", goalTarget(t, wb), false)
				id, value := strconv.FormatInt(moved, 10), "NULL"
				if to == "goalless target" {
					value = strconv.FormatInt(plainTarget(t, wb), 10)
				}
				var path string
				_, err := openAgentsTestMain(t, &path).Exec(`CREATE TRIGGER rebind AFTER INSERT ON watchman_workbenches BEGIN
					UPDATE terminal_sessions SET target_id = ` + value + ` WHERE id = ` + id + `; END`)
				require.NoError(t, err)
				args := []string{"arm", "--instructions-file", instructionFile(t, "be careful"), "--session", id}
				if all {
					args = append(args[:3], "--all-running")
				}
				_, _, err = armCLI(t, args...)
				require.ErrorIs(t, err, watchmangoal.ErrEmpty)
				enabled, _, analytics := watchmanState(t, wb)
				assert.False(t, enabled, "a refused arm leaves Watchman off")
				assert.False(t, analytics, "a refused arm leaves Agent analytics off")
				assert.Equal(t, 1, countIn(t, `SELECT COUNT(*) FROM terminal_sessions WHERE id = `+id+`
					AND target_id IN (SELECT target_id FROM watchman_goals)`), "the goal was there before the transaction")
				assert.Empty(t, armingRows(t))
				assert.Zero(t, countIn(t, `SELECT COUNT(*) FROM watchman_instructions`))
			})
		}
	}
}

// The arming rows cannot be read back: disarm says so, not "nothing".
func TestWatchmanDisarm_UnknownRest(t *testing.T) {
	wb, _ := watchmanFixture(t)
	target := goalTarget(t, wb)
	s1, _ := armSession(t, wb, "claude", target, false)
	id := strconv.FormatInt(s1, 10)
	_, out, err := armCLI(t, "arm", "--session", id)
	require.NoError(t, err, out)
	var path string
	d := openAgentsTestMain(t, &path)
	_, err = d.Exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('target', ?, 'garbage', 'cli')`, target)
	require.NoError(t, err)

	_, out, err = armCLI(t, "disarm", "--session", id)
	require.NoError(t, err, out)
	assert.NotContains(t, out, "nothing now")
	assert.Contains(t, out, "Taken back. What Watchman still has could not be read.")

	_, out, err = armCLI(t, "arm", "--undo-take-back", "--session", id)
	require.NoError(t, err, out)
	assert.Contains(t, out, "Handed to Watchman. The list of what it has could not be read.")
	_, out, err = armCLI(t, "disarm", "--session", id, "--json")
	require.NoError(t, err, out)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(out), &raw), out)
	assert.Equal(t, "null", string(raw["armed"]))
	assert.Equal(t, "true", string(raw["ok"]))
}

// A session still armed in a repository the guard cannot be installed in.
func TestWatchmanDisarm_PrintsHooksWarning(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
	s2, folder := gitRepoSession(t, wb)
	gitOut, err := exec.Command("git", "-C", folder, "config", "core.worktree", folder).CombinedOutput()
	require.NoError(t, err, string(gitOut))
	for _, s := range []int64{s1, s2} {
		_, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s, 10))
		require.NoError(t, err, out)
	}
	_, out, err := armCLI(t, "disarm", "--session", strconv.FormatInt(s1, 10))
	require.NoError(t, err, out)
	assert.Contains(t, out, "Watchman still has: session "+strconv.FormatInt(s2, 10))
	assert.Contains(t, out, "cannot be installed in ")
}

type draftCLIGen struct {
	reply string
	err   error
	calls int
	user  string
}

func (g *draftCLIGen) Generate(_ context.Context, _, user, _ string) (string, *digest.Usage, string, error) {
	g.calls++
	g.user = user
	return g.reply, &digest.Usage{}, "", g.err
}

// draftCLI runs `watchman goal draft` with gen as the model.
func draftCLI(t *testing.T, gen *draftCLIGen, args ...string) (string, error) {
	t.Helper()
	prev := watchmanGeneratorFactory
	watchmanGeneratorFactory = func(*config.Config) digest.Generator { return gen }
	reset := func() {
		watchmanGoalDraftFlagTarget, watchmanGoalDraftFlagSession, watchmanGoalDraftFlagJSON = 0, 0, false
	}
	t.Cleanup(func() { watchmanGeneratorFactory = prev; reset() })
	out, err := runWatchman(t, append([]string{"goal", "draft"}, args...)...)
	reset()
	return out, err
}

func TestWatchmanGoalDraft_JSON(t *testing.T) {
	wb, _ := watchmanFixture(t)
	target := plainTarget(t, wb)
	id := strconv.FormatInt(target, 10)
	gen := &draftCLIGen{reply: `{"goal": "Ship acme", "criteria": ["it builds", "it builds", "tests pass"]}`}

	out, err := draftCLI(t, gen, "--target", id, "--json")
	require.NoError(t, err, out)
	assert.Equal(t, []string{"criteria", "goal"}, jsonKeys(t, out))
	var got watchmanGoalDraftJSON
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	assert.Equal(t, watchmanGoalDraftJSON{Goal: "Ship acme", Criteria: []string{"it builds", "tests pass"}}, got)
	assert.Zero(t, countIn(t, `SELECT (SELECT COUNT(*) FROM watchman_goals) + (SELECT COUNT(*) FROM watchman_criteria)`), "a draft writes nothing")

	// A session without a target drafts from its title and first prompt, read
	// from its transcript; with no transcript yet, from the title alone.
	home := draftFeedHome(t)
	loose, folder := draftFeedSession(t, wb, "claude")
	out, err = draftCLI(t, gen, "--session", strconv.FormatInt(loose, 10), "--json")
	require.NoError(t, err, out)
	assert.Contains(t, gen.user, "Fix redirect")
	assert.NotContains(t, gen.user, "login redirect")

	sub := filepath.Join(home, "projects", agentfiles.Slug(folder))
	require.NoError(t, os.MkdirAll(sub, 0o700))
	two := terminalOwnerLine + "\n" + `{"type":"user","message":{"role":"user","content":"second turn about billing"}}` + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(sub, terminalTestSessionUUID+".jsonl"), []byte(two), 0o600))
	out, err = draftCLI(t, gen, "--session", strconv.FormatInt(loose, 10), "--json")
	require.NoError(t, err, out)
	assert.Contains(t, gen.user, "Fix redirect")
	src := draftSent(t, gen)
	assert.Equal(t, "fix the login redirect", src["intent"]) // only the first owner turn
	assert.Equal(t, "- fix the login redirect\n- second turn about billing", src["owner_prompts"])
}

// draftSent is the JSON object the model was sent.
func draftSent(t *testing.T, gen *draftCLIGen) map[string]string {
	t.Helper()
	_, body, _ := strings.Cut(gen.user, "<data>\n")
	body, _, _ = strings.Cut(body, "\n</data>")
	var src map[string]string
	require.NoError(t, json.Unmarshal([]byte(body), &src), gen.user)
	return src
}

// draftConversation writes one transcript of the session id in folder; the
// second and later ones are given their ledger row, seen at seenAt.
func draftConversation(t *testing.T, home, folder string, id int64, conv, seenAt string, lines ...string) {
	t.Helper()
	dir := filepath.Join(home, "projects", agentfiles.Slug(folder))
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, conv+".jsonl"), []byte(strings.Join(lines, "")), 0o600))
	if seenAt != "" {
		_, err := openAgentsTestMain(t, new(string)).Exec(`INSERT INTO terminal_session_agent_sessions (terminal_session_id, agent_session_id, first_seen_at) VALUES (?, ?, ?)`, id, conv, seenAt)
		require.NoError(t, err)
	}
}

// draftLine is a transcript record of the owner ("user") or the agent
// ("assistant") at minute min; each agent message has its own id.
func draftLine(role, text string, minute int) string {
	msg := map[string]any{"role": role, "content": text}
	if role == "assistant" {
		msg["id"] = "msg-" + text
		msg["content"] = []map[string]any{{"type": "text", "text": text}}
	}
	b, _ := json.Marshal(map[string]any{"type": role, "uuid": "u-" + text, "message": msg,
		"timestamp": time.Date(2026, 1, 1, 10, minute, 0, 0, time.UTC).Format(time.RFC3339)})
	return string(b) + "\n"
}

const draftSecondConv = "22222222-2222-4222-8222-222222222222"

// The newest five prompts and the agent's last words are read over all the
// tab's conversations by the time they were said: here the first one was
// resumed after the second.
func TestWatchmanGoalDraft_PromptsAndReportAcrossConversations(t *testing.T) {
	wb, _ := watchmanFixture(t)
	home := draftFeedHome(t)
	id, folder := draftFeedSession(t, wb, "claude")
	draftConversation(t, home, folder, id, terminalTestSessionUUID, "",
		draftLine("user", "p1", 1), draftLine("user", "p2", 2), draftLine("assistant", "the reader is done", 3),
		draftLine("user", "p5", 7), draftLine("assistant", "the export is done", 8), draftLine("user", "p6", 9))
	draftConversation(t, home, folder, id, draftSecondConv, "2099-01-01T00:00:00Z",
		draftLine("user", "p3", 4), draftLine("user", "/model", 5), draftLine("user", "p4", 5), draftLine("assistant", "the docs are done", 6))

	gen := &draftCLIGen{reply: `{"goal": "g", "criteria": ["c"]}`}
	out, err := draftCLI(t, gen, "--session", strconv.FormatInt(id, 10), "--json")
	require.NoError(t, err, out)
	src := draftSent(t, gen)
	assert.Equal(t, "p1", src["intent"])
	assert.Equal(t, "- p2\n- p3\n- p4\n- p5\n- p6", src["owner_prompts"])
	assert.Equal(t, "the export is done", src["last_report"])
	assert.Equal(t, 1, gen.calls)
}

// --session with --target: the target gives the text, the session its blocks.
func TestWatchmanGoalDraft_TargetAndSession(t *testing.T) {
	wb, _ := watchmanFixture(t)
	home := draftFeedHome(t)
	id, folder := draftFeedSession(t, wb, "claude")
	draftConversation(t, home, folder, id, terminalTestSessionUUID, "", draftLine("user", "add a flag", 1), draftLine("assistant", "the flag is in", 2))
	gen := &draftCLIGen{reply: `{"goal": "g", "criteria": ["c"]}`}
	out, err := draftCLI(t, gen, "--session", strconv.FormatInt(id, 10), "--target", strconv.FormatInt(plainTarget(t, wb), 10), "--json")
	require.NoError(t, err, out)
	src := draftSent(t, gen)
	assert.Equal(t, "acme", src["text"])
	assert.Equal(t, "- add a flag", src["owner_prompts"])
	assert.Equal(t, "the flag is in", src["last_report"])
}

// draftTimeline is the texts of a draft's timeline over the given
// conversations; an entry at minute 0 has no time.
func draftTimeline(t *testing.T, convs ...[]sessionfeed.Entry) string {
	t.Helper()
	r := &draftReader{loaded: true, sess: &db.TerminalSession{}}
	for _, entries := range convs {
		r.convs = append(r.convs, draftConv{read: true, entries: entries})
	}
	all, err := r.timeline(context.Background(), 1)
	require.NoError(t, err)
	var out []string
	for _, e := range all {
		out = append(out, e.Text)
	}
	return strings.Join(out, " ")
}

func draftEntry(text string, minute int) sessionfeed.Entry {
	e := sessionfeed.Entry{Kind: sessionfeed.KindOwner, Text: text}
	if minute > 0 {
		e.At = time.Date(2026, 1, 1, 10, minute, 0, 0, time.UTC)
	}
	return e
}

// An entry without a time stays beside its own transcript's neighbours; a
// transcript without any keeps its ledger place among the others.
func TestWatchmanGoalDraft_TimelineWithoutTimes(t *testing.T) {
	type conv = []sessionfeed.Entry
	e := draftEntry
	assert.Equal(t, "b0 b1 b2 a1 a9", draftTimeline(t, conv{e("a1", 5), e("a9", 9)}, conv{e("b0", 0), e("b1", 2), e("b2", 0)}),
		"a leading entry takes the next time of its own transcript")
	assert.Equal(t, "a1 n1 n2 b1 a9", draftTimeline(t, conv{e("a1", 1), e("a9", 9)}, conv{e("n1", 0), e("n2", 0)}, conv{e("b1", 4)}),
		"between the conversations around it")
	assert.Equal(t, "n1 a1", draftTimeline(t, conv{e("n1", 0)}, conv{e("a1", 1)}), "first of all")
	assert.Equal(t, "b1 a9 n1 n2", draftTimeline(t, conv{e("a9", 9)}, conv{e("b1", 4)}, conv{e("n1", 0)}, conv{e("n2", 0)}), "last of all")
	assert.Equal(t, "n1 n2", draftTimeline(t, conv{e("n1", 0)}, conv{e("n2", 0)}), "no time anywhere")
}

// One draft reads each conversation once: the first prompt, the last prompts
// and the last report come from one snapshot.
func TestWatchmanGoalDraft_ReadsEachConversationOnce(t *testing.T) {
	wb, _ := watchmanFixture(t)
	home := draftFeedHome(t)
	id, folder := draftFeedSession(t, wb, "claude")
	draftConversation(t, home, folder, id, terminalTestSessionUUID, "", draftLine("user", "p1", 1), draftLine("assistant", "r1", 2))
	draftConversation(t, home, folder, id, draftSecondConv, "2099-01-01T00:00:00Z", draftLine("user", "p2", 3))
	reads := map[string]int{}
	old := draftFeedBuild
	t.Cleanup(func() { draftFeedBuild = old })
	draftFeedBuild = func(ctx context.Context, convs []sessionfeed.Conversation, after *sessionfeed.Cursor, asks sessionfeed.AskLookup) (*sessionfeed.Feed, error) {
		for _, c := range convs {
			reads[c.AgentSessionID]++
		}
		return old(ctx, convs, after, asks)
	}
	out, err := draftCLI(t, &draftCLIGen{reply: `{"goal": "g", "criteria": ["c"]}`}, "--session", strconv.FormatInt(id, 10), "--json")
	require.NoError(t, err, out)
	assert.Equal(t, map[string]int{terminalTestSessionUUID: 1, draftSecondConv: 1}, reads)
}

// draftFeedSession is a session without a target, titled "Fix redirect", whose
// transcript is read through the session's ledger (a trigger fills it from
// agent_session_id): the real feed seam.
func draftFeedSession(t *testing.T, wb int64, kind string) (id int64, folder string) {
	t.Helper()
	id, folder = armSession(t, wb, kind, nil, false)
	_, err := openAgentsTestMain(t, new(string)).Exec(`UPDATE terminal_sessions SET title = 'Fix redirect', agent_session_id = ? WHERE id = ?`, terminalTestSessionUUID, id)
	require.NoError(t, err)
	return id, folder
}

func draftFeedHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	prevC, prevX := agentsClaudeDir, terminalCodexHome
	agentsClaudeDir = func() string { return home }
	terminalCodexHome = func() string { return home }
	t.Cleanup(func() { agentsClaudeDir, terminalCodexHome = prevC, prevX })
	return home
}

// Codex: Watchtower's own brief comes first; the owner's prompt is the one drafted from.
func TestWatchmanGoalDraft_CodexSkipsTheBrief(t *testing.T) {
	wb, _ := watchmanFixture(t)
	home := draftFeedHome(t)
	id, _ := draftFeedSession(t, wb, "codex")
	dir := filepath.Join(home, "sessions", "2026", "12", "01")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	src, err := os.ReadFile("../internal/sessionfeed/testdata/codex/mixed.jsonl")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "rollout-2026-12-01T10-00-00-"+terminalTestSessionUUID+".jsonl"), src, 0o600))
	gen := &draftCLIGen{reply: `{"goal": "g", "criteria": ["c"]}`}
	out, err := draftCLI(t, gen, "--session", strconv.FormatInt(id, 10), "--json")
	require.NoError(t, err, out)
	assert.Contains(t, gen.user, "please add a flag")
	assert.NotContains(t, gen.user, "brief: start here")
}

// Claude: a first prompt that is a paste still is the first prompt.
func TestWatchmanGoalDraft_ClaudePastedFirstPrompt(t *testing.T) {
	wb, _ := watchmanFixture(t)
	home := draftFeedHome(t)
	id, folder := draftFeedSession(t, wb, "claude")
	dir := filepath.Join(home, "projects", agentfiles.Slug(folder))
	require.NoError(t, os.MkdirAll(dir, 0o700))
	paste := `{"type":"user","message":{"role":"user","content":"<pasted_content id=\"p1\">\nlogin fails on redirect\n</pasted_content id=\"p1\">"}}` + "\n" +
		`{"type":"user","message":{"role":"user","content":"second turn about billing"}}` + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, terminalTestSessionUUID+".jsonl"), []byte(paste), 0o600))
	gen := &draftCLIGen{reply: `{"goal": "g", "criteria": ["c"]}`}
	out, err := draftCLI(t, gen, "--session", strconv.FormatInt(id, 10), "--json")
	require.NoError(t, err, out)
	assert.Contains(t, draftSent(t, gen)["intent"], "login fails on redirect")
	assert.NotContains(t, draftSent(t, gen)["intent"], "billing")
}

func claudeLine(text string) string {
	b, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
	return string(b) + "\n"
}

// draftClaudeTranscript writes a Claude transcript of lines for the session's
// agent session id and returns the draft's model input.
func draftSourceFrom(t *testing.T, lines ...string) (string, error) {
	t.Helper()
	wb, _ := watchmanFixture(t)
	home := draftFeedHome(t)
	id, folder := draftFeedSession(t, wb, "claude")
	dir := filepath.Join(home, "projects", agentfiles.Slug(folder))
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, terminalTestSessionUUID+".jsonl"), []byte(strings.Join(lines, "")), 0o600))
	gen := &draftCLIGen{reply: `{"goal": "g", "criteria": ["c"]}`}
	_, err := draftCLI(t, gen, "--session", strconv.FormatInt(id, 10), "--json")
	return gen.user, err
}

// The owner's "!" shell records and bare slash commands are not prompts.
func TestWatchmanGoalDraft_SkipsShellRecordsAndBareSlashCommands(t *testing.T) {
	user, err := draftSourceFrom(t,
		claudeLine("<bash-input>ls secrets</bash-input>"),
		claudeLine("<bash-stdout>topsecret.txt</bash-stdout><bash-stderr></bash-stderr>"),
		claudeLine("/model"),
		claudeLine("fix the login redirect"))
	require.NoError(t, err)
	assert.Contains(t, user, "fix the login redirect")
	assert.NotContains(t, user, "topsecret")
	assert.NotContains(t, user, "bash-")
	assert.NotContains(t, user, "/model")

	user, err = draftSourceFrom(t, claudeLine("/review the redirect"), claudeLine("later"))
	require.NoError(t, err)
	assert.Contains(t, user, "/review the redirect") // a command with arguments is a prompt

	user, err = draftSourceFrom(t, claudeLine("/tmp/acme/app.log is full"))
	require.NoError(t, err)
	assert.Contains(t, user, "/tmp/acme/app.log is full") // a path is a prompt

	user, err = draftSourceFrom(t, claudeLine("<bash-input>ls</bash-input>"), claudeLine("<bash-stdout>x</bash-stdout>"))
	require.NoError(t, err)
	assert.Contains(t, user, "Fix redirect") // only shell records: the title alone
	assert.NotContains(t, user, "bash-")
}

// Conversations are read oldest first, and reading stops at the first prompt.
func TestWatchmanGoalDraft_FirstConversationWinsEvenIfALaterOneFails(t *testing.T) {
	wb, _ := watchmanFixture(t)
	home := draftFeedHome(t)
	id, folder := draftFeedSession(t, wb, "claude")
	dir := filepath.Join(home, "projects", agentfiles.Slug(folder))
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, terminalTestSessionUUID+".jsonl"), []byte(claudeLine("first conversation prompt")), 0o600))
	const second = "22222222-2222-4222-8222-222222222222"
	_, err := openAgentsTestMain(t, new(string)).Exec(`INSERT INTO terminal_session_agent_sessions (terminal_session_id, agent_session_id, first_seen_at) VALUES (?, ?, '2099-01-01T00:00:00Z')`, id, second)
	require.NoError(t, err)
	bad := filepath.Join(dir, second+".jsonl")
	require.NoError(t, os.WriteFile(bad, []byte(claudeLine("second conversation prompt")), 0o000))
	t.Cleanup(func() { _ = os.Chmod(bad, 0o600) })
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	gen := &draftCLIGen{reply: `{"goal": "g", "criteria": ["c"]}`}
	out, err := draftCLI(t, gen, "--session", strconv.FormatInt(id, 10), "--json")
	require.NoError(t, err, out)
	assert.Contains(t, gen.user, "first conversation prompt")
	assert.NotContains(t, gen.user, "second conversation")
	assert.Contains(t, logged.String(), "one conversation left out (permission)")
	assert.NotContains(t, logged.String(), second, "the class of the error only")
}

// A transcript that cannot be read for another reason: with a title the draft
// goes on from it (warning on stderr, no content); with a blank title it fails.
func TestWatchmanGoalDraft_TranscriptReadFails(t *testing.T) {
	wb, _ := watchmanFixture(t)
	home := draftFeedHome(t)
	loose, folder := draftFeedSession(t, wb, "claude")
	sql := func(q string, a ...any) {
		_, err := openAgentsTestMain(t, new(string)).Exec(q, a...)
		require.NoError(t, err)
	}
	// The transcript is found but cannot be opened.
	dir := filepath.Join(home, "projects", agentfiles.Slug(folder))
	require.NoError(t, os.MkdirAll(dir, 0o700))
	file := filepath.Join(dir, terminalTestSessionUUID+".jsonl")
	require.NoError(t, os.WriteFile(file, []byte(terminalOwnerLine), 0o000))
	t.Cleanup(func() { _ = os.Chmod(file, 0o600) })
	id := strconv.FormatInt(loose, 10)
	gen := &draftCLIGen{reply: `{"goal": "g", "criteria": ["c"]}`}

	var stderr bytes.Buffer
	prevErr := watchmanDraftWarn
	watchmanDraftWarn = &stderr
	t.Cleanup(func() { watchmanDraftWarn = prevErr })
	out, err := draftCLI(t, gen, "--session", id, "--json")
	require.NoError(t, err, out)
	assert.Contains(t, gen.user, "Fix redirect")
	assert.Contains(t, stderr.String(), "first prompt")

	sql(`UPDATE terminal_sessions SET title = '  ' WHERE id = ?`, loose)
	gen.calls = 0
	_, err = draftCLI(t, gen, "--session", id, "--json")
	require.Error(t, err)
	assert.Zero(t, gen.calls)
}

func TestWatchmanGoalDraft_Failures(t *testing.T) {
	wb, _ := watchmanFixture(t)
	id := strconv.FormatInt(plainTarget(t, wb), 10)
	unknown := &draftCLIGen{reply: `{"goal": "g", "criteria": ["c"]}`}
	_, unknownErr := draftCLI(t, unknown, "--target", id, "--session", "999999", "--json")
	require.ErrorContains(t, unknownErr, "session 999999")
	assert.Zero(t, unknown.calls, "no model call for a session that is not there")
	for name, gen := range map[string]*draftCLIGen{
		"provider":   {err: errors.New("provider down")},
		"unreadable": {reply: "no json here"},
		"no usable":  {reply: `{"goal": "g", "criteria": [" "]}`},
	} {
		out, err := draftCLI(t, gen, "--target", id, "--json")
		require.Error(t, err, name)
		assert.Empty(t, out, name+": nothing half-filled is printed")
	}
	_, err := draftCLI(t, &draftCLIGen{}, "--json")
	require.ErrorContains(t, err, "--target N, --session N or both")
	_, err = draftCLI(t, &draftCLIGen{}, "--target", "999999", "--json")
	require.Error(t, err)
}

// Drafting only reads: an agent may run it.
func TestWatchmanGoalDraft_AllowedUnderAgent(t *testing.T) {
	wb, _ := watchmanFixture(t)
	id := strconv.FormatInt(plainTarget(t, wb), 10)
	t.Setenv(agentEnvMarkers[0], "1")
	out, err := draftCLI(t, &draftCLIGen{reply: `{"goal": "g", "criteria": ["c"]}`}, "--target", id, "--json")
	require.NoError(t, err, out)
	assert.Contains(t, out, `"goal"`)
}

// A hand-over file's drafted_criteria marks only the criteria the draft wrote.
func TestWatchmanArm_HandOverFileDraftedCriteria(t *testing.T) {
	wb, _ := watchmanFixture(t)
	chooseReviews(t, wb)
	chooseMerge(t, wb)
	target := plainTarget(t, wb)
	s1, _ := armSession(t, wb, "claude", target, false)
	tid := strconv.FormatInt(target, 10)
	file := instructionFile(t, `{"target_id": `+tid+`, "goal": "ship it", "criteria": ["drafted", "typed"], "revision": 0,
		"drafted_from": `+tid+`, "drafted_criteria": ["drafted"]}`)
	_, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10), "--hand-over-file", file)
	require.NoError(t, err, out)
	assert.Equal(t, 1, countIn(t, `SELECT COUNT(*) FROM watchman_criterion_events e JOIN watchman_criteria c ON c.id = e.criterion_id
		WHERE e.target_id = `+tid+` AND c.text = 'drafted' AND e.evidence LIKE '%"drafted"%'`))
	assert.Equal(t, 0, countIn(t, `SELECT COUNT(*) FROM watchman_criterion_events e JOIN watchman_criteria c ON c.id = e.criterion_id
		WHERE e.target_id = `+tid+` AND c.text = 'typed' AND e.evidence LIKE '%"drafted"%'`))
}
