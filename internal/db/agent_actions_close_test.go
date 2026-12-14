package db

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testTS = "2006-01-02T15:04:05Z"

// ageAction backdates row id: created_at, and applied_at for a failed row.
func ageAction(t *testing.T, d *DB, id int64, at time.Time) {
	t.Helper()
	ts := at.UTC().Format(testTS)
	_, err := d.Exec(`UPDATE agent_actions SET created_at = ?,
		applied_at = CASE WHEN status = 'failed' THEN ? ELSE applied_at END WHERE id = ?`, ts, ts, id)
	require.NoError(t, err)
}

func insertCloseAction(t *testing.T, d *DB, a AgentAction) int64 {
	t.Helper()
	if a.ArgsJSON == "" {
		a.ArgsJSON = `{}`
	}
	id, err := d.InsertAgentAction(a)
	require.NoError(t, err)
	return id
}

func getAction(t *testing.T, d *DB, id int64) *AgentAction {
	t.Helper()
	row, err := d.GetAgentAction(id)
	require.NoError(t, err)
	require.NotNil(t, row)
	return row
}

func countAwaiting(t *testing.T, d *DB, id int64) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_actions WHERE id = ? AND `+AwaitingOwnerClause(), id).Scan(&n))
	return n
}

// TestRejectAgentAction_KeepsAFailedRowsError: a failed row closed by the
// owner lands rejected with its error kept; a pending one with none; a
// dismissed failed row, an applied, approved or executing row never moves.
func TestRejectAgentAction_KeepsAFailedRowsError(t *testing.T) {
	d := openTestDB(t)
	pending := insertCloseAction(t, d, AgentAction{Tool: "x"})
	failed := insertCloseAction(t, d, AgentAction{Tool: "x", Status: "failed"})
	_, err := d.Exec(`UPDATE agent_actions SET error = 'boom' WHERE id = ?`, failed)
	require.NoError(t, err)

	ok, err := d.RejectAgentAction(failed, []string{"pending", "failed"})
	require.NoError(t, err)
	assert.True(t, ok)
	row := getAction(t, d, failed)
	assert.Equal(t, "rejected", row.Status)
	assert.Equal(t, "boom", row.Error, "the failure stays on the record")
	assert.NotEmpty(t, row.DecidedAt)
	assert.Zero(t, countAwaiting(t, d, failed))

	ok, err = d.RejectAgentAction(pending, []string{"pending", "failed"})
	require.NoError(t, err)
	assert.True(t, ok)
	row = getAction(t, d, pending)
	assert.Equal(t, "rejected", row.Status)
	assert.Empty(t, row.Error)

	for _, status := range []string{"applied", "approved", "executing", "rejected"} {
		id := insertCloseAction(t, d, AgentAction{Tool: "x", Status: status})
		ok, err := d.RejectAgentAction(id, []string{"pending", "failed"})
		require.NoError(t, err)
		assert.False(t, ok, status)
		assert.Equal(t, status, getAction(t, d, id).Status)
	}
	dismissed := insertCloseAction(t, d, AgentAction{Tool: "x", Status: "failed"})
	_, err = d.DismissAgentAction(dismissed, "")
	require.NoError(t, err)
	ok, err = d.RejectAgentAction(dismissed, []string{"failed"})
	require.NoError(t, err)
	assert.False(t, ok, "a dismissed failed row is settled")
	assert.Equal(t, "failed", getAction(t, d, dismissed).Status)
}

// TestSettleAgentAction_ClosesAsASettledFailure: the row lands failed with
// the reason and dismissed_at stamped, so nothing waits on the owner.
func TestSettleAgentAction_ClosesAsASettledFailure(t *testing.T) {
	d := openTestDB(t)
	id := insertCloseAction(t, d, AgentAction{Tool: "x", Status: "executing"})
	var refs []string
	d.SetApprovalHook(func(ref string) { refs = append(refs, ref) })
	ok, err := d.SettleAgentAction(id, []string{"executing"}, "gone for good")
	require.NoError(t, err)
	assert.True(t, ok)
	row := getAction(t, d, id)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, "gone for good", row.Error)
	assert.NotEmpty(t, row.DismissedAt)
	assert.NotEmpty(t, row.AppliedAt)
	assert.Zero(t, countAwaiting(t, d, id))
	assert.Equal(t, []string{ActionRef(id)}, refs)

	ok, err = d.SettleAgentAction(id, []string{"executing"}, "again")
	require.NoError(t, err)
	assert.False(t, ok)
}

// TestCloseStaleAgentActions_ExpiresAfterMaxWait: a pending row older than
// the wait, and a failed row whose failure is older, close as settled
// failures; a row on the boundary's young side, and every row not waiting on
// the owner, are untouched.
func TestCloseStaleAgentActions_ExpiresAfterMaxWait(t *testing.T) {
	require.Equal(t, 7*24*time.Hour, ApprovalMaxWait, "the owner's answer in ask #1128: 7 days")
	d := openTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	cutoff := now.Add(-ApprovalMaxWait)

	oldPending := insertCloseAction(t, d, AgentAction{Tool: "create_target"})
	ageAction(t, d, oldPending, cutoff.Add(-time.Second))
	youngPending := insertCloseAction(t, d, AgentAction{Tool: "create_target"})
	ageAction(t, d, youngPending, cutoff.Add(time.Second))
	oldFailed := insertCloseAction(t, d, AgentAction{Tool: "create_jira_issue", Status: "failed"})
	_, err := d.Exec(`UPDATE agent_actions SET error = 'jira said no' WHERE id = ?`, oldFailed)
	require.NoError(t, err)
	ageAction(t, d, oldFailed, cutoff.Add(-time.Hour))
	// Proposed long ago, failed yesterday: its wait starts at the failure.
	recentFailure := insertCloseAction(t, d, AgentAction{Tool: "create_jira_issue", Status: "failed"})
	ageAction(t, d, recentFailure, cutoff.Add(-time.Hour))
	_, err = d.Exec(`UPDATE agent_actions SET applied_at = ? WHERE id = ?`, now.Add(-24*time.Hour).Format(testTS), recentFailure)
	require.NoError(t, err)

	untouched := map[int64]string{}
	for _, status := range []string{"approved", "executing", "applied", "rejected"} {
		id := insertCloseAction(t, d, AgentAction{Tool: "create_target", Status: status})
		ageAction(t, d, id, cutoff.Add(-48*time.Hour))
		untouched[id] = status
	}

	var refs []string
	d.SetApprovalHook(func(ref string) { refs = append(refs, ref) })
	closed, err := closeIDs(d, now)
	require.NoError(t, err)
	assert.ElementsMatch(t, []int64{oldPending, oldFailed}, closed)
	assert.ElementsMatch(t, []string{ActionRef(oldPending), ActionRef(oldFailed)}, refs, "each close notifies")

	row := getAction(t, d, oldPending)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, ExpiredNoAnswer, row.Error)
	assert.NotEmpty(t, row.DismissedAt)
	assert.NotEmpty(t, row.AppliedAt)
	assert.Zero(t, countAwaiting(t, d, oldPending))

	row = getAction(t, d, oldFailed)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, "jira said no ("+ExpiredNoAnswer+")", row.Error)
	assert.NotEmpty(t, row.DismissedAt)
	assert.Zero(t, countAwaiting(t, d, oldFailed))

	assert.Equal(t, "pending", getAction(t, d, youngPending).Status)
	assert.Equal(t, 1, countAwaiting(t, d, recentFailure))
	for id, status := range untouched {
		row := getAction(t, d, id)
		assert.Equal(t, status, row.Status)
		assert.Empty(t, row.DismissedAt)
	}

	again, err := closeIDs(d, now)
	require.NoError(t, err)
	assert.Empty(t, again, "a closed row is not closed twice")
}

// TestCloseStaleAgentActions_SlackSendToAGoneWorkspace: a send pinned to a
// disabled, removed, purged or missing workspace closes now, whatever its
// age; one pinned to a live workspace, or with no workspace chosen yet,
// waits.
func TestCloseStaleAgentActions_SlackSendToAGoneWorkspace(t *testing.T) {
	d := openTestDB(t)
	now := time.Now().UTC()
	live, err := d.CreateSlackAccount(SlackAccount{})
	require.NoError(t, err)
	disabled, err := d.CreateSlackAccount(SlackAccount{})
	require.NoError(t, err)
	require.NoError(t, d.SetSlackAccountEnabled(disabled, false))
	removed, err := d.CreateSlackAccount(SlackAccount{})
	require.NoError(t, err)
	require.NoError(t, d.SetSlackAccountRemoved(removed))
	purged, err := d.CreateSlackAccount(SlackAccount{})
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE slack_accounts SET status = 'purged' WHERE id = ?`, purged)
	require.NoError(t, err)

	send := func(account int64, status string) int64 {
		args := `{"text":"hi","target":{"account_id":` + strconv.FormatInt(account, 10) + `,"channel_id":"C1"}}`
		return insertCloseAction(t, d, AgentAction{Tool: SlackSendTool, ArgsJSON: args, Status: status})
	}
	failedWith := func(account int64, msg string) int64 {
		id := send(account, "failed")
		_, err := d.Exec(`UPDATE agent_actions SET error = ? WHERE id = ?`, msg, id)
		require.NoError(t, err)
		return id
	}
	const disabledMsg = "nothing was sent: slack workspace w is disabled or removed; enable it and ask for the message again"
	gone := []int64{send(disabled, "pending"), send(removed, "pending"), send(9999, "pending"),
		failedWith(purged, disabledMsg),
		failedWith(9999, "nothing was sent: slack workspace #9999 is gone; ask for the message again")}
	failedDisabled := failedWith(disabled, disabledMsg)
	gone = append(gone, failedDisabled)
	waiting := []int64{
		send(live, "pending"), send(live, "failed"),
		insertCloseAction(t, d, AgentAction{Tool: SlackSendTool, ArgsJSON: `{"text":"hi","candidates":[{"account_id":2}]}`}),
		// A failure that may have posted (or any other failure): its Retry
		// looks for the landed message, so the workspace rule leaves it.
		failedWith(disabled, "slack chat.postMessage: context deadline exceeded"),
		failedWith(removed, "slack workspace w is disabled or removed; enable it and ask for the message again"),
		send(disabled, "failed"),
	}
	decided := send(disabled, "applied")

	closed, err := closeIDs(d, now)
	require.NoError(t, err)
	assert.ElementsMatch(t, gone, closed)
	for _, id := range gone {
		row := getAction(t, d, id)
		assert.Equal(t, "failed", row.Status, id)
		assert.NotEmpty(t, row.DismissedAt, id)
	}
	assert.Equal(t, SlackWorkspaceGone, getAction(t, d, gone[0]).Error)
	assert.Equal(t, disabledMsg, getAction(t, d, failedDisabled).Error,
		"a failed row keeps the error that already says why")
	for _, id := range waiting {
		assert.Equal(t, 1, countAwaiting(t, d, id), id)
	}
	assert.Equal(t, "applied", getAction(t, d, decided).Status)
}

