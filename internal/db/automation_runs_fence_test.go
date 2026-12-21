package db

import (
	"database/sql"
	"errors"
	"testing"
	"time"
)

// TestAOHFinishFenceRefusesUnderTheLock (Task 21, AOH spec §6.1): a finish
// whose Fence refuses — asked once, with the write lock held — writes
// nothing: the run stays active, no card, no state; the error carries the
// fence's. A Fence that passes finishes as usual.
func TestAOHFinishFenceRefusesUnderTheLock(t *testing.T) {
	d := openTestDB(t)
	a, run := seedRunningAutomationRun(t, d)
	before := readAutomationData(t, d, a)
	moved := errors.New("the writer lease moved")
	calls := 0
	f := RunFinish{Status: RunFailed, ErrorKind: ErrKindBackend, Error: "x", ActiveMS: 5, Now: runTestNow,
		Card:  &AutomationOutput{Kind: "inbox", Title: "t", Body: "b"},
		Fence: func() error { calls++; return moved }}
	err := d.FinishAutomationRun(run, f, nil)
	wantErrIs(t, "fenced finish", err, moved)
	if calls != 1 {
		t.Errorf("fence asked %d times; want 1", calls)
	}
	wantAutomationDataUnchanged(t, d, a, before)
	if r := wantAutomationRun(t, d, run, RunRunning, ""); r.ActiveMS != 0 {
		t.Errorf("active_ms = %d after a fenced finish; want 0", r.ActiveMS)
	}

	f.Fence = func() error { calls++; return nil }
	mustFinishAutomationRun(t, d, run, f, nil)
	wantAutomationRun(t, d, run, RunFailed, ErrKindBackend)
	wantRowCount(t, d, "automation_outputs", 1)
}

// TestAuto04_FinishCardWithTheEnd (Task 21, ask #2590): a failed finish's Card
// is written in the finish's transaction — once, however often the end is
// written; a card that cannot be written rolls the end back with it; a
// card is refused on a succeeded finish and as a living output.
func TestAuto04_FinishCardWithTheEnd(t *testing.T) {
	d := openTestDB(t)
	a, run := seedRunningAutomationRun(t, d)
	before := readAutomationData(t, d, a)
	end := RunFinish{Status: RunFailed, ErrorKind: ErrKindBackend, Error: "x", Now: runTestNow}

	broken := end
	broken.Card = &AutomationOutput{Kind: "bogus", Title: "t", Body: "b"}
	if err := d.FinishAutomationRun(run, broken, nil); err == nil {
		t.Fatal("finish with a CHECK-violating card succeeded")
	}
	wantAutomationDataUnchanged(t, d, a, before)
	wantAutomationRun(t, d, run, RunRunning, "")

	for name, f := range map[string]RunFinish{
		"succeeded": {Status: RunSucceeded, Now: runTestNow, Card: &AutomationOutput{Kind: "inbox", Title: "t", Body: "b"}},
		"living":    {Status: RunFailed, Now: runTestNow, Card: &AutomationOutput{Kind: "inbox", Title: "t", Body: "b", OutputKey: "k", ContentHash: "h"}},
	} {
		wantErrIs(t, name, d.FinishAutomationRun(run, f, nil), ErrInvalidRunFinish)
		wantAutomationRun(t, d, run, RunRunning, "")
	}

	card := end
	card.Card = &AutomationOutput{Kind: "inbox", Title: "Card", Body: "b", Actions: []InboxAction{{Kind: InboxActionLink, Label: "Go", Open: "watchtower-nav://x", Primary: true}}}
	mustFinishAutomationRun(t, d, run, card, nil)
	wantErrIs(t, "second end", d.FinishAutomationRun(run, card, nil), ErrRunNotActive)
	wantRowCount(t, d, "automation_outputs", 1)
	outs, err := d.ListAutomationOutputs("inbox", 0)
	if err != nil || len(outs) != 1 {
		t.Fatalf("inbox = %d, %v; want 1", len(outs), err)
	}
	if o := outs[0]; o.RunID != run || o.AutomationID != a || o.Title != "Card" || len(o.Actions) != 1 || o.Actions[0].Open != "watchtower-nav://x" {
		t.Errorf("card = %+v", o)
	}
	if got := readAutomationData(t, d, a); got.state != before.state {
		t.Errorf("state = %s; the card's finish must leave it %s", got.state, before.state)
	}
}

