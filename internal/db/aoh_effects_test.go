package db

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

// insertStrandedAction inserts an executing External automation write of
// run with trust.
func insertStrandedAction(t *testing.T, d *DB, run int64, trust string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO agent_actions (tool, external, args_json, reason, surface, context_type, context_id,
		status, trust_at_create, created_at) VALUES ('post_note', 1, '{}', 'r', 'automation', 'automation_run', ?, 'executing', ?, '2026-10-14T11:00:00Z')`,
		strconv.FormatInt(run, 10), trust)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

// TestAOHStrandedEffectsScope (Task 20): only an executing External auto
// write of an ended personal run is stranded — never one of a run still
// running, of a live run, of a workbench run, or an owner-approved one.
func TestAOHStrandedEffectsScope(t *testing.T) {
	d := openTestDB(t)
	personal := seedRunAutomation(t, d, "digest", 3)
	bench := seedWorkbenchRunAutomation(t, d, "bench")
	run := func(a int64) int64 {
		id, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
		mustClaimAutomationRun(t, d, id)
		return id
	}
	ended, liveRun, running, benchRun := run(personal), run(personal), run(personal), run(bench)
	for _, id := range []int64{ended, liveRun, benchRun} {
		if _, err := d.Exec(`UPDATE automation_runs SET status = 'failed', error_kind = 'interrupted' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
	}
	want := insertStrandedAction(t, d, ended, "execute")
	insertStrandedAction(t, d, ended, "ask")
	insertStrandedAction(t, d, liveRun, "execute")
	insertStrandedAction(t, d, running, "execute")
	insertStrandedAction(t, d, benchRun, "execute")

	got, err := d.ListStrandedAutomationEffects([]int64{liveRun})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Action.ID != want || got[0].RunID != ended || got[0].AutomationID != personal {
		t.Fatalf("stranded = %+v; want only #%d of run %d", got, want, ended)
	}

	card := AutomationOutput{Kind: "inbox", AutomationID: personal, RunID: ended,
		OutputKey: SystemOutputKeyPrefix + "outcome_unknown:" + strconv.FormatInt(want, 10), Title: "t", Body: "b", ContentHash: "h"}
	ok, err := d.SettleStrandedEffectUnknown(runTestNow, got[0], "stopped", card, nil)
	if err != nil || !ok {
		t.Fatalf("settle = (%v, %v); want settled", ok, err)
	}
	row, err := d.GetAgentAction(want)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "failed" || !strings.HasPrefix(row.Error, OutcomeUnknownPrefix) {
		t.Fatalf("row = %s %q; want failed outcome_unknown", row.Status, row.Error)
	}
	// A second settle finds the row moved: nothing is written, no second card.
	if ok, err := d.SettleStrandedEffectUnknown(runTestNow, got[0], "stopped", card, nil); err != nil || ok {
		t.Fatalf("second settle = (%v, %v); want nothing to do", ok, err)
	}
	var cards int
	if err := d.QueryRow(`SELECT COUNT(*) FROM automation_outputs WHERE output_key = ?`, card.OutputKey).Scan(&cards); err != nil || cards != 1 {
		t.Fatalf("cards = %d (%v); want 1", cards, err)
	}
	card.OutputKey = "user-key"
	if _, err := d.SettleStrandedEffectUnknown(runTestNow, got[0], "stopped", card, nil); err == nil {
		t.Fatal("a non-system card key was accepted")
	}
}

