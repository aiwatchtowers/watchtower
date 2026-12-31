package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/harness"
	"watchtower/internal/harness/harnesstest"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
)

// armSession inserts a terminal session of workbench wb; kind shell or a
// finished session is never armed. Its folder has the Watchman guard hook,
// as a repaired workbench's folders do.
func armSession(t *testing.T, wb int64, kind string, target any, finished bool) (id int64, folder string) {
	t.Helper()
	var path string
	d := openAgentsTestMain(t, &path)
	folder = t.TempDir()
	installGuardHook(t, folder, wb)
	var fin any
	if finished {
		fin = "2026-11-01T10:00:00.000Z"
	}
	var sid any // a claude row carries its agent session id
	if kind == "claude" {
		sid = "sid-" + filepath.Base(folder)
	}
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, target_id, folder_path, finished_at, agent_session_id)
		VALUES (?, ?, 'acme', ?, ?, ?, ?)`, wb, kind, target, folder, fin, sid)
	require.NoError(t, err)
	id, err = res.LastInsertId()
	require.NoError(t, err)
	return id, folder
}

// plainTarget makes a target of workbench wb without a goal.
func plainTarget(t *testing.T, wb int64) int64 {
	t.Helper()
	var path string
	res, err := openAgentsTestMain(t, &path).Exec(`INSERT INTO targets (text, period_start, period_end, project_id) VALUES ('acme', '2026-11-01', '2026-11-30', ?)`, wb)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

// goalTarget makes a target of workbench wb with a goal and stores the
// workbench's review choices: what a hand-over without a goal of its own
// needs.
func goalTarget(t *testing.T, wb int64) int64 {
	t.Helper()
	chooseReviews(t, wb)
	chooseMerge(t, wb)
	id := plainTarget(t, wb)
	var path string
	_, err := watchmangoal.Set(context.Background(), openAgentsTestMain(t, &path),
		watchmangoal.SetRequest{TargetID: id, Goal: "ship acme", Criteria: []string{"tests pass"}, By: "owner_ui"})
	require.NoError(t, err)
	return id
}

// installGuardHook installs workbench wb's Watchman guard hook (with the
// ask guard it travels with) in folder.
func installGuardHook(t *testing.T, folder string, wb int64) {
	t.Helper()
	_, err := devpack.InstallAskGuardHooks(folder, "watchtower", wb)
	require.NoError(t, err)
}

func resetWatchmanArmFlags() {
	watchmanArmFlagSession, watchmanArmFlagTarget = 0, 0
	watchmanArmFlagAllRunning, watchmanArmFlagCheck, watchmanArmFlagJSON = false, false, false
	watchmanArmFlagOnly = nil
	watchmanArmFlagInstructionsFile, watchmanArmFlagHandOverFile, watchmanArmFlagUndoTakeBack = "", "", false
	watchmanArmFlagTakenAt = ""
	if arm, _, err := watchmanCmd.Find([]string{"arm"}); err == nil {
		arm.Flags().Lookup("taken-at").Changed = false
	}
	watchmanGoalFlagTarget, watchmanGoalFlagRevision = 0, 0
	watchmanGoalFlagFile, watchmanGoalFlagJSON, watchmanGoalFlagMode = "", false, ""
	if mergeCap, _, err := watchmanCmd.Find([]string{"goal", "merge-cap"}); err == nil {
		mergeCap.Flags().Lookup("mode").Changed = false
	}
	watchmanInstructFlagSession, watchmanInstructFlagTarget, watchmanInstructFlagBench = 0, 0, 0
	watchmanInstructFlagTextFile, watchmanInstructFlagJSON = "", false
	watchmanDisarmFlagSession, watchmanDisarmFlagTarget = 0, 0
	watchmanDisarmFlagAll, watchmanDisarmFlagJSON = false, false
}

func armCLI(t *testing.T, args ...string) (watchmanArmJSON, string, error) {
	t.Helper()
	t.Cleanup(resetWatchmanArmFlags)
	out, err := runWatchman(t, args...)
	resetWatchmanArmFlags()
	var r watchmanArmJSON
	if out != "" && json.Valid([]byte(out)) {
		require.NoError(t, json.Unmarshal([]byte(out), &r))
	}
	return r, out, err
}

func armingRows(t *testing.T) []db.WatchmanArming {
	t.Helper()
	var path string
	d := openAgentsTestMain(t, &path)
	rows, err := d.ListWatchmanArming()
	require.NoError(t, err)
	return rows
}

func testSidecarPath(t *testing.T) string {
	t.Helper()
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	return watchmanact.SidecarPath(cfg.WorkspaceDir())
}

func readTestSidecar(t *testing.T) watchmanact.Sidecar {
	t.Helper()
	sc, err := watchmanact.ReadSidecar(testSidecarPath(t))
	require.NoError(t, err)
	return sc
}

// The analytics rows move after the commit: when agentlog.db cannot be
// opened, the arm stands with a warning and the learner is still woken.
func TestWatchmanArm_FailedAnalyticsMoveLeavesTheArm(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
	wakes := countLearnerWakes(t)
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	path := agentlogdb.PathFor(cfg.DBPath())
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		require.NoError(t, os.RemoveAll(p))
	}
	require.NoError(t, os.Mkdir(path, 0o755))
	_, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s, 10))
	require.NoError(t, err, out)
	assert.Len(t, armingRows(t), 1)
	assert.Equal(t, 1, *wakes)
	assert.Contains(t, rootCmd.ErrOrStderr().(*bytes.Buffer).String(), "the daemon tries again at its next cycle")
}

func TestWatchmanArm_FirstArmTurnsAnalyticsAndLearningOn(t *testing.T) {
	wb, gen := watchmanFixture(t)
	s1, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
	s2, _ := armSession(t, wb, "codex", goalTarget(t, wb), false)
	wakes := countLearnerWakes(t)

	r, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10), "--json")
	require.NoError(t, err, out)
	assert.True(t, r.OK)
	assert.True(t, r.FirstTime)
	assert.True(t, r.AnalyticsTurnedOn)
	assert.True(t, r.LearningStarted)
	assert.Equal(t, 1, *wakes, "the first hand-over wakes the daemon's learner")
	enabled, precedents, analytics := watchmanState(t, wb)
	assert.True(t, enabled)
	assert.True(t, analytics)
	assert.Zero(t, precedents, "arm leaves the backfill to the daemon")
	assert.Zero(t, gen.calls, "arm never runs the learning pass")

	// Watchman is on, not learned yet: still the first time, nothing turned on again.
	r, out, err = armCLI(t, "arm", "--session", strconv.FormatInt(s2, 10), "--json")
	require.NoError(t, err, out)
	assert.True(t, r.FirstTime)
	assert.False(t, r.AnalyticsTurnedOn)
	assert.False(t, r.LearningStarted)
	assert.Equal(t, 1, *wakes, "learning already started: no second wake")

	// The text form says the D21 line once.
	require.NoError(t, func() error {
		var path string
		d := openAgentsTestMain(t, &path)
		if err := d.SetWorkbenchAgentAnalytics(wb, false); err != nil {
			return err
		}
		_, err := d.Exec(`DELETE FROM watchman_workbenches WHERE workbench_id = ?`, wb)
		return err
	}())
	_, out, err = armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10))
	require.NoError(t, err, out)
	assert.Contains(t, out, "Agent analytics turned on — Watchman learns from your sessions")
	_, out, err = armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10))
	require.NoError(t, err, out)
	assert.NotContains(t, out, "Agent analytics turned on")
}

func TestWatchmanArm_CheckReportsEstimateOnFirstArm(t *testing.T) {
	wb, gen := watchmanFixture(t)
	s1, _ := armSession(t, wb, "claude", nil, false)
	r, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10), "--check", "--json")
	require.NoError(t, err, out)
	assert.True(t, r.OK)
	assert.True(t, r.FirstTime)
	// The same estimate `watchman learn` shows for the workbench.
	var path string
	d := openAgentsTestMain(t, &path)
	est, err := watchman.Estimate(context.Background(), d, watchmanGit, wb)
	require.NoError(t, err)
	require.NotNil(t, r.Estimate)
	assert.Equal(t, watchman.EstimateStatus(est), *r.Estimate)
	assert.Positive(t, r.Estimate.Decisions)
	assert.Zero(t, gen.calls)

	// A learned workbench: not the first time, no estimate.
	require.NoError(t, d.EnableWatchmanWorkbench(wb, time.Now(), 4))
	require.NoError(t, d.MarkWatchmanLearned(wb, time.Now()))
	r, out, err = armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10), "--check", "--json")
	require.NoError(t, err, out)
	assert.False(t, r.FirstTime)
	assert.Nil(t, r.Estimate)
}

func TestWatchmanArm_JSONKeysPinned(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
	_, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10), "--json")
	require.NoError(t, err, out)
	assert.Equal(t, []string{"analytics_turned_on", "armed", "dropped", "error", "estimate", "first_time", "goal", "hooks_warning", "learning_started", "ok",
		"protection_repos", "protection_warning", "sessions", "sidecar_error"}, jsonKeys(t, out))
	var raw struct {
		Armed []map[string]json.RawMessage `json:"armed"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &raw))
	require.Len(t, raw.Armed, 1)
	assert.Equal(t, []string{"armed_at", "id", "scope"}, mapKeys(raw.Armed[0]))

	_, out, err = armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10), "--check", "--json")
	require.NoError(t, err, out)
	assert.Equal(t, []string{"analytics_turned_on", "armed", "dropped", "error", "estimate", "first_time", "goal", "hooks_warning", "learning_started", "ok",
		"protection_repos", "protection_warning", "sessions", "sidecar_error"}, jsonKeys(t, out))

	_, out, err = armCLI(t, "disarm", "--session", strconv.FormatInt(s1, 10), "--json")
	require.NoError(t, err, out)
	assert.Equal(t, []string{"armed", "error", "ok", "sidecar_error", "taken_at"}, jsonKeys(t, out))

	// A refused arm still prints its JSON.
	_, out, err = armCLI(t, "arm", "--session", "999", "--json")
	require.Error(t, err)
	assert.Equal(t, []string{"analytics_turned_on", "armed", "dropped", "error", "estimate", "first_time", "goal", "hooks_warning", "learning_started", "ok",
		"protection_repos", "protection_warning", "sessions", "sidecar_error"}, jsonKeys(t, out))
}

