package cmd

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/db"
	"watchtower/internal/inboxfeed"
	"watchtower/internal/ownerconfirm"
)

// formRecipeInputs is spec §1's start form; OPTIONS is replaced.
const formRecipeInputs = "inputs:\n" +
	"  - key: project\n    label: Project\n    type: select\n    options: OPTIONS\n    required: true\n" +
	"  - key: note\n    label: Note\n    type: textarea\n" +
	"  - key: dry\n    label: Only draft, do not send\n    type: toggle\n    default: true\n" +
	"  - key: days\n    label: Days back\n    type: number\n    min: 1\n    max: 90\n    default: 7\n"

// formRecipe is a manual recipe named Acme with spec §1's form (select
// options opts) whose script returns trigger.input.project.
func formRecipe(opts string) string {
	return "---\nname: Acme\ntrigger:\n  manual: true\n" + strings.Replace(formRecipeInputs, "OPTIONS", opts, 1) +
		"---\nA start form recipe.\n\n```js\nreturn trigger.input.project\n```\n"
}

// formRecipeWithout is formRecipe's text after its form was dropped.
const formRecipeWithout = "---\nname: Acme\ntrigger:\n  manual: true\n---\nA start form recipe.\n\n```js\nreturn 1\n```\n"

// runInputOf is run id's stored input_json, nil for NULL.
func (c *autoCLI) runInputOf(t *testing.T, id int64) *string {
	t.Helper()
	r, err := c.d.GetAutomationRun(id)
	require.NoError(t, err)
	return r.InputJSON
}

func (c *autoCLI) runCount(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, c.d.QueryRow(`SELECT COUNT(*) FROM automation_runs`).Scan(&n))
	return n
}

// TestAutomationsCLI_RunInputInvalidQueuesNothing (spec §6): a value the
// form refuses, or --input that is not one JSON object, exits non-zero
// with the validator's message and queues nothing.
func TestAutomationsCLI_RunInputInvalidQueuesNothing(t *testing.T) {
	c := newAutoCLI(t)
	a := c.confirmedRecipe(t, "acme", formRecipe("[WT, OPS]"))
	cases := map[string]struct{ input, want string }{
		"out_of_range":   {`{"project":"OPS","days":0}`, "Days back"},
		"not_an_option":  {`{"project":"NOPE"}`, "Project must be one of WT, OPS"},
		"unknown_key":    {`{"project":"OPS","x":1}`, `the start form has no field "x"`},
		"number_string":  {`{"project":"OPS","days":"7"}`, "Days back must be a number"},
		"null":           {`null`, "must be a JSON object"},
		"array":          {`[]`, "must be a JSON object"},
		"string":         {`"OPS"`, "must be a JSON object"},
		"number":         {`7`, "must be a JSON object"},
		"empty_flag":     {``, "must be a JSON object"},
		"duplicate_keys": {`{"project":"OPS","project":"WT"}`, `"project" twice`},
		"too_big":        {`{"note":"` + strings.Repeat("a", automations.MaxInputJSONBytes) + `"}`, "the limit is 16384"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, stderr, err := runAutomationsStreams(t, "run", idArg(a.ID), "--input", tc.input)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want, stderr)
			assert.Zero(t, c.runCount(t), "nothing queued")
		})
	}
}

// TestAutomationsCLI_RunWithoutInputNeedsRequired (D12): run without
// --input of a recipe whose required field has no default is refused —
// agent callers included — and the refusal still carries the
// *automations.MissingInputError for queueRun's other callers.
func TestAutomationsCLI_RunWithoutInputNeedsRequired(t *testing.T) {
	c := newAutoCLI(t)
	a := c.confirmedRecipe(t, "acme", formRecipe("[WT, OPS]"))
	_, err := runAutomations(t, "run", idArg(a.ID))
	require.Error(t, err)
	assert.Equal(t, "Acme needs its start form: Project", err.Error())
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			t.Setenv(marker, "1")
			_, err := runAutomations(t, "run", idArg(a.ID))
			require.Error(t, err)
			assert.Equal(t, "Acme needs its start form: Project", err.Error())
		})
	}
	assert.Zero(t, c.runCount(t))

	cfg, err := loadAutomationsConfig()
	require.NoError(t, err)
	_, err = queueRun(cfg, c.d, a, "", 0, nil)
	var cannot *inboxfeed.CannotRunError
	require.ErrorAs(t, err, &cannot)
	var missing *automations.MissingInputError
	require.ErrorAs(t, err, &missing)
	assert.Equal(t, "Project", missing.Label)
	assert.Zero(t, c.runCount(t))
}

