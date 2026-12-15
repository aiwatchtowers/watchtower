package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// noRetryRig is a registry with one NoRetry write tool whose Execute fails
// and counts its runs, and one approved row of it.
func noRetryRig(t *testing.T) (*Registry, *db.DB, int64, *int) {
	t.Helper()
	database := openDB(t)
	reg := New(database)
	schema, err := jsonschema.For[echoArgs](nil)
	require.NoError(t, err)
	runs := 0
	require.NoError(t, reg.Register(&Tool{
		Name: "stale_once", Description: "x", InputSchema: schema, Access: AccessWrite, NoRetry: true,
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute: func(context.Context, *db.DB, Call) (any, error) {
			runs++
			return nil, errors.New("the menu changed")
		},
	}))
	rc, err := reg.Propose(context.Background(), "stale_once", json.RawMessage(`{"text":"hi","reason":"r"}`), Binding{})
	require.NoError(t, err)
	ok, err := database.TransitionAgentAction(rc.ActionID, []string{"pending"}, "approved", "", "")
	require.NoError(t, err)
	require.True(t, ok)
	return reg, database, rc.ActionID, &runs
}

// Two Applies both read the row approved; the first runs and fails it. The
// second's claim takes only `approved` for a NoRetry tool, so it never runs
// the tool again, and the row keeps the first failure (AGENT-05 still holds:
// one execution).
func TestApply_NoRetryStaleReadDoesNotReRunAFailedRow(t *testing.T) {
	reg, database, id, runs := noRetryRig(t)
	var inner error
	reg.beforeClaim = func(int64) {
		reg.beforeClaim = nil
		_, inner = reg.Apply(context.Background(), id)
	}
	row, err := reg.Apply(context.Background(), id)
	require.NoError(t, inner, "the inner Apply ran and recorded its failure")
	require.ErrorIs(t, err, ErrBadTransition)
	assert.Nil(t, row)
	assert.Equal(t, 1, *runs, "the tool ran once")
	got, err := database.GetAgentAction(id)
	require.NoError(t, err)
	assert.Equal(t, "failed", got.Status)
	assert.Equal(t, "the menu changed", got.Error)
}

// A failed NoRetry row is refused before any claim: the row and its error
// stay as they were, and the tool does not run.
func TestApply_NoRetryFailedRowRefusedBeforeClaim(t *testing.T) {
	reg, database, id, runs := noRetryRig(t)
	row, err := reg.Apply(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, "failed", row.Status)
	for range 2 {
		_, err = reg.Apply(context.Background(), id)
		require.ErrorIs(t, err, ErrBadTransition)
	}
	assert.Equal(t, 1, *runs)
	got, err := database.GetAgentAction(id)
	require.NoError(t, err)
	assert.Equal(t, "failed", got.Status)
	assert.Equal(t, "the menu changed", got.Error)
}

// A failed NoRetry row is the owner's to dismiss (no Retry would ever clear
// it): DismissFailed stamps dismissed_at, the status stays failed, twice is
// a no-op; a pending or approved row, and a failed row of a tool that
// retries, are refused.
func TestDismissFailed_OnlyAFailedNoRetryRow(t *testing.T) {
	reg, database, id, _ := noRetryRig(t)
	require.ErrorIs(t, reg.DismissFailed(id), ErrBadTransition, "approved")
	_, err := reg.Apply(context.Background(), id)
	require.NoError(t, err)

	require.NoError(t, reg.DismissFailed(id))
	row, err := database.GetAgentAction(id)
	require.NoError(t, err)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, "the menu changed", row.Error)
	first := row.DismissedAt
	assert.NotEmpty(t, first)
	require.NoError(t, reg.DismissFailed(id), "a second dismiss is a no-op")
	row, err = database.GetAgentAction(id)
	require.NoError(t, err)
	assert.Equal(t, first, row.DismissedAt)

	rc, err := reg.Propose(context.Background(), "stale_once", json.RawMessage(`{"text":"again","reason":"r"}`), Binding{})
	require.NoError(t, err)
	require.ErrorIs(t, reg.DismissFailed(rc.ActionID), ErrBadTransition, "pending")

	schema, err := jsonschema.For[echoArgs](nil)
	require.NoError(t, err)
	require.NoError(t, reg.Register(&Tool{
		Name: "retries", Description: "x", InputSchema: schema, Access: AccessWrite,
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute:  func(context.Context, *db.DB, Call) (any, error) { return nil, errors.New("boom") },
	}))
	rc, err = reg.Propose(context.Background(), "retries", json.RawMessage(`{"text":"x","reason":"r"}`), Binding{})
	require.NoError(t, err)
	_, err = database.TransitionAgentAction(rc.ActionID, []string{"pending"}, "failed", "", "boom")
	require.NoError(t, err)
	require.ErrorIs(t, reg.DismissFailed(rc.ActionID), ErrBadTransition, "a tool that retries")
	assert.ErrorIs(t, reg.DismissFailed(999999), ErrNotFound)
}

