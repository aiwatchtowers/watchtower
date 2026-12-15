package tools

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/workbenchguide"
)

// runGuide calls workbench_guide with args and a nil database: the tool
// reads only the embedded texts.
func runGuide(t *testing.T, args string) any {
	t.Helper()
	out, err := NewWorkbenchGuide().Execute(context.Background(), nil, Call{Args: json.RawMessage(args)})
	require.NoError(t, err)
	return out
}

func guideEntries() []guideEntryView {
	var want []guideEntryView
	for _, tp := range workbenchguide.Topics() {
		want = append(want, guideEntryView{Topic: tp.Name, When: tp.When})
	}
	return want
}

func TestWorkbenchGuide_ReturnsTopicText(t *testing.T) {
	for _, tp := range workbenchguide.Topics() {
		assert.Equal(t, guideTopicView{Topic: tp.Name, Text: tp.Text}, runGuide(t, `{"topic":"`+tp.Name+`"}`), tp.Name)
	}
}

func TestWorkbenchGuide_UnknownTopicListsTopics(t *testing.T) {
	got, ok := runGuide(t, `{"topic":"nope"}`).(guideListView)
	require.True(t, ok, "an unknown topic is not an error")
	assert.Equal(t, guideEntries(), got.Topics)
	assert.Contains(t, got.Note, `"nope"`, "the note names the unknown topic")
}

func TestWorkbenchGuide_EmptyTopicListsTopics(t *testing.T) {
	for _, args := range []string{`{}`, `{"topic":""}`, ``, `null`} {
		got, ok := runGuide(t, args).(guideListView)
		require.True(t, ok, args)
		assert.Equal(t, guideEntries(), got.Topics, args)
		assert.NotEmpty(t, got.Note, args)
	}
}

// Failure paths (plan Task 1 step 5): no disk, database or network is
// touched, so the tool answers with no database at all.
func TestWorkbenchGuide_NeedsNoDatabase(t *testing.T) {
	tool := NewWorkbenchGuide()
	assert.Nil(t, tool.Validate)
	assert.Nil(t, tool.Scope)
	_, err := tool.Execute(context.Background(), nil, Call{Args: json.RawMessage(`{"topic":"finishing"}`)})
	require.NoError(t, err)
	_, err = tool.Execute(context.Background(), nil, Call{Args: json.RawMessage(`{"topic":`)})
	var ve *ValidationError
	assert.ErrorAs(t, err, &ve, "malformed arguments are the caller's error")
}

// The tool is a read on the workbench sessions only (no chat loads the
// skill), with no workbench_id argument and a short description.
func TestWorkbenchGuide_SessionOnlyRead(t *testing.T) {
	var guide *Tool
	for _, tool := range WorkbenchTools(WorkbenchDeps{}) {
		if tool.Name == WorkbenchGuideTool {
			guide = tool
		}
	}
	require.NotNil(t, guide, "workbench_guide is a workbench tool")
	assert.Equal(t, AccessRead, guide.Access)
	assert.Equal(t, []string{WorkbenchSurface}, guide.Surfaces)
	assert.False(t, guide.AcceptsWorkbenchArg)
	assert.NotContains(t, guide.InputSchema.Properties, workbenchIDArg)
	assert.LessOrEqual(t, len(guide.Description), 300)
}