func TestWatchmanArm_RefusedUnderAgent(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, _ := armSession(t, wb, "claude", nil, false)
	t.Setenv(agentEnvMarkers[0], "1")
	for _, args := range [][]string{
		{"arm", "--session", strconv.FormatInt(s1, 10)},
		{"arm", "--all-running"},
		{"disarm", "--all"},
		{"disarm", "--session", strconv.FormatInt(s1, 10)},
		{"disarm", "--target", "1"},
	} {
		_, _, err := armCLI(t, args...)
		require.Error(t, err, args)
		assert.Contains(t, err.Error(), agentEnvMarkers[0])
	}
	assert.Empty(t, armingRows(t))
	enabled, _, analytics := watchmanState(t, wb)
	assert.False(t, enabled)
	assert.False(t, analytics)
	_, err := os.Stat(testSidecarPath(t))
	assert.ErrorIs(t, err, os.ErrNotExist)

	// --check only reads: it stays open under an agent.
	r, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10), "--check", "--json")
	require.NoError(t, err, out)
	assert.True(t, r.OK)
	assert.True(t, r.FirstTime)
}

func TestWatchmanArm_WritesRowThenSidecar(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, folder := armSession(t, wb, "claude", goalTarget(t, wb), false)
	r, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10), "--json")
	require.NoError(t, err, out)
	rows := armingRows(t)
	require.Len(t, rows, 1)
	assert.Equal(t, "session", rows[0].Scope)
	assert.Equal(t, s1, rows[0].RefID)
	assert.Equal(t, "cli", rows[0].ArmedBy)
	require.Len(t, r.Armed, 1)
	assert.Equal(t, "session", r.Armed[0].Scope)
	assert.Equal(t, s1, r.Armed[0].ID)
	_, err = time.Parse(time.RFC3339, r.Armed[0].ArmedAt)
	require.NoError(t, err)
	assert.Equal(t, watchmanact.Sidecar{Sessions: []int64{s1}, Worktrees: []string{folder}}, readTestSidecar(t))

	// A target: its subtree's sessions and the targets-armed line.
	target := goalTarget(t, wb)
	s2, folder2 := armSession(t, wb, "claude", target, false)
	_, out, err = armCLI(t, "arm", "--target", strconv.FormatInt(target, 10), "--json")
	require.NoError(t, err, out)
	assert.Equal(t, watchmanact.Sidecar{Sessions: []int64{s1, s2}, Worktrees: []string{folder, folder2}, TargetsArmed: true},
		readTestSidecar(t))
}

