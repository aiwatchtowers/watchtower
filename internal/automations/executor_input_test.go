package automations_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"

	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/db"
)

// formInputs is spec §1's start form as recipe lines; OPTIONS and DEFAULT
// are replaced.
const formInputs = "inputs:\n" +
	"  - key: project\n    label: Project\n    type: select\n    options: OPTIONS\nDEFAULT    required: true\n" +
	"  - key: note\n    label: Note\n    type: textarea\n" +
	"  - key: dry\n    label: Only draft, do not send\n    type: toggle\n    default: true\n" +
	"  - key: days\n    label: Days back\n    type: number\n    min: 1\n    max: 90\n    default: 7\n"

// formLines is formInputs with options and, when def is set, the project's
// default.
func formLines(options, def string) string {
	d := ""
	if def != "" {
		d = "    default: " + def + "\n"
	}
	return strings.NewReplacer("OPTIONS", options, "DEFAULT", d).Replace(formInputs)
}

func strPtr(s string) *string { return &s }

// wantNothingSpent fails unless run id spent no token and wrote no step, and
// the generator was never called.
func (f *exFixture) wantNothingSpent(t *testing.T, id int64) {
	t.Helper()
	r := f.run(t, id)
	if r.InputTokens != 0 || r.OutputTokens != 0 {
		t.Fatalf("run %d spent %d+%d tokens; want none", id, r.InputTokens, r.OutputTokens)
	}
	if steps := f.steps(t, id); len(steps) != 0 {
		t.Fatalf("run %d wrote %d steps; want none", id, len(steps))
	}
	if n := fakeGenCalls(t, f.gen); n != 0 {
		t.Fatalf("generator calls = %d; want 0", n)
	}
}

// TestExecutor_TriggerInputFromRow: trigger.input holds the row's values
// completed with defaults, or the defaults for a NULL row; a recipe without
// a form has no trigger.input.
func TestExecutor_TriggerInputFromRow(t *testing.T) {
	f := newExFixture(t, exOpts{})
	const script = `return JSON.stringify(trigger.input)`
	form := f.seedText(t, "report", exRecipeText(script, formLines("[WT, OPS]", "WT")), false)
	plain := f.seed(t, "plain", `return typeof trigger.input`, false)
	given := f.enqueueReq(t, db.EnqueueRequest{AutomationID: form.ID, Trigger: db.TriggerManual, InputJSON: strPtr(`{"project":"OPS"}`)})
	null := f.enqueue(t, form, db.TriggerManual)
	none := f.enqueue(t, plain, db.TriggerManual)
	f.step(t, 2) // concurrency 1: the form's second run waits for its first
	f.step(t, 1)
	for id, want := range map[int64]string{
		given: `{"days":7,"dry":true,"project":"OPS"}`,
		null:  `{"days":7,"dry":true,"project":"WT"}`,
		none:  "undefined",
	} {
		if r := f.wantRun(t, id, db.RunSucceeded, ""); r.Summary != want {
			t.Errorf("run %d summary = %q; want %q", id, r.Summary, want)
		}
	}
}

// TestExecutor_InputCheckedAgainstSnapshot: values queued against a form the
// recipe changed before the claim end the run failed/input before its
// script.
func TestExecutor_InputCheckedAgainstSnapshot(t *testing.T) {
	f := newExFixture(t, exOpts{})
	a := f.seedText(t, "report", exRecipeText(`return llm("x")`, formLines("[WT, OPS]", "WT")), false)
	id := f.enqueueReq(t, db.EnqueueRequest{AutomationID: a.ID, Trigger: db.TriggerManual, InputJSON: strPtr(`{"project":"OPS"}`)})
	f.seedText(t, "report", exRecipeText(`return llm("x")`, formLines("[WT]", "WT")), false)
	// The form removed: values queued for it fit no form any more.
	gone := f.seedText(t, "gone", exRecipeText(`return llm("x")`, formLines("[WT, OPS]", "WT")), false)
	goneID := f.enqueueReq(t, db.EnqueueRequest{AutomationID: gone.ID, Trigger: db.TriggerManual, InputJSON: strPtr(`{"project":"OPS"}`)})
	f.seedText(t, "gone", exRecipeText(`return llm("x")`, ""), false)
	// Stored values that are not an object (never written by a caller that
	// validates) end the same way, without a panic.
	nullID := f.enqueueReq(t, db.EnqueueRequest{AutomationID: f.seedText(t, "nullv", exRecipeText(`return llm("x")`, formLines("[WT]", "WT")), false).ID,
		Trigger: db.TriggerManual, InputJSON: strPtr("null")})
	emptyID := f.enqueueReq(t, db.EnqueueRequest{AutomationID: f.seed(t, "emptyv", `return llm("x")`, false).ID,
		Trigger: db.TriggerManual, InputJSON: strPtr("")})
	f.step(t, 2) // the executor's default bound starts two at a time
	f.step(t, 2)
	for _, runID := range []int64{id, goneID, nullID, emptyID} {
		r := f.wantRun(t, runID, db.RunFailed, db.ErrKindInput)
		if r.Error != "the start form changed after this run was queued; run it again" {
			t.Fatalf("run %d error = %q", runID, r.Error)
		}
		f.wantNothingSpent(t, runID)
	}
}

