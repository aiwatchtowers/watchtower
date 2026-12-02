package cmd

import (
	"encoding/json"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/db"
	"watchtower/internal/ownerconfirm"
)

// The proposal's pinned recipe text, and the file it saves.
const (
	settleProposedText = "---\nname: digest\n---\nproposed\n"
	settlePath         = "/acme/automations/digest.md"
)

// settleFixture is one pending save_automation proposal of settlePath
// pinning settleProposedText, and the automation the draft's save indexed at
// that path with savedText's content hash.
func settleFixture(t *testing.T, database *db.DB, savedText string) (actionID, automationID int64) {
	t.Helper()
	automationID, err := database.UpsertAutomationIndex(db.Automation{
		Slug: "digest", Scope: "personal", Path: settlePath, Name: "digest",
		TriggerKind: "manual", TriggerSpec: `{"manual":true}`, MissedPolicy: "run_once",
		Concurrency: 1, BudgetTokens: 50000, BudgetMinutes: 5, PauseTimeoutHours: 72,
		PermissionsJSON: `["llm:light"]`, OutputsJSON: `["inbox"]`,
		RecipeText: savedText, ContentHash: automations.ContentHash([]byte(savedText)), ApprovalHash: "h-saved",
	})
	require.NoError(t, err)
	args, err := json.Marshal(map[string]any{"slug": "digest", "path": settlePath, "approval_hash": "h-proposed",
		"existing_content_hash": "", "recipe_text": settleProposedText})
	require.NoError(t, err)
	actionID, err = database.InsertAgentAction(db.AgentAction{Tool: "save_automation", Reason: "r", Surface: "main",
		ArgsJSON: string(args)})
	require.NoError(t, err)
	return actionID, automationID
}

// runSettle settles actionID as saved to automationID with savedText's bytes.
func runSettle(t *testing.T, actionID, automationID int64, savedText string) (settleDraftJSON, error) {
	t.Helper()
	out, err := runActions(t, "settle-draft", strconv.FormatInt(actionID, 10),
		"--automation", strconv.FormatInt(automationID, 10),
		"--content-hash", automations.ContentHash([]byte(savedText)), "--json")
	var got settleDraftJSON
	if err == nil {
		require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	}
	return got, err
}

func settledResult(t *testing.T, database *db.DB, actionID int64) settleDraftResult {
	t.Helper()
	row, err := database.GetAgentAction(actionID)
	require.NoError(t, err)
	var result settleDraftResult
	require.NoError(t, json.Unmarshal([]byte(row.ResultJSON), &result))
	return result
}

// AGENT-05 (ask #1985): the editor's save of a proposal's draft settles the
// pending row as applied, with a result saying it was saved from the draft.
func TestActions_SettleDraftMarksThePendingProposalApplied(t *testing.T) {
	database := writeActionsConfig(t)
	actionID, automationID := settleFixture(t, database, settleProposedText)

	got, err := runSettle(t, actionID, automationID, settleProposedText)
	require.NoError(t, err)
	assert.True(t, got.Settled)
	assert.Equal(t, "applied", got.Status)
	assert.Empty(t, got.Reason)
	row, err := database.GetAgentAction(actionID)
	require.NoError(t, err)
	assert.Equal(t, "applied", row.Status)
	assert.NotEmpty(t, row.DecidedAt)
	assert.Equal(t, settleDraftResult{AutomationID: automationID, Path: settlePath, ApprovalHash: "h-saved",
		ContentHash: automations.ContentHash([]byte(settleProposedText)), SavedFromDraft: true, Edited: false,
		Note: settledFromDraftNote}, settledResult(t, database, actionID))
}

// Any edit counts — a description line changes no approval hash but still
// is not the assistant's text.
func TestActions_SettleDraftRecordsTheOwnersEdits(t *testing.T) {
	database := writeActionsConfig(t)
	edited := settleProposedText + "A description line.\n"
	actionID, automationID := settleFixture(t, database, edited)

	_, err := runSettle(t, actionID, automationID, edited)
	require.NoError(t, err)
	result := settledResult(t, database, actionID)
	assert.True(t, result.Edited)
	assert.Equal(t, settledFromDraftEditedNote, result.Note)
}

