package db

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentActions_InsertGetList(t *testing.T) {
	database := openTestDB(t)
	defer database.Close()

	id, err := database.InsertAgentAction(AgentAction{
		Tool: "create_target", ArgsJSON: `{"text":"x"}`, Reason: "owner asked",
		Surface: "main", ConversationID: 7, TurnID: "turn-1",
	})
	require.NoError(t, err)

	got, err := database.GetAgentAction(id)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "pending", got.Status)
	assert.Equal(t, "ask", got.TrustAtCreate)
	assert.Equal(t, int64(7), got.ConversationID)
	assert.NotEmpty(t, got.CreatedAt)

	rows, err := database.ListAgentActions(AgentActionFilter{ConversationID: 7})
	require.NoError(t, err)
	assert.Len(t, rows, 1)

	rows, err = database.ListAgentActions(AgentActionFilter{Status: "applied"})
	require.NoError(t, err)
	assert.Empty(t, rows)

	missing, err := database.GetAgentAction(999)
	require.NoError(t, err)
	assert.Nil(t, missing)
}

func TestAgentActions_TransitionIsConditional(t *testing.T) {
	database := openTestDB(t)
	defer database.Close()
	id, err := database.InsertAgentAction(AgentAction{Tool: "create_target", ArgsJSON: `{}`})
	require.NoError(t, err)

	ok, err := database.TransitionAgentAction(id, []string{"pending"}, "approved", "", "")
	require.NoError(t, err)
	assert.True(t, ok)
	row, _ := database.GetAgentAction(id)
	assert.Equal(t, "approved", row.Status)
	assert.NotEmpty(t, row.DecidedAt)
	assert.Empty(t, row.AppliedAt)

	// A second pending→approved must not match: the row is no longer pending.
	ok, err = database.TransitionAgentAction(id, []string{"pending"}, "approved", "", "")
	require.NoError(t, err)
	assert.False(t, ok)

	ok, err = database.TransitionAgentAction(id, []string{"approved", "failed"}, "applied", `{"target_id":3}`, "")
	require.NoError(t, err)
	assert.True(t, ok)
	row, _ = database.GetAgentAction(id)
	assert.Equal(t, "applied", row.Status)
	assert.Equal(t, `{"target_id":3}`, row.ResultJSON)
	assert.NotEmpty(t, row.AppliedAt)
}

// AGENT-05 (ask #1985): a save_automation proposal saved from the editor's
// draft settles only while it is pending; a decision that landed first wins,
// and no other tool's row is ever settled this way.
func TestAgent05_SettleFromDraftOnlyFromPending(t *testing.T) {
	database := openTestDB(t)
	defer database.Close()
	const path = "/acme/automations/digest.md"
	automation, err := database.UpsertAutomationIndex(Automation{Slug: "digest", Scope: "personal", Path: path,
		Name: "digest", TriggerKind: "manual", TriggerSpec: `{"manual":true}`, RecipeText: "x", ContentHash: "c1",
		ApprovalHash: "h1"})
	require.NoError(t, err)
	settle := func(id int64, result string) bool {
		t.Helper()
		ok, err := database.SettleSaveAutomationFromDraft(id, automation, path, "c1", result)
		require.NoError(t, err)
		return ok
	}
	pending, err := database.InsertAgentAction(AgentAction{Tool: "save_automation", ArgsJSON: `{}`})
	require.NoError(t, err)
	rejected, err := database.InsertAgentAction(AgentAction{Tool: "save_automation", ArgsJSON: `{}`})
	require.NoError(t, err)
	other, err := database.InsertAgentAction(AgentAction{Tool: "create_target", ArgsJSON: `{}`})
	require.NoError(t, err)
	ok, err := database.TransitionAgentAction(rejected, []string{"pending"}, "rejected", "", "")
	require.NoError(t, err)
	require.True(t, ok)

	assert.True(t, settle(pending, `{"saved_from_draft":true}`))
	row, err := database.GetAgentAction(pending)
	require.NoError(t, err)
	assert.Equal(t, "applied", row.Status)
	assert.Equal(t, `{"saved_from_draft":true}`, row.ResultJSON)
	assert.NotEmpty(t, row.DecidedAt)
	assert.NotEmpty(t, row.AppliedAt)

	// Settled once: a second settle is a no-op.
	assert.False(t, settle(pending, `{"again":true}`))
	row, _ = database.GetAgentAction(pending)
	assert.Equal(t, `{"saved_from_draft":true}`, row.ResultJSON)

	// Decided elsewhere first: the first decider wins.
	assert.False(t, settle(rejected, `{}`))
	row, _ = database.GetAgentAction(rejected)
	assert.Equal(t, "rejected", row.Status)

	// Another tool's pending row is never settled.
	assert.False(t, settle(other, `{}`))
	row, _ = database.GetAgentAction(other)
	assert.Equal(t, "pending", row.Status)

	// A row that is gone.
	assert.False(t, settle(9999, `{}`))
}

