package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

type echoArgs struct {
	Text   string `json:"text"`
	Reason string `json:"reason"`
}

// newEchoTool is a write tool whose Execute records what it was called with.
func newEchoTool(t *testing.T, external bool, executed *[]Call) *Tool {
	t.Helper()
	schema, err := jsonschema.For[echoArgs](nil)
	require.NoError(t, err)
	return &Tool{
		Name: "echo", Description: "test tool", InputSchema: schema,
		Access: AccessWrite, External: external, Surfaces: []string{"main"},
		Validate: func(_ context.Context, _ *db.DB, raw json.RawMessage) error {
			var a echoArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return &ValidationError{Msg: "bad json"}
			}
			if a.Text == "" {
				return &ValidationError{Msg: "text is required"}
			}
			return nil
		},
		Execute: func(_ context.Context, _ *db.DB, call Call) (any, error) {
			*executed = append(*executed, call)
			return map[string]any{"echoed": true}, nil
		},
	}
}

// newLooseTool is a write tool whose own Validate accepts ANY arguments, so a
// rejection can only have come from the schema layer — `echoArgs` marks both
// `text` and `reason` required.
func newLooseTool(t *testing.T) *Tool {
	t.Helper()
	schema, err := jsonschema.For[echoArgs](nil)
	require.NoError(t, err)
	return &Tool{
		Name: "loose", Description: "test tool", InputSchema: schema, Access: AccessWrite,
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute:  func(context.Context, *db.DB, Call) (any, error) { return map[string]any{"ok": true}, nil },
	}
}

type peekArgs struct {
	Query string `json:"query"`
}

// newPeekTool is a read tool whose Execute returns fixed data and records the
// calls it saw, so a test can assert a read went through without a proposal row.
func newPeekTool(t *testing.T, executed *[]Call) *Tool {
	t.Helper()
	schema, err := jsonschema.For[peekArgs](nil)
	require.NoError(t, err)
	return &Tool{
		Name: "peek", Description: "test read tool", InputSchema: schema, Access: AccessRead,
		Execute: func(_ context.Context, _ *db.DB, call Call) (any, error) {
			*executed = append(*executed, call)
			return map[string]any{"found": float64(2)}, nil
		},
	}
}

func openDB(t *testing.T) *db.DB {
	t.Helper()
	return db.OpenTestDB(t)
}

func TestPropose_RecordsPendingAndNeverExecutes(t *testing.T) {
	database := openDB(t)
	var executed []Call
	reg := New(database)
	require.NoError(t, reg.Register(newEchoTool(t, false, &executed)))

	rc, err := reg.Propose(context.Background(), "echo",
		json.RawMessage(`{"text":"hi","reason":"because"}`),
		Binding{Surface: "main", ConversationID: 4, TurnID: "t1"})
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status)
	assert.Contains(t, rc.Message, "do not claim it is done")
	assert.Empty(t, executed, "a write tool must not execute on propose (AGENT-01)")

	row, err := database.GetAgentAction(rc.ActionID)
	require.NoError(t, err)
	assert.Equal(t, "because", row.Reason)
	assert.Equal(t, "main", row.Surface)
	assert.Equal(t, int64(4), row.ConversationID)
	assert.Equal(t, "t1", row.TurnID)
}

func TestPropose_ValidationErrorWritesNoRow(t *testing.T) {
	database := openDB(t)
	var executed []Call
	reg := New(database)
	require.NoError(t, reg.Register(newEchoTool(t, false, &executed)))

	_, err := reg.Propose(context.Background(), "echo", json.RawMessage(`{"reason":"x"}`), Binding{})
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	rows, _ := database.ListAgentActions(db.AgentActionFilter{})
	assert.Empty(t, rows)
}

func TestPropose_InvalidJSONWritesNoRow(t *testing.T) {
	database := openDB(t)
	var executed []Call
	reg := New(database)
	require.NoError(t, reg.Register(newEchoTool(t, false, &executed)))

	_, err := reg.Propose(context.Background(), "echo", json.RawMessage(`{not json`), Binding{})
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	rows, _ := database.ListAgentActions(db.AgentActionFilter{})
	assert.Empty(t, rows)
	assert.Empty(t, executed)
}

// Go reads the last of two equal keys, the app's card the first, and the row
// stores the bytes as sent: such a call is refused for every tool and trust.
func TestPropose_DuplicateKeyWritesNoRow(t *testing.T) {
	for name, args := range map[string]string{
		"top":       `{"text":"a","text":"b","reason":"r"}`,
		"reason":    `{"text":"a","reason":"r","reason":"s"}`,
		"escaped":   `{"text":"a","te\u0078t":"b","reason":"r"}`,
		"in object": `{"text":"a","more":{"x":1,"y":{},"x":2},"reason":"r"}`,
		"in array":  `{"text":"a","more":[[],{"x":[1],"x":2}],"reason":"r"}`,
	} {
		for _, trust := range []Trust{TrustAsk, TrustExecute} {
			t.Run(name+"/"+string(trust), func(t *testing.T) {
				database := openDB(t)
				var executed []Call
				tool := newEchoTool(t, false, &executed)
				tool.InputSchema = &jsonschema.Schema{Type: "object"}
				reg := New(database)
				require.NoError(t, reg.Register(tool))
				require.NoError(t, reg.SetTrust("echo", "main", trust))
				_, err := reg.Propose(context.Background(), "echo", json.RawMessage(args), Binding{Surface: "main"})
				var verr *ValidationError
				assert.ErrorAs(t, err, &verr)
				rows, err := database.ListAgentActions(db.AgentActionFilter{})
				require.NoError(t, err)
				assert.Empty(t, rows)
				assert.Empty(t, executed)
			})
		}
	}
	// The same key in two objects, and a key equal to a value, are no repeat.
	database := openDB(t)
	var executed []Call
	tool := newEchoTool(t, false, &executed)
	tool.InputSchema = &jsonschema.Schema{Type: "object"}
	reg := New(database)
	require.NoError(t, reg.Register(tool))
	_, err := reg.Propose(context.Background(), "echo",
		json.RawMessage(`{"text":"reason","more":[{"x":"x"},{"x":{"x":["x","x"]}}],"reason":"r"}`), Binding{Surface: "main"})
	require.NoError(t, err)
}

