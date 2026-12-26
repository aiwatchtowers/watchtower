package db

import (
	"testing"
	"time"
)

// AgentOrder.OrFromApproval widens onlyFrom to a stored `approval` in the
// same UPDATE; every other guard still holds (the time order, any other
// stored state), and without it an approval keeps the write back.
func TestSetTerminalAgentState_OrFromApproval(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)
	row := func(state string) int64 {
		id := newAgentStateRow(t, d, pid, "codex", agentStateUUID)
		if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, state, t0, "", nil, false, AgentOrder{})) {
			t.Fatalf("%s did not write", state)
		}
		return id
	}
	widen := AgentOrder{OrFromApproval: true}
	for _, tc := range []struct {
		name   string
		stored string
		at     time.Time
		order  AgentOrder
		want   bool
	}{
		{"approval, widened", "approval", t0.Add(time.Second), widen, true},
		{"working, widened", "working", t0.Add(time.Second), widen, true},
		{"approval, not widened", "approval", t0.Add(time.Second), AgentOrder{}, false},
		{"waiting, widened", "waiting", t0.Add(time.Second), widen, false},
		{"approval newer than the write", "approval", t0.Add(-time.Second), widen, false},
	} {
		id := row(tc.stored)
		got, err := d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", tc.at, "working", nil, false, tc.order)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("%s: written = %v; want %v", tc.name, got, tc.want)
		}
	}
}