func TestWatchmanArm_RefusesWhatCannotBeArmed(t *testing.T) {
	wb, _ := watchmanFixture(t)
	shell, _ := armSession(t, wb, "shell", nil, false)
	done, _ := armSession(t, wb, "claude", nil, true)
	var path string
	d := openAgentsTestMain(t, &path)
	res, err := d.Exec(`INSERT INTO targets (text, period_start, period_end) VALUES ('acme', '2026-11-01', '2026-11-30')`)
	require.NoError(t, err)
	personal, err := res.LastInsertId()
	require.NoError(t, err)
	for _, args := range [][]string{
		{"arm", "--session", strconv.FormatInt(shell, 10)},
		{"arm", "--session", strconv.FormatInt(done, 10)},
		{"arm", "--session", "999"},
		{"arm", "--target", strconv.FormatInt(personal, 10)},
		{"arm", "--target", "999"},
		{"arm"},
		{"arm", "--session", "1", "--all-running"},
	} {
		_, _, err := armCLI(t, args...)
		require.Error(t, err, args)
	}
	assert.Empty(t, armingRows(t))
}

// A session of an agent whose tool calls nothing checks is refused by name
// and left out of --all-running, alone or beside a session that can be armed.
func TestWatchmanArm_RefusesUnguardedAgent(t *testing.T) {
	prev := agentkind.Registry()
	t.Cleanup(agentkind.KeepView())
	agentkind.SetView(func() []agentkind.Descriptor {
		return append(append([]agentkind.Descriptor(nil), prev...),
			agentkind.Descriptor{Kind: "newagent", Label: "new-cli", DisplayName: "New", Unguarded: true})
	})
	wb, _ := watchmanFixture(t)
	bare, _ := armSession(t, wb, "newagent", nil, false)
	_, _, err := armCLI(t, "arm", "--session", strconv.FormatInt(bare, 10))
	require.ErrorIs(t, err, watchmangoal.ErrUnguarded)
	_, _, err = armCLI(t, "arm", "--all-running")
	require.Error(t, err)
	assert.Empty(t, armingRows(t))

	claude, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
	r, out, err := armCLI(t, "arm", "--all-running", "--json")
	require.NoError(t, err, out)
	require.Len(t, r.Armed, 1)
	assert.Equal(t, claude, r.Armed[0].ID)
}

// A session that finishes (or moves to another workbench) after the arm
// read it, before the write transaction, is refused there: nothing is
// armed and the CLI does not report success.
func TestWatchmanArm_SessionFinishedDuringPreparation(t *testing.T) {
	for _, change := range []string{
		`UPDATE terminal_sessions SET finished_at = '2026-11-01T10:00:00.000Z' WHERE id = ?`,
		`UPDATE terminal_sessions SET project_id = NULL WHERE id = ?`,
	} {
		t.Run(change, func(t *testing.T) {
			wb, _ := watchmanFixture(t)
			s1, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
			var path string
			d := openAgentsTestMain(t, &path)
			watchmanArmBeforeWrite = func() {
				_, err := d.Exec(change, s1)
				require.NoError(t, err)
			}
			t.Cleanup(func() { watchmanArmBeforeWrite = func() {} })
			r, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10), "--json")
			require.Error(t, err, out)
			assert.Contains(t, err.Error(), "no longer a running workbench agent session")
			assert.False(t, r.OK)
			assert.Empty(t, armingRows(t))
		})
	}
}

// TestWatchmanArm_AllRunningDropsASessionFinishedDuringPreparation (#2732
// fix round 1 R3): with --all-running --only, a confirmed session that ends
// between the preparation and the write is reported in dropped and the rest
// are armed; when every one ended, nothing is armed and all are dropped.
func TestWatchmanArm_AllRunningDropsASessionFinishedDuringPreparation(t *testing.T) {
	const finish = `UPDATE terminal_sessions SET finished_at = '2026-11-01T10:00:00.000Z' WHERE id = ?`
	t.Run("one of two", func(t *testing.T) {
		wb, _ := watchmanFixture(t)
		s1, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
		s2, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
		var path string
		d := openAgentsTestMain(t, &path)
		watchmanArmBeforeWrite = func() {
			_, err := d.Exec(finish, s2)
			require.NoError(t, err)
		}
		t.Cleanup(func() { watchmanArmBeforeWrite = func() {} })
		only := strconv.FormatInt(s1, 10) + "," + strconv.FormatInt(s2, 10)
		r, out, err := armCLI(t, "arm", "--all-running", "--only", only, "--json")
		require.NoError(t, err, out)
		assert.True(t, r.OK)
		assert.Equal(t, []int64{s1}, r.Sessions, out)
		assert.Equal(t, []int64{s2}, r.Dropped, out)
		rows := armingRows(t)
		require.Len(t, rows, 1)
		assert.Equal(t, s1, rows[0].RefID)
	})
	// #2732 fix round 2 Q2: a workbench whose only confirmed session was
	// dropped is not turned on: neither Watchman learning nor Agent
	// analytics, and the first-time flag follows the workbenches armed.
	t.Run("a workbench left without a session", func(t *testing.T) {
		wb, _ := watchmanFixture(t)
		var path string
		d := openAgentsTestMain(t, &path)
		other, err := d.CreateWorkbench("second", t.TempDir())
		require.NoError(t, err)
		s1, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
		s2, _ := armSession(t, other, "claude", goalTarget(t, other), false)
		watchmanArmBeforeWrite = func() {
			_, err := d.Exec(finish, s2)
			require.NoError(t, err)
		}
		t.Cleanup(func() { watchmanArmBeforeWrite = func() {} })
		only := strconv.FormatInt(s1, 10) + "," + strconv.FormatInt(s2, 10)
		r, out, err := armCLI(t, "arm", "--all-running", "--only", only, "--json")
		require.NoError(t, err, out)
		assert.Equal(t, []int64{s1}, r.Sessions, out)
		assert.Equal(t, []int64{s2}, r.Dropped, out)
		enabled, _, analytics := watchmanState(t, wb)
		assert.True(t, enabled, "the armed session's workbench is turned on")
		assert.True(t, analytics)
		enabled, _, analytics = watchmanState(t, other)
		assert.False(t, enabled, "the dropped session's workbench stays off")
		assert.False(t, analytics)
	})
	t.Run("all of them", func(t *testing.T) {
		wb, _ := watchmanFixture(t)
		s1, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
		var path string
		d := openAgentsTestMain(t, &path)
		watchmanArmBeforeWrite = func() {
			_, err := d.Exec(finish, s1)
			require.NoError(t, err)
		}
		t.Cleanup(func() { watchmanArmBeforeWrite = func() {} })
		r, out, err := armCLI(t, "arm", "--all-running", "--only", strconv.FormatInt(s1, 10), "--json")
		require.Error(t, err, out)
		assert.False(t, r.OK)
		assert.Equal(t, errNoConfirmedSession.Error(), r.Error)
		assert.Equal(t, []int64{s1}, r.Dropped, out)
		assert.Empty(t, armingRows(t))
	})
}

