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