func TestPropose_MissingReasonWritesNoRow(t *testing.T) {
	database := openDB(t)
	var executed []Call
	reg := New(database)
	require.NoError(t, reg.Register(newEchoTool(t, false, &executed)))

	// text is present (so the tool's own Validate passes) but reason is not.
	_, err := reg.Propose(context.Background(), "echo", json.RawMessage(`{"text":"hi"}`), Binding{})
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	rows, _ := database.ListAgentActions(db.AgentActionFilter{})
	assert.Empty(t, rows)
	assert.Empty(t, executed)
}

func TestPropose_UnknownOrReadToolRejected(t *testing.T) {
	reg := New(openDB(t))
	_, err := reg.Propose(context.Background(), "nope", json.RawMessage(`{}`), Binding{})
	assert.ErrorIs(t, err, ErrUnknownTool)

	// A read tool is registered but can never be proposed — the proposal flow
	// exists for writes only.
	var executed []Call
	require.NoError(t, reg.Register(newPeekTool(t, &executed)))
	_, err = reg.Propose(context.Background(), "peek", json.RawMessage(`{}`), Binding{})
	assert.ErrorIs(t, err, ErrNotWritable)
}

// A read tool is mounted over MCP with the raw AddTool path, which panics on a
// nil schema (go-sdk mcp/server.go:242-248); it also has nothing to run without
// an Execute. Register rejects both so the panic and the nil-Execute crash are
// impossible by construction, not by reviewer vigilance.
func TestRegister_ReadToolNeedsSchemaAndExecute(t *testing.T) {
	reg := New(openDB(t))
	run := func(context.Context, *db.DB, Call) (any, error) { return nil, nil }
	schema, err := jsonschema.For[peekArgs](nil)
	require.NoError(t, err)

	err = reg.Register(&Tool{Name: "no_schema", Access: AccessRead, Execute: run})
	require.Error(t, err, "a read tool with a nil InputSchema must be rejected")

	err = reg.Register(&Tool{Name: "no_execute", Access: AccessRead, InputSchema: schema})
	require.Error(t, err, "a read tool with no Execute has nothing to run")

	require.NoError(t, reg.Register(&Tool{Name: "ok", Access: AccessRead, InputSchema: schema, Execute: run}))
}

// CallRead is the runtime-B read path: it runs a read tool's Execute and returns
// the data, writing NO agent_actions row (a read is not a proposal).
func TestCallRead_ReturnsDataAndWritesNoRow(t *testing.T) {
	database := openDB(t)
	var executed []Call
	reg := New(database)
	require.NoError(t, reg.Register(newPeekTool(t, &executed)))

	data, err := reg.CallRead(context.Background(), "peek", json.RawMessage(`{"query":"x"}`), Binding{})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"found": float64(2)}, data)
	require.Len(t, executed, 1)
	assert.JSONEq(t, `{"query":"x"}`, string(executed[0].Args))

	rows, _ := database.ListAgentActions(db.AgentActionFilter{})
	assert.Empty(t, rows, "a read must not record a proposal row")
}

// CallRead refuses a write tool — writes only ever go through Propose, so the
// proposal flow can never be bypassed by calling a write as if it were a read.
func TestCallRead_RefusesWriteTool(t *testing.T) {
	database := openDB(t)
	var executed []Call
	reg := New(database)
	require.NoError(t, reg.Register(newEchoTool(t, false, &executed)))

	_, err := reg.CallRead(context.Background(), "echo", json.RawMessage(`{"text":"hi"}`), Binding{})
	assert.ErrorIs(t, err, ErrNotReadable)
	assert.Empty(t, executed, "a write tool must never Execute through the read path")
}

// CallRead validates args against the tool's schema before Execute; a bad call
// is a model-facing ValidationError and the tool never runs.
func TestCallRead_ValidatesSchema(t *testing.T) {
	database := openDB(t)
	var executed []Call
	reg := New(database)
	require.NoError(t, reg.Register(newPeekTool(t, &executed)))

	_, err := reg.CallRead(context.Background(), "peek", json.RawMessage(`{"query":123}`), Binding{})
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Empty(t, executed)
}

func TestCallRead_UnknownTool(t *testing.T) {
	reg := New(openDB(t))
	_, err := reg.CallRead(context.Background(), "nope", json.RawMessage(`{}`), Binding{})
	assert.ErrorIs(t, err, ErrUnknownTool)
}

// A no-arg read call arrives as absent, empty, or literal null (an MCP client
// with no arguments) — all mean "no filters" and must reach Execute, not trip
// the object-schema validation. list_targets has all-optional args, so a
// no-arg call is legitimate.
func TestCallRead_NoArgsNormalizedToEmptyObject(t *testing.T) {
	reg := New(openDB(t))
	require.NoError(t, reg.Register(NewListTargets()))
	for _, args := range []string{``, `null`, `{}`} {
		_, err := reg.CallRead(context.Background(), "list_targets", json.RawMessage(args), Binding{})
		require.NoError(t, err, "args %q must be accepted", args)
	}
}

// Spec §4: schema validation runs BEFORE the tool's own semantic Validate, so
// a call missing a required argument is rejected even by a tool that would
// have accepted it — and no row is written.
func TestPropose_SchemaRejectsMissingRequiredField(t *testing.T) {
	database := openDB(t)
	reg := New(database)
	require.NoError(t, reg.Register(newLooseTool(t)))

	_, err := reg.Propose(context.Background(), "loose", json.RawMessage(`{"reason":"r"}`), Binding{})
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Contains(t, verr.Msg, "text", "the schema message must name the missing argument")
	rows, _ := database.ListAgentActions(db.AgentActionFilter{})
	assert.Empty(t, rows)
}

