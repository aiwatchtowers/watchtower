package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// failingRig is a registry with one write tool whose Execute returns fail,
// and one row of it applied once (so failed, or settled for a permanent
// failure).
func failingRig(t *testing.T, fail error, opts func(*Tool)) (*Registry, *db.DB, int64) {
	t.Helper()
	database := openDB(t)
	reg := New(database)
	schema, err := jsonschema.For[echoArgs](nil)
	require.NoError(t, err)
	tool := &Tool{
		Name: "breaks", Description: "x", InputSchema: schema, Access: AccessWrite,
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute:  func(context.Context, *db.DB, Call) (any, error) { return nil, fail },
	}
	if opts != nil {
		opts(tool)
	}
	require.NoError(t, reg.Register(tool))
	rc, err := reg.Propose(context.Background(), "breaks", json.RawMessage(`{"text":"hi","reason":"r"}`), Binding{})
	require.NoError(t, err)
	ok, err := database.TransitionAgentAction(rc.ActionID, []string{"pending"}, "approved", "", "")
	require.NoError(t, err)
	require.True(t, ok)
	_, err = reg.Apply(context.Background(), rc.ActionID)
	require.NoError(t, err)
	return reg, database, rc.ActionID
}

// TestReject_ClosesAFailedRow (board #1237): the owner's Reject closes a
// failed row that waits on a Retry — failed → rejected, its error kept, so
// it leaves the Inbox and Apply refuses it from then on.
func TestReject_ClosesAFailedRow(t *testing.T) {
	reg, database, id := failingRig(t, errors.New("boom"), nil)
	ok, err := reg.Reject(id)
	require.NoError(t, err)
	assert.True(t, ok)
	row, err := database.GetAgentAction(id)
	require.NoError(t, err)
	assert.Equal(t, "rejected", row.Status)
	assert.Equal(t, "boom", row.Error)

	_, err = reg.Apply(context.Background(), id)
	require.ErrorIs(t, err, ErrBadTransition, "rejected is terminal")
	ok, err = reg.Reject(id)
	require.NoError(t, err)
	assert.False(t, ok, "a rejected row is not rejected again")
}

// TestReject_NeverAnInFlightOrSettledRow: approved, executing and applied
// rows, a dismissed failed row, a NoRetry tool's failed row and a
// session-applied call's failed row are not the owner's Reject (each has its
// own path, or none); every one is left as it is.
func TestReject_NeverAnInFlightOrSettledRow(t *testing.T) {
	database := openDB(t)
	reg := New(database)
	for _, status := range []string{"approved", "executing", "applied"} {
		id, err := database.InsertAgentAction(db.AgentAction{Tool: "x", ArgsJSON: `{}`, Status: status})
		require.NoError(t, err)
		ok, err := reg.Reject(id)
		require.NoError(t, err)
		assert.False(t, ok, status)
		row, _ := database.GetAgentAction(id)
		assert.Equal(t, status, row.Status)
	}

	noRetry, database2, id := failingRig(t, errors.New("stale"), func(tool *Tool) { tool.NoRetry = true })
	ok, err := noRetry.Reject(id)
	require.NoError(t, err)
	assert.False(t, ok, "a NoRetry failure is Dismissed, not rejected")
	row, _ := database2.GetAgentAction(id)
	assert.Equal(t, "failed", row.Status)

	reg3, database3, settled := failingRig(t, Permanent(errors.New("gone")), nil)
	ok, err = reg3.Reject(settled)
	require.NoError(t, err)
	assert.False(t, ok, "a settled failure never moves")
	row, _ = database3.GetAgentAction(settled)
	assert.Equal(t, "failed", row.Status)
	assert.NotEmpty(t, row.DismissedAt)

	session := New(openDB(t))
	schema, _ := jsonschema.For[echoArgs](nil)
	require.NoError(t, session.Register(&Tool{
		Name: "held", Description: "x", InputSchema: schema, Access: AccessWrite, AppliedBySession: true,
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute:  func(context.Context, *db.DB, Call) (any, error) { return nil, nil },
	}))
	sid, err := session.db.InsertAgentAction(db.AgentAction{Tool: "held", ArgsJSON: `{}`, Status: "failed"})
	require.NoError(t, err)
	ok, err = session.Reject(sid)
	require.NoError(t, err)
	assert.False(t, ok, "a session call's failure is the session's or Dismiss's")
}

// TestReject_UnregisteredToolsFailureStays: a failed row of a tool this
// registry does not know is not closable — it fails closed, like Dismiss.
func TestReject_UnregisteredToolsFailureStays(t *testing.T) {
	database := openDB(t)
	id, err := database.InsertAgentAction(db.AgentAction{Tool: "unknown_tool", ArgsJSON: `{}`, Status: "failed"})
	require.NoError(t, err)
	ok, err := New(database).Reject(id)
	require.NoError(t, err)
	assert.False(t, ok)
	row, _ := database.GetAgentAction(id)
	assert.Equal(t, "failed", row.Status)
}

// TestApply_PermanentFailureIsSettled (board #1237): an Execute error no
// Retry can fix lands the row failed and dismissed — off the Inbox, no
// Retry, never run again — with its error as the record.
func TestApply_PermanentFailureIsSettled(t *testing.T) {
	cause := fmt.Errorf("nothing was sent: %w", Permanent(errors.New("workspace gone")))
	reg, database, id := failingRig(t, cause, nil)
	row, err := database.GetAgentAction(id)
	require.NoError(t, err)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, "nothing was sent: workspace gone", row.Error)
	assert.NotEmpty(t, row.DismissedAt)

	var n int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM agent_actions WHERE id = ? AND `+db.AwaitingOwnerClause(), id).Scan(&n))
	assert.Zero(t, n, "it does not wait on the owner")
	_, err = reg.Apply(context.Background(), id)
	require.ErrorIs(t, err, ErrBadTransition, "a settled row is never run again")
}

// TestApply_TransientFailureStaysRetriable: an ordinary error still lands
// failed and undismissed, waiting for Retry (or Reject).
func TestApply_TransientFailureStaysRetriable(t *testing.T) {
	_, database, id := failingRig(t, errors.New("timeout"), nil)
	row, err := database.GetAgentAction(id)
	require.NoError(t, err)
	assert.Equal(t, "failed", row.Status)
	assert.Empty(t, row.DismissedAt)
	assert.True(t, errors.Is(Permanent(errors.New("x")), ErrPermanentFailure))
	assert.False(t, errors.Is(errors.New("x"), ErrPermanentFailure))
}
