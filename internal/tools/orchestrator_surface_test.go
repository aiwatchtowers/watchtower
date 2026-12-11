package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

type orchArgs struct {
	WorkbenchID int64  `json:"workbench_id,omitempty"`
	Text        string `json:"text"`
	Reason      string `json:"reason,omitempty"`
}

// orchestratorRegistry holds one read (list_targets, taking workbench_id) and
// one write (stop_session) of the orchestrator row, recording each Execute's
// binding.
func orchestratorRegistry(t *testing.T, d *db.DB) (*Registry, *[]Binding) {
	t.Helper()
	schema, err := jsonschema.For[orchArgs](nil)
	require.NoError(t, err)
	// On the other chat surfaces list_targets' chat schema requires the
	// workbench (chatSchemaOf); the orchestrator's must not show it at all.
	chat := *schema
	chat.Required = append([]string{workbenchIDArg}, schema.Required...)
	reg := New(d)
	var ran []Binding
	exec := func(_ context.Context, _ *db.DB, c Call) (any, error) { ran = append(ran, c.Binding); return "ok", nil }
	require.NoError(t, reg.Register(&Tool{Name: "list_targets", Description: "x", InputSchema: schema,
		Access: AccessRead, AcceptsWorkbenchArg: true, Execute: exec, chatSchema: &chat}))
	require.NoError(t, reg.Register(&Tool{Name: "stop_session", Description: "x", InputSchema: schema,
		Access: AccessWrite, Execute: exec,
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil }}))
	return reg, &ran
}

// TestOrchestratorTools_NoWorkbenchArgument: on the orchestrator surface no
// tool offers workbench_id, a call naming one — even its own — is refused,
// and every call runs on the conversation's workbench (bound, not zeroed).
func TestOrchestratorTools_NoWorkbenchArgument(t *testing.T) {
	d := openDB(t)
	wb := seedWorkbench(t, d, "acme-web")
	other := seedWorkbench(t, d, "acme-api")
	reg, ran := orchestratorRegistry(t, d)
	b := Binding{Surface: SurfaceOrchestrator, ConversationID: 1, ContextType: db.OrchestratorContextType,
		ContextID: strconv.FormatInt(wb, 10), WorkbenchID: wb}

	listed, err := reg.ListFor(b)
	require.NoError(t, err)
	require.Len(t, listed, 2)
	for _, tl := range listed {
		assert.NotContains(t, tl.InputSchema.Properties, workbenchIDArg, tl.Name)
		assert.NotContains(t, tl.InputSchema.Required, workbenchIDArg, tl.Name)
	}
	orig, _ := reg.Get("list_targets")
	assert.Contains(t, orig.InputSchema.Properties, workbenchIDArg, "the registered schema is untouched")

	ctx := context.Background()
	for _, id := range []int64{wb, other} {
		args := json.RawMessage(`{"text":"x","workbench_id":` + strconv.FormatInt(id, 10) + `}`)
		_, err := reg.CallRead(ctx, "list_targets", args, b)
		var verr *ValidationError
		require.ErrorAs(t, err, &verr)
		assert.Contains(t, verr.Msg, "leave workbench_id out")
		_, err = reg.Propose(ctx, "stop_session", json.RawMessage(`{"text":"x","reason":"r","workbench_id":`+strconv.FormatInt(id, 10)+`}`), b)
		require.ErrorAs(t, err, &verr)
	}
	assert.Empty(t, *ran)

	_, err = reg.CallRead(ctx, "list_targets", json.RawMessage(`{"text":"x"}`), b)
	require.NoError(t, err)
	require.Len(t, *ran, 1)
	assert.Equal(t, wb, (*ran)[0].WorkbenchID, "a read runs bound to the chat's workbench")

	_, err = reg.Propose(ctx, "stop_session", json.RawMessage(`{"text":"x","reason":"r"}`), b)
	require.ErrorContains(t, err, "only reads", "no TurnGate, no write")
	b.TurnGate = func(string, json.RawMessage) error { return nil }
	row, err := reg.Propose(ctx, "stop_session", json.RawMessage(`{"text":"x","reason":"r"}`), b)
	require.NoError(t, err)
	got, err := d.GetAgentAction(row.ActionID)
	require.NoError(t, err)
	assert.NotContains(t, got.ArgsJSON, workbenchIDArg, "no workbench pinned into the row's args")
	assert.Equal(t, wb, bindingOf(got).WorkbenchID, "a later Apply rebinds the row to its workbench")

	require.NoError(t, d.DeleteWorkbench(wb))
	_, err = reg.CallRead(ctx, "list_targets", json.RawMessage(`{"text":"x"}`), b)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no longer exists")
	_, err = reg.CallRead(ctx, "list_targets", json.RawMessage(`{"text":"x"}`), Binding{Surface: SurfaceOrchestrator, ConversationID: 1})
	require.Error(t, err, "an unbound orchestrator call is refused")
}

// TestOrchestratorTools_TurnGateRefusesWrites: Binding.TurnGate refuses a
// write before a row is written; reads never ask it.
func TestOrchestratorTools_TurnGateRefusesWrites(t *testing.T) {
	d := openDB(t)
	wb := seedWorkbench(t, d, "acme-web")
	reg, ran := orchestratorRegistry(t, d)
	var asked []string
	b := Binding{Surface: SurfaceOrchestrator, ConversationID: 1, ContextType: db.OrchestratorContextType,
		ContextID: strconv.FormatInt(wb, 10), WorkbenchID: wb,
		TurnGate: func(tool string, _ json.RawMessage) error {
			asked = append(asked, tool)
			return errors.New("This phone is not allowed to do that")
		}}
	ctx := context.Background()
	_, err := reg.CallRead(ctx, "list_targets", json.RawMessage(`{"text":"x"}`), b)
	require.NoError(t, err)
	_, err = reg.Propose(ctx, "stop_session", json.RawMessage(`{"text":"x","reason":"r"}`), b)
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Equal(t, "This phone is not allowed to do that", verr.Msg)
	assert.Equal(t, []string{"stop_session"}, asked)
	assert.Len(t, *ran, 1)
	pending, err := d.ListAgentActions(db.AgentActionFilter{})
	require.NoError(t, err)
	assert.Empty(t, pending, "a refused write writes no row")
}