// TestAutomationsCLI_RunInputStored: the values are stored normalised —
// defaults filled, keys sorted — `run --json` keeps its keys, and two
// identical runs are two rows (D5).
func TestAutomationsCLI_RunInputStored(t *testing.T) {
	c := newAutoCLI(t)
	a := c.confirmedRecipe(t, "acme", formRecipe("[WT, OPS]"))
	first := runAutomationsJSON(t, "run", idArg(a.ID), "--input", `{"project":"OPS"}`)
	wantKeys(t, first, "run_id", "coalesced", "daemon_running")
	assert.Equal(t, false, first["coalesced"])
	firstID := int64(first["run_id"].(float64))
	got := c.runInputOf(t, firstID)
	require.NotNil(t, got)
	assert.Equal(t, `{"days":7,"dry":true,"project":"OPS"}`, *got)

	second := runAutomationsJSON(t, "run", idArg(a.ID), "--input", `{"project":"OPS"}`)
	assert.Equal(t, false, second["coalesced"], "a run with input is never coalesced")
	assert.NotEqual(t, first["run_id"], second["run_id"])
	assert.Len(t, c.runs(t, a.ID), 2)
	assert.Zero(t, c.gen.CallCount(), "run executes nothing")
}

// TestAutomationsCLI_RerunInputPrecedence (D8): --rerun-of R copies R's
// values; an explicit --input always wins.
func TestAutomationsCLI_RerunInputPrecedence(t *testing.T) {
	c := newAutoCLI(t)
	a := c.confirmedRecipe(t, "acme", formRecipe("[WT, OPS]"))
	r := int64(runAutomationsJSON(t, "run", idArg(a.ID), "--input", `{"project":"OPS","days":3}`)["run_id"].(float64))

	copied := int64(runAutomationsJSON(t, "run", idArg(a.ID), "--rerun-of", idArg(r))["run_id"].(float64))
	require.NotEqual(t, r, copied)
	assert.Equal(t, `{"days":3,"dry":true,"project":"OPS"}`, *c.runInputOf(t, copied))

	explicit := int64(runAutomationsJSON(t, "run", idArg(a.ID), "--rerun-of", idArg(r), "--input", `{"project":"WT"}`)["run_id"].(float64))
	assert.Equal(t, `{"days":7,"dry":true,"project":"WT"}`, *c.runInputOf(t, explicit), "--input wins, R's days not merged in")
	for _, id := range []int64{copied, explicit} {
		run, err := c.d.GetAutomationRun(id)
		require.NoError(t, err)
		assert.Equal(t, r, run.RerunOf)
		assert.Equal(t, db.TriggerManual, run.Trigger)
	}
}