// RunDirect (the CLI face) gets a tool that never went through Register, so it
// resolves the schema itself — the same gate, before Validate and Execute.
func TestRunDirect_SchemaRejectsMissingRequiredField(t *testing.T) {
	database := openDB(t)
	tool := newLooseTool(t)

	_, err := RunDirect(context.Background(), database, tool, json.RawMessage(`{"reason":"r"}`))
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Contains(t, verr.Msg, "text")

	out, err := RunDirect(context.Background(), database, tool, json.RawMessage(`{"text":"hi","reason":"r"}`))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"ok": true}, out)
}

func TestRegister_RejectsUnknownAccess(t *testing.T) {
	reg := New(openDB(t))
	schema, err := jsonschema.For[echoArgs](nil)
	require.NoError(t, err)
	err = reg.Register(&Tool{
		Name: "bogus", Description: "x", InputSchema: schema, Access: Access("bogus"),
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute:  func(context.Context, *db.DB, Call) (any, error) { return nil, nil },
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "access")
	_, ok := reg.Get("bogus")
	assert.False(t, ok, "a rejected tool must not land in the registry")
}

func TestApply_ExecutesOnceAndRecordsResult(t *testing.T) {
	database := openDB(t)
	var executed []Call
	reg := New(database)
	require.NoError(t, reg.Register(newEchoTool(t, false, &executed)))
	rc, err := reg.Propose(context.Background(), "echo", json.RawMessage(`{"text":"hi","reason":"r"}`), Binding{Surface: "main"})
	require.NoError(t, err)

	// pending is not applicable — the owner has to approve first.
	_, err = reg.Apply(context.Background(), rc.ActionID)
	assert.ErrorIs(t, err, ErrBadTransition)

	ok, err := database.TransitionAgentAction(rc.ActionID, []string{"pending"}, "approved", "", "")
	require.NoError(t, err)
	require.True(t, ok)

	row, err := reg.Apply(context.Background(), rc.ActionID)
	require.NoError(t, err)
	assert.Equal(t, "applied", row.Status)
	assert.JSONEq(t, `{"echoed":true}`, row.ResultJSON)
	assert.Len(t, executed, 1)
	assert.Equal(t, rc.ActionID, executed[0].ActionID)

	// AGENT-05: applied is terminal.
	_, err = reg.Apply(context.Background(), rc.ActionID)
	assert.ErrorIs(t, err, ErrBadTransition)
	assert.Len(t, executed, 1)
}

func TestApply_FailureLandsFailedAndIsRetriable(t *testing.T) {
	database := openDB(t)
	reg := New(database)
	calls := 0
	schema, _ := jsonschema.For[echoArgs](nil)
	require.NoError(t, reg.Register(&Tool{
		Name: "flaky", Description: "x", InputSchema: schema, Access: AccessWrite,
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute: func(context.Context, *db.DB, Call) (any, error) {
			calls++
			if calls == 1 {
				return nil, errors.New("boom")
			}
			return map[string]any{"ok": true}, nil
		},
	}))
	rc, _ := reg.Propose(context.Background(), "flaky", json.RawMessage(`{"text":"hi","reason":"r"}`), Binding{})
	_, _ = database.TransitionAgentAction(rc.ActionID, []string{"pending"}, "approved", "", "")

	row, err := reg.Apply(context.Background(), rc.ActionID)
	require.NoError(t, err)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, "boom", row.Error)

	row, err = reg.Apply(context.Background(), rc.ActionID)
	require.NoError(t, err)
	assert.Equal(t, "applied", row.Status)
	assert.Empty(t, row.Error)
}

// TestApply_ClaimPreservesPriorErrorUntilFinish pins the fix for the claim
// wiping a failed row's error text: `approved|failed → executing` used to
// write error="" unconditionally, so a process that died mid-execute left an
// `executing` row with no trace of the failure that led to the retry — the
// audit trail (agent_actions rows are never deleted) lost the very thing it
// exists to keep. The claim must carry the row's existing error through
// until the new outcome overwrites it.
func TestApply_ClaimPreservesPriorErrorUntilFinish(t *testing.T) {
	database := openDB(t)
	reg := New(database)
	calls := 0
	var errorWhileExecuting string
	schema, _ := jsonschema.For[echoArgs](nil)
	require.NoError(t, reg.Register(&Tool{
		Name: "retry", Description: "x", InputSchema: schema, Access: AccessWrite,
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute: func(_ context.Context, _ *db.DB, call Call) (any, error) {
			calls++
			row, err := database.GetAgentAction(call.ActionID)
			require.NoError(t, err)
			errorWhileExecuting = row.Error
			if calls == 1 {
				return nil, errors.New("boom")
			}
			return map[string]any{"ok": true}, nil
		},
	}))
	rc, _ := reg.Propose(context.Background(), "retry", json.RawMessage(`{"text":"hi","reason":"r"}`), Binding{})
	_, _ = database.TransitionAgentAction(rc.ActionID, []string{"pending"}, "approved", "", "")

	row, err := reg.Apply(context.Background(), rc.ActionID)
	require.NoError(t, err)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, "boom", row.Error)
	assert.Empty(t, errorWhileExecuting, "the first attempt has no prior failure to preserve")

	// Retry: while the second Execute runs, the row is `executing` and must
	// still read the PRIOR failure's error, not "" — the claim UPDATE must
	// not wipe it ahead of the new outcome.
	row, err = reg.Apply(context.Background(), rc.ActionID)
	require.NoError(t, err)
	assert.Equal(t, "applied", row.Status)
	assert.Empty(t, row.Error, "a successful retry clears the old error")
	assert.Equal(t, "boom", errorWhileExecuting, "the claim must preserve the prior failure's error while executing")
}