// TestDismiss_FailedRowOfARemovedTool: a failed row of a retired tool (the
// project console's, gone in #3058; RetiredTools) is the owner's to dismiss
// — no Retry can clear it — while the tool stays uncallable: Apply still
// refuses the row. A pending row of such a tool is not dismissed, and a
// failed row of a name that is neither registered nor retired fails closed.
func TestDismiss_FailedRowOfARemovedTool(t *testing.T) {
	database := openDB(t)
	reg := New(database)
	insertTool := func(tool, status string) int64 {
		res, err := database.Exec(`INSERT INTO agent_actions (tool, args_json, status, error, surface)
			VALUES (?, '{}', ?, ?, 'orchestrator')`,
			tool, status, map[bool]string{true: "the host closed"}[status == "failed"])
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	insert := func(status string) int64 { return insertTool("set_project_goal", status) }
	require.Contains(t, RetiredTools(), "set_project_goal")
	failed := insert("failed")
	_, err := reg.Apply(context.Background(), failed)
	require.ErrorIs(t, err, ErrBadTransition, "the removed tool never runs")
	assert.Contains(t, err.Error(), "set_project_goal was removed; dismiss the card")
	stamped, err := reg.Dismiss(failed)
	require.NoError(t, err)
	assert.True(t, stamped)
	row, err := database.GetAgentAction(failed)
	require.NoError(t, err)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, "the host closed", row.Error)
	assert.NotEmpty(t, row.DismissedAt)
	stamped, err = reg.Dismiss(failed)
	require.NoError(t, err)
	assert.False(t, stamped, "a second dismiss is a no-op")
	_, err = reg.Apply(context.Background(), failed)
	require.ErrorIs(t, err, ErrBadTransition, "a dismissed row of the removed tool never runs either")

	pending := insert("pending")
	_, err = reg.Dismiss(pending)
	require.ErrorIs(t, err, ErrBadTransition)

	unknown := insertTool("never_a_tool", "failed")
	_, err = reg.Dismiss(unknown)
	require.ErrorIs(t, err, ErrBadTransition)
	require.ErrorIs(t, reg.DismissFailed(unknown), ErrBadTransition)
}

// TestApply_FailedRowOfARetiredToolRefusedBeforeClaim: a Retry of a failed
// retired tool's row (an older client, `actions apply`) is refused before the
// claim, like a NoRetry tool's: the row stays failed with its own error, not
// "unknown tool".
func TestApply_FailedRowOfARetiredToolRefusedBeforeClaim(t *testing.T) {
	database := openDB(t)
	reg := New(database)
	res, err := database.Exec(`INSERT INTO agent_actions (tool, args_json, status, error, surface)
		VALUES ('undo', '{}', 'failed', 'the host closed', 'orchestrator')`)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = reg.Apply(context.Background(), id)
	require.ErrorIs(t, err, ErrBadTransition)
	row, err := database.GetAgentAction(id)
	require.NoError(t, err)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, "the host closed", row.Error)
	assert.Empty(t, row.DismissedAt)
}

// testdata/no_retry_tools.json lists the NoRetry tools and the retired ones
// (RetiredTools), sorted. cmd's
// TestBuildToolRegistry_NoRetryToolsMatchFixture checks it against the real
// registry; the Swift sets (ChatWire ChatAgentAction.noRetryTools,
// WatchtowerInterface InboxApprovalModel.noRetryTools) read it in their
// tests.
func TestNoRetryToolsFixtureIsSorted(t *testing.T) {
	raw, err := os.ReadFile("testdata/no_retry_tools.json")
	require.NoError(t, err)
	var names []string
	require.NoError(t, json.Unmarshal(raw, &names))
	require.NotEmpty(t, names)
	assert.True(t, slices.IsSorted(names))
}

// testdata/session_applied_tools.json lists the AppliedBySession tools,
// sorted; cmd's TestBuildToolRegistry_SessionAppliedToolsMatchFixture checks
// it against the real registry.
func TestSessionAppliedToolsFixtureIsSorted(t *testing.T) {
	raw, err := os.ReadFile("testdata/session_applied_tools.json")
	require.NoError(t, err)
	var names []string
	require.NoError(t, json.Unmarshal(raw, &names))
	require.NotEmpty(t, names)
	assert.True(t, slices.IsSorted(names))
}