// TestAOHFinishSystemCardUnderAReservedKeyIsLiving (Task 21 fix round 3,
// F5): a finish's Card may carry a key in the reserved system namespace
// (SystemOutputKeyPrefix): it is then a living card, upserted on
// (automation, key), so the next run's end rewrites it instead of adding
// another. A key outside that namespace stays refused (TestAuto04_…), as
// does a keyed card without a content hash.
func TestAOHFinishSystemCardUnderAReservedKeyIsLiving(t *testing.T) {
	d := openTestDB(t)
	a, first := seedRunningAutomationRun(t, d)
	key := SystemOutputKeyPrefix + "connection_unavailable:github"
	card := func() *AutomationOutput {
		return &AutomationOutput{Kind: "inbox", Title: "t", Body: "b", OutputKey: key, ContentHash: "h"}
	}
	noHash := card()
	noHash.ContentHash = ""
	wantErrIs(t, "no hash", d.FinishAutomationRun(first, RunFinish{Status: RunFailed, Now: runTestNow, Card: noHash}, nil), ErrInvalidRunFinish)

	mustFinishAutomationRun(t, d, first, RunFinish{Status: RunFailed, ErrorKind: ErrKindBackend, Card: card()}, nil)
	second, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
	if !mustClaimAutomationRun(t, d, second) {
		t.Fatal("claim lost")
	}
	mustFinishAutomationRun(t, d, second, RunFinish{Status: RunFailed, ErrorKind: ErrKindBackend, Card: card()}, nil)
	outs, err := d.ListAutomationOutputs("inbox", 0)
	if err != nil || len(outs) != 1 {
		t.Fatalf("inbox = %d, %v; want the one living card", len(outs), err)
	}
	if outs[0].OutputKey != key || outs[0].RunID != second {
		t.Errorf("card = key %q run %d; want key %q of run %d", outs[0].OutputKey, outs[0].RunID, key, second)
	}
}

// TestAOHCancelFenceRefusesUnderTheLock (Task 21 fix round 3, codex P2
// #5): CancelAutomationRunFenced asks the fence inside its transaction,
// before any write: a refusal leaves the run and its open step as they
// were and comes back wrapped; a nil fence or one that passes cancels.
func TestAOHCancelFenceRefusesUnderTheLock(t *testing.T) {
	d := openTestDB(t)
	_, run := seedRunningAutomationRun(t, d)
	step := mustAppendAutomationRunStep(t, d, run, "session", "waiting")
	errMoved := errors.New("lease moved")
	asked := 0
	ok, err := d.CancelAutomationRunFenced(run, runTestNow, func() error { asked++; return errMoved })
	if ok || !errors.Is(err, errMoved) || asked != 1 {
		t.Fatalf("fenced cancel = %v, %v (asked %d); want the fence's refusal, asked once", ok, err, asked)
	}
	r, err := d.GetAutomationRun(run)
	if err != nil || r.Status != RunRunning {
		t.Fatalf("run = %+v, %v; want still running", r, err)
	}
	var stepStatus string
	if err := d.QueryRow(`SELECT status FROM automation_run_steps WHERE id = ?`, step).Scan(&stepStatus); err != nil || stepStatus != "waiting" {
		t.Fatalf("step = %q, %v; want still waiting", stepStatus, err)
	}
	ok, err = d.CancelAutomationRunFenced(run, runTestNow, func() error { return nil })
	if !ok || err != nil {
		t.Fatalf("passing fence = %v, %v; want cancelled", ok, err)
	}
}