func TestWatchmanArm_CheckWritesNothing(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, _ := armSession(t, wb, "claude", nil, false)
	r, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10), "--check", "--json")
	require.NoError(t, err, out)
	assert.Empty(t, r.Armed)
	assert.False(t, r.AnalyticsTurnedOn)
	assert.False(t, r.LearningStarted)
	assert.Empty(t, armingRows(t))
	enabled, _, analytics := watchmanState(t, wb)
	assert.False(t, enabled)
	assert.False(t, analytics)
	_, err = os.Stat(testSidecarPath(t))
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestWatchmanDisarm_RemovesRowAndSidecarLine(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
	s2, folder2 := armSession(t, wb, "claude", goalTarget(t, wb), false)
	for _, s := range []int64{s1, s2} {
		_, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s, 10))
		require.NoError(t, err, out)
	}
	r, out, err := armCLI(t, "disarm", "--session", strconv.FormatInt(s1, 10), "--json")
	require.NoError(t, err, out)
	assert.True(t, r.OK)
	require.Len(t, r.Armed, 1)
	assert.Equal(t, s2, r.Armed[0].ID)
	rows := armingRows(t)
	require.Len(t, rows, 1)
	assert.Equal(t, s2, rows[0].RefID)
	assert.Equal(t, watchmanact.Sidecar{Sessions: []int64{s2}, Worktrees: []string{folder2}}, readTestSidecar(t))

	_, out, err = armCLI(t, "disarm", "--all")
	require.NoError(t, err, out)
	assert.Empty(t, armingRows(t))
	assert.Equal(t, watchmanact.Sidecar{}, readTestSidecar(t))
	raw, err := os.ReadFile(testSidecarPath(t))
	require.NoError(t, err)
	assert.Empty(t, raw)
}

func TestWatchmanArm_AllRunningArmsEachLiveSession(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, f1 := armSession(t, wb, "claude", goalTarget(t, wb), false)
	s2, f2 := armSession(t, wb, "codex", goalTarget(t, wb), false)
	_, _ = armSession(t, wb, "shell", nil, false)
	_, _ = armSession(t, wb, "claude", nil, true)
	r, out, err := armCLI(t, "arm", "--all-running", "--json")
	require.NoError(t, err, out)
	require.Len(t, r.Armed, 2)
	ids := []int64{r.Armed[0].ID, r.Armed[1].ID}
	assert.ElementsMatch(t, []int64{s1, s2}, ids)
	for _, a := range r.Armed {
		assert.Equal(t, "session", a.Scope)
	}
	assert.True(t, r.AnalyticsTurnedOn)
	sc := readTestSidecar(t)
	assert.Equal(t, []int64{s1, s2}, sc.Sessions)
	assert.Equal(t, []string{f1, f2}, sc.Worktrees)
	assert.Equal(t, filepath.Clean(f1), f1)
}

// TestWatchmanArm_AllRunningOnlyArmsTheConfirmedSet: --check reports the
// sessions it covers; --only arms just those, so a session started after
// the owner saw the sheet is left out.
func TestWatchmanArm_AllRunningOnlyArmsTheConfirmedSet(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
	r, out, err := armCLI(t, "arm", "--all-running", "--check", "--json")
	require.NoError(t, err, out)
	assert.Equal(t, []int64{s1}, r.Sessions)
	s2, _ := armSession(t, wb, "claude", goalTarget(t, wb), false) // started while the sheet is open
	r, out, err = armCLI(t, "arm", "--all-running", "--only", strconv.FormatInt(s1, 10)+",999", "--json")
	require.NoError(t, err, out)
	assert.Equal(t, []int64{s1}, r.Sessions)
	assert.Equal(t, []int64{999}, r.Dropped, "a confirmed id no longer running is reported")
	rows := armingRows(t)
	require.Len(t, rows, 1)
	assert.Equal(t, s1, rows[0].RefID)
	assert.NotEqual(t, s2, rows[0].RefID)

	_, out, err = armCLI(t, "arm", "--session", strconv.FormatInt(s2, 10), "--only", "1", "--json")
	require.Error(t, err, out)
	assert.Contains(t, out, "--only goes with --all-running")
}

// TestWatchmanArm_AllRunningEmptySets: a --check with nothing running says
// so with an empty list (ok, read-only); an arm whose every --only id has
// stopped fails and reports them all as dropped.
func TestWatchmanArm_AllRunningEmptySets(t *testing.T) {
	wb, _ := watchmanFixture(t)
	_, _ = armSession(t, wb, "shell", nil, false) // never eligible
	r, out, err := armCLI(t, "arm", "--all-running", "--check", "--json")
	require.NoError(t, err, out)
	assert.True(t, r.OK)
	assert.Equal(t, []int64{}, r.Sessions)
	assert.Empty(t, armingRows(t))

	r, out, err = armCLI(t, "arm", "--all-running", "--only", "7,8", "--json")
	require.Error(t, err)
	assert.False(t, r.OK)
	assert.Equal(t, "none of the confirmed sessions is still running", r.Error)
	assert.Equal(t, []int64{7, 8}, r.Dropped, out)
	assert.Empty(t, armingRows(t))
}

