package tools

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

const builtinCallArgsJSON = `{"tool":"Bash","input":{"command":"curl https://example.com"},"cwd":"/work/acme",` +
	`"turn_id":"t1","always_key":"Bash\u0000curl","always_label":"Allow any “curl” command always",` +
	`"touches_credentials":false,"reason":"runs a command"}`

// newBuiltinRegistry is a registry holding the real builtin_tool_call and
// claude_ai_connector_call.
func newBuiltinRegistry(t *testing.T) (*Registry, *db.DB) {
	t.Helper()
	reg, database := newSessionRegistry(t)
	require.NoError(t, reg.Register(NewBuiltinToolCall()))
	return reg, database
}

func proposeBuiltinCall(t *testing.T, reg *Registry, conversationID int64, surface string) int64 {
	t.Helper()
	rc, err := reg.ProposeSessionCall(context.Background(), BuiltinToolCallTool, json.RawMessage(builtinCallArgsJSON),
		Binding{Surface: surface, ConversationID: conversationID, SessionToken: sessionToken, TurnID: "t1"})
	require.NoError(t, err)
	require.Equal(t, "pending", rc.Status)
	return rc.ActionID
}

// AGENT-03: a built-in call is External, AlwaysAsk, session-applied and
// never retried, on every chat surface; no trust ever executes it.
func TestBuiltinCall_IsAlwaysAskOnEveryChatSurface(t *testing.T) {
	reg, database := newBuiltinRegistry(t)
	tool, ok := reg.Get(BuiltinToolCallTool)
	require.True(t, ok)
	assert.Equal(t, AccessWrite, tool.Access)
	assert.True(t, tool.External)
	assert.True(t, tool.AlwaysAsk)
	assert.True(t, tool.AppliedBySession)
	assert.True(t, tool.NoRetry)
	assert.Equal(t, AllChatSurfaces(), tool.Surfaces)
	assert.Nil(t, tool.Revise, "Allow always names the call as shown: no edits")
	for _, surface := range AllChatSurfaces() {
		assert.ErrorIs(t, reg.SetTrust(BuiltinToolCallTool, surface, TrustExecute), ErrExternalExecute, surface)
		require.NoError(t, database.SetToolTrust(BuiltinToolCallTool, surface, "execute"))
		id := proposeBuiltinCall(t, reg, 7, surface)
		status, _ := rowStatus(t, database, id)
		assert.Equal(t, "pending", status, surface)
	}
	// Never proposed by a model: Propose refuses a session-applied tool.
	_, err := reg.Propose(context.Background(), BuiltinToolCallTool, json.RawMessage(builtinCallArgsJSON),
		Binding{Surface: "main", ConversationID: 7})
	require.Error(t, err)
}

func TestBuiltinCall_ValidateRefusesBadArgs(t *testing.T) {
	reg, _ := newBuiltinRegistry(t)
	for name, args := range map[string]string{
		"no tool":      `{"tool":"","input":{"command":"ls"},"reason":"r"}`,
		"input array":  `{"tool":"Bash","input":[],"reason":"r"}`,
		"unknown key":  `{"tool":"Bash","input":{},"extra":1,"reason":"r"}`,
		"input absent": `{"tool":"Bash","reason":"r"}`,
		"no reason":    `{"tool":"Bash","input":{"command":"ls"}}`,
	} {
		_, err := reg.ProposeSessionCall(context.Background(), BuiltinToolCallTool, json.RawMessage(args),
			Binding{Surface: "main", ConversationID: 7, SessionToken: sessionToken})
		require.Error(t, err, name)
	}
}