// TestAgent05_RejectDuringExecuteCannotStealTheClaim pins the other half of
// the claim: once Apply has moved the row to `executing`, a decision that
// lands while Execute is in flight (the owner hitting Reject in the Desktop)
// no longer matches, so the apply that is ALREADY performing the side effect
// finishes and records it. Before the claim this same race left the write
// done and the row `rejected`.
func TestAgent05_RejectDuringExecuteCannotStealTheClaim(t *testing.T) {
	database := openDB(t)
	reg := New(database)
	schema, err := jsonschema.For[echoArgs](nil)
	require.NoError(t, err)
	var rejectMatched bool
	require.NoError(t, reg.Register(&Tool{
		Name: "racy", Description: "x", InputSchema: schema, Access: AccessWrite,
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute: func(_ context.Context, _ *db.DB, call Call) (any, error) {
			// The owner rejects the action in the Desktop while this Execute
			// call is still running: the row is claimed, so nothing matches.
			ok, terr := database.TransitionAgentAction(call.ActionID, []string{"pending", "approved"}, "rejected", "", "")
			require.NoError(t, terr)
			rejectMatched = ok
			return map[string]any{"ok": true}, nil
		},
	}))
	rc, err := reg.Propose(context.Background(), "racy", json.RawMessage(`{"text":"hi","reason":"r"}`), Binding{})
	require.NoError(t, err)
	ok, err := database.TransitionAgentAction(rc.ActionID, []string{"pending"}, "approved", "", "")
	require.NoError(t, err)
	require.True(t, ok)

	applied, err := reg.Apply(context.Background(), rc.ActionID)
	require.NoError(t, err)
	assert.False(t, rejectMatched, "a claimed row must not be decidable from under the apply that holds it")
	assert.Equal(t, "applied", applied.Status)

	row, err := database.GetAgentAction(rc.ActionID)
	require.NoError(t, err)
	assert.Equal(t, "applied", row.Status)
}

// TestApply_ExecErrorSurvivesFinishTransitionFailure pins the fix for the
// DB-error sub-path after Execute fails: finishTransition's own CAS can lose
// a race too (something else moved the row out of `executing` while Execute
// was still in flight), and before the fix that dropped Execute's own error
// text entirely — the caller learned only the CAS mismatch, never what the
// tool itself failed on. The wrapped error must carry both.
func TestApply_ExecErrorSurvivesFinishTransitionFailure(t *testing.T) {
	database := openDB(t)
	reg := New(database)
	schema, err := jsonschema.For[echoArgs](nil)
	require.NoError(t, err)
	require.NoError(t, reg.Register(&Tool{
		Name: "raceaway", Description: "x", InputSchema: schema, Access: AccessWrite,
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute: func(_ context.Context, _ *db.DB, call Call) (any, error) {
			// Something else moves the row out of `executing` while this
			// Execute call is still running, so Apply's own finishTransition
			// CAS (executing -> failed) has nothing left to match.
			ok, terr := database.TransitionAgentAction(call.ActionID, []string{"executing"}, "rejected", "", "")
			require.NoError(t, terr)
			require.True(t, ok)
			return nil, errors.New("boom")
		},
	}))
	rc, err := reg.Propose(context.Background(), "raceaway", json.RawMessage(`{"text":"hi","reason":"r"}`), Binding{})
	require.NoError(t, err)
	_, err = database.TransitionAgentAction(rc.ActionID, []string{"pending"}, "approved", "", "")
	require.NoError(t, err)

	row, err := reg.Apply(context.Background(), rc.ActionID)
	assert.Nil(t, row)
	require.Error(t, err)
	assert.ErrorContains(t, err, "boom", "Execute's own error text must survive a finishTransition CAS failure")
	assert.ErrorIs(t, err, ErrBadTransition)
}

// TestAgent05_ConcurrentApplyExecutesOnce is the guard the claim exists for:
// two overlapping applies on one approved row must produce exactly one side
// effect. The loser has to be refused BEFORE Execute, not after — a
// check-then-execute-then-CAS Apply passes the status assertions and still
// files two Jira issues.
func TestAgent05_ConcurrentApplyExecutesOnce(t *testing.T) {
	database := openDB(t)
	reg := New(database)
	schema, err := jsonschema.For[echoArgs](nil)
	require.NoError(t, err)
	release := make(chan struct{})
	entered := make(chan struct{}, 2)
	var mu sync.Mutex
	executions := 0
	require.NoError(t, reg.Register(&Tool{
		Name: "slow", Description: "x", InputSchema: schema, Access: AccessWrite,
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute: func(context.Context, *db.DB, Call) (any, error) {
			mu.Lock()
			executions++
			mu.Unlock()
			entered <- struct{}{}
			<-release
			return map[string]any{"ok": true}, nil
		},
	}))
	rc, err := reg.Propose(context.Background(), "slow", json.RawMessage(`{"text":"hi","reason":"r"}`), Binding{})
	require.NoError(t, err)
	ok, err := database.TransitionAgentAction(rc.ActionID, []string{"pending"}, "approved", "", "")
	require.NoError(t, err)
	require.True(t, ok)

	type outcome struct {
		row *db.AgentAction
		err error
	}
	results := make(chan outcome, 2)
	for range 2 {
		go func() {
			row, err := reg.Apply(context.Background(), rc.ActionID)
			results <- outcome{row, err}
		}()
	}

	<-entered // one Apply holds the claim and is inside Execute
	// The winner cannot answer while it is blocked, so this is the loser. If
	// nothing answers, the second Apply is blocked inside Execute too — the
	// defect, which hangs here for go test -timeout to report.
	loser := <-results
	assert.ErrorIs(t, loser.err, ErrBadTransition)
	assert.Nil(t, loser.row)

	close(release)
	winner := <-results
	require.NoError(t, winner.err)
	assert.Equal(t, "applied", winner.row.Status)

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 1, executions, "the claim must keep the second apply out of Execute entirely")
}

// TestApply_ExecutingIsNotApplicable pins that a row stranded in `executing`
// by an interrupted apply is refused like any other non-applicable state —
// reclaiming it is the CLI's `--force` job, never an implicit retry.
func TestApply_ExecutingIsNotApplicable(t *testing.T) {
	database := openDB(t)
	var executed []Call
	reg := New(database)
	require.NoError(t, reg.Register(newEchoTool(t, false, &executed)))
	rc, err := reg.Propose(context.Background(), "echo", json.RawMessage(`{"text":"hi","reason":"r"}`), Binding{Surface: "main"})
	require.NoError(t, err)
	ok, err := database.TransitionAgentAction(rc.ActionID, []string{"pending"}, "executing", "", "")
	require.NoError(t, err)
	require.True(t, ok)

	_, err = reg.Apply(context.Background(), rc.ActionID)
	assert.ErrorIs(t, err, ErrBadTransition)
	assert.Empty(t, executed)
}