// TestAOHSystemCardClosedBeforeTheRunReopens (Task 21 fix round 4): a
// system living card the owner closed (Done or Dismiss) before a run
// started comes back open and unread when that run ends with it again, so
// a later failure is never silent; a repeat while the card is still open
// keeps one card and its read state (no flood); a card closed while the
// run was going stays closed. A recipe's own living card keeps its rule
// (a same-hash rewrite keeps done/dismissed).
func TestAOHSystemCardClosedBeforeTheRunReopens(t *testing.T) {
	d := openTestDB(t)
	a := seedRunAutomation(t, d, "digest", 1)
	key := SystemOutputKeyPrefix + "connection_unavailable:github"
	at := func(m int) time.Time { return runTestNow.Add(time.Duration(m) * time.Minute) }
	// endAt claims a new run at start and ends it at start+1 with the card.
	endAt := func(start int) {
		t.Helper()
		run, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
		if ok, err := d.ClaimAutomationRun(run, "hash", "snapshot", 50000, 5, at(start)); err != nil || !ok {
			t.Fatalf("claim %d = %v, %v", run, ok, err)
		}
		mustFinishAutomationRun(t, d, run, RunFinish{Status: RunFailed, ErrorKind: ErrKindBackend, Now: at(start + 1),
			Card: &AutomationOutput{Kind: "inbox", Title: "t", Body: "b", OutputKey: key, ContentHash: "h"}}, nil)
	}
	stamp := func(name string, m int, f func(*sql.Tx, int64, string, time.Time) (bool, error)) {
		t.Helper()
		var id int64
		if err := d.QueryRow(`SELECT id FROM automation_outputs WHERE output_key = ?`, key).Scan(&id); err != nil {
			t.Fatal(err)
		}
		tx, err := d.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := f(tx, id, "h", at(m)); err != nil || !ok {
			t.Fatalf("%s = %v, %v", name, ok, err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	wantCard := func(name string, open, read bool) {
		t.Helper()
		wantRowCount(t, d, "automation_outputs", 1)
		var closed, isRead bool
		if err := d.QueryRow(`SELECT done_at IS NOT NULL OR dismissed_at IS NOT NULL, read_at IS NOT NULL
			FROM automation_outputs WHERE output_key = ?`, key).Scan(&closed, &isRead); err != nil {
			t.Fatal(err)
		}
		if closed == open || isRead != read {
			t.Errorf("%s: card closed=%v read=%v; want open=%v read=%v", name, closed, isRead, open, read)
		}
	}

	endAt(0)
	wantCard("first end", true, false)
	stamp("read", 2, MarkOutputReadTx)
	endAt(3) // a repeat while open: one card, still read
	wantCard("repeat while open", true, true)

	stamp("done", 5, MarkOutputDoneTx)
	endAt(6)
	wantCard("end after Done", true, false)
	// Reopened at the top of the feed: changed_at moves to that end.
	var changed string
	if err := d.QueryRow(`SELECT changed_at FROM automation_outputs WHERE output_key = ?`, key).Scan(&changed); err != nil {
		t.Fatal(err)
	}
	if want := formatAutomationTime(at(7)); changed != want {
		t.Errorf("reopened card changed_at = %q; want %q (the reopening end)", changed, want)
	}

	stamp("dismiss", 8, DismissOutputTx)
	endAt(9)
	wantCard("end after Dismiss", true, false)

	// Closed while the run was going: that run's end does not reopen it.
	run, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a, Trigger: TriggerManual})
	if ok, err := d.ClaimAutomationRun(run, "hash", "snapshot", 50000, 5, at(11)); err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	stamp("done during the run", 12, MarkOutputDoneTx)
	mustFinishAutomationRun(t, d, run, RunFinish{Status: RunFailed, ErrorKind: ErrKindBackend, Now: at(13),
		Card: &AutomationOutput{Kind: "inbox", Title: "t", Body: "b", OutputKey: key, ContentHash: "h"}}, nil)
	wantCard("closed during the run", false, false)
}
