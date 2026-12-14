package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// seedTargetOn is a target on workbench wb (0 = none).
func seedTargetOn(t *testing.T, d *db.DB, wb int64) int64 {
	t.Helper()
	id, err := d.CreateTarget(db.Target{Text: "Ship the search", Level: "day", PeriodStart: "2026-12-10", PeriodEnd: "2026-12-10",
		Status: "todo", Priority: "medium", Ownership: "mine", SourceType: "manual",
		WorkbenchID: sql.NullInt64{Int64: wb, Valid: wb != 0}})
	require.NoError(t, err)
	return id
}

// goalBinding is a goal chat's binding of target as cmd builds it, its
// workbench read through the target with the compose's hint.
func goalBinding(d *db.DB, target, hint int64) Binding {
	id := strconv.FormatInt(target, 10)
	return Binding{Surface: SurfaceWatchman, ConversationID: 1, ContextType: db.WatchmanGoalContextType, ContextID: id,
		WorkbenchIDFunc: func() (int64, error) {
			return ResolveChatWorkbench(context.Background(), d, db.WatchmanGoalContextType, id, hint)
		}}
}

// TestBinding_WatchmanGoalCarriesWorkbenchAndGoal: a goal chat's binding
// carries its target's workbench and the target (GoalTargetID) to every
// call; a deleted target leaves it no workbench; a target moved since the
// compose leaves that turn none (never rebound), and the next turn, composed
// with the new workbench, follows it; a stored row's binding is rebuilt with
// both.
func TestBinding_WatchmanGoalCarriesWorkbenchAndGoal(t *testing.T) {
	d := openDB(t)
	wb := seedWorkbench(t, d, "acme-web")
	moved := seedWorkbench(t, d, "acme-api")
	target := seedTargetOn(t, d, wb)

	schema, err := jsonschema.For[orchArgs](nil)
	require.NoError(t, err)
	reg := New(d)
	var ran []Binding
	require.NoError(t, reg.Register(&Tool{Name: "goal_read", Description: "x", InputSchema: schema, Access: AccessRead,
		Surfaces: []string{SurfaceWatchman},
		Execute:  func(_ context.Context, _ *db.DB, c Call) (any, error) { ran = append(ran, c.Binding); return "ok", nil }}))
	t.Cleanup(SetNarrowSurfaceForTest(SurfaceWatchman, "goal_read"))
	ctx := context.Background()
	call := func(b Binding) Binding {
		t.Helper()
		ran = nil
		_, err := reg.CallRead(ctx, "goal_read", json.RawMessage(`{"text":"x"}`), b)
		require.NoError(t, err)
		require.Len(t, ran, 1)
		return ran[0]
	}

	got := call(goalBinding(d, target, wb))
	assert.Equal(t, wb, got.WorkbenchID, "the target's workbench, kept for a tool that takes no workbench_id")
	assert.Equal(t, target, got.GoalTargetID)

	live, err := goalBinding(d, target, 0).live()
	require.NoError(t, err)
	assert.Equal(t, wb, live.WorkbenchID, "no hint: the target's workbench now")
	plain, err := Binding{Surface: SurfaceOrchestrator, ContextType: db.OrchestratorContextType, ContextID: "7"}.live()
	require.NoError(t, err)
	assert.Zero(t, plain.GoalTargetID, "0 on every other binding")

	row := &db.AgentAction{Surface: SurfaceWatchman, ConversationID: 1, ContextType: db.WatchmanGoalContextType,
		ContextID: strconv.FormatInt(target, 10), TurnID: "t1"}
	rebuilt, err := bindingOf(d, row).live()
	require.NoError(t, err)
	assert.Equal(t, wb, rebuilt.WorkbenchID, "a stored row reads its workbench through its target")
	assert.Equal(t, target, rebuilt.GoalTargetID)

	_, err = d.Exec(`UPDATE targets SET project_id = ? WHERE id = ?`, moved, target)
	require.NoError(t, err)
	stale := call(goalBinding(d, target, wb))
	assert.Zero(t, stale.WorkbenchID, "moved after the compose: this turn has no project, never the new workbench")
	next := call(goalBinding(d, target, moved))
	assert.Equal(t, moved, next.WorkbenchID, "the next turn follows the target")

	require.NoError(t, d.DeleteTarget(int(target)))
	gone := call(goalBinding(d, target, moved))
	assert.Zero(t, gone.WorkbenchID, "a deleted target leaves the chat no project")
	rebuilt, err = bindingOf(d, row).live()
	require.NoError(t, err)
	assert.Zero(t, rebuilt.WorkbenchID)
}

// TestPropose_WatchmanWithoutGateOnlyReads: a goal-chat binding with no
// TurnGate (its turn's origin never read) refuses every write, the three
// watchman_* tools included since ask #2543, as the console refuses all of
// them; with a gate, the gate decides.
func TestPropose_WatchmanWithoutGateOnlyReads(t *testing.T) {
	d := openDB(t)
	target := seedTargetOn(t, d, seedWorkbench(t, d, "acme-web"))
	schema, err := jsonschema.For[orchArgs](nil)
	require.NoError(t, err)
	reg := New(d)
	for _, name := range []string{"watchman_goal_set", "goal_write"} {
		require.NoError(t, reg.Register(&Tool{Name: name, Description: "x", InputSchema: schema, Access: AccessWrite,
			Surfaces: []string{SurfaceWatchman},
			Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
			Execute:  func(context.Context, *db.DB, Call) (any, error) { return "ok", nil }}))
	}
	t.Cleanup(SetNarrowSurfaceForTest(SurfaceWatchman, "watchman_goal_set", "goal_write"))
	ctx := context.Background()
	args := json.RawMessage(`{"text":"x","reason":"asked"}`)

	b := goalBinding(d, target, 0)
	for _, name := range []string{"goal_write", "watchman_goal_set"} {
		_, err = reg.Propose(ctx, name, args, b)
		require.ErrorContains(t, err, "origin is unknown, so it only reads", name)
	}
	var rows int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&rows))
	assert.Zero(t, rows, "a refused write files nothing")

	b.TurnGate = func(string, json.RawMessage) error { return nil }
	for _, name := range []string{"goal_write", "watchman_goal_set"} {
		_, err = reg.Propose(ctx, name, args, b)
		require.NoError(t, err, "a gate that allows lets %s through", name)
	}
}
