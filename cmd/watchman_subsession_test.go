package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/sessionstart"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
)

func subSessionOf(t *testing.T, wb, parent int64) int64 {
	t.Helper()
	id, _ := armSession(t, wb, "claude", nil, false)
	var path string
	_, err := openAgentsTestMain(t, &path).Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, id)
	require.NoError(t, err)
	return id
}

func coveredInCmd(t *testing.T, id int64) bool {
	t.Helper()
	var path string
	ok, err := openAgentsTestMain(t, &path).WatchmanItemCovered(id, 0)
	require.NoError(t, err)
	return ok
}

// replaceSession is session old replaced by a check-in's restart.
func replaceSession(t *testing.T, wb, old int64, target any) int64 {
	t.Helper()
	fresh, _ := armSession(t, wb, "claude", target, false)
	var path string
	d := openAgentsTestMain(t, &path)
	_, err := d.HandOverCheckinRestart(old, fresh)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE terminal_sessions SET finished_at = '2026-11-01T10:00:00.000Z' WHERE id = ?`, old)
	require.NoError(t, err)
	return fresh
}

// TestSubSession_MeetsFinishGateAndStopGuard: the Stop guard reads the owner
// as away in a covered sub-session, from the database and, with that
// unreadable, from the sidecar. The finish gate's half is in internal/tools.
func TestSubSession_MeetsFinishGateAndStopGuard(t *testing.T) {
	database, pid, row := stopGuardFixture(t)
	parent := insertHookRow(t, database, pid, "codex")
	_, err := database.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, row)
	require.NoError(t, err)
	armed, ok := askGuardSessionArmed(database, row, "")
	assert.False(t, armed, "nobody handed the parent over")
	assert.True(t, ok)

	armSessionForGuard(t, database, parent)
	armed, ok = askGuardSessionArmed(database, row, "")
	assert.True(t, armed)
	assert.True(t, ok)
	setOwnerPresence(t, database, row, time.Now())
	useAskGuardGen(t, &stubAskGuardGen{reply: e1Verdict})
	out, _, err := runAskGuardStopHook(t, strconv.FormatInt(pid, 10), strings.NewReader(guardPayload(e1Message, false)))
	require.NoError(t, err)
	assert.Equal(t, guardBlock(t, askGuardReasonAway), out)

	workspace := t.TempDir()
	_, err = watchmanact.RefreshSidecar(context.Background(), workspace, database)
	require.NoError(t, err)
	breakWatchmanArmingTable(t, database)
	armed, ok = askGuardSessionArmed(database, row, watchmanact.SidecarPath(workspace))
	assert.True(t, armed, "the sidecar names the sub-session")
	assert.True(t, ok)
}

// TestSubSession_GuardHookHoldsTheLimits: the guard hook stops a hard limit in
// a covered sub-session, and does with the database gone.
func TestSubSession_GuardHookHoldsTheLimits(t *testing.T) {
	id, folder := guardSession(t, false)
	var path string
	d := openAgentsTestMain(t, &path)
	var wb int64
	require.NoError(t, d.QueryRow(`SELECT project_id FROM terminal_sessions WHERE id = ?`, id).Scan(&wb))
	parent, _ := armSession(t, wb, "claude", nil, false)
	_, err := d.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, id)
	require.NoError(t, err)
	push := guardInput(t, "Bash", map[string]string{"command": "git push origin main"}, folder)
	var store *countingGuardStore
	out, _ := runGuardHook(guardDeps(t, &store), push)
	assert.Empty(t, out, "nobody handed the parent over")

	require.NoError(t, d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: parent, ArmedAt: time.Now(), ArmedBy: "cli"}))
	const parked = "Parked for the owner: main_ref — continue with other work"
	out, _ = runGuardHook(guardDeps(t, &store), push)
	assert.Equal(t, parked, guardDenial(t, out))

	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	_, err = watchmanact.RefreshSidecar(context.Background(), cfg.WorkspaceDir(), d)
	require.NoError(t, err)
	gone := guardDeps(t, &store)
	gone.open = func() (watchmanGuardStore, error) { return nil, errors.New("unable to open database file") }
	out, _ = runGuardHook(gone, push)
	assert.Equal(t, parked, guardDenial(t, out), "the sidecar decides")
}

// TestSubSession_CannotStartUnguardedAgent: a session covered through its
// parent, at any depth, is Watchman when it starts one.
func TestSubSession_CannotStartUnguardedAgent(t *testing.T) {
	opencodetest.Unguarded(t)
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	sessionHostForTest(t)
	spawnedFinishes(t)
	parent := insertHookRow(t, database, wb, "codex")
	child := insertHookRow(t, database, wb, "codex")
	grandchild := insertHookRow(t, database, wb, "codex")
	for sub, of := range map[int64]int64{child: parent, grandchild: child} {
		_, err := database.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, of, sub)
		require.NoError(t, err)
	}
	armSessionForGuard(t, database, parent)

	for _, caller := range []int64{child, grandchild} {
		t.Setenv(terminalSessionEnv, strconv.FormatInt(caller, 10))
		out, err := runSession(t, "start", "--workbench", strconv.FormatInt(wb, 10), "--agent", "opencode", "--json")
		require.Error(t, err)
		assert.Contains(t, out, sessionstart.CodeAgentUnguarded, "caller %d", caller)
	}
	var n int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM terminal_sessions`).Scan(&n))
	assert.Equal(t, 3, n, "no row written")
}

