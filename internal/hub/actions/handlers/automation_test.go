package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/wire"
)

// Go twins of AutomationRunHandlerTests: the start-sessions grant, a recipe of
// this workbench that can run, and the run queued as `automations run` does.

type recipe struct {
	confirmedHash, parseError string
	disabled, button          bool
	inputs                    string // automations.inputs_json; "" = no form
}

func (e *env) automation(wb int64, r recipe) int64 {
	e.t.Helper()
	trigger, spec := "manual", `{"manual":true}`
	if r.button {
		trigger, spec = "button", `{"button":{"label":"Release","confirm":true}}`
	}
	scope, project := "workbench", any(wb)
	if wb == 0 {
		scope, project = "personal", nil
	}
	inputs := r.inputs
	if inputs == "" {
		inputs = "[]"
	}
	e.seq++
	res, err := e.db.Exec(`INSERT INTO automations (slug, scope, project_id, path, name, trigger_kind, trigger_spec,
		approval_hash, confirmed_hash, parse_error, enabled, inputs_json) VALUES ('release', ?, ?, ?, 'Release', ?, ?, 'h1', ?, ?, ?, ?)`,
		scope, project, fmt.Sprintf("/tmp/acme/automations/release-%d.md", e.seq), trigger, spec,
		r.confirmedHash, r.parseError, !r.disabled, inputs)
	if err != nil {
		e.t.Fatal(err)
	}
	aid, _ := res.LastInsertId()
	return aid
}

// automationRun seeds a workbench automation with one run in status.
func (e *env) automationRun(wb int64, status string) int64 {
	e.t.Helper()
	aid := e.automation(wb, recipe{confirmedHash: "h1"})
	res, err := e.db.Exec(`INSERT INTO automation_runs (automation_id, trigger, status) VALUES (?, 'manual', ?)`, aid, status)
	if err != nil {
		e.t.Fatal(err)
	}
	rid, _ := res.LastInsertId()
	return rid
}

func (e *env) runAction(aid, wb int64, confirmed bool) actions.Outcome {
	return e.h.automationRun(context.Background(),
		e.request("automation_run", id(aid), map[string]any{"workbench_id": wb, "confirmed": confirmed}))
}

// runWithInput is runAction (confirmed) carrying the start form's values as
// the `input` param.
func (e *env) runWithInput(aid, wb int64, input any) actions.Outcome {
	return e.h.automationRun(context.Background(),
		e.request("automation_run", id(aid), map[string]any{"workbench_id": wb, "confirmed": true, "input": input}))
}

func (e *env) runs(aid int64) int {
	return e.count(`SELECT COUNT(*) FROM automation_runs WHERE automation_id = ?`, aid)
}

func wantRun(t *testing.T, got actions.Outcome, coalesced bool) int64 {
	t.Helper()
	runID, ok := got.Result["run_id"].(int64)
	if got.Status != wire.StatusApplied || !ok || got.Result["coalesced"] != coalesced {
		t.Fatalf("outcome = %+v, want applied coalesced=%v", got, coalesced)
	}
	return runID
}

func TestARunnableRecipeRunsThroughQuickRun(t *testing.T) {
	e := newEnv(t)
	e.linkDevice(true, true, true)
	wb := e.workbench()
	aid := e.automation(wb, recipe{confirmedHash: "h1"})

	runID := wantRun(t, e.runAction(aid, wb, false), false)

	if tr := e.scalar(`SELECT trigger FROM automation_runs WHERE id = ? AND status = 'queued'`, runID); tr != "manual" {
		t.Fatalf("trigger = %q, want a queued manual run", tr)
	}
	if e.woken != 1 {
		t.Fatalf("woken = %d", e.woken)
	}
	if n := NudgeTable["automation_run"]; len(n) != 1 || n[0] != "workbench" {
		t.Fatalf("nudge = %v, want [workbench]", NudgeTable["automation_run"])
	}
}

// AUTO-06 (amended, ask #692): a confirm: true recipe runs only after Run in
// the phone's confirmation, carried as confirmed.
func TestAConfirmRecipeRunsOnlyWhenThePhoneConfirmedIt(t *testing.T) {
	e := newEnv(t)
	e.linkDevice(true, true, true)
	wb := e.workbench()
	aid := e.automation(wb, recipe{confirmedHash: "h1", button: true})

	unconfirmed := e.runAction(aid, wb, false)
	wantOutcome(t, unconfirmed, wire.StatusFailed, reasonConflict)
	if unconfirmed.Message != "This automation asks before it runs — confirm it on the phone" || e.runs(aid) != 0 {
		t.Fatalf("outcome = %+v runs = %d", unconfirmed, e.runs(aid))
	}

	runID := wantRun(t, e.runAction(aid, wb, true), false)
	if tr := e.scalar(`SELECT trigger FROM automation_runs WHERE id = ?`, runID); tr != "button" {
		t.Fatalf("trigger = %q, want button", tr)
	}
}