// TestApply_RowGoneOnReReadIsNotFound pins that Apply never returns
// (nil, nil): a row missing on read is reported as ErrNotFound. Production
// never deletes agent_actions rows; this only forces the state the guard
// defends against.
func TestApply_RowGoneOnReReadIsNotFound(t *testing.T) {
	database := openDB(t)
	var executed []Call
	reg := New(database)
	require.NoError(t, reg.Register(newEchoTool(t, false, &executed)))
	rc, err := reg.Propose(context.Background(), "echo", json.RawMessage(`{"text":"hi","reason":"r"}`), Binding{Surface: "main"})
	require.NoError(t, err)
	ok, err := database.TransitionAgentAction(rc.ActionID, []string{"pending"}, "approved", "", "")
	require.NoError(t, err)
	require.True(t, ok)

	_, err = database.Exec(`DELETE FROM agent_actions WHERE id = ?`, rc.ActionID)
	require.NoError(t, err)

	row, err := reg.Apply(context.Background(), rc.ActionID)
	assert.Nil(t, row)
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestAgent03_ExternalToolCannotBeExecuteTrust(t *testing.T) {
	database := openDB(t)
	var executed []Call
	reg := New(database)
	require.NoError(t, reg.Register(newEchoTool(t, true, &executed)))

	err := reg.SetTrust("echo", "main", TrustExecute)
	assert.ErrorIs(t, err, ErrExternalExecute)
	trust, _ := reg.Trust("echo", "main")
	assert.Equal(t, TrustAsk, trust)
	assert.ErrorIs(t, reg.SetTrust("nope", "main", TrustAsk), ErrUnknownTool)
}

// AGENT-03 is enforced on the read side too: db.SetToolTrust is exported and
// does not know about External, and a trust row keyed by tool NAME outlives a
// tool later being marked External — so Propose re-checks rather than trusting
// the persisted value.
func TestAgent03_ExternalToolNeverExecutesFromAPersistedTrustRow(t *testing.T) {
	database := openDB(t)
	var executed []Call
	reg := New(database)
	require.NoError(t, reg.Register(newEchoTool(t, true, &executed)))
	// Written behind the registry's back, exactly as a pre-External row would be.
	require.NoError(t, database.SetToolTrust("echo", "main", "execute"))

	rc, err := reg.Propose(context.Background(), "echo", json.RawMessage(`{"text":"hi","reason":"r"}`), Binding{Surface: "main"})
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status)
	assert.Empty(t, executed, "an external tool can never execute without an approval")
	row, err := database.GetAgentAction(rc.ActionID)
	require.NoError(t, err)
	assert.Equal(t, "pending", row.Status)
}

// AlwaysAsk is the AGENT-03 lock for a local tool: no execute trust, no
// inline apply from a persisted trust row, no direct-apply session.
func TestAgent03_AlwaysAskToolNeverExecutesWithoutApproval(t *testing.T) {
	database := openDB(t)
	var executed []Call
	reg := New(database)
	tool := newEchoTool(t, false, &executed)
	tool.AlwaysAsk = true
	require.NoError(t, reg.Register(tool))

	assert.ErrorIs(t, reg.SetTrust("echo", "main", TrustExecute), ErrAlwaysAsk)
	require.NoError(t, database.SetToolTrust("echo", "main", "execute"))
	rc, err := reg.Propose(context.Background(), "echo", json.RawMessage(`{"text":"hi","reason":"r"}`), Binding{Surface: "main"})
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status)

	_, err = reg.Propose(context.Background(), "echo", json.RawMessage(`{"text":"hi","reason":"r"}`),
		Binding{Surface: "main", DirectApply: true})
	var verr *ValidationError
	assert.ErrorAs(t, err, &verr)
	assert.Empty(t, executed)
}

// AGENT-01 (target 167, owner ask #109): execute trust is per (tool,
// surface). An execute granted on one surface never runs the same tool inline
// on another — the call there is recorded pending, nothing executes.
func TestAgent01_ExecuteTrustIsPerSurface(t *testing.T) {
	database := openDB(t)
	var executed []Call
	reg := New(database)
	tool := newEchoTool(t, false, &executed)
	tool.Surfaces = []string{"main", "reaction"}
	require.NoError(t, reg.Register(tool))
	require.NoError(t, reg.SetTrust("echo", "reaction", TrustExecute))
	args := json.RawMessage(`{"text":"hi","reason":"r"}`)

	rc, err := reg.Propose(context.Background(), "echo", args, Binding{Surface: "main"})
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status, "a reaction-surface execute does not cover the main chat")
	assert.Empty(t, executed)
	row, err := database.GetAgentAction(rc.ActionID)
	require.NoError(t, err)
	assert.Equal(t, "ask", row.TrustAtCreate)

	rc, err = reg.Propose(context.Background(), "echo", args, Binding{Surface: "reaction"})
	require.NoError(t, err)
	assert.Equal(t, "applied", rc.Status, "the surface the owner trusted runs inline")
	assert.Len(t, executed, 1)

	// SetTrust names a surface the tool is on; any other is refused.
	assert.ErrorIs(t, reg.SetTrust("echo", "target", TrustExecute), ErrSurfaceNotOffered)
	assert.ErrorIs(t, reg.SetTrust("echo", "", TrustExecute), ErrSurfaceNotOffered)
}