// TestAOHStrandedEffectOwnerRetryWins: an owner's retry of a stranded row
// (`actions apply --force`: failed with applied_at stamped, then claimed
// executing again) is never picked up by the list, and a settle whose
// lookup ran while the owner reclaimed the row writes nothing — neither
// applied nor outcome_unknown (no card) — so the owner's own finish wins.
func TestAOHStrandedEffectOwnerRetryWins(t *testing.T) {
	d := openTestDB(t)
	personal := seedRunAutomation(t, d, "digest", 3)
	run, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: personal, Trigger: TriggerManual})
	mustClaimAutomationRun(t, d, run)
	if _, err := d.Exec(`UPDATE automation_runs SET status = 'failed', error_kind = 'interrupted' WHERE id = ?`, run); err != nil {
		t.Fatal(err)
	}
	id := insertStrandedAction(t, d, run, "execute")
	list, err := d.ListStrandedAutomationEffects(nil)
	if err != nil || len(list) != 1 {
		t.Fatalf("stranded = %+v (%v); want the row", list, err)
	}
	// The owner forces a retry during the lookup.
	if ok, err := d.TransitionAgentAction(id, []string{"executing"}, "failed", "", "interrupted"); err != nil || !ok {
		t.Fatalf("force: (%v, %v)", ok, err)
	}
	if ok, err := d.TransitionAgentAction(id, []string{"failed"}, "executing", "", ""); err != nil || !ok {
		t.Fatalf("reclaim: (%v, %v)", ok, err)
	}
	if again, err := d.ListStrandedAutomationEffects(nil); err != nil || len(again) != 0 {
		t.Fatalf("stranded after the owner's retry = %+v (%v); want none", again, err)
	}
	if ok, err := d.SettleStrandedEffectApplied(id, `{"found":true}`, nil); err != nil || ok {
		t.Fatalf("settle applied = (%v, %v); want nothing written", ok, err)
	}
	card := AutomationOutput{Kind: "inbox", AutomationID: personal, RunID: run,
		OutputKey: SystemOutputKeyPrefix + "outcome_unknown:" + strconv.FormatInt(id, 10), Title: "t", Body: "b", ContentHash: "h"}
	if ok, err := d.SettleStrandedEffectUnknown(runTestNow, list[0], "stopped", card, nil); err != nil || ok {
		t.Fatalf("settle unknown = (%v, %v); want nothing written", ok, err)
	}
	row, err := d.GetAgentAction(id)
	if err != nil || row.Status != "executing" {
		t.Fatalf("row = %+v (%v); want the owner's claim, executing", row, err)
	}
	var cards int
	if err := d.QueryRow(`SELECT COUNT(*) FROM automation_outputs WHERE output_key = ?`, card.OutputKey).Scan(&cards); err != nil || cards != 0 {
		t.Fatalf("cards = %d (%v); want none", cards, err)
	}

	// The first claim, never finished: the applied settle writes it.
	id2 := insertStrandedAction(t, d, run, "execute")
	if ok, err := d.SettleStrandedEffectApplied(id2, `{"found":true}`, nil); err != nil || !ok {
		t.Fatalf("settle applied = (%v, %v); want settled", ok, err)
	}
	if row, err := d.GetAgentAction(id2); err != nil || row.Status != "applied" || row.ResultJSON != `{"found":true}` || row.AppliedAt == "" {
		t.Fatalf("row = %+v (%v); want applied with the result", row, err)
	}
}

// TestAOHEffectWritesFenced: a fenced holder writes nothing to an
// automation's External row — agent_actions ships whoever holds the lease
// (JournalOwner), so the fence sits inside each write's transaction: the
// run's own result (TransitionAgentActionFenced) and both settles. The row
// stays executing for the holder to settle, and no card is written.
func TestAOHEffectWritesFenced(t *testing.T) {
	d := openTestDB(t)
	personal := seedRunAutomation(t, d, "digest", 3)
	run, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: personal, Trigger: TriggerManual})
	mustClaimAutomationRun(t, d, run)
	if _, err := d.Exec(`UPDATE automation_runs SET status = 'failed', error_kind = 'interrupted' WHERE id = ?`, run); err != nil {
		t.Fatal(err)
	}
	id := insertStrandedAction(t, d, run, "execute")
	moved := errors.New("lease moved")
	fence := func() error { return moved }
	if ok, err := d.TransitionAgentActionFenced(id, []string{"executing"}, "failed", "", "boom", fence); ok || !errors.Is(err, moved) {
		t.Fatalf("fenced result write = (%v, %v); want refused", ok, err)
	}
	if ok, err := d.SettleStrandedEffectApplied(id, `{"found":true}`, fence); ok || !errors.Is(err, moved) {
		t.Fatalf("fenced applied settle = (%v, %v); want refused", ok, err)
	}
	list, err := d.ListStrandedAutomationEffects(nil)
	if err != nil || len(list) != 1 {
		t.Fatalf("stranded = %+v (%v); want the row", list, err)
	}
	card := AutomationOutput{Kind: "inbox", AutomationID: personal, RunID: run,
		OutputKey: SystemOutputKeyPrefix + "outcome_unknown:" + strconv.FormatInt(id, 10), Title: "t", Body: "b", ContentHash: "h"}
	if ok, err := d.SettleStrandedEffectUnknown(runTestNow, list[0], "stopped", card, fence); ok || !errors.Is(err, moved) {
		t.Fatalf("fenced unknown settle = (%v, %v); want refused", ok, err)
	}
	if row, err := d.GetAgentAction(id); err != nil || row.Status != "executing" || row.AppliedAt != "" {
		t.Fatalf("row = %+v (%v); want untouched, executing", row, err)
	}
	var cards int
	if err := d.QueryRow(`SELECT COUNT(*) FROM automation_outputs WHERE output_key = ?`, card.OutputKey).Scan(&cards); err != nil || cards != 0 {
		t.Fatalf("cards = %d (%v); want none", cards, err)
	}
	// Let through, the fenced write is the plain transition.
	if ok, err := d.TransitionAgentActionFenced(id, []string{"executing"}, "failed", "", "boom", func() error { return nil }); err != nil || !ok {
		t.Fatalf("open result write = (%v, %v); want written", ok, err)
	}
}