// TestExecutor_NullInputMissingRequiredFails: a run without values (a reply
// run, a stray manual row) of a recipe whose required field has no default
// ends failed/input before its script (D12).
func TestExecutor_NullInputMissingRequiredFails(t *testing.T) {
	f := newExFixture(t, exOpts{})
	text := strings.Replace(exRecipeText(`return llm("x")`, formLines("[WT, OPS]", "")),
		"  - tool:list_targets\n", "  - tool:list_targets\n  - inbox:reply\n", 1)
	a := f.seedText(t, "report", text, false)
	manual := f.enqueue(t, a, db.TriggerManual)
	reply := f.enqueueReply(t, a)
	f.step(t, 1)
	f.step(t, 1)
	for _, id := range []int64{manual, reply} {
		r := f.wantRun(t, id, db.RunFailed, db.ErrKindInput)
		if r.Error != "Executor test needs its start form: Project" {
			t.Fatalf("run %d error = %q", id, r.Error)
		}
		f.wantNothingSpent(t, id)
	}
}

// TestReplay_KeepsTriggerInput: a run resumed after a restart rebuilds
// trigger.input from its row.
func TestReplay_KeepsTriggerInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWriteFixture(t)
		a := w.seedWorkbenchOutputWith(t, "report", []string{"ask:owner"}, "inbox", formLines("[WT, OPS]", "WT"),
			`log("a"); `+resumeAskCall+`; return JSON.stringify(trigger.input)`)
		id := w.enqueueReq(t, db.EnqueueRequest{AutomationID: a.ID, Trigger: db.TriggerManual, InputJSON: strPtr(`{"project":"OPS","days":3}`)})
		w.stopWhileWaiting(t, id)
		ask := w.onlyAsk(t, a.ProjectID)
		w.restart()
		stop := runExecutor(t, w.exFixture)
		defer stop()
		w.waitStatus(t, id, db.RunWaiting)
		w.answerAsk(t, ask.ID)
		w.e.Wake()
		r := w.waitEnded(t, id)
		if r.Status != db.RunSucceeded || r.Summary != `{"days":3,"dry":true,"project":"OPS"}` {
			t.Fatalf("run = %s/%s %q (%s); want succeeded with the queued input", r.Status, r.ErrorKind, r.Summary, r.Error)
		}
	})
}

// TestDryRunInMemory_InputDefaults: a draft's dry run sees the form's
// defaults (no required check), or the values it was given as they are.
func TestDryRunInMemory_InputDefaults(t *testing.T) {
	d := db.OpenTestDB(t)
	b := automations.Backends{DB: d, Generator: usageGen(1, 1), Registry: fakeTools(), Clock: automationstest.NewFakeClock(exStart)}
	r, err := automations.ParseRecipe("draft", []byte(exRecipeText(`output.inbox({title: "t", body: JSON.stringify(trigger.input)})`,
		formLines("[WT, OPS]", ""))), automations.Scope{Kind: automations.ScopePersonal})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		input json.RawMessage
		want  string
	}{
		{nil, `{"days":7,"dry":true}`},
		{json.RawMessage(`{"project":"OPS"}`), `{"days":7,"dry":true,"project":"OPS"}`},
	} {
		rep, err := automations.DryRunInMemory(context.Background(), b, r, automations.DryRunOptions{Input: tc.input})
		if err != nil || rep.Status != db.RunSucceeded || len(rep.Outputs) != 1 {
			t.Fatalf("DryRunInMemory(%s) = %+v, %v", tc.input, rep, err)
		}
		if got := rep.Outputs[0].Body; got != tc.want {
			t.Errorf("input %s: trigger.input = %s; want %s", tc.input, got, tc.want)
		}
	}
	// Given values go through the validator: a refusal is the call's error.
	for raw, want := range map[string]string{
		`{"project":"XX"}`: "Project must be one of WT, OPS",
		`{"note":"x"}`:     "needs its start form: Project",
	} {
		if _, err := automations.DryRunInMemory(context.Background(), b, r, automations.DryRunOptions{Input: json.RawMessage(raw)}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("input %s: err = %v; want %q", raw, err, want)
		}
	}
	// A recipe without a form takes no values, and gets no trigger.input.
	plain, err := automations.ParseRecipe("plain", []byte(exRecipeText(`output.inbox({title: "t", body: typeof trigger.input})`, "")),
		automations.Scope{Kind: automations.ScopePersonal})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := automations.DryRunInMemory(context.Background(), b, plain, automations.DryRunOptions{Input: json.RawMessage(`{}`)}); err == nil ||
		!strings.Contains(err.Error(), "this automation has no start form") {
		t.Errorf("no form with values: err = %v", err)
	}
	rep, err := automations.DryRunInMemory(context.Background(), b, plain, automations.DryRunOptions{})
	if err != nil || len(rep.Outputs) != 1 || rep.Outputs[0].Body != "undefined" {
		t.Fatalf("no form: %+v, %v; want trigger.input undefined", rep, err)
	}
}