// AGENT-01 on the real tools: an execute granted on the reaction surface
// alone never covers the main chat — a (possibly prompt-injected) main-chat
// call of create_idea is recorded pending, never applied inline.
func TestAgent01_ExecuteTrustOnOneSurfaceDoesNotCoverAnother(t *testing.T) {
	database := openDB(t)
	reg := New(database)
	require.NoError(t, reg.Register(NewCreateIdea()))
	require.NoError(t, reg.Register(NewRemindMe()))
	for _, name := range []string{"create_idea", "remind_me"} {
		require.NoError(t, reg.SetTrust(name, "main", TrustAsk))
		require.NoError(t, reg.SetTrust(name, "reaction", TrustExecute))
		trust, err := reg.Trust(name, "reaction")
		require.NoError(t, err)
		assert.Equal(t, TrustExecute, trust, "%s: the reaction path executes", name)
		trust, err = reg.Trust(name, "main")
		require.NoError(t, err)
		assert.Equal(t, TrustAsk, trust, "%s: the main chat asks", name)
	}

	rc, err := reg.Propose(context.Background(), "create_idea",
		json.RawMessage(`{"essence":"an idea","reason":"r"}`), Binding{Surface: "main"})
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status)
	ideas, err := database.ListIdeas(db.IdeaFilter{})
	require.NoError(t, err)
	assert.Empty(t, ideas, "nothing executed on propose")
}

// The workbench surface is no trust place (target 167): its write tools apply
// under DirectApply and never read trust (DEV-06), so SetTrust refuses it and
// TrustSurfaces leaves it out.
func TestSetTrust_RefusesTheWorkbenchSurface(t *testing.T) {
	database := openDB(t)
	var executed []Call
	reg := New(database)
	tool := newEchoTool(t, false, &executed)
	tool.Surfaces = []string{"main", WorkbenchSurface}
	require.NoError(t, reg.Register(tool))

	err := reg.SetTrust("echo", WorkbenchSurface, TrustExecute)
	require.ErrorIs(t, err, ErrSurfaceNotOffered)
	assert.Contains(t, err.Error(), "workbench tools always apply in their own workbench")
	assert.Equal(t, []string{"main"}, TrustSurfaces(tool))
	tool.Surfaces = []string{WorkbenchSurface}
	assert.Empty(t, TrustSurfaces(tool))
}

// Trust is a write-tool setting: a read tool never proposes, so SetTrust
// refuses one, and TrustSurfaces offers it no surface — on every surface, the
// automation surface included. Since Automations P2 the automation surface is
// a trust place for a write tool on it (spec 2026-10-14-automations-design
// §6.2 step 4; TestSetTrust_AutomationSurface below).
func TestSetTrust_RefusesReadToolsAndAcceptsAutomation(t *testing.T) {
	database := openDB(t)
	var executed, peeked []Call
	reg := New(database)
	write := newEchoTool(t, false, &executed)
	write.Surfaces = []string{"main", AutomationSurface}
	read := newPeekTool(t, &peeked)
	read.Surfaces = []string{"main", AutomationSurface}
	require.NoError(t, reg.Register(write))
	require.NoError(t, reg.Register(read))

	for _, s := range []string{"main", AutomationSurface} {
		err := reg.SetTrust("peek", s, TrustAsk)
		require.ErrorIs(t, err, ErrNotWritable, s)
		assert.Contains(t, err.Error(), "trust applies only to write tools")
	}
	assert.Empty(t, TrustSurfaces(read), "a read tool has no trust surface")
	assert.Equal(t, []string{"main", AutomationSurface}, TrustSurfaces(write), "the automation surface is a trust place since P2")
	write.Surfaces = []string{"main"}
	err := reg.SetTrust("echo", AutomationSurface, TrustAsk)
	require.ErrorIs(t, err, ErrSurfaceNotOffered, "a write tool not on the automation surface takes no trust there")

	var rows int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM tool_trust WHERE tool IN ('echo', 'peek')`).Scan(&rows))
	assert.Zero(t, rows, "a refused SetTrust writes no tool_trust row")
	assert.Empty(t, executed)
	assert.Empty(t, peeked)
}

// The automation surface on the real tools (Automations P2, spec 2026-10-14
// §6.1/§6.2 step 4): a local write tool offered to automations takes execute
// there, an External one stays refused, and a tool never offered to
// automations takes no trust there at all.
func TestSetTrust_AutomationSurface(t *testing.T) {
	database := openDB(t)
	reg := New(database)
	require.NoError(t, reg.Register(NewCreateIdea()))
	require.NoError(t, reg.Register(NewSendSlackMessage(nil)))
	require.NoError(t, reg.Register(NewConnectJiraBoard(nil)))

	require.NoError(t, reg.SetTrust("create_idea", "main", TrustAsk))
	require.NoError(t, reg.SetTrust("create_idea", AutomationSurface, TrustExecute))
	got, err := reg.Trust("create_idea", AutomationSurface)
	require.NoError(t, err)
	assert.Equal(t, TrustExecute, got)
	main, err := reg.Trust("create_idea", "main")
	require.NoError(t, err)
	assert.Equal(t, TrustAsk, main, "an execute on the automation surface never covers the main chat")

	require.ErrorIs(t, reg.SetTrust("send_slack_message", AutomationSurface, TrustExecute), ErrExternalExecute)
	require.ErrorIs(t, reg.SetTrust("connect_jira_board", AutomationSurface, TrustAsk), ErrSurfaceNotOffered)

	var rows int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM tool_trust
		WHERE tool IN ('send_slack_message', 'connect_jira_board')`).Scan(&rows))
	assert.Zero(t, rows, "a refused SetTrust writes no tool_trust row")
}

func TestPropose_ExecuteTrustAppliesInline(t *testing.T) {
	database := openDB(t)
	var executed []Call
	reg := New(database)
	require.NoError(t, reg.Register(newEchoTool(t, false, &executed)))
	require.NoError(t, reg.SetTrust("echo", "main", TrustExecute))

	rc, err := reg.Propose(context.Background(), "echo", json.RawMessage(`{"text":"hi","reason":"r"}`), Binding{Surface: "main"})
	require.NoError(t, err)
	assert.Equal(t, "applied", rc.Status)
	assert.Len(t, executed, 1)
	row, _ := database.GetAgentAction(rc.ActionID)
	assert.Equal(t, "execute", row.TrustAtCreate)
	assert.NotEmpty(t, row.DecidedAt)
}