func TestAPhoneWithoutTheStartGrantIsRefused(t *testing.T) {
	for _, grant := range [][3]bool{{false, true, true}, {true, false, true}, {true, true, false}} {
		e := newEnv(t)
		e.linkDevice(grant[0], grant[1], grant[2])
		wb := e.workbench()
		aid := e.automation(wb, recipe{confirmedHash: "h1"})

		got := e.runAction(aid, wb, false)

		wantOutcome(t, got, wire.StatusFailed, reasonDeviceNotAllowed)
		if got.Message != automationNotAllowedLead+macStartAllowStep || e.runs(aid) != 0 {
			t.Fatalf("grant %v: %+v", grant, got)
		}
	}
	// A device that is not linked at all.
	e := newEnv(t)
	wb := e.workbench()
	wantOutcome(t, e.runAction(e.automation(wb, recipe{confirmedHash: "h1"}), wb, false), wire.StatusFailed, reasonDeviceNotAllowed)
}

func TestARecipeOfAnotherWorkbenchOrAPersonalOneIsRefused(t *testing.T) {
	e := newEnv(t)
	e.linkDevice(true, true, true)
	wb := e.workbench()
	aid := e.automation(wb, recipe{confirmedHash: "h1"})
	other := e.workbench()
	personal := e.automation(0, recipe{confirmedHash: "h1"})

	wantOutcome(t, e.runAction(aid, other, false), wire.StatusFailed, reasonNotOnBoard)
	wantOutcome(t, e.runAction(personal, wb, false), wire.StatusFailed, reasonNotOnBoard)
	wantOutcome(t, e.runAction(999, wb, false), wire.StatusFailed, reasonNotFound)
	if e.runs(aid)+e.runs(personal) != 0 {
		t.Fatal("nothing runs")
	}
}

func TestARecipeThatCannotRunIsRefusedWithItsReason(t *testing.T) {
	e := newEnv(t)
	e.linkDevice(true, true, true)
	for _, c := range []struct {
		r   recipe
		msg string
	}{
		{recipe{confirmedHash: ""}, "Confirm this automation on your tower first"},
		{recipe{confirmedHash: "h1", disabled: true}, "This automation is turned off on your tower"},
		{recipe{confirmedHash: "h1", parseError: "bad frontmatter"}, "This automation can't be read on your tower"},
		{recipe{confirmedHash: "h1", inputs: "not json"}, "This automation can't be read on your tower"},
	} {
		wb := e.workbench()
		aid := e.automation(wb, c.r)
		got := e.runAction(aid, wb, false)
		wantOutcome(t, got, wire.StatusFailed, reasonConflict)
		if got.Message != c.msg || e.runs(aid) != 0 {
			t.Fatalf("%+v: %+v", c.r, got)
		}
	}
}

func TestARunningRecipeAnswersWithItsRun(t *testing.T) {
	e := newEnv(t)
	e.linkDevice(true, true, true)
	wb := e.workbench()
	runID := e.automationRun(wb, "running")
	aid := int64(e.count(`SELECT automation_id FROM automation_runs WHERE id = ?`, runID))

	if got := wantRun(t, e.runAction(aid, wb, false), true); got != runID {
		t.Fatalf("run_id = %d, want %d", got, runID)
	}
	if e.runs(aid) != 1 {
		t.Fatal("a second run is not started")
	}
}

// Start form schemas (automations.inputs_json, normalised).
const (
	formRequiredNoDefault = `[{"key":"project","label":"Project","type":"select","options":["OPS","WT"],"required":true},` +
		`{"key":"dry","label":"Dry run","type":"toggle","default":false}]`
	formAllDefaults = `[{"key":"project","label":"Project","type":"select","options":["OPS","WT"],"default":"WT","required":true},` +
		`{"key":"dry","label":"Dry run","type":"toggle","default":false}]`
	formOnlyWT = `[{"key":"project","label":"Project","type":"select","options":["WT"],"required":true}]`
)

// D12: an old phone sends no input; the recipe runs with its defaults, or
// is refused when a required field has none.
func TestAutomationRunWithoutInputNeedsDefaults(t *testing.T) {
	e := newEnv(t)
	e.linkDevice(true, true, true)
	wb := e.workbench()

	needs := e.automation(wb, recipe{confirmedHash: "h1", inputs: formRequiredNoDefault})
	got := e.runAction(needs, wb, false)
	wantOutcome(t, got, wire.StatusFailed, reasonConflict)
	if got.Message != "This automation now needs its start form — refresh and try again, or update Watchtower on the iPhone" || e.runs(needs) != 0 {
		t.Fatalf("outcome = %+v runs = %d", got, e.runs(needs))
	}

	wb2 := e.workbench()
	defaults := e.automation(wb2, recipe{confirmedHash: "h1", inputs: formAllDefaults})
	runID := wantRun(t, e.runAction(defaults, wb2, false), false)
	if in := e.scalar(`SELECT input_json FROM automation_runs WHERE id = ?`, runID); in != `{"dry":false,"project":"WT"}` {
		t.Fatalf("input_json = %q, want the defaults", in)
	}
}