// TestCloseStaleAgentActions_LeavesAWaitingAutomationRunsRow: a proposal an
// unfinished automation run waits on is the run's to resolve (its own
// pause_timeout_hours); once the run is over the row expires like any other.
func TestCloseStaleAgentActions_LeavesAWaitingAutomationRunsRow(t *testing.T) {
	d := openTestDB(t)
	now := time.Now().UTC()
	autoID, err := d.UpsertBuiltinAutomation(Automation{
		BuiltinID: "b", Slug: "b", Name: "B", TriggerKind: "manual", TriggerSpec: `{}`, OutputsJSON: `[]`,
		RecipeText: "---\nname: B\n---\n", ContentHash: "c", ApprovalHash: "h",
	})
	require.NoError(t, err)
	runID, _, err := d.EnqueueAutomationRun(EnqueueRequest{AutomationID: autoID, Trigger: TriggerManual, Now: now})
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE automation_runs SET status = 'waiting' WHERE id = ?`, runID)
	require.NoError(t, err)

	row := insertCloseAction(t, d, AgentAction{Tool: "create_target", ContextType: "automation_run",
		ContextID: strconv.FormatInt(runID, 10)})
	ageAction(t, d, row, now.Add(-ApprovalMaxWait-time.Hour))

	closed, err := closeIDs(d, now)
	require.NoError(t, err)
	assert.Empty(t, closed)
	assert.Equal(t, "pending", getAction(t, d, row).Status)

	_, err = d.Exec(`UPDATE automation_runs SET status = 'expired' WHERE id = ?`, runID)
	require.NoError(t, err)
	closed, err = closeIDs(d, now)
	require.NoError(t, err)
	assert.Equal(t, []int64{row}, closed)
}

// TestCloseStaleAgentActions_NeverAWorkbenchAuditRow: a row that is no
// approval (a workbench's direct-apply audit row) is not the sweep's.
func TestCloseStaleAgentActions_NeverAWorkbenchAuditRow(t *testing.T) {
	d := openTestDB(t)
	now := time.Now().UTC()
	id := insertCloseAction(t, d, AgentAction{Tool: "create_target", ContextType: "project", ContextID: "1", Status: "failed"})
	ageAction(t, d, id, now.Add(-ApprovalMaxWait-time.Hour))
	closed, err := closeIDs(d, now)
	require.NoError(t, err)
	assert.Empty(t, closed)
	assert.Empty(t, getAction(t, d, id).DismissedAt)
}

// TestCloseStaleAgentActions_NeverASessionAppliedCall (review of #1237): a
// chat's built-in call or a claude.ai connector call is its session's to
// settle, and one whose outcome is unknown waits for the owner's Dismiss
// (AGENT-07) — the sweep leaves both, however old.
func TestCloseStaleAgentActions_NeverASessionAppliedCall(t *testing.T) {
	d := openTestDB(t)
	now := time.Now().UTC()
	var ids []int64
	for _, tool := range SessionAppliedTools() {
		for _, status := range []string{"pending", "failed"} {
			id := insertCloseAction(t, d, AgentAction{Tool: tool, Status: status})
			_, err := d.Exec(`UPDATE agent_actions SET error = 'session ended while the call ran; outcome unknown' WHERE id = ? AND status = 'failed'`, id)
			require.NoError(t, err)
			ageAction(t, d, id, now.Add(-ApprovalMaxWait-24*time.Hour))
			ids = append(ids, id)
		}
	}
	closed, err := closeIDs(d, now)
	require.NoError(t, err)
	assert.Empty(t, closed)
	for _, id := range ids {
		row := getAction(t, d, id)
		assert.Empty(t, row.DismissedAt, row.Tool)
	}
}

// TestSessionAppliedToolsMatchFixture: the sweep's exclusion list equals the
// registry's AppliedBySession tools (internal/tools/testdata/
// session_applied_tools.json, pinned to the real registry in cmd).
func TestSessionAppliedToolsMatchFixture(t *testing.T) {
	raw, err := os.ReadFile("../tools/testdata/session_applied_tools.json")
	require.NoError(t, err)
	var want []string
	require.NoError(t, json.Unmarshal(raw, &want))
	assert.Equal(t, want, SessionAppliedTools())
}

// closeIDs is CloseStaleAgentActions' closed rows, every reason.
func closeIDs(d *DB, now time.Time) ([]int64, error) {
	closed, err := d.CloseStaleAgentActions(now)
	return closed.IDs(), err
}

// TestCloseStaleAgentActions_ReturnsTheGoneRowsWithASecondStatementsError:
// the workspace rule's closes are committed before the expiry statement
// runs, so its failure still reports them, by reason.
func TestCloseStaleAgentActions_ReturnsTheGoneRowsWithASecondStatementsError(t *testing.T) {
	d := openTestDB(t)
	now := time.Now()
	gone := insertCloseAction(t, d, AgentAction{Tool: SlackSendTool, ArgsJSON: `{"text":"hi","target":{"account_id":9999,"channel_id":"C1"}}`})
	old := insertCloseAction(t, d, AgentAction{Tool: "create_target"})
	ageAction(t, d, old, now.Add(-ApprovalMaxWait-time.Hour))
	_, err := d.Exec(`CREATE TRIGGER refuse_expiry BEFORE UPDATE ON agent_actions
		WHEN NEW.error = '` + ExpiredNoAnswer + `' BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	require.NoError(t, err)

	closed, err := d.CloseStaleAgentActions(now)
	require.Error(t, err)
	assert.Equal(t, []int64{gone}, closed.Gone)
	assert.Empty(t, closed.Expired)
	assert.Equal(t, "failed", getAction(t, d, gone).Status)
	assert.Equal(t, "pending", getAction(t, d, old).Status)
}