// The automation is no longer at the bytes the draft's save wrote (a later
// save or rescan): nothing is credited, the row stays pending, the reason is
// said.
func TestActions_SettleDraftRefusesAnotherRevision(t *testing.T) {
	database := writeActionsConfig(t)
	actionID, automationID := settleFixture(t, database, "---\nname: digest\n---\nsaved later\n")

	got, err := runSettle(t, actionID, automationID, settleProposedText)
	require.NoError(t, err)
	assert.False(t, got.Settled)
	assert.Equal(t, "pending", got.Status)
	assert.Contains(t, got.Reason, "changed again")
	row, _ := database.GetAgentAction(actionID)
	assert.Equal(t, "pending", row.Status)
	assert.Empty(t, row.ResultJSON)
}

// A removed automation (its file gone) settles nothing: the reason is said,
// the row stays pending.
func TestActions_SettleDraftRefusesARemovedAutomation(t *testing.T) {
	database := writeActionsConfig(t)
	actionID, automationID := settleFixture(t, database, settleProposedText)
	_, err := database.MarkAutomationsRemovedExcept("personal", 0, nil, time.Now())
	require.NoError(t, err)

	got, err := runSettle(t, actionID, automationID, settleProposedText)
	require.NoError(t, err)
	assert.False(t, got.Settled)
	assert.Equal(t, "pending", got.Status)
	assert.Equal(t, settleRemoved, got.Reason)
	row, _ := database.GetAgentAction(actionID)
	assert.Equal(t, "pending", row.Status)
}

// AGENT-05: a row decided elsewhere first (an Approve on the phone, a Reject)
// is left as it is — exit 0, settled false, the reason said — the first
// decision wins. Reported before the automation is read: it may be gone.
func TestAgent05_SettleDraftAfterAnotherDecisionIsANoOp(t *testing.T) {
	database := writeActionsConfig(t)
	actionID, _ := settleFixture(t, database, settleProposedText)
	ok, err := database.TransitionAgentAction(actionID, []string{"pending"}, "rejected", "", "")
	require.NoError(t, err)
	require.True(t, ok)

	got, err := runSettle(t, actionID, 9999, settleProposedText)
	require.NoError(t, err, "a lost race is reported, never an error — even with the automation gone")
	assert.False(t, got.Settled)
	assert.Equal(t, "rejected", got.Status)
	assert.Equal(t, "it was already rejected", got.Reason)
	row, _ := database.GetAgentAction(actionID)
	assert.Equal(t, "rejected", row.Status)
	assert.Empty(t, row.ResultJSON)
}