// AGENT-05 (ask #1985, review round 2): the saved revision is checked inside
// the UPDATE — another content hash, another path, another automation or a
// removed one settles nothing, however late it landed.
func TestAgent05_SettleFromDraftOnlyAtTheSavedRevision(t *testing.T) {
	database := openTestDB(t)
	defer database.Close()
	const path = "/acme/automations/digest.md"
	automation, err := database.UpsertAutomationIndex(Automation{Slug: "digest", Scope: "personal", Path: path,
		Name: "digest", TriggerKind: "manual", TriggerSpec: `{"manual":true}`, RecipeText: "x", ContentHash: "c1",
		ApprovalHash: "h1"})
	require.NoError(t, err)
	pending, err := database.InsertAgentAction(AgentAction{Tool: "save_automation", ArgsJSON: `{}`})
	require.NoError(t, err)

	for _, tc := range []struct {
		name         string
		automationID int64
		path, hash   string
	}{
		{"another revision", automation, path, "c-later"},
		{"another path", automation, "/acme/automations/other.md", "c1"},
		{"another automation", automation + 1, path, "c1"},
	} {
		ok, err := database.SettleSaveAutomationFromDraft(pending, tc.automationID, tc.path, tc.hash, `{}`)
		require.NoError(t, err, tc.name)
		assert.False(t, ok, tc.name)
	}
	_, err = database.MarkAutomationsRemovedExcept("personal", 0, nil, time.Now())
	require.NoError(t, err)
	ok, err := database.SettleSaveAutomationFromDraft(pending, automation, path, "c1", `{}`)
	require.NoError(t, err)
	assert.False(t, ok, "a removed automation")
	row, _ := database.GetAgentAction(pending)
	assert.Equal(t, "pending", row.Status)
}

// ClaimAgentAction claims only the row as the caller read it: a retry that
// read a failed row's error loses its claim when another apply claimed,
// ran and failed the row again in between (the error moved), so the
// decision it took from that error is never acted on.
func TestAgentActions_ClaimRequiresTheErrorItSaw(t *testing.T) {
	database := openTestDB(t)
	id, err := database.InsertAgentAction(AgentAction{Tool: "create_target", ArgsJSON: `{}`})
	require.NoError(t, err)
	_, err = database.Exec(`UPDATE agent_actions SET status = 'approved' WHERE id = ?`, id)
	require.NoError(t, err)
	ok, err := database.TransitionAgentAction(id, []string{"approved"}, "failed", "", "not made: never attempted: x")
	require.NoError(t, err)
	require.True(t, ok)

	// A claims as it read the row, runs and fails differently.
	ok, err = database.ClaimAgentAction(id, []string{"approved", "failed"}, "not made: never attempted: x")
	require.NoError(t, err)
	require.True(t, ok)
	row, err := database.GetAgentAction(id)
	require.NoError(t, err)
	assert.Equal(t, "executing", row.Status)
	assert.Equal(t, "not made: never attempted: x", row.Error, "the claim keeps the error")
	ok, err = database.TransitionAgentAction(id, []string{"executing"}, "failed", "", "context deadline exceeded")
	require.NoError(t, err)
	require.True(t, ok)

	// B read the row before A: its claim no longer matches.
	ok, err = database.ClaimAgentAction(id, []string{"approved", "failed"}, "not made: never attempted: x")
	require.NoError(t, err)
	assert.False(t, ok)
	row, err = database.GetAgentAction(id)
	require.NoError(t, err)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, "context deadline exceeded", row.Error)
}

func TestToolTrust_DefaultAskAndUpsert(t *testing.T) {
	database := openTestDB(t)
	defer database.Close()

	trust, err := database.GetToolTrust("create_target", "main")
	require.NoError(t, err)
	assert.Equal(t, "ask", trust)

	require.NoError(t, database.SetToolTrust("create_target", "main", "execute"))
	trust, _ = database.GetToolTrust("create_target", "main")
	assert.Equal(t, "execute", trust)
	trust, _ = database.GetToolTrust("create_target", "reaction")
	assert.Equal(t, "ask", trust, "a row covers its own surface only")

	require.NoError(t, database.SetToolTrust("create_target", "main", "ask"))
	trust, _ = database.GetToolTrust("create_target", "main")
	assert.Equal(t, "ask", trust)
}

