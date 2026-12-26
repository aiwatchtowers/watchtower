package tools

import (
	"context"
	"encoding/json"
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

	n, err := reg.ExpireSessionCalls(7, time.Now().Add(-20*time.Minute), nil)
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
	_, err = reg.ExpireSessionCalls(7, time.Now().Add(-20*time.Minute), nil)
	require.NoError(t, err)
	status, msg = rowStatus(t, database, pending)
	assert.Equal(t, "failed", status)
	assert.Equal(t, "session ended before approval", msg)
}

// proposeBuiltinWithKey proposes a built-in card offering alwaysKey.
func proposeBuiltinWithKey(t *testing.T, reg *Registry, alwaysKey string) int64 {
	t.Helper()
	b, err := json.Marshal(StoredBuiltinCall{Tool: "Bash", Input: json.RawMessage(`{"command":"curl https://example.com"}`),
		Cwd: "/work/acme", TurnID: "t1", AlwaysKey: alwaysKey, Reason: "runs a command"})
	require.NoError(t, err)
	rc, err := reg.ProposeSessionCall(context.Background(), BuiltinToolCallTool, b,
		Binding{Surface: "main", ConversationID: 7, SessionToken: sessionToken, TurnID: "t1"})
	require.NoError(t, err)
	return rc.ActionID
}

func ruleCount(t *testing.T, database *db.DB) int {
	t.Helper()
	rules, err := database.ListChatToolRules()
	require.NoError(t, err)
	return len(rules)
}

// The outcome of an Allow always press, stored with the approval, survives
// the claim and the finish: the row keeps it beside the call's result. A
// row without one, and a connector call, keep their result as is.
func TestBuiltinCall_RuleOutcomeKeptAtFinish(t *testing.T) {
	reg, database := newBuiltinRegistry(t)
	for name, tc := range map[string]struct {
		key        string
		always     bool
		result     string
		callErr    string
		wantStatus string
		wantResult string
	}{
		"rule error": {key: "Nope\x00curl", always: true, result: `"hi"`, wantStatus: "applied"},
		"rule saved": {key: "Bash\x00curl", always: true, result: `{"ok":true}`,
			wantStatus: "applied", wantResult: `{"result":{"ok":true},"rule":"saved"}`},
		"failed call": {key: "Bash\x00curl", always: true, callErr: "exit status 1",
			wantStatus: "failed", wantResult: `{"rule":"saved"}`},
		// A plain Allow nests the output too (#2595 fix round 1): output that
		// looks like a rule outcome is never read as one.
		"no press": {key: "Bash\x00curl", result: `"hi"`, wantStatus: "applied", wantResult: `{"result":"hi"}`},
		"output like an outcome": {key: "Bash\x00curl", result: `{"rule_error":"x"}`, wantStatus: "applied",
			wantResult: `{"result":{"rule_error":"x"}}`},
	} {
		id := proposeBuiltinWithKey(t, reg, tc.key)
		var ok bool
		var ruleErr, err error
		if tc.always {
			ok, ruleErr, err = reg.ApproveSeenAlways(context.Background(), id, nil, "")
		} else {
			ok, err = reg.Approve(context.Background(), id, nil)
		}
		require.NoError(t, err, name)
		require.True(t, ok, name)
		_, ok, err = reg.ClaimSessionCall(id, sessionToken)
		require.NoError(t, err)
		require.True(t, ok, name)
		require.NoError(t, reg.FinishSessionCall(id, sessionToken, tc.result, tc.callErr), name)
		row, err := database.GetAgentAction(id)
		require.NoError(t, err)
		assert.Equal(t, tc.wantStatus, row.Status, name)
		if name == "rule error" {
			require.Error(t, ruleErr)
			var res map[string]json.RawMessage
			require.NoError(t, json.Unmarshal([]byte(row.ResultJSON), &res))
			assert.JSONEq(t, `"hi"`, string(res["result"]))
			assert.Contains(t, string(res["rule_error"]), "CHECK")
			continue
		}
		assert.NoError(t, ruleErr, name)
		assert.JSONEq(t, tc.wantResult, row.ResultJSON, name)
		if !tc.always {
			saved, outcome := RuleOutcomeOf(row.ResultJSON)
			assert.False(t, saved, name)
			assert.Empty(t, outcome, "the call's output is not a rule outcome: "+name)
		}
	}

	// A connector call's result is stored as before.
	cid := proposeConnectorCall(t, reg, 7)
	approveRow(t, database, cid)
	_, ok, err := reg.ClaimSessionCall(cid, sessionToken)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, reg.FinishSessionCall(cid, sessionToken, "sent", ""))
	row, err := database.GetAgentAction(cid)
	require.NoError(t, err)
	assert.Equal(t, `"sent"`, row.ResultJSON)
}

