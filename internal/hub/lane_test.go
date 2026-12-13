package hub

import (
	"context"
	"slices"
	"testing"
	"time"

	"watchtower/internal/db"
)

// laneRig is a state lane over a test database with sessions 3, 5 and 6 of
// one workbench, recording each changedSessions call.
func laneRig(t *testing.T) (*db.DB, *stateLane, func() [][]int64) {
	t.Helper()
	d := db.OpenTestDB(t)
	exec := func(q string) {
		t.Helper()
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects(id, name, folder_path) VALUES (1, 'acme', '/tmp/acme')`)
	for _, id := range []string{"3", "5", "6"} {
		exec(`INSERT INTO terminal_sessions(id, project_id, kind, title, folder_path, claude_session_id, agent_state, agent_state_at)
VALUES (` + id + `, 1, 'claude', 't', '/tmp/acme', 'sid-` + id + `', 'working', '2026-12-13T10:00:00.000Z')`)
	}
	var calls [][]int64
	l := newStateLane(d.DB, time.Now)
	l.changedSessions = []func([]int64){func(ids []int64) { calls = append(calls, slices.Clone(ids)) }}
	return d, l, func() [][]int64 { return calls }
}

func TestStateLaneChangedSessionsCallsBack(t *testing.T) {
	d, l, calls := laneRig(t)
	ctx := context.Background()
	l.once(ctx) // the baseline
	l.once(ctx) // nothing changed
	if len(calls()) != 0 {
		t.Fatalf("the baseline or an unchanged read called back: %v", calls())
	}
	if _, err := d.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = '2026-12-13T10:01:00.000Z' WHERE id IN (5, 3)`); err != nil {
		t.Fatal(err)
	}
	l.once(ctx)
	if got := calls(); len(got) != 1 || !slices.Equal(got[0], []int64{3, 5}) {
		t.Fatalf("changedSessions = %v, want one call with [3 5]", got)
	}
}

func TestStateLaneFailedReadKicksNothing(t *testing.T) {
	d, l, calls := laneRig(t)
	l.once(context.Background()) // the baseline
	if _, err := d.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting' WHERE id = 3`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	l.once(context.Background())
	if len(calls()) != 0 {
		t.Fatalf("a failed read called back: %v", calls())
	}
}
