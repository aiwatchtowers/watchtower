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

// TestApply_ApplyLockSpansClaimAndOutcome: a tool's ApplyLock is taken
// before the row is claimed executing and let go only once its outcome is
// recorded, so a sweep that settles executing rows under the same lock
// never sees the row executing while the apply is alive. A lock that
// cannot be taken claims nothing.
func TestApply_ApplyLockSpansClaimAndOutcome(t *testing.T) {
	database := openDB(t)
	reg := New(database)
	schema, err := jsonschema.For[echoArgs](nil)
	require.NoError(t, err)
	var atLock, atUnlock []string
	status := func(id int64) string {
		row, err := database.GetAgentAction(id)
		require.NoError(t, err)
		return row.Status
	}
	var lockErr error
	runs := 0
	require.NoError(t, reg.Register(&Tool{
		Name: "locked", Description: "x", InputSchema: schema, Access: AccessWrite,
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute:  func(context.Context, *db.DB, Call) (any, error) { runs++; return "ok", nil },
		ApplyLock: func(_ context.Context, _ *db.DB, row *db.AgentAction) (func(), error) {
			if lockErr != nil {
				return nil, lockErr
			}
			atLock = append(atLock, status(row.ID))
			return func() { atUnlock = append(atUnlock, status(row.ID)) }, nil
		},
	}))
	propose := func() int64 {
		rc, err := reg.Propose(context.Background(), "locked", json.RawMessage(`{"text":"hi","reason":"r"}`), Binding{})
		require.NoError(t, err)
		ok, err := database.TransitionAgentAction(rc.ActionID, []string{"pending"}, "approved", "", "")
		require.NoError(t, err)
		require.True(t, ok)
		return rc.ActionID
	}
	id := propose()
	row, err := reg.Apply(context.Background(), id)
	require.NoError(t, err)
	assert.Equal(t, "applied", row.Status)
	assert.Equal(t, []string{"approved"}, atLock)
	assert.Equal(t, []string{"applied"}, atUnlock)

	lockErr = errors.New("cut")
	id = propose()
	_, err = reg.Apply(context.Background(), id)
	require.ErrorContains(t, err, "cut")
	assert.Equal(t, "approved", status(id), "nothing claimed")
	assert.Equal(t, 1, runs)
}

// TestPropose_TrustedApplyLockFailureSurfaces: a trusted write whose
// ApplyLock cannot be taken answers with its action id and the lock's
// error, not a bare "approved" receipt.
func TestPropose_TrustedApplyLockFailureSurfaces(t *testing.T) {
	database := openDB(t)
	reg := New(database)
	schema, err := jsonschema.For[echoArgs](nil)
	require.NoError(t, err)
	require.NoError(t, reg.Register(&Tool{
		Name: "locked", Description: "x", InputSchema: schema, Access: AccessWrite, Surfaces: []string{"main"},
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute:  func(context.Context, *db.DB, Call) (any, error) { return "ok", nil },
		ApplyLock: func(context.Context, *db.DB, *db.AgentAction) (func(), error) {
			return nil, errors.New("waiting for this chat's previous action: cut")
		},
	}))
	require.NoError(t, reg.SetTrust("locked", "main", TrustExecute))
	rc, err := reg.Propose(context.Background(), "locked", json.RawMessage(`{"text":"hi","reason":"r"}`), Binding{Surface: "main"})
	require.NoError(t, err)
	assert.NotZero(t, rc.ActionID)
	// The row is approved, not failed: the reason rides in the message, and
	// Error stays for a failed status as receiptFor has it.
	assert.Equal(t, "approved", rc.Status)
	assert.Empty(t, rc.Error)
	assert.Contains(t, rc.Message, "cut")
	assert.Contains(t, rc.Message, fmt.Sprintf("#%d", rc.ActionID))
}