// Allow always saves its rule only with a landed approve: a stale
// --args-sha256, an edit (the tool takes none), a row already decided or a
// card offering no rule save nothing. A malformed rule still approves.
func TestBuiltinCall_AlwaysRuleOnlyWithTheApprove(t *testing.T) {
	reg, database := newBuiltinRegistry(t)
	ctx := context.Background()

	stale := proposeBuiltinWithKey(t, reg, "Bash\x00curl")
	_, _, err := reg.ApproveSeenAlways(ctx, stale, nil, "deadbeef")
	require.ErrorIs(t, err, ErrArgsChanged)

	patched := proposeBuiltinWithKey(t, reg, "Bash\x00curl")
	_, _, err = reg.ApproveSeenAlways(ctx, patched, json.RawMessage(`{"input":{"command":"ls"}}`), "")
	require.Error(t, err)

	rejected := proposeBuiltinWithKey(t, reg, "Bash\x00curl")
	ok, err := reg.Reject(rejected)
	require.NoError(t, err)
	require.True(t, ok)
	ok, _, err = reg.ApproveSeenAlways(ctx, rejected, nil, "")
	require.NoError(t, err)
	assert.False(t, ok)

	none := proposeBuiltinWithKey(t, reg, "")
	_, _, err = reg.ApproveSeenAlways(ctx, none, nil, "")
	require.ErrorIs(t, err, ErrNoAlwaysRule)

	assert.Equal(t, 0, ruleCount(t, database), "no rule without a landed approve")
	for _, id := range []int64{stale, patched, none} {
		status, _ := rowStatus(t, database, id)
		assert.Equal(t, "pending", status, id)
	}

	bad := proposeBuiltinWithKey(t, reg, "no separator")
	ok, ruleErr, err := reg.ApproveSeenAlways(ctx, bad, nil, "")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.ErrorIs(t, ruleErr, db.ErrMalformedRule)
	assert.Equal(t, 0, ruleCount(t, database))
}

// An approved Allow always card the session never runs (Close, Stop, a dead
// session swept at the next gate start) keeps its rule outcome when it is
// expired, as FinishSessionCall does.
func TestBuiltinCall_RuleOutcomeSurvivesExpire(t *testing.T) {
	reg, database := newBuiltinRegistry(t)
	ctx := context.Background()
	closed := proposeBuiltinWithKey(t, reg, "Nope\x00curl")
	_, ruleErr, err := reg.ApproveSeenAlways(ctx, closed, nil, "")
	require.NoError(t, err)
	require.Error(t, ruleErr)
	ok, err := reg.ExpireSessionCall(closed, sessionToken, "session ended before approval")
	require.NoError(t, err)
	require.True(t, ok)

	swept := proposeBuiltinWithKey(t, reg, "Bash\x00curl")
	_, _, err = reg.ApproveSeenAlways(ctx, swept, nil, "")
	require.NoError(t, err)
	interrupted := proposeBuiltinWithKey(t, reg, "Bash\x00wget")
	_, _, err = reg.ApproveSeenAlways(ctx, interrupted, nil, "")
	require.NoError(t, err)
	_, ok, err = reg.ClaimSessionCall(interrupted, sessionToken)
	require.NoError(t, err)
	require.True(t, ok)
	_, err = reg.ExpireSessionCalls(7, time.Now().Add(-20*time.Minute), nil)
	require.NoError(t, err)

	row, err := database.GetAgentAction(closed)
	require.NoError(t, err)
	assert.Equal(t, "failed", row.Status)
	assert.Contains(t, row.ResultJSON, `"rule_error"`)
	for _, id := range []int64{swept, interrupted} {
		row, err := database.GetAgentAction(id)
		require.NoError(t, err)
		assert.Equal(t, "failed", row.Status, id)
		assert.JSONEq(t, `{"rule":"saved"}`, row.ResultJSON, id)
	}
}

