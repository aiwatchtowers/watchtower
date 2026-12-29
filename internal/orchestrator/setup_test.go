package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

func noLog(string, ...any) {}

func TestOrchestratorSetup_AllFieldsPresent(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	rec, err := Setup(context.Background(), d, wb, noLog)
	require.NoError(t, err)
	raw, err := json.Marshal(rec)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "null")

	var got map[string]any
	require.NoError(t, json.Unmarshal(raw, &got))
	assert.EqualValues(t, wb, got["workbench_id"])
	for key, want := range map[string]any{"instructions": "", "procedure": "", "columns": []any{}, "goal": ""} {
		assert.Equal(t, want, got[key], key)
	}
	wm, ok := got["watchman"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{
		"auto_merge":        map[string]any{"value": "all", "source": "default"},
		"review_design":     map[string]any{"value": "watchman", "source": "default"},
		"review_spec":       map[string]any{"value": "watchman", "source": "default"},
		"review_plan":       map[string]any{"value": "watchman", "source": "default"},
		"checkin_every":     map[string]any{"value": "30m", "source": "default"},
		"parallel_sessions": map[string]any{"value": "3", "source": "default"},
	}, wm["settings"])
	assert.Equal(t, map[string]any{"design": "me", "spec": "me", "plan": "me",
		"hint": "All three are yours until you change them."}, wm["review_pre_fill"])
	assert.Equal(t, "", wm["last_saved"])
	assert.Equal(t, false, wm["armed"])
	assert.Equal(t, "umbrella", wm["pre_fill"])
	assert.Equal(t, "Skip it and the first hand-over asks. Anything else — tell it in the chat below.", wm["pre_fill_hint"])
	assert.Equal(t, []any{}, wm["limits"])
	assert.Equal(t, "Not learning on this project yet", wm["learning_line"])
	assert.Len(t, wm, 8, "no field beyond the spec's")
}

func TestOrchestratorSetup_Filled(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	require.NoError(t, d.SetWorkbenchInstruction(wb, db.InstructionSession, "Run the tests"))
	require.NoError(t, d.SetWorkbenchInstruction(wb, db.InstructionProcedure, "Spec, plan, code"))
	require.NoError(t, d.SetWatchmanInstruction("workbench", wb, "Ship billing"))
	_, err := d.ReplaceBoardColumns(wb, db.BoardColumns{Columns: []db.BoardColumn{
		{Status: "todo", Title: "Backlog", Description: "not started"}}, Hidden: []string{}})
	require.NoError(t, err)
	_, _, err = d.AddWatchmanExtraLimit("command", "git push --force", "cli")
	require.NoError(t, err)

	rec, err := Setup(context.Background(), d, wb, noLog)
	require.NoError(t, err)
	assert.Equal(t, "Run the tests", rec.Instructions)
	assert.Equal(t, "Spec, plan, code", rec.Procedure)
	assert.Equal(t, "Ship billing", rec.Goal)
	require.Len(t, rec.Columns, 1)
	assert.Equal(t, SetupColumn{ID: rec.Columns[0].ID, Title: "Backlog", Status: "todo", Description: "not started"}, rec.Columns[0])
	assert.NotZero(t, rec.Columns[0].ID)
	require.Len(t, rec.Watchman.Limits, 1)
	assert.Equal(t, "command", rec.Watchman.Limits[0].Kind)
	assert.Equal(t, "git push --force", rec.Watchman.Limits[0].Pattern)
}

func TestOrchestratorSetup_LearningLineErrorKeepsTheRest(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	require.NoError(t, d.SetWatchmanInstruction("workbench", wb, "Ship billing"))
	exec(t, d, `DROP TABLE watchman_workbenches`)
	var logged []string
	rec, err := Setup(context.Background(), d, wb, func(format string, args ...any) {
		logged = append(logged, fmt.Sprintf(format, args...))
	})
	require.NoError(t, err)
	assert.Equal(t, "", rec.Watchman.LearningLine)
	assert.Equal(t, "Ship billing", rec.Goal)
	require.Len(t, logged, 1)
	assert.Contains(t, logged[0], "learning line")
}

func TestOrchestratorSetup_UnknownWorkbench(t *testing.T) {
	d := db.OpenTestDB(t)
	_, err := Setup(context.Background(), d, 42, noLog)
	require.ErrorIs(t, err, db.ErrWorkbenchNotFound)
}
