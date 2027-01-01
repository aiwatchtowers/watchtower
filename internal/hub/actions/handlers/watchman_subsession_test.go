package handlers

import (
	"fmt"
	"testing"

	"watchtower/internal/hub/wire"
)

// under makes a sub-session of parent.
func (e *watchmanEnv) under(parent int64) int64 {
	e.t.Helper()
	id := e.agentSession()
	e.exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, id)
	return id
}

// A sub-session covered through its parent has no Take back of its own; the
// refusal names the session to take back.
func TestSubSession_TakeBackAloneNamesTheParent(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	e.handOver()
	child := e.under(e.under(e.sid))
	out := e.act("watchman_take_back", child, nil)
	wantCode(t, out, "through_target")
	if want := fmt.Sprintf("This session was handed to Watchman with session %d — take that session back", e.sid); out.Message != want {
		t.Fatalf("message %q, want %q", out.Message, want)
	}
	if e.armings() != 1 || e.count(`SELECT COUNT(*) FROM watchman_takebacks`) != 0 {
		t.Fatal("the refusal wrote something")
	}
	// The covering session is on an armed target: still that session.
	e.exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) SELECT 'target', target_id, '2026-12-01T00:00:00Z', 'cli' FROM terminal_sessions WHERE id = ?`, e.sid)
	e.exec(`DELETE FROM watchman_arming WHERE scope = 'session'`)
	wantCode(t, e.act("watchman_take_back", child, nil), "through_target")
}

// Its own hand-over goes, the parent's stays, and the notice says so.
func TestSubSession_TakeBackOwnRowStaysCovered(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	e.handOver()
	child := e.under(e.sid)
	e.exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('session', ?, '2026-12-01T00:00:00Z', 'cli')`, child)
	out := e.act("watchman_take_back", child, nil)
	wantOutcome(t, out, wire.StatusApplied, "")
	if want := fmt.Sprintf("Watchman still decides here: session %d was handed over too — take that session back", e.sid); out.Result["warning"] != want {
		t.Fatalf("result %v", out.Result)
	}
}

// The notice after a Take back names the replaced session released with it,
// and the one after its Undo the one that is back.
func TestSubSession_TakeBackOfReplacementReleasesTheOldOne(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	e.handOver()
	child, fresh := e.under(e.sid), e.agentSession()
	if _, err := e.db.HandOverCheckinRestart(e.sid, fresh); err != nil {
		t.Fatal(err)
	}
	e.exec(`UPDATE terminal_sessions SET finished_at = '2026-12-10T08:00:00Z' WHERE id = ?`, e.sid)
	out := e.act("watchman_take_back", fresh, nil)
	wantOutcome(t, out, wire.StatusApplied, "")
	if want := fmt.Sprintf("Released with it: session %d", e.sid); out.Result["warning"] != want {
		t.Fatalf("result %v", out.Result)
	}
	if covered, err := e.db.WatchmanItemCovered(child, 0); err != nil || covered || e.armings() != 0 {
		t.Fatalf("covered %v (%v), %d rows", covered, err, e.armings())
	}

	out = e.act("watchman_undo_take_back", fresh, map[string]any{"taken_at": out.Result["taken_at"]})
	wantOutcome(t, out, wire.StatusApplied, "")
	if want := fmt.Sprintf("Back with Watchman too: session %d", e.sid); out.Result["warning"] != want {
		t.Fatalf("result %v", out.Result)
	}
	if covered, err := e.db.WatchmanItemCovered(child, 0); err != nil || !covered || e.armings() != 2 {
		t.Fatalf("covered %v (%v), %d rows", covered, err, e.armings())
	}
}