// An owner edit lands with the approval or not at all: a row that is no
// longer pending, or whose args changed since the card was read, is refused.
func TestAgentActions_ApproveWithArgsIsConditional(t *testing.T) {
	database := openTestDB(t)
	defer database.Close()
	id, err := database.InsertAgentAction(AgentAction{Tool: "send_slack_message", ArgsJSON: `{"text":"a"}`})
	require.NoError(t, err)

	ok, err := database.ApproveAgentActionWithArgs(id, `{"text":"stale"}`, `{"text":"b"}`)
	require.NoError(t, err)
	assert.False(t, ok, "args changed since the card was read")
	row, _ := database.GetAgentAction(id)
	assert.Equal(t, "pending", row.Status)
	assert.Equal(t, `{"text":"a"}`, row.ArgsJSON)

	ok, err = database.ApproveAgentActionWithArgs(id, `{"text":"a"}`, `{"text":"b"}`)
	require.NoError(t, err)
	assert.True(t, ok)
	row, _ = database.GetAgentAction(id)
	assert.Equal(t, "approved", row.Status)
	assert.Equal(t, `{"text":"b"}`, row.ArgsJSON)
	assert.NotEmpty(t, row.DecidedAt)

	ok, err = database.ApproveAgentActionWithArgs(id, `{"text":"b"}`, `{"text":"c"}`)
	require.NoError(t, err)
	assert.False(t, ok, "an approved row takes no further edits")
}

func TestAgentActionIDsAfter_OnlyNewerRowsOfTheContext(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	insert := func(ctxType, ctxID string) int64 {
		id, err := d.InsertAgentAction(AgentAction{Tool: "create_target", ArgsJSON: "{}", Reason: "r",
			Surface: "automation", ContextType: ctxType, ContextID: ctxID})
		require.NoError(t, err)
		return id
	}
	insert("automation_run", "7")
	floor, err := d.MaxAgentActionID()
	require.NoError(t, err)
	a := insert("automation_run", "7")
	insert("automation_run", "8")
	insert("reaction", "7")
	b := insert("automation_run", "7")

	got, err := d.AgentActionIDsAfter("automation_run", "7", floor)
	require.NoError(t, err)
	assert.Equal(t, []int64{a, b}, got)

	got, err = d.AgentActionIDsAfter("automation_run", "9", 0)
	require.NoError(t, err)
	assert.Equal(t, []int64{}, got, "none is an empty list, not nil")
}

// SettleAgentActionsTx is a terminal close: the pending and approved rows it
// names become failed with the reason, applied_at and dismissed_at stamped;
// they no longer wait on the owner (AwaitingOwnerClause), no transition
// (a Retry's claim) moves them again, and the hook hears of them only
// through NotifyActionsChanged after the commit. An executing row and a row
// not named are untouched.
func TestSettleAgentActionsTx_ClosesForGood(t *testing.T) {
	d := openTestDB(t)
	h := recordHook(t, d)
	insert := func(status string) int64 {
		id, err := d.InsertAgentAction(AgentAction{Tool: "update_target", ArgsJSON: `{}`, Status: status})
		require.NoError(t, err)
		return id
	}
	pending, approved, executing := insert("pending"), insert("approved"), insert("executing")
	insert("pending") // not named: still waits
	h.take()
	awaiting := func() int {
		var n int
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_actions WHERE `+AwaitingOwnerClause()).Scan(&n))
		return n
	}
	require.Equal(t, 2, awaiting())

	var closed []int64
	var notify func()
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		var err error
		closed, notify, err = d.SettleAgentActionsTx(tx, []int64{pending, approved, executing}, []string{"pending", "approved"}, "merged")
		return err
	}))
	assert.Equal(t, []int64{pending, approved}, closed)
	assert.Empty(t, h.take(), "nothing notifies inside the transaction")
	notify()
	assert.Equal(t, []string{ActionRef(pending), ActionRef(approved)}, h.take())

	for _, id := range closed {
		row, err := d.GetAgentAction(id)
		require.NoError(t, err)
		assert.Equal(t, "failed", row.Status)
		assert.Equal(t, "merged", row.Error)
		assert.NotEmpty(t, row.AppliedAt)
		assert.NotEmpty(t, row.DismissedAt)
		ok, err := d.TransitionAgentAction(id, []string{"approved", "failed"}, "executing", "", row.Error)
		require.NoError(t, err)
		assert.False(t, ok, "a settled row is never claimed again")
	}
	assert.Equal(t, 1, awaiting(), "only the row not named still waits")
	row, err := d.GetAgentAction(executing)
	require.NoError(t, err)
	assert.Equal(t, "executing", row.Status)
}
