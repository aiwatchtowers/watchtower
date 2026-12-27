package authoring

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
)

const rawMarker = "zebrafinch"

// rawRead calls tool through a registry that hides sources and returns the
// answer's JSON.
func rawRead(t *testing.T, d *db.DB, tool *tools.Tool, args string, b tools.Binding, sources ...string) string {
	t.Helper()
	reg := tools.New(d)
	reg.SetHiddenSources(func() []string { return sources })
	require.NoError(t, reg.Register(tool))
	res, err := reg.CallRead(context.Background(), tool.Name, json.RawMessage(args), b)
	require.NoError(t, err)
	raw, err := json.Marshal(res)
	require.NoError(t, err)
	return string(raw)
}

// What a run read, wrote or threw may come from any source, so one kept source
// hides all of it. Statuses, step kinds and times stay.
func TestAutomationRuns_HideTextWhenASourceIsKept(t *testing.T) {
	d := openRunsTestDB(t)
	a := seedRunsAutomation(t, d, "personal", 0, "digest")
	run := seedRun(t, d, a, "failed")
	for _, q := range []string{
		`UPDATE automation_runs SET error = '` + rawMarker + `'`,
		`INSERT INTO automation_run_steps (run_id, seq, kind, name, result_summary, error, status, started_at)
			SELECT id, 1, 'tool', 'list_targets', '` + rawMarker + `', '` + rawMarker + `', 'error', '2026-10-24T10:00:00Z' FROM automation_runs`,
		`INSERT INTO automation_outputs (automation_id, run_id, kind, title, body)
			SELECT automation_id, id, 'inbox', '` + rawMarker + `', '` + rawMarker + `' FROM automation_runs`,
	} {
		_, err := d.Exec(q)
		require.NoError(t, err)
	}
	b := tools.Binding{Surface: "main", ConversationID: 1}
	for name, read := range map[string]func(b tools.Binding, sources ...string) string{
		"get_automation_run": func(b tools.Binding, sources ...string) string {
			return rawRead(t, d, NewGetAutomationRun(Deps{DB: d}), `{"run_id":`+strconv.FormatInt(run, 10)+`}`, b, sources...)
		},
		"list_automation_runs": func(b tools.Binding, sources ...string) string {
			return rawRead(t, d, NewListAutomationRuns(Deps{DB: d}), `{"automation":"digest"}`, b, sources...)
		},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Contains(t, read(b), rawMarker)
			hidden := read(b, "meetings")
			assert.NotContains(t, hidden, rawMarker)
			assert.Contains(t, hidden, tools.KeptOnThisMac("meetings"))
			assert.Contains(t, hidden, `"status":"failed"`)
			local := b
			local.LocalModel = true
			assert.Contains(t, read(local, "meetings"), rawMarker)
		})
	}
}

// The chat's model gets the dry run without its text; the owner's Draft panel
// keeps it.
func TestDraftAutomation_HidesDryRunTextWhenASourceIsKept(t *testing.T) {
	f := newDraftFixture(t)
	seedConversations(t, f.d, 1)
	f.fakeReg.ReadResults["list_targets"] = rawMarker
	b := tools.Binding{Surface: tools.AutomationEditorSurface, ConversationID: 1}
	args, err := json.Marshal(map[string]any{"recipe_text": recipeText([]string{"tool:list_targets"}, "outputs: [inbox]\n",
		`var s = tool("list_targets", {}); log(s); output.inbox({title: s, key: s, blocks: [{type: "text", text: s}]}); throw new Error(s)`)})
	require.NoError(t, err)

	open := rawRead(t, f.d, f.cacheTool(t.TempDir()), string(args), b)
	require.Contains(t, open, rawMarker)

	hidden := rawRead(t, f.d, f.cacheTool(t.TempDir()), string(args), b, "slack")
	assert.NotContains(t, hidden, rawMarker)
	assert.Contains(t, hidden, `"kind":"tool"`)
	cache := readDraftCache(t, f.d, 1)
	require.Len(t, cache, 2)
	last, err := json.Marshal(cache[len(cache)-1])
	require.NoError(t, err)
	assert.Contains(t, string(last), rawMarker)
}

// hideDryRun covers every text field of a dry run, so a field added later
// without a decision fails here.
func TestHideDryRun_EveryTextField(t *testing.T) {
	d := openRunsTestDB(t)
	raw := json.RawMessage(`"` + rawMarker + `"`)
	tool := &tools.Tool{Name: "probe", Access: tools.AccessRead, InputSchema: draftSchema(),
		Execute: func(_ context.Context, _ *db.DB, call tools.Call) (any, error) {
			run := &DraftDryRun{Status: "failed", Error: rawMarker,
				Steps: []DraftStep{{Name: rawMarker, Permission: "tool:" + rawMarker, Args: rawMarker, Result: rawMarker, Error: rawMarker}},
				Outputs: []DraftOutput{{Title: rawMarker, Body: rawMarker, Key: rawMarker, Folder: rawMarker,
					Blocks: raw, Actions: raw}}}
			hideDryRun(Deps{}, call, run)
			return run, nil
		}}
	assert.NotContains(t, rawRead(t, d, tool, `{"recipe_text":"x"}`, tools.Binding{}, "email"), rawMarker)
}

// tool() and mcp() journal the name they were given, so a script can put text
// there. The chat's model sees a name only when a tool or a primitive has it.
func TestDraftAutomation_StepNamesCarryNoKeptText(t *testing.T) {
	f := newDraftFixture(t)
	seedConversations(t, f.d, 1)
	f.fakeReg.ReadResults["list_targets"] = rawMarker
	b := tools.Binding{Surface: tools.AutomationEditorSurface, ConversationID: 1}
	args, err := json.Marshal(map[string]any{"recipe_text": recipeText([]string{"tool:list_targets"}, "",
		`var s = tool("list_targets", {}); for (var f of [function () { tool(s) }, function () { mcp(s, "x") }, function () { mcp("x", s) }]) { try { f() } catch (e) {} } return 1`)})
	require.NoError(t, err)

	open := rawRead(t, f.d, f.cacheTool(t.TempDir()), string(args), b)
	require.Contains(t, open, `"name":"`+rawMarker)

	hidden := rawRead(t, f.d, f.cacheTool(t.TempDir()), string(args), b, "slack")
	assert.NotContains(t, hidden, rawMarker)
	assert.Contains(t, hidden, `"name":"list_targets"`)
	assert.Contains(t, hidden, `"permission":"tool:list_targets"`)
}
