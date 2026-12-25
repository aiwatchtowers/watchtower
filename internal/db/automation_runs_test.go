package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// runTestNow is a fixed instant for run tests (only ordering matters).
var runTestNow = time.Now().UTC().Truncate(time.Second)

func seedRunAutomation(t *testing.T, d *DB, slug string, concurrency int) int64 {
	t.Helper()
	id := seedAutomationRow(t, d, slug, "/acme/automations/"+slug+".md", "h-"+slug)
	if _, err := d.Exec(`UPDATE automations SET concurrency = ? WHERE id = ?`, concurrency, id); err != nil {
		t.Fatal(err)
	}
	return id
}

func mustEnqueueAutomationRun(t *testing.T, d *DB, r EnqueueRequest) (int64, bool) {
	t.Helper()
	if r.Now.IsZero() {
		r.Now = runTestNow
	}
	id, coalesced, err := d.EnqueueAutomationRun(r)
	if err != nil {
		t.Fatalf("EnqueueAutomationRun(%+v): %v", r, err)
	}
	return id, coalesced
}

func mustClaimAutomationRun(t *testing.T, d *DB, runID int64) bool {
	t.Helper()
	ok, err := d.ClaimAutomationRun(runID, "hash", "snapshot", 50000, 5, runTestNow)
	if err != nil {
		t.Fatalf("ClaimAutomationRun(%d): %v", runID, err)
	}
	return ok
}

func mustGetAutomationRun(t *testing.T, d *DB, id int64) *AutomationRun {
	t.Helper()
	r, err := d.GetAutomationRun(id)
	if err != nil {
		t.Fatalf("GetAutomationRun(%d): %v", id, err)
	}
	return r
}

func countAutomationTableRows(t *testing.T, d *DB, table string) int {
	t.Helper()
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// wantAutomationRun checks a run's status and error kind.
func wantAutomationRun(t *testing.T, d *DB, id int64, status, errorKind string) *AutomationRun {
	t.Helper()
	r := mustGetAutomationRun(t, d, id)
	if r.Status != status || r.ErrorKind != errorKind {
		t.Errorf("run %d = %s/%q; want %s/%q", id, r.Status, r.ErrorKind, status, errorKind)
	}
	return r
}

// wantCoalesced checks an enqueue result.
func wantCoalesced(t *testing.T, what string, gotID int64, gotCoalesced bool, wantID int64) {
	t.Helper()
	if gotID != wantID || !gotCoalesced {
		t.Errorf("%s = (%d, %v); want (%d, true)", what, gotID, gotCoalesced, wantID)
	}
}

func wantRowCount(t *testing.T, d *DB, table string, want int) {
	t.Helper()
	if n := countAutomationTableRows(t, d, table); n != want {
		t.Errorf("%s rows = %d; want %d", table, n, want)
	}
}

func wantErrIs(t *testing.T, what string, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Errorf("%s: %v; want %v", what, err, target)
	}
}

// automationData is the committed state bytes and every output of an automation.
type automationData struct {
	state   string
	outputs []AutomationOutput
}

func readAutomationData(t *testing.T, d *DB, automationID int64) automationData {
	t.Helper()
	s, err := d.GetAutomationState(automationID)
	if err != nil {
		t.Fatalf("GetAutomationState: %v", err)
	}
	outs, err := d.ListAutomationOutputs("", 0)
	if err != nil {
		t.Fatalf("ListAutomationOutputs: %v", err)
	}
	return automationData{state: string(s), outputs: outs}
}

func wantAutomationDataUnchanged(t *testing.T, d *DB, automationID int64, before automationData) {
	t.Helper()
	if after := readAutomationData(t, d, automationID); !reflect.DeepEqual(after, before) {
		t.Errorf("state/outputs changed:\n before %+v\n after  %+v", before, after)
	}
}

func seedRunningAutomationRun(t *testing.T, d *DB) (automationID, runID int64) {
	t.Helper()
	a := seedRunAutomation(t, d, "digest", 1)
	run, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
	if !mustClaimAutomationRun(t, d, run) {
		t.Fatal("claim lost")
	}
	return a, run
}

func mustFinishAutomationRun(t *testing.T, d *DB, runID int64, f RunFinish, c *RunCommit) {
	t.Helper()
	if f.Now.IsZero() {
		f.Now = runTestNow
	}
	if err := d.FinishAutomationRun(runID, f, c); err != nil {
		t.Fatalf("FinishAutomationRun(%d): %v", runID, err)
	}
}

func mustAppendAutomationRunStep(t *testing.T, d *DB, runID int64, kind, status string) int64 {
	t.Helper()
	id, err := d.AppendAutomationRunStep(AutomationRunStep{RunID: runID, Kind: kind, Status: status, StartedAt: runTestNow})
	if err != nil {
		t.Fatalf("AppendAutomationRunStep: %v", err)
	}
	return id
}

func sameAutomationTime(got *time.Time, want time.Time) bool {
	return got != nil && got.Equal(want)
}

func TestEnqueue_InsertsQueued(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "digest", 1)
	id, coalesced := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
	if coalesced {
		t.Error("first enqueue coalesced")
	}
	r := wantAutomationRun(t, d, id, RunQueued, "")
	if !r.QueuedAt.Equal(runTestNow) || r.Trigger != TriggerManual || r.StartedAt != nil {
		t.Errorf("run = %+v; want queued at %v", r, runTestNow)
	}
}

func TestRun_CoalescesSecondTrigger(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "digest", 1)
	first, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
	second, coalesced := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
	wantCoalesced(t, "second manual", second, coalesced, first)
	button, coalesced := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerButton})
	if button == first || coalesced {
		t.Errorf("button = (%d, %v); want a new row", button, coalesced)
	}
	wantRowCount(t, d, "automation_runs", 2)
}

// Two presses on two cards of one automation while the first reply run is
// still queued queue two runs: a reply is never coalesced.
func TestRun_ReplyIsNeverCoalesced(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "triage", 1)
	first, c1 := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerReply, EventJSON: `{"reply":{"output_id":1}}`})
	second, c2 := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerReply, EventJSON: `{"reply":{"output_id":2}}`})
	if c1 || c2 || first == second {
		t.Fatalf("presses = (%d, %v), (%d, %v); want two new rows", first, c1, second, c2)
	}
	for _, id := range []int64{first, second} {
		if r := wantAutomationRun(t, d, id, RunQueued, ""); r.Trigger != TriggerReply {
			t.Errorf("run %d trigger = %s", id, r.Trigger)
		}
	}
}

func inputJSON(s string) *string { return &s }

// A run with start-form input is never coalesced (D5): each one queues its
// own row, and a run without input coalesces only onto another run without
// input.
func TestRun_InputIsNeverCoalesced(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "form", 1)
	first, c1 := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual, InputJSON: inputJSON(`{"a":1}`)})
	second, c2 := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual, InputJSON: inputJSON(`{"a":2}`)})
	if c1 || c2 || first == second {
		t.Fatalf("input runs = (%d, %v), (%d, %v); want two new rows", first, c1, second, c2)
	}
	third, c3 := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
	if c3 || third == first || third == second {
		t.Fatalf("run without input = (%d, %v); want a new row, not one of the input runs", third, c3)
	}
	fourth, c4 := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
	wantCoalesced(t, "second run without input", fourth, c4, third)
	for _, id := range []int64{first, second, third} {
		wantAutomationRun(t, d, id, RunQueued, "")
	}
	wantRowCount(t, d, "automation_runs", 3)
}