// Offline: the phone's queued action is checked against the form as it is
// when the hub applies it.
func TestAutomationRunInputValidatedOnApply(t *testing.T) {
	e := newEnv(t)
	e.linkDevice(true, true, true)
	wb := e.workbench()
	aid := e.automation(wb, recipe{confirmedHash: "h1", inputs: formRequiredNoDefault})
	e.exec(`UPDATE automations SET inputs_json = ? WHERE id = ?`, formOnlyWT, aid)

	got := e.runWithInput(aid, wb, map[string]any{"project": "OPS"})

	wantOutcome(t, got, wire.StatusFailed, reasonInvalidParams)
	if got.Message != "Project must be one of WT" || e.runs(aid) != 0 {
		t.Fatalf("outcome = %+v runs = %d, want the validator's message and no run", got, e.runs(aid))
	}

	for _, bad := range []any{nil, []any{"OPS"}, "OPS", 7} {
		got := e.runWithInput(aid, wb, bad)
		wantOutcome(t, got, wire.StatusFailed, reasonInvalidParams)
		if got.Message == "" || e.runs(aid) != 0 {
			t.Fatalf("input %#v: %+v", bad, got)
		}
	}
	// Values given but the required field left out: the validator's
	// message, not the update one.
	got = e.runWithInput(aid, wb, map[string]any{})
	wantOutcome(t, got, wire.StatusFailed, reasonInvalidParams)
	if got.Message != "Release needs its start form: Project" {
		t.Fatalf("empty input: %q", got.Message)
	}
}

// D5 (AUTO-09 amended): a recipe with a form queues a new run with the
// values even while one is active; TestARunningRecipeAnswersWithItsRun keeps
// the answer for a recipe without one.
func TestAutomationRunWithInputQueuesWhileOneIsActive(t *testing.T) {
	e := newEnv(t)
	e.linkDevice(true, true, true)
	wb := e.workbench()
	aid := e.automation(wb, recipe{confirmedHash: "h1", inputs: formRequiredNoDefault})
	e.exec(`INSERT INTO automation_runs (automation_id, trigger, status) VALUES (?, 'manual', 'running')`, aid)

	runID := wantRun(t, e.runWithInput(aid, wb, map[string]any{"project": "OPS"}), false)

	if in := e.scalar(`SELECT input_json FROM automation_runs WHERE id = ? AND status = 'queued'`, runID); in != `{"dry":false,"project":"OPS"}` {
		t.Fatalf("input_json = %q", in)
	}
	if e.runs(aid) != 2 || e.woken != 1 {
		t.Fatalf("runs = %d woken = %d, want a second run", e.runs(aid), e.woken)
	}
}

// D5 for an old phone: a press without input on a form recipe whose fields
// all have defaults queues its own defaults run, never the active one.
func TestAutomationRunWithoutInputOnAFormQueuesWhileOneIsActive(t *testing.T) {
	e := newEnv(t)
	e.linkDevice(true, true, true)
	wb := e.workbench()
	aid := e.automation(wb, recipe{confirmedHash: "h1", inputs: formAllDefaults})
	e.exec(`INSERT INTO automation_runs (automation_id, trigger, status) VALUES (?, 'manual', 'running')`, aid)

	runID := wantRun(t, e.runAction(aid, wb, false), false)

	if in := e.scalar(`SELECT input_json FROM automation_runs WHERE id = ? AND status = 'queued'`, runID); in != `{"dry":false,"project":"WT"}` {
		t.Fatalf("input_json = %q, want the defaults", in)
	}
	if e.runs(aid) != 2 {
		t.Fatalf("runs = %d, want a second run", e.runs(aid))
	}
}

// formWithNote is a start form with one textarea.
const formWithNote = `[{"key":"note","label":"Note","type":"textarea"}]`

// A textarea of 3,000 & (6 bytes each if HTML-escaped, over the 16 KiB
// values limit) is taken as sent: the phone's bytes reach the validator
// unexpanded.
func TestAutomationRunInputKeepsAmpersands(t *testing.T) {
	e := newEnv(t)
	e.linkDevice(true, true, true)
	wb := e.workbench()
	aid := e.automation(wb, recipe{confirmedHash: "h1", inputs: formWithNote})
	note := strings.Repeat("&", 3000)
	r := e.request("automation_run", id(aid), map[string]any{"workbench_id": wb})
	r.Action.Params["input"] = json.RawMessage(`{"note":"` + note + `"}`)

	runID := wantRun(t, e.h.automationRun(context.Background(), r), false)

	if in := e.scalar(`SELECT input_json FROM automation_runs WHERE id = ?`, runID); in != `{"note":"`+note+`"}` {
		t.Fatalf("input_json is %d bytes, want the note as sent", len(in))
	}
}

