package tools

import (
	"context"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// Spec 2026-10-02 §5.2: the five renamed tools map back from their old
// names, and every one of them belongs to WorkbenchTools — DEV-06 (fifteen,
// plus get_review since 2026-10-16: sixteen, plus annotate_changes and
// reply_review_comment: eighteen, plus get_spec_review since 2026-10-26:
// nineteen, plus set_session_target since 2026-10-31: twenty, plus
// answer_review_question since 2026-11-08: twenty-one, plus send_to_session since
// 2026-11-18: twenty-two, plus start_session and list_sessions since
// 2026-11-18: twenty-four, plus suggest_workbench_folder since 2026-11-18:
// twenty-five, plus record_decision since 2026-12-04: twenty-six, plus
// set_cache_folder since 2026-12-14: twenty-seven, plus the agent bus's
// claim, post_to_channel and read_channel (2026-12-13): thirty, plus
// workbench_guide since #3123: thirty-one). The old names are only
// resolved, never registered or served.
func TestCanonicalToolName_MapsTheRenamedWorkbenchTools(t *testing.T) {
	var names []string
	for _, tool := range WorkbenchTools(WorkbenchDeps{}) {
		names = append(names, tool.Name)
	}
	require.Len(t, names, 31)
	require.Len(t, preRenameWorkbenchToolNames, 5)
	for oldName, newName := range preRenameWorkbenchToolNames {
		assert.Contains(t, names, newName)
		assert.NotContains(t, names, oldName, "an old name is never registered as a tool of its own")
		assert.Equal(t, newName, CanonicalToolName(oldName))
		assert.Equal(t, newName, CanonicalToolName(newName))
	}
	assert.Equal(t, "create_targets", CanonicalToolName("create_targets"))
}

func TestRegistryGet_ResolvesBothSpellings(t *testing.T) {
	reg := workbenchRegistry(t, openDB(t))
	for oldName, newName := range preRenameWorkbenchToolNames {
		byOld, ok := reg.Get(oldName)
		require.True(t, ok, oldName)
		byNew, ok := reg.Get(newName)
		require.True(t, ok, newName)
		assert.Same(t, byNew, byOld)
		assert.Equal(t, newName, byOld.Name)
	}
	_, ok := reg.Get("project_targets")
	assert.False(t, ok, "only the five renamed tools have an alias")
}

// A row recorded before the rename carries the old tool name; Apply (a
// retried `actions apply`) still finds its tool.
func TestLegacyName_RowStoredUnderAnOldNameStillApplies(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	id, err := fx.d.InsertAgentAction(db.AgentAction{
		Tool: "update_project", ArgsJSON: `{"description":"From before the rename.","reason":"r"}`, Reason: "r",
		Surface: WorkbenchSurface, ContextType: WorkbenchContextType, ContextID: strconv.FormatInt(fx.a, 10),
		Status: "approved", TrustAtCreate: "execute",
	})
	require.NoError(t, err)

	row, err := reg.Apply(context.Background(), id)
	require.NoError(t, err)
	assert.Equal(t, "applied", row.Status, row.Error)
	p, err := fx.d.GetWorkbench(fx.a)
	require.NoError(t, err)
	assert.Equal(t, "From before the rename.", p.Description)
}