// The sweep asks each row's lease: a live token's rows stay (a concurrent
// run of the same conversation), a dead token's go whatever their age, and
// a row the lease cannot vouch for keeps the age rules.
func TestExpireSessionCalls_AsksTheLease(t *testing.T) {
	reg, database := newBuiltinRegistry(t)
	propose := func(token string, conv int64) int64 {
		rc, err := reg.ProposeSessionCall(context.Background(), BuiltinToolCallTool, json.RawMessage(builtinCallArgsJSON),
			Binding{Surface: "main", ConversationID: conv, SessionToken: token, TurnID: "t1"})
		require.NoError(t, err)
		return rc.ActionID
	}
	liveOwn := propose("live", 7)
	deadOther := propose("dead", 8)
	unknownOwn := propose("unknown", 7)
	unknownOther := propose("unknown", 8)
	live := func(token string) SessionState {
		return map[string]SessionState{"live": SessionLive, "dead": SessionDead}[token]
	}
	n, err := reg.ExpireSessionCalls(7, time.Now().Add(-20*time.Minute), live)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	for id, want := range map[int64]string{liveOwn: "pending", deadOther: "failed", unknownOwn: "failed", unknownOther: "pending"} {
		status, _ := rowStatus(t, database, id)
		assert.Equal(t, want, status, id)
	}
}

// An Allow always approve that lands between the expiry's read of the row
// and its UPDATE keeps its rule outcome: the UPDATE reads result_json
// itself (codex r1 P2-3).
func TestBuiltinCall_ExpiryKeepsAnApproveThatLandedAfterTheRead(t *testing.T) {
	reg, database := newBuiltinRegistry(t)
	id := proposeBuiltinWithKey(t, reg, "Bash\x00curl")
	stale, err := database.GetAgentAction(id) // the expiry's read: pending, no outcome yet
	require.NoError(t, err)
	_, _, err = reg.ApproveSeenAlways(context.Background(), id, nil, "")
	require.NoError(t, err)
	ok, err := reg.expireSessionRow(stale, []string{"pending", "approved"}, "session ended before approval")
	require.NoError(t, err)
	require.True(t, ok)
	row, err := database.GetAgentAction(id)
	require.NoError(t, err)
	assert.Equal(t, "failed", row.Status)
	assert.JSONEq(t, `{"rule":"saved"}`, row.ResultJSON)

	// A connector call's result_json is still cleared; a builtin row with
	// no outcome stays empty.
	plain := proposeBuiltinWithKey(t, reg, "Bash\x00wget")
	ok, err = reg.ExpireSessionCall(plain, sessionToken, "stopped")
	require.NoError(t, err)
	require.True(t, ok)
	row, err = database.GetAgentAction(plain)
	require.NoError(t, err)
	assert.Empty(t, row.ResultJSON)
}

// A built-in call takes no edits: an approve with a patch is refused and the
// row stays pending with its args (the call runs only as the card showed it).
func TestBuiltinCall_EditedApproveRefused(t *testing.T) {
	reg, database := newBuiltinRegistry(t)
	id := proposeBuiltinWithKey(t, reg, "Bash\x00curl")
	before, err := database.GetAgentAction(id)
	require.NoError(t, err)
	_, err = reg.Approve(context.Background(), id, json.RawMessage(`{"input":{"command":"rm -rf /"}}`))
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	after, err := database.GetAgentAction(id)
	require.NoError(t, err)
	assert.Equal(t, "pending", after.Status)
	assert.Equal(t, before.ArgsJSON, after.ArgsJSON)
}