// TestSubSession_BriefNamesNoGoalThroughParent: the brief line of a session
// covered only through its parent names no goal of its own target.
func TestSubSession_BriefNamesNoGoalThroughParent(t *testing.T) {
	database, pid, row := claudeRowFixture(t)
	parent := insertHookRow(t, database, pid, "codex")
	_, err := database.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, row)
	require.NoError(t, err)
	armBriefSession(t, database, parent)
	target := db.SeedTestWorkbenchTarget(t, database, pid, sql.NullInt64{}, "Export")
	require.NoError(t, database.SetSessionTarget(row, sql.NullInt64{Int64: target, Valid: true}))
	_, err = database.Exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by)
		VALUES (?, 'ship it', '2026-12-10T09:00:00Z', 'owner_ui')`, target)
	require.NoError(t, err)

	out, _ := runBriefHook(t, pid, "")
	assert.Contains(t, out, watchmanBriefLine)
	assert.NotContains(t, out, watchmangoal.HandedOverText(target))

	armBriefSession(t, database, row)
	out, _ = runBriefHook(t, pid, "")
	assert.Contains(t, out, watchmangoal.HandedOverText(target), "handed over by itself: the goal is named")
}

func TestSubSession_TakeBackAloneNamesTheParent(t *testing.T) {
	wb, _ := watchmanFixture(t)
	parent, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
	child := subSessionOf(t, wb, parent)
	_, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(parent, 10))
	require.NoError(t, err, out)
	_, _, err = armCLI(t, "disarm", "--session", strconv.FormatInt(child, 10))
	require.ErrorContains(t, err, fmt.Sprintf("session %d was not handed to Watchman on its own: session %d covers it", child, parent))
	assert.Len(t, armingRows(t), 1)
	assert.Zero(t, countIn(t, `SELECT COUNT(*) FROM watchman_takebacks`))
}

// TestSubSession_TakeBackNamesWhatStays: after the parent's Take back the
// result names a sub-session handed over by itself, and one whose own row
// went says who covers it still.
func TestSubSession_TakeBackNamesWhatStays(t *testing.T) {
	wb, _ := watchmanFixture(t)
	target := goalTarget(t, wb)
	parent, _ := armSession(t, wb, "claude", target, false)
	own, _ := armSession(t, wb, "claude", target, false)
	var path string
	_, err := openAgentsTestMain(t, &path).Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, own)
	require.NoError(t, err)
	for _, id := range []int64{parent, own} {
		_, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(id, 10))
		require.NoError(t, err, out)
	}
	_, out, err := armCLI(t, "disarm", "--session", strconv.FormatInt(own, 10))
	require.NoError(t, err, out)
	assert.Contains(t, out, fmt.Sprintf("Watchman still decides in session %d: session %d covers it.", own, parent))
	_, out, err = armCLI(t, "arm", "--undo-take-back", "--session", strconv.FormatInt(own, 10))
	require.NoError(t, err, out)
	assert.NotContains(t, out, "Back with Watchman too")

	_, out, err = armCLI(t, "disarm", "--session", strconv.FormatInt(parent, 10))
	require.NoError(t, err, out)
	assert.Contains(t, out, fmt.Sprintf("Taken back. Watchman still has: session %d.", own))
	assert.NotContains(t, out, "Released with it")
}

func TestSubSession_TakeBackOfReplacementReleasesTheOldOne(t *testing.T) {
	wb, _ := watchmanFixture(t)
	target := goalTarget(t, wb)
	old, _ := armSession(t, wb, "claude", target, false)
	child := subSessionOf(t, wb, old)
	_, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(old, 10))
	require.NoError(t, err, out)
	fresh := replaceSession(t, wb, old, target)
	require.True(t, coveredInCmd(t, child))
	id := strconv.FormatInt(fresh, 10)

	_, out, err = armCLI(t, "disarm", "--session", id)
	require.NoError(t, err, out)
	assert.Contains(t, out, fmt.Sprintf("Taken back: Watchman has nothing now.\nReleased with it: session %d\n", old))
	assert.False(t, coveredInCmd(t, child))

	_, out, err = armCLI(t, "arm", "--undo-take-back", "--session", id)
	require.NoError(t, err, out)
	assert.Contains(t, out, fmt.Sprintf("Back with Watchman too: session %d\n", old))
	assert.True(t, coveredInCmd(t, child))

	_, out, err = armCLI(t, "disarm", "--session", id, "--json")
	require.NoError(t, err, out)
	assert.Contains(t, out, `"released"`)
	r, out, err := armCLI(t, "arm", "--undo-take-back", "--session", id, "--json")
	require.NoError(t, err, out)
	assert.Equal(t, []int64{old}, r.Restored)

	// The target's Take back releases the replaced ones of its sessions; the
	// new session's own hand-over stays and is named.
	_, out, err = armCLI(t, "arm", "--target", strconv.FormatInt(target, 10))
	require.NoError(t, err, out)
	_, out, err = armCLI(t, "disarm", "--target", strconv.FormatInt(target, 10))
	require.NoError(t, err, out)
	assert.Contains(t, out, fmt.Sprintf("Watchman still has: session %d.\nReleased with it: session %d\n", fresh, old))
	assert.False(t, coveredInCmd(t, child))
}
