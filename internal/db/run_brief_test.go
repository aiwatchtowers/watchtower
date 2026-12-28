package db

import (
	"database/sql"
	"testing"
	"time"
)

// The claim is the run's: it outlives the run mark and a move to another
// conversation, the agents that have none keep their stored value, and a
// row that runs another conversation takes no claim.
func TestClaimRunBrief(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "codex", codexTestUUID)
	turns := func() string {
		t.Helper()
		var s sql.NullString
		if err := d.QueryRow(`SELECT agent_turns FROM terminal_sessions WHERE id = ?`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s.String
	}
	claim := func(want bool, sid, run string, newConversation bool) {
		t.Helper()
		seen, err := d.RunBriefClaim(id)
		if err != nil {
			t.Fatal(err)
		}
		if sid == codexTestUUID || sid == codexOtherUUID {
			if free := !seen.Covers(run, sid, newConversation); free != want {
				t.Fatalf("read as free=%v, want %v (%q)", free, want, seen)
			}
		}
		got, err := d.ClaimRunBrief(id, pid, sid, run, newConversation)
		if err != nil || got != want {
			t.Fatalf("claimed=%v err=%v, want %v (%s)", got, err, want, turns())
		}
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	stamp := AgentStateStamp(now)
	mark := func(sid string, at time.Time) {
		t.Helper()
		if ok, err := d.MarkTerminalAgentRun(id, pid, sid, at, ""); err != nil || !ok {
			t.Fatalf("mark: %v %v", ok, err)
		}
	}

	mark(codexTestUUID, now)
	if want := `{"since":"` + stamp + `"}`; turns() != want {
		t.Fatalf("no claim: %s, want %s", turns(), want)
	}
	claim(false, "someone-else", "r1", true)
	claim(false, codexTestUUID, "", false) // no run known: only a new conversation
	claim(true, codexTestUUID, "r1", false)
	claim(false, codexTestUUID, "r1", false)
	claim(false, codexTestUUID, "r1", true)
	claim(true, codexTestUUID, "r2", false)

	if ok, err := d.SwitchTerminalAgentSessionID(id, pid, codexOtherUUID); err != nil || !ok {
		t.Fatalf("switch: %v %v", ok, err)
	}
	mark(codexOtherUUID, now.Add(time.Second))
	if _, err := d.RecordTerminalAgentTurn(id, pid, codexOtherUUID, "kid", true, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	claim(false, codexOtherUUID, "r2", false)
	claim(true, codexOtherUUID, "r2", true)
	claim(false, codexOtherUUID, "r2", true)
	claim(false, codexOtherUUID, "r2", false)

	if _, err := d.Exec(`UPDATE terminal_sessions SET agent_turns = 'not json' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	claim(true, codexOtherUUID, "r2", false)
}

// A conversation that began in the run is owed its brief until it has it,
// whichever conversation had the run's; the debt is that run's alone.
func TestRunBriefOwed(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "codex", codexTestUUID)
	now := time.Now().UTC().Truncate(time.Millisecond)
	const third = "0198c0de-0000-7000-8000-000000000003"
	begin := func(sid, run string) {
		t.Helper()
		now = now.Add(time.Second)
		if err := d.WithAgentStartTx(func(w AgentStartTx) error {
			if _, err := w.SwitchTerminalAgentSessionID(id, pid, sid); err != nil {
				return err
			}
			if _, err := w.MarkTerminalAgentRun(id, pid, sid, now, ""); err != nil {
				return err
			}
			return w.OweRunBrief(id, pid, sid, run)
		}); err != nil {
			t.Fatal(err)
		}
	}
	move := func(sid string) {
		t.Helper()
		now = now.Add(time.Second)
		if _, err := d.SwitchTerminalAgentSessionID(id, pid, sid); err != nil {
			t.Fatal(err)
		}
		if _, err := d.MarkTerminalAgentRun(id, pid, sid, now, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := d.RecordTerminalAgentTurn(id, pid, sid, "kid", true, now.Add(time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}
	next := func(want bool, sid, run string) { // a model call
		t.Helper()
		seen, err := d.RunBriefClaim(id)
		if err != nil {
			t.Fatal(err)
		}
		if free := !seen.Covers(run, sid, false); free != want {
			t.Fatalf("read as free=%v, want %v (%+v)", free, want, seen)
		}
		if got, err := d.ClaimRunBrief(id, pid, sid, run, false); err != nil || got != want {
			t.Fatalf("claimed=%v err=%v, want %v", got, err, want)
		}
	}
	begin(codexTestUUID, "r1")
	next(true, codexTestUUID, "r1")
	next(false, codexTestUUID, "r1")

	begin(codexOtherUUID, "r1") // its hook dies here
	begin(third, "r1")          // and so does this one's
	move(codexTestUUID)
	next(false, codexTestUUID, "r1")
	move(codexOtherUUID)
	next(true, codexOtherUUID, "r1")
	next(false, codexOtherUUID, "r1")
	move(third)
	next(true, third, "r1")
	next(false, third, "r1")

	begin(codexOtherUUID, "r1")
	move(third)
	next(true, third, "r2")
	move(codexOtherUUID)
	next(false, codexOtherUUID, "r2") // r1's debt

	// The run told again of a conversation that has its brief, or no run known.
	if _, err := d.ClaimRunBrief(id, pid, codexOtherUUID, "r2", true); err != nil {
		t.Fatal(err)
	}
	begin(codexOtherUUID, "r2")
	next(false, codexOtherUUID, "r2")
	begin(third, "")
	next(false, third, "")
}

// A row whose run has no mark keeps the brief's claim over a move too.
func TestRunBriefWithoutARunMark(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "codex", codexTestUUID)
	if ok, err := d.ClaimRunBrief(id, pid, codexTestUUID, "r1", false); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if ok, err := d.SwitchTerminalAgentSessionID(id, pid, codexOtherUUID); err != nil || !ok {
		t.Fatalf("switch: %v %v", ok, err)
	}
	if ok, err := d.ClaimRunBrief(id, pid, codexOtherUUID, "r1", false); err != nil || ok {
		t.Fatalf("a second brief in one run: %v %v", ok, err)
	}
}
