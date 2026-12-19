package daemon

import (
	"bytes"
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations/builtin"
	"watchtower/internal/db"
)

// newApprovalTestDaemon is a daemon on a test database with a runnable
// needs-approval built-in row (Task 8 ships its recipe) and a fake executor.
func newApprovalTestDaemon(t *testing.T) (*Daemon, *db.DB, *fakeAutomationRunner, *bytes.Buffer, int64) {
	t.Helper()
	orch, cfg, _ := testDaemonWithTempHome(t)
	database := db.OpenTestDB(t)
	d := newDaemon(orch, cfg)
	var logs bytes.Buffer
	d.SetLogger(log.New(&logs, "", 0))
	d.SetDB(database)
	exec := &fakeAutomationRunner{}
	d.SetAutomations(&fakeAutomationRunner{}, exec)
	now := time.Now().UTC()
	id, err := database.UpsertBuiltinAutomation(db.Automation{
		BuiltinID: builtin.NeedsApprovalID, Slug: builtin.NeedsApprovalID, Name: "Needs approval",
		TriggerKind: "event", TriggerSpec: `{"type":"approval"}`, OutputsJSON: `["inbox"]`,
		RecipeText: "---\nname: Needs approval\n---\n", ContentHash: "c", ApprovalHash: "h",
	})
	require.NoError(t, err)
	require.NoError(t, database.ConfirmShippedBuiltin(id, "c", "h", now))
	require.NoError(t, database.SetBuiltinEnabled(builtin.NeedsApprovalID, true, now))
	return d, database, exec, &logs, id
}

func queuedRuns(t *testing.T, database *db.DB, id int64) int {
	t.Helper()
	runs, err := database.ListAutomationRuns(id, 0)
	require.NoError(t, err)
	n := 0
	for _, r := range runs {
		if r.Status == db.RunQueued {
			n++
		}
	}
	return n
}

func TestDaemon_ApprovalSweepAfterUnsnooze(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "daemon.go", nil, 0)
	require.NoError(t, err)
	order := topLevelCallOrder(daemonFunc(t, file, "runSync", true))
	sweep, ok := order["phaseApprovalSweep"]
	require.True(t, ok, "runSync must run phaseApprovalSweep")
	assert.Greater(t, sweep, order["phaseUnsnooze"])
}

func TestApprovalSweep_FiresAndWakesTheExecutor(t *testing.T) {
	d, database, exec, _, id := newApprovalTestDaemon(t)
	_, err := database.InsertReminder(db.Reminder{Note: "ping acme", RemindAt: "2000-01-01T00:00:00Z"})
	require.NoError(t, err)
	d.phaseApprovalSweep(context.Background())
	assert.Equal(t, 1, queuedRuns(t, database, id))
	assert.Equal(t, int32(1), exec.wakes.Load())
}

// TestApprovalSweep_ClosesStaleProposalsThenRedrawsOnce (board #1237): the
// sweep closes what waited past db.ApprovalMaxWait and redraws Needs approval
// with one queued run, not one per closed row.
func TestApprovalSweep_ClosesStaleProposalsThenRedrawsOnce(t *testing.T) {
	d, database, _, logs, id := newApprovalTestDaemon(t)
	old := time.Now().Add(-db.ApprovalMaxWait - time.Hour).UTC().Format("2006-01-02T15:04:05Z")
	var ids []int64
	for range 3 {
		aid, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{}`})
		require.NoError(t, err)
		_, err = database.Exec(`UPDATE agent_actions SET created_at = ? WHERE id = ?`, old, aid)
		require.NoError(t, err)
		ids = append(ids, aid)
	}
	fresh, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{}`})
	require.NoError(t, err)

	d.phaseApprovalSweep(context.Background())
	for _, aid := range ids {
		row, err := database.GetAgentAction(aid)
		require.NoError(t, err)
		assert.Equal(t, "failed", row.Status)
		assert.Equal(t, db.ExpiredNoAnswer, row.Error)
		assert.NotEmpty(t, row.DismissedAt)
	}
	row, err := database.GetAgentAction(fresh)
	require.NoError(t, err)
	assert.Equal(t, "pending", row.Status)
	assert.Contains(t, logs.String(), "closed 3 proposal(s)")
	assert.Equal(t, 1, queuedRuns(t, database, id), "one redraw")
}

func TestApprovalSweep_ReadErrorLoggedCycleContinues(t *testing.T) {
	d, database, _, logs, id := newApprovalTestDaemon(t)
	_, err := database.Exec(`DROP TABLE reminders`)
	require.NoError(t, err)
	d.phaseApprovalSweep(context.Background()) // returns: the cycle goes on
	assert.Contains(t, logs.String(), "approval sweep: ")
	assert.Zero(t, queuedRuns(t, database, id))
}

// The daemon's hook: Fire with the in-process executor wake, replacing a
// hook a registry built during wiring set.
func TestDaemon_InstallApprovalHookWakesInProcess(t *testing.T) {
	d, database, exec, logs, id := newApprovalTestDaemon(t)
	database.SetApprovalHook(func(string) { t.Error("the wiring-time hook was kept") })
	d.installApprovalHook()
	_, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{}`})
	require.NoError(t, err)
	assert.Equal(t, 1, queuedRuns(t, database, id))
	assert.Equal(t, int32(1), exec.wakes.Load())
	assert.False(t, strings.Contains(logs.String(), "approval hook"), logs.String())
}

// Run installs the daemon's own approval hook, replacing the one a tool
// registry set while the daemon was wired.
func TestDaemon_RunInstallsInProcessApprovalHook(t *testing.T) {
	d, database, exec, _, id := newApprovalTestDaemon(t)
	wiring := false
	database.SetApprovalHook(func(string) { wiring = true })
	require.NoError(t, runDaemonCycles(t, d, 1)) // Run installs the hook before its first cycle

	before := exec.wakes.Load()
	_, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{}`})
	require.NoError(t, err)
	assert.False(t, wiring, "Run replaced the wiring-time hook")
	assert.Equal(t, 1, queuedRuns(t, database, id))
	assert.Equal(t, before+1, exec.wakes.Load(), "the in-process executor was woken")
}