// TestWatchmanArm_CheckFixture writes testdata/watchman_arm_check_session.golden.json
// (with -update): a real `arm --session N --check --json` reply, which the
// Desktop's WatchmanArmingTests replays on the strip's path.
func TestWatchmanArm_CheckFixture(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, _ := armSession(t, wb, "claude", nil, false)
	r, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10), "--check", "--json")
	require.NoError(t, err, out)
	// The session's folder is a new temporary one in every run.
	require.Len(t, r.ProtectionRepos, 1)
	out = strings.ReplaceAll(out, r.ProtectionRepos[0], "/code/acme")
	var reply map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &reply))
	assert.Equal(t, []any{float64(s1)}, reply["sessions"])
	path := filepath.Join("testdata", "watchman_arm_check_session.golden.json")
	if *updateSessionReportGolden {
		require.NoError(t, os.WriteFile(path, []byte(out), 0o600))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.JSONEq(t, string(want), out, "rerun with -update")
}

// TestWatchmanArm_DroppedOnlyWhenNoneRuns: a lookup that fails for another
// reason (here the database cannot be read) reports no dropped ids.
func TestWatchmanArm_DroppedOnlyWhenNoneRuns(t *testing.T) {
	wb, _ := watchmanFixture(t)
	_, _ = armSession(t, wb, "claude", nil, false)
	var path string
	d := openAgentsTestMain(t, &path)
	_, err := d.Exec(`DROP TABLE terminal_sessions`)
	require.NoError(t, err)
	r, out, err := armCLI(t, "arm", "--all-running", "--only", "7", "--json")
	require.Error(t, err)
	assert.NotEqual(t, errNoConfirmedSession.Error(), r.Error, out)
	assert.Equal(t, []int64{}, r.Dropped, out)
}

// TestWatchmanArm_CheckTextNothingRunning: the text form of an all-running
// check with no eligible session says so.
func TestWatchmanArm_CheckTextNothingRunning(t *testing.T) {
	wb, _ := watchmanFixture(t)
	_, _ = armSession(t, wb, "shell", nil, false)
	_, out, err := armCLI(t, "arm", "--all-running", "--check")
	require.NoError(t, err, out)
	assert.Contains(t, out, "No running session to hand to Watchman.")
	assert.NotContains(t, out, "Ready to hand")
}

// countArmingNudges replaces the daemon nudge with a counter.
func countArmingNudges(t *testing.T) *int {
	t.Helper()
	n := 0
	prev := watchmanArmingNudge
	watchmanArmingNudge = func(*cobra.Command, *config.Config) { n++ }
	t.Cleanup(func() { watchmanArmingNudge = prev })
	return &n
}

// Every arming change nudges the daemon, so its upkeep takes or releases
// the keep-awake hold now; a call that changed nothing does not.
func TestWatchmanArm_NudgesDaemonOnEveryChange(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
	nudges := countArmingNudges(t)
	id := strconv.FormatInt(s1, 10)
	steps := []struct {
		args []string
		want int
	}{
		{[]string{"arm", "--session", id, "--check"}, 0},
		{[]string{"arm", "--session", id}, 1},
		{[]string{"arm", "--session", id}, 1}, // already armed: no change
		{[]string{"disarm", "--session", id}, 2},
		{[]string{"disarm", "--all"}, 2}, // nothing left: no change
		{[]string{"arm", "--all-running"}, 3},
		{[]string{"disarm", "--all"}, 4},
	}
	for _, st := range steps {
		_, out, err := armCLI(t, st.args...)
		require.NoError(t, err, out)
		assert.Equal(t, st.want, *nudges, st.args)
	}
}

// --check never creates or migrates the database.
func TestWatchmanArm_CheckNeverCreatesTheDatabase(t *testing.T) {
	d := writeActionsConfig(t)
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	require.NoError(t, d.Close())
	for _, suffix := range []string{"", "-wal", "-shm"} {
		require.NoError(t, os.RemoveAll(cfg.DBPath()+suffix))
	}
	r, out, err := armCLI(t, "arm", "--session", "1", "--check", "--json")
	require.Error(t, err)
	assert.False(t, r.OK, out)
	_, err = os.Stat(cfg.DBPath())
	assert.ErrorIs(t, err, os.ErrNotExist)
}

// Re-arming an armed session keeps its armed_at ("Sleep since" stays).
func TestWatchmanArm_RearmKeepsArmedAt(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
	var path string
	d := openAgentsTestMain(t, &path)
	at := time.Date(2026, 11, 17, 23, 40, 0, 0, time.UTC)
	require.NoError(t, d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: s1, ArmedAt: at, ArmedBy: "desktop"}))
	r, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10), "--json")
	require.NoError(t, err, out)
	require.Len(t, r.Armed, 1)
	assert.Equal(t, at.Format(time.RFC3339), r.Armed[0].ArmedAt)
	rows := armingRows(t)
	require.Len(t, rows, 1)
	assert.True(t, rows[0].ArmedAt.Equal(at))
	assert.Equal(t, "desktop", rows[0].ArmedBy)
}

// A sidecar that cannot be rewritten after the rows were written: ok, with
// sidecar_error (the rows exist; the daemon's upkeep rewrites it).
func TestWatchmanArm_SidecarFailureStillOK(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
	// A non-empty directory where the sidecar goes: the rename over it fails.
	require.NoError(t, os.MkdirAll(filepath.Join(testSidecarPath(t), "x"), 0o755))
	r, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10), "--json")
	require.NoError(t, err, out)
	assert.True(t, r.OK)
	assert.Empty(t, r.Error)
	assert.NotEmpty(t, r.SidecarError)
	require.Len(t, r.Armed, 1)
	assert.Len(t, armingRows(t), 1)

	var d watchmanDisarmJSON
	_, out, err = armCLI(t, "disarm", "--session", strconv.FormatInt(s1, 10), "--json")
	require.NoError(t, err, out)
	require.NoError(t, json.Unmarshal([]byte(out), &d))
	assert.True(t, d.OK)
	assert.NotEmpty(t, d.SidecarError)
	assert.Empty(t, armingRows(t))
}

// The sidecar's lock cannot be taken (refresh returns no rows): the arm
// still says ok with sidecar_error, lists the rows and nudges the daemon.
func TestWatchmanArm_SidecarLockFailureStillOK(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
	nudges := countArmingNudges(t)
	// A directory where the lock file goes: it cannot be opened for writing.
	require.NoError(t, os.MkdirAll(testSidecarPath(t)+".lock", 0o755))
	r, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10), "--json")
	require.NoError(t, err, out)
	assert.True(t, r.OK)
	assert.Contains(t, r.SidecarError, "lock")
	require.Len(t, r.Armed, 1)
	assert.Equal(t, s1, r.Armed[0].ID)
	assert.Equal(t, 1, *nudges)
}