// TestPropose_ExecuteTrustSurfacesRowWhenApplyErrors pins the fix for the
// execute-trust path returning a bare Receipt{} when Apply itself errors
// after the row was already inserted: the model must still learn the action
// id (and the row's own terminal status/error) instead of being told nothing
// was recorded, which risks a duplicate re-propose. Racing the row out of
// `executing` from inside Execute forces Apply's own finishTransition CAS to
// fail — a real (if rare) way for Apply to return an error while the row
// still exists.
func TestPropose_ExecuteTrustSurfacesRowWhenApplyErrors(t *testing.T) {
	database := openDB(t)
	reg := New(database)
	schema, err := jsonschema.For[echoArgs](nil)
	require.NoError(t, err)
	require.NoError(t, reg.Register(&Tool{
		Name: "stolen", Description: "x", InputSchema: schema, Access: AccessWrite, Surfaces: []string{"main"},
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute: func(_ context.Context, _ *db.DB, call Call) (any, error) {
			// Simulate another process finishing the row out from under this
			// Apply before its own finishTransition runs: Apply's claim left
			// it `executing`, so this direct write is what a concurrent actor
			// would have to do to race it away.
			ok, terr := database.TransitionAgentAction(call.ActionID, []string{"executing"}, "failed", "", "boom")
			require.NoError(t, terr)
			require.True(t, ok)
			return nil, errors.New("boom")
		},
	}))
	require.NoError(t, reg.SetTrust("stolen", "main", TrustExecute))

	rc, err := reg.Propose(context.Background(), "stolen", json.RawMessage(`{"text":"hi","reason":"r"}`), Binding{Surface: "main"})
	require.NoError(t, err, "the model must not be told a proposal failed to record when the row exists")
	assert.NotZero(t, rc.ActionID, "the model must learn the action id even when execution failed")
	assert.Equal(t, "failed", rc.Status)
	assert.Equal(t, "boom", rc.Error)
}

// TestReceiptFor_NonTerminalStatusIsHonest pins the fix for receiptFor
// mislabeling a row that is still in flight (or merely decided but not yet
// executed) as "failed": a model reading such a receipt — reached only via
// Propose's execute-trust fallback when Apply itself errored after the row
// was raced into one of these statuses — must be told the row's actual
// status, not a fabricated failure with an empty reason.
func TestReceiptFor_NonTerminalStatusIsHonest(t *testing.T) {
	for _, status := range []string{"executing", "approved", "pending"} {
		row := &db.AgentAction{ID: 7, Tool: "echo", Status: status, Error: "leftover"}
		rc := receiptFor(row)
		assert.Equal(t, status, rc.Status)
		assert.Equal(t, fmt.Sprintf("Action #7 is %s.", status), rc.Message)
		assert.Empty(t, rc.Error, "a non-terminal status is not a failure; the receipt must not claim one")
	}
}

// TestReceiptFor_FailedStatusStillReportsError guards that the honesty fix
// above did not touch the genuinely-terminal "failed" wording.
func TestReceiptFor_FailedStatusStillReportsError(t *testing.T) {
	row := &db.AgentAction{ID: 9, Tool: "echo", Status: "failed", Error: "boom"}
	rc := receiptFor(row)
	assert.Equal(t, "Action #9 failed (echo): boom", rc.Message)
	assert.Equal(t, "boom", rc.Error)
}

func TestList_FiltersBySurface(t *testing.T) {
	reg := New(openDB(t))
	var executed []Call
	require.NoError(t, reg.Register(newEchoTool(t, false, &executed)))
	assert.Len(t, reg.List("main"), 1)
	assert.Empty(t, reg.List("target"))
	assert.Error(t, reg.Register(newEchoTool(t, false, &executed)), "duplicate name")
}

// A surface-less tool is visible on every surface, the workbench included.
func TestList_SurfaceLessToolVisibleEverywhere(t *testing.T) {
	reg := New(openDB(t))
	schema, err := jsonschema.For[echoArgs](nil)
	require.NoError(t, err)
	exec := func(context.Context, *db.DB, Call) (any, error) { return "ok", nil }
	require.NoError(t, reg.Register(&Tool{Name: "anywhere", Description: "x", InputSchema: schema,
		Access: AccessRead, Execute: exec}))
	for _, surface := range []string{"main", WorkbenchSurface} {
		require.Len(t, reg.List(surface), 1, surface)
		assert.Equal(t, "anywhere", reg.List(surface)[0].Name, surface)
	}
}

func TestAll_ReturnsEveryToolInRegistrationOrder(t *testing.T) {
	reg := New(openDB(t))
	var executed []Call
	echo := newEchoTool(t, false, &executed)
	schema, err := jsonschema.For[echoArgs](nil)
	require.NoError(t, err)
	other := &Tool{
		Name: "other", Description: "x", InputSchema: schema, Access: AccessWrite,
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute:  func(context.Context, *db.DB, Call) (any, error) { return nil, nil },
	}
	require.NoError(t, reg.Register(echo))
	require.NoError(t, reg.Register(other))

	all := reg.All()
	require.Len(t, all, 2)
	assert.Equal(t, "echo", all[0].Name)
	assert.Equal(t, "other", all[1].Name)
}

// A warm chat session spans many turns: the proposal must carry the turn that
// is running at propose time, read through TurnIDFunc, not the launch value.
func TestPropose_TurnIDFuncWinsOverStaticTurn(t *testing.T) {
	database := openDB(t)
	var executed []Call
	reg := New(database)
	require.NoError(t, reg.Register(newEchoTool(t, false, &executed)))

	current := "turn-live"
	rc, err := reg.Propose(context.Background(), "echo",
		json.RawMessage(`{"text":"hi","reason":"because"}`),
		Binding{Surface: "main", ConversationID: 4, TurnID: "turn-at-launch", TurnIDFunc: func() string { return current }})
	require.NoError(t, err)

	row, err := database.GetAgentAction(rc.ActionID)
	require.NoError(t, err)
	assert.Equal(t, "turn-live", row.TurnID)
}