// TestCloseStaleAgentActions_DrainsPastTheLimitOverCalls: one statement
// closes at most staleCloseLimit rows; the next sweep closes the rest, and
// every row notifies the hook exactly once.
func TestCloseStaleAgentActions_DrainsPastTheLimitOverCalls(t *testing.T) {
	d := openTestDB(t)
	now := time.Now()
	_, err := d.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		INSERT INTO agent_actions (tool, args_json, status, created_at) SELECT 'create_target', '{}', 'pending', ? FROM n`,
		staleCloseLimit+3, now.Add(-ApprovalMaxWait-time.Hour).UTC().Format(testTS))
	require.NoError(t, err)
	seen := map[string]int{}
	d.SetApprovalHook(func(ref string) { seen[ref]++ })

	first, err := d.CloseStaleAgentActions(now)
	require.NoError(t, err)
	assert.Len(t, first.Expired, staleCloseLimit)
	second, err := d.CloseStaleAgentActions(now)
	require.NoError(t, err)
	assert.Len(t, second.Expired, 3)
	third, err := d.CloseStaleAgentActions(now)
	require.NoError(t, err)
	assert.Empty(t, third.IDs())

	assert.Len(t, seen, staleCloseLimit+3)
	for ref, n := range seen {
		assert.Equal(t, 1, n, ref)
	}
}

// TestCloseStaleAgentActions_FailedRowWithNoStampOrError: a failed row with
// no applied_at waits from its proposal; with no error it gets the reason
// alone, and its close stamps applied_at.
func TestCloseStaleAgentActions_FailedRowWithNoStampOrError(t *testing.T) {
	d := openTestDB(t)
	now := time.Now()
	bare := func(at time.Time) int64 {
		id := insertCloseAction(t, d, AgentAction{Tool: "create_jira_issue", Status: "failed"})
		ageAction(t, d, id, at)
		_, err := d.Exec(`UPDATE agent_actions SET applied_at = '', error = '' WHERE id = ?`, id)
		require.NoError(t, err)
		return id
	}
	old := bare(now.Add(-ApprovalMaxWait - time.Hour))
	young := bare(now.Add(-time.Hour))

	closed, err := d.CloseStaleAgentActions(now)
	require.NoError(t, err)
	assert.Equal(t, []int64{old}, closed.Expired)
	row := getAction(t, d, old)
	assert.Equal(t, ExpiredNoAnswer, row.Error)
	assert.NotEmpty(t, row.AppliedAt)
	assert.NotEmpty(t, row.DismissedAt)
	assert.Equal(t, 1, countAwaiting(t, d, young))
}

// TestCloseStaleAgentActions_BothRulesCloseOnce: an old send to a gone
// workspace closes once, by the workspace rule, with its reason.
func TestCloseStaleAgentActions_BothRulesCloseOnce(t *testing.T) {
	d := openTestDB(t)
	now := time.Now()
	id := insertCloseAction(t, d, AgentAction{Tool: SlackSendTool, ArgsJSON: `{"text":"hi","target":{"account_id":9999,"channel_id":"C1"}}`})
	ageAction(t, d, id, now.Add(-ApprovalMaxWait-time.Hour))
	var refs []string
	d.SetApprovalHook(func(ref string) { refs = append(refs, ref) })

	closed, err := d.CloseStaleAgentActions(now)
	require.NoError(t, err)
	assert.Equal(t, []int64{id}, closed.Gone)
	assert.Empty(t, closed.Expired)
	assert.Equal(t, []string{ActionRef(id)}, refs)
	assert.Equal(t, SlackWorkspaceGone, getAction(t, d, id).Error)
}

// TestConnectorCallSQLFollowsTheRegisteredNames (harness modules Task 9):
// the "waits on the owner" SQL, the needs-approval run's clause and the stale
// sweep read the registered connector-call names, so a second module's
// connector tool is settled like claude.ai's and an unregistered name is an
// ordinary tool.
// The registration is process-global: these tests swap it, so they never
// call t.Parallel and no parallel test of this package reads it meanwhile.
func TestConnectorCallSQLFollowsTheRegisteredNames(t *testing.T) {
	RegisterConnectorCallTools(func() []string { return []string{"other_connector_call"} })
	t.Cleanup(func() { RegisterConnectorCallTools(testConnectorCallTools) })
	d := openTestDB(t)
	now := time.Now().UTC()
	failed := func(tool, errText string) int64 {
		id := insertCloseAction(t, d, AgentAction{Tool: tool, Status: "failed"})
		_, err := d.Exec(`UPDATE agent_actions SET error = ? WHERE id = ?`, errText, id)
		require.NoError(t, err)
		ageAction(t, d, id, now.Add(-ApprovalMaxWait-24*time.Hour))
		return id
	}
	settled := failed("other_connector_call", "connector refused")
	unknown := failed("other_connector_call", "session ended while the call ran; outcome unknown")
	ordinary := failed("unregistered_call", "connector refused")

	assert.Equal(t, 0, countAwaiting(t, d, settled), "a settled connector call waits on nobody")
	assert.Equal(t, 1, countAwaiting(t, d, unknown), "an unknown outcome waits for Dismiss")
	assert.Equal(t, 1, countAwaiting(t, d, ordinary), "an unregistered name is an ordinary failed row")
	var open int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_actions WHERE id IN (?, ?) AND `+openActionClause(),
		settled, unknown).Scan(&open))
	assert.Equal(t, 1, open, "the needs-approval run's clause: only the unknown outcome")
	assert.Contains(t, SessionAppliedTools(), "other_connector_call")

	closed, err := closeIDs(d, now)
	require.NoError(t, err)
	assert.Equal(t, []int64{ordinary}, closed, "the sweep leaves both connector calls to their session and Dismiss")
}

