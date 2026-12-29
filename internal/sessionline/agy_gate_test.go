package sessionline

import (
	"path/filepath"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionstate"
)

// agySilent are the agy rows of a live run that has reported nothing: agy may
// be at its first-run setup, at the question whether to trust the folder, or
// resumed and waiting for its first prompt.
func agySilent() []gateCase {
	silent := row("agy", "", runStart)
	silent.AgentStateAt = nil
	return []gateCase{
		{"no hook ever", silent, HoldAgentBusy, false},
		{"idle in an earlier run", row("agy", "waiting", runStart.Add(-time.Minute)), HoldAgentBusy, false},
		{"working in an earlier run", row("agy", "working", runStart.Add(-time.Minute)), HoldAgentBusy, false},
		{"at a prompt in an earlier run", row("agy", "approval", runStart.Add(-time.Minute)), HoldAgentBusy, false},
	}
}

// requireNoReturn: a line that got into the prompt all the same is not
// submitted.
func requireNoReturn(t *testing.T, name string, r sessionstate.Row) {
	t.Helper()
	s := sessionstate.Resolve(r, gateNow)
	if _, submit, _, _ := Vouch(r, s, true); submit {
		t.Errorf("%s: Vouch lets the Return go", name)
	}
	if MayReturn(r, gateNow, sessionagent.CapsOf("agy")) {
		t.Errorf("%s: MayReturn = true", name)
	}
}

// agy can stop at a prompt of its own before its first hook (StartPrompts):
// until a hook of this run nothing is typed into it and no Return is sent,
// which could accept its trust question. The first turn's end frees the line.
func TestAgyNothingSubmittedBeforeFirstHook(t *testing.T) {
	if !sessionagent.CapsOf("agy").StartPrompts {
		t.Fatal("agy's row does not say that it asks before its first hook")
	}
	runGate(t, agySilent())
	for _, c := range agySilent() {
		requireNoReturn(t, c.name, c.row)
	}
	idle := row("agy", "waiting", runStart.Add(time.Minute))
	runGate(t, []gateCase{{"its first turn ended", idle, "", false}})
	if _, submit, _, _ := Vouch(idle, sessionstate.Resolve(idle, gateNow), true); !submit {
		t.Error("the hooks of this run do not free the Return")
	}
}

// agyStored is a stored agy row, read by a process that knows only the
// database and the host's run.
func agyStored(t *testing.T, d *db.DB, state string, at time.Time) (load func() sessionstate.Row, id int64) {
	t.Helper()
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, agent_state, agent_state_at)
		VALUES (?, 'agy', 'agy', '/tmp/acme', 'c-1', NULLIF(?, ''), ?)`, wb, state, db.AgentStateStamp(at))
	if err != nil {
		t.Fatal(err)
	}
	id, err = res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return func() sessionstate.Row {
		_, r, err := Load(t.Context(), d, id, runStart, gateNow)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}, id
}

// A hub or a Desktop started again reads the same answer from the row and the
// run's start: nothing about the open prompt lives in a process.
func TestAgyStartPromptsSurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	load, id := agyStored(t, d, "waiting", runStart.Add(-time.Hour))
	before := load()
	runGate(t, []gateCase{{"before", before, HoldAgentBusy, false}})
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = again.Close() })
	_, after, err := Load(t.Context(), again, id, runStart, gateNow)
	if err != nil {
		t.Fatal(err)
	}
	runGate(t, []gateCase{{"after the restart", after, HoldAgentBusy, false}})
	requireNoReturn(t, "after the restart", after)
}

// A resume sends no prompt, so agy says nothing until the owner does: the
// idle state its last run left is no proof. An ask answer, a phone line and a
// send_to_session line all ask this gate. The first PreInvocation of this run
// is a turn at work, and its Stop frees them.
func TestAgyResumedHoldsUntilFirstPrompt(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	load, id := agyStored(t, d, "waiting", runStart.Add(-time.Hour))
	step := func(name, state string, at time.Time, hold string) {
		t.Helper()
		if state != "" {
			if _, err := d.Exec(`UPDATE terminal_sessions SET agent_state = ?, agent_state_at = ? WHERE id = ?`,
				state, db.AgentStateStamp(at), id); err != nil {
				t.Fatal(err)
			}
		}
		r := load()
		runGate(t, []gateCase{{name, r, hold, false}})
		if hold != "" && MayReturn(r, gateNow, sessionagent.CapsOf("agy")) {
			t.Errorf("%s: MayReturn = true", name)
		}
	}
	step("resumed, no prompt yet", "", time.Time{}, HoldAgentBusy)
	requireNoReturn(t, "resumed, no prompt yet", load())
	step("its first prompt runs", "working", runStart.Add(time.Minute), HoldAgentBusy)
	step("that turn ended", "waiting", runStart.Add(2*time.Minute), "")
}