func TestAutomationRunInputOnRecipeWithoutForm(t *testing.T) {
	e := newEnv(t)
	e.linkDevice(true, true, true)
	wb := e.workbench()
	aid := e.automation(wb, recipe{confirmedHash: "h1"})

	got := e.runWithInput(aid, wb, map[string]any{"project": "OPS"})

	wantOutcome(t, got, wire.StatusFailed, reasonInvalidParams)
	if got.Message != "Release has no start form" || e.runs(aid) != 0 {
		t.Fatalf("outcome = %+v runs = %d", got, e.runs(aid))
	}
}

// A confirm: true recipe with a form: the phone's sheet is the
// confirmation, and it still sends confirmed.
func TestAConfirmRecipeWithAFormStillNeedsConfirmed(t *testing.T) {
	e := newEnv(t)
	e.linkDevice(true, true, true)
	wb := e.workbench()
	aid := e.automation(wb, recipe{confirmedHash: "h1", button: true, inputs: formRequiredNoDefault})

	got := e.h.automationRun(context.Background(), e.request("automation_run", id(aid),
		map[string]any{"workbench_id": wb, "input": map[string]any{"project": "OPS"}}))
	wantOutcome(t, got, wire.StatusFailed, reasonConflict)
	if got.Message != "This automation asks before it runs — confirm it on the phone" || e.runs(aid) != 0 {
		t.Fatalf("outcome = %+v", got)
	}
	wantRun(t, e.runWithInput(aid, wb, map[string]any{"project": "OPS"}), false)
}

func TestARefusedRunIsFailedWithTheWriteError(t *testing.T) {
	e := newEnv(t)
	e.linkDevice(true, true, true)
	wb := e.workbench()
	aid := e.automation(wb, recipe{confirmedHash: "h1"})
	e.exec(`CREATE TRIGGER fail_run BEFORE INSERT ON automation_runs BEGIN SELECT RAISE(ABORT, 'disk full'); END`)

	got := e.runAction(aid, wb, false)

	wantOutcome(t, got, wire.StatusFailed, reasonWriteFailed)
	if e.woken != 0 {
		t.Fatal("nothing queued, nothing to wake")
	}
}

func TestMissingAutomationParamsAreRefused(t *testing.T) {
	e := newEnv(t)
	e.linkDevice(true, true, true)
	wb := e.workbench()
	aid := e.automation(wb, recipe{confirmedHash: "h1"})
	got := e.h.automationRun(context.Background(), e.request("automation_run", id(aid), map[string]any{}))
	wantOutcome(t, got, wire.StatusFailed, reasonInvalidParams)
	if e.runs(aid) != 0 {
		t.Fatal("nothing runs")
	}
}

func TestARunIsNeverReplayed(t *testing.T) {
	if !slices.Contains(actions.NonIdempotentKinds, "automation_run") {
		t.Fatal("automation_run must be claimed begun")
	}
}

// Every kind Register adds has a NudgeTable entry (Register panics on one
// without, so newEnv proves that half) and every table entry is registered
// (spec §9: nudge after every applied action).
func TestNudgeTableCoversEveryRegisteredKind(t *testing.T) {
	e := newEnv(t)
	registered := append([]string{"ask_answer", "automation_run"}, boardKinds...)
	registered = append(registered, "permission_answer", "session_interrupt", "session_report_request", "session_chat_request", "mac_load_request")
	registered = append(append(registered, inputKinds...), startStopKinds...)
	registered = append(registered, inboxActKind, watchmanActKind, notificationsActKind, sessionCloseKind)
	for k := range e.h.chatKinds() {
		registered = append(registered, k)
	}
	for k := range e.h.tuneKinds() {
		registered = append(registered, k)
	}
	for k := range e.h.watchmanKinds() {
		registered = append(registered, k)
	}
	for _, k := range registered {
		if n, ok := NudgeTable[k]; !ok || (len(n) == 0) != EchoOnlyKinds[k] {
			t.Fatalf("%s: nudge %v, echo-only %v", k, n, EchoOnlyKinds[k])
		}
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("%s is in the table but was not registered", k)
				}
			}()
			e.disp.Register(k, func(context.Context, actions.Request) actions.Outcome { return actions.Outcome{} }, actions.KindOptions{})
		}()
	}
	for k := range NudgeTable {
		if !slices.Contains(registered, k) {
			t.Fatalf("%s is in the table but not registered", k)
		}
	}
}