// TestPropose_RefusesToolNotOnTheCallingSurface: Get is surface-blind, so a
// caller dispatching by name (a reaction mapping, a model naming a tool it was
// never offered) must be refused at Propose — no row, no Execute — on every
// binding, not only under DirectApply.
func TestPropose_RefusesToolNotOnTheCallingSurface(t *testing.T) {
	database := openDB(t)
	var executed []Call
	reg := New(database)
	require.NoError(t, reg.Register(newEchoTool(t, false, &executed)))
	require.NoError(t, reg.SetTrust("echo", "main", TrustExecute))

	for _, surface := range []string{"reaction", "target", ""} {
		_, err := reg.Propose(context.Background(), "echo", json.RawMessage(`{"text":"hi","reason":"r"}`),
			Binding{Surface: surface})
		var verr *ValidationError
		require.ErrorAs(t, err, &verr, "surface %q", surface)
		assert.Contains(t, verr.Msg, "is not available on the")
	}
	rows, err := database.ListAgentActions(db.AgentActionFilter{})
	require.NoError(t, err)
	assert.Empty(t, rows)
	assert.Empty(t, executed)

	// A surface-less tool stays visible everywhere.
	loose := newLooseTool(t)
	require.NoError(t, reg.Register(loose))
	_, err = reg.Propose(context.Background(), "loose", json.RawMessage(`{"text":"hi","reason":"r"}`),
		Binding{Surface: "reaction"})
	require.NoError(t, err)
}

// TestApproveSeen_ArgsChangedIsBothErrors: an approve of args the owner was
// not shown is ErrArgsChanged (inbox.act answers args_changed) and still
// ErrBadTransition for the older callers — the pinned digest that no longer
// matches, and the rewrite that lands between the approve's read and its
// update.
func TestApproveSeen_ArgsChangedIsBothErrors(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)
	var executed []Call
	reg := New(d)
	tool := editableEchoTool(t, &executed)
	rewrite := ""
	inner := tool.Ready
	tool.Ready = func(args json.RawMessage) error {
		if rewrite != "" {
			_, err := d.Exec(`UPDATE agent_actions SET args_json = ? WHERE tool = 'echo' AND status = 'pending'`, rewrite)
			require.NoError(t, err)
		}
		return inner(args)
	}
	require.NoError(t, reg.Register(tool))
	shown := `{"text":"shown","reason":"r"}`
	id := proposeEcho(t, reg, shown)
	_, err := d.Exec(`UPDATE agent_actions SET args_json = '{"text":"swapped","reason":"r"}' WHERE id = ?`, id)
	require.NoError(t, err)

	_, err = reg.ApproveSeen(ctx, id, nil, ArgsSHA256(shown))
	require.ErrorIs(t, err, ErrArgsChanged)
	require.ErrorIs(t, err, ErrBadTransition)

	rewrite = `{"text":"late","reason":"r"}`
	_, err = reg.ApproveSeen(ctx, id, nil, "")
	require.ErrorIs(t, err, ErrArgsChanged)
	require.ErrorIs(t, err, ErrBadTransition)
	row, err := d.GetAgentAction(id)
	require.NoError(t, err)
	assert.Equal(t, "pending", row.Status)
}

type orchArgs struct {
	WorkbenchID int64  `json:"workbench_id,omitempty"`
	Text        string `json:"text"`
	Reason      string `json:"reason,omitempty"`
}

// TestTools_AskFirstHoldsATrustedWrite: a tool's AskFirst answering true, or
// failing, records the call pending although its trust is execute, and
// nothing runs; false runs it at once. NormalizeBound's args, read with the
// binding, are what is stored and asked about.
func TestTools_AskFirstHoldsATrustedWrite(t *testing.T) {
	d := openDB(t)
	wb := seedWorkbench(t, d, "acme-web")
	target := seedTargetOn(t, d, wb)
	schema, err := jsonschema.For[orchArgs](nil)
	require.NoError(t, err)
	reg := New(d)
	var ran []Binding
	require.NoError(t, reg.Register(&Tool{Name: "stop_session", Description: "x", InputSchema: schema,
		Access: AccessWrite, Surfaces: []string{SurfaceWatchman},
		Execute:  func(_ context.Context, _ *db.DB, c Call) (any, error) { ran = append(ran, c.Binding); return "ok", nil },
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil }}))
	tl, ok := reg.Get("stop_session")
	require.True(t, ok)
	var answer bool
	var askErr error
	var seen []string
	tl.NormalizeBound = func(_ context.Context, _ *db.DB, raw json.RawMessage, b Binding) (json.RawMessage, error) {
		var a orchArgs
		require.NoError(t, json.Unmarshal(raw, &a))
		a.Text = "pinned in " + strconv.FormatInt(b.WorkbenchID, 10)
		return json.Marshal(a)
	}
	tl.AskFirst = func(_ context.Context, _ *db.DB, raw json.RawMessage, _ Binding) (bool, error) {
		seen = append(seen, string(raw))
		return answer, askErr
	}
	b := goalBinding(d, target, wb)
	b.TurnGate = func(string, json.RawMessage) error { return nil }
	ctx := context.Background()
	args := json.RawMessage(`{"text":"x","reason":"r"}`)
	pinned := `{"text":"pinned in ` + strconv.FormatInt(wb, 10) + `","reason":"r"}`

	answer = true
	rc, err := reg.Propose(ctx, "stop_session", args, b)
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status)
	row, err := d.GetAgentAction(rc.ActionID)
	require.NoError(t, err)
	assert.JSONEq(t, pinned, row.ArgsJSON, "the bound normalize's args are stored")

	answer, askErr = false, errors.New("cannot read")
	rc, err = reg.Propose(ctx, "stop_session", args, b)
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status, "an error asks too")
	assert.Empty(t, ran)

	askErr = nil
	rc, err = reg.Propose(ctx, "stop_session", args, b)
	require.NoError(t, err)
	assert.Equal(t, "applied", rc.Status)
	assert.Len(t, ran, 1)
	require.Len(t, seen, 3)
	assert.JSONEq(t, pinned, seen[0], "AskFirst sees the normalized args")
}