func TestActions_SettleDraftRefusals(t *testing.T) {
	database := writeActionsConfig(t)
	actionID, automationID := settleFixture(t, database, settleProposedText)
	other, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{"text":"x","reason":"r"}`})
	require.NoError(t, err)
	elsewhere, err := database.UpsertAutomationIndex(db.Automation{
		Slug: "other", Scope: "personal", Path: "/acme/automations/other.md", Name: "other",
		TriggerKind: "manual", TriggerSpec: `{"manual":true}`, RecipeText: "x", ContentHash: "c", ApprovalHash: "h",
	})
	require.NoError(t, err)

	_, err = runSettle(t, 9999, automationID, settleProposedText)
	assert.ErrorContains(t, err, "no action #9999")
	_, err = runSettle(t, other, automationID, settleProposedText)
	assert.ErrorContains(t, err, "not a save_automation proposal")
	_, err = runSettle(t, actionID, elsewhere, settleProposedText)
	assert.ErrorContains(t, err, "is not the recipe action")

	row, _ := database.GetAgentAction(actionID)
	assert.Equal(t, "pending", row.Status, "a refused settle leaves the proposal waiting")
	row, _ = database.GetAgentAction(other)
	assert.Equal(t, "pending", row.Status)
}

// Bad arguments are refused before the owner is asked: no confirmation
// opens for a call that cannot run.
func TestActions_SettleDraftChecksArgumentsBeforeAskingTheOwner(t *testing.T) {
	database := writeActionsConfig(t)
	actionID, automationID := settleFixture(t, database, settleProposedText)
	reqs := withOwnerDesktop(t, ownerconfirm.Reply{Decision: ownerconfirm.Confirmed}, nil)
	id := strconv.FormatInt(actionID, 10)

	_, err := runActions(t, "settle-draft", id, "--content-hash", "c", "--json")
	assert.ErrorContains(t, err, "--automation is required")
	_, err = runActions(t, "settle-draft", id, "--automation", strconv.FormatInt(automationID, 10), "--json")
	assert.ErrorContains(t, err, "--content-hash is required")
	_, err = runActions(t, "settle-draft", "abc", "--automation", "1", "--content-hash", "c", "--json")
	assert.Error(t, err)
	assert.Empty(t, *reqs, "the owner is never asked for a call that cannot run")
}

// AGENT-07: settling marks a proposal done in the owner's name, so an agent
// cannot run it.
func TestAgent07_SettleDraftRefusedUnderAgent(t *testing.T) {
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			database := writeActionsConfig(t)
			actionID, automationID := settleFixture(t, database, settleProposedText)
			reqs := withOwnerDesktop(t, ownerconfirm.Reply{Decision: ownerconfirm.Confirmed}, nil)
			t.Setenv(marker, "1")
			_, err := runSettle(t, actionID, automationID, settleProposedText)
			require.Error(t, err)
			assert.Contains(t, err.Error(), marker)
			assert.Empty(t, *reqs, "refused before the owner is asked")
			row, _ := database.GetAgentAction(actionID)
			assert.Equal(t, "pending", row.Status)
		})
	}
}

// AGENT-07: without a marker it still runs only on the owner's Confirm in
// the Desktop — no Desktop or a denial settles nothing.
func TestAgent07_SettleDraftNeedsTheDesktopsConfirmation(t *testing.T) {
	t.Run("no Desktop", func(t *testing.T) {
		database := writeActionsConfig(t)
		actionID, automationID := settleFixture(t, database, settleProposedText)
		reqs := withOwnerDesktop(t, ownerconfirm.Reply{}, fmt.Errorf("%w: test", ownerconfirm.ErrNoDesktop))
		_, err := runSettle(t, actionID, automationID, settleProposedText)
		require.ErrorContains(t, err, "open Watchtower to confirm this")
		assert.Len(t, *reqs, 1)
		row, _ := database.GetAgentAction(actionID)
		assert.Equal(t, "pending", row.Status)
	})
	t.Run("the owner denies", func(t *testing.T) {
		database := writeActionsConfig(t)
		actionID, automationID := settleFixture(t, database, settleProposedText)
		withOwnerDesktop(t, ownerconfirm.Reply{Decision: ownerconfirm.Denied}, nil)
		_, err := runSettle(t, actionID, automationID, settleProposedText)
		require.ErrorContains(t, err, "refusing to settle a proposal saved from its draft")
		row, _ := database.GetAgentAction(actionID)
		assert.Equal(t, "pending", row.Status)
	})
	t.Run("the owner confirms", func(t *testing.T) {
		database := writeActionsConfig(t)
		actionID, automationID := settleFixture(t, database, settleProposedText)
		reqs := withOwnerDesktop(t, ownerconfirm.Reply{Decision: ownerconfirm.Confirmed}, nil)
		got, err := runSettle(t, actionID, automationID, settleProposedText)
		require.NoError(t, err)
		assert.True(t, got.Settled)
		require.Len(t, *reqs, 1)
		assert.Equal(t, "settle a proposal saved from its draft", (*reqs)[0].Verb)
		assert.Contains(t, (*reqs)[0].Detail, "save_automation")
	})
}

// The UPDATE settled nothing although the checks passed: a row still pending
// lost the race to a removal or a newer save, and the reason names both.
func TestActions_SettleDraftLostRaceReasonCoversRemovalAndChange(t *testing.T) {
	reason := settleNoOpReason("pending")
	assert.Contains(t, reason, "removed")
	assert.Contains(t, reason, "changed again")
	assert.Equal(t, "it was already rejected", settleNoOpReason("rejected"))
}