// gitRepoSession makes an armable session whose folder is a git repository
// (the developer's global git config kept out).
func gitRepoSession(t *testing.T, wb int64) (id int64, folder string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	id, folder = armSession(t, wb, "claude", goalTarget(t, wb), false)
	out, err := exec.Command("git", "init", "-q", folder).CombinedOutput()
	require.NoError(t, err, string(out))
	return id, folder
}

// worktreeHooksPath is the folder's worktree-level core.hooksPath; "" = unset.
func worktreeHooksPath(t *testing.T, folder string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", folder, "config", "--worktree", "--get", "core.hooksPath").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func testHooksDir(t *testing.T) string {
	t.Helper()
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	return watchmanact.HooksDir(cfg.WorkspaceDir())
}

// withFakeGh puts a gh on PATH that names main the default branch and
// answers its protection: "unprotected" is GitHub's 404, "protected"
// requires an approving review with admins enforced.
func withFakeGh(t *testing.T, mode string) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
case $* in
*"--jq .default_branch") echo main ;;
*/protection)
	if [ "` + mode + `" = protected ]; then
		echo '{"required_pull_request_reviews":{"required_approving_review_count":1},"enforce_admins":{"enabled":true}}'
	else
		echo '{"message":"Branch not protected","status":"404"}'
		exit 1
	fi
	;;
*) exit 2 ;;
esac
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755)) // #nosec G306 -- an executable fake
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	prev := watchmanProtectionRun
	watchmanProtectionRun = execCommandOutput
	t.Cleanup(func() { watchmanProtectionRun = prev })
}

func TestWatchmanArm_InstallsHooks(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, folder := gitRepoSession(t, wb)
	_, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10))
	require.NoError(t, err, out)
	assert.Equal(t, testHooksDir(t), worktreeHooksPath(t, folder))
	for _, name := range watchmanact.ClientHookNames {
		assert.FileExists(t, filepath.Join(testHooksDir(t), name))
	}
	// --check installs nothing.
	s2, folder2 := gitRepoSession(t, wb)
	_, out, err = armCLI(t, "arm", "--session", strconv.FormatInt(s2, 10), "--check")
	require.NoError(t, err, out)
	assert.Empty(t, worktreeHooksPath(t, folder2))
}

func TestWatchmanArm_ProtectionWarningInJSON(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
	withFakeGh(t, "unprotected")
	for _, check := range []bool{true, false} {
		args := []string{"arm", "--session", strconv.FormatInt(s1, 10), "--json"}
		if check {
			args = append(args, "--check")
		}
		r, out, err := armCLI(t, args...)
		require.NoError(t, err, out)
		assert.Equal(t, "main is not protected on GitHub — an agent's gh pr merge cannot be stopped here", r.ProtectionWarning, "check=%v", check)
	}
	// Text mode says it too.
	out, err := runWatchman(t, "arm", "--session", strconv.FormatInt(s1, 10), "--check")
	resetWatchmanArmFlags()
	require.NoError(t, err, out)
	assert.Contains(t, out, "main is not protected on GitHub")

	withFakeGh(t, "protected")
	r, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10), "--check", "--json")
	require.NoError(t, err, out)
	assert.Empty(t, r.ProtectionWarning)
}

func TestWatchmanDisarm_RestoresHooks(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, folder1 := gitRepoSession(t, wb)
	s2, folder2 := gitRepoSession(t, wb)
	for _, s := range []int64{s1, s2} {
		_, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s, 10))
		require.NoError(t, err, out)
	}
	require.Equal(t, testHooksDir(t), worktreeHooksPath(t, folder1))

	_, out, err := armCLI(t, "disarm", "--session", strconv.FormatInt(s1, 10))
	require.NoError(t, err, out)
	assert.Empty(t, worktreeHooksPath(t, folder1), "the disarmed worktree kept Watchman's hooks")
	assert.Equal(t, testHooksDir(t), worktreeHooksPath(t, folder2), "a still-armed worktree lost its hooks")

	_, out, err = armCLI(t, "disarm", "--all")
	require.NoError(t, err, out)
	assert.Empty(t, worktreeHooksPath(t, folder2))
}