// TestAutomationsCLI_RerunCopyAfterFormChanged (D15, Review Focus 1): a
// rerun after the form was dropped goes ahead without input; a rerun whose
// copied values no longer fit the changed form is refused with the pinned
// text and queues nothing.
func TestAutomationsCLI_RerunCopyAfterFormChanged(t *testing.T) {
	c := newAutoCLI(t)
	a := c.confirmedRecipe(t, "acme", formRecipe("[WT, OPS]"))
	r := int64(runAutomationsJSON(t, "run", idArg(a.ID), "--input", `{"project":"OPS"}`)["run_id"].(float64))

	a = c.confirmedRecipe(t, "acme", formRecipeWithout)
	rerun := int64(runAutomationsJSON(t, "run", idArg(a.ID), "--rerun-of", idArg(r))["run_id"].(float64))
	assert.Nil(t, c.runInputOf(t, rerun), "the form is gone: the rerun has no input")

	a = c.confirmedRecipe(t, "acme", formRecipe("[WT]"))
	before := c.runCount(t)
	_, err := runAutomations(t, "run", idArg(a.ID), "--rerun-of", idArg(r))
	require.Error(t, err)
	assert.Equal(t, "the start form changed since run "+idArg(r)+"; pass --input", err.Error())
	assert.Equal(t, before, c.runCount(t), "nothing queued")

	fixed := int64(runAutomationsJSON(t, "run", idArg(a.ID), "--rerun-of", idArg(r), "--input", `{"project":"WT"}`)["run_id"].(float64))
	assert.Equal(t, `{"days":7,"dry":true,"project":"WT"}`, *c.runInputOf(t, fixed))

	// The form gained a required field without a default: R's copied
	// values lack it, so they no longer fit either.
	owner := "  - key: owner\n    label: Owner\n    type: text\n    required: true\n"
	a = c.confirmedRecipe(t, "acme", strings.Replace(formRecipe("[WT, OPS]"), "inputs:\n", "inputs:\n"+owner, 1))
	before = c.runCount(t)
	_, err = runAutomations(t, "run", idArg(a.ID), "--rerun-of", idArg(r))
	require.Error(t, err)
	assert.Equal(t, "the start form changed since run "+idArg(r)+"; pass --input", err.Error())
	assert.Equal(t, before, c.runCount(t), "nothing queued")
}

// TestAutomationsCLI_RerunOfRunWithoutInput: a rerun of a run queued with
// no values (a schedule or reply run) on a recipe with a form takes the
// defaults, or is refused when a required field has none.
func TestAutomationsCLI_RerunOfRunWithoutInput(t *testing.T) {
	c := newAutoCLI(t)
	a := c.confirmedRecipe(t, "acme", formRecipe("[WT, OPS]"))
	r, _, err := c.d.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: a.ID, Trigger: db.TriggerSchedule, Now: time.Now()})
	require.NoError(t, err)
	require.Nil(t, c.runInputOf(t, r))

	_, err = runAutomations(t, "run", idArg(a.ID), "--rerun-of", idArg(r))
	require.Error(t, err)
	assert.Equal(t, "Acme needs its start form: Project", err.Error())
	assert.Equal(t, 1, c.runCount(t), "nothing queued")

	withDefault := strings.Replace(formRecipe("[WT, OPS]"), "    required: true\n", "    default: WT\n    required: true\n", 1)
	a = c.confirmedRecipe(t, "acme", withDefault)
	rerun := int64(runAutomationsJSON(t, "run", idArg(a.ID), "--rerun-of", idArg(r))["run_id"].(float64))
	assert.Equal(t, `{"days":7,"dry":true,"project":"WT"}`, *c.runInputOf(t, rerun))
}