func TestRun_InputJSONRoundTrip(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "form", 1)
	const raw = `{"customer":"acme","notes":"line one\nline two"}`
	withInput, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual, InputJSON: inputJSON(raw)})
	if got := mustGetAutomationRun(t, d, withInput).InputJSON; got == nil || *got != raw {
		t.Errorf("InputJSON = %v; want %q", got, raw)
	}
	without, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerButton})
	if got := mustGetAutomationRun(t, d, without).InputJSON; got != nil {
		t.Errorf("InputJSON of a run without input = %q; want nil", *got)
	}
}

func TestRun_CommitStoresLinkAndActions(t *testing.T) {
	d := openTestDB(t)
	a, run := seedRunningAutomationRun(t, d)
	actions := []InboxAction{
		{Label: "Open", Kind: "link", Open: "https://example.com/a-1", Primary: true},
		{Label: "Backlog", Kind: "reply", Reply: "backlog", Data: json.RawMessage(`{"id":"A-1"}`)},
	}
	mustFinishAutomationRun(t, d, run, RunFinish{Status: RunSucceeded}, &RunCommit{Outputs: []AutomationOutput{
		{Kind: "inbox", Title: "card", Body: "b", Link: "https://example.com/a-1", Actions: actions},
		{Kind: "report", Title: "r", Body: "x"},
	}})
	inbox, err := d.ListAutomationOutputs("inbox", 0)
	if err != nil || len(inbox) != 1 {
		t.Fatalf("inbox = %+v, %v", inbox, err)
	}
	got := inbox[0]
	if got.AutomationID != a || got.Link != "https://example.com/a-1" || !reflect.DeepEqual(got.Actions, actions) ||
		!got.Actions[0].Primary || got.DoneAt != nil || got.PressedAction != nil || got.PressedRunID != 0 || got.PressedAt != nil {
		t.Errorf("inbox output = %+v", got)
	}
	var stored string
	if err := d.QueryRow(`SELECT actions_json FROM automation_outputs WHERE kind = 'report'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != "[]" {
		t.Errorf("an output without actions stores %q; want []", stored)
	}
	reports, err := d.ListAutomationOutputs("report", 0)
	if err != nil || len(reports) != 1 || reports[0].Actions == nil || len(reports[0].Actions) != 0 {
		t.Errorf("reports = %+v, %v; want empty non-nil actions", reports, err)
	}
}

func TestEnqueue_EventCycleOncePerAutomation(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "watch", 1)
	first, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerEvent, EventCycle: "c1",
		EventJSON: `{"cycles":["c1"],"events":[],"count":0,"truncated":false}`})
	if !mustClaimAutomationRun(t, d, first) {
		t.Fatal("claim failed")
	}
	mustFinishAutomationRun(t, d, first, RunFinish{Status: RunSucceeded}, nil)
	again, coalesced := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerEvent, EventCycle: "c1"})
	wantCoalesced(t, "same cycle after finish", again, coalesced, first)
	wantRowCount(t, d, "automation_runs", 1)
}

func TestEnqueue_EventCycleMergedIntoEarlierRunIsCoalesced(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "watch", 1)
	res, err := d.Exec(`INSERT INTO automation_runs (automation_id, trigger, event_cycle, event_json, status, finished_at)
		VALUES (?, 'event', 'A', '{"cycles":["A","B"],"events":[],"count":2,"truncated":false}', 'succeeded', ?)`,
		a, formatAutomationTime(runTestNow))
	if err != nil {
		t.Fatal(err)
	}
	seeded, _ := res.LastInsertId()
	id, coalesced := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerEvent, EventCycle: "B"})
	wantCoalesced(t, "cycle B", id, coalesced, seeded)
	wantRowCount(t, d, "automation_runs", 1)
	// A malformed event_json of another event run never breaks the lookup, and
	// a non-event run's event_json is not consulted.
	if _, err := d.Exec(`INSERT INTO automation_runs (automation_id, trigger, event_json, status)
		VALUES (?, 'event', '{', 'failed'), (?, 'manual', '{"cycles":["C"]}', 'failed')`, a, a); err != nil {
		t.Fatal(err)
	}
	if _, coalesced := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerEvent, EventCycle: "C"}); coalesced {
		t.Error("new cycle C coalesced")
	}
}

func TestEnqueue_EventCycleCheckedBeforeQueuedCoalescing(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "watch", 1)
	queued, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerEvent, EventCycle: "A"})
	for _, cycle := range []string{"A", "B"} {
		id, coalesced := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerEvent, EventCycle: cycle})
		wantCoalesced(t, "cycle "+cycle, id, coalesced, queued)
	}
	if r := mustGetAutomationRun(t, d, queued); r.EventCycle != "A" {
		t.Errorf("event_cycle = %q; want A untouched", r.EventCycle)
	}
	wantRowCount(t, d, "automation_runs", 1)
}

// rawEvents returns n event_json elements {"n": from+i}.
func rawEvents(from, n int) []json.RawMessage {
	out := make([]json.RawMessage, n)
	for i := range out {
		out[i] = json.RawMessage(`{"n":` + strconv.Itoa(from+i) + `}`)
	}
	return out
}

func eventPayload(t *testing.T, cycles []string, events []json.RawMessage, count int, truncated bool) string {
	t.Helper()
	b, err := json.Marshal(AutomationEventPayload{Cycles: cycles, Events: events, Count: count, Truncated: truncated})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mustRunPayload(t *testing.T, d *DB, id int64) AutomationEventPayload {
	t.Helper()
	var p AutomationEventPayload
	if err := json.Unmarshal([]byte(mustGetAutomationRun(t, d, id).EventJSON), &p); err != nil {
		t.Fatalf("decoding run %d event_json: %v", id, err)
	}
	return p
}

func mustMerge(t *testing.T, d *DB, runID int64, cycle string, events []json.RawMessage, total, maxEvents int) bool {
	t.Helper()
	merged, err := d.MergeQueuedAutomationRunEvents(runID, cycle, events, total, maxEvents)
	if err != nil {
		t.Fatalf("MergeQueuedAutomationRunEvents(%d, %s): %v", runID, cycle, err)
	}
	return merged
}

func TestMergeQueuedEvents_AppendsCapsAndIsIdempotent(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "watch", 1)
	run, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerEvent, EventCycle: "A",
		EventJSON: eventPayload(t, []string{"A"}, rawEvents(0, 3), 3, false)})
	if !mustMerge(t, d, run, "B", rawEvents(3, 4), 6, 5) {
		t.Fatal("merge of cycle B refused")
	}
	p := mustRunPayload(t, d, run)
	if !reflect.DeepEqual(p.Cycles, []string{"A", "B"}) || p.Count != 9 || !p.Truncated {
		t.Errorf("payload = cycles %v count %d truncated %v; want [A B] 9 true", p.Cycles, p.Count, p.Truncated)
	}
	if !reflect.DeepEqual(p.Events, rawEvents(0, 5)) {
		t.Errorf("events = %s; want the five oldest", p.Events)
	}
	before := mustGetAutomationRun(t, d, run).EventJSON
	if !mustMerge(t, d, run, "B", rawEvents(9, 1), 1, 5) {
		t.Error("repeated merge of cycle B = false; want true (already merged)")
	}
	if got := mustGetAutomationRun(t, d, run).EventJSON; got != before {
		t.Errorf("repeated merge rewrote event_json: %s; want %s", got, before)
	}
	if !mustMerge(t, d, run, "A", nil, 1, 5) {
		t.Error("merge of the run's own cycle A = false; want true")
	}
}

// The approval merge caps its cycles (the refs) with the events: past
// maxEvents a new ref is dropped and the run is truncated.
func TestMergeQueuedApprovalEvents_CapsCycles(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "watch", 1)
	run, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerEvent,
		EventJSON: eventPayload(t, []string{"A"}, nil, 0, false)})
	for _, c := range []string{"B", "C"} {
		merged, err := d.MergeQueuedApprovalEvents(run, c, nil, 0, 2)
		if err != nil || !merged {
			t.Fatalf("merge of %s: merged=%v err=%v", c, merged, err)
		}
	}
	p := mustRunPayload(t, d, run)
	if !reflect.DeepEqual(p.Cycles, []string{"A", "B"}) || !p.Truncated {
		t.Errorf("payload = cycles %v truncated %v; want [A B] true", p.Cycles, p.Truncated)
	}
}

// The bus merge never caps its cycles: past more than maxEvents merged
// cycles, a repeated cycle is still found (the merge is a no-op and
// EnqueueAutomationRun coalesces onto the run) — AUTO-09's one run per
// automation per cycle.
func TestMergeQueuedEvents_DedupesARepeatedCycleAfterMoreThan100(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "watch", 1)
	run, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerEvent, EventCycle: "c0",
		EventJSON: eventPayload(t, []string{"c0"}, rawEvents(0, 1), 1, false)})
	for i := 1; i <= 120; i++ {
		if !mustMerge(t, d, run, fmt.Sprintf("c%d", i), rawEvents(i, 1), 1, 100) {
			t.Fatalf("merge of cycle c%d refused", i)
		}
	}
	p := mustRunPayload(t, d, run)
	if len(p.Cycles) != 121 || p.Count != 121 || len(p.Events) != 100 || !p.Truncated {
		t.Fatalf("payload = %d cycles, count %d, %d events, truncated %v; want 121 121 100 true",
			len(p.Cycles), p.Count, len(p.Events), p.Truncated)
	}
	before := mustGetAutomationRun(t, d, run).EventJSON
	if !mustMerge(t, d, run, "c110", rawEvents(200, 1), 1, 100) {
		t.Error("repeated merge of c110 = false; want true (already merged)")
	}
	if got := mustGetAutomationRun(t, d, run).EventJSON; got != before {
		t.Errorf("repeated merge of c110 rewrote event_json")
	}
	again, coalesced := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerEvent, EventCycle: "c110",
		EventJSON: eventPayload(t, []string{"c110"}, rawEvents(0, 1), 1, false)})
	if again != run || !coalesced {
		t.Errorf("enqueue of c110 = run %d coalesced %v; want run %d coalesced", again, coalesced, run)
	}
}

func TestMergeQueuedEvents_RefusesNonQueuedAndNonEvent(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "watch", 2)
	run, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerEvent, EventCycle: "A",
		EventJSON: eventPayload(t, []string{"A"}, rawEvents(0, 1), 1, false)})
	if !mustClaimAutomationRun(t, d, run) {
		t.Fatal("claim failed")
	}
	before := mustGetAutomationRun(t, d, run).EventJSON
	if mustMerge(t, d, run, "B", rawEvents(1, 1), 1, 100) {
		t.Error("merge into a running run = true")
	}
	if got := mustGetAutomationRun(t, d, run).EventJSON; got != before {
		t.Errorf("refused merge wrote event_json: %s", got)
	}
	manual, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
	if mustMerge(t, d, manual, "B", rawEvents(1, 1), 1, 100) {
		t.Error("merge into a queued manual run = true")
	}
	if got := mustGetAutomationRun(t, d, manual).EventJSON; got != "" {
		t.Errorf("refused merge wrote the manual run's event_json: %q", got)
	}
	_, err := d.MergeQueuedAutomationRunEvents(999, "B", nil, 1, 100)
	wantErrIs(t, "merge into a missing run", err, ErrAutomationRunNotFound)
}

func TestMergeQueuedEvents_KeepsQueueInvariants(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "watch", 1)
	run, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerEvent, EventCycle: "A",
		EventJSON: eventPayload(t, []string{"A"}, rawEvents(0, 1), 1, false)})
	if !mustMerge(t, d, run, "B", rawEvents(1, 1), 1, 100) {
		t.Fatal("merge refused")
	}
	if r := mustGetAutomationRun(t, d, run); r.EventCycle != "A" || r.Status != RunQueued {
		t.Errorf("run = event_cycle %q status %s; want A queued", r.EventCycle, r.Status)
	}
	var queued int
	if err := d.QueryRow(`SELECT COUNT(*) FROM automation_runs WHERE automation_id = ? AND status = 'queued'`, a).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 1 {
		t.Errorf("queued rows = %d; want 1", queued)
	}
	id, coalesced := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerEvent, EventCycle: "B"})
	wantCoalesced(t, "cycle B while queued", id, coalesced, run)
	if !mustClaimAutomationRun(t, d, run) {
		t.Fatal("claim failed")
	}
	mustFinishAutomationRun(t, d, run, RunFinish{Status: RunSucceeded}, nil)
	id, coalesced = mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerEvent, EventCycle: "B"})
	wantCoalesced(t, "cycle B after finish", id, coalesced, run)
	wantRowCount(t, d, "automation_runs", 1)
}

func TestEnqueue_AdvancesScheduleAtomically(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "daily", 1)
	due1, due2 := runTestNow.Add(-time.Hour), runTestNow
	next := runTestNow.Add(24 * time.Hour)
	mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerSchedule, ScheduledFor: &due1,
		AdvanceScheduleTo: &due1, NextRunAt: &due2, ExpectLastScheduledFor: mustGetAutomation(t, d, a).LastScheduledFor})
	_, coalesced := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerSchedule, ScheduledFor: &due2,
		AdvanceScheduleTo: &due2, NextRunAt: &next, ExpectLastScheduledFor: &due1})
	if !coalesced {
		t.Fatal("second schedule enqueue not coalesced")
	}
	got := mustGetAutomation(t, d, a)
	if !sameAutomationTime(got.LastScheduledFor, due2) || !sameAutomationTime(got.NextRunAt, next) {
		t.Errorf("schedule = (%v, %v); want (%v, %v)", got.LastScheduledFor, got.NextRunAt, due2, next)
	}
	_, _, err := d.EnqueueAutomationRun(EnqueueRequest{AutomationID: 999, Trigger: TriggerSchedule,
		AdvanceScheduleTo: &due2, Now: runTestNow})
	if err == nil {
		t.Error("enqueue for a missing automation succeeded")
	}
}

func TestEnqueue_ScheduleCompareAndSet(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "daily", 1)
	read := runTestNow.Add(-2 * time.Hour)
	moved := runTestNow.Add(-time.Minute) // a confirm stamped it after the read
	if err := d.SetAutomationSchedule(a, &moved, nil); err != nil {
		t.Fatal(err)
	}
	due := runTestNow
	_, _, err := d.EnqueueAutomationRun(EnqueueRequest{AutomationID: a, Trigger: TriggerSchedule, ScheduledFor: &due,
		AdvanceScheduleTo: &due, ExpectLastScheduledFor: &read, Now: runTestNow})
	if !errors.Is(err, ErrScheduleChanged) {
		t.Fatalf("enqueue with a stale schedule point = %v, want ErrScheduleChanged", err)
	}
	wantRowCount(t, d, "automation_runs", 0)
	if got := mustGetAutomation(t, d, a); !sameAutomationTime(got.LastScheduledFor, moved) {
		t.Errorf("last_scheduled_for = %v, want %v untouched", got.LastScheduledFor, moved)
	}
	// An expected NULL does not match a set value either.
	_, _, err = d.EnqueueAutomationRun(EnqueueRequest{AutomationID: a, Trigger: TriggerSchedule, ScheduledFor: &due,
		AdvanceScheduleTo: &due, Now: runTestNow})
	if !errors.Is(err, ErrScheduleChanged) {
		t.Fatalf("enqueue expecting NULL = %v, want ErrScheduleChanged", err)
	}
	wantRowCount(t, d, "automation_runs", 0)
}

func TestAuto05_OneActiveRunPerAutomation(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "digest", 1)
	r1, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
	r2, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerButton})
	if !mustClaimAutomationRun(t, d, r1) {
		t.Fatal("first claim lost")
	}
	if mustClaimAutomationRun(t, d, r2) {
		t.Fatal("second claim won while the first runs")
	}
	if err := d.SetAutomationRunWaiting(r1, WaitApproval); err != nil {
		t.Fatal(err)
	}
	if mustClaimAutomationRun(t, d, r2) {
		t.Fatal("second claim won while the first waits")
	}
	mustFinishAutomationRun(t, d, r1, RunFinish{Status: RunSucceeded}, nil)
	if !mustClaimAutomationRun(t, d, r2) {
		t.Fatal("second claim lost after the first finished")
	}
	r := wantAutomationRun(t, d, r2, RunRunning, "")
	got := []any{r.RecipeHash, r.RecipeSnapshot, r.BudgetTokens, r.BudgetMinutes, r.StartedAt != nil}
	if want := []any{"hash", "snapshot", 50000, 5, true}; !reflect.DeepEqual(got, want) {
		t.Errorf("claim snapshot = %v; want %v", got, want)
	}
	if mustClaimAutomationRun(t, d, r2) {
		t.Error("a running run was claimed again")
	}
	_, err := d.ClaimAutomationRun(999, "", "", 1, 1, runTestNow)
	wantErrIs(t, "claim of a missing run", err, ErrAutomationRunNotFound)
}

func TestAuto05_ConcurrencyN(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "fan", 3)
	for i, tr := range []string{TriggerManual, TriggerButton, TriggerSchedule, TriggerCatchUp} {
		id, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: tr})
		if got, want := mustClaimAutomationRun(t, d, id), i < 3; got != want {
			t.Errorf("claim %d = %v; want %v", i, got, want)
		}
	}
}

// openClaimRacers opens n extra connections to the file DB at path, one per
// racer, so the claims race across connections as two processes would.
func openClaimRacers(t *testing.T, path string, n int) []*DB {
	t.Helper()
	handles := make([]*DB, n)
	for i := range handles {
		h, err := OpenExistingRW(path, 10*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close() })
		handles[i] = h
	}
	return handles
}

func TestAuto05_ConcurrentClaimsOneWinner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchtower.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	a := seedRunAutomation(t, d, "race", 4)
	run, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})

	handles := openClaimRacers(t, path, 8)
	var (
		wg    sync.WaitGroup
		start = make(chan struct{})
		wins  = make([]bool, len(handles))
		errs  = make([]error, len(handles))
	)
	for i := range handles {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			wins[i], errs[i] = handles[i].ClaimAutomationRun(run, "hash", "snap", 50000, 5, runTestNow)
		}(i)
	}
	close(start)
	wg.Wait()
	winners := 0
	for i := range wins {
		if errs[i] != nil {
			t.Errorf("racer %d: %v", i, errs[i])
		}
		if wins[i] {
			winners++
		}
	}
	if winners != 1 {
		t.Errorf("winners = %d; want exactly 1", winners)
	}
	wantAutomationRun(t, d, run, RunRunning, "")
}

func TestAuto04_FinishCommitOnlyOnSuccess(t *testing.T) {
	d := openTestDB(t)
	a, prior := seedRunningAutomationRun(t, d)
	// A prior succeeded run left state and one output.
	mustFinishAutomationRun(t, d, prior, RunFinish{Status: RunSucceeded},
		&RunCommit{StateJSON: json.RawMessage(`{"seen":1}`), Outputs: []AutomationOutput{{Kind: "inbox", Title: "old", Body: "b"}}})
	before := readAutomationData(t, d, a)

	run, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
	mustClaimAutomationRun(t, d, run)
	commit := &RunCommit{StateJSON: json.RawMessage(`{"seen":2}`),
		Outputs: []AutomationOutput{{Kind: "inbox", Title: "new", Body: "b", Priority: "high"}, {Kind: "report", Title: "r", Body: "x"}}}

	err := d.FinishAutomationRun(run, RunFinish{Status: RunFailed, ErrorKind: ErrKindScript, Now: runTestNow}, commit)
	wantErrIs(t, "failed+commit", err, ErrCommitOnFailure)
	wantAutomationDataUnchanged(t, d, a, before)
	wantAutomationRun(t, d, run, RunRunning, "")

	// One transaction: an output write that fails after the state write rolls
	// the state, the earlier output and the run's own status back.
	broken := &RunCommit{StateJSON: json.RawMessage(`{"seen":99}`),
		Outputs: []AutomationOutput{{Kind: "inbox", Title: "first", Body: "b"}, {Kind: "bogus", Title: "t", Body: "b"}}}
	if err := d.FinishAutomationRun(run, RunFinish{Status: RunSucceeded, Now: runTestNow}, broken); err == nil {
		t.Fatal("finish with a CHECK-violating output kind succeeded")
	}
	wantAutomationDataUnchanged(t, d, a, before)
	wantAutomationRun(t, d, run, RunRunning, "")

	mustFinishAutomationRun(t, d, run, RunFinish{Status: RunSucceeded, Summary: "done"}, commit)
	wantCommittedRun(t, d, a, run)
}

// wantCommittedRun checks what TestAuto04_FinishCommitOnlyOnSuccess's
// succeeded finish committed.
func wantCommittedRun(t *testing.T, d *DB, a, run int64) {
	t.Helper()
	data := readAutomationData(t, d, a)
	if data.state != `{"seen":2}` || len(data.outputs) != 3 {
		t.Fatalf("after success: state %s, %d outputs; want {\"seen\":2} and 3", data.state, len(data.outputs))
	}
	inbox, err := d.ListAutomationOutputs("inbox", 1)
	if err != nil || len(inbox) != 1 {
		t.Fatalf("inbox outputs = %d, %v; want 1", len(inbox), err)
	}
	got := []any{inbox[0].Title, inbox[0].Priority, inbox[0].RunID, inbox[0].AutomationID}
	if want := []any{"new", "high", run, a}; !reflect.DeepEqual(got, want) {
		t.Errorf("newest inbox = %v; want %v", got, want)
	}
	reports, err := d.ListAutomationOutputs("report", 0)
	if err != nil || len(reports) != 1 || reports[0].Priority != "medium" {
		t.Errorf("reports = %+v, %v; want one with priority medium", reports, err)
	}
	r := wantAutomationRun(t, d, run, RunSucceeded, "")
	if r.Summary != "done" || r.FinishedAt == nil {
		t.Errorf("finished run = %+v", r)
	}
}

func TestFinish_RefusesForeignOutput(t *testing.T) {
	d := openTestDB(t)
	a, run := seedRunningAutomationRun(t, d)
	other := seedRunAutomation(t, d, "other", 1)
	before := readAutomationData(t, d, a)
	for name, o := range map[string]AutomationOutput{
		"foreign automation": {AutomationID: other, Kind: "inbox", Title: "t", Body: "b"},
		"foreign run":        {RunID: run + 100, Kind: "inbox", Title: "t", Body: "b"},
	} {
		c := &RunCommit{StateJSON: json.RawMessage(`{"x":1}`), Outputs: []AutomationOutput{{Kind: "report", Title: "ok", Body: "b"}, o}}
		if err := d.FinishAutomationRun(run, RunFinish{Status: RunSucceeded, Now: runTestNow}, c); err == nil {
			t.Errorf("%s: finish succeeded; want refused", name)
		}
		wantAutomationDataUnchanged(t, d, a, before)
		wantAutomationRun(t, d, run, RunRunning, "")
	}
	ok := &RunCommit{Outputs: []AutomationOutput{{AutomationID: a, RunID: run, Kind: "inbox", Title: "own", Body: "b"}}}
	mustFinishAutomationRun(t, d, run, RunFinish{Status: RunSucceeded}, ok)
	wantRowCount(t, d, "automation_outputs", 1)
}

func TestFinish_RefusesTerminalRun(t *testing.T) {
	d := openTestDB(t)
	a, run := seedRunningAutomationRun(t, d)
	if ok, err := d.CancelAutomationRun(run, runTestNow); err != nil || !ok {
		t.Fatalf("CancelAutomationRun = (%v, %v)", ok, err)
	}
	if ok, err := d.CancelAutomationRun(run, runTestNow); err != nil || ok {
		t.Errorf("second cancel = (%v, %v); want (false, nil)", ok, err)
	}
	before := readAutomationData(t, d, a)
	err := d.FinishAutomationRun(run, RunFinish{Status: RunSucceeded, Now: runTestNow},
		&RunCommit{StateJSON: json.RawMessage(`{"x":1}`), Outputs: []AutomationOutput{{Kind: "inbox", Title: "t", Body: "b"}}})
	wantErrIs(t, "finish after cancel", err, ErrRunNotActive)
	wantAutomationDataUnchanged(t, d, a, before)
	if before.state != `{}` {
		t.Errorf("state = %s; want {}", before.state)
	}
	wantAutomationRun(t, d, run, RunCancelled, ErrKindCancelled)
	err = d.FinishAutomationRun(999, RunFinish{Status: RunFailed, Now: runTestNow}, nil)
	wantErrIs(t, "finish of a missing run", err, ErrAutomationRunNotFound)
	if err := d.FinishAutomationRun(run, RunFinish{Status: RunRunning, Now: runTestNow}, nil); err == nil {
		t.Error("finish with a non-terminal status accepted")
	}
}

func TestCancelQueuedNotRunnable(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "digest", 1)
	run, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
	if err := d.CancelQueuedNotRunnable(run, runTestNow); err != nil {
		t.Fatal(err)
	}
	wantAutomationRun(t, d, run, RunCancelled, ErrKindNotRunnable)
	wantErrIs(t, "second cancel", d.CancelQueuedNotRunnable(run, runTestNow), ErrRunNotQueued)
}

// TestCancelQueuedBackgroundPaused_OnlyQueued: a queued run ends
// cancelled/cancelled with the paused text; a claimed one is left alone.
func TestCancelQueuedBackgroundPaused_OnlyQueued(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "digest", 2)
	run, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerSchedule})
	if err := d.CancelQueuedBackgroundPaused(run, runTestNow); err != nil {
		t.Fatal(err)
	}
	r := wantAutomationRun(t, d, run, RunCancelled, ErrKindCancelled)
	if r.Error != "Background AI is paused" || r.FinishedAt == nil {
		t.Fatalf("error = %q, finished_at = %v; want the paused text and a finish time", r.Error, r.FinishedAt)
	}
	wantErrIs(t, "second cancel", d.CancelQueuedBackgroundPaused(run, runTestNow), ErrRunNotQueued)

	running, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerEvent})
	mustClaimAutomationRun(t, d, running)
	wantErrIs(t, "claimed run", d.CancelQueuedBackgroundPaused(running, runTestNow), ErrRunNotQueued)
	wantAutomationRun(t, d, running, RunRunning, "")
	wantErrIs(t, "missing run", d.CancelQueuedBackgroundPaused(running+100, runTestNow), ErrAutomationRunNotFound)
}

func TestAuto08_RestartMarksInterrupted(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "digest", 4)
	running, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
	waiting, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerButton})
	queued, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerSchedule})
	mustClaimAutomationRun(t, d, running)
	mustClaimAutomationRun(t, d, waiting)
	if err := d.SetAutomationRunWaiting(waiting, WaitAsk); err != nil {
		t.Fatal(err)
	}
	if active, err := d.ListActiveAutomationRuns(); err != nil || len(active) != 2 {
		t.Fatalf("active = %d, %v; want 2", len(active), err)
	}
	if n, err := d.MarkInterruptedAutomationRuns(runTestNow); err != nil || n != 2 {
		t.Fatalf("MarkInterruptedAutomationRuns = (%d, %v); want 2", n, err)
	}
	for _, id := range []int64{running, waiting} {
		r := wantAutomationRun(t, d, id, RunFailed, ErrKindInterrupted)
		if r.WaitingReason != "" || r.FinishedAt == nil {
			t.Errorf("run %d reason %q finished_at %v", id, r.WaitingReason, r.FinishedAt)
		}
	}
	wantAutomationRun(t, d, queued, RunQueued, "")
	if next, err := d.NextQueuedAutomationRuns(10); err != nil || len(next) != 1 || next[0].ID != queued {
		t.Errorf("next queued = %+v, %v", next, err)
	}
}

// claimDryRunAt queues and claims a dry run of automation a started at started
// with a budget of budgetMinutes snapshotted on the run.
func claimDryRunAt(t *testing.T, d *DB, a int64, started time.Time, budgetMinutes int) int64 {
	t.Helper()
	run, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerDryRun})
	if ok, err := d.ClaimAutomationRun(run, "h", "s", 50000, budgetMinutes, started); err != nil || !ok {
		t.Fatalf("claim dry run = (%v, %v)", ok, err)
	}
	return run
}

func TestAuto08_RestartSparesLiveDryRun(t *testing.T) {
	d := openTestDB(t)
	// budget 5 minutes + 1 minute grace = a 6-minute deadline.
	live := claimDryRunAt(t, d, seedRunAutomation(t, d, "live", 1), runTestNow.Add(-2*time.Minute), 5)
	stale := claimDryRunAt(t, d, seedRunAutomation(t, d, "stale", 1), runTestNow.Add(-7*time.Minute), 5)
	// budget_minutes 0 on the run falls back to the automation's 5, so a run
	// started 3 minutes ago is still live (with 0 it would be past 0 + 1).
	fallback := claimDryRunAt(t, d, seedRunAutomation(t, d, "fallback", 1), runTestNow.Add(-3*time.Minute), 0)
	if n, err := d.MarkInterruptedAutomationRuns(runTestNow); err != nil || n != 1 {
		t.Fatalf("MarkInterruptedAutomationRuns = (%d, %v); want 1", n, err)
	}
	wantAutomationRun(t, d, live, RunRunning, "")
	wantAutomationRun(t, d, stale, RunFailed, ErrKindInterrupted)
	wantAutomationRun(t, d, fallback, RunRunning, "")
}

func TestNextQueued_SkipsDryRun(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "digest", 1)
	dry, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerDryRun})
	manual, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
	next, err := d.NextQueuedAutomationRuns(0)
	if err != nil || len(next) != 1 || next[0].ID != manual {
		t.Errorf("next queued = %+v, %v; want only the manual run %d", next, err, manual)
	}
	if !mustClaimAutomationRun(t, d, dry) {
		t.Error("the CLI could not claim its dry run by id")
	}
}

// TestRunEnd_ClosesOpenSteps: every way a run ends closes its open steps in
// the same transaction.
func TestRunEnd_ClosesOpenSteps(t *testing.T) {
	for name, end := range map[string]func(d *DB, run int64) error{
		"cancel": func(d *DB, run int64) error { _, err := d.CancelAutomationRun(run, runTestNow); return err },
		"expire": func(d *DB, run int64) error {
			return d.FinishAutomationRun(run, RunFinish{Status: RunExpired, ErrorKind: ErrKindExpired, Now: runTestNow}, nil)
		},
		"interrupt": func(d *DB, _ int64) error { _, err := d.MarkInterruptedAutomationRuns(runTestNow); return err },
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			_, run := seedRunningAutomationRun(t, d)
			done := mustAppendAutomationRunStep(t, d, run, "llm", "ok")
			if err := d.FinishAutomationRunStep(done, StepFinish{Status: "ok", Now: runTestNow}); err != nil {
				t.Fatal(err)
			}
			mustAppendAutomationRunStep(t, d, run, "tool", "proposed")
			if err := end(d, run); err != nil {
				t.Fatal(err)
			}
			wantStepsClosed(t, d, run, []string{"ok", "error"})
		})
	}
}

func wantStepsClosed(t *testing.T, d *DB, run int64, statuses []string) {
	t.Helper()
	steps, err := d.ListAutomationRunSteps(run)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range steps {
		got = append(got, s.Status)
		if s.FinishedAt == nil {
			t.Errorf("step %d still open", s.Seq)
		}
	}
	if !reflect.DeepEqual(got, statuses) {
		t.Errorf("step statuses = %v; want %v", got, statuses)
	}
}

// TestRunWriters_RefuseZeroTime: every writer that stamps a time refuses a
// zero one before writing.
func TestRunWriters_RefuseZeroTime(t *testing.T) {
	d := openTestDB(t)
	a, run := seedRunningAutomationRun(t, d)
	step := mustAppendAutomationRunStep(t, d, run, "llm", "ok")
	queued, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerButton})
	var zero time.Time
	for name, write := range map[string]func() error{
		"enqueue": func() error {
			_, _, err := d.EnqueueAutomationRun(EnqueueRequest{AutomationID: a, Trigger: TriggerSchedule})
			return err
		},
		"claim":         func() error { _, err := d.ClaimAutomationRun(queued, "h", "s", 1, 1, zero); return err },
		"cancel queued": func() error { return d.CancelQueuedNotRunnable(queued, zero) },
		"cancel":        func() error { _, err := d.CancelAutomationRun(run, zero); return err },
		"finish":        func() error { return d.FinishAutomationRun(run, RunFinish{Status: RunFailed}, nil) },
		"interrupt":     func() error { _, err := d.MarkInterruptedAutomationRuns(zero); return err },
		"append step": func() error {
			_, err := d.AppendAutomationRunStep(AutomationRunStep{RunID: run, Kind: "llm", Status: "ok"})
			return err
		},
		"finish step": func() error { return d.FinishAutomationRunStep(step, StepFinish{Status: "ok"}) },
	} {
		if err := write(); err == nil {
			t.Errorf("%s with a zero time accepted", name)
		}
	}
	wantAutomationRun(t, d, run, RunRunning, "")
	wantAutomationRun(t, d, queued, RunQueued, "")
	wantRowCount(t, d, "automation_run_steps", 1)
	wantStepsOpen(t, d, run)
}

func wantStepsOpen(t *testing.T, d *DB, run int64) {
	t.Helper()
	steps, err := d.ListAutomationRunSteps(run)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range steps {
		if s.FinishedAt != nil {
			t.Errorf("step %d finished; want open", s.Seq)
		}
	}
}

func TestRunWaiting_ReasonChangeWhileWaiting(t *testing.T) {
	d := openTestDB(t)
	_, run := seedRunningAutomationRun(t, d)
	if err := d.AddAutomationRunUsage(run, RunUsage{ActiveMS: 1500}); err != nil {
		t.Fatal(err)
	}
	for _, reason := range []string{WaitApp, WaitSession} {
		if err := d.SetAutomationRunWaiting(run, reason); err != nil {
			t.Fatal(err)
		}
	}
	r := wantAutomationRun(t, d, run, RunWaiting, "")
	if r.WaitingReason != WaitSession || r.ActiveMS != 1500 {
		t.Errorf("run reason %q active %d; want session/1500", r.WaitingReason, r.ActiveMS)
	}
	if err := d.SetAutomationRunWaiting(run, WaitNone); err == nil {
		t.Error("empty waiting reason accepted")
	}
	if err := d.ResumeAutomationRun(run); err != nil {
		t.Fatal(err)
	}
	if r := wantAutomationRun(t, d, run, RunRunning, ""); r.WaitingReason != "" {
		t.Errorf("resumed reason = %q", r.WaitingReason)
	}
	wantErrIs(t, "resume of a running run", d.ResumeAutomationRun(run), ErrRunNotActive)
	mustFinishAutomationRun(t, d, run, RunFinish{Status: RunSucceeded}, nil)
	wantErrIs(t, "waiting on a succeeded run", d.SetAutomationRunWaiting(run, WaitSession), ErrRunNotActive)
	wantErrIs(t, "waiting on a missing run", d.SetAutomationRunWaiting(999, WaitAsk), ErrAutomationRunNotFound)
}

func TestSteps_MarkIsNonFinal(t *testing.T) {
	d := openTestDB(t)
	_, run := seedRunningAutomationRun(t, d)
	id := mustAppendAutomationRunStep(t, d, run, "tool", "proposed")
	if err := d.MarkAutomationRunStep(id, "waiting", StepFinish{ActionID: 7}); err != nil {
		t.Fatal(err)
	}
	wantStep(t, d, run, []any{"waiting", int64(7), int64(0), false, ""})
	if err := d.FinishAutomationRunStep(id, StepFinish{Status: "applied", ResultSummary: "ok", Now: runTestNow}); err != nil {
		t.Fatal(err)
	}
	wantStep(t, d, run, []any{"applied", int64(7), int64(0), true, "ok"})
	wantErrIs(t, "mark after finish", d.MarkAutomationRunStep(id, "waiting", StepFinish{}), ErrStepFinished)
	wantErrIs(t, "second finish", d.FinishAutomationRunStep(id, StepFinish{Status: "ok", Now: runTestNow}), ErrStepFinished)
	wantErrIs(t, "mark of a missing step", d.MarkAutomationRunStep(999, "waiting", StepFinish{}), ErrAutomationRunStepNotFound)
}

func TestSteps_MarkKeepsTheSummaryItIsNotGiven(t *testing.T) {
	d := openTestDB(t)
	_, run := seedRunningAutomationRun(t, d)
	id := mustAppendAutomationRunStep(t, d, run, "session", "waiting")
	for _, summary := range []string{`{"raw_reads":[]}`, ""} {
		if err := d.MarkAutomationRunStep(id, "waiting", StepFinish{ResultSummary: summary}); err != nil {
			t.Fatal(err)
		}
		wantStep(t, d, run, []any{"waiting", int64(0), int64(0), false, `{"raw_reads":[]}`})
	}
}

func TestSteps_FinishWritesPermissionOnlyWhenSet(t *testing.T) {
	d := openTestDB(t)
	_, run := seedRunningAutomationRun(t, d)
	kept, err := d.AppendAutomationRunStep(AutomationRunStep{RunID: run, Kind: "tool", Status: "ok",
		Permission: "jira:read@PAY", StartedAt: runTestNow})
	if err != nil {
		t.Fatal(err)
	}
	set := mustAppendAutomationRunStep(t, d, run, "tool", "ok")
	if err := d.FinishAutomationRunStep(kept, StepFinish{Status: "ok", Now: runTestNow}); err != nil {
		t.Fatal(err)
	}
	if err := d.FinishAutomationRunStep(set, StepFinish{Status: "denied", Permission: "jira:read@OPS", Now: runTestNow}); err != nil {
		t.Fatal(err)
	}
	steps, err := d.ListAutomationRunSteps(run)
	if err != nil || len(steps) != 2 {
		t.Fatalf("steps = %d, %v", len(steps), err)
	}
	if steps[0].Permission != "jira:read@PAY" || steps[1].Permission != "jira:read@OPS" {
		t.Errorf("permissions = %q, %q", steps[0].Permission, steps[1].Permission)
	}
}

// wantStep checks the run's only step as [status, action_id, ask_id, finished, result_summary].
func wantStep(t *testing.T, d *DB, run int64, want []any) {
	t.Helper()
	steps, err := d.ListAutomationRunSteps(run)
	if err != nil || len(steps) != 1 {
		t.Fatalf("steps = %d, %v; want 1", len(steps), err)
	}
	s := steps[0]
	if got := []any{s.Status, s.ActionID, s.AskID, s.FinishedAt != nil, s.ResultSummary}; !reflect.DeepEqual(got, want) {
		t.Errorf("step = %v; want %v", got, want)
	}
}

func TestSteps_SeqIsDenseAndOrdered(t *testing.T) {
	d := openTestDB(t)
	_, run := seedRunningAutomationRun(t, d)
	var ids []int64
	for _, kind := range []string{"llm", "tool", "log"} {
		ids = append(ids, mustAppendAutomationRunStep(t, d, run, kind, "ok"))
	}
	cost := 0.02
	if err := d.FinishAutomationRunStep(ids[0], StepFinish{Status: "ok", InputTokens: 120, OutputTokens: 30,
		TokensEstimated: true, ReportedCostUSD: &cost, DurationMS: 900, Now: runTestNow}); err != nil {
		t.Fatal(err)
	}
	steps, err := d.ListAutomationRunSteps(run)
	if err != nil || len(steps) != 3 {
		t.Fatalf("steps = %d, %v", len(steps), err)
	}
	var gotSeq []int
	var gotIDs []int64
	for _, s := range steps {
		gotSeq, gotIDs = append(gotSeq, s.Seq), append(gotIDs, s.ID)
	}
	if !reflect.DeepEqual(gotSeq, []int{1, 2, 3}) || !reflect.DeepEqual(gotIDs, ids) {
		t.Errorf("seq = %v ids = %v; want [1 2 3] %v", gotSeq, gotIDs, ids)
	}
	s := steps[0]
	got := []any{s.InputTokens, s.OutputTokens, s.TokensEstimated, s.DurationMS, s.ReportedCostUSD != nil && *s.ReportedCostUSD == cost}
	if want := []any{int64(120), int64(30), true, int64(900), true}; !reflect.DeepEqual(got, want) {
		t.Errorf("finished llm step = %v; want %v", got, want)
	}
	if empty, err := d.ListAutomationRunSteps(999); err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("steps of a missing run = %v, %v; want empty non-nil", empty, err)
	}
}

func TestEventPayload_MarshalsEmptyArrays(t *testing.T) {
	b, err := json.Marshal(AutomationEventPayload{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(b), `{"cycles":[],"events":[],"count":0,"truncated":false}`; got != want {
		t.Errorf("payload = %s; want %s", got, want)
	}
	full := AutomationEventPayload{Cycles: []string{"c1"}, Events: []json.RawMessage{json.RawMessage(`{"channel":"releases"}`)}, Count: 3, Truncated: true}
	b, err = json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var back AutomationEventPayload
	if err := json.Unmarshal(b, &back); err != nil || !reflect.DeepEqual(back, full) {
		t.Errorf("round trip = %+v, %v; want %+v", back, err, full)
	}
}

func TestAddAutomationRunUsage_Accumulates(t *testing.T) {
	d := openTestDB(t)
	_, run := seedRunningAutomationRun(t, d)
	cost := 0.5
	for _, u := range []RunUsage{
		{InputTokens: 10, OutputTokens: 5},
		{InputTokens: 1, OutputTokens: 1, Estimated: true, ReportedCostUSD: &cost, ActiveMS: 40},
		{InputTokens: 1, ReportedCostUSD: &cost},
	} {
		if err := d.AddAutomationRunUsage(run, u); err != nil {
			t.Fatal(err)
		}
	}
	r := mustGetAutomationRun(t, d, run)
	got := []any{r.InputTokens, r.OutputTokens, r.TokensEstimated, r.ActiveMS, r.ReportedCostUSD != nil && *r.ReportedCostUSD == 1.0}
	if want := []any{int64(12), int64(6), true, int64(40), true}; !reflect.DeepEqual(got, want) {
		t.Errorf("usage = %v; want %v", got, want)
	}
	wantErrIs(t, "usage on a missing run", d.AddAutomationRunUsage(999, RunUsage{}), ErrAutomationRunNotFound)
}

func TestListAutomationRuns_NewestFirstNeverNil(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "digest", 1)
	first, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
	second, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerButton})
	runs, err := d.ListAutomationRuns(a, 0)
	if err != nil || len(runs) != 2 || runs[0].ID != second || runs[1].ID != first {
		t.Errorf("ListAutomationRuns = %+v, %v; want [%d %d]", runs, err, second, first)
	}
	if runs[0].ReportedCostUSD != nil {
		t.Errorf("unreported cost = %v; want nil", *runs[0].ReportedCostUSD)
	}
	if runs, err := d.ListAutomationRuns(12345, 5); err != nil || runs == nil || len(runs) != 0 {
		t.Errorf("runs of a missing automation = %v, %v; want empty non-nil", runs, err)
	}
}

func TestMarkStaleDryRuns_EndsOnlyDryRunsPastDeadline(t *testing.T) {
	d := openTestDB(t)
	live := claimDryRunAt(t, d, seedRunAutomation(t, d, "live", 1), runTestNow.Add(-2*time.Minute), 5)
	stale := claimDryRunAt(t, d, seedRunAutomation(t, d, "stale", 1), runTestNow.Add(-7*time.Minute), 5)
	_, running := seedRunningAutomationRun(t, d) // a non-dry run is never the sweep's
	if _, err := d.AppendAutomationRunStep(AutomationRunStep{RunID: stale, Seq: 1, Kind: "llm", Name: "light",
		Status: "ok", StartedAt: runTestNow.Add(-6 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if n, err := d.MarkStaleDryRuns(runTestNow); err != nil || n != 1 {
		t.Fatalf("MarkStaleDryRuns = (%d, %v); want 1", n, err)
	}
	wantAutomationRun(t, d, live, RunRunning, "")
	wantAutomationRun(t, d, running, RunRunning, "")
	wantAutomationRun(t, d, stale, RunFailed, ErrKindInterrupted)
	steps, err := d.ListAutomationRunSteps(stale)
	if err != nil || len(steps) != 1 || steps[0].FinishedAt == nil || steps[0].Status != "error" {
		t.Fatalf("stale run steps = %+v, %v; want one closed error step", steps, err)
	}
	if n, err := d.MarkStaleDryRuns(runTestNow); err != nil || n != 0 {
		t.Fatalf("second MarkStaleDryRuns = (%d, %v); want 0", n, err)
	}
	if _, err := d.MarkStaleDryRuns(time.Time{}); err == nil {
		t.Fatal("MarkStaleDryRuns(zero time) succeeded; want a refusal")
	}
}

func TestFinish_AddsActiveMS(t *testing.T) {
	d := openTestDB(t)
	_, run := seedRunningAutomationRun(t, d)
	if err := d.AddAutomationRunUsage(run, RunUsage{ActiveMS: 100}); err != nil {
		t.Fatal(err)
	}
	mustFinishAutomationRun(t, d, run, RunFinish{Status: RunFailed, ErrorKind: ErrKindScript, ActiveMS: 2500}, nil)
	if got := mustGetAutomationRun(t, d, run).ActiveMS; got != 2600 {
		t.Fatalf("active_ms = %d; want 2600", got)
	}
}

func TestResumeIfSlot_WaitsForAFreeRunningSlot(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "digest", 4)
	waiting, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
	running, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerButton})
	mustClaimAutomationRun(t, d, waiting)
	mustClaimAutomationRun(t, d, running)
	if err := d.SetAutomationRunWaiting(waiting, WaitApproval); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.ResumeAutomationRunIfSlot(waiting, 1); err != nil || ok {
		t.Fatalf("resume with the only slot taken = (%v, %v); want (false, nil)", ok, err)
	}
	wantAutomationRun(t, d, waiting, RunWaiting, "")
	if ok, err := d.ResumeAutomationRunIfSlot(waiting, 2); err != nil || !ok {
		t.Fatalf("resume with a free slot = (%v, %v); want (true, nil)", ok, err)
	}
	wantAutomationRun(t, d, waiting, RunRunning, "")
	if _, err := d.ResumeAutomationRunIfSlot(waiting, 2); !errors.Is(err, ErrRunNotActive) {
		t.Fatalf("resume of a running run = %v; want ErrRunNotActive", err)
	}
}

func TestClaimWithin_HonoursTheGlobalRunningBound(t *testing.T) {
	d := openTestDB(t)
	_, _ = seedRunningAutomationRun(t, d) // one run of another automation is running
	a := seedRunAutomation(t, d, "second", 1)
	run, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
	if ok, err := d.ClaimAutomationRunWithin(run, "h", "s", 50000, 5, 1, runTestNow); err != nil || ok {
		t.Fatalf("claim at the global bound = (%v, %v); want (false, nil)", ok, err)
	}
	wantAutomationRun(t, d, run, RunQueued, "")
	if ok, err := d.ClaimAutomationRunWithin(run, "h", "s", 50000, 5, 2, runTestNow); err != nil || !ok {
		t.Fatalf("claim under the global bound = (%v, %v); want (true, nil)", ok, err)
	}
}

func TestAutomationRunSnapshots_OnePerRecipe(t *testing.T) {
	d := openTestDB(t)
	a, other := seedRunAutomation(t, d, "one", 1), seedRunAutomation(t, d, "two", 1)
	ran := func(automation int64, trigger, hash, snapshot string) int64 {
		t.Helper()
		run, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: automation, Trigger: trigger})
		if ok, err := d.ClaimAutomationRun(run, hash, snapshot, 50000, 5, runTestNow); err != nil || !ok {
			t.Fatalf("claim = (%v, %v)", ok, err)
		}
		mustFinishAutomationRun(t, d, run, RunFinish{Status: RunSucceeded, Now: runTestNow}, nil)
		return run
	}
	want := func(what string, exceptRun int64, want ...string) {
		t.Helper()
		got, err := d.AutomationRunSnapshots(a, exceptRun)
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q; want %q", what, got, want)
		}
	}
	want("never ran", 0)
	ran(a, TriggerManual, "h1", "first")
	ran(a, TriggerManual, "h1", "first, another script")
	ran(a, TriggerManual, "h2", "")
	last := ran(a, TriggerManual, "h3", "third")
	ran(a, TriggerDryRun, "h4", "a dry run")
	ran(other, TriggerManual, "h5", "another automation")
	mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual}) // not claimed
	want("all runs", 0, "", "first, another script", "third")
	want("but one", last, "", "first, another script")

	if plan := explainDetails(t, d, automationRunSnapshotsSQL, a, 0); !strings.Contains(plan,
		"SEARCH automation_runs USING INDEX idx_automation_runs_automation_status (automation_id=?)") ||
		!strings.Contains(plan, "SEARCH automation_runs USING INTEGER PRIMARY KEY (rowid=?)") {
		t.Errorf("query plan:\n%s\nwant the automation's own runs, then a snapshot per recipe", plan)
	}
}

func TestListAutomationOutputsSince_NewestFirstNamedLimitedAndCounted(t *testing.T) {
	d := openTestDB(t)
	named, run := seedRunningAutomationRun(t, d) // name "Acme digest"
	unnamed := seedRunAutomation(t, d, "nameless", 1)
	if _, err := d.Exec(`UPDATE automations SET name = '' WHERE id = ?`, unnamed); err != nil {
		t.Fatal(err)
	}
	unnamedRun, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: unnamed, Trigger: TriggerManual})
	since := runTestNow.Add(-time.Hour)
	insert := func(a, r int64, kind, title, body string, at time.Time) {
		t.Helper()
		if _, err := d.Exec(`INSERT INTO automation_outputs (automation_id, run_id, kind, title, body, created_at)
			VALUES (?, ?, ?, ?, ?, ?)`, a, r, kind, title, body, formatAutomationTime(at)); err != nil {
			t.Fatal(err)
		}
	}
	insert(named, run, "briefing", "before", "b", since.Add(-time.Second))
	insert(named, run, "briefing", "at", "b", since)
	insert(unnamed, unnamedRun, "briefing", "later", "ёжик-long-body", since.Add(20*time.Minute))
	insert(named, run, "briefing", "middle", "b", since.Add(10*time.Minute))
	insert(named, run, "inbox", "other kind", "b", since.Add(5*time.Minute))

	got, total, err := d.ListAutomationOutputsSince("briefing", since, 2, 4)
	if err != nil {
		t.Fatalf("ListAutomationOutputsSince: %v", err)
	}
	var titles, names, bodies []string
	for _, o := range got {
		titles = append(titles, o.Title)
		names = append(names, o.AutomationName)
		bodies = append(bodies, o.Body)
	}
	if want := []string{"later", "middle"}; !reflect.DeepEqual(titles, want) {
		t.Errorf("titles = %v; want %v (newest first, kind-filtered, limited)", titles, want)
	}
	if total != 3 {
		t.Errorf("total = %d; want 3 (every matching row, since inclusive, not just the limited page)", total)
	}
	if want := []string{"nameless", "Acme digest"}; !reflect.DeepEqual(names, want) {
		t.Errorf("names = %v; want %v (an empty name falls back to the slug)", names, want)
	}
	if want := []string{"ёжик", "b"}; !reflect.DeepEqual(bodies, want) {
		t.Errorf("bodies = %v; want %v (cut to maxBodyChars characters)", bodies, want)
	}

	none, total, err := d.ListAutomationOutputsSince("report", since, 10, 100)
	if err != nil || none == nil || len(none) != 0 || total != 0 {
		t.Errorf("no rows = (%v, %d, %v); want an empty, non-nil slice and 0", none, total, err)
	}
}