// setSessionFolder points a session at folder.
func setSessionFolder(t *testing.T, id int64, folder string) {
	t.Helper()
	var path string
	_, err := openAgentsTestMain(t, &path).Exec(`UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, folder, id)
	require.NoError(t, err)
}

// Two sessions on one worktree by different paths: disarming one keeps the
// other's guard.
func TestWatchmanDisarm_KeepsHooksOfAnotherSessionOnTheSameWorktree(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, folder := gitRepoSession(t, wb)
	s2, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
	link := filepath.Join(t.TempDir(), "same-worktree")
	require.NoError(t, os.Symlink(folder, link))
	setSessionFolder(t, s2, link)
	for _, s := range []int64{s1, s2} {
		_, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s, 10))
		require.NoError(t, err, out)
	}
	_, out, err := armCLI(t, "disarm", "--session", strconv.FormatInt(s1, 10))
	require.NoError(t, err, out)
	assert.Equal(t, testHooksDir(t), worktreeHooksPath(t, folder), "the still-armed session lost its guard")
	_, out, err = armCLI(t, "disarm", "--session", strconv.FormatInt(s2, 10))
	require.NoError(t, err, out)
	assert.Empty(t, worktreeHooksPath(t, folder))
}

// A shared core.worktree: no extension, no hooks, and the arm says so.
func TestWatchmanArm_HooksWarningForUnsupportedLayout(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, _ := gitRepoSession(t, wb)
	var path string
	w, err := openAgentsTestMain(t, &path).GetWorkbench(wb)
	require.NoError(t, err)
	repo := w.FolderPath
	out, gerr := exec.Command("git", "init", "-q", repo).CombinedOutput()
	require.NoError(t, gerr, string(out))
	out, gerr = exec.Command("git", "-C", repo, "config", "core.worktree", repo).CombinedOutput()
	require.NoError(t, gerr, string(out))
	setSessionFolder(t, s1, repo)
	installGuardHook(t, repo, wb)
	want := "Watchman's git guard cannot be installed in " + repo + ": shared core.worktree/core.bare — the other layers still apply"
	for _, check := range []bool{true, false} {
		args := []string{"arm", "--session", strconv.FormatInt(s1, 10), "--json"}
		if check {
			args = append(args, "--check")
		}
		r, raw, err := armCLI(t, args...)
		require.NoError(t, err, raw)
		assert.True(t, r.OK)
		assert.Equal(t, want, r.HooksWarning, "check=%v", check)
	}
	assert.Empty(t, worktreeHooksPath(t, repo))
	_, gerr = exec.Command("git", "-C", repo, "config", "--get", "extensions.worktreeConfig").Output()
	assert.Error(t, gerr, "the extension was enabled")
	text, err := runWatchman(t, "arm", "--session", strconv.FormatInt(s1, 10), "--check")
	resetWatchmanArmFlags()
	require.NoError(t, err, text)
	assert.Contains(t, text, want)
}

// Final review A-I1: a covered session whose folder lacks the Watchman
// guard hook is named in hooks_warning, on --check and on the arm, by a
// session row and through a target; a session the arm does not cover is not.
func TestWatchmanArm_WarnsWhenTheGuardHookIsMissing(t *testing.T) {
	wb, _ := watchmanFixture(t)
	tid := goalTarget(t, wb)
	bare, bareFolder := armSession(t, wb, "claude", tid, false)
	require.NoError(t, os.Remove(filepath.Join(bareFolder, ".claude", "settings.local.json")))
	_, otherFolder := armSession(t, wb, "claude", goalTarget(t, wb), false)
	require.NoError(t, os.Remove(filepath.Join(otherFolder, ".claude", "settings.local.json")))
	hooked, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
	// A Codex session has the guard from its launch flags: no settings file,
	// no warning (fix wave 2).
	codexSession, codexFolder := armSession(t, wb, "codex", tid, false)
	require.NoError(t, os.Remove(filepath.Join(codexFolder, ".claude", "settings.local.json")))
	want := bareFolder + ": the Watchman guard hook is not installed — Repair the workbench, then restart the session"

	for _, args := range [][]string{
		{"arm", "--session", strconv.FormatInt(bare, 10), "--check", "--json"},
		{"arm", "--target", strconv.FormatInt(tid, 10), "--check", "--json"},
		{"arm", "--session", strconv.FormatInt(bare, 10), "--json"},
	} {
		r, raw, err := armCLI(t, args...)
		require.NoError(t, err, raw)
		assert.Equal(t, want, r.HooksWarning, "%v", args)
	}
	r, raw, err := armCLI(t, "arm", "--session", strconv.FormatInt(hooked, 10), "--json")
	require.NoError(t, err, raw)
	assert.Empty(t, r.HooksWarning, "a hooked session; the bare ones are not covered")
	r, raw, err = armCLI(t, "arm", "--session", strconv.FormatInt(codexSession, 10), "--check", "--json")
	require.NoError(t, err, raw)
	assert.Empty(t, r.HooksWarning, "a Codex session is guarded by its launch flags")
	text, err := runWatchman(t, "arm", "--session", strconv.FormatInt(bare, 10), "--check")
	resetWatchmanArmFlags()
	require.NoError(t, err, text)
	assert.Contains(t, text, want)
}

// An agent whose hooks are a user-level file is named when that file is
// missing or another tool's, once however many of its sessions are covered,
// and not when Watchtower's is in place.
func TestWatchmanArm_WarnsWhenTheUserHookFileIsNotOurs(t *testing.T) {
	wb, _ := watchmanFixture(t)
	home, exe := t.TempDir(), writeFakeCodex(t) // any executable
	orig := launchArgsOverrides
	t.Cleanup(func() { launchArgsOverrides = orig })
	launchArgsOverrides = map[harness.ID]harness.Override{"copilot": {Home: func() string { return home }}}
	tid := goalTarget(t, wb)
	armSession(t, wb, "copilot", tid, false)
	armSession(t, wb, "copilot", tid, false)
	warning := func() string {
		r, raw, err := armCLI(t, "arm", "--target", strconv.FormatInt(tid, 10), "--check", "--json")
		require.NoError(t, err, raw)
		return r.HooksWarning
	}
	const head = "Copilot: the Watchman guard hook is not installed ("
	missing := warning()
	assert.True(t, strings.HasPrefix(missing, head), missing)
	assert.Contains(t, missing, "is missing")
	assert.Equal(t, 1, strings.Count(missing, head))

	module, err := harness.Lookup("copilot")
	require.NoError(t, err)
	setup, _ := harness.As[harness.WorkbenchSetup](module)
	require.NoError(t, setup.InstallUser(launchEnv(nil), exe))
	assert.Empty(t, warning())

	require.NoError(t, os.WriteFile(filepath.Join(home, "hooks", "watchtower.json"), []byte("{}"), 0o600))
	assert.Contains(t, warning(), "was not written by Watchtower")
}

// The protection check asks about the repositories the armed scope covers:
// a session's own bench folder (not only the home folder), and for a target
// every live folder of its bench (#2003).
func TestWatchmanArm_ChecksTheCoveredFolders(t *testing.T) {
	wb, _ := watchmanFixture(t)
	var path string
	d := openAgentsTestMain(t, &path)
	var home string
	require.NoError(t, d.QueryRow(`SELECT folder_path FROM projects WHERE id = ?`, wb).Scan(&home))
	hub := t.TempDir()
	res, err := d.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 1, 'owner', 'hub')`, wb, hub)
	require.NoError(t, err)
	hubID, err := res.LastInsertId()
	require.NoError(t, err)
	s1, _ := armSession(t, wb, "claude", nil, false)
	_, err = d.Exec(`UPDATE terminal_sessions SET workbench_folder_id = ? WHERE id = ?`, hubID, s1)
	require.NoError(t, err)

	var asked []string
	prev := watchmanProtectionRun
	// Every repository is protected: each covered one is asked in turn.
	watchmanProtectionRun = func(_ context.Context, dir, _ string, args ...string) ([]byte, error) {
		if !slices.Contains(asked, dir) {
			asked = append(asked, dir)
		}
		if args[len(args)-1] == ".default_branch" {
			return []byte("main\n"), nil
		}
		return []byte(`{"required_pull_request_reviews":{"required_approving_review_count":1},"enforce_admins":{"enabled":true}}`), nil
	}
	t.Cleanup(func() { watchmanProtectionRun = prev })

	_, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(s1, 10), "--check", "--json")
	require.NoError(t, err, out)
	assert.Equal(t, []string{hub}, asked, "the session's own folder, not the home folder")

	target := goalTarget(t, wb)
	asked = nil
	_, out, err = armCLI(t, "arm", "--target", strconv.FormatInt(target, 10), "--check", "--json")
	require.NoError(t, err, out)
	assert.ElementsMatch(t, []string{home, hub}, asked, "a target covers every live folder of its bench")
}

