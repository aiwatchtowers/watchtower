package hub

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"watchtower/internal/db"
)

// laneRig is a state lane over a test database with sessions 1..laneSessions
// of one workbench, recording each changedSessions call. There are enough of
// them that the lane's map order would not come out sorted by chance.
const laneSessions = 40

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
	for i := 1; i <= laneSessions; i++ {
		id := strconv.Itoa(i)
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
	// Every session but 6 changes, and 6 is deleted: a gone session is
	// reported too, and the ids come sorted.
	if _, err := d.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = '2026-12-13T10:01:00.000Z' WHERE id <> 6`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM terminal_sessions WHERE id = 6`); err != nil {
		t.Fatal(err)
	}
	l.once(ctx)
	var want []int64
	for i := int64(1); i <= laneSessions; i++ {
		want = append(want, i)
	}
	if got := calls(); len(got) != 1 || !slices.Equal(got[0], want) {
		t.Fatalf("changedSessions = %v, want one call with 1..%d sorted", got, laneSessions)
	}

	// Only the deletion: the gone id alone.
	if _, err := d.Exec(`DELETE FROM terminal_sessions WHERE id = 3`); err != nil {
		t.Fatal(err)
	}
	l.once(ctx)
	if got := calls(); len(got) != 2 || !slices.Equal(got[1], []int64{3}) {
		t.Fatalf("changedSessions = %v, want a second call with [3]", got)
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