// TestAutomationsCLI_DryRunInputRefusals: dry-run refuses --input on a
// recipe without a form and on a watch recipe with run's wording, and
// checks the values before the owner is asked to confirm an unconfirmed
// recipe — bad input never costs a confirmation.
func TestAutomationsCLI_DryRunInputRefusals(t *testing.T) {
	c := newAutoCLI(t)
	plain := c.confirmedRecipe(t, "plain", formRecipeWithout)
	_, err := runAutomations(t, "dry-run", idArg(plain.ID), "--input", `{}`)
	require.Error(t, err)
	assert.Equal(t, "Acme has no start form", err.Error())
	assert.Empty(t, c.runs(t, plain.ID))

	reqs := withOwnerDesktop(t, ownerconfirm.Reply{Decision: ownerconfirm.Confirmed}, nil)
	unconfirmed := c.indexRecipe(t, "fresh", formRecipe("[WT, OPS]"))
	_, err = runAutomations(t, "dry-run", idArg(unconfirmed.ID), "--input", `{"project":"NOPE"}`)
	require.Error(t, err)
	assert.Equal(t, "Project must be one of WT, OPS", err.Error())
	assert.Empty(t, *reqs, "the owner was not asked")
	assert.Empty(t, c.runs(t, unconfirmed.ID))

	// Under an agent marker the owner-only refusal comes first, whatever
	// the input (AGENT-07, D16).
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			t.Setenv(marker, "1")
			_, err := runAutomations(t, "dry-run", idArg(unconfirmed.ID), "--input", `{"project":"NOPE"}`)
			require.Error(t, err)
			assert.Contains(t, err.Error(), marker)
			assert.Contains(t, err.Error(), dryRunUnconfirmedHint)
			assert.Empty(t, *reqs)
			assert.Empty(t, c.runs(t, unconfirmed.ID))
		})
	}

	w := newC3CLI(t)
	_, watch := w.watchedTrack(t, "watch the refund decision")
	_, err = runAutomations(t, "dry-run", idArg(watch.ID), "--input", `{}`)
	require.Error(t, err)
	assert.Equal(t, automations.MsgWatchTakesNoInput, err.Error())
	assert.Empty(t, w.runs(t, watch.ID))

	// preview of a watch draft (a form with defaults, as a sync trigger
	// needs) refuses --input with the same text, before any model call.
	form := "inputs:\n  - key: days\n    label: Days back\n    type: number\n    default: 7\n"
	draft := strings.Replace(watch.RecipeText, "\ntrigger:", "\n"+form+"trigger:", 1)
	require.NotEqual(t, watch.RecipeText, draft)
	_, err = runAutomationsWithStdin(t, draft, "preview", "--stdin", "--json", "--input", `{"days":3}`)
	require.Error(t, err)
	assert.Equal(t, automations.MsgWatchTakesNoInput, err.Error())
	assert.Zero(t, w.gen.CallCount())
}

// TestAutomationsCLI_RunInputOnRecipeWithoutForm: --input on a recipe
// without a form, or on a watch recipe, is refused and queues nothing; a
// recipe without a form still runs with no input stored.
func TestAutomationsCLI_RunInputOnRecipeWithoutForm(t *testing.T) {
	c := newAutoCLI(t)
	a := c.confirmedRecipe(t, "acme", formRecipeWithout)
	_, err := runAutomations(t, "run", idArg(a.ID), "--input", `{}`)
	require.Error(t, err)
	assert.Equal(t, "Acme has no start form", err.Error())
	assert.Empty(t, c.runs(t, a.ID))
	id := int64(runAutomationsJSON(t, "run", idArg(a.ID))["run_id"].(float64))
	assert.Nil(t, c.runInputOf(t, id))

	w := newC3CLI(t)
	_, watch := w.watchedTrack(t, "watch the refund decision")
	_, err = runAutomations(t, "run", idArg(watch.ID), "--input", `{}`)
	require.Error(t, err)
	assert.Equal(t, "a watch run takes no start form values; its fields use their defaults", err.Error())
	assert.Empty(t, w.runs(t, watch.ID))
}

// TestAutomationsCLI_RunInputRefusedForBuiltin (spec §6): built-ins have
// no form; --input on one is refused before anything is queued.
func TestAutomationsCLI_RunInputRefusedForBuiltin(t *testing.T) {
	c := newBuiltinCLI(t, true)
	a := c.row(t)
	_, err := runAutomations(t, "run", idArg(a.ID), "--input", `{}`)
	require.Error(t, err)
	assert.Equal(t, a.Name+" has no start form", err.Error())
	assert.Empty(t, (&autoCLI{d: c.d}).runs(t, a.ID))
}

// TestAutomationsCLI_DryRunInput: dry-run --input runs with the values and
// stores them on its row; invalid input queues nothing; without --input a
// required field without a default is refused.
func TestAutomationsCLI_DryRunInput(t *testing.T) {
	c := newAutoCLI(t)
	a := c.confirmedRecipe(t, "acme", formRecipe("[WT, OPS]"))
	out := runAutomationsJSON(t, "dry-run", idArg(a.ID), "--input", `{"project":"OPS"}`)
	assert.Equal(t, db.RunSucceeded, out["status"], out["error"])
	run, err := c.d.GetAutomationRun(int64(out["run_id"].(float64)))
	require.NoError(t, err)
	assert.Equal(t, "OPS", run.Summary, "the script saw trigger.input")
	require.NotNil(t, run.InputJSON)
	assert.Equal(t, `{"days":7,"dry":true,"project":"OPS"}`, *run.InputJSON)

	for _, args := range [][]string{
		{"dry-run", idArg(a.ID), "--input", `{"project":"NOPE"}`},
		{"dry-run", idArg(a.ID)},
	} {
		_, err := runAutomations(t, args...)
		require.Error(t, err, "%v", args)
	}
	_, err = runAutomations(t, "dry-run", idArg(a.ID))
	assert.Equal(t, "Acme needs its start form: Project", err.Error())
	assert.Len(t, c.runs(t, a.ID), 1, "a refused dry run queues nothing")
}