// With nothing registered (a process or test binary that reaches db without
// internal/harness/all) the stored name still counts: claude_ai_connector_call
// is data every existing row carries, so it is db's floor. A settled failed
// call waits on nobody, an unknown outcome still waits for Dismiss, and the
// sweep closes neither (AGENT-05, AGENT-07).
func TestConnectorCallStoredNameIsTheFloor(t *testing.T) {
	RegisterConnectorCallTools(nil)
	t.Cleanup(func() { RegisterConnectorCallTools(testConnectorCallTools) })
	assert.Equal(t, []string{"claude_ai_connector_call"}, ConnectorCallTools())
	assert.Equal(t, []string{"builtin_tool_call", "claude_ai_connector_call"}, SessionAppliedTools())
	d := openTestDB(t)
	now := time.Now().UTC()
	failed := func(errText string) int64 {
		id := insertCloseAction(t, d, AgentAction{Tool: "claude_ai_connector_call", Status: "failed"})
		_, err := d.Exec(`UPDATE agent_actions SET error = ? WHERE id = ?`, errText, id)
		require.NoError(t, err)
		ageAction(t, d, id, now.Add(-ApprovalMaxWait-24*time.Hour))
		return id
	}
	settled := failed("connector refused")
	unknown := failed(sessionEndedUnknown)
	assert.Equal(t, 0, countAwaiting(t, d, settled), "a settled connector call waits on nobody")
	assert.Equal(t, 1, countAwaiting(t, d, unknown), "an unknown outcome waits for Dismiss")
	closed, err := closeIDs(d, now)
	require.NoError(t, err)
	assert.Empty(t, closed, "the sweep never dismisses a connector call")

	// A registered name adds to the floor, once.
	RegisterConnectorCallTools(func() []string { return []string{"claude_ai_connector_call", "other_connector_call"} })
	assert.Equal(t, []string{"claude_ai_connector_call", "other_connector_call"}, ConnectorCallTools())
}

// A name with a single quote is escaped in the IN list, never closing the
// SQL string early.
func TestConnectorCallInQuotesNames(t *testing.T) {
	assert.Equal(t, `'a''b','c'`, sqlStrings([]string{"a'b", "c"}))
	assert.Equal(t, ``, sqlStrings(nil))
	RegisterConnectorCallTools(func() []string { return []string{"it's_a_call"} })
	t.Cleanup(func() { RegisterConnectorCallTools(testConnectorCallTools) })
	d := openTestDB(t)
	id := insertCloseAction(t, d, AgentAction{Tool: "it's_a_call", Status: "failed"})
	_, err := d.Exec(`UPDATE agent_actions SET error = 'x' WHERE id = ?`, id)
	require.NoError(t, err)
	assert.Equal(t, 0, countAwaiting(t, d, id), "the quoted name matches its row")
}