// A call touching Watchtower's or the assistant's credentials never gets an
// Allow always rule, even with a key on the row and whatever the caller
// (defence in depth behind its card, which offers none): refused, nothing
// approved or saved (#2595 fix round 1).
func TestBuiltinCall_CredentialsNeverGetARule(t *testing.T) {
	reg, database := newBuiltinRegistry(t)
	b, err := json.Marshal(StoredBuiltinCall{Tool: "Bash", Input: json.RawMessage(`{"command":"cat ~/.config/watchtower/config.yaml"}`),
		Cwd: "/work/acme", TurnID: "t1", AlwaysKey: "Bash\x00cat", TouchesCredentials: true, Reason: "runs a command"})
	require.NoError(t, err)
	rc, err := reg.ProposeSessionCall(context.Background(), BuiltinToolCallTool, b,
		Binding{Surface: "main", ConversationID: 7, SessionToken: sessionToken, TurnID: "t1"})
	require.NoError(t, err)
	row, err := database.GetAgentAction(rc.ActionID)
	require.NoError(t, err)
	assert.False(t, AlwaysRuleOffered(row))
	ok, ruleErr, err := reg.ApproveSeenAlways(context.Background(), rc.ActionID, nil, ArgsSHA256(row.ArgsJSON))
	assert.ErrorIs(t, err, ErrNoAlwaysRule)
	assert.False(t, ok)
	assert.NoError(t, ruleErr)
	assert.Zero(t, ruleCount(t, database))
	row, err = database.GetAgentAction(rc.ActionID)
	require.NoError(t, err)
	assert.Equal(t, "pending", row.Status)
}

// proposeBuiltinRaw proposes a built-in card from its raw args JSON.
func proposeBuiltinRaw(t *testing.T, reg *Registry, args string) int64 {
	t.Helper()
	rc, err := reg.ProposeSessionCall(context.Background(), BuiltinToolCallTool, json.RawMessage(args),
		Binding{Surface: "main", ConversationID: 7, SessionToken: sessionToken, TurnID: "t1"})
	require.NoError(t, err)
	return rc.ActionID
}

func rulesSaved(t *testing.T, database *db.DB) []string {
	t.Helper()
	rules, err := database.ListChatToolRules()
	require.NoError(t, err)
	var got []string
	for _, r := range rules {
		got = append(got, r.Tool+" "+r.Pattern)
	}
	return got
}

// A compound card offers every missing part's rule: Allow always saves them
// all with the approve (#2874).
func TestApproveSeenAlways_SavesEveryKey(t *testing.T) {
	reg, database := newBuiltinRegistry(t)
	id := proposeBuiltinRaw(t, reg, `{"tool":"Bash","input":{"command":"git log | head"},"cwd":"/work/acme",`+
		`"turn_id":"t1","always_key":"Bash\u0000git log","always_keys":["Bash\u0000git log","Bash\u0000head"],`+
		`"always_label":"Allow always “git log”, “head”","touches_credentials":false,"reason":"runs a command"}`)
	row, err := database.GetAgentAction(id)
	require.NoError(t, err)
	assert.True(t, AlwaysRuleOffered(row))
	ok, ruleErr, err := reg.ApproveSeenAlways(context.Background(), id, nil, "")
	require.NoError(t, err)
	require.NoError(t, ruleErr)
	assert.True(t, ok)
	assert.Equal(t, []string{"Bash git log", "Bash head"}, rulesSaved(t, database))
}

// A row written by an older binary carries only always_key: its one rule is
// still saved (Review Focus 5).
func TestApproveSeenAlways_LegacyRowSavesOneRule(t *testing.T) {
	reg, database := newBuiltinRegistry(t)
	id := proposeBuiltinRaw(t, reg, builtinCallArgsJSON)
	ok, ruleErr, err := reg.ApproveSeenAlways(context.Background(), id, nil, "")
	require.NoError(t, err)
	require.NoError(t, ruleErr)
	assert.True(t, ok)
	assert.Equal(t, []string{"Bash curl"}, rulesSaved(t, database))
}

// One malformed key among several saves none; the call is still approved.
func TestApproveSeenAlways_MalformedKeySavesNone(t *testing.T) {
	reg, database := newBuiltinRegistry(t)
	id := proposeBuiltinRaw(t, reg, `{"tool":"Bash","input":{"command":"git log | head"},"cwd":"/work/acme",`+
		`"turn_id":"t1","always_key":"Bash\u0000git log","always_keys":["Bash\u0000git log","head"],`+
		`"always_label":"x","touches_credentials":false,"reason":"runs a command"}`)
	ok, ruleErr, err := reg.ApproveSeenAlways(context.Background(), id, nil, "")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.ErrorIs(t, ruleErr, db.ErrMalformedRule)
	assert.Empty(t, rulesSaved(t, database))
}