// TestAutomationsCLI_ShowAndRunsInputValues: show --json's inputs is the
// normalised form ([] without one); runs --json's input is the stored
// object, or null for a run without input.
func TestAutomationsCLI_ShowAndRunsInputValues(t *testing.T) {
	c := newAutoCLI(t)
	plain := c.confirmedRecipe(t, "plain", autoCLIRecipeText(`return 1`))
	form := c.confirmedRecipe(t, "acme", formRecipe("[WT, OPS]"))
	assert.Equal(t, []any{}, runAutomationsJSON(t, "show", idArg(plain.ID))["inputs"])
	var wantForm []any
	require.NoError(t, json.Unmarshal([]byte(form.InputsJSON), &wantForm))
	require.Len(t, wantForm, 4)
	assert.Equal(t, wantForm, runAutomationsJSON(t, "show", idArg(form.ID))["inputs"])

	runAutomationsJSON(t, "run", idArg(plain.ID))
	runAutomationsJSON(t, "run", idArg(form.ID), "--input", `{"project":"OPS"}`)
	rows := runAutomationsJSONList(t, "runs", idArg(plain.ID))
	require.Len(t, rows, 1)
	v, ok := rows[0]["input"]
	assert.True(t, ok)
	assert.Nil(t, v)
	rows = runAutomationsJSONList(t, "runs", idArg(form.ID))
	require.Len(t, rows, 1)
	assert.Equal(t, map[string]any{"days": float64(7), "dry": true, "project": "OPS"}, rows[0]["input"])
}

// TestAutomationsPreview_Input: preview --input dry-runs the draft with the
// values; invalid values are refused before any model call.
func TestAutomationsPreview_Input(t *testing.T) {
	c := newAutoCLI(t)
	text := strings.Replace(formRecipe("[WT, OPS]"), "return trigger.input.project",
		`llm("x"); output.inbox({title: trigger.input.project, body: "b"}); return 1`, 1)
	text = strings.Replace(text, "  manual: true\n", "  manual: true\npermissions:\n  - llm:light\noutputs: [inbox]\n", 1)
	out, err := runAutomationsWithStdin(t, text, "preview", "--stdin", "--json", "--input", `{"project":"OPS"}`)
	require.NoError(t, err, out)
	var res struct {
		OK     bool `json:"ok"`
		DryRun struct {
			Status  string `json:"status"`
			Error   string `json:"error"`
			Outputs []struct {
				Title string `json:"title"`
			} `json:"outputs"`
		} `json:"dry_run"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &res), out)
	require.True(t, res.OK, out)
	require.Equal(t, db.RunSucceeded, res.DryRun.Status, res.DryRun.Error)
	require.Len(t, res.DryRun.Outputs, 1)
	assert.Equal(t, "OPS", res.DryRun.Outputs[0].Title)
	assert.Equal(t, 1, c.gen.CallCount())

	// The refusals read as run's (one message text, no prefix).
	for bad, want := range map[string]string{
		`{"project":"NOPE"}`: "Project must be one of WT, OPS",
		`[]`:                 "the start form values must be a JSON object",
	} {
		_, err = runAutomationsWithStdin(t, text, "preview", "--stdin", "--json", "--input", bad)
		require.Error(t, err, bad)
		assert.Equal(t, want, err.Error())
	}
	_, err = runAutomationsWithStdin(t, previewRecipe, "preview", "--stdin", "--json", "--input", `{}`)
	require.Error(t, err)
	assert.Equal(t, "Preview test has no start form", err.Error())
	assert.Equal(t, 1, c.gen.CallCount(), "a refused preview calls no model")
}
