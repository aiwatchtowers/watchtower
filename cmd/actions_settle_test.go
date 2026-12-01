package cmd

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// settleFixture is one pending save_automation proposal of path pinning
// approval hash h-proposed, and the automation the draft's save indexed at
// that path with savedHash.
func settleFixture(t *testing.T, database *db.DB, savedHash string) (actionID, automationID int64) {
	t.Helper()
	const path = "/acme/automations/digest.md"
	automationID, err := database.UpsertAutomationIndex(db.Automation{
		Slug: "digest", Scope: "personal", Path: path, Name: "digest",
		TriggerKind: "manual", TriggerSpec: `{"manual":true}`, MissedPolicy: "run_once",
		Concurrency: 1, BudgetTokens: 50000, BudgetMinutes: 5, PauseTimeoutHours: 72,
		PermissionsJSON: `["llm:light"]`, OutputsJSON: `["inbox"]`,
		RecipeText: "---\nname: digest\n---\n", ContentHash: "c-digest", ApprovalHash: savedHash,
	})
	require.NoError(t, err)
	actionID, err = database.InsertAgentAction(db.AgentAction{Tool: "save_automation", Reason: "r", Surface: "main",
		ArgsJSON: `{"slug":"digest","path":"` + path + `","approval_hash":"h-proposed","existing_content_hash":""}`})
	require.NoError(t, err)
	return actionID, automationID
}

func runSettle(t *testing.T, actionID, automationID int64) (settleDraftJSON, error) {
	t.Helper()
	out, err := runActions(t, "settle-draft", strconv.FormatInt(actionID, 10),
		"--automation", strconv.FormatInt(automationID, 10), "--json")
	var got settleDraftJSON
	if err == nil {
		require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	}
	return got, err
}

// AGENT-05 (ask #1985): the editor's save of a proposal's draft settles the
// pending row as applied, with a result saying it was saved from the draft.
func TestActions_SettleDraftMarksThePendingProposalApplied(t *testing.T) {
	database := writeActionsConfig(t)
	actionID, automationID := settleFixture(t, database, "h-proposed")

	got, err := runSettle(t, actionID, automationID)
	require.NoError(t, err)
	assert.True(t, got.Settled)
	assert.Equal(t, "applied", got.Status)
	row, err := database.GetAgentAction(actionID)
	require.NoError(t, err)
	assert.Equal(t, "applied", row.Status)
	assert.NotEmpty(t, row.DecidedAt)
	var result settleDraftResult
	require.NoError(t, json.Unmarshal([]byte(row.ResultJSON), &result))
	assert.Equal(t, settleDraftResult{AutomationID: automationID, Path: "/acme/automations/digest.md",
		ApprovalHash: "h-proposed", SavedFromDraft: true, Edited: false, Note: settledFromDraftNote}, result)
}

func TestActions_SettleDraftRecordsTheOwnersEdits(t *testing.T) {
	database := writeActionsConfig(t)
	actionID, automationID := settleFixture(t, database, "h-edited")

	_, err := runSettle(t, actionID, automationID)
	require.NoError(t, err)
	row, err := database.GetAgentAction(actionID)
	require.NoError(t, err)
	var result settleDraftResult
	require.NoError(t, json.Unmarshal([]byte(row.ResultJSON), &result))
	assert.True(t, result.Edited)
	assert.Equal(t, settledFromDraftEditedNote, result.Note)
}

// AGENT-05: a row decided elsewhere first (an Approve on the phone, a Reject)
// is left as it is — exit 0, settled false — the first decision wins.
func TestAgent05_SettleDraftAfterAnotherDecisionIsANoOp(t *testing.T) {
	database := writeActionsConfig(t)
	actionID, automationID := settleFixture(t, database, "h-proposed")
	ok, err := database.TransitionAgentAction(actionID, []string{"pending"}, "rejected", "", "")
	require.NoError(t, err)
	require.True(t, ok)

	got, err := runSettle(t, actionID, automationID)
	require.NoError(t, err, "a lost race is reported, never an error")
	assert.False(t, got.Settled)
	assert.Equal(t, "rejected", got.Status)
	row, _ := database.GetAgentAction(actionID)
	assert.Equal(t, "rejected", row.Status)
	assert.Empty(t, row.ResultJSON)
}

func TestActions_SettleDraftRefusals(t *testing.T) {
	database := writeActionsConfig(t)
	actionID, automationID := settleFixture(t, database, "h-proposed")
	other, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{"text":"x","reason":"r"}`})
	require.NoError(t, err)
	elsewhere, err := database.UpsertAutomationIndex(db.Automation{
		Slug: "other", Scope: "personal", Path: "/acme/automations/other.md", Name: "other",
		TriggerKind: "manual", TriggerSpec: `{"manual":true}`, RecipeText: "x", ContentHash: "c", ApprovalHash: "h",
	})
	require.NoError(t, err)

	_, err = runSettle(t, 9999, automationID)
	assert.ErrorContains(t, err, "no action #9999")
	_, err = runSettle(t, other, automationID)
	assert.ErrorContains(t, err, "not a save_automation proposal")
	_, err = runSettle(t, actionID, elsewhere)
	assert.ErrorContains(t, err, "is not the recipe action")
	_, err = runActions(t, "settle-draft", strconv.FormatInt(actionID, 10), "--json")
	assert.ErrorContains(t, err, "--automation is required")

	row, _ := database.GetAgentAction(actionID)
	assert.Equal(t, "pending", row.Status, "a refused settle leaves the proposal waiting")
	row, _ = database.GetAgentAction(other)
	assert.Equal(t, "pending", row.Status)
}

// AGENT-07: settling marks a proposal done in the owner's name, so an agent
// cannot run it.
func TestAgent07_SettleDraftRefusedUnderAgent(t *testing.T) {
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			database := writeActionsConfig(t)
			actionID, automationID := settleFixture(t, database, "h-proposed")
			t.Setenv(marker, "1")
			_, err := runSettle(t, actionID, automationID)
			require.Error(t, err)
			assert.Contains(t, err.Error(), marker)
			row, _ := database.GetAgentAction(actionID)
			assert.Equal(t, "pending", row.Status)
		})
	}
}