// TestBuiltinCall_InterruptedNeverRetried: the process dies while a built-in
// call runs (the row stays executing); the next gate start of the
// conversation lands it `failed: interrupted`. NoRetry: nothing runs it
// again — Apply and a claim refuse it — and the owner can Dismiss it.
func TestBuiltinCall_InterruptedNeverRetried(t *testing.T) {
	reg, database := newBuiltinRegistry(t)
	id := proposeBuiltinCall(t, reg, 7, "main")
	approveRow(t, database, id)
	_, ok, err := reg.ClaimSessionCall(id, sessionToken)
	require.NoError(t, err)
	require.True(t, ok)

	n, err := reg.ExpireSessionCalls(7, time.Now().Add(-20*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	status, msg := rowStatus(t, database, id)
	assert.Equal(t, "failed", status)
	assert.Equal(t, "interrupted", msg)

	_, err = reg.Apply(context.Background(), id)
	require.Error(t, err)
	_, ok, err = reg.ClaimSessionCall(id, sessionToken)
	require.NoError(t, err)
	assert.False(t, ok)
	status, _ = rowStatus(t, database, id)
	assert.Equal(t, "failed", status, "never run again")
	stamped, err := reg.Dismiss(id)
	require.NoError(t, err)
	assert.True(t, stamped)

	// A pending or approved built-in call of a dead session lands as a
	// connector call does.
	pending := proposeBuiltinCall(t, reg, 7, "target")
	_, err = reg.ExpireSessionCalls(7, time.Now().Add(-20*time.Minute))
	require.NoError(t, err)
	status, msg = rowStatus(t, database, pending)
	assert.Equal(t, "failed", status)
	assert.Equal(t, "session ended before approval", msg)
}

// The outcome of an Allow always press, stored while the row was pending,
// survives the claim and the finish: the row keeps it beside the call's
// result. A row without one, and a connector call, keep their result as is.
func TestBuiltinCall_RuleOutcomeKeptAtFinish(t *testing.T) {
	reg, database := newBuiltinRegistry(t)
	for name, tc := range map[string]struct {
		ruleErr    error
		withRule   bool
		result     string
		callErr    string
		wantStatus string
		wantResult string
	}{
		"rule error": {ruleErr: errors.New("disk I/O error"), withRule: true, result: "hi",
			wantStatus: "applied", wantResult: `{"result":"hi","rule_error":"disk I/O error"}`},
		"rule saved": {withRule: true, result: `{"ok":true}`,
			wantStatus: "applied", wantResult: `{"result":{"ok":true},"rule":"saved"}`},
		"failed call": {withRule: true, callErr: "exit status 1",
			wantStatus: "failed", wantResult: `{"rule":"saved"}`},
		"no press": {result: "hi", wantStatus: "applied", wantResult: `"hi"`},
	} {
		id := proposeBuiltinCall(t, reg, 7, "main")
		if tc.withRule {
			ok, err := database.SetPendingAgentActionResult(id, RuleOutcomeJSON(tc.ruleErr))
			require.NoError(t, err)
			require.True(t, ok, name)
		}
		// The owner's Approve (every approve path goes through ApproveSeen,
		// which keeps result_json).
		ok, err := reg.Approve(context.Background(), id, nil)
		require.NoError(t, err)
		require.True(t, ok, name)
		_, ok, err = reg.ClaimSessionCall(id, sessionToken)
		require.NoError(t, err)
		require.True(t, ok, name)
		require.NoError(t, reg.FinishSessionCall(id, sessionToken, tc.result, tc.callErr), name)
		row, err := database.GetAgentAction(id)
		require.NoError(t, err)
		assert.Equal(t, tc.wantStatus, row.Status, name)
		assert.JSONEq(t, tc.wantResult, row.ResultJSON, name)
	}

	// A row no longer pending takes no rule outcome.
	id := proposeBuiltinCall(t, reg, 7, "main")
	approveRow(t, database, id)
	ok, err := database.SetPendingAgentActionResult(id, RuleOutcomeJSON(nil))
	require.NoError(t, err)
	assert.False(t, ok)

	// A connector call's result is stored as before.
	cid := proposeConnectorCall(t, reg, 7)
	approveRow(t, database, cid)
	_, ok, err = reg.ClaimSessionCall(cid, sessionToken)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, reg.FinishSessionCall(cid, sessionToken, "sent", ""))
	row, err := database.GetAgentAction(cid)
	require.NoError(t, err)
	assert.Equal(t, `"sent"`, row.ResultJSON)
}