// Every covered repository is checked, and with several each warning names
// its repository; one repository keeps the bare warning.
func TestWatchmanProtectionWarning_EveryRepoNamed(t *testing.T) {
	prev := watchmanProtectionRun
	t.Cleanup(func() { watchmanProtectionRun = prev })
	unprotected := map[string]bool{"/code/app": true, "/code/hub": true}
	watchmanProtectionRun = func(_ context.Context, dir, _ string, args ...string) ([]byte, error) {
		if args[len(args)-1] == ".default_branch" {
			return []byte("main\n"), nil
		}
		if unprotected[dir] {
			return []byte(`{"message":"Branch not protected","status":"404"}`), errors.New("exit status 1")
		}
		return []byte(`{"required_pull_request_reviews":{"required_approving_review_count":1},"enforce_admins":{"enabled":true}}`), nil
	}
	warn := watchmanact.ProtectionWarningUnprotected
	for _, c := range []struct {
		repos    []string
		accepted map[string]bool
		text     string
		warned   []string
	}{
		{[]string{"/code/app", "/code/safe", "/code/hub"}, nil, "/code/app: " + warn + "\n/code/hub: " + warn, []string{"/code/app", "/code/hub"}},
		{[]string{"/code/hub"}, nil, warn, []string{"/code/hub"}},
		{[]string{"/code/safe"}, nil, "", []string{}},
		// An accepted one has no line; the other still names its repository.
		{[]string{"/code/app", "/code/hub"}, map[string]bool{"/code/app": true}, "/code/hub: " + warn, []string{"/code/hub"}},
		{[]string{"/code/hub"}, map[string]bool{"/code/hub": true}, "", []string{}},
		{[]string{"/Code/Hub"}, map[string]bool{"/code/hub": true}, "", []string{}}, // another spelling on APFS
	} {
		text, warned := watchmanProtectionWarning(context.Background(), c.repos, c.accepted)
		assert.Equal(t, c.text, text, c.repos)
		assert.Equal(t, c.warned, warned, c.repos)
	}
}

// Two covered sessions and no answer from the login shell: it is asked once.
// A session deleted while the hooks are checked is skipped, and a cancelled
// command waits for no shell.
func TestWatchmanGuardHookWarnings_OneHomeLookup(t *testing.T) {
	wb, _ := watchmanFixture(t)
	tid := goalTarget(t, wb)
	first, _ := armSession(t, wb, "copilot", tid, false)
	second, _ := armSession(t, wb, "copilot", tid, false)
	var path string
	d := openAgentsTestMain(t, &path)
	rows := []db.WatchmanArming{{Scope: "target", RefID: tid}}
	warn := func(ctx context.Context) string {
		var out string
		require.NoError(t, watchmanGuardHookWarnings(ctx, d, rows, &out))
		return out
	}
	const head = "Copilot: the Watchman guard hook is not installed ("

	dir := harnesstest.SetLoginShell(t, "echo x >> \"$HOME/asked\"\nexit 1\n") // a failure is asked again
	assert.Contains(t, warn(t.Context()), head)
	asked, err := os.ReadFile(filepath.Join(dir, "asked"))
	require.NoError(t, err)
	assert.Equal(t, "x\n", string(asked))

	require.NoError(t, os.Remove(filepath.Join(dir, "asked")))
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	var none string
	require.ErrorIs(t, watchmanGuardHookWarnings(gone, d, rows, &none), context.Canceled, "an interrupted arming ends")
	assert.NoFileExists(t, filepath.Join(dir, "asked"))

	orig := launchArgsOverrides
	t.Cleanup(func() { launchArgsOverrides = orig })
	home := t.TempDir()
	launchArgsOverrides = map[harness.ID]harness.Override{"copilot": {Home: func() string {
		_, err := d.Exec(`DELETE FROM terminal_sessions WHERE id IN (?, ?)`, first, second) // whichever comes next is gone
		assert.NoError(t, err)
		return home
	}}}
	assert.Equal(t, 1, strings.Count(warn(t.Context()), head))
}

// SIGTERM during a hung lookup ends the arming before anything is armed, and
// takes the login shell along.
func TestWatchmanGuardHookWarnings_SIGTERMEndsAHungLookup(t *testing.T) {
	wb, _ := watchmanFixture(t)
	tid := goalTarget(t, wb)
	armSession(t, wb, "copilot", tid, false)
	var path string
	d := openAgentsTestMain(t, &path)
	hung := harnesstest.SetHungLoginShell(t)
	var out string
	err := signalled(t, hung, func() error {
		return watchmanGuardHookWarnings(context.Background(), d, []db.WatchmanArming{{Scope: "target", RefID: tid}}, &out)
	})
	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, hung.Gone())
}

// Arming looks for the hook file where each covered session was launched,
// not where this process would launch one.
func TestWatchmanArm_LooksInEachSessionsHome(t *testing.T) {
	wb, _ := watchmanFixture(t)
	const with, without = "00000000-0000-4000-8000-000000000201", "00000000-0000-4000-8000-000000000202"
	home, bare, exe := t.TempDir(), t.TempDir(), writeFakeCodex(t)
	t.Setenv("COPILOT_HOME", t.TempDir())
	module, err := harness.Lookup("copilot")
	require.NoError(t, err)
	setup, _ := harness.As[harness.WorkbenchSetup](module)
	require.NoError(t, setup.InstallUser(harness.Env{LaunchHome: &harness.LaunchHome{Dir: home}}, exe))

	arm := func(sid, home string) string {
		tid := goalTarget(t, wb)
		id, _ := armSession(t, wb, "copilot", tid, false)
		var path string
		d := openAgentsTestMain(t, &path)
		_, err := d.Exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, sid, id)
		require.NoError(t, err)
		recordCopilotHome(t, d, sid, home)
		r, raw, err := armCLI(t, "arm", "--session", strconv.FormatInt(id, 10), "--check", "--json")
		require.NoError(t, err, raw)
		return r.HooksWarning
	}
	assert.Empty(t, arm(with, home))
	assert.Contains(t, arm(without, bare), "Copilot: the Watchman guard hook is not installed (")
}