// TestApprovalSweep_CloseErrorLoggedRedrawStillRuns (board #1237): when the
// expiry close fails, the workspace closes it already made are logged by id
// with the error, and the Needs approval redraw still runs.
func TestApprovalSweep_CloseErrorLoggedRedrawStillRuns(t *testing.T) {
	d, database, exec, logs, id := newApprovalTestDaemon(t)
	gone, err := database.InsertAgentAction(db.AgentAction{Tool: db.SlackSendTool,
		ArgsJSON: `{"text":"hi","target":{"account_id":9999,"channel_id":"C1"}}`})
	require.NoError(t, err)
	old, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{}`})
	require.NoError(t, err)
	_, err = database.Exec(`UPDATE agent_actions SET created_at = ? WHERE id = ?`,
		time.Now().Add(-db.ApprovalMaxWait-time.Hour).UTC().Format("2006-01-02T15:04:05Z"), old)
	require.NoError(t, err)
	_, err = database.Exec(`CREATE TRIGGER refuse_expiry BEFORE UPDATE ON agent_actions
		WHEN NEW.error = '` + db.ExpiredNoAnswer + `' BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	require.NoError(t, err)
	_, err = database.InsertReminder(db.Reminder{Note: "ping acme", RemindAt: "2000-01-01T00:00:00Z"})
	require.NoError(t, err)

	d.phaseApprovalSweep(context.Background())
	out := logs.String()
	assert.Contains(t, out, fmt.Sprintf("closed 1 proposal(s), their Slack workspace is disabled or removed: ids [%d]", gone))
	assert.Contains(t, out, "approval sweep: closing stale proposals:")
	assert.Contains(t, out, "refused")
	assert.Equal(t, 1, queuedRuns(t, database, id), "the redraw still runs")
	assert.Equal(t, int32(1), exec.wakes.Load())
}

// TestApprovalSweep_LogNamesAtMostTwentyIDs: a big close names the first
// staleLogIDs ids and counts the rest.
func TestApprovalSweep_LogNamesAtMostTwentyIDs(t *testing.T) {
	d, _, _, logs, _ := newApprovalTestDaemon(t)
	ids := make([]int64, 25)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	d.logStaleClosed("no answer in 7 days", ids)
	d.logStaleClosed("no answer in 7 days", nil)
	assert.Equal(t, "approval sweep: closed 25 proposal(s), no answer in 7 days: "+
		"ids [1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20] and 5 more\n", logs.String())
}

// insertStrandedArtifactEdit is an artifact_edit row its process left in
// executing an hour ago.
func insertStrandedArtifactEdit(t *testing.T, database *db.DB) int64 {
	t.Helper()
	id, err := database.InsertAgentAction(db.AgentAction{Tool: "artifact_edit",
		ArgsJSON: `{"key":"plan","base_version":1,"edits":[{"old_text":"private words","new_text":"b"}]}`})
	require.NoError(t, err)
	_, err = database.Exec(`UPDATE agent_actions SET status = 'executing', created_at = ? WHERE id = ?`,
		time.Now().Add(-time.Hour).UTC().Format("2006-01-02T15:04:05Z"), id)
	require.NoError(t, err)
	return id
}

// The sweep drops the text of an edit whose process died and leaves its
// status alone.
func TestApprovalSweep_ScrubsStrandedArtifactEdit(t *testing.T) {
	d, database, _, logs, _ := newApprovalTestDaemon(t)
	id := insertStrandedArtifactEdit(t, database)
	d.phaseApprovalSweep(context.Background())
	var args, status string
	require.NoError(t, database.QueryRow(`SELECT args_json, status FROM agent_actions WHERE id = ?`, id).Scan(&args, &status))
	assert.JSONEq(t, `{"key":"plan","base_version":1,"edit_count":1}`, args)
	assert.Equal(t, "executing", status)
	assert.NotContains(t, logs.String(), "private words")
}

// A scrub that fails is logged without the text, and the stale proposals are
// still closed.
func TestApprovalSweep_ScrubErrorDoesNotStopTheCloses(t *testing.T) {
	d, database, _, logs, id := newApprovalTestDaemon(t)
	insertStrandedArtifactEdit(t, database)
	old, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{}`})
	require.NoError(t, err)
	_, err = database.Exec(`UPDATE agent_actions SET created_at = ? WHERE id = ?`,
		time.Now().Add(-db.ApprovalMaxWait-time.Hour).UTC().Format("2006-01-02T15:04:05Z"), old)
	require.NoError(t, err)
	_, err = database.Exec(`CREATE TRIGGER refuse_scrub BEFORE UPDATE OF args_json ON agent_actions
		BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	require.NoError(t, err)
	_, err = database.InsertReminder(db.Reminder{Note: "ping acme", RemindAt: "2000-01-01T00:00:00Z"})
	require.NoError(t, err)

	d.phaseApprovalSweep(context.Background())
	var status string
	require.NoError(t, database.QueryRow(`SELECT status FROM agent_actions WHERE id = ?`, old).Scan(&status))
	assert.Equal(t, "failed", status, "the stale proposal is closed")
	assert.Contains(t, logs.String(), "approval sweep: clearing stranded artifact edits:")
	assert.NotContains(t, logs.String(), "private words")
	assert.Equal(t, 1, queuedRuns(t, database, id), "the redraw still runs")
}
